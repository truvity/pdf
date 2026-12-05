package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	collmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func newTest(t *testing.T, e map[string]string) (*Telemetry, *tracetest.InMemoryExporter, *sdkmetric.ManualReader) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	rd := sdkmetric.NewManualReader()
	tel := Setup(context.Background(), Options{
		Getenv: env(e), Version: "9.9.9", SpanExporter: exp, MetricReader: rd,
		FlushTimeout: time.Second,
	})
	t.Cleanup(func() { tel.Shutdown(context.Background()) })
	return tel, exp, rd
}

func attrMap(kvs []attribute.KeyValue) map[string]any {
	m := map[string]any{}
	for _, kv := range kvs {
		m[string(kv.Key)] = kv.Value.AsInterface()
	}
	return m
}

// TestAllowlistDropsEverythingElse: an attribute that is not on the list
// never reaches the exporter, on a span, an event, a link or a metric, and
// the status description (free text) goes too.
func TestAllowlistDropsEverythingElse(t *testing.T) {
	tel, exp, rd := newTest(t, map[string]string{"OTEL_TRACES_SAMPLER": "always_on"})
	ctx := context.Background()
	_, span := tel.Start(ctx, "render",
		attribute.String(KeyMethod, "x/Render"),
		attribute.Int(KeyPages, 3),
		attribute.String("http.url", "https://example.com/?token=SECRET"),
		attribute.String("user.email", "a@b.example"),
	)
	span.AddEvent("e", trace.WithAttributes(attribute.String("exception.message", "SECRET"), attribute.Bool(KeyCacheHit, true)))
	span.SetStatus(codes.Error, "failed for SECRET document")
	span.End()
	tel.Flush(ctx)

	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	s := spans[0]
	got := attrMap(s.Attributes)
	if len(got) != 2 || got[KeyMethod] != "x/Render" || got[KeyPages] != int64(3) {
		t.Errorf("span attributes = %v", got)
	}
	if ev := attrMap(s.Events[0].Attributes); len(ev) != 1 || ev[KeyCacheHit] != true {
		t.Errorf("event attributes = %v", ev)
	}
	if s.Status.Code != codes.Error || s.Status.Description != "" {
		t.Errorf("status = %+v", s.Status)
	}

	// A metric carries bounded keys only, even when the code names more.
	c, _ := tel.mp.Meter("test").Int64Counter("t.count")
	c.Add(ctx, 1, metric.WithAttributes(
		attribute.String(KeyMethod, "x/Render"), attribute.String(KeyCaller, "abcdabcdabcdabcd"),
		attribute.String(KeyRequestID, "r-1"), attribute.String("user.email", "a@b.example")))
	var rm metricdata.ResourceMetrics
	if err := rd.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "t.count" {
				continue
			}
			seen = true
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				if got := attrMap(dp.Attributes.ToSlice()); len(got) != 1 || got[KeyMethod] != "x/Render" {
					t.Errorf("metric attributes = %v", got)
				}
			}
		}
	}
	if !seen {
		t.Error("metric not collected")
	}
}

// TestMetricKeysAreOnTheAllowlist keeps the two lists consistent.
func TestMetricKeysAreOnTheAllowlist(t *testing.T) {
	for _, k := range metricKeys {
		if !Allowed(string(k)) {
			t.Errorf("metric key %q is not allowed", k)
		}
	}
	for _, bad := range []string{"user.email", "http.url", "exception.message", "request.body", "pdf.html"} {
		if Allowed(bad) {
			t.Errorf("%q is allowed", bad)
		}
	}
}

// TestCountersStartAtZero: every method x outcome series exists before the
// first call, and nothing is a gauge.
func TestCountersStartAtZero(t *testing.T) {
	_, _, rd := newTest(t, nil)
	var rm metricdata.ResourceMetrics
	if err := rd.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	byName := map[string]metricdata.Metrics{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			byName[m.Name] = m
		}
	}
	reqs, ok := byName["pdf.requests"]
	if !ok {
		t.Fatal("pdf.requests missing")
	}
	dps := reqs.Data.(metricdata.Sum[int64]).DataPoints
	if want := len(Methods()) * len(Outcomes); len(dps) != want {
		t.Errorf("pdf.requests series = %d, want %d", len(dps), want)
	}
	for _, dp := range dps {
		if dp.Value != 0 {
			t.Errorf("pdf.requests %v = %d", dp.Attributes, dp.Value)
		}
	}
	if len(Methods()) < 8 {
		t.Errorf("methods = %v", Methods())
	}
	starts := byName["pdf.chromium.starts"].Data.(metricdata.Sum[int64]).DataPoints
	if len(starts) != 2 {
		t.Errorf("pdf.chromium.starts series = %d", len(starts))
	}
	if _, ok := byName["pdf.chromium.failures"]; !ok {
		t.Error("pdf.chromium.failures missing")
	}
	if hits := byName["pdf.cache.hits"].Data.(metricdata.Sum[int64]).DataPoints; len(hits) != len(Methods()) {
		t.Errorf("pdf.cache.hits series = %d", len(hits))
	}
	for name, m := range byName {
		if _, isGauge := m.Data.(metricdata.Gauge[int64]); isGauge {
			t.Errorf("%s is a gauge", name)
		}
		if _, isGauge := m.Data.(metricdata.Gauge[float64]); isGauge {
			t.Errorf("%s is a gauge", name)
		}
	}
}

