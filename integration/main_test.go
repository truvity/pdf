//go:build integration

package integration_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// fontsDir holds the only fonts the tests see: Liberation Sans (OFL) and a
// subset of Droid Sans Fallback (Apache-2.0) for the CJK values of the form
// tests. See testdata/fonts/NOTICE.txt.
const fontsDir = "../testdata/fonts"

// formFonts are the TrueType files FillForm draws with in these tests, instead
// of whatever the host has installed.
func formFonts() []string {
	abs, _ := filepath.Abs(fontsDir)
	return []string{
		filepath.Join(abs, "LiberationSans-Regular.ttf"),
		filepath.Join(abs, "DroidSansFallback-test-subset.ttf"),
	}
}

// TestMain points fontconfig at the committed fonts, with hinting and
// anti-aliasing settings fixed, for this process and every child (Chromium,
// pdftoppm). Without it the goldens would depend on the fonts and the
// fontconfig settings of the machine that runs them: Chromium takes its glyph
// metrics from them, and poppler substitutes the template's Helvetica through
// them. The goldens are therefore the same on a laptop, in CI and in the image.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pdf-fontconfig-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	abs, _ := filepath.Abs(fontsDir)
	conf := filepath.Join(dir, "fonts.conf")
	if err := os.WriteFile(conf, []byte(fontconfig(abs, filepath.Join(dir, "cache"))), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = os.Unsetenv("FONTCONFIG_PATH")
	_ = os.Setenv("FONTCONFIG_FILE", conf)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func fontconfig(fonts, cache string) string {
	alias := func(from string) string {
		return fmt.Sprintf(`<match target="pattern"><test name="family" qual="any"><string>%s</string></test>`+
			`<edit name="family" mode="assign" binding="same"><string>Liberation Sans</string></edit></match>`, from)
	}
	return `<?xml version="1.0"?>
<!DOCTYPE fontconfig SYSTEM "urn:fontconfig:fonts.dtd">
<fontconfig>
  <dir>` + fonts + `</dir>
  <cachedir>` + cache + `</cachedir>
  <match target="font">
    <edit name="antialias" mode="assign"><bool>true</bool></edit>
    <edit name="hinting" mode="assign"><bool>false</bool></edit>
    <edit name="hintstyle" mode="assign"><const>hintnone</const></edit>
    <edit name="autohint" mode="assign"><bool>false</bool></edit>
    <edit name="rgba" mode="assign"><const>none</const></edit>
    <edit name="lcdfilter" mode="assign"><const>lcdnone</const></edit>
    <edit name="embeddedbitmap" mode="assign"><bool>false</bool></edit>
  </match>
  ` + alias("sans-serif") + alias("serif") + alias("monospace") + alias("Helvetica") + alias("Arial") + alias("sans") + `
</fontconfig>
`
}
