package api_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/truvity/pdf/api"
	"github.com/truvity/pdf/config"
	"github.com/truvity/pdf/errs"
	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
	"github.com/truvity/pdf/gen/truvity/pdf/v1/pdfv1connect"
	"github.com/truvity/pdf/storage"
	"github.com/truvity/pdf/toolbox"
)

func convertWith(c pdfv1connect.PdfServiceClient, sha string, o *pdfv1.ConvertOptions) (*pdfv1.Output, error) {
	r, err := c.Convert(context.Background(), connect.NewRequest(&pdfv1.ConvertRequest{InputSha256: sha, Options: o}))
	if err != nil {
		return nil, err
	}
	return r.Msg.Output, nil
}

func TestConvertImageLayouts(t *testing.T) {
	e := start(t, nil)
	toPDF := pdfv1.ConvertKind_CONVERT_KIND_IMAGE_TO_PDF
	// 40 x 60 pixels: A4 portrait when fitted, 595 x 842 when width-fitted
	// too (555 x 832.5 image, page 872.5 tall: it needs a taller page).
	img := upload(t, e.client, pngBytes(), "image/png")
	imgSum := sha(pngBytes())
	dims := func(o *pdfv1.Output) (float64, float64) {
		d, err := toolbox.PageDims(context.Background(), download(t, o))
		if err != nil || len(d) != 1 {
			t.Fatalf("%v %v", d, err)
		}
		return d[0].Width, d[0].Height
	}

	def, err := convertWith(e.client, img, &pdfv1.ConvertOptions{Kind: toPDF})
	if err != nil {
		t.Fatal(err)
	}
	// Convert consumes its input: upload it again for the next call.
	img = upload(t, e.client, pngBytes(), "image/png")
	fit, err := convertWith(e.client, img, &pdfv1.ConvertOptions{Kind: toPDF, ImageLayout: pdfv1.ImageLayout_IMAGE_LAYOUT_FIT_PAGE})
	if err != nil {
		t.Fatal(err)
	}
	// The default and an explicit fit-page are one layout, so one result.
	if def.OutputSha256 != fit.OutputSha256 {
		t.Fatalf("default and FIT_PAGE differ: %s %s", def.OutputSha256, fit.OutputSha256)
	}
	// The default keeps the key it had before layouts existed: the layout is
	// part of the digest only when it is width-fit.
	if want := storage.Digest("convert", toPDF.String(), "A4", imgSum, "test"); def.OutputSha256 != want {
		t.Fatalf("the default output key changed: %s, want %s", def.OutputSha256, want)
	}
	if w, h := dims(def); w < 594 || w > 596 || h < 841 || h > 843 {
		t.Fatalf("default is not A4: %.1f x %.1f", w, h)
	}

	img = upload(t, e.client, pngBytes(), "image/png")
	wide, err := convertWith(e.client, img, &pdfv1.ConvertOptions{Kind: toPDF, ImageLayout: pdfv1.ImageLayout_IMAGE_LAYOUT_WIDTH_FIT})
	if err != nil {
		t.Fatal(err)
	}
	// The same input, a different layout: a different output, never the
	// cached result of the other one.
	if wide.OutputSha256 == def.OutputSha256 {
		t.Fatal("width-fit and fit-page share an output key")
	}
	if want := storage.Digest("convert", toPDF.String(), "A4", imgSum, "test", "width-fit"); wide.OutputSha256 != want {
		t.Fatalf("width-fit output key: %s, want %s", wide.OutputSha256, want)
	}
	// 40 x 60 px scaled to 555 wide is 832.5 tall: page 872.5.
	if w, h := dims(wide); w < 594.99 || w > 595.01 || h < 872.49 || h > 872.51 {
		t.Fatalf("width-fit page = %.3f x %.3f, want 595 x 872.5", w, h)
	}
	// An explicit A4 changes nothing for width-fit.
	img = upload(t, e.client, pngBytes(), "image/png")
	a4 := &pdfv1.PageSize{Size: &pdfv1.PageSize_Name{Name: "A4"}}
	again, err := convertWith(e.client, img, &pdfv1.ConvertOptions{Kind: toPDF, PageSize: a4, ImageLayout: pdfv1.ImageLayout_IMAGE_LAYOUT_WIDTH_FIT})
	if err != nil || again.OutputSha256 != wide.OutputSha256 {
		t.Fatalf("width-fit with A4: %v %+v", err, again)
	}
	// And the layouts are separate cache entries: asking for fit-page again
	// does not return the width-fit result.
	img = upload(t, e.client, pngBytes(), "image/png")
	back, err := convertWith(e.client, img, &pdfv1.ConvertOptions{Kind: toPDF})
	if err != nil || back.OutputSha256 != def.OutputSha256 {
		t.Fatalf("default after width-fit: %v %+v", err, back)
	}
	if w, h := dims(back); h > 843 || w > 596 {
		t.Fatalf("the default call returned the width-fit page: %.1f x %.1f", w, h)
	}
}

