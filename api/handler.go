// Package api serves the PdfService over Connect (HTTP/1.1, unary calls),
// plus GET /healthz and, with the directory store, the object URLs it signs.
//
// It never logs request content. Log lines carry procedure names, codes,
// sizes and durations only: not hashes, keys, URLs or document bytes.
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"connectrpc.com/connect"
	"connectrpc.com/otelconnect"

	"github.com/truvity/pdf/config"
	"github.com/truvity/pdf/engine"
	"github.com/truvity/pdf/gen/truvity/pdf/v1/pdfv1connect"
	"github.com/truvity/pdf/storage"
	"github.com/truvity/pdf/telemetry"
	"github.com/truvity/pdf/toolbox"
)

// Deps are what the handler needs.
type Deps struct {
	Engine engine.Engine
	// Fonts are the fonts FillForm draws values with, loaded on first use.
	Fonts *toolbox.Lazy
	// Thumbs rasterises pages (pdftoppm, cwebp).
	Thumbs toolbox.Thumbnailer
	Store  storage.Store
	Config config.Config
	Logger *slog.Logger
	// Telemetry records traces and metrics; nil records nothing.
	Telemetry *telemetry.Telemetry
	// Version is the renderer version; it is part of every output's key, so
	// a new release never serves bytes an older one produced.
	Version string
	// Caller identifies who is calling (see caller.go). Default: LocalCaller.
	Caller CallerFunc
}

// Handler serves the API.
type Handler struct {
	d   Deps
	log *slog.Logger
	mux *http.ServeMux
	now func() time.Time
}

// New builds the handler.
func New(d Deps) http.Handler {
	h := &Handler{d: d, log: d.Logger, now: time.Now}
	if h.log == nil {
		h.log = slog.New(slog.DiscardHandler)
	}
	if h.d.Fonts == nil {
		h.d.Fonts = &toolbox.Lazy{}
	}
	if h.d.Caller == nil {
		h.d.Caller = LocalCaller
	}
	h.mux = http.NewServeMux()
	// Outermost first: flush after the span has ended, then the span, then
	// our own interceptor, which converts errors the span has to see.
	interceptors := []connect.Interceptor{}
	if d.Telemetry != nil {
		otelc, err := otelconnect.NewInterceptor(
			otelconnect.WithTracerProvider(d.Telemetry.TracerProvider()),
			otelconnect.WithPropagator(d.Telemetry.Propagator()),
			// Callers are authenticated before they reach the service, so a
			// trace context that arrives is the caller's, not a link.
			otelconnect.WithTrustRemote(),
			// The pdf.* metrics are the ones the service publishes.
			otelconnect.WithoutMetrics(),
		)
		if err != nil {
			panic("api: telemetry interceptor: " + err.Error()) // unreachable: the options above cannot fail
		}
		interceptors = append(interceptors, h.flushInterceptor(), otelc)
	}
	interceptors = append(interceptors, h.interceptor())
	path, rpc := pdfv1connect.NewPdfServiceHandler(&service{h: h},
		connect.WithInterceptors(interceptors...),
		connect.WithReadMaxBytes(int(d.Config.MaxRequestBytes())),
	)
	h.mux.Handle(path, rpc)
	h.mux.HandleFunc("/healthz", h.healthz)
	if objs := objectServer(d.Store); objs != nil {
		h.mux.HandleFunc(storage.ObjectPrefix, objs.ServeObject)
	}
	return h
}

type objectHandler interface {
	ServeObject(http.ResponseWriter, *http.Request)
}

// objectServer finds the store that serves its own URLs (the directory
// store), looking through wrappers that expose the store beneath them.
func objectServer(s storage.Store) objectHandler {
	for s != nil {
		if o, ok := s.(objectHandler); ok {
			return o
		}
		u, ok := s.(interface{ Unwrap() storage.Store })
		if !ok {
			return nil
		}
		s = u.Unwrap()
	}
	return nil
}

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

func newRequestID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type ctxKey struct{}

// ServeHTTP assigns the request id, contains panics and dispatches.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get("X-Request-Id")
	if !requestIDPattern.MatchString(id) {
		id = newRequestID()
	}
	w.Header().Set("X-Request-Id", id)
	w.Header().Set("Cache-Control", "no-store")
	r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, id))

	defer func() {
		if rec := recover(); rec != nil {
			h.logPanic(r.Context())
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	}()
	h.mux.ServeHTTP(w, r)
}

// logPanic logs a contained panic: only its kind, because the value can carry
// request content.
func (h *Handler) logPanic(ctx context.Context) {
	h.log.ErrorContext(ctx, "panic", slog.String(telemetry.KeyRequestID, requestID(ctx)), slog.String(telemetry.KeyErrorCode, "Panic"))
}

func requestID(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

// healthz is outside Connect on purpose: the Lambda Web Adapter's readiness
// check is a plain GET and must not start a browser.
func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}
