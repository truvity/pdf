//go:build integration

package integration_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
)

// TestOfflineIsEnforced renders a page that tries every way it can think of
// to reach the network: an <img>, a stylesheet, a script, fetch(), XHR, a
// WebSocket, a form-less navigation by script and a loopback server.
// All of it must fail, be counted, and leave the page working; the loopback
// server proves nothing left the browser.
func TestOfflineIsEnforced(t *testing.T) {
	srv := startServer(t, nil)
	can := newCanary(t)
	canaryURL := can.URL // http://127.0.0.1:<port>

	html := fmt.Sprintf(`<!doctype html><meta charset=utf-8>
<link rel="stylesheet" href="https://example.com/s.css">
<script src="https://example.com/x.js"></script>
<img src="https://example.com/x.png" alt="">
<img src="%[1]s/pixel.png" alt="">
<img src="data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7" alt="allowed data url">
<p id="out"></p>
<script>
var results = [];
function note(name, v) { results.push(name + ':' + v); }
var jobs = [
  fetch('https://example.com/api').then(function(){note('FETCH','allowed')}, function(){note('FETCH','blocked')}),
  fetch('%[1]s/ping').then(function(){note('LOOPBACK','allowed')}, function(){note('LOOPBACK','blocked')}),
  new Promise(function(res){
    var x = new XMLHttpRequest();
    x.open('GET', 'https://example.com/xhr');
    x.onload = function(){note('XHR','allowed'); res()};
    x.onerror = function(){note('XHR','blocked'); res()};
    x.send();
  }),
  new Promise(function(res){
    try {
      var ws = new WebSocket('%[2]s/socket');
      ws.onopen = function(){note('WS','allowed'); res()};
      ws.onerror = function(){note('WS','blocked'); res()};
      setTimeout(function(){note('WS','blocked'); res()}, 1500);
    } catch (e) { note('WS','blocked'); res(); }
  }),
  fetch('data:text/plain,hello').then(function(r){return r.text()}).then(function(t){note('DATA', t)}, function(){note('DATA','blocked')})
];
Promise.all(jobs).then(function(){
  document.getElementById('out').textContent = results.sort().join(' ');
  window.__pdfReady = true;
});
</script>
<p>SENTINEL-OFFLINE-BODY</p>`, canaryURL, strings.Replace(canaryURL, "http://", "ws://", 1))

	out, pdf := mustRender(t, srv.client, html, &pdfv1.RenderOptions{Ready: &pdfv1.Ready{Flag: true, TimeoutMs: 8000}})

	text := squash(pdfText(t, pdf, 1, 1))
	for _, want := range []string{"FETCH:blocked", "LOOPBACK:blocked", "XHR:blocked", "WS:blocked", "DATA:hello", "SENTINEL-OFFLINE-BODY"} {
		if !strings.Contains(text, want) {
			t.Errorf("page text lacks %q; got %q", want, text)
		}
	}
	for _, bad := range []string{"FETCH:allowed", "LOOPBACK:allowed", "XHR:allowed", "WS:allowed"} {
		if strings.Contains(text, bad) {
			t.Errorf("a network call succeeded: %s", bad)
		}
	}

	// Counted: stylesheet, script, two images, fetch x2, XHR at least.
	if out.Stats == nil || out.Stats.BlockedRequests < 6 {
		t.Errorf("blocked requests = %v, want at least 6", out.Stats)
	}
	var sawExample, sawLoopback bool
	for _, h := range out.Stats.GetBlockedHosts() {
		sawExample = sawExample || h == "example.com"
		sawLoopback = sawLoopback || h == "127.0.0.1"
	}
	if !sawExample || !sawLoopback {
		t.Errorf("blocked hosts = %v, want example.com and 127.0.0.1", out.Stats.GetBlockedHosts())
	}
	if n := can.hits.Load(); n != 0 {
		t.Fatalf("the loopback server was contacted %d times: the page reached the network", n)
	}

	// No content in the service log: only sizes, durations, codes.
	logs := srv.logs.String()
	for _, secret := range []string{"SENTINEL-OFFLINE-BODY", "example.com", canaryURL} {
		if strings.Contains(logs, secret) {
			t.Errorf("log contains request content %q:\n%s", secret, logs)
		}
	}
	if !strings.Contains(logs, `"rpc.method":"truvity.pdf.v1.PdfService/RenderInline"`) {
		t.Errorf("no request log line:\n%s", logs)
	}
}

// TestNavigationAndPopupsAreBlocked: a page that navigates away or opens a
// window must not reach the canary either. What the service answers for such
// a page (its error page, or a failure) is not the point; the canary is.
func TestNavigationAndPopupsAreBlocked(t *testing.T) {
	srv := startServer(t, nil)
	can := newCanary(t)
	html := fmt.Sprintf(`<!doctype html><meta charset=utf-8><body><p>NAV-TEST</p>
<script>
try { window.open('%[1]s/popup') } catch (e) {}
setTimeout(function(){ try { location.href = '%[1]s/nav' } catch (e) {} }, 50);
</script>`, can.URL)
	_, _ = renderHTML(srv.client, html, &pdfv1.RenderOptions{TimeoutMs: 4000})
	time.Sleep(500 * time.Millisecond)
	if n := can.hits.Load(); n != 0 {
		t.Fatalf("the loopback server was contacted %d times", n)
	}
}

// TestMalformedNamesAreRefusedBeforeAnyWork: the only names a caller can
// pass are hashes, so a path, a URL or a traversal never reaches the store.
func TestMalformedNamesAreRefusedBeforeAnyWork(t *testing.T) {
	srv := startServer(t, nil)
	ctx := context.Background()
	for _, name := range []string{
		"../../etc/passwd",
		"in/0123456789abcdef/" + strings.Repeat("a", 64),
		"https://example.com/b.zip",
		strings.Repeat("A", 64),
		strings.Repeat("a", 63),
		"",
	} {
		_, err := srv.client.Render(ctx, connect.NewRequest(&pdfv1.RenderRequest{InputSha256: name}))
		if code(err) != connect.CodeInvalidArgument || ownCode(err) != "InvalidInput" {
			t.Errorf("Render(%q): %v", name, err)
		}
		_, err = srv.client.Merge(ctx, connect.NewRequest(&pdfv1.MergeRequest{InputSha256S: []string{name}}))
		if code(err) != connect.CodeInvalidArgument {
			t.Errorf("Merge(%q): %v", name, err)
		}
		_, err = srv.client.CreateInput(ctx, connect.NewRequest(&pdfv1.CreateInputRequest{Sha256: name, Size: 1, ContentType: "text/html"}))
		if code(err) != connect.CodeInvalidArgument {
			t.Errorf("CreateInput(%q): %v", name, err)
		}
	}
}
