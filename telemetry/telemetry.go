// Package telemetry is the service's OpenTelemetry: traces, metrics and the
// JSON log line. The rules it follows: configuration only through OTEL_*
// variables, one attribute allowlist, low-cardinality metric attributes,
// counters that start at zero, no gauges, W3C Trace Context only, and a
// bounded flush at the end of a request.
//
// The SDK is configured by the standard OTEL_* settings and nothing else:
// with no OTEL_EXPORTER_OTLP_ENDPOINT (or a per-signal endpoint) no exporter
// exists, and the service still logs. Export is best effort. A failed or slow
// export never fails a request: the one place that waits for it, Flush, has a
// deadline and returns nothing.
//
// Every attribute that leaves the process is on one allowlist (allow.go),
// applied to spans by an exporter wrapper, to metrics by a view and to log
// lines by the log handler. Nothing here records a request's content.
//
// A nil *Telemetry is valid and does nothing, so callers need no checks.
package telemetry

import (
	"context"
	"log/slog"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
)

// Outcomes of a call: only OutcomeError is a failure.
const (
	OutcomeOK       = "ok"
	OutcomeRejected = "rejected"
	OutcomeNotFound = "not_found"
	OutcomeError    = "error"
)

// Outcomes lists every outcome, for zero-initialising the request counter.
var Outcomes = []string{OutcomeOK, OutcomeRejected, OutcomeNotFound, OutcomeError}

// Chromium start kinds: a launch of the browser, or a render that reused it.
const (
	KindCold = "cold"
	KindWarm = "warm"
)

// DefaultFlushTimeout bounds the wait for an export at the end of a request.
const DefaultFlushTimeout = 2 * time.Second

// DefaultSampleRatio is the share of the traces this service starts that are
// sampled, unless OTEL_TRACES_SAMPLER says otherwise. A call that
// arrives with a sampling decision follows it.
const DefaultSampleRatio = 0.1

const scope = "github.com/truvity/pdf"

// Options configure Setup.
type Options struct {
	// Getenv reads the environment (default os.Getenv).
	Getenv func(string) string
	// Version is service.version.
	Version string
	// FlushTimeout bounds Flush; zero is DefaultFlushTimeout, negative turns
	// the per-request flush off.
	FlushTimeout time.Duration
	// Logger receives the SDK's own errors, as a fixed message with no error
	// text (an export error can carry a URL). Default: discard.
	Logger *slog.Logger

	// SpanExporter and MetricReader replace the OTLP ones, for tests. They sit
	// behind the same allowlist.
	SpanExporter sdktrace.SpanExporter
	MetricReader sdkmetric.Reader
}

// Telemetry holds the providers and instruments.
type Telemetry struct {
	tp        *sdktrace.TracerProvider
	mp        *sdkmetric.MeterProvider
	tracer    trace.Tracer
	exporting bool
	flush     time.Duration
	cold      atomic.Bool

	requests  metric.Int64Counter
	duration  metric.Float64Histogram
	pages     metric.Int64Histogram
	cacheHits metric.Int64Counter
	starts    metric.Int64Counter
	failures  metric.Int64Counter
}

// Methods returns the full names ("truvity.pdf.v1.PdfService/Render") of the
// service's methods, as the rpc.method attribute carries them.
func Methods() []string {
	svc := pdfv1.File_truvity_pdf_v1_pdf_proto.Services().ByName("PdfService")
	ms := svc.Methods()
	out := make([]string, 0, ms.Len())
	for i := 0; i < ms.Len(); i++ {
		out = append(out, string(svc.FullName())+"/"+string(ms.Get(i).Name()))
	}
	return out
}

// Setup builds the providers from the environment. It never fails the
// service: a setting it cannot honour is logged and leaves that signal
// without an exporter.
func Setup(ctx context.Context, o Options) *Telemetry {
	getenv := o.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	t := &Telemetry{flush: o.FlushTimeout}
	if t.flush == 0 {
		t.flush = DefaultFlushTimeout
	}
	disabled := strings.EqualFold(getenv("OTEL_SDK_DISABLED"), "true")

	res, _ := resource.New(ctx,
		resource.WithTelemetrySDK(),
		resource.WithAttributes(resourceAttrs(getenv, o.Version)...),
	)
	if res == nil {
		res = resource.Empty()
	}

	var spanExp sdktrace.SpanExporter
	var reader sdkmetric.Reader
	if !disabled {
		spanExp, reader = o.SpanExporter, o.MetricReader
		if spanExp == nil {
			spanExp = traceExporter(ctx, getenv, log)
		}
		if reader == nil {
			reader = metricReader(ctx, getenv, log)
		}
	}
	t.exporting = spanExp != nil || reader != nil

	topts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res)}
	if getenv("OTEL_TRACES_SAMPLER") == "" {
		topts = append(topts, sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(DefaultSampleRatio))))
	}
	if spanExp != nil {
		topts = append(topts, sdktrace.WithBatcher(filterExporter{next: spanExp}))
	}
	t.tp = sdktrace.NewTracerProvider(topts...)
	t.tracer = t.tp.Tracer(scope)

	mopts := []sdkmetric.Option{
		sdkmetric.WithResource(res),
		sdkmetric.WithView(sdkmetric.NewView(
			sdkmetric.Instrument{Name: "*"},
			sdkmetric.Stream{AttributeFilter: attribute.NewAllowKeysFilter(metricKeys...)},
		)),
	}
	if reader != nil {
		mopts = append(mopts, sdkmetric.WithReader(reader))
	}
	t.mp = sdkmetric.NewMeterProvider(mopts...)
	t.instruments(ctx)

	var last atomic.Int64
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {
		// The error's text can carry a URL: log that it happened, at most
		// once in 30 seconds.
		now := time.Now().UnixNano()
		if prev := last.Load(); now-prev > int64(30*time.Second) && last.CompareAndSwap(prev, now) {
			log.Warn("telemetry export failed")
		}
	}))
	return t
}

