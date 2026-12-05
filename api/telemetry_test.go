package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/truvity/pdf/engine"
	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
	"github.com/truvity/pdf/telemetry"
)

const renderMethod = "truvity.pdf.v1.PdfService/Render"

func newTelemetry(t *testing.T) (*telemetry.Telemetry, *tracetest.InMemoryExporter, *sdkmetric.ManualReader) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	rd := sdkmetric.NewManualReader()
	tel := telemetry.Setup(context.Background(), telemetry.Options{
		Getenv:       func(k string) string { return map[string]string{"OTEL_TRACES_SAMPLER": "always_on"}[k] },
		Version:      "test",
		SpanExporter: exp,
		MetricReader: rd,
	})
	t.Cleanup(func() { tel.Shutdown(context.Background()) })
	return tel, exp, rd
}

func counter(t *testing.T, rd *sdkmetric.ManualReader, name, method, outcome string) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := rd.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				mv, _ := dp.Attributes.Value(attribute.Key(telemetry.KeyMethod))
				ov, _ := dp.Attributes.Value(attribute.Key(telemetry.KeyOutcome))
				if mv.AsString() == method && (outcome == "" || ov.AsString() == outcome) {
					return dp.Value
				}
			}
		}
	}
	t.Fatalf("no %s series for %s %s", name, method, outcome)
	return 0
}

func attrs(kvs []attribute.KeyValue) map[string]any {
	m := map[string]any{}
	for _, kv := range kvs {
		m[string(kv.Key)] = kv.Value.AsInterface()
	}
	return m
}

