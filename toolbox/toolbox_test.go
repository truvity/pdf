package toolbox_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"testing"

	"github.com/truvity/pdf/errs"
	"github.com/truvity/pdf/toolbox"
)

var ctx = context.Background()

// testImage draws a w×h image whose left half is red and right half blue,
// so orientation changes are visible in the pixels.
func testImage(w, h int) image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x < w/2 {
				img.Set(x, y, color.NRGBA{R: 255, A: 255})
			} else {
				img.Set(x, y, color.NRGBA{B: 255, A: 255})
			}
		}
	}
	return img
}

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, testImage(w, h)); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// jpegWithOrientation encodes a JPEG and inserts an EXIF APP1 segment with
// the given orientation right after SOI.
func jpegWithOrientation(t *testing.T, w, h, orientation int, bigEndian bool) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, testImage(w, h), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	if orientation == 0 {
		return b.Bytes()
	}
	var bo binary.AppendByteOrder = binary.LittleEndian
	hdr := "II"
	if bigEndian {
		bo, hdr = binary.BigEndian, "MM"
	}
	tiff := []byte(hdr)
	tiff = bo.AppendUint16(tiff, 42)
	tiff = bo.AppendUint32(tiff, 8)
	tiff = bo.AppendUint16(tiff, 1) // one entry
	tiff = bo.AppendUint16(tiff, 0x0112)
	tiff = bo.AppendUint16(tiff, 3) // SHORT
	tiff = bo.AppendUint32(tiff, 1)
	tiff = bo.AppendUint16(tiff, uint16(orientation))
	tiff = append(tiff, 0, 0)
	tiff = bo.AppendUint32(tiff, 0) // no next IFD
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xFF, 0xE1}
	seg = binary.BigEndian.AppendUint16(seg, uint16(len(payload)+2))
	seg = append(seg, payload...)
	raw := b.Bytes()
	out := append([]byte{}, raw[:2]...)
	out = append(out, seg...)
	return append(out, raw[2:]...)
}

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func onePageDims(t *testing.T, pdf []byte) (w, h float64) {
	t.Helper()
	dims, err := toolbox.PageDims(ctx, pdf)
	if err != nil {
		t.Fatal(err)
	}
	if len(dims) != 1 {
		t.Fatalf("pages = %d, want 1", len(dims))
	}
	return dims[0].Width, dims[0].Height
}

func TestImageToPDFPageSizes(t *testing.T) {
	tests := []struct {
		name  string
		data  []byte
		size  toolbox.PageSize
		wantW float64
		wantH float64
	}{
		{"png portrait on A4", pngBytes(t, 100, 200), toolbox.A4, 595, 842},
		{"png landscape on A4", pngBytes(t, 300, 100), toolbox.A4, 842, 595},
		{"png square on Letter", pngBytes(t, 100, 100), toolbox.Letter, 612, 792},
		{"jpeg on Letter", jpegWithOrientation(t, 80, 120, 0, false), toolbox.Letter, 612, 792},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pdf, err := toolbox.ImageToPDF(ctx, tc.data, tc.size, toolbox.ImageLimits{})
			if err != nil {
				t.Fatal(err)
			}
			if !toolbox.IsPDF(pdf) {
				t.Fatal("output is not a PDF")
			}
			w, h := onePageDims(t, pdf)
			if !near(w, tc.wantW, 1) || !near(h, tc.wantH, 1) {
				t.Fatalf("page = %.1f x %.1f, want %.0f x %.0f", w, h, tc.wantW, tc.wantH)
			}
		})
	}
}

