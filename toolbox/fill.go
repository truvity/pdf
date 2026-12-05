package toolbox

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"

	"github.com/truvity/pdf/errs"
)

// filler draws field values: it sets /V and rebuilds each widget's normal
// appearance, drawing text with embedded fonts chosen per character.
type filler struct {
	ctx   *model.Context
	opt   FillOptions
	fonts map[*Font]*docFont
	order []*docFont
	// pending appearance streams, built once the fonts have their objects.
	pending []pendingAP
}

type pendingAP struct {
	w       widget
	content string // the text part, between /Tx BMC and EMC
	fonts   []*docFont
	bbox    [4]float64
}

type glyph struct {
	r    rune
	font *Font
	gid  uint16
	adv  float64 // 1/1000 em
}

var (
	daFont    = regexp.MustCompile(`/([^\s/]+)\s+([0-9.+-]+)\s+Tf`)
	txMarked  = regexp.MustCompile(`/Tx\s+BMC`)
	emcMarker = regexp.MustCompile(`\bEMC\b`)
	colorOps  = regexp.MustCompile(`^(?:[0-9.+-]+\s+){1,4}(?:g|rg|k|G|RG|K)$`)
)

func (fl *filler) fill(f *field, value string) error {
	if len(value) > MaxFillValueRunes*4 || len([]rune(value)) > MaxFillValueRunes {
		return errs.TooBig("the value of %q is too long", f.Name)
	}
	switch f.Type {
	case FieldText, FieldCombo:
		if f.Type == FieldCombo && f.flags&flagEdit == 0 && value != "" && !contains(f.opts, value) {
			return errs.Invalid("%q is not one of the options of %q", value, f.Name)
		}
		return fl.fillText(f, value)
	case FieldCheckbox, FieldRadio:
		return fl.fillState(f, value)
	case FieldList:
		return errs.Invalid("%q is a list box: list boxes are not supported", f.Name)
	case FieldButton:
		return errs.Invalid("%q is a push button: it has no value", f.Name)
	default:
		return errs.Invalid("%q is a signature field: it cannot be filled", f.Name)
	}
}

func contains(ss []string, v string) bool {
	for _, s := range ss {
		if s == v {
			return true
		}
	}
	return false
}

func (fl *filler) setValue(f *field, value string) error {
	s, err := types.EscapedUTF16String(value)
	if err != nil {
		return errs.Invalid("the value of %q cannot be encoded", f.Name)
	}
	f.d["V"] = types.StringLiteral(*s)
	return nil
}

func (fl *filler) fillText(f *field, value string) error {
	if f.flags&flagPassword != 0 {
		return errs.Invalid("%q is a password field: it is not supported", f.Name)
	}
	if f.flags&flagFileSelect != 0 {
		return errs.Invalid("%q is a file selection field: it is not supported", f.Name)
	}
	multiline := f.flags&flagMultiline != 0 && f.Type == FieldText
	value = cleanValue(value, multiline)
	if f.maxLen > 0 && len([]rune(value)) > f.maxLen {
		return errs.Invalid("the value of %q is longer than its limit of %d characters", f.Name, f.maxLen)
	}
	if fl.opt.Fonts.Empty() {
		return errs.New(errs.Internal, "no form fonts are installed (see PDF_FONT_FILES)")
	}
	glyphs, err := fl.glyphs(f, value)
	if err != nil {
		return err
	}
	if err := fl.setValue(f, value); err != nil {
		return err
	}
	for _, w := range f.widgets {
		if err := fl.drawWidget(f, w, glyphs, multiline); err != nil {
			return err
		}
	}
	return nil
}