// TestCallsAreTraced: a call makes a server span with the allowed attributes
// and child spans for the storage and the render, the caller's traceparent is
// the parent, and the metrics count the outcomes.
func TestCallsAreTraced(t *testing.T) {
	tel, exp, rd := newTelemetry(t)
	e := startWith(t, nil, tel)
	html := []byte("<p>very-private-sentence</p>")
	h := upload(t, e.client, html, "text/html")

	const parent = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	req := connect.NewRequest(&pdfv1.RenderRequest{InputSha256: h})
	req.Header().Set("Traceparent", parent)
	first, err := e.client.Render(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	// The same call again is answered from the stored output.
	if _, err := e.client.Render(context.Background(), connect.NewRequest(&pdfv1.RenderRequest{InputSha256: h})); err != nil {
		t.Fatal(err)
	}
	_, notFound := render(e.client, sha([]byte("missing")), nil)
	wantCode(t, notFound, connect.CodeNotFound, "NotFound")
	_, bad := render(e.client, "not-a-hash", nil)
	wantCode(t, bad, connect.CodeInvalidArgument, "InvalidInput")
	_ = first

	byName := map[string][]tracetest.SpanStub{}
	for _, s := range exp.GetSpans() {
		byName[s.Name] = append(byName[s.Name], s)
	}
	servers := byName[renderMethod]
	if len(servers) != 4 {
		t.Fatalf("server spans = %d, names %v", len(servers), keysOf(byName))
	}
	var traced *tracetest.SpanStub
	for i, s := range servers {
		if s.Parent.TraceID().String() == "0af7651916cd43dd8448eb211c80319c" {
			traced = &servers[i]
		}
	}
	if traced == nil {
		t.Fatal("no server span under the caller's trace")
	}
	if traced.Parent.SpanID().String() != "b7ad6b7169203331" {
		t.Errorf("parent span = %s", traced.Parent.SpanID())
	}
	got := attrs(traced.Attributes)
	if got[telemetry.KeyOutcome] != "ok" || got[telemetry.KeyPages] != int64(1) || got[telemetry.KeyCacheHit] != false ||
		got[telemetry.KeyColdStart] == nil || got[telemetry.KeyCaller] == nil || got[telemetry.KeyBytesIn] != int64(len(html)) ||
		got[telemetry.KeyBytesOut].(int64) <= 0 {
		t.Errorf("server span attributes = %v", got)
	}
	children := map[string]bool{}
	for _, name := range []string{"render", "storage.get", "storage.put"} {
		for _, s := range byName[name] {
			if s.Parent.SpanID() == traced.SpanContext.SpanID() && s.SpanContext.TraceID() == traced.SpanContext.TraceID() {
				children[name] = true
			}
		}
	}
	if len(children) != 3 {
		t.Errorf("child spans of the call: %v", children)
	}

	// Metrics: two ok (one of them a cache hit), one not found, one rejected.
	if n := counter(t, rd, "pdf.requests", renderMethod, "ok"); n != 2 {
		t.Errorf("ok = %d", n)
	}
	if n := counter(t, rd, "pdf.requests", renderMethod, "not_found"); n != 1 {
		t.Errorf("not_found = %d", n)
	}
	if n := counter(t, rd, "pdf.requests", renderMethod, "rejected"); n != 1 {
		t.Errorf("rejected = %d", n)
	}
	if n := counter(t, rd, "pdf.requests", renderMethod, "error"); n != 0 {
		t.Errorf("error = %d", n)
	}
	if n := counter(t, rd, "pdf.cache.hits", renderMethod, ""); n != 1 {
		t.Errorf("cache hits = %d", n)
	}

	// No span or metric carries anything but allowed keys, and none carries
	// the content or an object URL.
	for _, s := range exp.GetSpans() {
		for _, kv := range s.Attributes {
			if !telemetry.Allowed(string(kv.Key)) {
				t.Errorf("span %s has %s", s.Name, kv.Key)
			}
			if strings.Contains(kv.Value.String(), "very-private-sentence") || strings.Contains(kv.Value.String(), "X-Amz") {
				t.Errorf("span %s leaks %s", s.Name, kv.Key)
			}
		}
	}
}

func keysOf[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestEngineFailureIsAnErrorOutcome: the service's own failure counts as an
// error, a client's mistake does not.
func TestEngineFailureIsAnErrorOutcome(t *testing.T) {
	tel, _, rd := newTelemetry(t)
	e := startWith(t, nil, tel)
	e.eng.result = func() (*engine.Result, error) { return nil, errors.New("boom") }
	h := upload(t, e.client, []byte("<p>x</p>"), "text/html")
	if _, err := render(e.client, h, nil); err == nil {
		t.Fatal("expected an error")
	}
	if n := counter(t, rd, "pdf.requests", renderMethod, "error"); n != 1 {
		t.Errorf("error = %d", n)
	}
}

// TestLogLinesFollowTheDataModel: each line is one JSON object with the data
// model's fields, carries the trace and span of the call, and none of the
// content.
func TestLogLinesFollowTheDataModel(t *testing.T) {
	tel, exp, _ := newTelemetry(t)
	e := startWith(t, nil, tel)
	h := upload(t, e.client, []byte("<p>very-private-sentence</p>"), "text/html")
	if _, err := render(e.client, h, nil); err != nil {
		t.Fatal(err)
	}
	var call map[string]any
	for _, l := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not JSON: %q", l)
		}
		for _, k := range []string{"timestamp", "severity_text", "severity_number", "body", "attributes"} {
			if _, ok := m[k]; !ok {
				t.Errorf("%q missing in %s", k, l)
			}
		}
		at, _ := m["attributes"].(map[string]any)
		if at[telemetry.KeyMethod] == renderMethod {
			call = m
		}
	}
	if call == nil {
		t.Fatalf("no call line in %s", e.logs.String())
	}
	var serverTrace string
	for _, s := range exp.GetSpans() {
		if s.Name == renderMethod {
			serverTrace = s.SpanContext.TraceID().String()
		}
	}
	if call["body"] != "call" || call["trace_id"] != serverTrace {
		t.Errorf("call line = %v, server trace %s", call, serverTrace)
	}
	at := call["attributes"].(map[string]any)
	if at[telemetry.KeyOutcome] != "ok" || at[telemetry.KeyPages] != float64(1) {
		t.Errorf("attributes = %v", at)
	}
}

type stuckExporter struct{}

func (stuckExporter) ExportSpans(ctx context.Context, _ []sdktrace.ReadOnlySpan) error {
	<-ctx.Done()
	return ctx.Err()
}
func (stuckExporter) Shutdown(context.Context) error { return nil }

// TestStuckExporterDoesNotFailTheCall: the flush at the end of a call waits
// for its deadline at most, and the call still succeeds.
func TestStuckExporterDoesNotFailTheCall(t *testing.T) {
	tel := telemetry.Setup(context.Background(), telemetry.Options{
		Getenv:       func(k string) string { return map[string]string{"OTEL_TRACES_SAMPLER": "always_on"}[k] },
		SpanExporter: stuckExporter{}, FlushTimeout: 200 * time.Millisecond,
	})
	t.Cleanup(func() { tel.Shutdown(context.Background()) })
	e := startWith(t, nil, tel)
	h := upload(t, e.client, []byte("<p>x</p>"), "text/html")
	start := time.Now()
	out, err := render(e.client, h, nil)
	if err != nil || out == nil {
		t.Fatalf("render failed: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the call took %v", d)
	}
}
