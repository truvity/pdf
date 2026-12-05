package toolbox

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"

	"github.com/truvity/pdf/errs"
)

// Font is a TrueType font (glyf outlines) that form values are drawn with. It
// is loaded once and shared: its methods are safe for concurrent use.
type Font struct {
	// Name is the PostScript name, e.g. "LiberationSans".
	Name string
	// Path is where the file was read from (for messages only).
	Path string

	data []byte
	tabs map[string][]byte

	mu    sync.Mutex
	sfnt  *sfnt.Font
	buf   sfnt.Buffer
	upem  int
	asc   int // hhea ascender, font units
	desc  int // hhea descender, font units (negative)
	bbox  [4]int
	cap   int
	nglyf int
}

// LoadFont parses a TrueType font file. OpenType fonts with CFF outlines
// (including Noto Sans CJK, which ships as such) are refused: the PDFs this
// package writes embed TrueType outlines.
func LoadFont(path string) (*Font, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseFont(path, data)
}

// ParseFont is LoadFont for bytes already in memory.
func ParseFont(path string, data []byte) (*Font, error) {
	tabs, err := sfntTables(data)
	if err != nil {
		return nil, fmt.Errorf("font %s: %w", filepath.Base(path), err)
	}
	for _, t := range []string{"head", "hhea", "maxp", "hmtx", "loca", "glyf", "cmap"} {
		if tabs[t] == nil {
			return nil, fmt.Errorf("font %s: no %s table (only TrueType outlines are supported)", filepath.Base(path), t)
		}
	}
	sf, err := sfnt.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("font %s: %w", filepath.Base(path), err)
	}
	f := &Font{Path: path, data: data, tabs: tabs, sfnt: sf}
	head, hhea := tabs["head"], tabs["hhea"]
	if len(head) < 54 || len(hhea) < 36 || len(tabs["maxp"]) < 6 {
		return nil, fmt.Errorf("font %s: truncated tables", filepath.Base(path))
	}
	f.upem = int(binary.BigEndian.Uint16(head[18:]))
	if f.upem == 0 {
		return nil, fmt.Errorf("font %s: unitsPerEm is zero", filepath.Base(path))
	}
	for i := range 4 {
		f.bbox[i] = int(int16(binary.BigEndian.Uint16(head[36+2*i:])))
	}
	f.asc = int(int16(binary.BigEndian.Uint16(hhea[4:])))
	f.desc = int(int16(binary.BigEndian.Uint16(hhea[6:])))
	f.nglyf = int(binary.BigEndian.Uint16(tabs["maxp"][4:]))
	f.cap = f.asc
	if os2 := tabs["OS/2"]; len(os2) >= 90 && binary.BigEndian.Uint16(os2) >= 2 {
		f.cap = int(int16(binary.BigEndian.Uint16(os2[88:])))
	}
	name, err := sf.Name(&f.buf, sfnt.NameIDPostScript)
	if err != nil || name == "" {
		name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	f.Name = psName(name)
	return f, nil
}

// psName keeps what a PDF name may carry.
func psName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r > 32 && r < 127 && !strings.ContainsRune("()<>[]{}/%#", r) {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "Font"
	}
	return b.String()
}

// Glyph returns the glyph of r, or 0 when the font has none.
func (f *Font) Glyph(r rune) uint16 {
	f.mu.Lock()
	defer f.mu.Unlock()
	g, err := f.sfnt.GlyphIndex(&f.buf, r)
	if err != nil || int(g) >= f.nglyf {
		return 0
	}
	return uint16(g)
}

// Advance returns the advance of glyph g in 1/1000 em.
func (f *Font) Advance(g uint16) float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	adv, err := f.sfnt.GlyphAdvance(&f.buf, sfnt.GlyphIndex(g), fixed.I(f.upem), font.HintingNone)
	if err != nil {
		return 0
	}
	return float64(adv) / 64 * 1000 / float64(f.upem)
}

// Ascent is the line ascent in 1/1000 em.
func (f *Font) Ascent() float64 { return float64(f.asc) * 1000 / float64(f.upem) }

// Descent is the line descent in 1/1000 em (negative).
func (f *Font) Descent() float64 { return float64(f.desc) * 1000 / float64(f.upem) }

