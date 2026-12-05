package telemetry

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// NewLogger writes one JSON object per line to w (stderr in the server), with
// the field names of the OpenTelemetry log data model: timestamp,
// severity_text, severity_number, body and attributes, and trace_id and
// span_id when the context of the call carries a span.
//
// The body is the fixed message the code passes. Values go into attributes,
// and only attributes on the allowlist are written; so are only strings,
// numbers, booleans and durations (a value of any other kind, an error or a
// struct, could carry content, and is dropped).
func NewLogger(w io.Writer, level slog.Leveler) *slog.Logger {
	if level == nil {
		level = slog.LevelInfo
	}
	return slog.New(&handler{w: w, mu: &sync.Mutex{}, level: level})
}

type handler struct {
	w     io.Writer
	mu    *sync.Mutex
	level slog.Leveler
	attrs map[string]any
	group string
}

type line struct {
	Timestamp      string         `json:"timestamp"`
	SeverityText   string         `json:"severity_text"`
	SeverityNumber int            `json:"severity_number"`
	Body           string         `json:"body"`
	Attributes     map[string]any `json:"attributes"`
	TraceID        string         `json:"trace_id,omitempty"`
	SpanID         string         `json:"span_id,omitempty"`
}

const maxValue = 256

func (h *handler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.level.Level() }

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	n := *h
	n.attrs = make(map[string]any, len(h.attrs)+len(attrs))
	for k, v := range h.attrs {
		n.attrs[k] = v
	}
	for _, a := range attrs {
		n.add(n.attrs, a)
	}
	return &n
}

func (h *handler) WithGroup(name string) slog.Handler {
	n := *h
	if name != "" {
		n.group += name + "."
	}
	return &n
}

// add stores a under its dotted key when it is allowed and plain.
func (h *handler) add(dst map[string]any, a slog.Attr) {
	v := a.Value.Resolve()
	if v.Kind() == slog.KindGroup {
		sub := *h
		sub.group += a.Key + "."
		for _, g := range v.Group() {
			sub.add(dst, g)
		}
		return
	}
	key := h.group + a.Key
	if !allowed[key] {
		return
	}
	switch v.Kind() {
	case slog.KindString:
		s := v.String()
		if r := []rune(s); len(r) > maxValue {
			s = string(r[:maxValue])
		}
		dst[key] = s
	case slog.KindInt64:
		dst[key] = v.Int64()
	case slog.KindUint64:
		dst[key] = v.Uint64()
	case slog.KindFloat64:
		dst[key] = v.Float64()
	case slog.KindBool:
		dst[key] = v.Bool()
	case slog.KindDuration:
		dst[key] = v.Duration().Milliseconds()
	}
}

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	attrs := make(map[string]any, len(h.attrs)+r.NumAttrs())
	for k, v := range h.attrs {
		attrs[k] = v
	}
	r.Attrs(func(a slog.Attr) bool {
		h.add(attrs, a)
		return true
	})
	ts := r.Time
	if ts.IsZero() {
		ts = time.Now()
	}
	text, num := severity(r.Level)
	l := line{
		Timestamp:      ts.UTC().Format(time.RFC3339Nano),
		SeverityText:   text,
		SeverityNumber: num,
		Body:           r.Message,
		Attributes:     attrs,
	}
	if ctx != nil {
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			l.TraceID, l.SpanID = sc.TraceID().String(), sc.SpanID().String()
		}
	}
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err = h.w.Write(b)
	return err
}

// severity maps slog's levels to the data model's severity text and number.
func severity(l slog.Level) (string, int) {
	switch {
	case l >= slog.LevelError:
		return "ERROR", 17
	case l >= slog.LevelWarn:
		return "WARN", 13
	case l >= slog.LevelInfo:
		return "INFO", 9
	default:
		return "DEBUG", 5
	}
}
