//go:build integration

package integration_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

// TestTelemetryReachesTheCollector runs the real server with an OTLP endpoint
// and a real Chromium: the first render launches the browser (cold), the
// second reuses it (warm), and a collector that stands where the OTLP
// extension would sees the spans and the metrics, without the HTML.
func TestTelemetryReachesTheCollector(t *testing.T) {
	var mu sync.Mutex
	var traces [][]byte
	var metrics []byte
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v1/traces":
			traces = append(traces, b)
		case "/v1/metrics":
			metrics = b
		}
	}))
	defer collector.Close()

	srv := startServer(t, map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": collector.URL,
		"OTEL_TRACES_SAMPLER":         "always_on",
		"OTEL_RESOURCE_ATTRIBUTES":    "deployment.environment.name=devel",
	})
	for _, html := range []string{"<h1>first-secret-heading</h1>", "<h1>second-secret-heading</h1>"} {
		mustRender(t, srv.client, html, nil)
	}

	mu.Lock()
	defer mu.Unlock()
	kinds := map[string]int{}
	names := map[string]bool{}
	for _, body := range traces {
		var req colltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					names[s.Name] = true
					if s.Name == "chromium.launch" {
						for _, kv := range s.Attributes {
							if kv.Key == "pdf.chromium.kind" {
								kinds[kv.Value.GetStringValue()]++
							}
						}
					}
				}
			}
		}
		if bytes.Contains(body, []byte("secret-heading")) {
			t.Error("document content in a span")
		}
	}
	if kinds["cold"] != 1 || kinds["warm"] != 1 {
		t.Errorf("chromium.launch kinds = %v", kinds)
	}
	for _, want := range []string{"truvity.pdf.v1.PdfService/RenderInline", "render", "storage.put"} {
		if !names[want] {
			t.Errorf("no %q span; got %v", want, names)
		}
	}
	for _, want := range []string{"pdf.requests", "pdf.chromium.starts", "pdf.render.duration", "pdf.pages"} {
		if !strings.Contains(string(metrics), want) {
			t.Errorf("metric %s not exported", want)
		}
	}
	if bytes.Contains(metrics, []byte("secret-heading")) {
		t.Error("document content in a metric")
	}
}