// TestRecordedMetrics checks the figures one call leaves.
func TestRecordedMetrics(t *testing.T) {
	tel, _, rd := newTest(t, nil)
	ctx := context.Background()
	m := Methods()[0]
	tel.Request(ctx, m, OutcomeError, 1500*time.Millisecond)
	tel.Pages(ctx, m, 4)
	tel.CacheHit(ctx, m)
	tel.ChromiumStart(ctx, KindCold)
	tel.ChromiumFailure(ctx)
	var rm metricdata.ResourceMetrics
	if err := rd.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, mt := range sm.Metrics {
			switch d := mt.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					a := attrMap(dp.Attributes.ToSlice())
					switch {
					case mt.Name == "pdf.requests" && a[KeyMethod] == m && a[KeyOutcome] == OutcomeError && dp.Value != 1:
						t.Errorf("error requests = %d", dp.Value)
					case mt.Name == "pdf.requests" && a[KeyOutcome] == OutcomeOK && dp.Value != 0:
						t.Errorf("ok requests = %d", dp.Value)
					case mt.Name == "pdf.cache.hits" && a[KeyMethod] == m && dp.Value != 1:
						t.Errorf("hits = %d", dp.Value)
					case mt.Name == "pdf.chromium.starts" && a[KeyChromiumKind] == KindCold && dp.Value != 1:
						t.Errorf("cold starts = %d", dp.Value)
					case mt.Name == "pdf.chromium.failures" && dp.Value != 1:
						t.Errorf("failures = %d", dp.Value)
					}
				}
			case metricdata.Histogram[float64]:
				if mt.Name == "pdf.render.duration" && (len(d.DataPoints) != 1 || d.DataPoints[0].Sum != 1.5) {
					t.Errorf("duration = %+v", d.DataPoints)
				}
			case metricdata.Histogram[int64]:
				if mt.Name == "pdf.pages" && (len(d.DataPoints) != 1 || d.DataPoints[0].Sum != 4) {
					t.Errorf("pages = %+v", d.DataPoints)
				}
			}
		}
	}
}

func TestResourceAttributes(t *testing.T) {
	tel, exp, _ := newTest(t, map[string]string{
		"OTEL_TRACES_SAMPLER":        "always_on",
		"OTEL_RESOURCE_ATTRIBUTES":   "deployment.environment.name=devel, team=a%20b",
		"AWS_LAMBDA_LOG_STREAM_NAME": "2026/12/05/[$LATEST]abc",
	})
	_, s := tel.Start(context.Background(), "x")
	s.End()
	tel.Flush(context.Background())
	r := attrMap(exp.GetSpans()[0].Resource.Attributes())
	want := map[string]any{
		"service.name": "pdf", "service.version": "9.9.9", "service.instance.id": "2026/12/05/[$LATEST]abc",
		"deployment.environment.name": "devel", "team": "a b",
	}
	for k, v := range want {
		if r[k] != v {
			t.Errorf("resource %s = %v, want %v", k, r[k], v)
		}
	}
	// service.name can be overridden by OTEL_SERVICE_NAME.
	got := resourceAttrs(env(map[string]string{"OTEL_SERVICE_NAME": "pdf-x"}), "1")
	if attrMap(got)["service.name"] != "pdf-x" {
		t.Errorf("OTEL_SERVICE_NAME ignored: %v", got)
	}
	if h := attrMap(resourceAttrs(env(nil), "1"))["service.instance.id"]; h == "" {
		t.Error("no instance id without a Lambda log stream")
	}
}

