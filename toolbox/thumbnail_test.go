package toolbox_test

import (
	"bytes"
	"image"
	"os/exec"
	"testing"

	_ "golang.org/x/image/webp"

	"github.com/truvity/pdf/errs"
	"github.com/truvity/pdf/toolbox"
)

func needTool(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s is not installed", name)
	}
}

func TestThumbnailPNG(t *testing.T) {
	needTool(t, "pdftoppm")
	th, err := toolbox.Thumbnailer{}.Render(ctx, a4Pages(t, 2), 2, 200, toolbox.PNG)
	if err != nil {
		t.Fatal(err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(th.Data))
	if err != nil || format != "png" || cfg.Width != 200 || th.Width != 200 {
		t.Fatalf("png %v %q %+v", err, format, cfg)
	}
	// A4 is 595.3 x 841.9 pt: the height follows the aspect ratio.
	if th.Height < 281 || th.Height > 284 || cfg.Height != th.Height {
		t.Fatalf("height %d", th.Height)
	}
}

func TestThumbnailWebP(t *testing.T) {
	needTool(t, "pdftoppm")
	needTool(t, "cwebp")
	th, err := toolbox.Thumbnailer{}.Render(ctx, a4Pages(t, 1), 1, 120, toolbox.WebP)
	if err != nil {
		t.Fatal(err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(th.Data))
	if err != nil || format != "webp" || cfg.Width != 120 {
		t.Fatalf("webp %v %q %+v", err, format, cfg)
	}
}

func TestThumbnailRefusals(t *testing.T) {
	needTool(t, "pdftoppm")
	pdf := a4Pages(t, 2)
	for name, c := range map[string]struct {
		page, width int
		format      toolbox.ImageFormat
		pdf         []byte
		code        errs.Code
	}{
		"page past the end": {3, 100, toolbox.PNG, pdf, errs.InvalidInput},
		"page zero":         {0, 100, toolbox.PNG, pdf, errs.InvalidInput},
		"width too small":   {1, 4, toolbox.PNG, pdf, errs.InvalidInput},
		"width too large":   {1, 100000, toolbox.PNG, pdf, errs.InvalidInput},
		"bad format":        {1, 100, "gif", pdf, errs.InvalidInput},
		"not a pdf":         {1, 100, toolbox.PNG, []byte("nope"), errs.UnsupportedType},
		"garbage pdf":       {1, 100, toolbox.PNG, []byte("%PDF-1.4 junk"), errs.InvalidInput},
	} {
		_, err := toolbox.Thumbnailer{}.Render(ctx, c.pdf, c.page, c.width, c.format)
		if errs.CodeOf(err) != c.code {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestThumbnailWithoutTheTool(t *testing.T) {
	_, err := toolbox.Thumbnailer{Pdftoppm: "/nonexistent/pdftoppm"}.Render(ctx, a4Pages(t, 1), 1, 100, toolbox.PNG)
	if errs.CodeOf(err) != errs.Internal {
		t.Fatalf("a missing tool is an internal error: %v", err)
	}
}
