package bundle_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/truvity/pdf/bundle"
	"github.com/truvity/pdf/errs"
)

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func code(err error) errs.Code { return errs.CodeOf(err) }

func TestFromHTML(t *testing.T) {
	b, err := bundle.FromHTML("<p>x</p>", 100)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := b.Lookup("/")
	if !ok || string(f.Data) != "<p>x</p>" || !strings.HasPrefix(f.ContentType, "text/html") {
		t.Fatalf("lookup root: %+v %v", f, ok)
	}
	if _, err := bundle.FromHTML("", 100); code(err) != errs.InvalidInput {
		t.Fatalf("empty html: %v", err)
	}
	if _, err := bundle.FromHTML(strings.Repeat("a", 101), 100); code(err) != errs.TooLarge {
		t.Fatalf("big html: %v", err)
	}
}

func TestFromZipOK(t *testing.T) {
	z := makeZip(t, map[string]string{
		"index.html":      "<img src=a/b.png>",
		"a/b.png":         "png",
		"fonts/x.woff2":   "font",
		"with space.css":  "css",
		"css/site.css":    "css",
		"deep/er/f.svg":   "<svg/>",
		"UPPER/Case.JPEG": "jpg",
	})
	b, err := bundle.FromZip(z, "", bundle.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for path, ct := range map[string]string{
		"/a/b.png":          "image/png",
		"/fonts/x.woff2":    "font/woff2",
		"/with%20space.css": "text/css; charset=utf-8",
		"/deep/er/f.svg":    "image/svg+xml",
		"/UPPER/Case.JPEG":  "image/jpeg",
	} {
		f, ok := b.Lookup(path)
		if !ok || f.ContentType != ct {
			t.Errorf("%s: ok=%v ct=%q want %q", path, ok, f.ContentType, ct)
		}
	}
	if _, ok := b.Lookup("/missing"); ok {
		t.Error("missing file found")
	}
}

func TestLookupRefusesTraversal(t *testing.T) {
	z := makeZip(t, map[string]string{"index.html": "x", "secret": "s"})
	b, err := bundle.FromZip(z, "", bundle.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/../secret", "/a/../secret", "//secret", "/%2e%2e/secret", "/./secret", "/secret/", "/a\\..\\secret"} {
		if _, ok := b.Lookup(p); ok {
			t.Errorf("lookup %q succeeded", p)
		}
	}
	if _, ok := b.Lookup("/secret"); !ok {
		t.Error("plain lookup failed")
	}
}

func TestFromZipStripsSingleTopDir(t *testing.T) {
	z := makeZip(t, map[string]string{"site/index.html": "x", "site/a.css": "c"})
	b, err := bundle.FromZip(z, "", bundle.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(b.Names(), ","); got != "a.css,index.html" {
		t.Fatalf("names = %s", got)
	}
}

func TestFromZipEntry(t *testing.T) {
	z := makeZip(t, map[string]string{"report.html": "x"})
	if _, err := bundle.FromZip(z, "", bundle.Limits{}); code(err) != errs.InvalidInput {
		t.Fatalf("no index.html: %v", err)
	}
	b, err := bundle.FromZip(z, "report.html", bundle.Limits{})
	if err != nil || b.Entry() != "report.html" {
		t.Fatalf("entry: %v %v", b, err)
	}
	if _, err := bundle.FromZip(z, "../report.html", bundle.Limits{}); code(err) != errs.InvalidInput {
		t.Fatalf("bad entry: %v", err)
	}
}

func TestFromZipRefusals(t *testing.T) {
	tests := map[string]struct {
		files map[string]string
		lim   bundle.Limits
		want  errs.Code
	}{
		"traversal":   {map[string]string{"index.html": "x", "../evil": "e"}, bundle.Limits{}, errs.InvalidInput},
		"absolute":    {map[string]string{"index.html": "x", "/etc/passwd": "e"}, bundle.Limits{}, errs.InvalidInput},
		"backslash":   {map[string]string{"index.html": "x", "a\\b": "e"}, bundle.Limits{}, errs.InvalidInput},
		"too many":    {map[string]string{"index.html": "x", "a": "1", "b": "2"}, bundle.Limits{MaxFiles: 2}, errs.TooLarge},
		"expands":     {map[string]string{"index.html": strings.Repeat("a", 5000)}, bundle.Limits{MaxUncompressedBytes: 1000}, errs.TooLarge},
		"zip too big": {map[string]string{"index.html": "x"}, bundle.Limits{MaxZipBytes: 10}, errs.TooLarge},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := bundle.FromZip(makeZip(t, tc.files), "", tc.lim)
			if code(err) != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
	if _, err := bundle.FromZip([]byte("not a zip"), "", bundle.Limits{}); code(err) != errs.InvalidInput {
		t.Fatalf("garbage: %v", err)
	}
	if _, err := bundle.FromZip(makeZip(t, map[string]string{}), "", bundle.Limits{}); code(err) != errs.InvalidInput {
		t.Fatalf("empty zip: %v", err)
	}
}

func TestZipBombIsBoundedByRealSize(t *testing.T) {
	// 50 MiB of zeroes compresses to a few KiB: the archive is small, the
	// expansion is not, and the cap applies to the expansion.
	z := makeZip(t, map[string]string{"index.html": strings.Repeat("\x00", 50<<20)})
	if len(z) > 1<<20 {
		t.Fatalf("test archive is %d bytes, expected a small one", len(z))
	}
	_, err := bundle.FromZip(z, "", bundle.Limits{MaxUncompressedBytes: 1 << 20})
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.TooLarge {
		t.Fatalf("bomb: %v", err)
	}
}