// resourceAttrs are service.name, service.version and service.instance.id, then
// whatever OTEL_RESOURCE_ATTRIBUTES (where the deployment sets
// deployment.environment.name and the scope labels) and OTEL_SERVICE_NAME say.
func resourceAttrs(getenv func(string) string, version string) []attribute.KeyValue {
	set := map[string]string{
		"service.name":        "pdf",
		"service.version":     version,
		"service.instance.id": instanceID(getenv),
	}
	for _, kv := range strings.Split(getenv("OTEL_RESOURCE_ATTRIBUTES"), ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" {
			continue
		}
		if u, err := url.PathUnescape(strings.TrimSpace(v)); err == nil {
			v = u
		}
		set[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	if n := getenv("OTEL_SERVICE_NAME"); n != "" {
		set["service.name"] = n
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]attribute.KeyValue, 0, len(keys))
	for _, k := range keys {
		out = append(out, attribute.String(k, set[k]))
	}
	return out
}

// instanceID is the Lambda log stream (one per execution environment), else
// the host name.
func instanceID(getenv func(string) string) string {
	if s := getenv("AWS_LAMBDA_LOG_STREAM_NAME"); s != "" {
		return s
	}
	h, _ := os.Hostname()
	return h
}

func endpoint(getenv func(string) string, signal string) (string, bool) {
	if v := getenv("OTEL_EXPORTER_OTLP_" + strings.ToUpper(signal) + "_ENDPOINT"); v != "" {
		return v, true
	}
	if v := getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); v != "" {
		return strings.TrimRight(v, "/") + "/v1/" + signal, true
	}
	return "", false
}

// wanted reports whether a signal has an endpoint and a protocol this build
// speaks (OTLP over HTTP with protobuf bodies).
func wanted(getenv func(string) string, signal, exporterVar string, log *slog.Logger) (string, bool) {
	target, ok := endpoint(getenv, signal)
	if !ok || strings.EqualFold(getenv(exporterVar), "none") {
		return "", false
	}
	proto := getenv("OTEL_EXPORTER_OTLP_" + strings.ToUpper(signal) + "_PROTOCOL")
	if proto == "" {
		proto = getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	}
	if proto != "" && proto != "http/protobuf" {
		log.Warn("telemetry protocol not supported: only http/protobuf is built in", slog.String(KeyErrorCode, "UnsupportedProtocol"))
		return "", false
	}
	return target, true
}

func traceExporter(ctx context.Context, getenv func(string) string, log *slog.Logger) sdktrace.SpanExporter {
	target, ok := wanted(getenv, "traces", "OTEL_TRACES_EXPORTER", log)
	if !ok {
		return nil
	}
	e, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(target))
	if err != nil {
		log.Warn("telemetry traces exporter not started")
		return nil
	}
	return e
}

func metricReader(ctx context.Context, getenv func(string) string, log *slog.Logger) sdkmetric.Reader {
	target, ok := wanted(getenv, "metrics", "OTEL_METRICS_EXPORTER", log)
	if !ok {
		return nil
	}
	e, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(target))
	if err != nil {
		log.Warn("telemetry metrics exporter not started")
		return nil
	}
	return sdkmetric.NewPeriodicReader(e)
}

