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
	if lim.MaxPixels <= 0 {
		lim.MaxPixels = DefaultMaxPixels
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errs.Wrap(errs.UnsupportedType, err, "the input is not a PNG, JPEG or WebP image")
	}
	if format != "png" && format != "jpeg" && format != "webp" {
		return nil, errs.New(errs.UnsupportedType, "image format %q is not supported", format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, errs.Invalid("the image has no pixels")
	}
	if int64(cfg.Width)*int64(cfg.Height) > lim.MaxPixels {
		return nil, errs.TooBig("the image has more than %d pixels", lim.MaxPixels)
	}

	w, h := cfg.Width, cfg.Height
	src := data
	if format == "jpeg" {
		if o := jpegOrientation(data); o > 1 {
			img, err := jpeg.Decode(bytes.NewReader(data))
			if err != nil {
				return nil, errs.Wrap(errs.InvalidInput, err, "the JPEG could not be decoded")
			}
			img = orient(img, o)
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
				return nil, errs.Wrap(errs.Internal, err, "re-encoding the JPEG failed")
			}
			src = buf.Bytes()
			b := img.Bounds()
			w, h = b.Dx(), b.Dy()
		}
	}

	dim := size.Dim()
	if w > h {
		dim = types.Dim{Width: dim.Height, Height: dim.Width}
	}
	imp := &pdfcpu.Import{
		PageDim:  &dim,
		PageSize: string(size),
		UserDim:  true,
		Pos:      types.Center,
		Scale:    1,
		InpUnit:  types.POINTS,
	}
	var out bytes.Buffer
	if err := api.ImportImages(ctx, nil, &out, []io.Reader{bytes.NewReader(src)}, imp, config()); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errs.Wrap(errs.InvalidInput, err, "the image could not be converted")
	}
	return out.Bytes(), nil
}
