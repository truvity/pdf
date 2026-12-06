package toolbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"

	"github.com/truvity/pdf/errs"
)

// PDFLimits caps what a PDF operation may cost.
type PDFLimits struct {
	// MaxPages refuses a PDF (for Merge, the pages of all inputs together)
	// with more pages (default DefaultMaxPages).
	MaxPages int
}

// DefaultMaxPages is the default page cap.
const DefaultMaxPages = 200

func (l PDFLimits) maxPages() int {
	if l.MaxPages <= 0 {
		return DefaultMaxPages
	}
	return l.MaxPages
}

// Resize scales every page of a PDF to the given paper size, keeping the
// content's aspect ratio and centring it on the new page. A page already of
// that size is left as it is. Landscape pages stay landscape. A PDF with more
// than lim.MaxPages pages is refused (TooLarge).
func Resize(ctx context.Context, pdf []byte, size PageSize, lim PDFLimits) ([]byte, error) {
	if !IsPDF(pdf) {
		return nil, errs.New(errs.UnsupportedType, "the input is not a PDF")
	}
	n, err := PageCount(ctx, pdf)
	if err != nil {
		return nil, err
	}
	if n > lim.maxPages() {
		return nil, errs.TooBig("the document has more than %d pages", lim.maxPages())
	}
	res, err := pdfcpu.ParseResizeConfig("form:"+string(size), types.POINTS)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err, "resize configuration")
	}
	var out bytes.Buffer
	if err := api.Resize(ctx, bytes.NewReader(pdf), &out, nil, res, config()); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, mapPDFError(err)
	}
	return out.Bytes(), nil
}

// Merge concatenates PDFs in order. The result may have at most lim.MaxPages
// pages (TooLarge otherwise); the check runs before anything is merged.
func Merge(ctx context.Context, pdfs [][]byte, lim PDFLimits) ([]byte, error) {
	if len(pdfs) == 0 {
		return nil, errs.Invalid("nothing to merge")
	}
	rs := make([]io.ReadSeeker, 0, len(pdfs))
	total := 0
	for i, p := range pdfs {
		if !IsPDF(p) {
			return nil, errs.New(errs.UnsupportedType, "input %d is not a PDF", i+1)
		}
		n, err := PageCount(ctx, p)
		if err != nil {
			return nil, annotate(err, i+1)
		}
		if total += n; total > lim.maxPages() {
			return nil, errs.TooBig("the merged document would have more than %d pages", lim.maxPages())
		}
		rs = append(rs, bytes.NewReader(p))
	}
	if len(rs) == 1 {
		return pdfs[0], nil
	}
	var out bytes.Buffer
	if err := api.MergeRaw(ctx, rs, &out, false, config()); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, mapPDFError(err)
	}
	return out.Bytes(), nil
}

// annotate adds the 1-based input index to a typed error's message.
func annotate(err error, n int) error {
	var e *errs.Error
	if errors.As(err, &e) {
		return &errs.Error{Code: e.Code, Message: e.Message + " (input " + strconv.Itoa(n) + ")", Cause: e.Cause}
	}
	return err
}