// sfntTables splits a TrueType file into its tables.
func sfntTables(data []byte) (map[string][]byte, error) {
	if len(data) < 12 {
		return nil, errors.New("not a font file")
	}
	switch string(data[:4]) {
	case "\x00\x01\x00\x00", "true":
	case "OTTO":
		return nil, errors.New("CFF outlines are not supported; use a TrueType (glyf) font")
	case "ttcf":
		return nil, errors.New("font collections are not supported; use a single TrueType font")
	default:
		return nil, errors.New("not a TrueType font")
	}
	n := int(binary.BigEndian.Uint16(data[4:]))
	if len(data) < 12+16*n {
		return nil, errors.New("truncated table directory")
	}
	tabs := make(map[string][]byte, n)
	for i := range n {
		e := data[12+16*i:]
		off, ln := int(binary.BigEndian.Uint32(e[8:])), int(binary.BigEndian.Uint32(e[12:]))
		if off < 0 || ln < 0 || off > len(data) || ln > len(data)-off {
			return nil, errors.New("a table lies outside the file")
		}
		tabs[string(e[:4])] = data[off : off+ln]
	}
	return tabs, nil
}

// Subset returns a font file that keeps the outlines of the given glyphs (and
// the glyphs composite outlines refer to) and an empty outline for every
// other glyph. Glyph ids do not change, so text written with the full font's
// ids shows the same with the subset. Layout tables (cmap, GSUB, GPOS, kern,
// name, ...) are dropped: a PDF viewer needs none of them for CIDFontType2
// with an Identity CIDToGIDMap.
func (f *Font) Subset(glyphs map[uint16]bool) ([]byte, error) { return f.SubsetKeeping(glyphs) }

// SubsetKeeping is Subset that also keeps the named tables whole (for
// example "cmap", which makes the result loadable by LoadFont again: the test
// fonts are made this way).
func (f *Font) SubsetKeeping(glyphs map[uint16]bool, keepTables ...string) ([]byte, error) {
	loca, glyf := f.tabs["loca"], f.tabs["glyf"]
	long := binary.BigEndian.Uint16(f.tabs["head"][50:]) == 1
	n := f.nglyf
	offset := func(i int) (int, error) {
		var v int
		if long {
			if len(loca) < 4*(i+1) {
				return 0, errors.New("truncated loca table")
			}
			v = int(binary.BigEndian.Uint32(loca[4*i:]))
		} else {
			if len(loca) < 2*(i+1) {
				return 0, errors.New("truncated loca table")
			}
			v = 2 * int(binary.BigEndian.Uint16(loca[2*i:]))
		}
		return v, nil
	}
	glyph := func(i int) ([]byte, error) {
		a, err := offset(i)
		if err != nil {
			return nil, err
		}
		b, err := offset(i + 1)
		if err != nil {
			return nil, err
		}
		if a > b || b > len(glyf) {
			return nil, errors.New("a glyph lies outside the glyf table")
		}
		return glyf[a:b], nil
	}

	keep := map[uint16]bool{}
	var visit func(g uint16, depth int) error
	visit = func(g uint16, depth int) error {
		if keep[g] || int(g) >= n {
			return nil
		}
		keep[g] = true
		b, err := glyph(int(g))
		if err != nil {
			return err
		}
		if len(b) < 10 || int16(binary.BigEndian.Uint16(b)) >= 0 {
			return nil // empty or simple
		}
		if depth > 8 {
			return errors.New("composite glyphs nest too deeply")
		}
		p := 10
		for {
			if len(b) < p+4 {
				return errors.New("truncated composite glyph")
			}
			flags, comp := binary.BigEndian.Uint16(b[p:]), binary.BigEndian.Uint16(b[p+2:])
			if err := visit(comp, depth+1); err != nil {
				return err
			}
			p += 4
			if flags&0x1 != 0 {
				p += 4
			} else {
				p += 2
			}
			switch {
			case flags&0x8 != 0:
				p += 2
			case flags&0x40 != 0:
				p += 4
			case flags&0x80 != 0:
				p += 8
			}
			if flags&0x20 == 0 {
				return nil
			}
		}
	}
	if err := visit(0, 0); err != nil {
		return nil, err
	}
	for g := range glyphs {
		if err := visit(g, 0); err != nil {
			return nil, err
		}
	}

	var newGlyf bytes.Buffer
	newLoca := make([]byte, 4*(n+1))
	for i := range n {
		binary.BigEndian.PutUint32(newLoca[4*i:], uint32(newGlyf.Len()))
		if keep[uint16(i)] {
			b, err := glyph(i)
			if err != nil {
				return nil, err
			}
			newGlyf.Write(b)
			for newGlyf.Len()%4 != 0 {
				newGlyf.WriteByte(0)
			}
		}
	}
	binary.BigEndian.PutUint32(newLoca[4*n:], uint32(newGlyf.Len()))

	head := append([]byte(nil), f.tabs["head"]...)
	binary.BigEndian.PutUint16(head[50:], 1) // long loca
	binary.BigEndian.PutUint32(head[8:], 0)  // checksum adjustment, set below
	tbls := map[string][]byte{
		"head": head, "hhea": f.tabs["hhea"], "maxp": f.tabs["maxp"], "hmtx": f.tabs["hmtx"],
		"loca": newLoca, "glyf": newGlyf.Bytes(),
	}
	for _, t := range append([]string{"cvt ", "fpgm", "prep"}, keepTables...) {
		if b := f.tabs[t]; b != nil {
			tbls[t] = b
		}
	}
	return writeSfnt(tbls), nil
}

