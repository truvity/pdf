//go:build integration

package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
)

const reportDir = "../testdata/fixtures/report"

const (
	headerTemplate = `<div style="font-size:8px;width:100%;text-align:center;color:#555"><span class="title"></span></div>`
	footerTemplate = `<div style="font-size:9px;width:100%;text-align:center;color:#555"><span class="pageNumber"></span> / <span class="totalPages"></span></div>`
)

// TestReportBundle renders the multi-page fixture from a zip: upload with a
// pre-signed PUT, Render by hash, download from the pre-signed GET. This is
// the whole path a deployment uses.
func TestReportBundle(t *testing.T) {
	srv := startServer(t, nil)

	out, err := renderZip(t, srv.client, zipDir(t, reportDir), &pdfv1.RenderOptions{
		PageSize:       pageName("A4"),
		Margin:         &pdfv1.Margin{Top: "20mm", Bottom: "20mm", Left: "15mm", Right: "15mm"},
		HeaderTemplate: headerTemplate,
		FooterTemplate: footerTemplate,
		Ready:          &pdfv1.Ready{Selector: "body"},
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	pdf := fetchPDF(t, out)

	pages := int(out.PageCount)
	if pages < 3 {
		t.Fatalf("the fixture should span at least 3 pages, got %d", pages)
	}
	sizes := pageSizes(t, pdf)
	if len(sizes) != pages {
		t.Fatalf("response says %d pages, the PDF has %d", pages, len(sizes))
	}
	for i, s := range sizes {
		t.Logf("page %d: %.1f x %.1f", i+1, s[0], s[1])
		assertSize(t, s, 595.3, 841.9) // A4
	}
	if out.Stats == nil || out.Stats.BlockedRequests != 0 || out.Stats.MissingFiles != 0 {
		t.Fatalf("the bundle's own files must load without a block or a miss: %v", out.Stats)
	}

	// Text of the whole document: every script, the content, the table.
	all := squash(pdfText(t, pdf, 1, pages))
	for _, want := range []string{
		"Quarterlyreport",
		"Съешьжеещёэтихмягкихфранцузскихбулок", // Cyrillic
		"Ξεσκεπάζωτηνψυχοφθόραβδελυγμία",       // Greek
		"こんにちは世界",       // Japanese (kana + kanji)
		"你好这是一个测试文档",    // Chinese
		"漢字",            // kanji
		"Itemnumber100", // the last table row
		"Offlinerenderer:nothingheremaytouchthenetwork", // text next to the chart
	} {
		if !strings.Contains(all, want) {
			t.Errorf("text lacks %q", want)
		}
	}

	// The table header repeats on every page that carries table rows, and
	// every page has the header title and the footer page numbers.
	for p := 1; p <= pages; p++ {
		text := squash(pdfText(t, pdf, p, p))
		if p < pages && !strings.Contains(text, "NumberDescriptionAmountState") {
			t.Errorf("page %d: table header did not repeat", p)
		}
		if !strings.Contains(text, "Fixturereport") {
			t.Errorf("page %d: header template title missing", p)
		}
		if want := fmt.Sprintf("%d/%d", p, pages); !strings.Contains(text, want) {
			t.Errorf("page %d: footer %q missing", p, want)
		}
	}

	assertGolden(t, "report-p1", rasterize(t, pdf, 1))
	assertGolden(t, "report-last", rasterize(t, pdf, pages))
}

func TestPageGeometry(t *testing.T) {
	srv := startServer(t, nil)
	const page = `<!doctype html><meta charset=utf-8><style>@page{size:100mm 150mm;margin:5mm}body{margin:0}</style><p>geometry</p>`
	const plain = `<!doctype html><meta charset=utf-8><p>geometry</p>`

	cases := []struct {
		name         string
		html         string
		options      *pdfv1.RenderOptions
		wantW, wantH float64
	}{
		{"letter", plain, &pdfv1.RenderOptions{PageSize: pageName("Letter")}, 612, 792},
		{"a4 landscape", plain, &pdfv1.RenderOptions{Landscape: true}, 841.9, 595.3},
		{"custom", plain, &pdfv1.RenderOptions{PageSize: pageCustom("100mm", "200mm")}, 283.5, 566.9},
		{"inches", plain, &pdfv1.RenderOptions{PageSize: pageCustom("5in", "7in")}, 360, 504},
		{"css page size", page, &pdfv1.RenderOptions{PreferCssPageSize: true}, 283.5, 425.2},
		{"css ignored by default", page, nil, 595.3, 841.9},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, pdf := mustRender(t, srv.client, tc.html, tc.options)
			sizes := pageSizes(t, pdf)
			if len(sizes) != 1 {
				t.Fatalf("pages = %d", len(sizes))
			}
			assertSize(t, sizes[0], tc.wantW, tc.wantH)
			if !strings.Contains(squash(pdfText(t, pdf, 1, 1)), "geometry") {
				t.Fatal("text missing")
			}
		})
	}
}

func TestScaleAndBackground(t *testing.T) {
	srv := startServer(t, nil)
	const html = `<!doctype html><meta charset=utf-8><style>body{background:#18408c;color:#fff;margin:0}</style><h1>Background</h1>`
	_, on := mustRender(t, srv.client, html, &pdfv1.RenderOptions{PrintBackground: new(true)})
	_, off := mustRender(t, srv.client, html, &pdfv1.RenderOptions{PrintBackground: new(false)})

	// With backgrounds the page is dark; without, white. Compare the
	// rasterised page's top-left pixel.
	dark := rasterize(t, on, 1).At(200, 400)
	light := rasterize(t, off, 1).At(200, 400)
	dr, _, _, _ := dark.RGBA()
	lr, _, _, _ := light.RGBA()
	if dr>>8 > 80 || lr>>8 < 200 {
		t.Fatalf("background not honoured: with=%d without=%d (red channel)", dr>>8, lr>>8)
	}
}

