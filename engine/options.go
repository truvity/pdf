package engine

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/truvity/pdf/errs"
)

// Options are the print options of a render. The JSON form is the public
// API (docs/api.md); the zero value prints A4 portrait with 10 mm margins,
// backgrounds on, print media.
type Options struct {
	PageSize          PageSize `json:"pageSize,omitempty"`
	Margin            *Margin  `json:"margin,omitempty"`
	Landscape         bool     `json:"landscape,omitempty"`
	Scale             float64  `json:"scale,omitempty"`
	PrintBackground   *bool    `json:"printBackground,omitempty"`
	HeaderTemplate    string   `json:"headerTemplate,omitempty"`
	FooterTemplate    string   `json:"footerTemplate,omitempty"`
	PreferCSSPageSize bool     `json:"preferCSSPageSize,omitempty"`
	Media             string   `json:"media,omitempty"`
	Ready             *Ready   `json:"ready,omitempty"`
	TimeoutMs         int      `json:"timeoutMs,omitempty"`
}

// Ready delays printing until the page says it is done. Without it the
// page prints after the load event and once fonts are ready.
type Ready struct {
	// Flag waits for window.__pdfReady === true.
	Flag bool `json:"flag,omitempty"`
	// Selector waits for an element matching this CSS selector to exist.
	Selector string `json:"selector,omitempty"`
	// TimeoutMs bounds the wait (default 10000). Running out is a Timeout.
	TimeoutMs int `json:"timeoutMs,omitempty"`
}

// Margin holds CSS-style lengths with a unit ("10mm", "0.5in").
type Margin struct {
	Top    string `json:"top,omitempty"`
	Right  string `json:"right,omitempty"`
	Bottom string `json:"bottom,omitempty"`
	Left   string `json:"left,omitempty"`
}

// PageSize is "A4", "Letter" or {"width": "...", "height": "..."}.
type PageSize struct {
	Name          string
	Width, Height string
}

// UnmarshalJSON accepts a name or a width/height object.
func (p *PageSize) UnmarshalJSON(b []byte) error {
	var name string
	if err := json.Unmarshal(b, &name); err == nil {
		*p = PageSize{Name: name}
		return nil
	}
	var obj struct {
		Width  string `json:"width"`
		Height string `json:"height"`
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&obj); err != nil {
		return fmt.Errorf("pageSize must be \"A4\", \"Letter\" or {\"width\":\"…\",\"height\":\"…\"}")
	}
	*p = PageSize{Width: obj.Width, Height: obj.Height}
	return nil
}

// MarshalJSON is the inverse of UnmarshalJSON.
func (p PageSize) MarshalJSON() ([]byte, error) {
	if p.Name != "" || (p.Width == "" && p.Height == "") {
		return json.Marshal(p.Name)
	}
	return json.Marshal(struct {
		Width  string `json:"width"`
		Height string `json:"height"`
	}{p.Width, p.Height})
}

// Limits for option values.
const (
	MinPageInches    = 1.0
	MaxPageInches    = 100.0
	MaxTemplateBytes = 64 << 10
	MinScale         = 0.1
	MaxScale         = 2.0

	DefaultMargin       = "10mm"
	DefaultReadyTimeout = 10 * time.Second
)

// Resolved is Options after validation: numbers in inches, defaults filled.
type Resolved struct {
	WidthIn, HeightIn              float64
	MarginTop, MarginRight         float64
	MarginBottom, MarginLeft       float64
	Landscape                      bool
	Scale                          float64
	PrintBackground                bool
	HeaderTemplate, FooterTemplate string
	DisplayHeaderFooter            bool
	PreferCSSPageSize              bool
	Media                          string
	ReadyFlag                      bool
	ReadySelector                  string
	ReadyTimeout                   time.Duration
	Timeout                        time.Duration // zero: use the engine cap
}

var namedSizes = map[string][2]float64{
	"a4":     {8.27, 11.69},
	"letter": {8.5, 11},
}

