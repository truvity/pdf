package storage

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/truvity/pdf/errs"
)

// Dir is a Store on a local directory, for development and tests. It signs
// its own pre-signed URLs (HMAC) and serves them from ServeObject, mounted by
// the API handler under ObjectPrefix, so the whole upload, render, download
// flow runs without any cloud.
type Dir struct {
	root   string
	base   string
	secret []byte
	now    func() time.Time
}

// NewDir stores objects under root. base is the externally visible origin of
// the server (for example http://127.0.0.1:8080) that URLs are issued
// against. A random signing secret is generated; URLs do not survive a
// restart.
func NewDir(root, base string) (*Dir, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	return &Dir{root: root, base: strings.TrimRight(base, "/"), secret: secret, now: time.Now}, nil
}

// SetBase changes the origin URLs are issued against (tests learn their port
// after the server starts).
func (d *Dir) SetBase(base string) { d.base = strings.TrimRight(base, "/") }

func (d *Dir) path(key string) (string, error) {
	if !ValidKey(key) {
		return "", errs.Invalid("bad object key")
	}
	return filepath.Join(d.root, filepath.FromSlash(key)), nil
}

// Head implements Store.
func (d *Dir) Head(_ context.Context, key string) (Info, bool, error) {
	p, err := d.path(key)
	if err != nil {
		return Info{}, false, err
	}
	st, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return Info{}, false, nil
	}
	if err != nil {
		return Info{}, false, err
	}
	pages := 0
	if b, err := os.ReadFile(p + ".pages"); err == nil {
		pages, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	return Info{Size: st.Size(), Pages: pages}, true, nil
}

// Get implements Store.
func (d *Dir) Get(_ context.Context, key string, limit int64) ([]byte, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errs.New(errs.NotFound, "the object does not exist")
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errs.TooBig("the object exceeds the %d byte limit", limit)
	}
	return b, nil
}

// Put implements Store. The write is atomic and never replaces an existing
// object: concurrent writers of one key all succeed and one of them wins.
func (d *Dir) Put(_ context.Context, key string, data []byte, pages int) (bool, error) {
	p, err := d.path(key)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".put-*")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if pages > 0 {
		// Linked (first wins) before the object appears, so Head never sees
		// an object without its page count; concurrent writers of one key
		// write the same value.
		pt, err := os.CreateTemp(filepath.Dir(p), ".pages-*")
		if err != nil {
			return false, err
		}
		defer func() { _ = os.Remove(pt.Name()) }()
		_, werr := pt.WriteString(strconv.Itoa(pages))
		if cerr := pt.Close(); werr != nil || cerr != nil {
			return false, errors.Join(werr, cerr)
		}
		if err := os.Link(pt.Name(), p+".pages"); err != nil && !errors.Is(err, fs.ErrExist) {
			return false, err
		}
	}
	// Link fails if the key exists: that is "already there", not an error.
	if err := os.Link(tmp.Name(), p); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Delete implements Store.
func (d *Dir) Delete(_ context.Context, key string) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	_ = os.Remove(p + ".pages")
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func checksumHeader(sha256hex string) string {
	raw, _ := hex.DecodeString(sha256hex)
	return base64.StdEncoding.EncodeToString(raw)
}

// ChecksumHeader is the value of x-amz-checksum-sha256 for a hex digest.
func ChecksumHeader(sha256hex string) string { return checksumHeader(sha256hex) }

func (d *Dir) sign(method, key string, exp int64, size, sha string) string {
	m := hmac.New(sha256.New, d.secret)
	_, _ = fmt.Fprintf(m, "%s\n%s\n%d\n%s\n%s", method, key, exp, size, sha)
	return hex.EncodeToString(m.Sum(nil))
}

func (d *Dir) url(method, key string, ttl time.Duration, size, sha string) (string, time.Time) {
	exp := d.now().Add(ttl)
	q := url.Values{}
	q.Set("exp", strconv.FormatInt(exp.Unix(), 10))
	if size != "" {
		q.Set("size", size)
		q.Set("sha", sha)
	}
	q.Set("sig", d.sign(method, key, exp.Unix(), size, sha))
	return d.base + ObjectPrefix + key + "?" + q.Encode(), exp
}

// PresignPut implements Store.
func (d *Dir) PresignPut(_ context.Context, key string, size int64, sha256hex string, ttl time.Duration) (Upload, error) {
	if !ValidKey(key) || !ValidHash(sha256hex) || size < 0 {
		return Upload{}, errs.Invalid("bad upload parameters")
	}
	u, exp := d.url(http.MethodPut, key, ttl, strconv.FormatInt(size, 10), sha256hex)
	return Upload{
		URL: u,
		Headers: map[string]string{
			"Content-Length":        strconv.FormatInt(size, 10),
			"x-amz-checksum-sha256": checksumHeader(sha256hex),
		},
		ExpiresAt: exp,
	}, nil
}

// PresignGet implements Store.
func (d *Dir) PresignGet(_ context.Context, key string, ttl time.Duration) (string, error) {
	if !ValidKey(key) {
		return "", errs.Invalid("bad object key")
	}
	u, _ := d.url(http.MethodGet, key, ttl, "", "")
	return u, nil
}

// ServeObject serves the URLs Dir issues: GET of an object and the PUT of an
// upload. Anything that does not verify is a plain 403, with no detail.
func (d *Dir) ServeObject(w http.ResponseWriter, r *http.Request) {
	key, ok := KeyFromPath(r.URL.Path)
	q := r.URL.Query()
	exp, err := strconv.ParseInt(q.Get("exp"), 10, 64)
	if !ok || err != nil || (r.Method != http.MethodGet && r.Method != http.MethodPut) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	size, sha := q.Get("size"), q.Get("sha")
	want := d.sign(r.Method, key, exp, size, sha)
	if !hmac.Equal([]byte(want), []byte(q.Get("sig"))) || d.now().Unix() > exp {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	if r.Method == http.MethodGet {
		b, err := d.Get(r.Context(), key, 1<<40)
		if errs.CodeOf(err) == errs.NotFound {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "error", http.StatusInternalServerError)
			return
		}
		ct := "application/octet-stream"
		if strings.HasPrefix(key, "out/") {
			ct = ContentTypeOf(b)
			name := "document.pdf"
			if ext, ok := strings.CutPrefix(ct, "image/"); ok {
				name = "thumbnail." + ext
			}
			w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		_, _ = w.Write(b)
		return
	}

	n, err := strconv.ParseInt(size, 10, 64)
	if err != nil || r.ContentLength != n || r.Header.Get("x-amz-checksum-sha256") != checksumHeader(sha) {
		http.Error(w, "the upload does not match the signed size or checksum", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, n+1))
	if err != nil || int64(len(body)) != n || SHA256Hex(body) != sha {
		http.Error(w, "the upload does not match the signed size or checksum", http.StatusBadRequest)
		return
	}
	if _, err := d.Put(r.Context(), key, body, 0); err != nil {
		http.Error(w, "error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}
