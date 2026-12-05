//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"image"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"golang.org/x/image/webp"

	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
)

// The templates are synthetic AcroForm PDFs written by hack/genforms (`just
// fixtures`): text fields in Helvetica, single-line and multi-line, on a
// tinted page background.
const formsDir = "../testdata/fixtures/forms"

func readTemplate(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(formsDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fill(t *testing.T, srv *server, templateSha string, fields map[string]string, flatten bool) (*pdfv1.Output, error) {
	t.Helper()
	r, err := srv.client.FillForm(context.Background(), connect.NewRequest(&pdfv1.FillFormRequest{
		TemplateSha256: templateSha, Fields: fields, Flatten: flatten,
	}))
	if err != nil {
		return nil, err
	}
	return r.Msg.Output, nil
}

func TestInspectTemplate(t *testing.T) {
	srv := startServer(t, nil)
	h := upload(t, srv.client, readTemplate(t, "application_form.pdf"), "application/pdf")
	r, err := srv.client.Inspect(context.Background(), connect.NewRequest(&pdfv1.InspectRequest{InputSha256: h}))
	if err != nil {
		t.Fatal(err)
	}
	m := r.Msg
	if m.Encrypted || m.PageCount != 1 || len(m.Pages) != 1 || len(m.Fields) != 8 {
		t.Fatalf("inspect: %v", m)
	}
	if p := m.Pages[0]; !approx(p.WidthPt, 595.3, 1) || !approx(p.HeightPt, 841.9, 1) || p.Rotation != 0 {
		t.Errorf("page %v", p)
	}
	names := map[string]bool{}
	for _, f := range m.Fields {
		names[f.Name] = true
		if f.Type != pdfv1.FormFieldType_FORM_FIELD_TYPE_TEXT || len(f.Pages) != 1 || f.Pages[0] != 1 {
			t.Errorf("field %v", f)
		}
	}
	for _, want := range []string{"FormTitle", "ApplicantName", "ReferenceID", "Approval/Date"} {
		if !names[want] {
			t.Errorf("no field %q in %v", want, names)
		}
	}
	// Inspect keeps the input: it can be inspected again, then filled.
	if _, err := srv.client.Inspect(context.Background(), connect.NewRequest(&pdfv1.InspectRequest{InputSha256: h})); err != nil {
		t.Fatalf("second inspect: %v", err)
	}
}

func TestFillTemplateWithLatinCyrillicAndCJK(t *testing.T) {
	srv := startServer(t, nil)
	h := upload(t, srv.client, readTemplate(t, "application_form.pdf"), "application/pdf")
	values := map[string]string{
		"FormTitle":        "Change Request",
		"ApplicantName":    "Анна Иванова-Петрова",
		"OrganisationName": "Ελληνική Τράπεζα",
		"ReferenceID":      "ref:example:123456789abcdefghi",
		"ApplicantEmail":   "anna@example.org",
		"SubmissionDate":   "04.12.2026",
		"Approval/Date":    "05.12.2026",
	}
	values["ApplicantName"] = "Анна 田中太郎 你好"
	out, err := fill(t, srv, h, values, false)
	if err != nil {
		t.Fatal(err)
	}
	pdf := fetchPDF(t, out)
	if out.PageCount != 1 {
		t.Fatalf("pages %d", out.PageCount)
	}
	text := squash(pdfText(t, pdf, 1, 1))
	for k, v := range values {
		if !strings.Contains(text, squash(v)) {
			t.Errorf("field %s: the text lacks %q", k, v)
		}
	}
	// Still a form: Inspect reads the values back.
	h2 := upload(t, srv.client, pdf, "application/pdf")
	r, err := srv.client.Inspect(context.Background(), connect.NewRequest(&pdfv1.InspectRequest{InputSha256: h2}))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range r.Msg.Fields {
		got[f.Name] = f.Value
	}
	if got["ApplicantName"] != values["ApplicantName"] || got["ApplicantEmail"] != "anna@example.org" {
		t.Errorf("values read back: %v", got)
	}
	name := "forms-application-filled"
	assertGolden(t, name, rasterize(t, pdf, 1))

	// Flattened: the same page, no form.
	flat, err := fill(t, srv, h, values, true)
	if err != nil {
		t.Fatal(err)
	}
	flatPDF := fetchPDF(t, flat)
	if flat.OutputSha256 == out.OutputSha256 {
		t.Fatal("flatten is part of the identity of the output")
	}
	h3 := upload(t, srv.client, flatPDF, "application/pdf")
	r, err = srv.client.Inspect(context.Background(), connect.NewRequest(&pdfv1.InspectRequest{InputSha256: h3}))
	if err != nil || len(r.Msg.Fields) != 0 || r.Msg.PageCount != 1 {
		t.Fatalf("a flattened PDF has no fields: %v %v", r, err)
	}
	if !strings.Contains(squash(pdfText(t, flatPDF, 1, 1)), squash(values["ReferenceID"])) {
		t.Fatal("flattening kept no text")
	}
	assertGolden(t, name+"-flat", rasterize(t, flatPDF, 1))
}

func TestFillMultilineAndManyFields(t *testing.T) {
	srv := startServer(t, nil)
	h := upload(t, srv.client, readTemplate(t, "statement_form.pdf"), "application/pdf")
	statement := "I certify that this document was issued to the person named above, " +
		"that its content was checked against the original papers, and that the copy attached to it is true."
	statement += " 私は、この文書が上記の人物に発行されたことを証明します。我证明此文件已签发给上述人员。"
	values := map[string]string{
		"DocumentType": "Statement",
		"SignerName":   "Д-р Иван Петров",
		"Statement":    statement,
		"Translation":  "Заявление о подлинности: " + statement[:60],
		"ReferenceID":  "ref:example:abcdef0123456789",
	}
	out, err := fill(t, srv, h, values, true)
	if err != nil {
		t.Fatal(err)
	}
	pdf := fetchPDF(t, out)
	text := squash(pdfText(t, pdf, 1, 1))
	for k, v := range values {
		want := squash(v)
		if k == "Statement" {
			want = squash(statement[:70]) // the first lines of the wrapped value
		}
		if !strings.Contains(text, want) {
			t.Errorf("field %s: the text lacks %q", k, want)
		}
	}
	name := "forms-statement-flat"
	assertGolden(t, name, rasterize(t, pdf, 1))

	// All 51 fields of the third template, in one call.
	h2 := upload(t, srv.client, readTemplate(t, "signatories_form.pdf"), "application/pdf")
	r, err := srv.client.Inspect(context.Background(), connect.NewRequest(&pdfv1.InspectRequest{InputSha256: h2}))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Msg.Fields) != 51 {
		t.Fatalf("fields: %d", len(r.Msg.Fields))
	}
	all := map[string]string{}
	for _, f := range r.Msg.Fields {
		all[f.Name] = "v " + f.Name
	}
	big, err := fill(t, srv, h2, all, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := squash(pdfText(t, fetchPDF(t, big), 1, 1)); !strings.Contains(got, "vSignatory1Name") {
		t.Fatalf("filled text missing: %.200s", got)
	}
}

func TestFillIsIdempotentAndKeepsTheTemplate(t *testing.T) {
	srv := startServer(t, nil)
	tpl := readTemplate(t, "application_form.pdf")
	h := upload(t, srv.client, tpl, "application/pdf")
	first, err := fill(t, srv, h, map[string]string{"FormTitle": "One"}, false)
	if err != nil {
		t.Fatal(err)
	}
	// Same call again: the stored output, no new fill.
	again, err := fill(t, srv, h, map[string]string{"FormTitle": "One"}, false)
	if err != nil || again.OutputSha256 != first.OutputSha256 {
		t.Fatalf("repeat: %v %v", again, err)
	}
	// Other values on the same template without uploading it again.
	other, err := fill(t, srv, h, map[string]string{"FormTitle": "Two"}, false)
	if err != nil || other.OutputSha256 == first.OutputSha256 {
		t.Fatalf("the template should still be there: %v %v", other, err)
	}
	if !strings.Contains(squash(pdfText(t, fetchPDF(t, other), 1, 1)), "Two") {
		t.Fatal("second fill lacks its value")
	}
}

func TestFillRefusals(t *testing.T) {
	srv := startServer(t, nil)
	h := upload(t, srv.client, readTemplate(t, "application_form.pdf"), "application/pdf")
	_, err := fill(t, srv, h, map[string]string{"NoSuchField": "x"}, false)
	if code(err) != connect.CodeInvalidArgument || ownCode(err) != "InvalidInput" || !strings.Contains(err.Error(), "NoSuchField") {
		t.Fatalf("unknown field: %v", err)
	}
	_, err = fill(t, srv, strings.Repeat("0", 64), map[string]string{"ApplicantName": "x"}, false)
	if code(err) != connect.CodeNotFound {
		t.Fatalf("missing template: %v", err)
	}
	notPDF := upload(t, srv.client, zipFiles(t, map[string]string{"index.html": "x"}), "application/zip")
	_, err = fill(t, srv, notPDF, map[string]string{"ApplicantName": "x"}, false)
	if code(err) != connect.CodeInvalidArgument {
		t.Fatalf("not a PDF: %v", err)
	}
	_, err = fill(t, srv, "nope", nil, false)
	if code(err) != connect.CodeInvalidArgument {
		t.Fatalf("bad hash: %v", err)
	}
}

// download fetches a thumbnail and decodes it.
func download(t *testing.T, url string) ([]byte, string, image.Image) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download %d %s", resp.StatusCode, truncate(b))
	}
	ct := resp.Header.Get("Content-Type")
	var img image.Image
	if ct == "image/webp" {
		img, err = webp.Decode(bytes.NewReader(b))
	} else {
		img, _, err = image.Decode(bytes.NewReader(b))
	}
	if err != nil {
		t.Fatalf("decode %s: %v", ct, err)
	}
	return b, ct, img
}

