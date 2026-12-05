package storage_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/truvity/pdf/errs"
	"github.com/truvity/pdf/storage"
)

// fakeS3 is the few S3 behaviours the store relies on, on a loopback port:
// no cloud is involved.
type fakeS3 struct {
	*httptest.Server
	mu   sync.Mutex
	objs map[string][]byte
	meta map[string]http.Header
	log  []string
	puts []http.Header
}

func newFakeS3(t *testing.T) *fakeS3 {
	t.Helper()
	f := &fakeS3{objs: map[string][]byte{}, meta: map[string]http.Header{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/bucket/")
		f.log = append(f.log, r.Method+" "+key)
		obj, ok := f.objs[key]
		switch r.Method {
		case http.MethodHead:
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(obj)))
			w.Header().Set("X-Amz-Meta-Pages", f.meta[key].Get("X-Amz-Meta-Pages"))
		case http.MethodGet:
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code></Error>`))
				return
			}
			_, _ = w.Write(obj)
		case http.MethodPut:
			f.puts = append(f.puts, r.Header.Clone())
			if r.Header.Get("If-None-Match") == "*" && ok {
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = w.Write([]byte(`<Error><Code>PreconditionFailed</Code></Error>`))
				return
			}
			b, _ := io.ReadAll(r.Body)
			f.objs[key], f.meta[key] = b, r.Header.Clone()
		case http.MethodDelete:
			delete(f.objs, key)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeS3) store() *storage.S3 {
	client := s3.New(s3.Options{
		Region:       "xx-test-1",
		BaseEndpoint: aws.String(f.URL),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "secret", ""),
	})
	return storage.NewS3(client, "bucket")
}

func TestS3PutIsConditionalAndIdempotent(t *testing.T) {
	f := newFakeS3(t)
	s := f.store()
	ctx := context.Background()
	key := storage.OutputKey(storage.CallerID("p"), storage.SHA256Hex([]byte("o")))

	created, err := s.Put(ctx, key, []byte("pdf-1"), 4)
	if err != nil || !created {
		t.Fatalf("first put: %v %v", created, err)
	}
	created, err = s.Put(ctx, key, []byte("pdf-1"), 4)
	if err != nil || created {
		t.Fatalf("second put should be a quiet no-op (412): %v %v", created, err)
	}
	for _, h := range f.puts {
		if h.Get("If-None-Match") != "*" {
			t.Errorf("a PUT lacked If-None-Match: %v", h)
		}
		if h.Get("X-Amz-Checksum-Sha256") != storage.ChecksumHeader(storage.SHA256Hex([]byte("pdf-1"))) {
			t.Errorf("a PUT lacked the SHA-256 checksum: %v", h)
		}
	}
	info, ok, err := s.Head(ctx, key)
	if err != nil || !ok || info.Size != 5 || info.Pages != 4 {
		t.Fatalf("head: %+v %v %v", info, ok, err)
	}
}

func TestS3HeadGetDeleteMissing(t *testing.T) {
	f := newFakeS3(t)
	s := f.store()
	ctx := context.Background()
	key := storage.InputKey(storage.CallerID("p"), storage.SHA256Hex([]byte("i")))
	if _, ok, err := s.Head(ctx, key); ok || err != nil {
		t.Fatalf("head missing: %v %v", ok, err)
	}
	if _, err := s.Get(ctx, key, 10); errs.CodeOf(err) != errs.NotFound {
		t.Fatalf("get missing: %v", err)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
	_, _ = s.Put(ctx, key, []byte("0123456789ab"), 0)
	if _, err := s.Get(ctx, key, 4); errs.CodeOf(err) != errs.TooLarge {
		t.Fatalf("limit: %v", err)
	}
}

func TestS3PresignedPutIsBoundToSizeAndChecksum(t *testing.T) {
	f := newFakeS3(t)
	s := f.store()
	body := []byte("an input")
	sha := storage.SHA256Hex(body)
	key := storage.InputKey(storage.CallerID("p"), sha)

	up, err := s.PresignPut(context.Background(), key, int64(len(body)), sha, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(up.URL)
	if u.Query().Get("X-Amz-Expires") != "300" {
		t.Errorf("TTL %q, want 300 s", u.Query().Get("X-Amz-Expires"))
	}
	signed := u.Query().Get("X-Amz-SignedHeaders")
	for _, h := range []string{"content-length", "x-amz-checksum-sha256"} {
		if !strings.Contains(signed, h) && u.Query().Get(h) == "" {
			t.Errorf("%s is not covered by the signature (signed headers %q, query %v)", h, signed, u.Query())
		}
	}
	if up.Headers["X-Amz-Checksum-Sha256"] != storage.ChecksumHeader(sha) || up.Headers["Content-Length"] != strconv.Itoa(len(body)) {
		t.Errorf("headers the client must send: %v", up.Headers)
	}
	if !strings.HasPrefix(u.Path, "/bucket/in/") {
		t.Errorf("path %q", u.Path)
	}
}

func TestS3PresignedGetForOutputsIsAPDFDownload(t *testing.T) {
	f := newFakeS3(t)
	s := f.store()
	key := storage.OutputKey(storage.CallerID("p"), storage.SHA256Hex([]byte("g")))
	raw, err := s.PresignGet(context.Background(), key, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	q := u.Query()
	if q.Get("X-Amz-Expires") != "300" || q.Get("response-content-disposition") != "attachment" || q.Get("X-Amz-Signature") == "" {
		t.Errorf("query %v", q)
	}
}

func TestS3PresignLifetimeIsCappedAtFiveMinutes(t *testing.T) {
	f := newFakeS3(t)
	s := f.store()
	key := storage.InputKey(storage.CallerID("p"), storage.SHA256Hex([]byte("c")))
	for _, ttl := range []time.Duration{time.Hour, 0, -time.Second} {
		raw, err := s.PresignGet(context.Background(), key, ttl)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(raw)
		if got := u.Query().Get("X-Amz-Expires"); got != "300" {
			t.Errorf("ttl %v: X-Amz-Expires %q, want 300", ttl, got)
		}
	}
}
