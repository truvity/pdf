package toolbox_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/truvity/pdf/errs"
	"github.com/truvity/pdf/toolbox"
)

// reference is the image layout of a reference implementation, transcribed:
// a page 595 wide, a 20 margin, the image scaled to the 555 content width, a page height of at
// least 842, the image top-aligned. It has no height cap, so it is the
// reference only below toolbox.MaxWidthFitPageHeight.
func reference(w, h int) (pageW, pageH, x, y, imgW, imgH float64) {
	const targetWidth, targetHeight, margin = 595.0, 842.0, 20.0
	availableWidth := targetWidth - 2*margin
	scale := availableWidth / float64(w)
	imgW = availableWidth
	imgH = float64(h) * scale
	pageH = math.Max(targetHeight, imgH+2*margin)
	return targetWidth, pageH, margin, pageH - imgH - margin, imgW, imgH
}

// placement reads the one image placement of a single-page PDF: the
// "q a 0 0 d e f cm /Im0 Do Q" of its content stream.
func placement(t *testing.T, pdf []byte) (x, y, w, h float64) {
	t.Helper()
	var content string
	digest := func(r io.Reader, _ int) error {
		b, err := io.ReadAll(r)
		content += string(b)
		return err
	}
	if err := api.ExtractContent(context.Background(), bytes.NewReader(pdf), nil, digest, model.NewDefaultConfiguration()); err != nil {
		t.Fatal(err)
	}
	var b, c float64
	if n, err := fmt.Sscanf(strings.TrimSpace(content), "q %f %f %f %f %f %f cm /Im0 Do Q", &w, &b, &c, &h, &x, &y); err != nil || n != 6 {
		t.Fatalf("unexpected content stream %q (%d, %v)", content, n, err)
	}
	if b != 0 || c != 0 {
		t.Fatalf("the image is skewed or rotated: %q", content)
	}
	return x, y, w, h
}

func TestImageToPDFWidthFitGeometry(t *testing.T) {
	// The expected numbers are the reference implementation's: node, with the
	// formula of reference(), for the same pixel sizes. All are in points.
	tests := []struct {
		name                    string
		w, h                    int
		pageH, x, y, imgW, imgH float64
		orientation             int
	}{
		{name: "tall", w: 1000, h: 3000, pageH: 1705, x: 20, y: 20, imgW: 555, imgH: 1665},
		{name: "wide", w: 3000, h: 1000, pageH: 842, x: 20, y: 637, imgW: 555, imgH: 185},
		{name: "very wide strip", w: 2000, h: 10, pageH: 842, x: 20, y: 819.225, imgW: 555, imgH: 2.775},
		{name: "square", w: 600, h: 600, pageH: 842, x: 20, y: 267, imgW: 555, imgH: 555},
		{name: "tiny is scaled up", w: 8, h: 4, pageH: 842, x: 20, y: 544.5, imgW: 555, imgH: 277.5},
		{name: "one pixel", w: 1, h: 1, pageH: 842, x: 20, y: 267, imgW: 555, imgH: 555},
		{name: "exactly 555 wide, short", w: 555, h: 800, pageH: 842, x: 20, y: 22, imgW: 555, imgH: 800},
		{name: "exactly 555 wide, page just 842", w: 555, h: 802, pageH: 842, x: 20, y: 20, imgW: 555, imgH: 802},
		{name: "exactly 555 wide, page grows", w: 555, h: 822, pageH: 862, x: 20, y: 20, imgW: 555, imgH: 822},
		// Stored 300 x 200, shown 200 x 300 after the rotation: the layout
		// follows the shown size. Orientations 5 to 8 swap the sides.
		{name: "exif orientation 5", w: 200, h: 300, pageH: 872.5, x: 20, y: 20, imgW: 555, imgH: 832.5, orientation: 5},
		{name: "exif orientation 6", w: 200, h: 300, pageH: 872.5, x: 20, y: 20, imgW: 555, imgH: 832.5, orientation: 6},
		{name: "exif orientation 7", w: 200, h: 300, pageH: 872.5, x: 20, y: 20, imgW: 555, imgH: 832.5, orientation: 7},
		{name: "exif orientation 8", w: 200, h: 300, pageH: 872.5, x: 20, y: 20, imgW: 555, imgH: 832.5, orientation: 8},
		// Orientations 2 to 4 keep the sides.
		{name: "exif orientation 3", w: 200, h: 300, pageH: 872.5, x: 20, y: 20, imgW: 555, imgH: 832.5, orientation: 3},
		{name: "exif orientation 3, wide", w: 300, h: 200, pageH: 842, x: 20, y: 452, imgW: 555, imgH: 370, orientation: 3},
	}
	const tol = 1e-3
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var data []byte
			if tc.orientation != 0 {
				// Orientations 5 to 8 store the sides swapped: h by w
				// pixels, shown w by h after the rotation.
				sw, sh := tc.w, tc.h
				if tc.orientation >= 5 {
					sw, sh = tc.h, tc.w
				}
				data = jpegWithOrientation(t, sw, sh, tc.orientation, tc.orientation == 8)
			} else {
				data = pngBytes(t, tc.w, tc.h)
			}
			pdf, err := toolbox.ImageToPDFWidthFit(ctx, data, toolbox.ImageLimits{})
			if err != nil {
				t.Fatal(err)
			}
			// Page box.
			pw, ph := onePageDims(t, pdf)
			if !near(pw, 595, tol) || !near(ph, tc.pageH, tol) {
				t.Errorf("page = %.4f x %.4f, want 595 x %.4f", pw, ph, tc.pageH)
			}
			// Image placement.
			x, y, w, h := placement(t, pdf)
			if !near(x, tc.x, tol) || !near(y, tc.y, tol) || !near(w, tc.imgW, tol) || !near(h, tc.imgH, tol) {
				t.Errorf("image at (%.4f, %.4f) size %.4f x %.4f, want (%.4f, %.4f) size %.4f x %.4f",
					x, y, w, h, tc.x, tc.y, tc.imgW, tc.imgH)
			}
			// Top alignment: the top edge is a margin below the page top.
			if top := ph - (y + h); !near(top, 20, tol) {
				t.Errorf("top margin = %.4f, want 20", top)
			}
			// The same numbers from the transcribed formula.
			fw, fh, fx, fy, fiw, fih := reference(tc.w, tc.h)
			if !near(pw, fw, tol) || !near(ph, fh, tol) || !near(x, fx, tol) || !near(y, fy, tol) || !near(w, fiw, tol) || !near(h, fih, tol) {
				t.Errorf("differs from the reference formula: got page %.4f x %.4f image (%.4f, %.4f, %.4f x %.4f); formula %.4f x %.4f (%.4f, %.4f, %.4f x %.4f)",
					pw, ph, x, y, w, h, fw, fh, fx, fy, fiw, fih)
			}
		})
	}
}

