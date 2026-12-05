package toolbox

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"

	"github.com/truvity/pdf/errs"
)

// Annotation flag bits.
const (
	annotHidden = 1 << 1
	annotNoView = 1 << 5
)

// flattenForm draws every widget annotation's normal appearance into the page
// content, removes the widgets, and removes the AcroForm. Other annotations
// (links, comments) stay. The text stays text: appearances are drawn as form
// XObjects, not rasterised.
func flattenForm(c context.Context, ctx *model.Context) error {
	xr := ctx.XRefTable
	for p := 1; p <= ctx.PageCount; p++ {
		if err := c.Err(); err != nil {
			return err
		}
		pd, _, _, err := ctx.PageDict(c, p, true)
		if err != nil {
			return mapPDFError(err)
		}
		annots := derefArray(ctx, pd["Annots"])
		if len(annots) == 0 {
			continue
		}
		var keep types.Array
		var draw strings.Builder
		xobjects := map[string]types.Object{}
		n := 0
		for _, a := range annots {
			ad := derefDict(ctx, a)
			if ad == nil || derefName(ctx, ad["Subtype"]) != "Widget" {
				keep = append(keep, a)
				continue
			}
			flags, _ := derefInt(ctx, ad["F"])
			if flags&(annotHidden|annotNoView) != 0 {
				continue
			}
			w := widget{d: ad}
			sd := normalAppearance(ctx, w)
			rect := numbers(ctx, ad["Rect"], 4)
			if sd == nil || rect == nil {
				continue
			}
			ref, ok := apStreamRef(ctx, w)
			if !ok {
				r, err := xr.IndRefForNewObject(*sd)
				if err != nil {
					return errs.Wrap(errs.Internal, err, "flatten")
				}
				ref = *r
			}
			bb := numbers(ctx, sd.Dict["BBox"], 4)
			if bb == nil {
				bb = []float64{0, 0, math.Abs(rect[2] - rect[0]), math.Abs(rect[3] - rect[1])}
			}
			m := numbers(ctx, sd.Dict["Matrix"], 6)
			if m == nil {
				m = []float64{1, 0, 0, 1, 0, 0}
			}
			// The bounding box of the appearance after its own matrix, then
			// scaled and moved onto the annotation rectangle (12.5.5).
			x0, y0, x1, y1 := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
			for _, pt := range [][2]float64{{bb[0], bb[1]}, {bb[2], bb[1]}, {bb[0], bb[3]}, {bb[2], bb[3]}} {
				x := m[0]*pt[0] + m[2]*pt[1] + m[4]
				y := m[1]*pt[0] + m[3]*pt[1] + m[5]
				x0, y0, x1, y1 = math.Min(x0, x), math.Min(y0, y), math.Max(x1, x), math.Max(y1, y)
			}
			rx0, ry0 := math.Min(rect[0], rect[2]), math.Min(rect[1], rect[3])
			rw, rh := math.Abs(rect[2]-rect[0]), math.Abs(rect[3]-rect[1])
			sx, sy := 1.0, 1.0
			if x1-x0 > 0 {
				sx = rw / (x1 - x0)
			}
			if y1-y0 > 0 {
				sy = rh / (y1 - y0)
			}
			name := fmt.Sprintf("PdfFl%d", n)
			n++
			xobjects[name] = ref
			fmt.Fprintf(&draw, "q %s 0 0 %s %s %s cm /%s Do Q\n", num(sx), num(sy), num(rx0-x0*sx), num(ry0-y0*sy), name)
		}
		if n > 0 {
			if err := addPageContent(ctx, pd, xobjects, draw.String()); err != nil {
				return err
			}
		}
		if len(keep) == 0 {
			pd.Delete("Annots")
		} else {
			pd["Annots"] = keep
		}
	}
	root, err := ctx.Catalog()
	if err != nil {
		return mapPDFError(err)
	}
	root.Delete("AcroForm")
	return nil
}

// apStreamRef returns the reference of the normal appearance stream when the
// widget's AP points at one.
func apStreamRef(ctx *model.Context, w widget) (types.IndirectRef, bool) {
	ap := derefDict(ctx, w.d["AP"])
	if ap == nil {
		return types.IndirectRef{}, false
	}
	n := ap["N"]
	if ref, ok := n.(types.IndirectRef); ok {
		if _, _, err := ctx.DereferenceStreamDict(ref); err == nil {
			if o, err := ctx.Dereference(ref); err == nil {
				if _, isStream := o.(types.StreamDict); isStream {
					return ref, true
				}
			}
		}
	}
	states := derefDict(ctx, n)
	state := derefName(ctx, w.d["AS"])
	if ref, ok := states[state].(types.IndirectRef); ok {
		return ref, true
	}
	return types.IndirectRef{}, false
}

// addPageContent registers the XObjects in the page's resources and draws
// them after the existing content, which is wrapped in q ... Q so that its
// graphics state cannot leak into the drawing.
func addPageContent(ctx *model.Context, pd types.Dict, xobjects map[string]types.Object, draw string) error {
	xr := ctx.XRefTable
	res := derefDict(ctx, pd["Resources"])
	if res == nil {
		res = types.NewDict()
		pd["Resources"] = res
	}
	xo := derefDict(ctx, res["XObject"])
	if xo == nil {
		xo = types.NewDict()
		res["XObject"] = xo
	}
	for k, v := range xobjects {
		xo[k] = v
	}
	var refs types.Array
	if obj, ok := pd.Find("Contents"); ok {
		o, _ := ctx.Dereference(obj)
		switch v := o.(type) {
		case types.StreamDict:
			refs = types.Array{obj}
		case types.Array:
			refs = append(types.Array{}, v...)
		}
	}
	open, err := newStream(xr, []byte("q\n"), nil)
	if err != nil {
		return errs.Wrap(errs.Internal, err, "flatten")
	}
	closing, err := newStream(xr, []byte("Q\n"+draw), nil)
	if err != nil {
		return errs.Wrap(errs.Internal, err, "flatten")
	}
	out := types.Array{*open}
	out = append(out, refs...)
	out = append(out, *closing)
	pd["Contents"] = out
	return nil
}
