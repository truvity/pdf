package storage_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/truvity/pdf/errs"
	"github.com/truvity/pdf/storage"
)

func TestKeys(t *testing.T) {
	c := storage.CallerID("principal-a")
	if len(c) != 16 || c != storage.CallerID("principal-a") || c == storage.CallerID("principal-b") {
		t.Fatalf("caller id %q", c)
	}
	h := storage.SHA256Hex([]byte("x"))
	in, out := storage.InputKey(c, h), storage.OutputKey(c, h)
	if in != "in/"+c+"/"+h || out != "out/"+c+"/"+h {
		t.Fatalf("keys %q %q", in, out)
	}
	if !storage.ValidKey(in) || storage.ValidKey("in/../etc/passwd") || storage.ValidKey(in+"/x") || storage.ValidKey("tmp/"+c+"/"+h) {
		t.Fatal("ValidKey")
	}
	if !storage.ValidHash(h) || storage.ValidHash(strings.ToUpper(h)) || storage.ValidHash(h[:63]) {
		t.Fatal("ValidHash")
	}
}

func TestDigestFramingIsUnambiguous(t *testing.T) {
	if storage.Digest("ab", "c") == storage.Digest("a", "bc") {
		t.Fatal("ab|c collides with a|bc")
	}
	a, b := storage.Digest("a", "b"), storage.Digest("a", "b")
	if a != b {
		t.Fatal("not deterministic")
	}
}

func newDir(t *testing.T) (*storage.Dir, *httptest.Server) {
	t.Helper()
	d, err := storage.NewDir(t.TempDir(), "http://placeholder")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(d.ServeObject))
	t.Cleanup(srv.Close)
	d.SetBase(srv.URL)
	return d, srv
}

func TestDirPutIsIdempotentAndHeadSeesPages(t *testing.T) {
	d, _ := newDir(t)
	ctx := context.Background()
	key := storage.OutputKey(storage.CallerID("p"), storage.SHA256Hex([]byte("k")))
	if _, ok, _ := d.Head(ctx, key); ok {
		t.Fatal("exists before put")
	}
	created, err := d.Put(ctx, key, []byte("one"), 3)
	if err != nil || !created {
		t.Fatalf("first put: %v %v", created, err)
	}
	created, err = d.Put(ctx, key, []byte("two"), 9)
	if err != nil || created {
		t.Fatalf("second put replaced: %v %v", created, err)
	}
	b, _ := d.Get(ctx, key, 100)
	info, ok, _ := d.Head(ctx, key)
	if string(b) != "one" || !ok || info.Size != 3 || info.Pages != 3 {
		t.Fatalf("stored %q %+v", b, info)
	}
	if _, err := d.Get(ctx, key, 2); errs.CodeOf(err) != errs.TooLarge {
		t.Fatalf("limit: %v", err)
	}
	if err := d.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete(ctx, key); err != nil {
		t.Fatalf("delete of a missing key: %v", err)
	}
	if _, err := d.Get(ctx, key, 100); errs.CodeOf(err) != errs.NotFound {
		t.Fatalf("get missing: %v", err)
	}
}

