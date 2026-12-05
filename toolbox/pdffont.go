package toolbox

import (
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// docFont is a Font as used in one document: the glyphs drawn with it and, at
// the end, the PDF objects that embed a subset of it.
type docFont struct {
	font *Font
	// res is the name of the font in the appearance streams' resources.
	res  string
	used map[uint16]rune
}

func (d *docFont) use(g uint16, r rune) {
	if _, ok := d.used[g]; !ok {
		d.used[g] = r
	}
}

// embed writes the font objects and returns the reference of the Type0 font.
// The subset is embedded as a CIDFontType2 with an Identity CIDToGIDMap: the
// text of an appearance stream is two-byte glyph ids, and a ToUnicode map
// keeps the text selectable and searchable.
func (d *docFont) embed(xr *model.XRefTable) (*types.IndirectRef, error) {
	glyphs := make(map[uint16]bool, len(d.used))
	gids := make([]int, 0, len(d.used))
	for g := range d.used {
		glyphs[g] = true
		gids = append(gids, int(g))
	}
	sort.Ints(gids)
	subset, err := d.font.Subset(glyphs)
	if err != nil {
		return nil, fmt.Errorf("subset %s: %w", d.font.Name, err)
	}
	baseFont := subsetTag(d.font.Name, gids) + "+" + d.font.Name

	ff, err := newStream(xr, subset, func(sd types.Dict) { sd.InsertInt("Length1", len(subset)) })
	if err != nil {
		return nil, err
	}
	f := d.font
	scale := func(v int) float64 { return float64(v) * 1000 / float64(f.upem) }
	desc := types.NewDict()
	desc.InsertName("Type", "FontDescriptor")
	desc.InsertName("FontName", baseFont)
	desc.InsertInt("Flags", 4) // symbolic: the font is addressed by glyph id
	desc.Insert("FontBBox", types.NewNumberArray(scale(f.bbox[0]), scale(f.bbox[1]), scale(f.bbox[2]), scale(f.bbox[3])))
	desc.InsertInt("ItalicAngle", 0)
	desc.Insert("Ascent", types.Float(f.Ascent()))
	desc.Insert("Descent", types.Float(f.Descent()))
	desc.Insert("CapHeight", types.Float(scale(f.cap)))
	desc.InsertInt("StemV", 80)
	desc.Insert("FontFile2", *ff)
	descRef, err := xr.IndRefForNewObject(desc)
	if err != nil {
		return nil, err
	}

	// W: [gid [width]] for each glyph used.
	w := types.Array{}
	for _, g := range gids {
		w = append(w, types.Integer(g), types.Array{types.Integer(int(d.font.Advance(uint16(g)) + 0.5))})
	}
	cid := types.NewDict()
	cid.InsertName("Type", "Font")
	cid.InsertName("Subtype", "CIDFontType2")
	cid.InsertName("BaseFont", baseFont)
	sysInfo := types.NewDict()
	sysInfo.InsertString("Registry", "Adobe")
	sysInfo.InsertString("Ordering", "Identity")
	sysInfo.InsertInt("Supplement", 0)
	cid.Insert("CIDSystemInfo", sysInfo)
	cid.Insert("FontDescriptor", *descRef)
	cid.InsertInt("DW", 1000)
	cid.Insert("W", w)
	cid.InsertName("CIDToGIDMap", "Identity")
	cidRef, err := xr.IndRefForNewObject(cid)
	if err != nil {
		return nil, err
	}

	cmap := toUnicodeCMap(gids, d.used)
	tu, err := newStream(xr, []byte(cmap), nil)
	if err != nil {
		return nil, err
	}

	t0 := types.NewDict()
	t0.InsertName("Type", "Font")
	t0.InsertName("Subtype", "Type0")
	t0.InsertName("BaseFont", baseFont)
	t0.InsertName("Encoding", "Identity-H")
	t0.Insert("DescendantFonts", types.Array{*cidRef})
	t0.Insert("ToUnicode", *tu)
	return xr.IndRefForNewObject(t0)
}

// newStream makes a Flate-compressed stream object.
func newStream(xr *model.XRefTable, content []byte, with func(types.Dict)) (*types.IndirectRef, error) {
	sd, err := xr.NewStreamDictForBuf(content)
	if err != nil {
		return nil, err
	}
	if with != nil {
		with(sd.Dict)
	}
	if err := sd.Encode(); err != nil {
		return nil, err
	}
	return xr.IndRefForNewObject(*sd)
}

// subsetTag is the six capital letters that mark a subset font's name.
func subsetTag(name string, gids []int) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	for _, g := range gids {
		_, _ = h.Write([]byte{byte(g >> 8), byte(g)})
	}
	v := h.Sum64()
	b := make([]byte, 6)
	for i := range b {
		b[i] = 'A' + byte(v%26)
		v /= 26
	}
	return string(b)
}

// toUnicodeCMap maps each used glyph id back to its character.
func toUnicodeCMap(gids []int, used map[uint16]rune) string {
	var b strings.Builder
	b.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n")
	b.WriteString("/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n")
	b.WriteString("/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n")
	b.WriteString("1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	for i := 0; i < len(gids); i += 100 {
		chunk := gids[i:min(i+100, len(gids))]
		fmt.Fprintf(&b, "%d beginbfchar\n", len(chunk))
		for _, g := range chunk {
			u := utf16.Encode([]rune{used[uint16(g)]})
			fmt.Fprintf(&b, "<%04X> <", g)
			for _, c := range u {
				fmt.Fprintf(&b, "%04X", c)
			}
			b.WriteString(">\n")
		}
		b.WriteString("endbfchar\n")
	}
	b.WriteString("endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n")
	return b.String()
}