func TestConvertImageLayoutRefusals(t *testing.T) {
	e := start(t, nil)
	toPDF, resize := pdfv1.ConvertKind_CONVERT_KIND_IMAGE_TO_PDF, pdfv1.ConvertKind_CONVERT_KIND_RESIZE
	img := upload(t, e.client, pngBytes(), "image/png")
	letter := &pdfv1.PageSize{Size: &pdfv1.PageSize_Name{Name: "Letter"}}
	for name, o := range map[string]*pdfv1.ConvertOptions{
		"width-fit on Letter":       {Kind: toPDF, PageSize: letter, ImageLayout: pdfv1.ImageLayout_IMAGE_LAYOUT_WIDTH_FIT},
		"layout on resize":          {Kind: resize, ImageLayout: pdfv1.ImageLayout_IMAGE_LAYOUT_WIDTH_FIT},
		"fit-page layout on resize": {Kind: resize, ImageLayout: pdfv1.ImageLayout_IMAGE_LAYOUT_FIT_PAGE},
		"unknown layout":            {Kind: toPDF, ImageLayout: pdfv1.ImageLayout(99)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := convertWith(e.client, img, o)
			wantCode(t, err, connect.CodeInvalidArgument, errs.InvalidInput)
		})
	}
}

func TestResizeAndMergeEnforceMaxPages(t *testing.T) {
	e := start(t, func(c *config.Config) { c.MaxPages = 2 })
	a := onePagePDF()
	merged, err := toolbox.Merge(context.Background(), [][]byte{a, a, a}, toolbox.PDFLimits{MaxPages: 10})
	if err != nil {
		t.Fatal(err)
	}
	three := upload(t, e.client, merged, "application/pdf")
	_, err = convertWith(e.client, three, &pdfv1.ConvertOptions{Kind: pdfv1.ConvertKind_CONVERT_KIND_RESIZE})
	wantCode(t, err, connect.CodeResourceExhausted, errs.TooLarge)

	one := upload(t, e.client, a, "application/pdf")
	_, err = e.client.Merge(context.Background(), connect.NewRequest(&pdfv1.MergeRequest{InputSha256S: []string{three, one}}))
	wantCode(t, err, connect.CodeResourceExhausted, errs.TooLarge)
	// Two pages are within the cap.
	if _, err := e.client.Merge(context.Background(), connect.NewRequest(&pdfv1.MergeRequest{InputSha256S: []string{one, one}})); err != nil {
		t.Fatal(err)
	}
}

// hangingStore blocks every read until its context ends, like an S3 read
// that never completes.
type hangingStore struct{ storage.Store }

func (hangingStore) Get(ctx context.Context, _ string, _ int64) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestConvertDeadlineIsATypedError(t *testing.T) {
	dir, err := storage.NewDir(t.TempDir(), "http://placeholder")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.FromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	// Well below the store and render timeouts: the Convert budget is what
	// ends the call.
	cfg.ConvertTimeout = 200 * time.Millisecond
	logs := &syncBuf{}
	h := api.New(api.Deps{
		Engine: &fakeEngine{}, Store: hangingStore{dir}, Config: cfg, Logger: newLogger(logs), Version: "test",
		Fonts:  &toolbox.Lazy{Paths: toolbox.DefaultFontFiles()},
		Caller: func(http.Header) (string, error) { return storage.CallerID("caller"), nil },
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	dir.SetBase(srv.URL)
	client := pdfv1connect.NewPdfServiceClient(srv.Client(), srv.URL)

	start := time.Now()
	_, err = convertWith(client, strings.Repeat("a", 64), &pdfv1.ConvertOptions{Kind: pdfv1.ConvertKind_CONVERT_KIND_IMAGE_TO_PDF})
	wantCode(t, err, connect.CodeDeadlineExceeded, errs.Timeout)
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the call took %v for a 200ms budget", took)
	}
	// The call is logged with its outcome, so the metric records it.
	if line := logs.String(); !strings.Contains(line, "DEADLINE_EXCEEDED") || !strings.Contains(line, `"pdf.outcome":"error"`) {
		t.Fatalf("log: %s", line)
	}
}

func TestWithDeadlineReturnsWhenTheWorkIgnoresTheContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	_, err := api.WithDeadline(ctx, func(context.Context) {}, func() ([]byte, error) {
		<-release // a decoder that never looks at the context
		return []byte("late"), nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || errs.CodeOf(err) != errs.Timeout {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("did not return at the deadline")
	}
	// Work that finishes in time returns its result.
	out, err := api.WithDeadline(context.Background(), func(context.Context) {}, func() ([]byte, error) { return []byte("ok"), nil })
	if err != nil || string(out) != "ok" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestWithDeadlineContainsAPanic(t *testing.T) {
	var logged bool
	out, err := api.WithDeadline(context.Background(), func(context.Context) { logged = true }, func() ([]byte, error) {
		panic("decoder blew up on document content")
	})
	// The goroutine's panic would have killed the test process; it is an
	// Internal error instead, and its value is not in the message.
	if out != nil || errs.CodeOf(err) != errs.Internal {
		t.Fatalf("out %q, err %v", out, err)
	}
	if strings.Contains(err.Error(), "document content") {
		t.Fatalf("the panic value leaked: %v", err)
	}
	if !logged {
		t.Fatal("the panic was not logged")
	}
}