// TestSamplingIsParentBased: a remote parent's decision wins; a root span is
// sampled at the default ratio unless OTEL_TRACES_SAMPLER says otherwise.
func TestSamplingIsParentBased(t *testing.T) {
	tel, exp, _ := newTest(t, nil)
	mk := func(flags trace.TraceFlags, id byte) context.Context {
		sc := trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: trace.TraceID{1, id}, SpanID: trace.SpanID{2, id}, TraceFlags: flags, Remote: true,
		})
		return trace.ContextWithRemoteSpanContext(context.Background(), sc)
	}
	_, a := tel.Start(mk(trace.FlagsSampled, 1), "sampled-parent")
	a.End()
	_, b := tel.Start(mk(0, 2), "unsampled-parent")
	b.End()
	tel.Flush(context.Background())
	var names []string
	for _, s := range exp.GetSpans() {
		names = append(names, s.Name)
	}
	if len(names) != 1 || names[0] != "sampled-parent" {
		t.Errorf("exported %v", names)
	}

	exp.Reset()
	for i := 0; i < 2000; i++ {
		_, s := tel.Start(context.Background(), "root")
		s.End()
	}
	tel.Flush(context.Background())
	if n := len(exp.GetSpans()); n < 100 || n > 320 {
		t.Errorf("%d of 2000 root spans sampled; the default ratio is %v", n, DefaultSampleRatio)
	}
}

// TestNoExporterWithoutEnv: the endpoint setting is what creates an exporter.
func TestNoExporterWithoutEnv(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"nothing", nil, false},
		{"endpoint", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4318"}, true},
		{"traces only", map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://127.0.0.1:4318/v1/traces"}, true},
		{"disabled", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4318", "OTEL_SDK_DISABLED": "true"}, false},
		{"none", map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4318", "OTEL_TRACES_EXPORTER": "none", "OTEL_METRICS_EXPORTER": "none",
		}, false},
		{"grpc is not built in", map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4317", "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc",
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tel := Setup(context.Background(), Options{Getenv: env(c.env)})
			defer tel.Shutdown(context.Background())
			if tel.Exporting() != c.want {
				t.Errorf("Exporting = %v, want %v", tel.Exporting(), c.want)
			}
		})
	}
	var nilTel *Telemetry
	if nilTel.Exporting() {
		t.Error("a nil Telemetry exports")
	}
	// A nil Telemetry is usable.
	ctx, span := nilTel.Start(context.Background(), "x")
	span.End()
	nilTel.Request(ctx, "m", OutcomeOK, time.Second)
	nilTel.Flush(ctx)
	nilTel.Shutdown(ctx)
}

// TestExportsOverHTTP sends spans and metrics to a fake collector and checks
// what arrives: protobuf bodies on /v1/traces and /v1/metrics, the resource,
// and nothing that is not on the allowlist.
func TestExportsOverHTTP(t *testing.T) {
	var mu sync.Mutex
	bodies := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies[r.URL.Path] = b
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tel := Setup(context.Background(), Options{
		Version: "1.2.3", FlushTimeout: 5 * time.Second,
		Getenv: env(map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": srv.URL, "OTEL_TRACES_SAMPLER": "always_on",
			"OTEL_RESOURCE_ATTRIBUTES": "deployment.environment.name=devel",
		}),
	})
	defer tel.Shutdown(context.Background())
	if !tel.Exporting() {
		t.Fatal("not exporting")
	}
	_, s := tel.Start(context.Background(), "render", attribute.String(KeyMethod, "m"), attribute.String("secret.thing", "SECRET"))
	s.End()
	tel.Request(context.Background(), Methods()[0], OutcomeOK, time.Second)
	tel.Flush(context.Background())

	mu.Lock()
	defer mu.Unlock()
	var tr colltrace.ExportTraceServiceRequest
	if err := proto.Unmarshal(bodies["/v1/traces"], &tr); err != nil || len(tr.ResourceSpans) != 1 {
		t.Fatalf("traces body: %v %d", err, len(tr.ResourceSpans))
	}
	if bytes.Contains(bodies["/v1/traces"], []byte("SECRET")) || bytes.Contains(bodies["/v1/traces"], []byte("secret.thing")) {
		t.Error("a disallowed attribute was exported")
	}
	res := map[string]string{}
	for _, kv := range tr.ResourceSpans[0].Resource.Attributes {
		res[kv.Key] = kv.Value.GetStringValue()
	}
	if res["service.name"] != "pdf" || res["service.version"] != "1.2.3" || res["deployment.environment.name"] != "devel" || res["service.instance.id"] == "" {
		t.Errorf("resource = %v", res)
	}
	var mr collmetrics.ExportMetricsServiceRequest
	if err := proto.Unmarshal(bodies["/v1/metrics"], &mr); err != nil || len(mr.ResourceMetrics) != 1 {
		t.Fatalf("metrics body: %v", err)
	}
	if !bytes.Contains(bodies["/v1/metrics"], []byte("pdf.requests")) {
		t.Error("pdf.requests not exported")
	}
}

