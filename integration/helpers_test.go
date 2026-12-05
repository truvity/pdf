//go:build integration

package integration_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"

	"github.com/truvity/pdf/api"
	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
	"github.com/truvity/pdf/gen/truvity/pdf/v1/pdfv1connect"
	"github.com/truvity/pdf/internal/app"
	"github.com/truvity/pdf/internal/imgdiff"
	"github.com/truvity/pdf/toolbox"
)

// syncBuffer is a bytes.Buffer safe for the server's goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// server is the real service with a real Chromium behind it and the local
// directory store, spoken to with a Connect client.
type server struct {
	*httptest.Server
	client pdfv1connect.PdfServiceClient
	logs   *syncBuffer
}

// startServer starts the API on a loopback port. The directory store issues
// URLs against that port, so the whole upload, render, download flow runs
// locally exactly as it does against S3.
func startServer(t *testing.T, overrides map[string]string, opts ...connect.ClientOption) *server {
	t.Helper()
	env := map[string]string{
		"PDF_MAX_PAGES":      "8",
		"PDF_RENDER_TIMEOUT": "20s",
		"PDF_NO_SANDBOX":     os.Getenv("PDF_NO_SANDBOX"),
		"CHROMIUM_PATH":      os.Getenv("CHROMIUM_PATH"),
		"PDF_STORE_DIR":      t.TempDir(),
		"PDF_LOG_LEVEL":      "debug",
		"PDF_FONT_FILES":     strings.Join(formFonts(), ","),
		// Part of what makes the goldens independent of the host.
		"PDF_CHROMIUM_FLAGS": "--font-render-hinting=none",
	}
	for k, v := range overrides {
		env[k] = v
	}
	logs := &syncBuffer{}
	a, err := app.New(func(k string) string { return env[k] }, logs)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Handler)
	a.Dir.SetBase(srv.URL)
	t.Cleanup(func() {
		srv.Close()
		_ = a.Close()
	})
	return &server{
		Server: srv,
		client: pdfv1connect.NewPdfServiceClient(srv.Client(), srv.URL, opts...),
		logs:   logs,
	}
}

func truncate(b []byte) string {
	if len(b) > 400 {
		return string(b[:400]) + "…"
	}
	return string(b)
}

func sha(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func pageName(n string) *pdfv1.PageSize {
	return &pdfv1.PageSize{Size: &pdfv1.PageSize_Name{Name: n}}
}

func pageCustom(w, h string) *pdfv1.PageSize {
	return &pdfv1.PageSize{Size: &pdfv1.PageSize_Custom{Custom: &pdfv1.CustomPageSize{Width: w, Height: h}}}
}

// code is the Connect code of err, or 0 for nil.
func code(err error) connect.Code {
	if err == nil {
		return 0
	}
	return connect.CodeOf(err)
}

// ownCode is the service's own error code (InvalidInput, Timeout, ...).
func ownCode(err error) string {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Meta().Get(api.ErrorCodeHeader)
	}
	return ""
}

// renderHTML renders a small document through RenderInline.
func renderHTML(c pdfv1connect.PdfServiceClient, html string, o *pdfv1.RenderOptions) (*pdfv1.Output, error) {
	r, err := c.RenderInline(context.Background(), connect.NewRequest(&pdfv1.RenderInlineRequest{Bundle: []byte(html), Options: o}))
	if err != nil {
		return nil, err
	}
	return r.Msg.Output, nil
}

// mustRender renders a document and downloads the PDF.
func mustRender(t *testing.T, c pdfv1connect.PdfServiceClient, html string, o *pdfv1.RenderOptions) (*pdfv1.Output, []byte) {
	t.Helper()
	out, err := renderHTML(c, html, o)
	if err != nil {
		t.Fatalf("RenderInline: %v", err)
	}
	return out, fetchPDF(t, out)
}

// upload registers data with CreateInput and PUTs it to the pre-signed URL,
// as a client must. It returns the hash to name the input by.
func upload(t *testing.T, c pdfv1connect.PdfServiceClient, data []byte, contentType string) string {
	t.Helper()
	h := sha(data)
	resp, err := c.CreateInput(context.Background(), connect.NewRequest(&pdfv1.CreateInputRequest{
		Sha256: h, Size: int64(len(data)), ContentType: contentType,
	}))
	if err != nil {
		t.Fatalf("CreateInput: %v", err)
	}
	if resp.Msg.Exists {
		return h
	}
	req, err := http.NewRequest(http.MethodPut, resp.Msg.UploadUrl, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range resp.Msg.UploadHeaders {
		if !strings.EqualFold(k, "Content-Length") {
			req.Header.Set(k, v)
		}
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	body, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if r.StatusCode/100 != 2 {
		t.Fatalf("upload: %d %s", r.StatusCode, truncate(body))
	}
	return h
}

// fetchPDF downloads an output from its pre-signed URL.
func fetchPDF(t *testing.T, out *pdfv1.Output) []byte {
	t.Helper()
	resp, err := http.Get(out.DownloadUrl)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !toolbox.IsPDF(b) {
		t.Fatalf("download: %d %s", resp.StatusCode, truncate(b))
	}
	if int64(len(b)) != out.Size {
		t.Fatalf("the response says %d bytes, the download has %d", out.Size, len(b))
	}
	return b
}

// renderZip uploads a bundle and renders it.
func renderZip(t *testing.T, c pdfv1connect.PdfServiceClient, zipBytes []byte, o *pdfv1.RenderOptions) (*pdfv1.Output, error) {
	t.Helper()
	h := upload(t, c, zipBytes, "application/zip")
	r, err := c.Render(context.Background(), connect.NewRequest(&pdfv1.RenderRequest{InputSha256: h, Options: o}))
	if err != nil {
		return nil, err
	}
	return r.Msg.Output, nil
}

// canary is a loopback server that must never be contacted by a page.
type canary struct {
	*httptest.Server
	hits atomic.Int32
}

func newCanary(t *testing.T) *canary {
	t.Helper()
	c := &canary{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c.hits.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write([]byte("reached"))
	}))
	t.Cleanup(c.Close)
	return c
}

