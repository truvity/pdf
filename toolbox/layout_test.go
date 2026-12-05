package toolbox

import (
	"strings"
	"testing"
)

// fake glyphs: every character is 500/1000 em wide.
func fakeGlyphs(s string) []glyph {
	f := &Font{upem: 1000, asc: 900, desc: -200}
	var out []glyph
	for _, r := range s {
		out = append(out, glyph{r: r, font: f, adv: 500})
	}
	return out
}

func text(lines [][]glyph) []string {
	var out []string
	for _, l := range lines {
		var b strings.Builder
		for _, g := range l {
			b.WriteRune(g.r)
		}
		out = append(out, b.String())
	}
	return out
}

func TestWrapBreaksAtSpacesAndNewlines(t *testing.T) {
	// 5 characters per line (2500 units).
	got := text(wrap(fakeGlyphs("ab cd efgh\nij"), 2500))
	want := []string{"ab cd", "efgh", "ij"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestWrapSplitsALongWordAndCJK(t *testing.T) {
	got := text(wrap(fakeGlyphs("abcdefghij"), 2500))
	if strings.Join(got, "|") != "abcde|fghij" {
		t.Fatalf("long word: %q", got)
	}
	got = text(wrap(fakeGlyphs("漢字日本語です"), 1500))
	if strings.Join(got, "|") != "漢字日|本語で|す" {
		t.Fatalf("cjk: %q", got)
	}
}

func TestWrapKeepsEmptyLines(t *testing.T) {
	got := text(wrap(fakeGlyphs("a\n\nb"), 5000))
	if strings.Join(got, "|") != "a||b" {
		t.Fatalf("got %q", got)
	}
	if got := wrap(nil, 100); len(got) != 1 || len(got[0]) != 0 {
		t.Fatalf("empty text is one empty line: %v", got)
	}
}

func TestLayoutShrinksSingleLineToFit(t *testing.T) {
	gl := fakeGlyphs(strings.Repeat("x", 40)) // 20 em wide
	l := layout(gl, 104, 20, 12, 6, false, false, 0, 0)
	// 100 pt available: 12 pt would be 240 pt; it shrinks to 5 -> clamped at the minimum 6.
	if l.size != 6 {
		t.Fatalf("size %v, want the minimum 6", l.size)
	}
	l = layout(gl, 204, 20, 12, 6, false, false, 0, 0)
	if l.size < 9.9 || l.size > 10.1 {
		t.Fatalf("size %v, want 10 (200 pt for 20 em)", l.size)
	}
	l = layout(fakeGlyphs("xx"), 204, 20, 12, 6, false, false, 0, 2)
	if l.size != 12 || l.lines[0].x <= 100 {
		t.Fatalf("a short right-aligned value keeps its size: %+v", l)
	}
}

func TestLayoutMultilineShrinksToHeight(t *testing.T) {
	gl := fakeGlyphs(strings.Repeat("word ", 60))
	l := layout(gl, 100, 40, 12, 6, true, false, 0, 0)
	if l.size >= 12 {
		t.Fatalf("the text cannot fit at 12 pt in 100x40, got %v", l.size)
	}
	if l.size < 6 {
		t.Fatalf("below the minimum: %v", l.size)
	}
}

func TestLayoutCombCentresEachCharacter(t *testing.T) {
	l := layout(fakeGlyphs("abc"), 80, 20, 10, 6, false, true, 8, 0)
	xs := l.lines[0].xs
	if len(xs) != 3 || xs[0] <= 0 || xs[1]-xs[0] != 10 {
		t.Fatalf("cells are 10 wide: %v", xs)
	}
}

func TestParseDAKeepsOnlyColourOperators(t *testing.T) {
	d := parseDA("/Helv 9 Tf 0.09 0.341 0.513 rg")
	if d.size != 9 || d.color != "0.09 0.341 0.513 rg" {
		t.Fatalf("%+v", d)
	}
	d = parseDA("/Helv 0 Tf 0 g")
	if d.size != 0 || d.color != "0 g" {
		t.Fatalf("%+v", d)
	}
	d = parseDA("/Helv 9 Tf (evil) Tj 1 0 0 rg")
	if d.color != "0 g" {
		t.Fatalf("an operator that is not a colour must be dropped: %+v", d)
	}
}

func TestCleanValue(t *testing.T) {
	if got := cleanValue("a\r\nb\tc\x00d", true); got != "a\nb cd" {
		t.Errorf("multiline: %q", got)
	}
	if got := cleanValue("a\nb", false); got != "a b" {
		t.Errorf("single line: %q", got)
	}
}