func TestDirConcurrentPutsOfOneKey(t *testing.T) {
	d, _ := newDir(t)
	key := storage.OutputKey(storage.CallerID("p"), storage.SHA256Hex([]byte("c")))
	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := d.Put(context.Background(), key, []byte("same"), 1)
			if err != nil {
				t.Error(err)
			}
			if ok {
				mu.Lock()
				created++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if created != 1 {
		t.Fatalf("%d writers created the object", created)
	}
}

func put(t *testing.T, up storage.Upload, body []byte, mutate func(*http.Request)) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, up.URL, bytes.NewReader(body))
	for k, v := range up.Headers {
		if !strings.EqualFold(k, "Content-Length") {
			req.Header.Set(k, v)
		}
	}
	if mutate != nil {
		mutate(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp
}

func TestDirPresignedUploadAndDownload(t *testing.T) {
	d, _ := newDir(t)
	ctx := context.Background()
	body := []byte("%PDF-1.7 fake")
	sha := storage.SHA256Hex(body)
	key := storage.InputKey(storage.CallerID("p"), sha)

	up, err := d.PresignPut(ctx, key, int64(len(body)), sha, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if up.Headers["x-amz-checksum-sha256"] != storage.ChecksumHeader(sha) || up.Headers["Content-Length"] != strconv.Itoa(len(body)) {
		t.Fatalf("headers %v", up.Headers)
	}
	if got := put(t, up, body, nil).StatusCode; got != 200 {
		t.Fatalf("upload: %d", got)
	}
	if _, ok, _ := d.Head(ctx, key); !ok {
		t.Fatal("not stored")
	}
	url, _ := d.PresignGet(ctx, key, time.Minute)
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(got, body) {
		t.Fatalf("download %d %q", resp.StatusCode, got)
	}
}

func TestDirRefusesWhatTheSignatureDoesNotCover(t *testing.T) {
	d, _ := newDir(t)
	ctx := context.Background()
	body := []byte("exactly these bytes")
	sha := storage.SHA256Hex(body)
	key := storage.InputKey(storage.CallerID("p"), sha)
	up, _ := d.PresignPut(ctx, key, int64(len(body)), sha, time.Minute)

	cases := map[string]struct {
		body   []byte
		mutate func(*http.Request)
		url    string
	}{
		"other bytes, same length": {body: []byte("EXACTLY THESE BYTES")},
		"longer body":              {body: append(append([]byte{}, body...), '!')},
		"shorter body":             {body: body[:5]},
		"wrong checksum header": {body: body, mutate: func(r *http.Request) {
			r.Header.Set("x-amz-checksum-sha256", storage.ChecksumHeader(storage.SHA256Hex([]byte("z"))))
		}},
		"no checksum header": {body: body, mutate: func(r *http.Request) { r.Header.Del("x-amz-checksum-sha256") }},
		"tampered signature": {body: body, url: strings.Replace(up.URL, "sig=", "sig=0", 1)},
		"tampered size":      {body: body, url: strings.Replace(up.URL, "size="+strconv.Itoa(len(body)), "size=1", 1)},
	}
	for name, c := range cases {
		u := up
		if c.url != "" {
			u.URL = c.url
		}
		if got := put(t, u, c.body, c.mutate).StatusCode; got == 200 {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, ok, _ := d.Head(ctx, key); ok {
		t.Fatal("a refused upload left an object")
	}
	// A download URL cannot be turned into an upload, nor the reverse.
	get, _ := d.PresignGet(ctx, key, time.Minute)
	req, _ := http.NewRequest(http.MethodPut, get, bytes.NewReader(body))
	if resp, _ := http.DefaultClient.Do(req); resp == nil || resp.StatusCode == 200 {
		t.Error("PUT with a GET signature accepted")
	}
}

func TestDirURLsExpire(t *testing.T) {
	d, _ := newDir(t)
	ctx := context.Background()
	key := storage.OutputKey(storage.CallerID("p"), storage.SHA256Hex([]byte("e")))
	_, _ = d.Put(ctx, key, []byte("x"), 1)
	url, _ := d.PresignGet(ctx, key, -time.Second)
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expired URL: %d", resp.StatusCode)
	}
}

func TestDirRejectsBadKeys(t *testing.T) {
	d, _ := newDir(t)
	for _, k := range []string{"", "../x", "in/x/y", "in/0123456789abcdef/../../x"} {
		if _, _, err := d.Head(context.Background(), k); err == nil {
			t.Errorf("accepted %q", k)
		}
	}
}

func TestContentTypeOf(t *testing.T) {
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"pdf":     {[]byte("%PDF-1.7\n..."), "application/pdf"},
		"pdf+bom": {append([]byte("junk"), []byte("%PDF-1.4")...), "application/pdf"},
		"png":     {[]byte("\x89PNG\r\n\x1a\nrest"), "image/png"},
		"webp":    {[]byte("RIFF\x10\x00\x00\x00WEBPVP8 "), "image/webp"},
		"other":   {[]byte("hello"), "application/octet-stream"},
		"empty":   {nil, "application/octet-stream"},
	} {
		if got := storage.ContentTypeOf(c.data); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
