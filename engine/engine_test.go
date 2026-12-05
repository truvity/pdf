package engine_test

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/truvity/pdf/engine"
	"github.com/truvity/pdf/errs"
)

func TestDecide(t *testing.T) {
	const o = engine.VirtualOrigin
	tests := []struct {
		name, method, url string
		want              engine.Action
		path, host        string
	}{
		{"entry", "GET", o + "/index.html", engine.Serve, "/index.html", ""},
		{"root", "GET", o + "/", engine.Serve, "/", ""},
		{"query ignored", "GET", o + "/a.css?v=3", engine.Serve, "/a.css", ""},
		{"head", "HEAD", o + "/a.css", engine.Serve, "/a.css", ""},
		{"explicit 443", "GET", "https://bundle.pdf.invalid:443/a", engine.Serve, "/a", ""},
		{"upper case host", "GET", "HTTPS://BUNDLE.PDF.INVALID/a", engine.Serve, "/a", ""},
		{"post to own origin", "POST", o + "/a", engine.Block, "", "bundle.pdf.invalid"},
		{"data", "GET", "data:image/png;base64,AAAA", engine.Pass, "", ""},
		{"DATA upper", "GET", "DATA:text/plain,hi", engine.Pass, "", ""},
		{"about blank", "GET", "about:blank", engine.Pass, "", ""},
		{"own blob", "GET", "blob:" + o + "/1234", engine.Pass, "", ""},
		{"foreign blob", "GET", "blob:https://example.com/1234", engine.Block, "", "blob"},
		{"external img", "GET", "https://example.com/x.png", engine.Block, "", "example.com"},
		{"http external", "GET", "http://example.com/", engine.Block, "", "example.com"},
		{"suffix trick", "GET", "https://bundle.pdf.invalid.example.com/a", engine.Block, "", "bundle.pdf.invalid.example.com"},
		{"userinfo trick", "GET", "https://bundle.pdf.invalid@example.com/a", engine.Block, "", "example.com"},
		{"userinfo on origin", "GET", "https://u:p@bundle.pdf.invalid/a", engine.Block, "", "bundle.pdf.invalid"},
		{"path trick", "GET", "https://example.com/https://bundle.pdf.invalid/", engine.Block, "", "example.com"},
		{"http scheme on origin", "GET", "http://bundle.pdf.invalid/a", engine.Block, "", "bundle.pdf.invalid"},
		{"other port", "GET", "https://bundle.pdf.invalid:8443/a", engine.Block, "", "bundle.pdf.invalid"},
		{"file", "GET", "file:///etc/passwd", engine.Block, "", "file"},
		{"ftp", "GET", "ftp://example.com/x", engine.Block, "", "example.com"},
		{"websocket", "GET", "wss://example.com/s", engine.Block, "", "example.com"},
		{"loopback", "GET", "http://127.0.0.1:8080/", engine.Block, "", "127.0.0.1"},
		{"metadata", "GET", "http://169.254.169.254/latest/meta-data/", engine.Block, "", "169.254.169.254"},
		{"protocol relative", "GET", "//example.com/x", engine.Block, "", "example.com"},
		{"garbage", "GET", "http://[::1", engine.Block, "", "invalid"},
		{"empty", "GET", "", engine.Block, "", ""},
		{"javascript", "GET", "javascript:alert(1)", engine.Block, "", "javascript"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := engine.Decide(tc.method, tc.url)
			if d.Action != tc.want {
				t.Fatalf("action = %d, want %d", d.Action, tc.want)
			}
			if tc.want == engine.Serve && d.Path != tc.path {
				t.Errorf("path = %q, want %q", d.Path, tc.path)
			}
			if tc.want == engine.Block && d.Host != tc.host {
				t.Errorf("host = %q, want %q", d.Host, tc.host)
			}
		})
	}
}

func TestBlockedRecorder(t *testing.T) {
	r := engine.NewBlockedRecorder(2)
	for _, h := range []string{"a", "a", "b", "c", "d"} {
		r.Add(h)
	}
	if r.Count != 5 {
		t.Fatalf("count = %d", r.Count)
	}
	if len(r.Hosts) != 2 || r.Hosts[0] != "a" || r.Hosts[1] != "b" {
		t.Fatalf("hosts = %v", r.Hosts)
	}
}