// slowExporter never returns until released.
type slowExporter struct{ release chan struct{} }

func (e slowExporter) ExportSpans(ctx context.Context, _ []sdktrace.ReadOnlySpan) error {
	select {
	case <-e.release:
	case <-ctx.Done():
	}
	return errors.New("slow")
}
func (e slowExporter) Shutdown(context.Context) error { return nil }

// TestFlushIsBounded: a stuck exporter delays the call by the flush timeout
// and no more, and Flush returns nothing that could fail the call.
func TestFlushIsBounded(t *testing.T) {
	rel := make(chan struct{})
	defer close(rel)
	tel := Setup(context.Background(), Options{
		Getenv: env(map[string]string{"OTEL_TRACES_SAMPLER": "always_on"}), SpanExporter: slowExporter{rel},
		FlushTimeout: 150 * time.Millisecond,
	})
	_, s := tel.Start(context.Background(), "x")
	s.End()
	start := time.Now()
	tel.Flush(context.Background())
	if d := time.Since(start); d < 100*time.Millisecond || d > 2*time.Second {
		t.Errorf("Flush took %v", d)
	}
	// A negative timeout turns the flush off.
	off := Setup(context.Background(), Options{SpanExporter: slowExporter{rel}, FlushTimeout: -1})
	start = time.Now()
	off.Flush(context.Background())
	if time.Since(start) > 50*time.Millisecond {
		t.Error("Flush ran with a negative timeout")
	}
}

func TestColdStartOnce(t *testing.T) {
	tel, _, _ := newTest(t, nil)
	if !tel.ColdStart() || tel.ColdStart() || tel.ColdStart() {
		t.Error("ColdStart should be true once")
	}
}

func TestLogLine(t *testing.T) {
	var buf bytes.Buffer
	log := NewLogger(&buf, slog.LevelInfo)

	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
	ctx, span := tp.Tracer("t").Start(context.Background(), "s")
	defer span.End()

	log.LogAttrs(ctx, slog.LevelWarn, "call",
		slog.String(KeyMethod, "x/Render"),
		slog.Int64(KeyDurationMS, 12),
		slog.Bool(KeyCacheHit, true),
		slog.String("html", "<h1>SECRET</h1>"),
		slog.String("url", "https://x.example/?X-Amz-Signature=SECRET"),
		slog.Any("err", errors.New("SECRET")),
		slog.Any(KeyErrorCode, errors.New("SECRET")),
		slog.Group("g", slog.String("k", "SECRET")),
	)
	log.Debug("dropped by level")
	log.With(slog.String(KeyCaller, "abcdabcdabcdabcd")).Info("later")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	if strings.Contains(buf.String(), "SECRET") {
		t.Errorf("a disallowed value was written: %s", buf.String())
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("not JSON: %v: %s", err, lines[0])
	}
	for _, k := range []string{"timestamp", "severity_text", "severity_number", "body", "attributes", "trace_id", "span_id"} {
		if _, ok := got[k]; !ok {
			t.Errorf("field %q missing in %s", k, lines[0])
		}
	}
	if got["severity_text"] != "WARN" || got["severity_number"] != float64(13) || got["body"] != "call" {
		t.Errorf("line = %v", got)
	}
	if got["trace_id"] != span.SpanContext().TraceID().String() || got["span_id"] != span.SpanContext().SpanID().String() {
		t.Errorf("trace fields = %v %v", got["trace_id"], got["span_id"])
	}
	if _, err := time.Parse(time.RFC3339Nano, got["timestamp"].(string)); err != nil {
		t.Errorf("timestamp: %v", err)
	}
	at := got["attributes"].(map[string]any)
	if len(at) != 3 || at[KeyMethod] != "x/Render" || at[KeyDurationMS] != float64(12) || at[KeyCacheHit] != true {
		t.Errorf("attributes = %v", at)
	}

	var second map[string]any
	_ = json.Unmarshal([]byte(lines[1]), &second)
	if second["severity_text"] != "INFO" || second["severity_number"] != float64(9) {
		t.Errorf("second = %v", second)
	}
	if _, has := second["trace_id"]; has {
		t.Errorf("trace_id without a span: %v", second)
	}
	if second["attributes"].(map[string]any)[KeyCaller] != "abcdabcdabcdabcd" {
		t.Errorf("With attributes missing: %v", second)
	}
}

func TestSeverityNumbers(t *testing.T) {
	for l, want := range map[slog.Level]int{slog.LevelDebug: 5, slog.LevelInfo: 9, slog.LevelWarn: 13, slog.LevelError: 17} {
		if _, n := severity(l); n != want {
			t.Errorf("%v -> %d, want %d", l, n, want)
		}
	}
}