func TestReadySignals(t *testing.T) {
	srv := startServer(t, nil)

	flag := `<!doctype html><meta charset=utf-8><p id=t>EARLY</p>
<script>setTimeout(function(){document.getElementById('t').textContent='LATE-FLAG';window.__pdfReady=true},900)</script>`
	selector := `<!doctype html><meta charset=utf-8><p>EARLY</p>
<script>setTimeout(function(){var d=document.createElement('p');d.id='done';d.textContent='LATE-SELECTOR';document.body.appendChild(d)},900)</script>`

	t.Run("without a ready signal the page prints at load", func(t *testing.T) {
		_, pdf := mustRender(t, srv.client, flag, nil)
		text := squash(pdfText(t, pdf, 1, 1))
		if !strings.Contains(text, "EARLY") || strings.Contains(text, "LATE-FLAG") {
			t.Fatalf("text = %q", text)
		}
	})
	t.Run("flag", func(t *testing.T) {
		_, pdf := mustRender(t, srv.client, flag, &pdfv1.RenderOptions{Ready: &pdfv1.Ready{Flag: true}})
		if !strings.Contains(squash(pdfText(t, pdf, 1, 1)), "LATE-FLAG") {
			t.Fatal("the page was printed before it signalled ready")
		}
	})
	t.Run("selector", func(t *testing.T) {
		_, pdf := mustRender(t, srv.client, selector, &pdfv1.RenderOptions{Ready: &pdfv1.Ready{Selector: "#done"}})
		if !strings.Contains(squash(pdfText(t, pdf, 1, 1)), "LATE-SELECTOR") {
			t.Fatal("the page was printed before the selector matched")
		}
	})
	t.Run("never ready is a timeout", func(t *testing.T) {
		start := time.Now()
		_, err := renderHTML(srv.client, "<p>never</p>", &pdfv1.RenderOptions{Ready: &pdfv1.Ready{Flag: true, TimeoutMs: 600}})
		if code(err) != connect.CodeDeadlineExceeded || ownCode(err) != "Timeout" {
			t.Fatalf("got %v", err)
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("took %s for a 600 ms wait", time.Since(start))
		}
	})
	t.Run("invalid selector is invalid input", func(t *testing.T) {
		_, err := renderHTML(srv.client, "<p>x</p>", &pdfv1.RenderOptions{Ready: &pdfv1.Ready{Selector: "div[[["}})
		if code(err) != connect.CodeInvalidArgument || ownCode(err) != "InvalidInput" {
			t.Fatalf("got %v", err)
		}
	})
}

func TestRunawayScriptTimesOutAndServerRecovers(t *testing.T) {
	srv := startServer(t, nil)
	start := time.Now()
	_, err := renderHTML(srv.client, "<p>spin</p><script>while(true){}</script>", &pdfv1.RenderOptions{TimeoutMs: 2000})
	if code(err) != connect.CodeDeadlineExceeded || ownCode(err) != "Timeout" {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("a 2 s limit took %s", d)
	}
	// The wedged browser is replaced: the next render works.
	_, pdf := mustRender(t, srv.client, "<p>after</p>", nil)
	if !strings.Contains(squash(pdfText(t, pdf, 1, 1)), "after") {
		t.Fatal("server did not recover after a timeout")
	}
}

func TestPageCap(t *testing.T) {
	srv := startServer(t, map[string]string{"PDF_MAX_PAGES": "5"})
	const html = `<!doctype html><meta charset=utf-8><body><script>
for (var i = 0; i < 40; i++) {
  var d = document.createElement('div');
  d.style.breakAfter = 'page';
  d.textContent = 'page ' + i;
  document.body.appendChild(d);
}</script>`
	_, err := renderHTML(srv.client, html, nil)
	if code(err) != connect.CodeResourceExhausted || ownCode(err) != "TooLarge" {
		t.Fatalf("got %v", err)
	}
	// Within the cap it works.
	ok, err := renderHTML(srv.client, strings.Replace(html, "i < 40", "i < 3", 1), nil)
	if err != nil || ok.PageCount != 3 {
		t.Fatalf("within cap: %v %+v", err, ok)
	}
}

func TestBadBundles(t *testing.T) {
	srv := startServer(t, nil)
	cases := map[string][]byte{
		"no index":  zipFiles(t, map[string]string{"other.html": "x"}),
		"traversal": zipFiles(t, map[string]string{"index.html": "x", "../evil.txt": "x"}),
		"corrupt":   append([]byte("PK\x03\x04"), []byte("this is not a zip")...),
		"empty zip": zipFiles(t, map[string]string{}),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := renderZip(t, srv.client, body, nil)
			if code(err) != connect.CodeInvalidArgument || ownCode(err) != "InvalidInput" {
				t.Fatalf("got %v", err)
			}
		})
	}
	// An input that was never uploaded is the caller's problem, not an
	// internal error.
	_, err := srv.client.Render(context.Background(), connect.NewRequest(&pdfv1.RenderRequest{InputSha256: sha([]byte("never uploaded"))}))
	if code(err) != connect.CodeNotFound || ownCode(err) != "NotFound" {
		t.Fatalf("missing input: %v", err)
	}
}

func TestHealthz(t *testing.T) {
	srv := startServer(t, nil)
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 || resp.ProtoMajor != 1 {
		t.Fatalf("healthz: %v %v", resp, err)
	}
	_ = resp.Body.Close()
}