func checksum(b []byte) uint32 {
	var sum uint32
	for i := 0; i < len(b); i += 4 {
		var w [4]byte
		copy(w[:], b[i:min(i+4, len(b))])
		sum += binary.BigEndian.Uint32(w[:])
	}
	return sum
}

// writeSfnt assembles a TrueType file from tables.
func writeSfnt(tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	for t := range tables {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	n := len(tags)
	entrySelector := bits.Len(uint(n)) - 1
	if n == 0 {
		entrySelector = 0
	}
	searchRange := (1 << entrySelector) * 16
	out := make([]byte, 12+16*n)
	copy(out, "\x00\x01\x00\x00")
	binary.BigEndian.PutUint16(out[4:], uint16(n))
	binary.BigEndian.PutUint16(out[6:], uint16(searchRange))
	binary.BigEndian.PutUint16(out[8:], uint16(entrySelector))
	binary.BigEndian.PutUint16(out[10:], uint16(n*16-searchRange))
	headAt := -1
	for i, t := range tags {
		b := tables[t]
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
		e := out[12+16*i:]
		copy(e, t)
		binary.BigEndian.PutUint32(e[4:], checksum(b))
		binary.BigEndian.PutUint32(e[8:], uint32(len(out)))
		binary.BigEndian.PutUint32(e[12:], uint32(len(b)))
		if t == "head" {
			headAt = len(out)
		}
		out = append(out, b...)
	}
	for len(out)%4 != 0 {
		out = append(out, 0)
	}
	if headAt >= 0 {
		binary.BigEndian.PutUint32(out[headAt+8:], 0xB1B0AFBA-checksum(out))
	}
	return out
}

// FontSet is the fonts values are drawn with, in order of preference: for
// each character the first font that has a glyph for it is used.
type FontSet struct {
	fonts []*Font
}

// NewFontSet loads the font files, skipping none: a file that cannot be read
// or parsed is an error, so a bad PDF_FONT_FILES is seen at once.
func NewFontSet(paths []string) (*FontSet, error) {
	fs := &FontSet{}
	for _, p := range paths {
		f, err := LoadFont(p)
		if err != nil {
			return nil, err
		}
		fs.fonts = append(fs.fonts, f)
	}
	return fs, nil
}

// Fonts returns the fonts in order of preference.
func (s *FontSet) Fonts() []*Font { return s.fonts }

// Empty reports whether there is no font at all.
func (s *FontSet) Empty() bool { return s == nil || len(s.fonts) == 0 }

// Lazy is a FontSet that loads its files on first use, so a server that
// never fills a form never reads a 4 MB CJK font.
type Lazy struct {
	Paths []string
	once  sync.Once
	set   *FontSet
	err   error
}

// Get loads the set once.
func (l *Lazy) Get() (*FontSet, error) {
	l.once.Do(func() { l.set, l.err = NewFontSet(l.Paths) })
	if l.err != nil {
		return nil, errs.Wrap(errs.Internal, l.err, "the form fonts cannot be loaded")
	}
	return l.set, nil
}

// DefaultFontFiles lists the form fonts found on this machine, in order of
// preference: a Helvetica-like Latin, Cyrillic and Greek font first, then a
// wide-coverage font for the rest, then CJK. The container image installs
// fonts-liberation and fonts-droid-fallback, which provide the first and the
// last; DejaVu Sans is the second choice for Latin, and WenQuanYi for CJK.
func DefaultFontFiles() []string {
	dirs := []string{"/usr/share/fonts/truetype", "/usr/local/share/fonts"}
	for _, d := range strings.Split(os.Getenv("XDG_DATA_DIRS"), ":") {
		if d != "" {
			dirs = append(dirs, filepath.Join(d, "fonts", "truetype"), filepath.Join(d, "fonts"))
		}
	}
	candidates := [][]string{
		{"liberation/LiberationSans-Regular.ttf", "liberation2/LiberationSans-Regular.ttf"},
		{"dejavu/DejaVuSans.ttf", "DejaVuSans.ttf"},
		{"droid/DroidSansFallbackFull.ttf", "droid/DroidSansFallback.ttf", "DroidSansFallbackFull.ttf"},
	}
	var out []string
	for _, group := range candidates {
		if p := firstExisting(dirs, group); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func firstExisting(dirs, names []string) string {
	for _, d := range dirs {
		for _, n := range names {
			p := filepath.Join(d, n)
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				return p
			}
		}
	}
	return ""
}
