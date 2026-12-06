package toolbox_test

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/truvity/pdf/errs"
	"github.com/truvity/pdf/toolbox"
)

// formJSON describes a one-page form with one field of each kind that
// FillForm supports: pdfcpu builds the fixture, so no binary is committed.
const formJSON = `{
 "paper": "A4P", "origin": "LowerLeft",
 "pages": {"1": {"content": {
  "textfield": [
   {"id":"name","value":"","pos":[50,700],"width":200,"height":20,"bgCol":"#eeeeee",
    "font":{"name":"Helvetica","size":12},"border":{"width":1,"color":"#000000"}},
   {"id":"notes","value":"","pos":[50,600],"width":120,"height":60,"multiline":true,
    "font":{"name":"Helvetica","size":10},"border":{"width":1,"color":"#000000"}},
   {"id":"code","value":"","pos":[50,650],"width":160,"height":20,"comb":true,"maxlen":8,
    "font":{"name":"Helvetica","size":12},"border":{"width":1,"color":"#000000"}}],
  "checkbox": [{"id":"agree","default":false,"pos":[50,560],"width":15,"height":15}],
  "radiobuttongroup": [{"id":"colour","pos":[50,520],"width":100,"default":"red",
    "buttons":{"values":["red","green"],
     "label":{"value":"Colour","width":40,"font":{"name":"Helvetica","size":10}}}}],
  "combobox": [{"id":"country","options":["NL","DE","RU"],"default":"NL","pos":[50,480],"width":100,"height":20,"font":{"name":"Helvetica","size":12}}]
 }}}
}`

