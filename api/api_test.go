package api_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"

	"github.com/truvity/pdf/api"
	"github.com/truvity/pdf/config"
	"github.com/truvity/pdf/engine"
	"github.com/truvity/pdf/errs"
	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
	"github.com/truvity/pdf/gen/truvity/pdf/v1/pdfv1connect"
	"github.com/truvity/pdf/storage"
	"github.com/truvity/pdf/telemetry"
	"github.com/truvity/pdf/toolbox"
)

// fakeEngine counts renders and returns a real one-page PDF.
type fakeEngine struct {
	mu     sync.Mutex
	calls  atomic.Int32
	got    []engine.Request
	result func() (*engine.Result, error)
}

func (f *fakeEngine) Render(_ context.Context, r engine.Request) (*engine.Result, error) {
	f.calls.Add(1)
	f.mu.Lock()
	f.got = append(f.got, r)
	f.mu.Unlock()
	if f.result != nil {
		return f.result()
	}
	return &engine.Result{PDF: onePagePDF(), Pages: 1, Blocked: 2, BlockedHosts: []string{"example.com"}}, nil
}
func (f *fakeEngine) Close() error { return nil }

func pngBytes() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 40, 60))
	for y := range 60 {
		for x := range 40 {
			img.Set(x, y, color.NRGBA{R: uint8(x * 6), G: uint8(y * 4), B: 90, A: 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func onePagePDF() []byte {
	p, err := toolbox.ImageToPDF(context.Background(), pngBytes(), toolbox.A4, toolbox.ImageLimits{})
	if err != nil {
		panic(err)
	}
	return p
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type env struct {
	srv    *httptest.Server
	client pdfv1connect.PdfServiceClient
	eng    *fakeEngine
	store  *storage.Dir
	cfg    config.Config
	logs   *syncBuf
}

// start serves the real handler over a loopback port with the directory
// store. Callers are told apart by the X-Test-Caller header.
func start(t *testing.T, mutate func(*config.Config), opts ...connect.ClientOption) *env {
	t.Helper()
	return startWith(t, mutate, nil, opts...)
}

// startWith is start with telemetry (nil: none).
func startWith(t *testing.T, mutate func(*config.Config), tel *telemetry.Telemetry, opts ...connect.ClientOption) *env {
	t.Helper()
	cfg, err := config.FromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxMergeInputs = 3
	if mutate != nil {
		mutate(&cfg)
	}
	dir, err := storage.NewDir(t.TempDir(), "http://placeholder")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{eng: &fakeEngine{}, store: dir, cfg: cfg, logs: &syncBuf{}}
	logger := newLogger(e.logs)
	h := api.New(api.Deps{
		Engine: e.eng, Store: telemetry.WrapStore(dir, tel), Config: cfg, Logger: logger, Version: "test", Telemetry: tel,
		Fonts: &toolbox.Lazy{Paths: toolbox.DefaultFontFiles()},
		Caller: func(h http.Header) (string, error) {
			return storage.CallerID("caller-" + h.Get("X-Test-Caller")), nil
		},
	})
	e.srv = httptest.NewServer(h)
	t.Cleanup(e.srv.Close)
	dir.SetBase(e.srv.URL)
	e.client = pdfv1connect.NewPdfServiceClient(e.srv.Client(), e.srv.URL, opts...)
	return e
}

func (e *env) as(who string) pdfv1connect.PdfServiceClient {
	return pdfv1connect.NewPdfServiceClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.Header.Set("X-Test-Caller", who)
		return e.srv.Client().Transport.RoundTrip(r)
	})}, e.srv.URL)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func sha(b []byte) string { return storage.SHA256Hex(b) }

// upload registers data and PUTs it to the URL the service returned.
func upload(t *testing.T, c pdfv1connect.PdfServiceClient, data []byte, ctype string) string {
	t.Helper()
	h := sha(data)
	resp, err := c.CreateInput(context.Background(), connect.NewRequest(&pdfv1.CreateInputRequest{
		Sha256: h, Size: int64(len(data)), ContentType: ctype,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Msg.Exists {
		return h
	}
	req, _ := http.NewRequest(http.MethodPut, resp.Msg.UploadUrl, bytes.NewReader(data))
	for k, v := range resp.Msg.UploadHeaders {
		if !strings.EqualFold(k, "Content-Length") {
			req.Header.Set(k, v)
		}
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("upload: %d", r.StatusCode)
	}
	return h
}

func download(t *testing.T, o *pdfv1.Output) []byte {
	t.Helper()
	resp, err := http.Get(o.DownloadUrl)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !toolbox.IsPDF(b) {
		t.Fatalf("download: %d %q", resp.StatusCode, b[:min(len(b), 40)])
	}
	return b
}

// inline calls RenderInline.
func inline(c pdfv1connect.PdfServiceClient, bundle string, o *pdfv1.RenderOptions) (*connect.Response[pdfv1.RenderInlineResponse], error) {
	return c.RenderInline(context.Background(), connect.NewRequest(&pdfv1.RenderInlineRequest{Bundle: []byte(bundle), Options: o}))
}

func render(c pdfv1connect.PdfServiceClient, h string, o *pdfv1.RenderOptions) (*pdfv1.Output, error) {
	r, err := c.Render(context.Background(), connect.NewRequest(&pdfv1.RenderRequest{InputSha256: h, Options: o}))
	if err != nil {
		return nil, err
	}
	return r.Msg.Output, nil
}

// wantCode asserts the Connect code and the service's own error code.
func wantCode(t *testing.T, err error, code connect.Code, own errs.Code) {
	t.Helper()
	var ce *connect.Error
	if !errors.As(err, &ce) {
		t.Fatalf("want a connect error, got %v", err)
	}
	if ce.Code() != code || ce.Meta().Get(api.ErrorCodeHeader) != string(own) {
		t.Fatalf("got %v / %q, want %v / %q (%v)", ce.Code(), ce.Meta().Get(api.ErrorCodeHeader), code, own, err)
	}
}

func TestUploadRenderDownloadFlow(t *testing.T) {
	e := start(t, nil)
	html := []byte("<!doctype html><h1>secret-document-text</h1>")
	h := upload(t, e.client, html, "text/html")

	out, err := render(e.client, h, &pdfv1.RenderOptions{PageSize: &pdfv1.PageSize{Size: &pdfv1.PageSize_Name{Name: "Letter"}}})
	if err != nil {
		t.Fatal(err)
	}
	if out.PageCount != 1 || out.Size == 0 || len(out.OutputSha256) != 64 || out.ExpiresAt == nil {
		t.Fatalf("output: %+v", out)
	}
	if out.Stats == nil || out.Stats.BlockedRequests != 2 || out.Stats.BlockedHosts[0] != "example.com" {
		t.Fatalf("stats: %+v", out.Stats)
	}
	if int64(len(download(t, out))) != out.Size {
		t.Fatal("size does not match the download")
	}
	if e.eng.calls.Load() != 1 {
		t.Fatalf("engine calls %d", e.eng.calls.Load())
	}
	// The engine saw the document and the resolved options.
	f, ok := e.eng.got[0].Bundle.Lookup("/" + e.eng.got[0].Bundle.Entry())
	if !ok || !strings.Contains(string(f.Data), "secret-document-text") {
		t.Fatalf("engine input %q", f.Data)
	}
	if e.eng.got[0].Options.PageSize.Name != "Letter" {
		t.Fatalf("options not passed: %+v", e.eng.got[0].Options)
	}
	// The input was consumed: it has to be uploaded again.
	again, err := e.client.CreateInput(context.Background(), connect.NewRequest(&pdfv1.CreateInputRequest{
		Sha256: h, Size: int64(len(html)), ContentType: "text/html",
	}))
	if err != nil || again.Msg.Exists {
		t.Fatalf("input should be gone after rendering: %v %+v", err, again)
	}
}

func TestRenderIsIdempotent(t *testing.T) {
	e := start(t, nil)
	h := upload(t, e.client, []byte("<p>x</p>"), "text/html")
	opts := &pdfv1.RenderOptions{Landscape: true}
	first, err := render(e.client, h, opts)
	if err != nil {
		t.Fatal(err)
	}
	// The input is gone now. Asking again must still work, from the output
	// alone, without rendering, with the same identifier and a fresh URL.
	second, err := render(e.client, h, opts)
	if err != nil {
		t.Fatalf("repeat: %v", err)
	}
	if second.OutputSha256 != first.OutputSha256 || second.PageCount != first.PageCount || second.Size != first.Size {
		t.Fatalf("not the same output: %+v vs %+v", first, second)
	}
	if second.Stats != nil {
		t.Fatal("a cached answer must not claim render stats")
	}
	if e.eng.calls.Load() != 1 {
		t.Fatalf("rendered %d times", e.eng.calls.Load())
	}
	download(t, second)
}

func TestOutputIdentityFollowsInputOptionsAndVersion(t *testing.T) {
	e := start(t, nil)
	h := upload(t, e.client, []byte("<p>a</p>"), "text/html")
	a, _ := inline(e.client, "<p>a</p>", nil)
	// Equivalent spellings of the defaults are the same output.
	same, _ := inline(e.client, "<p>a</p>", &pdfv1.RenderOptions{
		PageSize: &pdfv1.PageSize{Size: &pdfv1.PageSize_Name{Name: "a4"}},
		Margin:   &pdfv1.Margin{Top: "10mm"}, Scale: 1, Media: "print",
	})
	other, _ := inline(e.client, "<p>a</p>", &pdfv1.RenderOptions{Landscape: true})
	diffDoc, _ := inline(e.client, "<p>b</p>", nil)
	if a == nil || same == nil || other == nil || diffDoc == nil {
		t.Fatal("render failed")
	}
	id := func(r *connect.Response[pdfv1.RenderInlineResponse]) string { return r.Msg.Output.OutputSha256 }
	if id(a) != id(same) {
		t.Error("equivalent options produced different outputs")
	}
	if id(a) == id(other) || id(a) == id(diffDoc) {
		t.Error("different options or documents share an output")
	}
	// The same bytes uploaded then rendered are the same output as inline.
	viaUpload, err := render(e.client, h, nil)
	if err != nil || viaUpload.OutputSha256 != id(a) {
		t.Fatalf("upload and inline differ: %v", err)
	}
	if e.eng.calls.Load() != 3 {
		t.Fatalf("engine calls %d, want 3 (a, landscape, b)", e.eng.calls.Load())
	}
}

func TestCreateInputValidation(t *testing.T) {
	e := start(t, func(c *config.Config) { c.MaxInputBytes = 1000 })
	good := sha([]byte("x"))
	for name, req := range map[string]*pdfv1.CreateInputRequest{
		"short hash":    {Sha256: good[:10], Size: 1, ContentType: "text/html"},
		"upper hash":    {Sha256: strings.ToUpper(good), Size: 1, ContentType: "text/html"},
		"zero size":     {Sha256: good, Size: 0, ContentType: "text/html"},
		"negative size": {Sha256: good, Size: -5, ContentType: "text/html"},
		"unknown type":  {Sha256: good, Size: 1, ContentType: "application/x-sh"},
		"missing type":  {Sha256: good, Size: 1},
	} {
		_, err := e.client.CreateInput(context.Background(), connect.NewRequest(req))
		wantCode(t, err, connect.CodeInvalidArgument, errs.InvalidInput)
		_ = name
	}
	_, err := e.client.CreateInput(context.Background(), connect.NewRequest(&pdfv1.CreateInputRequest{Sha256: good, Size: 1001, ContentType: "text/html"}))
	wantCode(t, err, connect.CodeResourceExhausted, errs.TooLarge)
}

func TestMissingInputIsNotFound(t *testing.T) {
	e := start(t, nil)
	_, err := render(e.client, sha([]byte("never uploaded")), nil)
	wantCode(t, err, connect.CodeNotFound, errs.NotFound)
	if e.eng.calls.Load() != 0 {
		t.Fatal("rendered something that was never uploaded")
	}
}

func TestChecksumMismatchIsFailedPrecondition(t *testing.T) {
	e := start(t, nil)
	// Damage the store: bytes under a name they do not hash to.
	caller := storage.CallerID("caller-")
	h := sha([]byte("<p>claimed</p>"))
	if _, err := e.store.Put(context.Background(), storage.InputKey(caller, h), []byte("<p>other</p>"), 0); err != nil {
		t.Fatal(err)
	}
	_, err := render(e.client, h, nil)
	wantCode(t, err, connect.CodeFailedPrecondition, errs.ChecksumMismatch)
	if _, ok, _ := e.store.Head(context.Background(), storage.InputKey(caller, h)); ok {
		t.Fatal("the damaged object was kept")
	}
	if e.eng.calls.Load() != 0 {
		t.Fatal("rendered damaged input")
	}
}

func TestCallersAreSeparated(t *testing.T) {
	e := start(t, nil)
	alice, bob := e.as("alice"), e.as("bob")
	h := upload(t, alice, []byte("<p>alice's</p>"), "text/html")
	_, err := render(bob, h, nil)
	wantCode(t, err, connect.CodeNotFound, errs.NotFound)

	// Bob uploading the same bytes is his own object, and the outputs differ.
	hb := upload(t, bob, []byte("<p>alice's</p>"), "text/html")
	oa, err := render(alice, h, nil)
	if err != nil {
		t.Fatal(err)
	}
	ob, err := render(bob, hb, nil)
	if err != nil {
		t.Fatal(err)
	}
	if oa.DownloadUrl == ob.DownloadUrl || e.eng.calls.Load() != 2 {
		t.Fatal("callers share an output")
	}
}

func TestRenderInline(t *testing.T) {
	e := start(t, func(c *config.Config) { c.MaxInlineBytes = 64 })
	out, err := e.client.RenderInline(context.Background(), connect.NewRequest(&pdfv1.RenderInlineRequest{Bundle: []byte("<p>small</p>")}))
	if err != nil {
		t.Fatal(err)
	}
	download(t, out.Msg.Output)
	_, err = e.client.RenderInline(context.Background(), connect.NewRequest(&pdfv1.RenderInlineRequest{Bundle: bytes.Repeat([]byte("a"), 65)}))
	wantCode(t, err, connect.CodeResourceExhausted, errs.TooLarge)
	_, err = e.client.RenderInline(context.Background(), connect.NewRequest(&pdfv1.RenderInlineRequest{}))
	wantCode(t, err, connect.CodeInvalidArgument, errs.InvalidInput)
}

func TestConcurrentIdenticalRendersAgree(t *testing.T) {
	e := start(t, nil)
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := e.client.RenderInline(context.Background(), connect.NewRequest(&pdfv1.RenderInlineRequest{Bundle: []byte("<p>race</p>")}))
			if err != nil {
				t.Error(err)
				return
			}
			ids <- r.Msg.Output.OutputSha256
			download(t, r.Msg.Output)
		}()
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		seen[id] = true
	}
	if len(seen) != 1 {
		t.Fatalf("%d different outputs for one request", len(seen))
	}
}

func TestEngineErrorsMapToConnectCodes(t *testing.T) {
	cases := []struct {
		err  error
		code connect.Code
		own  errs.Code
	}{
		{errs.TooBig("the document has more than 8 pages"), connect.CodeResourceExhausted, errs.TooLarge},
		{errs.New(errs.Timeout, "the render timed out"), connect.CodeDeadlineExceeded, errs.Timeout},
		{context.DeadlineExceeded, connect.CodeDeadlineExceeded, errs.Timeout},
		{errs.Invalid("bad"), connect.CodeInvalidArgument, errs.InvalidInput},
		{errs.New(errs.UnsupportedType, "no"), connect.CodeInvalidArgument, errs.UnsupportedType},
	}
	for _, c := range cases {
		e := start(t, nil)
		e.eng.result = func() (*engine.Result, error) { return nil, c.err }
		_, err := e.client.RenderInline(context.Background(), connect.NewRequest(&pdfv1.RenderInlineRequest{Bundle: []byte("<p>x</p>")}))
		var ce *connect.Error
		if !errors.As(err, &ce) || ce.Code() != c.code {
			t.Errorf("%v: got %v, want %v", c.err, err, c.code)
		}
	}
	// An untyped failure is Internal and says nothing about its cause.
	e := start(t, nil)
	e.eng.result = func() (*engine.Result, error) { return nil, errors.New("chromium crashed at /secret/path") }
	_, err := e.client.RenderInline(context.Background(), connect.NewRequest(&pdfv1.RenderInlineRequest{Bundle: []byte("<p>x</p>")}))
	wantCode(t, err, connect.CodeInternal, errs.Internal)
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("leaked the cause: %v", err)
	}
}

func TestBadOptionsAreRefusedBeforeRendering(t *testing.T) {
	e := start(t, nil)
	for name, o := range map[string]*pdfv1.RenderOptions{
		"page size": {PageSize: &pdfv1.PageSize{Size: &pdfv1.PageSize_Name{Name: "A0"}}},
		"scale":     {Scale: 5},
		"media":     {Media: "tv"},
		"margin":    {Margin: &pdfv1.Margin{Top: "10"}},
	} {
		_, err := e.client.RenderInline(context.Background(), connect.NewRequest(&pdfv1.RenderInlineRequest{Bundle: []byte("<p>x</p>"), Options: o}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := inline(e.client, "<p>x</p>", &pdfv1.RenderOptions{Entry: "a.html"})
	wantCode(t, err, connect.CodeInvalidArgument, errs.InvalidInput)
	if e.eng.calls.Load() != 0 {
		t.Fatal("rendered with bad options")
	}
}

func TestConvert(t *testing.T) {
	e := start(t, nil)
	img := upload(t, e.client, pngBytes(), "image/png")
	conv := func(h string, k pdfv1.ConvertKind, size *pdfv1.PageSize) (*pdfv1.Output, error) {
		r, err := e.client.Convert(context.Background(), connect.NewRequest(&pdfv1.ConvertRequest{
			InputSha256: h, Options: &pdfv1.ConvertOptions{Kind: k, PageSize: size},
		}))
		if err != nil {
			return nil, err
		}
		return r.Msg.Output, nil
	}
	out, err := conv(img, pdfv1.ConvertKind_CONVERT_KIND_IMAGE_TO_PDF, nil)
	if err != nil || out.PageCount != 1 {
		t.Fatalf("image to pdf: %v %+v", err, out)
	}
	pdf := download(t, out)

	pdfHash := upload(t, e.client, pdf, "application/pdf")
	letter := &pdfv1.PageSize{Size: &pdfv1.PageSize_Name{Name: "Letter"}}
	rs, err := conv(pdfHash, pdfv1.ConvertKind_CONVERT_KIND_RESIZE, letter)
	if err != nil {
		t.Fatal(err)
	}
	dims, _ := toolbox.PageDims(context.Background(), download(t, rs))
	if len(dims) != 1 || dims[0].Width < 610 || dims[0].Width > 614 {
		t.Fatalf("not Letter: %+v", dims)
	}

	_, err = conv(img, pdfv1.ConvertKind_CONVERT_KIND_UNSPECIFIED, nil)
	wantCode(t, err, connect.CodeInvalidArgument, errs.InvalidInput)
	custom := &pdfv1.PageSize{Size: &pdfv1.PageSize_Custom{Custom: &pdfv1.CustomPageSize{Width: "1in", Height: "1in"}}}
	_, err = conv(img, pdfv1.ConvertKind_CONVERT_KIND_RESIZE, custom)
	wantCode(t, err, connect.CodeInvalidArgument, errs.InvalidInput)
}

func TestMerge(t *testing.T) {
	e := start(t, nil)
	a := onePagePDF()
	h1 := upload(t, e.client, a, "application/pdf")
	merge := func(h ...string) (*pdfv1.Output, error) {
		r, err := e.client.Merge(context.Background(), connect.NewRequest(&pdfv1.MergeRequest{InputSha256S: h}))
		if err != nil {
			return nil, err
		}
		return r.Msg.Output, nil
	}
	out, err := merge(h1, h1)
	if err != nil || out.PageCount != 2 {
		t.Fatalf("merge: %v %+v", err, out)
	}
	n, _ := toolbox.PageCount(context.Background(), download(t, out))
	if n != 2 {
		t.Fatalf("merged PDF has %d pages", n)
	}
	// Idempotent even though the inputs were consumed.
	again, err := merge(h1, h1)
	if err != nil || again.OutputSha256 != out.OutputSha256 {
		t.Fatalf("repeat: %v", err)
	}

	_, err = merge()
	wantCode(t, err, connect.CodeInvalidArgument, errs.InvalidInput)
	_, err = merge(h1, h1, h1, h1)
	wantCode(t, err, connect.CodeResourceExhausted, errs.TooLarge)
	_, err = merge("nope")
	wantCode(t, err, connect.CodeInvalidArgument, errs.InvalidInput)
	_, err = merge(sha([]byte("missing")))
	wantCode(t, err, connect.CodeNotFound, errs.NotFound)

	// Order matters.
	h2 := upload(t, e.client, append(append([]byte{}, a...), '\n'), "application/pdf")
	h1 = upload(t, e.client, a, "application/pdf")
	ab, err1 := merge(h1, h2)
	h1 = upload(t, e.client, a, "application/pdf")
	h2 = upload(t, e.client, append(append([]byte{}, a...), '\n'), "application/pdf")
	ba, err2 := merge(h2, h1)
	if err1 != nil || err2 != nil || ab.OutputSha256 == ba.OutputSha256 {
		t.Fatalf("merge order is not part of the identity: %v %v", err1, err2)
	}
}

func TestJSONCodecAndHTTP1(t *testing.T) {
	e := start(t, nil, connect.WithProtoJSON())
	out, err := e.client.RenderInline(context.Background(), connect.NewRequest(&pdfv1.RenderInlineRequest{Bundle: []byte("<p>json</p>")}))
	if err != nil {
		t.Fatal(err)
	}
	download(t, out.Msg.Output)

	// What curl sends.
	resp, err := http.Post(e.srv.URL+"/truvity.pdf.v1.PdfService/RenderInline", "application/json",
		strings.NewReader(`{"bundle":"PHA+Y3VybDwvcD4="}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || resp.ProtoMajor != 1 || !strings.Contains(string(body), `"downloadUrl"`) || !strings.Contains(string(body), `"outputSha256"`) {
		t.Fatalf("curl-style call: %d HTTP/%d %s", resp.StatusCode, resp.ProtoMajor, body)
	}
}

func TestHealthzAndRouting(t *testing.T) {
	e := start(t, nil)
	resp, _ := http.Get(e.srv.URL + "/healthz")
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "ok") || resp.Header.Get("X-Request-Id") == "" {
		t.Fatalf("healthz: %d %s", resp.StatusCode, b)
	}
	resp, _ = http.Post(e.srv.URL+"/healthz", "text/plain", nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /healthz: %d", resp.StatusCode)
	}
	resp, _ = http.Get(e.srv.URL + "/v1/render")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("old REST route: %d", resp.StatusCode)
	}
	if e.eng.calls.Load() != 0 {
		t.Fatal("healthz started a render")
	}
}

func TestRequestIDIsKeptOrGenerated(t *testing.T) {
	e := start(t, nil)
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/healthz", nil)
	req.Header.Set("X-Request-Id", "caller-supplied-id-1")
	resp, _ := http.DefaultClient.Do(req)
	_ = resp.Body.Close()
	if resp.Header.Get("X-Request-Id") != "caller-supplied-id-1" {
		t.Fatal("id not kept")
	}
	req.Header.Set("X-Request-Id", "bad id\x01")
	req2, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/healthz", nil)
	req2.Header.Set("X-Request-Id", "x")
	resp, _ = http.DefaultClient.Do(req2)
	_ = resp.Body.Close()
	if id := resp.Header.Get("X-Request-Id"); len(id) != 24 {
		t.Fatalf("generated id %q", id)
	}
}

func TestLogsCarryNoContent(t *testing.T) {
	e := start(t, nil)
	html := []byte("<p>very-private-sentence</p>")
	h := upload(t, e.client, html, "text/html")
	out, _ := render(e.client, h, nil)
	_, _ = render(e.client, sha([]byte("missing")), nil)
	logs := e.logs.String()
	if !strings.Contains(logs, "RenderInline") && !strings.Contains(logs, "Render") {
		t.Fatalf("no call lines: %q", logs)
	}
	for _, secret := range []string{"very-private-sentence", h, out.OutputSha256, "X-Amz", "sig=", "/v1/objects/"} {
		if strings.Contains(logs, secret) {
			t.Errorf("logs contain %q", secret)
		}
	}
}
