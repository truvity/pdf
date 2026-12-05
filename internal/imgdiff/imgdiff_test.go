package imgdiff_test

import (
	"image"
	"image/color"
	"path/filepath"
	"testing"

	"github.com/truvity/pdf/internal/imgdiff"
)

func page(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	return img
}

func rect(img *image.NRGBA, x0, y0, x1, y1 int, c color.NRGBA) {
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
}

var black = color.NRGBA{A: 255}

func TestIdentical(t *testing.T) {
	a, b := page(100, 100), page(100, 100)
	rect(a, 10, 10, 60, 20, black)
	rect(b, 10, 10, 60, 20, black)
	r, err := imgdiff.Compare(a, b, imgdiff.Options{})
	if err != nil || r.Different != 0 || !r.OK(imgdiff.Options{}) {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestOnePixelShiftIsTolerated(t *testing.T) {
	a, b := page(100, 100), page(100, 100)
	rect(a, 10, 10, 60, 20, black)
	rect(b, 11, 10, 61, 20, black)
	r, _ := imgdiff.Compare(a, b, imgdiff.Options{})
	if r.Different != 0 {
		t.Fatalf("1px shift counted: %d", r.Different)
	}
}

func TestSmallAntialiasNoise(t *testing.T) {
	a, b := page(100, 100), page(100, 100)
	rect(a, 10, 10, 60, 20, black)
	rect(b, 10, 10, 60, 20, color.NRGBA{R: 12, G: 12, B: 12, A: 255}) // near black
	r, _ := imgdiff.Compare(a, b, imgdiff.Options{})
	if r.Different != 0 {
		t.Fatalf("near-identical colour counted: %d", r.Different)
	}
}

func TestMovedBlockFails(t *testing.T) {
	a, b := page(100, 100), page(100, 100)
	rect(a, 10, 10, 60, 20, black)
	rect(b, 10, 40, 60, 50, black)
	r, _ := imgdiff.Compare(a, b, imgdiff.Options{})
	if r.OK(imgdiff.Options{}) || r.Different < 900 {
		t.Fatalf("moved block passed: %+v", r)
	}
}

func TestMissingTextRunFails(t *testing.T) {
	a, b := page(200, 200), page(200, 200)
	rect(a, 10, 10, 190, 14, black) // a line of "text"
	r, _ := imgdiff.Compare(a, b, imgdiff.Options{})
	if r.OK(imgdiff.Options{}) {
		t.Fatalf("missing line passed: %+v", r)
	}
}

func TestColourChangeFails(t *testing.T) {
	a, b := page(100, 100), page(100, 100)
	rect(a, 0, 0, 100, 100, color.NRGBA{R: 200, G: 30, B: 30, A: 255})
	rect(b, 0, 0, 100, 100, color.NRGBA{R: 30, G: 30, B: 200, A: 255})
	r, _ := imgdiff.Compare(a, b, imgdiff.Options{})
	if r.OK(imgdiff.Options{}) {
		t.Fatal("colour change passed")
	}
}

func TestSizeMismatch(t *testing.T) {
	_, err := imgdiff.Compare(page(10, 10), page(10, 11), imgdiff.Options{})
	if err == nil {
		t.Fatal("size mismatch accepted")
	}
}

func TestMaxRatio(t *testing.T) {
	a, b := page(100, 100), page(100, 100)
	rect(b, 0, 0, 5, 5, black) // 25 of 10000 pixels
	r, _ := imgdiff.Compare(a, b, imgdiff.Options{})
	if r.OK(imgdiff.Options{MaxRatio: 0.001}) || !r.OK(imgdiff.Options{MaxRatio: 0.01}) {
		t.Fatalf("ratio %.4f", r.Ratio)
	}
}

func TestSaveLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.png")
	a := page(8, 8)
	rect(a, 1, 1, 4, 4, black)
	if err := imgdiff.Save(p, a); err != nil {
		t.Fatal(err)
	}
	b, err := imgdiff.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := imgdiff.Compare(a, b, imgdiff.Options{}); r.Different != 0 {
		t.Fatal("round trip differs")
	}
	if _, err := imgdiff.Load(filepath.Join(t.TempDir(), "missing.png")); err == nil {
		t.Fatal("missing file loaded")
	}
}