func formPDF(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := api.Create(ctx, nil, strings.NewReader(formJSON), &out, model.NewStatelessConfiguration()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func testFonts(t *testing.T) *toolbox.FontSet {
	t.Helper()
	paths := toolbox.DefaultFontFiles()
	if len(paths) == 0 {
		t.Skip("no TrueType form fonts installed")
	}
	fs, err := toolbox.NewFontSet(paths)
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func hasCJK(fs *toolbox.FontSet) bool {
	for _, f := range fs.Fonts() {
		if f.Glyph('漢') != 0 {
			return true
		}
	}
	return false
}

func fields(t *testing.T, pdf []byte) map[string]toolbox.Field {
	t.Helper()
	info, err := toolbox.Inspect(ctx, pdf)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]toolbox.Field{}
	for _, f := range info.Fields {
		m[f.Name] = f
	}
	return m
}

func TestInspectFormFields(t *testing.T) {
	info, err := toolbox.Inspect(ctx, formPDF(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.Encrypted || len(info.Pages) != 1 || info.Pages[0].Width < 595 || info.Pages[0].Width > 596 || info.Pages[0].Height < 841 {
		t.Fatalf("info %+v", info)
	}
	want := map[string]toolbox.FieldType{
		"name": toolbox.FieldText, "notes": toolbox.FieldText, "code": toolbox.FieldText, "agree": toolbox.FieldCheckbox,
		"colour": toolbox.FieldRadio, "country": toolbox.FieldCombo,
	}
	got := fields(t, formPDF(t))
	for n, typ := range want {
		if got[n].Type != typ || len(got[n].Pages) != 1 || got[n].Pages[0] != 1 {
			t.Errorf("field %s: %+v, want type %d", n, got[n], typ)
		}
	}
	if len(got) != len(want) {
		t.Errorf("fields: %v", got)
	}
}

func TestInspectPlainAndBad(t *testing.T) {
	info, err := toolbox.Inspect(ctx, a4Pages(t, 3))
	if err != nil || len(info.Pages) != 3 || len(info.Fields) != 0 || info.Encrypted {
		t.Fatalf("plain: %+v %v", info, err)
	}
	if _, err := toolbox.Inspect(ctx, []byte("not a pdf")); errs.CodeOf(err) != errs.UnsupportedType {
		t.Fatalf("not a pdf: %v", err)
	}
	if _, err := toolbox.Inspect(ctx, []byte("%PDF-1.7 garbage")); errs.CodeOf(err) != errs.InvalidInput {
		t.Fatalf("garbage: %v", err)
	}
}

func TestInspectEncrypted(t *testing.T) {
	conf := model.NewStatelessConfiguration()
	conf.UserPW, conf.OwnerPW = "user", "owner"
	conf.Cmd = model.ENCRYPT
	var out bytes.Buffer
	if err := api.Encrypt(ctx, bytes.NewReader(a4Pages(t, 1)), &out, conf); err != nil {
		t.Fatal(err)
	}
	info, err := toolbox.Inspect(ctx, out.Bytes())
	if err != nil || !info.Encrypted || len(info.Pages) != 0 {
		t.Fatalf("encrypted: %+v %v", info, err)
	}
	opt := toolbox.FillOptions{Fonts: testFonts(t)}
	if _, err := toolbox.FillForm(ctx, out.Bytes(), map[string]string{"a": "b"}, opt); errs.CodeOf(err) != errs.UnsupportedType {
		t.Fatalf("fill encrypted: %v", err)
	}
}

func TestFillFormValues(t *testing.T) {
	fs := testFonts(t)
	values := map[string]string{
		"name":    "Anna Ivanova-Smith",
		"notes":   "First line\nSecond line that is long enough to wrap around the narrow box",
		"code":    "AB12",
		"agree":   "true",
		"colour":  "green",
		"country": "DE",
	}
	out, err := toolbox.FillForm(ctx, formPDF(t), values, toolbox.FillOptions{Fonts: fs})
	if err != nil {
		t.Fatal(err)
	}
	got := fields(t, out)
	for n, want := range map[string]string{"name": values["name"], "code": "AB12", "agree": "Yes", "colour": "green", "country": "DE"} {
		if got[n].Value != want {
			t.Errorf("%s = %q, want %q", n, got[n].Value, want)
		}
	}
	if !strings.HasPrefix(got["notes"].Value, "First line\nSecond") {
		t.Errorf("notes = %q", got["notes"].Value)
	}
	if n, err := toolbox.PageCount(ctx, out); err != nil || n != 1 {
		t.Fatalf("pages %d %v", n, err)
	}
}

func TestFillFormRefusals(t *testing.T) {
	fs := testFonts(t)
	form := formPDF(t)
	cases := map[string]map[string]string{
		"unknown field":       {"nope": "x"},
		"bad combo option":    {"country": "FR"},
		"bad radio state":     {"colour": "blue"},
		"bad checkbox state":  {"agree": "maybe"},
		"too long for maxlen": {"code": "123456789"},
	}
	for name, vals := range cases {
		_, err := toolbox.FillForm(ctx, form, vals, toolbox.FillOptions{Fonts: fs})
		if errs.CodeOf(err) != errs.InvalidInput {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := toolbox.FillForm(ctx, form, map[string]string{"nope": "x", "other": "y"}, toolbox.FillOptions{Fonts: fs})
	if err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("the unknown names should be listed: %v", err)
	}
	_, err = toolbox.FillForm(ctx, []byte("not a pdf"), map[string]string{"name": "x"}, toolbox.FillOptions{Fonts: fs})
	if errs.CodeOf(err) != errs.UnsupportedType {
		t.Errorf("not a pdf: %v", err)
	}
	if _, err := toolbox.FillForm(ctx, form, map[string]string{"name": "x"}, toolbox.FillOptions{}); errs.CodeOf(err) != errs.Internal {
		t.Errorf("no fonts should be an internal error: %v", err)
	}
}

func TestFillFormUnmappedCharacter(t *testing.T) {
	fs := testFonts(t)
	hieroglyph := "A\U00013000B" // in none of the bundled fonts
	for _, f := range fs.Fonts() {
		if f.Glyph('\U00013000') != 0 {
			t.Skip("a bundled font has the test character")
		}
	}
	_, err := toolbox.FillForm(ctx, formPDF(t), map[string]string{"name": hieroglyph}, toolbox.FillOptions{Fonts: fs})
	if errs.CodeOf(err) != errs.InvalidInput || !strings.Contains(err.Error(), "U+13000") {
		t.Fatalf("want a refusal naming the code point: %v", err)
	}
	out, err := toolbox.FillForm(ctx, formPDF(t), map[string]string{"name": hieroglyph}, toolbox.FillOptions{Fonts: fs, ReplaceUnmapped: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := fields(t, out)["name"].Value; got != hieroglyph {
		t.Errorf("the field keeps the requested value, got %q", got)
	}
}

func TestFillFormNonLatinAndFlatten(t *testing.T) {
	fs := testFonts(t)
	value := "Привет, мир — Ελληνικά"
	if hasCJK(fs) {
		value += " 漢字 日本語 你好"
	}
	out, err := toolbox.FillForm(ctx, formPDF(t), map[string]string{"name": value, "agree": "true"}, toolbox.FillOptions{Fonts: fs, Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	info, err := toolbox.Inspect(ctx, out)
	if err != nil || len(info.Fields) != 0 || len(info.Pages) != 1 {
		t.Fatalf("a flattened PDF has no form: %+v %v", info, err)
	}
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext is not installed")
	}
	text := pdftotext(t, out)
	for _, want := range strings.Fields(value) {
		if want != "—" && !strings.Contains(text, want) {
			t.Errorf("the flattened text lacks %q:\n%s", want, text)
		}
	}
}

func pdftotext(t *testing.T, pdf []byte) string {
	t.Helper()
	cmd := exec.Command("pdftotext", "-", "-")
	cmd.Stdin = bytes.NewReader(pdf)
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFlattenWithoutAForm(t *testing.T) {
	in := a4Pages(t, 2)
	out, err := toolbox.Flatten(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := toolbox.PageCount(ctx, out); err != nil || n != 2 {
		t.Fatalf("pages %d %v", n, err)
	}
}

func TestFontSubsetKeepsOnlyUsedGlyphs(t *testing.T) {
	fs := testFonts(t)
	f := fs.Fonts()[0]
	a, b := f.Glyph('A'), f.Glyph('B')
	small, err := f.Subset(map[uint16]bool{a: true})
	if err != nil {
		t.Fatal(err)
	}
	both, err := f.Subset(map[uint16]bool{a: true, b: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(small) >= len(both) || len(both) > 200<<10 {
		t.Fatalf("subset sizes: one glyph %d, two glyphs %d", len(small), len(both))
	}
	if !bytes.HasPrefix(small, []byte("\x00\x01\x00\x00")) {
		t.Fatalf("a subset is a TrueType file, got %q", small[:4])
	}
}

func TestLoadFontRefusesCFF(t *testing.T) {
	if _, err := toolbox.ParseFont("x.otf", []byte("OTTO\x00\x00\x00\x00\x00\x00\x00\x00")); err == nil || !strings.Contains(err.Error(), "CFF") {
		t.Fatalf("want a CFF refusal: %v", err)
	}
	if _, err := toolbox.ParseFont("x.ttc", []byte("ttcf\x00\x00\x00\x00\x00\x00\x00\x00")); err == nil {
		t.Fatal("collections are refused")
	}
}

func TestMergeKeepsTextSelectable(t *testing.T) {
	fs := testFonts(t)
	a, err := toolbox.FillForm(ctx, formPDF(t), map[string]string{"name": "Selectable alpha"}, toolbox.FillOptions{Fonts: fs, Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	b, err := toolbox.FillForm(ctx, formPDF(t), map[string]string{"name": "Selectable beta"}, toolbox.FillOptions{Fonts: fs, Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	merged, err := toolbox.Merge(ctx, [][]byte{a, b}, toolbox.PDFLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext is not installed")
	}
	text := pdftotext(t, merged)
	if !strings.Contains(text, "Selectable alpha") || !strings.Contains(text, "Selectable beta") {
		t.Fatalf("a merged PDF must keep its text as text:\n%s", text)
	}
}
