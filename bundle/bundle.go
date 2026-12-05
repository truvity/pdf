// Package bundle holds an HTML bundle (index.html plus assets) in memory.
//
// A bundle is the only thing a render may read: the Chromium engine serves
// it from a virtual origin and fails every other request. Building a bundle
// from untrusted input is therefore the first line of defence, and it is
// strict: path traversal, symlinks, duplicate names, zip bombs and oversized
// archives are refused with typed errors.
package bundle

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/truvity/pdf/errs"
)

// DefaultEntry is the document a bundle opens when none is named.
const DefaultEntry = "index.html"

// File is one asset.
type File struct {
	Data        []byte
	ContentType string
}

// Bundle is an immutable set of files plus the entry document.
type Bundle struct {
	files map[string]File
	entry string
}

// Limits caps what a zip may expand to.
type Limits struct {
	// MaxZipBytes caps the archive itself.
	MaxZipBytes int64
	// MaxUncompressedBytes caps the sum of all file sizes after expansion.
	MaxUncompressedBytes int64
	// MaxFiles caps the number of files.
	MaxFiles int
}

// DefaultLimits are used when a caller passes the zero value.
var DefaultLimits = Limits{
	MaxZipBytes:          25 << 20,
	MaxUncompressedBytes: 100 << 20,
	MaxFiles:             1000,
}

func (l Limits) withDefaults() Limits {
	if l.MaxZipBytes <= 0 {
		l.MaxZipBytes = DefaultLimits.MaxZipBytes
	}
	if l.MaxUncompressedBytes <= 0 {
		l.MaxUncompressedBytes = DefaultLimits.MaxUncompressedBytes
	}
	if l.MaxFiles <= 0 {
		l.MaxFiles = DefaultLimits.MaxFiles
	}
	return l
}

// FromHTML wraps a single HTML document as a bundle with one file.
func FromHTML(html string, maxBytes int64) (*Bundle, error) {
	if html == "" {
		return nil, errs.Invalid("html is empty")
	}
	if maxBytes > 0 && int64(len(html)) > maxBytes {
		return nil, errs.TooBig("html exceeds the %d byte limit", maxBytes)
	}
	return &Bundle{
		files: map[string]File{DefaultEntry: {Data: []byte(html), ContentType: contentType(DefaultEntry)}},
		entry: DefaultEntry,
	}, nil
}

// FromZip expands a zip archive into a bundle. entry names the document to
// open (default index.html). When every file sits under one top-level
// directory that directory is stripped, so an archive made with
// `zip -r bundle.zip dir/` works the same as one made inside dir.
func FromZip(data []byte, entry string, lim Limits) (*Bundle, error) {
	lim = lim.withDefaults()
	if int64(len(data)) > lim.MaxZipBytes {
		return nil, errs.TooBig("bundle exceeds the %d byte limit", lim.MaxZipBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errs.Wrap(errs.InvalidInput, err, "bundle is not a valid zip archive")
	}
	if len(zr.File) > lim.MaxFiles*2 {
		return nil, errs.TooBig("bundle has too many entries")
	}

	files := make(map[string]File)
	var total int64
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		if zf.Mode()&0o170000 == 0o120000 { // symlink
			return nil, errs.Invalid("bundle contains a symbolic link")
		}
		name, err := cleanEntryName(zf.Name)
		if err != nil {
			return nil, err
		}
		if _, dup := files[name]; dup {
			return nil, errs.Invalid("bundle contains a duplicate file name")
		}
		if len(files) >= lim.MaxFiles {
			return nil, errs.TooBig("bundle has more than %d files", lim.MaxFiles)
		}
		// The declared size can lie; it only gives an early refusal. The
		// read below is bounded by what is left of the budget.
		if zf.UncompressedSize64 > uint64(lim.MaxUncompressedBytes-total) {
			return nil, errs.TooBig("bundle expands beyond the %d byte limit", lim.MaxUncompressedBytes)
		}
		rc, err := zf.Open()
		if err != nil {
			return nil, errs.Wrap(errs.InvalidInput, err, "bundle contains an unreadable file")
		}
		remaining := lim.MaxUncompressedBytes - total
		buf, err := io.ReadAll(io.LimitReader(rc, remaining+1))
		_ = rc.Close()
		if err != nil {
			return nil, errs.Wrap(errs.InvalidInput, err, "bundle contains a corrupt file")
		}
		if int64(len(buf)) > remaining {
			return nil, errs.TooBig("bundle expands beyond the %d byte limit", lim.MaxUncompressedBytes)
		}
		total += int64(len(buf))
		files[name] = File{Data: buf, ContentType: contentType(name)}
	}
	if len(files) == 0 {
		return nil, errs.Invalid("bundle is empty")
	}

	files = stripCommonDir(files, entryOrDefault(entry))

	e, err := cleanEntryName(entryOrDefault(entry))
	if err != nil {
		return nil, errs.Invalid("entry is not a valid path")
	}
	if _, ok := files[e]; !ok {
		return nil, errs.Invalid("bundle has no %s", e)
	}
	return &Bundle{files: files, entry: e}, nil
}

