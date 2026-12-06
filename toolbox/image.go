package toolbox

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	_ "image/png" // register the PNG decoder
	"io"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
	_ "golang.org/x/image/webp" // register the WebP decoder

	"github.com/truvity/pdf/errs"
)

// PageSize is a named paper size.
type PageSize string

// Supported paper sizes.
const (
	A4     PageSize = "A4"
	Letter PageSize = "Letter"
)

// ParsePageSize validates a paper size name (case-insensitive).
func ParsePageSize(s string) (PageSize, error) {
	switch s {
	case "A4", "a4":
		return A4, nil
	case "Letter", "letter", "LETTER":
		return Letter, nil
	}
	return "", errs.Invalid("pageSize must be A4 or Letter")
}

// Dim returns the portrait size in points.
func (p PageSize) Dim() types.Dim {
	d := types.PaperSize[string(p)]
	return types.Dim{Width: d.Width, Height: d.Height}
}

// ImageLimits caps what an image may cost to decode.
type ImageLimits struct {
	// MaxPixels refuses images with more pixels (default 40 million).
	MaxPixels int64
}

// DefaultMaxPixels is the default pixel cap.
const DefaultMaxPixels = 40_000_000

// ImageToPDF places one PNG, JPEG or WebP image on a single page of the
// given size. The image is scaled to fit the page keeping its aspect
// ratio and centred; the page is landscape when the (EXIF-corrected) image
// is wider than tall. JPEG EXIF orientation is honoured.
func ImageToPDF(ctx context.Context, data []byte, size PageSize, lim ImageLimits) ([]byte, error) {
	src, w, h, err := prepareImage(data, lim)
	if err != nil {
		return nil, err
	}
	dim := size.Dim()
	if w > h {
		dim = types.Dim{Width: dim.Height, Height: dim.Width}
	}
	return importImage(ctx, src, &pdfcpu.Import{
		PageDim:  &dim,
		PageSize: string(size),
		UserDim:  true,
		Pos:      types.Center,
		Scale:    1,
		InpUnit:  types.POINTS,
	})
}

// Geometry of the width-fit layout, in PDF points. The first four are the
// numbers of an existing consumer converter (a Node function on pdf-lib); MaxWidthFitPageHeight is this
// service's own addition (that converter has no cap).
const (
	// WidthFitPageWidth is the page width: A4's, 595 points.
	WidthFitPageWidth = 595.0
	// WidthFitMargin is the margin on every side of the image.
	WidthFitMargin = 20.0
	// WidthFitMinPageHeight is the shortest page: A4's height, 842 points.
	WidthFitMinPageHeight = 842.0
	// WidthFitContentWidth is the width the image is scaled to.
	WidthFitContentWidth = WidthFitPageWidth - 2*WidthFitMargin
	// MaxWidthFitPageHeight caps the page height at 14400 points (200
	// inches), the largest page that common PDF viewers (Acrobat's limit)
	// open. A taller image is scaled down to fit it.
	MaxWidthFitPageHeight = 14400.0
)

// WidthFit is the geometry of one image on a width-fit page. Coordinates are
// PDF points with the origin at the bottom left, as in the PDF; Y is the
// image's bottom edge.
type WidthFit struct {
	PageWidth, PageHeight float64
	X, Y                  float64
	Width, Height         float64
}

// WidthFitLayout computes the width-fit geometry of an image of w by h
// pixels: the image is scaled to the content width, the page is the image
// plus its margins but at least WidthFitMinPageHeight high, and the image is
// top-aligned. Above MaxWidthFitPageHeight the image is scaled down (keeping
// its aspect ratio) until the page fits, and centred horizontally.
func WidthFitLayout(w, h int) WidthFit {
	pw, ph := float64(w), float64(h)
	imgW := WidthFitContentWidth
	imgH := ph * (imgW / pw)
	if maxH := MaxWidthFitPageHeight - 2*WidthFitMargin; imgH > maxH {
		imgW = pw * (maxH / ph)
		imgH = maxH
	}
	pageH := max(WidthFitMinPageHeight, imgH+2*WidthFitMargin)
	return WidthFit{
		PageWidth:  WidthFitPageWidth,
		PageHeight: pageH,
		X:          WidthFitMargin + (WidthFitContentWidth-imgW)/2,
		Y:          pageH - imgH - WidthFitMargin,
		Width:      imgW,
		Height:     imgH,
	}
}

// ImageToPDFWidthFit places one PNG, JPEG or WebP image on a single page
// laid out by WidthFitLayout: 595 points wide, a 20 point margin, the image
// scaled to the content width and top-aligned, the page as tall as the image
// needs (842 points at least). JPEG EXIF orientation is honoured.
func ImageToPDFWidthFit(ctx context.Context, data []byte, lim ImageLimits) ([]byte, error) {
	src, w, h, err := prepareImage(data, lim)
	if err != nil {
		return nil, err
	}
	g := WidthFitLayout(w, h)
	dim := types.Dim{Width: g.PageWidth, Height: g.PageHeight}
	return importImage(ctx, src, &pdfcpu.Import{
		PageDim:  &dim,
		UserDim:  true,
		Pos:      types.TopLeft,
		Dx:       g.X,
		Dy:       -WidthFitMargin,      // TopLeft puts the image's top edge on the page top
		Scale:    g.Width / float64(w), // absolute: points per pixel
		ScaleAbs: true,
		InpUnit:  types.POINTS,
	})
}

// prepareImage checks the image against the limits and returns the bytes to
// embed with the pixel size they will have. A JPEG with an EXIF orientation
// is rotated and re-encoded first.
func prepareImage(data []byte, lim ImageLimits) (src []byte, w, h int, err error) {
	if lim.MaxPixels <= 0 {
		lim.MaxPixels = DefaultMaxPixels
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, errs.Wrap(errs.UnsupportedType, err, "the input is not a PNG, JPEG or WebP image")
	}
	if format != "png" && format != "jpeg" && format != "webp" {
		return nil, 0, 0, errs.New(errs.UnsupportedType, "image format %q is not supported", format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, 0, 0, errs.Invalid("the image has no pixels")
	}
	if int64(cfg.Width)*int64(cfg.Height) > lim.MaxPixels {
		return nil, 0, 0, errs.TooBig("the image has more than %d pixels", lim.MaxPixels)
	}

	w, h = cfg.Width, cfg.Height
	src = data
	if format == "jpeg" {
		if o := jpegOrientation(data); o > 1 {
			img, err := jpeg.Decode(bytes.NewReader(data))
			if err != nil {
				return nil, 0, 0, errs.Wrap(errs.InvalidInput, err, "the JPEG could not be decoded")
			}
			img = orient(img, o)
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
				return nil, 0, 0, errs.Wrap(errs.Internal, err, "re-encoding the JPEG failed")
			}
			src = buf.Bytes()
			b := img.Bounds()
			w, h = b.Dx(), b.Dy()
		}
	}
	return src, w, h, nil
}

// importImage lays src out on one page as imp says.
func importImage(ctx context.Context, src []byte, imp *pdfcpu.Import) ([]byte, error) {
	var out bytes.Buffer
	if err := api.ImportImages(ctx, nil, &out, []io.Reader{bytes.NewReader(src)}, imp, config()); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errs.Wrap(errs.InvalidInput, err, "the image could not be converted")
	}
	return out.Bytes(), nil
}
