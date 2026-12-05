// Package imgdiff compares two rasterised pages with a perceptual
// threshold, for golden-image tests.
//
// Exact pixel equality is the wrong test for text rendered by a browser:
// sub-pixel positioning and anti-aliasing move by a fraction of a pixel
// between builds, and a golden that fails on that teaches people to
// regenerate it without looking. Here a pixel counts as different only when
// no pixel within Radius of it has a colour within Delta of it (CIE76 ΔE in
// Lab), and the images match when at most MaxRatio of the pixels differ.
// A moved block, a missing glyph run or a wrong colour still fails.
package imgdiff

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

// Options tune the comparison. The zero value is usable.
type Options struct {
	// Delta is the colour distance (ΔE76) under which two pixels are the
	// same. Default 8: a visible but small difference.
	Delta float64
	// Radius is the neighbourhood searched for a matching pixel. Default 1.
	Radius int
	// MaxRatio is the share of differing pixels tolerated. Default 0.005.
	MaxRatio float64
}

func (o Options) withDefaults() Options {
	if o.Delta <= 0 {
		o.Delta = 8
	}
	if o.Radius < 0 {
		o.Radius = 0
	} else if o.Radius == 0 {
		o.Radius = 1
	}
	if o.MaxRatio <= 0 {
		o.MaxRatio = 0.005
	}
	return o
}

// Result is the outcome of a comparison.
type Result struct {
	Pixels    int
	Different int
	Ratio     float64
	// Diff marks differing pixels in red over a faded copy of the first image.
	Diff image.Image
}

// OK reports whether the images match under o.
func (r Result) OK(o Options) bool { return r.Ratio <= o.withDefaults().MaxRatio }

// Compare compares a (the actual image) against b (the golden). Images of
// different sizes never match.
func Compare(a, b image.Image, o Options) (Result, error) {
	o = o.withDefaults()
	ab, bb := a.Bounds(), b.Bounds()
	if ab.Dx() != bb.Dx() || ab.Dy() != bb.Dy() {
		return Result{Ratio: 1}, fmt.Errorf("image sizes differ: %dx%d against %dx%d", ab.Dx(), ab.Dy(), bb.Dx(), bb.Dy())
	}
	w, h := ab.Dx(), ab.Dy()
	la, lb := toLab(a), toLab(b)

	diff := image.NewNRGBA(image.Rect(0, 0, w, h))
	different := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if matches(la, lb, w, h, x, y, o) {
				r, g, bl, _ := a.At(ab.Min.X+x, ab.Min.Y+y).RGBA()
				diff.SetNRGBA(x, y, color.NRGBA{R: fade(r), G: fade(g), B: fade(bl), A: 255})
				continue
			}
			different++
			diff.SetNRGBA(x, y, color.NRGBA{R: 255, A: 255})
		}
	}
	res := Result{Pixels: w * h, Different: different, Diff: diff}
	if res.Pixels > 0 {
		res.Ratio = float64(different) / float64(res.Pixels)
	}
	return res, nil
}

func fade(v uint32) uint8 { return uint8(255 - (255-v>>8)/3) }

// matches reports whether pixel (x, y) of a is close to some pixel within
// the radius of (x, y) in b, and the other way round: a symmetric check, so
// a sliver that exists in only one image is caught from either side.
func matches(a, b []lab, w, h, x, y int, o Options) bool {
	return near(a[y*w+x], b, w, h, x, y, o) && near(b[y*w+x], a, w, h, x, y, o)
}

func near(p lab, other []lab, w, h, x, y int, o Options) bool {
	limit := o.Delta * o.Delta
	for dy := -o.Radius; dy <= o.Radius; dy++ {
		for dx := -o.Radius; dx <= o.Radius; dx++ {
			nx, ny := x+dx, y+dy
			if nx < 0 || ny < 0 || nx >= w || ny >= h {
				continue
			}
			if p.dist2(other[ny*w+nx]) <= limit {
				return true
			}
		}
	}
	return false
}

type lab struct{ l, a, b float64 }

func (p lab) dist2(q lab) float64 {
	dl, da, db := p.l-q.l, p.a-q.a, p.b-q.b
	return dl*dl + da*da + db*db
}

func toLab(img image.Image) []lab {
	b := img.Bounds()
	out := make([]lab, 0, b.Dx()*b.Dy())
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			out = append(out, rgbToLab(float64(r)/65535, float64(g)/65535, float64(bl)/65535))
		}
	}
	return out
}

func srgbToLinear(c float64) float64 {
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}

func rgbToLab(r, g, b float64) lab {
	r, g, b = srgbToLinear(r), srgbToLinear(g), srgbToLinear(b)
	x := (0.4124564*r + 0.3575761*g + 0.1804375*b) / 0.95047
	y := 0.2126729*r + 0.7151522*g + 0.0721750*b
	z := (0.0193339*r + 0.1191920*g + 0.9503041*b) / 1.08883
	f := func(t float64) float64 {
		if t > 216.0/24389 {
			return math.Cbrt(t)
		}
		return (24389.0/27*t + 16) / 116
	}
	fx, fy, fz := f(x), f(y), f(z)
	return lab{l: 116*fy - 16, a: 500 * (fx - fy), b: 200 * (fy - fz)}
}

// Load reads a PNG file.
func Load(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return png.Decode(f)
}

// Save writes a PNG file.
func Save(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
