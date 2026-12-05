package api_test

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/truvity/pdf/errs"
	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
	"github.com/truvity/pdf/toolbox"
)

const oneField = `{"paper":"A4P","origin":"LowerLeft","pages":{"1":{"content":{"textfield":[
 {"id":"who","value":"","pos":[50,700],"width":200,"height":20,"font":{"name":"Helvetica","size":12}}]}}}}`

func formPDF(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := api.Create(context.Background(), nil, strings.NewReader(oneField), &out, model.NewStatelessConfiguration()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func codeIs(t *testing.T, what string, err error, want connect.Code, own errs.Code) {
	t.Helper()
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != want || ce.Meta().Get("Pdf-Error-Code") != string(own) {
		t.Errorf("%s: got %v, want %v/%s", what, err, want, own)
	}
}

func TestFillFormValidationAndFlow(t *testing.T) {
	if len(toolbox.DefaultFontFiles()) == 0 {
		t.Skip("no TrueType form fonts installed")
	}
	e := start(t, nil)
	c := e.as("alice")
	ctx := context.Background()
	h := upload(t, c, formPDF(t), "application/pdf")

	fill := func(m *pdfv1.FillFormRequest) (*pdfv1.FillFormResponse, error) {
		r, err := c.FillForm(ctx, connect.NewRequest(m))
		if err != nil {
			return nil, err
		}
		return r.Msg, nil
	}
	_, err := fill(&pdfv1.FillFormRequest{TemplateSha256: "xyz"})
	codeIs(t, "bad hash", err, connect.CodeInvalidArgument, errs.InvalidInput)
	_, err = fill(&pdfv1.FillFormRequest{TemplateSha256: h, Fields: map[string]string{"": "x"}})
	codeIs(t, "empty name", err, connect.CodeInvalidArgument, errs.InvalidInput)
	_, err = fill(&pdfv1.FillFormRequest{TemplateSha256: h, Fields: map[string]string{"who": "x"}, Font: &pdfv1.FontOptions{MinSize: -1}})
	codeIs(t, "min size", err, connect.CodeInvalidArgument, errs.InvalidInput)
	_, err = fill(&pdfv1.FillFormRequest{TemplateSha256: h, Fields: map[string]string{"missing": "x"}})
	codeIs(t, "unknown field", err, connect.CodeInvalidArgument, errs.InvalidInput)

	ok, err := fill(&pdfv1.FillFormRequest{TemplateSha256: h, Fields: map[string]string{"who": "Анна"}, Flatten: true})
	if err != nil || ok.Output.PageCount != 1 || ok.Output.Size == 0 || ok.Output.DownloadUrl == "" {
		t.Fatalf("fill: %v %v", ok, err)
	}
	// Another caller does not see the template.
	_, err = e.as("bob").FillForm(ctx, connect.NewRequest(&pdfv1.FillFormRequest{TemplateSha256: h, Fields: map[string]string{"who": "x"}}))
	codeIs(t, "other caller", err, connect.CodeNotFound, errs.NotFound)
	// The template is not consumed, and a repeat is answered from the store.
	again, err := fill(&pdfv1.FillFormRequest{TemplateSha256: h, Fields: map[string]string{"who": "Анна"}, Flatten: true})
	if err != nil || again.Output.OutputSha256 != ok.Output.OutputSha256 {
		t.Fatalf("repeat: %v %v", again, err)
	}
	if _, err := fill(&pdfv1.FillFormRequest{TemplateSha256: h, Fields: map[string]string{"who": "Other"}}); err != nil {
		t.Fatalf("the template should still be stored: %v", err)
	}
}

func TestInspectAPI(t *testing.T) {
	e := start(t, nil)
	c := e.as("alice")
	ctx := context.Background()
	h := upload(t, c, formPDF(t), "application/pdf")
	r, err := c.Inspect(ctx, connect.NewRequest(&pdfv1.InspectRequest{InputSha256: h}))
	if err != nil {
		t.Fatal(err)
	}
	if r.Msg.PageCount != 1 || len(r.Msg.Fields) != 1 || r.Msg.Fields[0].Name != "who" ||
		r.Msg.Fields[0].Type != pdfv1.FormFieldType_FORM_FIELD_TYPE_TEXT || r.Msg.Encrypted {
		t.Fatalf("inspect: %v", r.Msg)
	}
	_, err = c.Inspect(ctx, connect.NewRequest(&pdfv1.InspectRequest{InputSha256: "bad"}))
	codeIs(t, "bad hash", err, connect.CodeInvalidArgument, errs.InvalidInput)
	_, err = e.as("bob").Inspect(ctx, connect.NewRequest(&pdfv1.InspectRequest{InputSha256: h}))
	codeIs(t, "other caller", err, connect.CodeNotFound, errs.NotFound)
	img := upload(t, c, pngBytes(), "image/png")
	_, err = c.Inspect(ctx, connect.NewRequest(&pdfv1.InspectRequest{InputSha256: img}))
	codeIs(t, "not a pdf", err, connect.CodeInvalidArgument, errs.UnsupportedType)
}

func TestThumbnailAPI(t *testing.T) {
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Skip("pdftoppm is not installed")
	}
	e := start(t, nil)
	c := e.as("alice")
	ctx := context.Background()
	h := upload(t, c, onePagePDF(), "application/pdf")
	r, err := c.Thumbnail(ctx, connect.NewRequest(&pdfv1.ThumbnailRequest{InputSha256: h, WidthPx: 120}))
	if err != nil {
		t.Fatal(err)
	}
	m := r.Msg
	if m.ContentType != "image/png" || m.WidthPx != 120 || m.HeightPx < 169 || m.HeightPx > 171 || m.Page != 1 || m.PageCount != 1 || m.DownloadUrl == "" {
		t.Fatalf("thumbnail: %v", m)
	}
	_, err = c.Thumbnail(ctx, connect.NewRequest(&pdfv1.ThumbnailRequest{InputSha256: h, Page: 2}))
	codeIs(t, "page", err, connect.CodeInvalidArgument, errs.InvalidInput)
	_, err = c.Thumbnail(ctx, connect.NewRequest(&pdfv1.ThumbnailRequest{InputSha256: h, WidthPx: 5}))
	codeIs(t, "width", err, connect.CodeInvalidArgument, errs.InvalidInput)
	_, err = e.as("bob").Thumbnail(ctx, connect.NewRequest(&pdfv1.ThumbnailRequest{InputSha256: h}))
	codeIs(t, "other caller", err, connect.CodeNotFound, errs.NotFound)
	// The input is kept, so another size works.
	if _, err := c.Thumbnail(ctx, connect.NewRequest(&pdfv1.ThumbnailRequest{InputSha256: h, WidthPx: 64})); err != nil {
		t.Fatalf("second size: %v", err)
	}
}
