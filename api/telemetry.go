package api

import (
	"context"
	"log/slog"
	"sync/atomic"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
	"github.com/truvity/pdf/telemetry"
)

// callInfo is what the handlers learn about a call that its telemetry reports:
// whether an existing output answered it, and how many input bytes it read.
type callInfo struct {
	cacheHit atomic.Bool
	bytesIn  atomic.Int64
}

type infoKey struct{}

func infoOf(ctx context.Context) *callInfo {
	i, _ := ctx.Value(infoKey{}).(*callInfo)
	if i == nil {
		return &callInfo{} // outside a call (tests of helpers): discarded
	}
	return i
}

func markCacheHit(ctx context.Context)      { infoOf(ctx).cacheHit.Store(true) }
func addBytesIn(ctx context.Context, n int) { infoOf(ctx).bytesIn.Add(int64(n)) }

// outcomeOf maps a Connect code to the outcome label: only an error
// on the service's side is a failure; a client's mistake, a thing not found and
// a call the client gave up are ordinary.
func outcomeOf(c connect.Code) string {
	switch c {
	case connect.CodeNotFound:
		return telemetry.OutcomeNotFound
	case connect.CodeInvalidArgument, connect.CodeResourceExhausted, connect.CodeFailedPrecondition,
		connect.CodePermissionDenied, connect.CodeUnauthenticated, connect.CodeCanceled, connect.CodeAlreadyExists,
		connect.CodeOutOfRange:
		return telemetry.OutcomeRejected
	default:
		return telemetry.OutcomeError
	}
}

// outputAttrs reads the figures a response reports (pages, bytes) and records
// the page count.
func outputAttrs(ctx context.Context, msg any, t *telemetry.Telemetry, method string) []attribute.KeyValue {
	var attrs []attribute.KeyValue
	var pages int32
	if o, ok := msg.(interface{ GetOutput() *pdfv1.Output }); ok && o.GetOutput() != nil {
		out := o.GetOutput()
		pages = out.PageCount
		attrs = append(attrs,
			attribute.Int64(telemetry.KeyBytesOut, out.Size),
			attribute.Bool(telemetry.KeyRendered, out.Stats != nil),
		)
		if out.Stats != nil {
			attrs = append(attrs, attribute.Int(telemetry.KeyBlocked, int(out.Stats.BlockedRequests)))
		}
	} else {
		if p, ok := msg.(interface{ GetPageCount() int32 }); ok {
			pages = p.GetPageCount()
		}
		if s, ok := msg.(interface{ GetSize() int64 }); ok {
			attrs = append(attrs, attribute.Int64(telemetry.KeyBytesOut, s.GetSize()))
		}
	}
	if pages > 0 {
		attrs = append(attrs, attribute.Int(telemetry.KeyPages, int(pages)))
		t.Pages(ctx, method, int(pages))
	}
	return attrs
}

// logAttr converts a telemetry attribute to a log attribute.
func logAttr(a attribute.KeyValue) slog.Attr {
	k := string(a.Key)
	switch a.Value.Type() {
	case attribute.BOOL:
		return slog.Bool(k, a.Value.AsBool())
	case attribute.INT64:
		return slog.Int64(k, a.Value.AsInt64())
	case attribute.STRING:
		return slog.String(k, a.Value.AsString())
	default:
		return slog.Any(k, a.Value.AsInterface())
	}
}

// flushInterceptor is the outermost: after the call, and after the server span
// has ended, it exports what is waiting, for at most the flush timeout, and
// ignores the result. It must run before the response is written, because on
// Lambda the sandbox may freeze as soon as the response is sent.
func (h *Handler) flushInterceptor() connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			resp, err := next(ctx, req)
			h.d.Telemetry.Flush(ctx)
			return resp, err
		}
	}
}

// span starts a child span for a step of a call and returns the function that
// ends it.
func (h *Handler) span(ctx context.Context, name string) (context.Context, trace.Span) {
	return h.d.Telemetry.Start(ctx, name)
}
