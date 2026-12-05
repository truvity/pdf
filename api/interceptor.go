package api

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/truvity/pdf/errs"
	"github.com/truvity/pdf/telemetry"
)

// ErrorCodeHeader carries the service's own error code (InvalidInput,
// UnsupportedType, ...) in the error metadata, because several of them share
// one Connect code.
const ErrorCodeHeader = "Pdf-Error-Code"

// connectCode maps a service error code to the Connect code clients see.
func connectCode(c errs.Code) connect.Code {
	switch c {
	case errs.InvalidInput, errs.UnsupportedType:
		return connect.CodeInvalidArgument
	case errs.TooLarge:
		return connect.CodeResourceExhausted
	case errs.Timeout:
		return connect.CodeDeadlineExceeded
	case errs.NotFound:
		return connect.CodeNotFound
	case errs.Forbidden:
		return connect.CodePermissionDenied
	case errs.ChecksumMismatch:
		return connect.CodeFailedPrecondition
	default:
		return connect.CodeInternal
	}
}

// toConnect converts any error to the public form: typed errors keep their
// message, everything else is a generic Internal.
func toConnect(err error) *connect.Error {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce
	}
	pub := errs.Public(err)
	out := connect.NewError(connectCode(pub.Code), errors.New(pub.Message))
	out.Meta().Set(ErrorCodeHeader, string(pub.Code))
	return out
}

// interceptor times the call, bounds it, writes the one log line, records
// the call's metrics and span attributes, and turns errors into Connect
// errors. It runs inside the OpenTelemetry interceptor, so the server span is
// the one in ctx and sees the Connect error.
func (h *Handler) interceptor() connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			start := time.Now()
			cfg := h.d.Config
			ctx, cancel := context.WithTimeout(ctx, cfg.RenderTimeout+2*cfg.StoreTimeout)
			defer cancel()
			info := &callInfo{}
			ctx = context.WithValue(ctx, infoKey{}, info)
			method := strings.TrimPrefix(req.Spec().Procedure, "/")
			span := trace.SpanFromContext(ctx)
			attrs := []attribute.KeyValue{
				attribute.String(telemetry.KeyRequestID, requestID(ctx)),
				attribute.Bool(telemetry.KeyColdStart, h.d.Telemetry.ColdStart()),
			}
			if caller, err := h.d.Caller(req.Header()); err == nil {
				attrs = append(attrs, attribute.String(telemetry.KeyCaller, caller))
			}

			resp, err := next(ctx, req)

			took := time.Since(start)
			outcome, level := telemetry.OutcomeOK, slog.LevelInfo
			var ce *connect.Error
			if err != nil {
				ce = toConnect(err)
				outcome, level = outcomeOf(ce.Code()), slog.LevelWarn
				if ce.Code() == connect.CodeInternal {
					level = slog.LevelError
				}
				attrs = append(attrs, attribute.String(telemetry.KeyConnectCode, strings.ToUpper(ce.Code().String())))
				if v := ce.Meta().Get(ErrorCodeHeader); v != "" {
					attrs = append(attrs, attribute.String(telemetry.KeyErrorCode, v))
				}
			} else {
				attrs = append(attrs, outputAttrs(ctx, resp.Any(), h.d.Telemetry, method)...)
			}
			attrs = append(attrs,
				attribute.String(telemetry.KeyOutcome, outcome),
				attribute.Bool(telemetry.KeyCacheHit, info.cacheHit.Load()),
				attribute.Int64(telemetry.KeyBytesIn, info.bytesIn.Load()),
			)
			if info.cacheHit.Load() {
				h.d.Telemetry.CacheHit(ctx, method)
			}
			h.d.Telemetry.Request(ctx, method, outcome, took)
			span.SetAttributes(attrs...)

			logAttrs := make([]slog.Attr, 0, len(attrs)+2)
			logAttrs = append(logAttrs,
				slog.String(telemetry.KeyMethod, method),
				slog.Int64(telemetry.KeyDurationMS, took.Milliseconds()),
			)
			for _, a := range attrs {
				logAttrs = append(logAttrs, logAttr(a))
			}
			h.log.LogAttrs(ctx, level, "call", logAttrs...)
			if err != nil {
				return nil, ce
			}
			return resp, nil
		}
	}
}
