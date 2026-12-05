//go:build integration

package chromium_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/truvity/pdf/bundle"
	"github.com/truvity/pdf/engine"
	"github.com/truvity/pdf/engine/chromium"
	"github.com/truvity/pdf/toolbox"
)

func newEngine(t *testing.T) *chromium.Engine {
	t.Helper()
	e := chromium.New(chromium.Config{
		NoSandbox: os.Getenv("PDF_NO_SANDBOX") != "",
		Caps:      engine.Caps{MaxPages: 5, Timeout: 20 * time.Second},
	})
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func TestRenderSmoke(t *testing.T) {
	e := newEngine(t)
	b, err := bundle.FromHTML(`<!doctype html><title>t</title><h1>Hello</h1><img src="https://example.com/x.png">`, 0)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.Render(context.Background(), engine.Request{Bundle: b})
	if err != nil {
		t.Fatal(err)
	}
	if res.Pages != 1 || res.Blocked != 1 || len(res.BlockedHosts) != 1 || res.BlockedHosts[0] != "example.com" {
		t.Fatalf("result: pages=%d blocked=%d hosts=%v", res.Pages, res.Blocked, res.BlockedHosts)
	}
	dims, _ := toolbox.PageDims(context.Background(), res.PDF)
	t.Logf("page %.1f x %.1f, %d bytes", dims[0].Width, dims[0].Height, len(res.PDF))
}