// Resolve validates o and converts it to numbers. maxTimeout caps TimeoutMs.
func (o Options) Resolve(maxTimeout time.Duration) (Resolved, error) {
	r := Resolved{
		Landscape:         o.Landscape,
		Scale:             1,
		PrintBackground:   true,
		HeaderTemplate:    o.HeaderTemplate,
		FooterTemplate:    o.FooterTemplate,
		PreferCSSPageSize: o.PreferCSSPageSize,
		Media:             "print",
	}

	switch {
	case o.PageSize.Width != "" || o.PageSize.Height != "":
		w, err := ParseLength(o.PageSize.Width)
		if err != nil {
			return r, errs.Invalid("pageSize.width: %v", err)
		}
		h, err := ParseLength(o.PageSize.Height)
		if err != nil {
			return r, errs.Invalid("pageSize.height: %v", err)
		}
		r.WidthIn, r.HeightIn = w, h
	default:
		name := strings.ToLower(o.PageSize.Name)
		if name == "" {
			name = "a4"
		}
		dims, ok := namedSizes[name]
		if !ok {
			return r, errs.Invalid("pageSize %q is not A4, Letter or a width/height object", o.PageSize.Name)
		}
		r.WidthIn, r.HeightIn = dims[0], dims[1]
	}
	for _, v := range []float64{r.WidthIn, r.HeightIn} {
		if v < MinPageInches || v > MaxPageInches {
			return r, errs.Invalid("page dimensions must be between %.0f and %.0f inches", MinPageInches, MaxPageInches)
		}
	}

	m := Margin{}
	if o.Margin != nil {
		m = *o.Margin
	}
	var err error
	for _, f := range []struct {
		name string
		in   string
		out  *float64
	}{
		{"top", m.Top, &r.MarginTop}, {"right", m.Right, &r.MarginRight},
		{"bottom", m.Bottom, &r.MarginBottom}, {"left", m.Left, &r.MarginLeft},
	} {
		s := f.in
		if s == "" {
			s = DefaultMargin
		}
		if *f.out, err = ParseLength(s); err != nil {
			return r, errs.Invalid("margin.%s: %v", f.name, err)
		}
	}
	pw, ph := r.WidthIn, r.HeightIn
	if r.Landscape {
		pw, ph = ph, pw
	}
	if r.MarginLeft+r.MarginRight >= pw || r.MarginTop+r.MarginBottom >= ph {
		return r, errs.Invalid("margins leave no printable area")
	}

	if o.Scale != 0 {
		if math.IsNaN(o.Scale) || o.Scale < MinScale || o.Scale > MaxScale {
			return r, errs.Invalid("scale must be between %.1f and %.1f", MinScale, MaxScale)
		}
		r.Scale = o.Scale
	}
	if o.PrintBackground != nil {
		r.PrintBackground = *o.PrintBackground
	}
	if len(o.HeaderTemplate) > MaxTemplateBytes || len(o.FooterTemplate) > MaxTemplateBytes {
		return r, errs.TooBig("header and footer templates are limited to %d bytes each", MaxTemplateBytes)
	}
	r.DisplayHeaderFooter = o.HeaderTemplate != "" || o.FooterTemplate != ""
	if r.DisplayHeaderFooter {
		// Chromium prints the default (title, date) for an empty template;
		// an explicit empty div keeps the other side blank.
		if r.HeaderTemplate == "" {
			r.HeaderTemplate = "<div></div>"
		}
		if r.FooterTemplate == "" {
			r.FooterTemplate = "<div></div>"
		}
	}

	switch strings.ToLower(o.Media) {
	case "", "print":
	case "screen":
		r.Media = "screen"
	default:
		return r, errs.Invalid("media must be \"print\" or \"screen\"")
	}

	r.ReadyTimeout = DefaultReadyTimeout
	if o.Ready != nil {
		r.ReadyFlag = o.Ready.Flag
		r.ReadySelector = o.Ready.Selector
		if len(r.ReadySelector) > 1024 {
			return r, errs.Invalid("ready.selector is too long")
		}
		if !r.ReadyFlag && r.ReadySelector == "" {
			return r, errs.Invalid("ready needs flag or selector")
		}
		if o.Ready.TimeoutMs < 0 {
			return r, errs.Invalid("ready.timeoutMs must not be negative")
		}
		if o.Ready.TimeoutMs > 0 {
			r.ReadyTimeout = time.Duration(o.Ready.TimeoutMs) * time.Millisecond
		}
	}
	if o.TimeoutMs < 0 {
		return r, errs.Invalid("timeoutMs must not be negative")
	}
	if o.TimeoutMs > 0 {
		r.Timeout = time.Duration(o.TimeoutMs) * time.Millisecond
		if maxTimeout > 0 && r.Timeout > maxTimeout {
			r.Timeout = maxTimeout
		}
	}
	return r, nil
}

// ParseLength converts "10mm", "1.5cm", "0.5in", "12pt", "96px" to inches.
// A unit is required: a bare number is refused, so "10" never silently means
// ten of something.
func ParseLength(s string) (float64, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, fmt.Errorf("a length like \"10mm\" is required")
	}
	units := []struct {
		suffix string
		inches float64
	}{
		{"mm", 1 / 25.4}, {"cm", 1 / 2.54}, {"in", 1}, {"pt", 1.0 / 72}, {"px", 1.0 / 96},
	}
	for _, u := range units {
		if num, ok := strings.CutSuffix(s, u.suffix); ok {
			v, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				return 0, fmt.Errorf("%q is not a non-negative length", s)
			}
			return v * u.inches, nil
		}
	}
	return 0, fmt.Errorf("%q needs a unit (mm, cm, in, pt or px)", s)
}

// Canonical is a stable encoding of everything in r that changes the printed
// bytes, for deriving content-addressed output keys. Time limits are left out:
// they decide whether a render finishes, not what it produces. Equivalent
// requests ("A4" and the A4 dimensions, margins spelled "10mm" or left out)
// resolve to the same value and so to the same key.
func (r Resolved) Canonical() string {
	c := r
	c.Timeout, c.ReadyTimeout = 0, 0
	b, _ := json.Marshal(c)
	return string(b)
}
