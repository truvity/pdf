//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"connectrpc.com/connect"

	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
	"github.com/truvity/pdf/toolbox"
)

func photo(w, h int) image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(255 * x / w), G: uint8(255 * y / h), B: 120, A: 255})
		}
	}
	return img
}

// exifJPEG is a w×h JPEG with an EXIF orientation tag.
func exifJPEG(t *testing.T, w, h, orientation int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, photo(w, h), &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	tiff := []byte("II")
	tiff = binary.LittleEndian.AppendUint16(tiff, 42)
	tiff = binary.LittleEndian.AppendUint32(tiff, 8)
	tiff = binary.LittleEndian.AppendUint16(tiff, 1)
	tiff = binary.LittleEndian.AppendUint16(tiff, 0x0112)
	tiff = binary.LittleEndian.AppendUint16(tiff, 3)
	tiff = binary.LittleEndian.AppendUint32(tiff, 1)
	tiff = binary.LittleEndian.AppendUint16(tiff, uint16(orientation))
	tiff = append(tiff, 0, 0)
	tiff = binary.LittleEndian.AppendUint32(tiff, 0)
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := binary.BigEndian.AppendUint16([]byte{0xFF, 0xE1}, uint16(len(payload)+2))
	seg = append(seg, payload...)
	raw := b.Bytes()
	return append(append(append([]byte{}, raw[:2]...), seg...), raw[2:]...)
}

func pngPhoto(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, photo(w, h)); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func convert(c interface {
	Convert(context.Context, *connect.Request[pdfv1.ConvertRequest]) (*connect.Response[pdfv1.ConvertResponse], error)
}, hash string, kind pdfv1.ConvertKind, size *pdfv1.PageSize) (*pdfv1.Output, error) {
	r, err := c.Convert(context.Background(), connect.NewRequest(&pdfv1.ConvertRequest{
		InputSha256: hash, Options: &pdfv1.ConvertOptions{Kind: kind, PageSize: size},
	}))
	if err != nil {
		return nil, err
	}
	return r.Msg.Output, nil
}

func TestConvertResizeMerge(t *testing.T) {
	srv := startServer(t, nil)
	c := srv.client
	toPDF, resize := pdfv1.ConvertKind_CONVERT_KIND_IMAGE_TO_PDF, pdfv1.ConvertKind_CONVERT_KIND_RESIZE

	// image -> PDF, honouring EXIF: stored 300x200 with orientation 6 is
	// shown portrait.
	out, err := convert(c, upload(t, c, exifJPEG(t, 300, 200, 6), "image/jpeg"), toPDF, pageName("A4"))
	if err != nil {
		t.Fatal(err)
	}
	rot := fetchPDF(t, out)
	if s := pageSizes(t, rot); len(s) != 1 || !(s[0][1] > s[0][0]) {
		t.Fatalf("EXIF-rotated image should give a portrait page: %v", s)
	}
	out, err = convert(c, upload(t, c, pngPhoto(t, 400, 150), "image/png"), toPDF, pageName("Letter"))
	if err != nil {
		t.Fatal(err)
	}
	wide := fetchPDF(t, out)
	if s := pageSizes(t, wide); len(s) != 1 {
		t.Fatalf("pages: %v", s)
	} else {
		assertSize(t, s[0], 792, 612) // Letter landscape
	}
	assertGolden(t, "convert-wide", rasterize(t, wide, 1))

	// Render a document, then resize it to Letter.
	_, rendered := mustRender(t, c, "<h1>Resize me</h1><p>body</p>", nil)
	in := upload(t, c, rendered, "application/pdf")
	out, err = convert(c, in, resize, pageName("Letter"))
	if err != nil {
		t.Fatal(err)
	}
	letter := fetchPDF(t, out)
	if s := pageSizes(t, letter); len(s) != 1 {
		t.Fatalf("pages: %v", s)
	} else {
		assertSize(t, s[0], 612, 792)
	}
	if !strings.Contains(squash(pdfText(t, letter, 1, 1)), "Resizeme") {
		t.Fatal("resize lost the text")
	}

	// Merge: the rendered page and both converted pages, in that order. The
	// resize consumed `in`, so it is uploaded again.
	in = upload(t, c, rendered, "application/pdf")
	hRot, hWide := upload(t, c, rot, "application/pdf"), upload(t, c, wide, "application/pdf")
	m, err := c.Merge(context.Background(), connect.NewRequest(&pdfv1.MergeRequest{InputSha256S: []string{in, hRot, hWide}}))
	if err != nil {
		t.Fatal(err)
	}
	merged := fetchPDF(t, m.Msg.Output)
	n, err := toolbox.PageCount(context.Background(), merged)
	if err != nil || n != 3 || m.Msg.Output.PageCount != 3 {
		t.Fatalf("merged pages = %d (%v), response says %d", n, err, m.Msg.Output.PageCount)
	}
	if !strings.Contains(squash(pdfText(t, merged, 1, 1)), "Resizeme") {
		t.Fatal("merge did not keep the order")
	}
}

func TestConvertRefusals(t *testing.T) {
	srv := startServer(t, nil)
	c := srv.client
	toPDF, resize := pdfv1.ConvertKind_CONVERT_KIND_IMAGE_TO_PDF, pdfv1.ConvertKind_CONVERT_KIND_RESIZE
	text := upload(t, c, []byte("plain text"), "image/png")
	img := upload(t, c, pngPhoto(t, 10, 10), "image/png")

	just := func(_ *pdfv1.Output, err error) error { return err }
	unspecified := pdfv1.ConvertKind_CONVERT_KIND_UNSPECIFIED
	cases := []struct {
		name string
		err  error
		code connect.Code
		own  string
	}{
		{"not an image", just(convert(c, text, toPDF, nil)), connect.CodeInvalidArgument, "UnsupportedType"},
		{"not a pdf", just(convert(c, img, resize, nil)), connect.CodeInvalidArgument, "UnsupportedType"},
		{"unknown kind", just(convert(c, img, unspecified, nil)), connect.CodeInvalidArgument, "InvalidInput"},
	}
	for _, tc := range cases {
		if code(tc.err) != tc.code || ownCode(tc.err) != tc.own {
			t.Errorf("%s: got %v", tc.name, tc.err)
		}
	}
	junk := upload(t, c, []byte("junk"), "application/pdf")
	_, err := c.Merge(context.Background(), connect.NewRequest(&pdfv1.MergeRequest{InputSha256S: []string{junk}}))
	if code(err) != connect.CodeInvalidArgument || ownCode(err) != "UnsupportedType" {
		t.Errorf("merge junk: %v", err)
	}
	_, err = c.Merge(context.Background(), connect.NewRequest(&pdfv1.MergeRequest{}))
	if code(err) != connect.CodeInvalidArgument || ownCode(err) != "InvalidInput" {
		t.Errorf("merge empty: %v", err)
	}
}
