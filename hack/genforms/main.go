// Command genforms writes the synthetic AcroForm templates that the form
// tests use (testdata/fixtures/forms). The files are produced from scratch,
// byte for byte reproducibly: no Info date, no producer, no third-party
// content. Regenerate them with `just fixtures`.
//
// Every template is one A4 page with a tinted background, a heading band,
// static labels in Helvetica and text fields (Helvetica, single-line or
// multi-line) whose widgets carry a white background and a border.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

const (
	pageW = 595.0
	pageH = 842.0
)

type field struct {
	name      string
	x, y      float64 // lower left, PDF user space
	w, h      float64
	size      float64
	multiline bool
	label     string // drawn above the field; empty for none
}

type label struct {
	x, y float64
	size float64
	bold bool
	text string
}

type template struct {
	file    string
	title   string
	bg      [3]float64
	band    [3]float64
	heading string
	labels  []label
	fields  []field
}

func main() {
	out := flag.String("out", "testdata/fixtures/forms", "directory to write the templates to")
	flag.Parse()
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	for _, t := range templates() {
		if err := os.WriteFile(filepath.Join(*out, t.file), t.pdf(), 0o644); err != nil {
			log.Fatal(err)
		}
	}
}

func templates() []*template {
	return []*template{applicationForm(), statementForm(), signatoriesForm()}
}

// applicationForm: eight single-line fields, one of them with a slash in its
// name.
func applicationForm() *template {
	t := &template{
		file: "application_form.pdf", title: "Sample application form",
		bg: [3]float64{0.94, 0.96, 1}, band: [3]float64{0.15, 0.25, 0.5},
		heading: "Sample application form",
	}
	names := []struct{ name, label string }{
		{"FormTitle", "Form title"},
		{"ApplicantName", "Applicant name"},
		{"OrganisationName", "Organisation name"},
		{"ReferenceID", "Reference ID"},
		{"ApplicantEmail", "Applicant email"},
		{"SubmissionDate", "Submission date"},
		{"Department", "Department"},
		{"Approval/Date", "Approval date"},
	}
	y := pageH - 150
	for _, n := range names {
		t.fields = append(t.fields, field{name: n.name, label: n.label, x: 60, y: y, w: 475, h: 26, size: 12})
		y -= 70
	}
	return t
}

// statementForm: single-line fields plus multi-line ones, which wrap and
// shrink.
func statementForm() *template {
	t := &template{
		file: "statement_form.pdf", title: "Sample statement form",
		bg: [3]float64{1, 0.97, 0.9}, band: [3]float64{0.45, 0.25, 0.1},
		heading: "Sample statement form",
	}
	t.fields = []field{
		{name: "DocumentType", label: "Document type", x: 60, y: pageH - 140, w: 475, h: 26, size: 12},
		{name: "SignerName", label: "Signer name", x: 60, y: pageH - 210, w: 475, h: 26, size: 12},
		{name: "Statement", label: "Statement", x: 60, y: pageH - 380, w: 475, h: 120, size: 11, multiline: true},
		{name: "Translation", label: "Translation of the statement", x: 60, y: pageH - 540, w: 475, h: 100, size: 11, multiline: true},
		{name: "ReferenceID", label: "Reference ID", x: 60, y: pageH - 610, w: 230, h: 26, size: 12},
		{name: "Date", label: "Date", x: 305, y: pageH - 610, w: 230, h: 26, size: 12},
		{name: "Notes", label: "Notes", x: 60, y: pageH - 750, w: 475, h: 80, size: 10, multiline: true},
	}
	return t
}

// signatoriesForm: 51 fields on one page, three per row.
func signatoriesForm() *template {
	t := &template{
		file: "signatories_form.pdf", title: "Sample signatories form",
		bg: [3]float64{0.93, 0.98, 0.93}, band: [3]float64{0.1, 0.4, 0.2},
		heading: "Sample signatories form",
	}
	const rows = 17
	y := pageH - 110.0
	for i := 1; i <= rows; i++ {
		t.labels = append(t.labels, label{x: 40, y: y + 7, size: 9, text: fmt.Sprintf("Signatory %d", i)})
		t.fields = append(t.fields,
			field{name: fmt.Sprintf("Signatory%dName", i), x: 110, y: y, w: 190, h: 20, size: 10},
			field{name: fmt.Sprintf("Signatory%dRole", i), x: 310, y: y, w: 140, h: 20, size: 10},
			field{name: fmt.Sprintf("Signatory%dDate", i), x: 460, y: y, w: 90, h: 20, size: 10},
		)
		y -= 40
	}
	return t
}

type writer struct {
	buf  bytes.Buffer
	offs []int // offs[i] is the offset of object i+1
}

