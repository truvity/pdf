package toolbox_test

import (
	"os"
	"testing"

	"github.com/truvity/pdf/toolbox"
)

// TestSubsetKeepingCmapLoadsAgain: the committed test fonts are made with
// SubsetKeeping, and a subset that keeps the layout tables is a font that
// LoadFont and the glyph lookups accept.
func TestSubsetKeepingCmapLoadsAgain(t *testing.T) {
	f, err := toolbox.LoadFont("../testdata/fonts/LiberationSans-Regular.ttf")
	if err != nil {
		t.Fatal(err)
	}
	g := f.Glyph('Я')
	if g == 0 {
		t.Fatal("no glyph for Я")
	}
	b, err := f.SubsetKeeping(map[uint16]bool{g: true}, "cmap", "post", "name", "OS/2")
	if err != nil {
		t.Fatal(err)
	}
	if len(b) >= len(mustRead(t, "../testdata/fonts/LiberationSans-Regular.ttf")) {
		t.Errorf("the subset is not smaller: %d bytes", len(b))
	}
	sub, err := toolbox.ParseFont("subset.ttf", b)
	if err != nil {
		t.Fatalf("the subset does not load: %v", err)
	}
	if sub.Glyph('Я') != g || sub.Advance(g) != f.Advance(g) {
		t.Error("the subset changed a glyph id or an advance")
	}
	// Plain Subset still drops the layout tables.
	plain, err := f.Subset(map[uint16]bool{g: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := toolbox.ParseFont("plain.ttf", plain); err == nil {
		t.Error("a plain subset should not parse as a font: it has no cmap")
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