func TestImageToPDFHonoursEXIFOrientation(t *testing.T) {
	// Stored as 200 wide x 100 tall; orientation 6 means "rotate 90
	// clockwise to display", so the upright image is 100 x 200: portrait.
	for _, be := range []bool{false, true} {
		data := jpegWithOrientation(t, 200, 100, 6, be)
		pdf, err := toolbox.ImageToPDF(ctx, data, toolbox.A4, toolbox.ImageLimits{})
		if err != nil {
			t.Fatal(err)
		}
		w, h := onePageDims(t, pdf)
		if !(h > w) {
			t.Fatalf("bigEndian=%v: page %.0f x %.0f is landscape, want portrait", be, w, h)
		}
	}
	// Without EXIF the same pixels give a landscape page.
	pdf, err := toolbox.ImageToPDF(ctx, jpegWithOrientation(t, 200, 100, 0, false), toolbox.A4, toolbox.ImageLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if w, h := onePageDims(t, pdf); !(w > h) {
		t.Fatalf("no exif: page %.0f x %.0f, want landscape", w, h)
	}
}

func TestImageToPDFRefusals(t *testing.T) {
	big := pngBytes(t, 100, 100)
	tests := map[string]struct {
		data []byte
		lim  toolbox.ImageLimits
		want errs.Code
	}{
		"not an image": {[]byte("hello"), toolbox.ImageLimits{}, errs.UnsupportedType},
		"empty":        {nil, toolbox.ImageLimits{}, errs.UnsupportedType},
		"pdf":          {[]byte("%PDF-1.4\n"), toolbox.ImageLimits{}, errs.UnsupportedType},
		"too many px":  {big, toolbox.ImageLimits{MaxPixels: 99}, errs.TooLarge},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := toolbox.ImageToPDF(ctx, tc.data, toolbox.A4, tc.lim)
			if errs.CodeOf(err) != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}

func TestJPEGOrientationFromTruncatedData(t *testing.T) {
	data := jpegWithOrientation(t, 20, 10, 8, false)
	for n := 0; n < 60; n++ { // never panics on cut input
		_, _ = toolbox.ImageToPDF(ctx, data[:n], toolbox.A4, toolbox.ImageLimits{})
	}
}

func a4Pages(t *testing.T, n int) []byte {
	t.Helper()
	pages := make([][]byte, n)
	for i := range pages {
		p, err := toolbox.ImageToPDF(ctx, pngBytes(t, 50+i, 80), toolbox.A4, toolbox.ImageLimits{})
		if err != nil {
			t.Fatal(err)
		}
		pages[i] = p
	}
	out, err := toolbox.Merge(ctx, pages, toolbox.PDFLimits{})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMerge(t *testing.T) {
	a, b, c := a4Pages(t, 1), a4Pages(t, 2), a4Pages(t, 3)
	out, err := toolbox.Merge(ctx, [][]byte{a, b, c}, toolbox.PDFLimits{})
	if err != nil {
		t.Fatal(err)
	}
	n, err := toolbox.PageCount(ctx, out)
	if err != nil || n != 6 {
		t.Fatalf("pages = %d err %v, want 6", n, err)
	}
	single, err := toolbox.Merge(ctx, [][]byte{b}, toolbox.PDFLimits{})
	if err != nil || !bytes.Equal(single, b) {
		t.Fatalf("single merge: %v", err)
	}
}

func TestMergeRefusals(t *testing.T) {
	good := a4Pages(t, 1)
	if _, err := toolbox.Merge(ctx, nil, toolbox.PDFLimits{}); errs.CodeOf(err) != errs.InvalidInput {
		t.Errorf("empty: %v", err)
	}
	if _, err := toolbox.Merge(ctx, [][]byte{good, []byte("nope")}, toolbox.PDFLimits{}); errs.CodeOf(err) != errs.UnsupportedType {
		t.Errorf("not a pdf: %v", err)
	}
	broken := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte("x"), 200)...)
	if _, err := toolbox.Merge(ctx, [][]byte{good, broken}, toolbox.PDFLimits{}); errs.CodeOf(err) != errs.InvalidInput {
		t.Errorf("broken pdf: %v", err)
	}
}

func TestResizeToLetterAndA4(t *testing.T) {
	a4, err := toolbox.ImageToPDF(ctx, pngBytes(t, 100, 150), toolbox.A4, toolbox.ImageLimits{})
	if err != nil {
		t.Fatal(err)
	}
	letter, err := toolbox.Resize(ctx, a4, toolbox.Letter, toolbox.PDFLimits{})
	if err != nil {
		t.Fatal(err)
	}
	w, h := onePageDims(t, letter)
	if !near(w, 612, 1) || !near(h, 792, 1) {
		t.Fatalf("letter page = %.1f x %.1f", w, h)
	}
	back, err := toolbox.Resize(ctx, letter, toolbox.A4, toolbox.PDFLimits{})
	if err != nil {
		t.Fatal(err)
	}
	w, h = onePageDims(t, back)
	if !near(w, 595, 1) || !near(h, 842, 1) {
		t.Fatalf("a4 page = %.1f x %.1f", w, h)
	}
}

func TestResizeKeepsPageCountAndLandscape(t *testing.T) {
	land, err := toolbox.ImageToPDF(ctx, pngBytes(t, 300, 100), toolbox.A4, toolbox.ImageLimits{})
	if err != nil {
		t.Fatal(err)
	}
	three, err := toolbox.Merge(ctx, [][]byte{a4Pages(t, 2), land}, toolbox.PDFLimits{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := toolbox.Resize(ctx, three, toolbox.Letter, toolbox.PDFLimits{})
	if err != nil {
		t.Fatal(err)
	}
	dims, err := toolbox.PageDims(ctx, out)
	if err != nil || len(dims) != 3 {
		t.Fatalf("dims %v err %v", dims, err)
	}
	if !(dims[2].Width > dims[2].Height) {
		t.Errorf("landscape page became %.0f x %.0f", dims[2].Width, dims[2].Height)
	}
	if !near(dims[0].Width, 612, 1) || !near(dims[0].Height, 792, 1) {
		t.Errorf("first page %.0f x %.0f", dims[0].Width, dims[0].Height)
	}
}

func TestResizeRefusals(t *testing.T) {
	if _, err := toolbox.Resize(ctx, []byte("hello"), toolbox.A4, toolbox.PDFLimits{}); errs.CodeOf(err) != errs.UnsupportedType {
		t.Errorf("not a pdf: %v", err)
	}
	if _, err := toolbox.Resize(ctx, append([]byte("%PDF-1.7\n"), 1, 2, 3), toolbox.A4, toolbox.PDFLimits{}); errs.CodeOf(err) != errs.InvalidInput {
		t.Errorf("broken: %v", err)
	}
}

func TestParsePageSize(t *testing.T) {
	for _, in := range []string{"A4", "a4"} {
		if got, err := toolbox.ParsePageSize(in); err != nil || got != toolbox.A4 {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	if got, err := toolbox.ParsePageSize("letter"); err != nil || got != toolbox.Letter {
		t.Errorf("letter: %v %v", got, err)
	}
	if _, err := toolbox.ParsePageSize("A3"); errs.CodeOf(err) != errs.InvalidInput {
		t.Errorf("A3 accepted")
	}
}

func TestCancelledContext(t *testing.T) {
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := toolbox.ImageToPDF(c, pngBytes(t, 10, 10), toolbox.A4, toolbox.ImageLimits{}); err == nil {
		t.Fatal("cancelled context accepted")
	}
}

func TestResizeAndMergeRefuseTooManyPages(t *testing.T) {
	three := a4Pages(t, 3)
	lim := toolbox.PDFLimits{MaxPages: 2}

	if _, err := toolbox.Resize(ctx, three, toolbox.A4, lim); errs.CodeOf(err) != errs.TooLarge {
		t.Errorf("resize of 3 pages with a cap of 2: %v", err)
	}
	if _, err := toolbox.Resize(ctx, three, toolbox.A4, toolbox.PDFLimits{MaxPages: 3}); err != nil {
		t.Errorf("resize of 3 pages with a cap of 3: %v", err)
	}
	// Merge counts the pages of all inputs together.
	two := a4Pages(t, 2)
	if _, err := toolbox.Merge(ctx, [][]byte{two, two}, toolbox.PDFLimits{MaxPages: 3}); errs.CodeOf(err) != errs.TooLarge {
		t.Errorf("merge of 4 pages with a cap of 3: %v", err)
	}
	if _, err := toolbox.Merge(ctx, [][]byte{two, two}, toolbox.PDFLimits{MaxPages: 4}); err != nil {
		t.Errorf("merge of 4 pages with a cap of 4: %v", err)
	}
	// One input above the cap alone is refused too.
	if _, err := toolbox.Merge(ctx, [][]byte{three, two}, lim); errs.CodeOf(err) != errs.TooLarge {
		t.Errorf("merge with one input of 3 pages and a cap of 2: %v", err)
	}
	// The zero value is the default cap, 200, not "no cap".
	big, err := toolbox.Merge(ctx, repeat(three, 70), toolbox.PDFLimits{MaxPages: 300})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := toolbox.Resize(ctx, big, toolbox.A4, toolbox.PDFLimits{}); errs.CodeOf(err) != errs.TooLarge {
		t.Errorf("resize of 210 pages with the default cap: %v", err)
	}
	if _, err := toolbox.Merge(ctx, repeat(three, 70), toolbox.PDFLimits{}); errs.CodeOf(err) != errs.TooLarge {
		t.Errorf("merge of 210 pages with the default cap: %v", err)
	}
}

func repeat(b []byte, n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}