func TestParseLength(t *testing.T) {
	good := map[string]float64{"25.4mm": 1, "2.54cm": 1, "1in": 1, "72pt": 1, "96px": 1, "10MM": 10 / 25.4, "0mm": 0}
	for in, want := range good {
		got, err := engine.ParseLength(in)
		if err != nil || math.Abs(got-want) > 1e-9 {
			t.Errorf("%q: %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "10", "mm", "-1mm", "abcmm", "NaNmm", "Infmm", "1m"} {
		if _, err := engine.ParseLength(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func resolve(t *testing.T, js string) (engine.Resolved, error) {
	t.Helper()
	var o engine.Options
	if err := json.Unmarshal([]byte(js), &o); err != nil {
		return engine.Resolved{}, err
	}
	return o.Resolve(30 * time.Second)
}

func TestResolveDefaults(t *testing.T) {
	r, err := resolve(t, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if r.WidthIn != 8.27 || r.HeightIn != 11.69 || r.Scale != 1 || !r.PrintBackground || r.Media != "print" {
		t.Fatalf("defaults: %+v", r)
	}
	if math.Abs(r.MarginTop-10/25.4) > 1e-9 || r.DisplayHeaderFooter {
		t.Fatalf("margin/headers: %+v", r)
	}
}

func TestResolveOptions(t *testing.T) {
	r, err := resolve(t, `{"pageSize":"letter","landscape":true,"scale":0.8,"printBackground":false,
		"margin":{"top":"1in","left":"0mm"},"footerTemplate":"<span class='pageNumber'></span>","media":"screen",
		"ready":{"flag":true,"selector":"#done","timeoutMs":2000},"timeoutMs":5000}`)
	if err != nil {
		t.Fatal(err)
	}
	if r.WidthIn != 8.5 || r.HeightIn != 11 || !r.Landscape || r.Scale != 0.8 || r.PrintBackground ||
		r.MarginTop != 1 || r.MarginLeft != 0 || r.Media != "screen" {
		t.Fatalf("resolved: %+v", r)
	}
	if !r.DisplayHeaderFooter || r.HeaderTemplate != "<div></div>" {
		t.Fatalf("header/footer: %+v", r)
	}
	if !r.ReadyFlag || r.ReadySelector != "#done" || r.ReadyTimeout != 2*time.Second || r.Timeout != 5*time.Second {
		t.Fatalf("ready/timeout: %+v", r)
	}
}

func TestResolveCustomSizeAndTimeoutCap(t *testing.T) {
	r, err := resolve(t, `{"pageSize":{"width":"100mm","height":"150mm"},"timeoutMs":999999}`)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(r.WidthIn-100/25.4) > 1e-9 || r.Timeout != 30*time.Second {
		t.Fatalf("resolved: %+v", r)
	}
}

func TestResolveRefusals(t *testing.T) {
	bad := map[string]string{
		"unknown name":         `{"pageSize":"A3"}`,
		"unit missing":         `{"pageSize":{"width":"210","height":"297mm"}}`,
		"width only":           `{"pageSize":{"width":"210mm"}}`,
		"tiny page":            `{"pageSize":{"width":"1mm","height":"1mm"}}`,
		"huge page":            `{"pageSize":{"width":"10000mm","height":"297mm"}}`,
		"margin without unit":  `{"margin":{"top":"10"}}`,
		"margins eat the page": `{"margin":{"left":"100mm","right":"120mm"}}`,
		"negative margin":      `{"margin":{"top":"-1mm"}}`,
		"scale high":           `{"scale":5}`,
		"scale low":            `{"scale":0.01}`,
		"media":                `{"media":"tv"}`,
		"ready empty":          `{"ready":{}}`,
		"ready negative":       `{"ready":{"flag":true,"timeoutMs":-1}}`,
		"timeout negative":     `{"timeoutMs":-5}`,
	}
	for name, js := range bad {
		t.Run(name, func(t *testing.T) {
			_, err := resolve(t, js)
			if err == nil || errs.CodeOf(err) != errs.InvalidInput {
				t.Fatalf("got %v", err)
			}
		})
	}
	var o engine.Options
	o.HeaderTemplate = string(make([]byte, engine.MaxTemplateBytes+1))
	if _, err := o.Resolve(0); errs.CodeOf(err) != errs.TooLarge {
		t.Fatalf("big template: %v", err)
	}
}

func TestPageSizeRoundTrip(t *testing.T) {
	for _, in := range []string{`"A4"`, `{"width":"1in","height":"2in"}`} {
		var p engine.PageSize
		if err := json.Unmarshal([]byte(in), &p); err != nil {
			t.Fatal(err)
		}
		out, _ := json.Marshal(p)
		if string(out) != in {
			t.Errorf("round trip %s -> %s", in, out)
		}
	}
	var p engine.PageSize
	if err := json.Unmarshal([]byte(`{"w":1}`), &p); err == nil {
		t.Error("unknown field accepted")
	}
	if err := json.Unmarshal([]byte(`12`), &p); err == nil {
		t.Error("number accepted")
	}
}
