// Package toolbox does the PDF operations that need no browser: image to
// PDF, resizing to a paper size, merging, and reading page counts and sizes.
package toolbox

import (
	"bytes"
	"context"
	"errors"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"

	"github.com/truvity/pdf/errs"
)

// config is the pdfcpu configuration of every operation. The stateless one
// never touches the disk: the default would create a configuration
// directory under $HOME, which does not exist (or is read-only) on Lambda
// and in containers.
func config() *model.Configuration {
	c := model.NewStatelessConfiguration()
	c.WriteXRefStream = true
	c.WriteObjectStream = true
	return c
}

// PageCount returns the number of pages of a PDF.
func PageCount(ctx context.Context, pdf []byte) (int, error) {
	n, err := api.PageCount(ctx, bytes.NewReader(pdf), config())
	if err != nil {
		return 0, mapPDFError(err)
	}
	return n, nil
}

// PageDims returns each page's size in PDF points (1/72 in).
func PageDims(ctx context.Context, pdf []byte) ([]types.Dim, error) {
	d, err := api.PageDims(ctx, bytes.NewReader(pdf), config())
	if err != nil {
		return nil, mapPDFError(err)
	}
	return d, nil
}

// IsPDF reports whether data starts like a PDF (the header may be preceded
// by up to 1 KiB of junk, as the format allows).
func IsPDF(data []byte) bool {
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	return bytes.Contains(head, []byte("%PDF-"))
}

// mapPDFError turns pdfcpu failures into typed errors. pdfcpu messages can
// quote object content, so they are never passed on.
func mapPDFError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, pdfcpu.ErrWrongPassword):
		return errs.Wrap(errs.UnsupportedType, err, "encrypted PDFs are not supported")
	}
	var e *errs.Error
	if errors.As(err, &e) {
		return e
	}
	return errs.Wrap(errs.InvalidInput, err, "the PDF could not be read")
}