func entryOrDefault(e string) string {
	if e == "" {
		return DefaultEntry
	}
	return e
}

// Entry is the path of the document to open.
func (b *Bundle) Entry() string { return b.entry }

// Lookup returns the file for a URL path such as "/css/site.css". The path
// is percent-decoded and cleaned; anything that climbs out of the bundle is
// simply not found.
func (b *Bundle) Lookup(urlPath string) (File, bool) {
	p, err := url.PathUnescape(urlPath)
	if err != nil {
		return File{}, false
	}
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		p = b.entry
	}
	if strings.Contains(p, "\\") || strings.ContainsRune(p, 0) {
		return File{}, false
	}
	clean := path.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, "../") || clean != p {
		return File{}, false
	}
	f, ok := b.files[clean]
	return f, ok
}

// Names lists file names, sorted. Used by tests and by diagnostics that
// must not read content.
func (b *Bundle) Names() []string {
	out := make([]string, 0, len(b.files))
	for n := range b.files {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Size is the total number of content bytes.
func (b *Bundle) Size() int64 {
	var n int64
	for _, f := range b.files {
		n += int64(len(f.Data))
	}
	return n
}

var errBadName = errors.New("bad entry name")

func cleanEntryName(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, 0) || strings.Contains(name, "\\") {
		return "", errs.Wrap(errs.InvalidInput, errBadName, "bundle contains an invalid file name")
	}
	if strings.HasPrefix(name, "/") || (len(name) > 1 && name[1] == ':') {
		return "", errs.Wrap(errs.InvalidInput, errBadName, "bundle contains an absolute file name")
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", errs.Wrap(errs.InvalidInput, errBadName, "bundle contains a file name that leaves the bundle")
	}
	return clean, nil
}

// stripCommonDir removes a single shared top-level directory when the
// entry document is not found at the root but is found beneath it.
func stripCommonDir(files map[string]File, entry string) map[string]File {
	if _, ok := files[entry]; ok {
		return files
	}
	var prefix string
	for name := range files {
		i := strings.IndexByte(name, '/')
		if i < 0 {
			return files
		}
		p := name[:i+1]
		if prefix == "" {
			prefix = p
		} else if p != prefix {
			return files
		}
	}
	if _, ok := files[prefix+entry]; !ok {
		return files
	}
	out := make(map[string]File, len(files))
	for name, f := range files {
		out[strings.TrimPrefix(name, prefix)] = f
	}
	return out
}

var types = map[string]string{
	".html":  "text/html; charset=utf-8",
	".htm":   "text/html; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".json":  "application/json",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".gif":   "image/gif",
	".webp":  "image/webp",
	".avif":  "image/avif",
	".ico":   "image/x-icon",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".ttf":   "font/ttf",
	".otf":   "font/otf",
	".txt":   "text/plain; charset=utf-8",
	".xml":   "application/xml",
}

func contentType(name string) string {
	if t, ok := types[strings.ToLower(path.Ext(name))]; ok {
		return t
	}
	return "application/octet-stream"
}
