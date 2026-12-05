package telemetry

import (
	"context"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// filterExporter applies the allowlist to every span before it is exported:
// the attributes of the span, of its events and of its links. The status
// description is dropped too: it is free text.
type filterExporter struct{ next sdktrace.SpanExporter }

func (e filterExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	stubs := tracetest.SpanStubsFromReadOnlySpans(spans)
	for i := range stubs {
		s := &stubs[i]
		s.Attributes = filterAttrs(s.Attributes)
		for j := range s.Events {
			s.Events[j].Attributes = filterAttrs(s.Events[j].Attributes)
		}
		for j := range s.Links {
			s.Links[j].Attributes = filterAttrs(s.Links[j].Attributes)
		}
		s.Status.Description = ""
	}
	return e.next.ExportSpans(ctx, stubs.Snapshots())
}

func (e filterExporter) Shutdown(ctx context.Context) error { return e.next.Shutdown(ctx) }
