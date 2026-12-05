package toolbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"

	"github.com/truvity/pdf/errs"
)

// FieldType is the kind of an AcroForm field.
type FieldType int

// The kinds of field.
const (
	FieldText FieldType = iota + 1
	FieldCheckbox
	FieldRadio
	FieldCombo
	FieldList
	FieldButton
	FieldSignature
)

// Field describes a form field.
type Field struct {
	// Name is the fully qualified name: the partial names joined with ".".
	Name     string
	Type     FieldType
	ReadOnly bool
	// Pages are the 1-based pages the field is drawn on.
	Pages []int
	// Value is the current value as text (empty when none).
	Value string
}

// PageInfo is the size of a page in points, as displayed.
type PageInfo struct {
	Width, Height float64
	Rotation      int
}

// Info is what Inspect reports.
type Info struct {
	Encrypted bool
	Pages     []PageInfo
	Fields    []Field
}

// Field flag bits (ISO 32000-1 tables 221, 226, 228, 230).
const (
	flagReadOnly   = 1 << 0
	flagMultiline  = 1 << 12
	flagPassword   = 1 << 13
	flagRadio      = 1 << 15
	flagPushButton = 1 << 16
	flagCombo      = 1 << 17
	flagEdit       = 1 << 18
	flagFileSelect = 1 << 20
	flagComb       = 1 << 24
	flagRichText   = 1 << 25
)

type widget struct {
	d    types.Dict
	page int
}

type field struct {
	Field
	flags  int
	da     string
	q      int
	maxLen int
	d      types.Dict // the field dictionary, which holds /V
	opts   []string
	// widgets are the annotations that draw the field.
	widgets []widget
}

// form is an opened PDF and its field list.
type form struct {
	ctx    *model.Context
	acro   types.Dict
	fields []*field
	byName map[string]*field
}

// openPDF reads a PDF for editing. Encrypted PDFs are refused: this package
// does not write encrypted output.
func openPDF(c context.Context, pdf []byte) (*model.Context, error) {
	if !IsPDF(pdf) {
		return nil, errs.New(errs.UnsupportedType, "the input is not a PDF")
	}
	ctx, err := api.ReadValidateAndOptimize(c, bytes.NewReader(pdf), config(), nil)
	if err != nil {
		if c.Err() != nil {
			return nil, c.Err()
		}
		return nil, mapPDFError(err)
	}
	if ctx.Encrypt != nil {
		return nil, errs.New(errs.UnsupportedType, "encrypted PDFs are not supported")
	}
	return ctx, nil
}

func derefDict(ctx *model.Context, o types.Object) types.Dict {
	if o == nil {
		return nil
	}
	d, err := ctx.DereferenceDict(o)
	if err != nil {
		return nil
	}
	return d
}

func derefArray(ctx *model.Context, o types.Object) types.Array {
	if o == nil {
		return nil
	}
	a, err := ctx.DereferenceArray(o)
	if err != nil {
		return nil
	}
	return a
}

func derefInt(ctx *model.Context, o types.Object) (int, bool) {
	if o == nil {
		return 0, false
	}
	i, err := ctx.DereferenceInteger(o)
	if err != nil || i == nil {
		return 0, false
	}
	return i.Value(), true
}

func derefName(ctx *model.Context, o types.Object) string {
	if o == nil {
		return ""
	}
	o, err := ctx.Dereference(o)
	if err != nil {
		return ""
	}
	if n, ok := o.(types.Name); ok {
		return string(n)
	}
	return ""
}

func derefText(ctx *model.Context, o types.Object) string {
	if o == nil {
		return ""
	}
	if o2, err := ctx.Dereference(o); err == nil {
		if n, ok := o2.(types.Name); ok {
			return string(n)
		}
	}
	s, err := ctx.DereferenceText(o)
	if err != nil {
		return ""
	}
	return s
}

