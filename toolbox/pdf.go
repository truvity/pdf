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

// Resize scales every page of a PDF to the given paper size, keeping the
// content's aspect ratio and centring it on the new page. A page already of
// that size is left as it is. Landscape pages stay landscape.
func Resize(ctx context.Context, pdf []byte, size PageSize) ([]byte, error) {
	if !IsPDF(pdf) {
		return nil, errs.New(errs.UnsupportedType, "the input is not a PDF")
	}
	if _, err := PageCount(ctx, pdf); err != nil {
		return nil, err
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

// Merge concatenates PDFs in order.
func Merge(ctx context.Context, pdfs [][]byte) ([]byte, error) {
	if len(pdfs) == 0 {
		return nil, errs.Invalid("nothing to merge")
	}
	rs := make([]io.ReadSeeker, 0, len(pdfs))
	for i, p := range pdfs {
		if !IsPDF(p) {
			return nil, errs.New(errs.UnsupportedType, "input %d is not a PDF", i+1)
		}
		if _, err := PageCount(ctx, p); err != nil {
			return nil, annotate(err, i+1)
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