// instruments creates the metrics and starts every counter an alert reads at
// zero, before its first event, so a rate or an alert on it sees the first one. There
// are no gauges.
func (t *Telemetry) instruments(ctx context.Context) {
	m := t.mp.Meter(scope)
	t.requests, _ = m.Int64Counter("pdf.requests", metric.WithUnit("{request}"),
		metric.WithDescription("Calls by method and outcome (ok, rejected, not_found, error)."))
	t.duration, _ = m.Float64Histogram("pdf.render.duration", metric.WithUnit("s"),
		metric.WithDescription("Time to serve a call, by method."),
		metric.WithExplicitBucketBoundaries(0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60, 120))
	t.pages, _ = m.Int64Histogram("pdf.pages", metric.WithUnit("{page}"),
		metric.WithDescription("Pages of the documents produced."),
		metric.WithExplicitBucketBoundaries(1, 2, 3, 5, 10, 20, 50, 100, 200, 500))
	t.cacheHits, _ = m.Int64Counter("pdf.cache.hits", metric.WithUnit("{hit}"),
		metric.WithDescription("Calls answered from an output that already existed, by method."))
	t.starts, _ = m.Int64Counter("pdf.chromium.starts", metric.WithUnit("{start}"),
		metric.WithDescription("Renders that launched the browser (cold) or reused it (warm)."))
	t.failures, _ = m.Int64Counter("pdf.chromium.failures", metric.WithUnit("{failure}"),
		metric.WithDescription("Browser launches that failed."))

	for _, method := range Methods() {
		mk := attribute.String(KeyMethod, method)
		for _, o := range Outcomes {
			t.requests.Add(ctx, 0, metric.WithAttributes(mk, attribute.String(KeyOutcome, o)))
		}
		t.cacheHits.Add(ctx, 0, metric.WithAttributes(mk))
	}
	for _, k := range []string{KindCold, KindWarm} {
		t.starts.Add(ctx, 0, metric.WithAttributes(attribute.String(KeyChromiumKind, k)))
	}
	t.failures.Add(ctx, 0)
}

// Exporting reports whether anything is exported.
func (t *Telemetry) Exporting() bool { return t != nil && t.exporting }

// TracerProvider is the provider for instrumentation libraries (otelconnect).
func (t *Telemetry) TracerProvider() trace.TracerProvider {
	if t == nil {
		return otel.GetTracerProvider()
	}
	return t.tp
}

// Propagator is W3C Trace Context and nothing else.
func (t *Telemetry) Propagator() propagation.TextMapPropagator { return propagation.TraceContext{} }

// Start begins a child span of the one in ctx.
func (t *Telemetry) Start(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	if t == nil {
		return ctx, noop.Span{}
	}
	return t.tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}

// ColdStart is true for the first call after the process started, once.
func (t *Telemetry) ColdStart() bool { return t != nil && t.cold.CompareAndSwap(false, true) }

// Request counts a finished call and records how long it took.
func (t *Telemetry) Request(ctx context.Context, method, outcome string, d time.Duration) {
	if t == nil {
		return
	}
	t.requests.Add(ctx, 1, metric.WithAttributes(attribute.String(KeyMethod, method), attribute.String(KeyOutcome, outcome)))
	t.duration.Record(ctx, d.Seconds(), metric.WithAttributes(attribute.String(KeyMethod, method)))
}

// Pages records the page count of a produced document.
func (t *Telemetry) Pages(ctx context.Context, method string, n int) {
	if t == nil || n <= 0 {
		return
	}
	t.pages.Record(ctx, int64(n), metric.WithAttributes(attribute.String(KeyMethod, method)))
}

// CacheHit counts a call answered from an existing output.
func (t *Telemetry) CacheHit(ctx context.Context, method string) {
	if t == nil {
		return
	}
	t.cacheHits.Add(ctx, 1, metric.WithAttributes(attribute.String(KeyMethod, method)))
}

// ChromiumStart counts a render's use of the browser, cold or warm.
func (t *Telemetry) ChromiumStart(ctx context.Context, kind string) {
	if t == nil {
		return
	}
	t.starts.Add(ctx, 1, metric.WithAttributes(attribute.String(KeyChromiumKind, kind)))
}

// ChromiumFailure counts a browser launch that failed.
func (t *Telemetry) ChromiumFailure(ctx context.Context) {
	if t == nil {
		return
	}
	t.failures.Add(ctx, 1)
}

// Flush exports what is waiting, and waits for it no longer than the flush
// timeout. It returns nothing: whatever happens, the request goes on. On a
// serverless runtime it is called before the response, because the runtime
// may freeze the process as soon as the response is sent.
func (t *Telemetry) Flush(ctx context.Context) {
	if t == nil || !t.exporting || t.flush < 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t.flush)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = t.tp.ForceFlush(ctx) }()
	go func() { defer wg.Done(); _ = t.mp.ForceFlush(ctx) }()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// Shutdown flushes and stops the providers.
func (t *Telemetry) Shutdown(ctx context.Context) {
	if t == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultFlushTimeout)
	defer cancel()
	_ = t.tp.Shutdown(ctx)
	_ = t.mp.Shutdown(ctx)
}

func attrInt(key string, n int) attribute.KeyValue { return attribute.Int(key, n) }