// openForm lists the fields of a document. A document without a form gets an
// empty list.
func openForm(c context.Context, ctx *model.Context) (*form, error) {
	f := &form{ctx: ctx, byName: map[string]*field{}}
	root, err := ctx.Catalog()
	if err != nil {
		return nil, mapPDFError(err)
	}
	f.acro = derefDict(ctx, root["AcroForm"])
	if f.acro == nil {
		return f, nil
	}

	// Widget annotations by object number, to learn their pages.
	pageOf := map[int]int{}
	for p := 1; p <= ctx.PageCount; p++ {
		if err := c.Err(); err != nil {
			return nil, err
		}
		pd, _, _, err := ctx.PageDict(c, p, false)
		if err != nil {
			return nil, mapPDFError(err)
		}
		for _, a := range derefArray(ctx, pd["Annots"]) {
			if ref, ok := a.(types.IndirectRef); ok {
				pageOf[ref.ObjectNumber.Value()] = p
			}
		}
	}

	defaultDA := ""
	if s, ok := f.acro["DA"]; ok {
		defaultDA = derefText(ctx, s)
	}
	type inherited struct {
		ft, da string
		ff, q  int
		maxLen int
		opt    types.Object
	}
	seen := map[int]bool{}
	var walk func(o types.Object, prefix string, in inherited, depth int) error
	walk = func(o types.Object, prefix string, in inherited, depth int) error {
		if depth > 32 {
			return errs.New(errs.InvalidInput, "the form's field tree is too deep")
		}
		if ref, ok := o.(types.IndirectRef); ok {
			if seen[ref.ObjectNumber.Value()] {
				return nil
			}
			seen[ref.ObjectNumber.Value()] = true
		}
		d := derefDict(ctx, o)
		if d == nil {
			return nil
		}
		name := prefix
		if t, ok := d["T"]; ok {
			part := derefText(ctx, t)
			if name != "" {
				name += "."
			}
			name += part
		}
		if v := derefName(ctx, d["FT"]); v != "" {
			in.ft = v
		}
		if v, ok := derefInt(ctx, d["Ff"]); ok {
			in.ff = v
		}
		if v, ok := d["DA"]; ok {
			in.da = derefText(ctx, v)
		}
		if v, ok := derefInt(ctx, d["Q"]); ok {
			in.q = v
		}
		if v, ok := derefInt(ctx, d["MaxLen"]); ok {
			in.maxLen = v
		}
		if v, ok := d["Opt"]; ok {
			in.opt = v
		}
		kids := derefArray(ctx, d["Kids"])
		namedKids := false
		for _, k := range kids {
			if kd := derefDict(ctx, k); kd != nil && kd["T"] != nil {
				namedKids = true
				break
			}
		}
		if namedKids {
			for _, k := range kids {
				if err := walk(k, name, in, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		if in.ft == "" || name == "" {
			return nil
		}
		fl := &field{flags: in.ff, da: in.da, q: in.q, maxLen: in.maxLen, d: d}
		fl.Name = name
		fl.ReadOnly = in.ff&flagReadOnly != 0
		if fl.da == "" {
			fl.da = defaultDA
		}
		switch in.ft {
		case "Tx":
			fl.Type = FieldText
		case "Btn":
			switch {
			case in.ff&flagPushButton != 0:
				fl.Type = FieldButton
			case in.ff&flagRadio != 0:
				fl.Type = FieldRadio
			default:
				fl.Type = FieldCheckbox
			}
		case "Ch":
			if in.ff&flagCombo != 0 {
				fl.Type = FieldCombo
			} else {
				fl.Type = FieldList
			}
			for _, e := range derefArray(ctx, in.opt) {
				if a := derefArray(ctx, e); len(a) == 2 {
					fl.opts = append(fl.opts, derefText(ctx, a[0])) // export value
				} else {
					fl.opts = append(fl.opts, derefText(ctx, e))
				}
			}
		case "Sig":
			fl.Type = FieldSignature
		default:
			return nil
		}
		if fl.Type != FieldButton && fl.Type != FieldSignature {
			fl.Value = derefText(ctx, d["V"])
		}
		add := func(o types.Object) {
			wd := derefDict(ctx, o)
			if wd == nil {
				return
			}
			w := widget{d: wd}
			if ref, ok := o.(types.IndirectRef); ok {
				w.page = pageOf[ref.ObjectNumber.Value()]
			}
			fl.widgets = append(fl.widgets, w)
			if w.page > 0 && !containsInt(fl.Pages, w.page) {
				fl.Pages = append(fl.Pages, w.page)
			}
		}
		if len(kids) > 0 {
			for _, k := range kids {
				add(k)
			}
		} else if ref, ok := o.(types.IndirectRef); ok {
			add(ref)
		} else {
			add(d)
		}
		sort.Ints(fl.Pages)
		if _, dup := f.byName[fl.Name]; !dup {
			f.byName[fl.Name] = fl
		}
		f.fields = append(f.fields, fl)
		return nil
	}
	for _, o := range derefArray(ctx, f.acro["Fields"]) {
		if err := walk(o, "", inherited{}, 0); err != nil {
			return nil, err
		}
	}
	return f, nil
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// Inspect reads a PDF's pages, form fields and encryption. A PDF that needs a
// password is reported as encrypted, with nothing else.
func Inspect(c context.Context, pdf []byte) (*Info, error) {
	if !IsPDF(pdf) {
		return nil, errs.New(errs.UnsupportedType, "the input is not a PDF")
	}
	ctx, err := api.ReadValidateAndOptimize(c, bytes.NewReader(pdf), config(), nil)
	if err != nil {
		if c.Err() != nil {
			return nil, c.Err()
		}
		if errors.Is(err, pdfcpu.ErrWrongPassword) {
			return &Info{Encrypted: true}, nil
		}
		return nil, mapPDFError(err)
	}
	info := &Info{Encrypted: ctx.Encrypt != nil}
	pbs, err := ctx.PageBoundaries(c, nil)
	if err != nil {
		return nil, mapPDFError(err)
	}
	for _, pb := range pbs {
		d := pb.MediaBox().Dimensions()
		rot := ((pb.Rot % 360) + 360) % 360
		if rot%180 != 0 {
			d.Width, d.Height = d.Height, d.Width
		}
		info.Pages = append(info.Pages, PageInfo{Width: d.Width, Height: d.Height, Rotation: rot})
	}
	f, err := openForm(c, ctx)
	if err != nil {
		return nil, err
	}
	for _, fl := range f.fields {
		info.Fields = append(info.Fields, fl.Field)
	}
	return info, nil
}

// FillOptions controls FillForm.
type FillOptions struct {
	// Flatten bakes the form into the page content and removes it.
	Flatten bool
	// ReplaceUnmapped draws "?" for a character no font has, instead of
	// failing.
	ReplaceUnmapped bool
	// MinSize is the smallest font size, in points, a value is shrunk to
	// when it does not fit (default 6).
	MinSize float64
	// Fonts are the fonts values are drawn with.
	Fonts *FontSet
}

// Limits on a fill request.
const (
	MaxFillFields     = 2000
	MaxFillValueRunes = 20000
)

// FillForm sets field values in an AcroForm PDF and draws them with fonts
// embedded in the result. Text fields, check boxes, radio groups and combo
// boxes can be filled; see docs/api.md for what is not supported. An unknown
// field name is an InvalidInput error naming it.
func FillForm(c context.Context, pdf []byte, values map[string]string, opt FillOptions) ([]byte, error) {
	if len(values) > MaxFillFields {
		return nil, errs.TooBig("at most %d fields can be filled in one call", MaxFillFields)
	}
	ctx, err := openPDF(c, pdf)
	if err != nil {
		return nil, err
	}
	f, err := openForm(c, ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(values))
	for n := range values {
		names = append(names, n)
	}
	sort.Strings(names)
	var unknown []string
	for _, n := range names {
		if f.byName[n] == nil {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) > 0 {
		if len(unknown) > 5 {
			return nil, errs.Invalid("%d names are not fields of the template, e.g. %q", len(unknown), unknown[0])
		}
		return nil, errs.Invalid("not a field of the template: %s", quoteList(unknown))
	}
	if len(names) > 0 || opt.Flatten {
		if opt.MinSize <= 0 {
			opt.MinSize = 6
		}
		fl := &filler{ctx: ctx, opt: opt, fonts: map[*Font]*docFont{}}
		for _, n := range names {
			if err := c.Err(); err != nil {
				return nil, err
			}
			if err := fl.fill(f.byName[n], values[n]); err != nil {
				return nil, err
			}
		}
		if err := fl.finish(); err != nil {
			return nil, err
		}
		if f.acro != nil && len(names) > 0 {
			f.acro.Update("NeedAppearances", types.Boolean(false))
		}
	}
	if opt.Flatten {
		if err := flattenForm(c, ctx); err != nil {
			return nil, err
		}
	}
	var out bytes.Buffer
	if err := api.Write(c, ctx, &out, config()); err != nil {
		if c.Err() != nil {
			return nil, c.Err()
		}
		return nil, errs.Wrap(errs.Internal, err, "the filled PDF could not be written")
	}
	return out.Bytes(), nil
}

// Flatten bakes every form field's appearance into the page content and
// removes the form.
func Flatten(c context.Context, pdf []byte) ([]byte, error) {
	return FillForm(c, pdf, nil, FillOptions{Flatten: true})
}

func quoteList(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(q, ", ")
}