func TestWidthFitLayoutMatchesTheFormulaBelowTheCap(t *testing.T) {
	for _, d := range [][2]int{{1, 1}, {1, 25}, {555, 555}, {999, 1500}, {4000, 3000}, {40, 1000}} {
		g := toolbox.WidthFitLayout(d[0], d[1])
		fw, fh, fx, fy, fiw, fih := reference(d[0], d[1])
		if fh > toolbox.MaxWidthFitPageHeight {
			t.Fatalf("%v is above the cap: pick another size", d)
		}
		if !near(g.PageWidth, fw, 1e-9) || !near(g.PageHeight, fh, 1e-9) || !near(g.X, fx, 1e-9) ||
			!near(g.Y, fy, 1e-9) || !near(g.Width, fiw, 1e-9) || !near(g.Height, fih, 1e-9) {
			t.Errorf("%v: %+v differs from the formula (%.4f x %.4f at %.4f, %.4f size %.4f x %.4f)", d, g, fw, fh, fx, fy, fiw, fih)
		}
	}
}

func TestImageToPDFWidthFitCapsThePageHeight(t *testing.T) {
	// 100 x 3000 would be a page of 16690 points. It is scaled down to a
	// 14400 point page (image 14360 high, so 478.667 wide) and centred.
	pdf, err := toolbox.ImageToPDFWidthFit(ctx, pngBytes(t, 100, 3000), toolbox.ImageLimits{})
	if err != nil {
		t.Fatal(err)
	}
	pw, ph := onePageDims(t, pdf)
	if !near(pw, 595, 1e-3) || !near(ph, 14400, 1e-3) {
		t.Fatalf("page = %.4f x %.4f, want 595 x 14400", pw, ph)
	}
	wantW := 100.0 * 14360 / 3000
	x, y, w, h := placement(t, pdf)
	wantX := 20 + (555-wantW)/2
	if !near(x, wantX, 1e-3) || !near(y, 20, 1e-3) || !near(w, wantW, 1e-3) || !near(h, 14360, 1e-3) {
		t.Fatalf("image at (%.4f, %.4f) size %.4f x %.4f, want (%.4f, 20) size %.4f x 14360", x, y, w, h, wantX, wantW)
	}
	if !near(w/h, 100.0/3000, 1e-6) {
		t.Fatalf("aspect ratio changed: %.6f", w/h)
	}

	// The tallest image that is not scaled: a page of exactly 14400.
	g := toolbox.WidthFitLayout(555, 14360)
	if g.PageHeight != 14400 || g.Width != 555 || g.X != 20 {
		t.Fatalf("boundary: %+v", g)
	}
	// One pixel more is scaled down.
	if g := toolbox.WidthFitLayout(555, 14361); g.PageHeight != 14400 || g.Width >= 555 {
		t.Fatalf("above the boundary: %+v", g)
	}
}

func TestImageToPDFWidthFitRefusals(t *testing.T) {
	if _, err := toolbox.ImageToPDFWidthFit(ctx, []byte("not an image"), toolbox.ImageLimits{}); errs.CodeOf(err) != errs.UnsupportedType {
		t.Errorf("not an image: %v", err)
	}
	if _, err := toolbox.ImageToPDFWidthFit(ctx, pngBytes(t, 100, 100), toolbox.ImageLimits{MaxPixels: 99}); errs.CodeOf(err) != errs.TooLarge {
		t.Errorf("too many pixels: %v", err)
	}
}