// cleanValue normalises line ends and drops control characters.
func cleanValue(v string, multiline bool) string {
	v = strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\r", "\n")
	var b strings.Builder
	for _, r := range v {
		switch {
		case r == '\n':
			if multiline {
				b.WriteRune('\n')
			} else {
				b.WriteRune(' ')
			}
		case r == '\t':
			b.WriteRune(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0xfeff || r == 0x2028 || r == 0x2029:
			// dropped
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// glyphs maps each character to the first font that has it.
func (fl *filler) glyphs(f *field, value string) ([]glyph, error) {
	var out []glyph
	for _, r := range value {
		if r == '\n' { // a line break is layout, not a glyph
			out = append(out, glyph{r: r, font: fl.opt.Fonts.Fonts()[0]})
			continue
		}
		g, err := fl.glyphFor(r)
		if err != nil {
			if !fl.opt.ReplaceUnmapped {
				return nil, errs.Invalid("no bundled font has a glyph for U+%04X, in the value of %q", r, f.Name)
			}
			if g, err = fl.glyphFor('?'); err != nil {
				return nil, errs.Invalid("no bundled font has a glyph for U+%04X, in the value of %q", r, f.Name)
			}
		}
		out = append(out, g)
	}
	return out, nil
}

func (fl *filler) glyphFor(r rune) (glyph, error) {
	for _, f := range fl.opt.Fonts.Fonts() {
		if gid := f.Glyph(r); gid != 0 {
			return glyph{r: r, font: f, gid: gid, adv: f.Advance(gid)}, nil
		}
	}
	return glyph{}, errNoGlyph
}

var errNoGlyph = fmt.Errorf("no glyph")

func (fl *filler) docFont(f *Font) *docFont {
	d := fl.fonts[f]
	if d == nil {
		d = &docFont{font: f, res: "PdfF" + strconv.Itoa(len(fl.order)), used: map[uint16]rune{}}
		fl.fonts[f] = d
		fl.order = append(fl.order, d)
	}
	return d
}

type daInfo struct {
	size  float64
	color string
}

func parseDA(da string) daInfo {
	info := daInfo{color: "0 g"}
	if m := daFont.FindStringSubmatch(da); m != nil {
		info.size, _ = strconv.ParseFloat(m[2], 64)
		rest := strings.TrimSpace(strings.Replace(da, m[0], " ", 1))
		rest = strings.Join(strings.Fields(rest), " ")
		if colorOps.MatchString(rest) {
			info.color = rest
		}
	} else if rest := strings.Join(strings.Fields(da), " "); colorOps.MatchString(rest) {
		info.color = rest
	}
	return info
}

func (fl *filler) drawWidget(f *field, w widget, glyphs []glyph, multiline bool) error {
	bbox, ok := widgetBox(fl.ctx, w)
	if !ok {
		return nil // no geometry: nothing to draw
	}
	if mk := derefDict(fl.ctx, w.d["MK"]); mk != nil {
		if r, ok := derefInt(fl.ctx, mk["R"]); ok && r%360 != 0 {
			return errs.Invalid("%q is a rotated widget: rotated fields are not supported", f.Name)
		}
	}
	width, height := bbox[2]-bbox[0], bbox[3]-bbox[1]
	da := parseDA(f.da)
	comb := f.flags&flagComb != 0 && f.maxLen > 0 && !multiline && f.Type == FieldText
	lay := layout(glyphs, width, height, da.size, fl.opt.MinSize, multiline, comb, f.maxLen, f.q)

	var b strings.Builder
	b.WriteString("/Tx BMC\nq\n")
	fmt.Fprintf(&b, "%s %s %s %s re W n\n", num(bbox[0]+1), num(bbox[1]+1), num(math.Max(width-2, 0)), num(math.Max(height-2, 0)))
	used := map[*docFont]bool{}
	var usedList []*docFont
	for _, ln := range lay.lines {
		if len(ln.glyphs) == 0 {
			continue
		}
		b.WriteString("BT\n" + da.color + "\n")
		var cur *docFont
		if comb {
			for i, g := range ln.glyphs {
				df := fl.docFont(g.font)
				df.use(g.gid, g.r)
				if !used[df] {
					used[df], usedList = true, append(usedList, df)
				}
				fmt.Fprintf(&b, "/%s %s Tf\n1 0 0 1 %s %s Tm\n<%04X> Tj\n", df.res, num(lay.size), num(bbox[0]+ln.xs[i]), num(bbox[1]+ln.y), g.gid)
			}
		} else {
			fmt.Fprintf(&b, "1 0 0 1 %s %s Tm\n", num(bbox[0]+ln.x), num(bbox[1]+ln.y))
			var run strings.Builder
			flush := func() {
				if run.Len() > 0 {
					fmt.Fprintf(&b, "<%s> Tj\n", run.String())
					run.Reset()
				}
			}
			for _, g := range ln.glyphs {
				df := fl.docFont(g.font)
				df.use(g.gid, g.r)
				if !used[df] {
					used[df], usedList = true, append(usedList, df)
				}
				if df != cur {
					flush()
					fmt.Fprintf(&b, "/%s %s Tf\n", df.res, num(lay.size))
					cur = df
				}
				fmt.Fprintf(&run, "%04X", g.gid)
			}
			flush()
		}
		b.WriteString("ET\n")
	}
	b.WriteString("Q\nEMC")
	fl.pending = append(fl.pending, pendingAP{w: w, content: b.String(), fonts: usedList, bbox: bbox})
	return nil
}

func num(v float64) string {
	s := strconv.FormatFloat(v, 'f', 3, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

type line struct {
	glyphs []glyph
	x, y   float64
	xs     []float64 // per-glyph x, for comb fields
}

type layoutResult struct {
	lines []line
	size  float64
}

const (
	fieldPad  = 2.0
	maxStream = 32 << 20 // the most an appearance stream may decode to
)

// layout places glyphs in a width x height box. A value is shrunk until it
// fits, down to minSize; below that it is clipped by the field's box.
func layout(gl []glyph, width, height, size0, minSize float64, multiline, comb bool, maxLen, q int) layoutResult {
	availW := math.Max(width-2*fieldPad, 1)
	availH := math.Max(height-2*fieldPad, 1)
	asc, desc := 0.905, -0.212 // a Helvetica-like default
	if len(gl) > 0 {
		asc, desc = gl[0].font.Ascent()/1000, gl[0].font.Descent()/1000
	}
	if comb {
		size := size0
		if size == 0 {
			size = math.Min(12, math.Max(minSize, availH))
		}
		cell := width / float64(maxLen)
		res := layoutResult{size: size}
		ln := line{glyphs: gl}
		for i, g := range gl {
			ln.xs = append(ln.xs, cell*float64(i)+(cell-g.adv*size/1000)/2)
		}
		ln.y = (height-(asc-desc)*size)/2 - desc*size
		res.lines = []line{ln}
		return res
	}
	if !multiline {
		size := size0
		if size == 0 {
			size = math.Min(12, math.Max(minSize, availH/(asc-desc)))
		}
		tw := textWidth(gl)
		if tw*size/1000 > availW {
			size = math.Max(minSize, math.Floor(availW/tw*1000*10)/10)
		}
		tw = tw * size / 1000
		ln := line{glyphs: gl, y: (height-(asc-desc)*size)/2 - desc*size}
		ln.x = alignX(q, width, tw)
		return layoutResult{lines: []line{ln}, size: size}
	}
	size := size0
	if size == 0 {
		size = 12
	}
	lh := func(s float64) float64 { return s * math.Max(1.1, math.Min(1.3, asc-desc)) }
	var lines [][]glyph
	for {
		lines = wrap(gl, availW*1000/size)
		if float64(len(lines))*lh(size) <= availH || size <= minSize {
			break
		}
		size = math.Max(minSize, size-0.5)
	}
	res := layoutResult{size: size}
	for i, l := range lines {
		ln := line{glyphs: l}
		ln.y = height - fieldPad - asc*size - float64(i)*lh(size)
		ln.x = alignX(q, width, textWidth(l)*size/1000)
		res.lines = append(res.lines, ln)
	}
	return res
}

func alignX(q int, width, tw float64) float64 {
	switch q {
	case 1:
		return (width - tw) / 2
	case 2:
		return width - fieldPad - tw
	default:
		return fieldPad
	}
}

func textWidth(gl []glyph) float64 {
	var w float64
	for _, g := range gl {
		w += g.adv
	}
	return w
}

// wide reports characters that may be broken after or before without a
// space: ideographs, kana, Hangul and full-width forms.
func wide(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r) || (r >= 0xff00 && r <= 0xffef) || (r >= 0x3000 && r <= 0x303f)
}

// wrap breaks glyphs into lines no wider than limit (1/1000 em), at newlines,
// after spaces and around wide characters, and inside a word that is too long
// for a line by itself.
func wrap(gl []glyph, limit float64) [][]glyph {
	var lines [][]glyph
	var cur []glyph
	var curW float64
	var word []glyph
	var wordW float64
	pushWord := func() {
		if len(word) == 0 {
			return
		}
		fit := wordW // a trailing space may hang past the edge
		for i := len(word) - 1; i >= 0 && word[i].r == ' '; i-- {
			fit -= word[i].adv
		}
		if curW+fit > limit && len(cur) > 0 {
			lines = append(lines, trimRight(cur))
			cur, curW = nil, 0
		}
		for _, g := range word {
			if g.r != ' ' && curW+g.adv > limit && len(cur) > 0 {
				lines = append(lines, trimRight(cur))
				cur, curW = nil, 0
			}
			cur = append(cur, g)
			curW += g.adv
		}
		word, wordW = nil, 0
	}
	for i, g := range gl {
		switch {
		case g.r == '\n':
			pushWord()
			lines = append(lines, trimRight(cur))
			cur, curW = nil, 0
		case g.r == ' ':
			word = append(word, g)
			wordW += g.adv
			pushWord()
		case wide(g.r):
			pushWord()
			word, wordW = []glyph{g}, g.adv
			pushWord()
		default:
			word = append(word, g)
			wordW += g.adv
			if i+1 < len(gl) && wide(gl[i+1].r) {
				pushWord()
			}
		}
	}
	pushWord()
	if len(cur) > 0 || len(lines) == 0 {
		lines = append(lines, trimRight(cur))
	}
	return lines
}

func trimRight(g []glyph) []glyph {
	for len(g) > 0 && g[len(g)-1].r == ' ' {
		g = g[:len(g)-1]
	}
	return g
}

// widgetBox is the box a widget's appearance is laid out in: the BBox of its
// current normal appearance, else its Rect moved to the origin.
func widgetBox(ctx *model.Context, w widget) ([4]float64, bool) {
	if n := normalAppearance(ctx, w); n != nil {
		if bb := numbers(ctx, n.Dict["BBox"], 4); bb != nil {
			return [4]float64{math.Min(bb[0], bb[2]), math.Min(bb[1], bb[3]), math.Max(bb[0], bb[2]), math.Max(bb[1], bb[3])}, true
		}
	}
	r := numbers(ctx, w.d["Rect"], 4)
	if r == nil {
		return [4]float64{}, false
	}
	return [4]float64{0, 0, math.Abs(r[2] - r[0]), math.Abs(r[3] - r[1])}, true
}

func numbers(ctx *model.Context, o types.Object, n int) []float64 {
	a := derefArray(ctx, o)
	if len(a) != n {
		return nil
	}
	out := make([]float64, n)
	for i, v := range a {
		f, err := ctx.DereferenceNumber(v)
		if err != nil {
			return nil
		}
		out[i] = f
	}
	return out
}

// normalAppearance returns the widget's current normal appearance stream,
// choosing the state from /AS when /N is a dictionary of states.
func normalAppearance(ctx *model.Context, w widget) *types.StreamDict {
	ap := derefDict(ctx, w.d["AP"])
	if ap == nil {
		return nil
	}
	n, ok := ap["N"]
	if !ok {
		return nil
	}
	if sd, _, err := ctx.DereferenceStreamDict(n); err == nil && sd != nil {
		return sd
	}
	states := derefDict(ctx, n)
	if states == nil {
		return nil
	}
	state := derefName(ctx, w.d["AS"])
	if state == "" {
		return nil
	}
	if o, ok := states[state]; ok {
		if sd, _, err := ctx.DereferenceStreamDict(o); err == nil {
			return sd
		}
	}
	return nil
}

// finish embeds the fonts and writes the appearance streams.
func (fl *filler) finish() error {
	refs := map[*docFont]types.IndirectRef{}
	for _, d := range fl.order {
		ref, err := d.embed(fl.ctx.XRefTable)
		if err != nil {
			return errs.Wrap(errs.Internal, err, "a form font could not be embedded")
		}
		refs[d] = *ref
	}
	for _, p := range fl.pending {
		if err := fl.writeAP(p, refs); err != nil {
			return err
		}
	}
	return nil
}

func (fl *filler) writeAP(p pendingAP, refs map[*docFont]types.IndirectRef) error {
	xr := fl.ctx.XRefTable
	orig := normalAppearance(fl.ctx, p.w)
	content := p.content
	res := types.NewDict()
	matrix := types.Object(types.NewNumberArray(1, 0, 0, 1, 0, 0))
	bbox := types.NewNumberArray(p.bbox[0], p.bbox[1], p.bbox[2], p.bbox[3])
	if orig != nil {
		sd := *orig
		if err := sd.DecodeWithLimit(maxStream); err == nil && sd.Content != nil {
			old := string(sd.Content)
			if loc := txMarked.FindStringIndex(old); loc != nil {
				if end := emcMarker.FindStringIndex(old[loc[1]:]); end != nil {
					content = old[:loc[0]] + p.content + old[loc[1]+end[1]:]
				} else {
					content = old[:loc[0]] + p.content
				}
			} else {
				content = old + "\n" + p.content
			}
		}
		if r := derefDict(fl.ctx, sd.Dict["Resources"]); r != nil {
			res = r.Clone().(types.Dict)
		}
		if m := sd.Dict["Matrix"]; m != nil {
			matrix = m
		}
	} else {
		content = background(fl.ctx, p) + p.content
	}
	fonts := types.NewDict()
	if old := derefDict(fl.ctx, res["Font"]); old != nil {
		for k, v := range old {
			fonts[k] = v
		}
	}
	for _, d := range p.fonts {
		fonts[d.res] = refs[d]
	}
	res["Font"] = fonts

	ref, err := newStream(xr, []byte(content), func(sd types.Dict) {
		sd.InsertName("Type", "XObject")
		sd.InsertName("Subtype", "Form")
		sd.InsertInt("FormType", 1)
		sd.Insert("BBox", bbox)
		sd.Insert("Matrix", matrix)
		sd.Insert("Resources", res)
	})
	if err != nil {
		return errs.Wrap(errs.Internal, err, "an appearance stream could not be written")
	}
	p.w.d["AP"] = types.Dict(map[string]types.Object{"N": *ref})
	return nil
}

// background paints the widget's MK background and border when it has no
// appearance to start from.
func background(ctx *model.Context, p pendingAP) string {
	mk := derefDict(ctx, p.w.d["MK"])
	if mk == nil {
		return ""
	}
	var b strings.Builder
	w, h := p.bbox[2]-p.bbox[0], p.bbox[3]-p.bbox[1]
	if c := colorOp(ctx, mk["BG"], false); c != "" {
		fmt.Fprintf(&b, "q\n%s\n%s %s %s %s re f\nQ\n", c, num(p.bbox[0]), num(p.bbox[1]), num(w), num(h))
	}
	if c := colorOp(ctx, mk["BC"], true); c != "" {
		fmt.Fprintf(&b, "q\n%s\n1 w\n%s %s %s %s re S\nQ\n", c, num(p.bbox[0]+0.5), num(p.bbox[1]+0.5), num(w-1), num(h-1))
	}
	return b.String()
}

func colorOp(ctx *model.Context, o types.Object, stroke bool) string {
	a := derefArray(ctx, o)
	var ops string
	switch len(a) {
	case 1:
		ops = "g"
	case 3:
		ops = "rg"
	case 4:
		ops = "k"
	default:
		return ""
	}
	if stroke {
		ops = strings.ToUpper(ops)
	}
	parts := make([]string, 0, len(a)+1)
	for _, v := range a {
		f, err := ctx.DereferenceNumber(v)
		if err != nil {
			return ""
		}
		parts = append(parts, num(f))
	}
	return strings.Join(parts, " ") + " " + ops
}

// fillState sets a check box or radio button: value is the name of one of the
// widgets' "on" states; "", "Off", "false", "no" and "0" switch it off; for a
// check box "true", "yes", "on" and "1" select its on state.
func (fl *filler) fillState(f *field, value string) error {
	onStates := map[string]bool{}
	for _, w := range f.widgets {
		if ap := derefDict(fl.ctx, w.d["AP"]); ap != nil {
			for k := range derefDict(fl.ctx, ap["N"]) {
				if k != "Off" {
					onStates[k] = true
				}
			}
		}
	}
	state := "Off"
	switch strings.ToLower(value) {
	case "", "off", "false", "no", "0":
	case "true", "yes", "on", "1":
		if f.Type == FieldRadio || len(onStates) != 1 {
			if onStates[value] {
				state = value
				break
			}
			return errs.Invalid("%q: use one of its states: %s", f.Name, stateList(onStates))
		}
		for k := range onStates {
			state = k
		}
	default:
		if !onStates[value] {
			return errs.Invalid("%q: %q is not one of its states: %s", f.Name, value, stateList(onStates))
		}
		state = value
	}
	f.d["V"] = types.Name(state)
	for _, w := range f.widgets {
		as := "Off"
		if ap := derefDict(fl.ctx, w.d["AP"]); ap != nil {
			if states := derefDict(fl.ctx, ap["N"]); states != nil {
				if _, ok := states[state]; ok {
					as = state
				}
			}
		}
		w.d["AS"] = types.Name(as)
	}
	return nil
}

func stateList(m map[string]bool) string {
	var s []string
	for k := range m {
		s = append(s, fmt.Sprintf("%q", k))
	}
	sort.Strings(s)
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}