// zipDir zips a directory the way a client would build a bundle.
func zipDir(t *testing.T, dir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		w, err := zw.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipFiles(t *testing.T, files map[string]string) []byte {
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
	_ = zw.Close()
	return buf.Bytes()
}

func requireTool(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("%s is required for the integration tests (it comes from devbox): %v", name, err)
	}
	return p
}

func writeTemp(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// pdfText extracts the text of pages first..last with pdftotext.
func pdfText(t *testing.T, pdf []byte, first, last int) string {
	t.Helper()
	tool := requireTool(t, "pdftotext")
	in := writeTemp(t, "in.pdf", pdf)
	out, err := exec.Command(tool, "-enc", "UTF-8", "-f", fmt.Sprint(first), "-l", fmt.Sprint(last), in, "-").Output()
	if err != nil {
		t.Fatalf("pdftotext: %v", err)
	}
	return string(out)
}

// squash removes all whitespace, which pdftotext places differently from
// the source depending on layout and script.
func squash(s string) string {
	return strings.Join(strings.Fields(s), "")
}

// rasterize renders one page at 50 dpi with pdftoppm.
func rasterize(t *testing.T, pdf []byte, page int) image.Image {
	t.Helper()
	tool := requireTool(t, "pdftoppm")
	in := writeTemp(t, "in.pdf", pdf)
	prefix := filepath.Join(t.TempDir(), "page")
	if out, err := exec.Command(tool, "-r", "50", "-png", "-singlefile", "-f", fmt.Sprint(page), "-l", fmt.Sprint(page), in, prefix).CombinedOutput(); err != nil {
		t.Fatalf("pdftoppm: %v\n%s", err, out)
	}
	img, err := imgdiff.Load(prefix + ".png")
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// assertGolden compares img with testdata/golden/<name>.png. With
// UPDATE_GOLDEN=1 it writes the golden instead. A failing comparison leaves
// <name>.actual.png and <name>.diff.png beside the golden (git-ignored).
func assertGolden(t *testing.T, name string, img image.Image) {
	t.Helper()
	golden := filepath.Join("..", "testdata", "golden", name+".png")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := imgdiff.Save(golden, img); err != nil {
			t.Fatal(err)
		}
		t.Logf("golden %s written", golden)
		return
	}
	want, err := imgdiff.Load(golden)
	if err != nil {
		t.Fatalf("golden %s: %v (run UPDATE_GOLDEN=1 just integration)", golden, err)
	}
	res, err := imgdiff.Compare(img, want, imgdiff.Options{})
	if err != nil || !res.OK(imgdiff.Options{}) {
		actual := strings.TrimSuffix(golden, ".png") + ".actual.png"
		_ = imgdiff.Save(actual, img)
		if res.Diff != nil {
			_ = imgdiff.Save(strings.TrimSuffix(golden, ".png")+".diff.png", res.Diff)
		}
		t.Fatalf("page differs from golden %s: %.3f%% of pixels differ (limit 0.5%%), err=%v; see %s", name, res.Ratio*100, err, actual)
	}
}

func pageSizes(t *testing.T, pdf []byte) [][2]float64 {
	t.Helper()
	dims, err := toolbox.PageDims(context.Background(), pdf)
	if err != nil {
		t.Fatal(err)
	}
	out := make([][2]float64, len(dims))
	for i, d := range dims {
		out[i] = [2]float64{d.Width, d.Height}
	}
	return out
}

func approx(a, b, tol float64) bool { return a-b <= tol && b-a <= tol }

func assertSize(t *testing.T, got [2]float64, wantW, wantH float64) {
	t.Helper()
	if !approx(got[0], wantW, 1.5) || !approx(got[1], wantH, 1.5) {
		t.Fatalf("page is %.1f x %.1f pt, want %.1f x %.1f", got[0], got[1], wantW, wantH)
	}
}