func (w *writer) obj(n int, body string) {
	for len(w.offs) < n {
		w.offs = append(w.offs, 0)
	}
	w.offs[n-1] = w.buf.Len()
	fmt.Fprintf(&w.buf, "%d 0 obj\n%s\nendobj\n", n, body)
}

func (w *writer) stream(n int, dict, data string) {
	w.obj(n, fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data))
}

func esc(s string) string {
	return strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`).Replace(s)
}

func rg(c [3]float64) string { return fmt.Sprintf("%.3f %.3f %.3f", c[0], c[1], c[2]) }

func num(v float64) string {
	s := fmt.Sprintf("%.2f", v)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" {
		return "0"
	}
	return s
}

// pdf lays the objects out as: 1 catalog, 2 pages, 3 page, 4 content,
// 5 Helvetica, 6 Helvetica-Bold, 7 AcroForm, 8 Info, then per field a widget
// and its appearance stream.
func (t *template) pdf() []byte {
	var c strings.Builder
	fmt.Fprintf(&c, "%s rg\n0 0 %s %s re f\n", rg(t.bg), num(pageW), num(pageH))
	fmt.Fprintf(&c, "%s rg\n0 %s %s 60 re f\n", rg(t.band), num(pageH-60), num(pageW))
	fmt.Fprintf(&c, "BT\n1 1 1 rg\n/F2 20 Tf\n40 %s Td\n(%s) Tj\nET\n", num(pageH-38), esc(t.heading))
	text := func(l label) {
		face := "/F1"
		if l.bold {
			face = "/F2"
		}
		fmt.Fprintf(&c, "BT\n0.2 0.2 0.2 rg\n%s %s Tf\n%s %s Td\n(%s) Tj\nET\n", face, num(l.size), num(l.x), num(l.y), esc(l.text))
	}
	for _, l := range t.labels {
		text(l)
	}
	for _, f := range t.fields {
		if f.label != "" {
			text(label{x: f.x, y: f.y + f.h + 5, size: 10, text: f.label})
		}
	}

	var w writer
	w.buf.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	const first = 9
	var refs, kids []string
	for i := range t.fields {
		n := first + 2*i
		refs = append(refs, fmt.Sprintf("%d 0 R", n))
		kids = append(kids, fmt.Sprintf("%d 0 R", n))
	}
	w.obj(1, "<< /Type /Catalog /Pages 2 0 R /AcroForm 7 0 R /Lang (en) >>")
	w.obj(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	w.obj(3, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %s %s] /Contents 4 0 R "+
		"/Resources << /Font << /F1 5 0 R /F2 6 0 R >> >> /Annots [%s] >>", num(pageW), num(pageH), strings.Join(kids, " ")))
	w.stream(4, "", c.String())
	w.obj(5, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	w.obj(6, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold /Encoding /WinAnsiEncoding >>")
	w.obj(7, fmt.Sprintf("<< /Fields [%s] /DA (/Helv 0 Tf 0 g) /DR << /Font << /Helv 5 0 R >> >> >>", strings.Join(refs, " ")))
	w.obj(8, fmt.Sprintf("<< /Title (%s) >>", esc(t.title)))
	for i, f := range t.fields {
		n := first + 2*i
		ff := 0
		if f.multiline {
			ff = 1 << 12
		}
		w.obj(n, fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Tx /T (%s) /Ff %d /F 4 /P 3 0 R "+
			"/Rect [%s %s %s %s] /DA (/Helv %s Tf 0 g) /MK << /BG [1 1 1] /BC [0.4 0.4 0.4] >> "+
			"/AP << /N %d 0 R >> >>",
			esc(f.name), ff, num(f.x), num(f.y), num(f.x+f.w), num(f.y+f.h), num(f.size), n+1))
		w.stream(n+1, fmt.Sprintf("/Type /XObject /Subtype /Form /BBox [0 0 %s %s] /Resources << /Font << /Helv 5 0 R >> >>", num(f.w), num(f.h)),
			fmt.Sprintf("q\n1 g\n0 0 %s %s re f\nQ\nq\n0.4 G\n1 w\n0.5 0.5 %s %s re S\nQ\n/Tx BMC\nEMC", num(f.w), num(f.h), num(f.w-1), num(f.h-1)))
	}

	xref := w.buf.Len()
	fmt.Fprintf(&w.buf, "xref\n0 %d\n0000000000 65535 f \n", len(w.offs)+1)
	for _, o := range w.offs {
		fmt.Fprintf(&w.buf, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&w.buf, "trailer\n<< /Size %d /Root 1 0 R /Info 8 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(w.offs)+1, xref)
	return w.buf.Bytes()
}
