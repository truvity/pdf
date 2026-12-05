package telemetry

import (
	"go.opentelemetry.io/otel/attribute"
)

// The attributes this service puts on its spans, metrics and log lines. A key
// not listed in allowed never leaves the process.
const (
	KeyMethod       = "rpc.method"
	KeyOutcome      = "pdf.outcome"
	KeyChromiumKind = "pdf.chromium.kind"
	KeyErrorCode    = "pdf.error_code"
	KeyCaller       = "pdf.caller"
	KeyPages        = "pdf.page_count"
	KeyBytesIn      = "pdf.bytes.in"
	KeyBytesOut     = "pdf.bytes.out"
	KeyCacheHit     = "pdf.cache_hit"
	KeyColdStart    = "pdf.cold_start"
	KeyDurationMS   = "pdf.duration_ms"
	KeyRequestID    = "request.id"
	KeyBlocked      = "pdf.blocked_requests"
	KeyRendered     = "pdf.rendered"
	KeyServerAddr   = "server.address"
	KeyVersion      = "service.version"
	KeyConnectCode  = "rpc.response.status_code"

	// What otelconnect sets on its server span.
	keySystem    = "rpc.system.name"
	keyErrorType = "error.type"
)

// allowed is the one allowlist. No value that identifies a person, no secret
// and no free text is on it: every value is a number, a boolean, a fixed
// word, a method name or a hash.
var allowed = map[string]bool{
	KeyMethod: true, KeyOutcome: true, KeyChromiumKind: true, KeyErrorCode: true,
	KeyCaller: true, KeyPages: true, KeyBytesIn: true, KeyBytesOut: true,
	KeyCacheHit: true, KeyColdStart: true, KeyDurationMS: true, KeyRequestID: true,
	KeyBlocked: true, KeyRendered: true, KeyServerAddr: true, KeyVersion: true,
	keySystem: true, KeyConnectCode: true, keyErrorType: true,
}

// metricKeys are the allowed keys a metric may carry: a bounded set
// (low cardinality). A caller, a request id and a byte count are not among them.
var metricKeys = []attribute.Key{KeyMethod, KeyOutcome, KeyChromiumKind}

// Allowed reports whether an attribute with this key may leave the process.
func Allowed(key string) bool { return allowed[key] }

// Keys returns the allowlist, for documentation and tests.
func Keys() []string {
	out := make([]string, 0, len(allowed))
	for k := range allowed {
		out = append(out, k)
	}
	return out
}

func filterAttrs(in []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(in))
	for _, kv := range in {
		if allowed[string(kv.Key)] {
			out = append(out, kv)
		}
	}
	return out
}