func TestThumbnails(t *testing.T) {
	requireTool(t, "pdftoppm")
	srv := startServer(t, nil)
	report, err := renderZip(t, srv.client, zipDir(t, reportDir), &pdfv1.RenderOptions{PageSize: pageName("A4")})
	if err != nil {
		t.Fatal(err)
	}
	pdf := fetchPDF(t, report)
	h := upload(t, srv.client, pdf, "application/pdf")

	thumb := func(page, width int32, format pdfv1.ThumbnailFormat) (*pdfv1.ThumbnailResponse, error) {
		r, err := srv.client.Thumbnail(context.Background(), connect.NewRequest(&pdfv1.ThumbnailRequest{
			InputSha256: h, Page: page, WidthPx: width, Format: format,
		}))
		if err != nil {
			return nil, err
		}
		return r.Msg, nil
	}

	png, err := thumb(2, 240, pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_PNG)
	if err != nil {
		t.Fatal(err)
	}
	if png.ContentType != "image/png" || png.WidthPx != 240 || png.HeightPx < 337 || png.HeightPx > 342 || png.Page != 2 || png.PageCount != report.PageCount {
		t.Fatalf("png response: %v", png)
	}
	b, ct, img := download(t, png.DownloadUrl)
	if ct != "image/png" || int64(len(b)) != png.Size || img.Bounds().Dx() != 240 || img.Bounds().Dy() != int(png.HeightPx) {
		t.Fatalf("png download: %s %d %v", ct, len(b), img.Bounds())
	}
	assertGolden(t, "thumbnail-report-p2", img)

	// The default is page 1, 400 px, PNG.
	def, err := thumb(0, 0, pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_UNSPECIFIED)
	if err != nil || def.Page != 1 || def.WidthPx != 400 || def.ContentType != "image/png" {
		t.Fatalf("defaults: %v %v", def, err)
	}

	// Repeat: the same image, answered from the store.
	again, err := thumb(2, 240, pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_PNG)
	if err != nil || again.OutputSha256 != png.OutputSha256 || again.HeightPx != png.HeightPx || again.Size != png.Size || again.PageCount != png.PageCount {
		t.Fatalf("repeat: %v %v", again, err)
	}

	if _, err := exec.LookPath("cwebp"); err == nil {
		w, err := thumb(1, 200, pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_WEBP)
		if err != nil {
			t.Fatal(err)
		}
		_, ct, img := download(t, w.DownloadUrl)
		if ct != "image/webp" || w.ContentType != "image/webp" || img.Bounds().Dx() != 200 {
			t.Fatalf("webp: %s %v", ct, w)
		}
		if w.OutputSha256 == png.OutputSha256 {
			t.Fatal("format is part of the identity")
		}
	}

	for name, c := range map[string]struct {
		page, width int32
		format      pdfv1.ThumbnailFormat
	}{
		"page past the end": {int32(report.PageCount) + 1, 200, pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_PNG},
		"negative page":     {-1, 200, pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_PNG},
		"tiny":              {1, 8, pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_PNG},
		"huge":              {1, 9000, pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_PNG},
		"unknown format":    {1, 100, pdfv1.ThumbnailFormat(9)},
	} {
		if _, err := thumb(c.page, c.width, c.format); code(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMergeKeepsTextSelectable(t *testing.T) {
	srv := startServer(t, nil)
	a, err := renderHTML(srv.client, "<h1>Selectable first</h1>", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := renderHTML(srv.client, "<h1>Selectable second</h1>", nil)
	if err != nil {
		t.Fatal(err)
	}
	ha, hb := upload(t, srv.client, fetchPDF(t, a), "application/pdf"), upload(t, srv.client, fetchPDF(t, b), "application/pdf")
	r, err := srv.client.Merge(context.Background(), connect.NewRequest(&pdfv1.MergeRequest{InputSha256S: []string{ha, hb}}))
	if err != nil {
		t.Fatal(err)
	}
	pdf := fetchPDF(t, r.Msg.Output)
	text := squash(pdfText(t, pdf, 1, 2))
	if !strings.Contains(text, "Selectablefirst") || !strings.Contains(text, "Selectablesecond") || r.Msg.Output.PageCount != 2 {
		t.Fatalf("merged text: %q", text)
	}
	// No raster page: the merged file carries no image.
	if bytes.Contains(pdf, []byte("/Subtype /Image")) || bytes.Contains(pdf, []byte("/Subtype/Image")) {
		t.Error("a merged PDF must not turn text into pictures")
	}
}
