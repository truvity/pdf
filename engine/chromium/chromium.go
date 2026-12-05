// Package chromium implements engine.Engine with a headless Chromium driven
// over the DevTools protocol (chromedp).
//
// The page is loaded from a virtual origin whose requests are all intercepted
// by the Fetch domain: files of the bundle are fulfilled from memory, data:
// URLs pass, everything else is failed and counted (engine.Decide). As a
// second layer the browser is started with a proxy that points nowhere and
// with name resolution switched off, so a request that escaped interception
// (a popup target, say) still cannot leave the process's host.
package chromium

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/truvity/pdf/bundle"
	"github.com/truvity/pdf/engine"
	"github.com/truvity/pdf/errs"
	"github.com/truvity/pdf/telemetry"
	"github.com/truvity/pdf/toolbox"
)

// Defaults for Caps left at zero.
const (
	DefaultMaxPages    = 200
	DefaultTimeout     = 25 * time.Second
	DefaultMaxPDFBytes = 100 << 20
	startTimeout       = 30 * time.Second
)

// Prepared is what a Prepare hook returns.
type Prepared struct {
	// Path of the Chromium executable.
	Path string
	// Env entries (KEY=VALUE) for the browser process, e.g. LD_LIBRARY_PATH.
	Env []string
	// Flags appended to the browser command line.
	Flags []string
}

// Config configures the engine.
type Config struct {
	// Path of the Chromium executable. Empty: $CHROMIUM_PATH, then the first
	// of chromium, chromium-browser, google-chrome on PATH.
	Path string
	// Prepare runs once, before the first launch, and may supply the path,
	// environment and flags (the Lambda pack extractor does).
	Prepare func(ctx context.Context) (Prepared, error)
	// NoSandbox starts Chromium with --no-sandbox. Needed in containers and
	// on Lambda; the offline policy and the absence of a network are what
	// isolate the page there.
	NoSandbox bool
	// ExtraFlags are added to the browser command line (name or name=value).
	ExtraFlags []string
	// SharedBrowserContext reuses the default browser context for every
	// render instead of creating a fresh one (a few runtimes cannot create
	// contexts; isolation between renders is then only per tab).
	SharedBrowserContext bool
	// MaxConcurrent bounds parallel renders (default 2).
	MaxConcurrent int
	Caps          engine.Caps
	Logger        *slog.Logger
	// Telemetry records the launches (nil records nothing).
	Telemetry *telemetry.Telemetry
}

// Engine is a Chromium-backed engine.Engine.
type Engine struct {
	cfg  Config
	log  *slog.Logger
	sem  chan struct{}
	mu   sync.Mutex
	prep *Prepared
	// browser state, guarded by mu
	alloc   context.CancelFunc
	browser context.Context
	closed  bool
}

var _ engine.Engine = (*Engine)(nil)

// New builds an engine. The browser starts lazily on the first render.
func New(cfg Config) *Engine {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 2
	}
	if cfg.Caps.MaxPages <= 0 {
		cfg.Caps.MaxPages = DefaultMaxPages
	}
	if cfg.Caps.Timeout <= 0 {
		cfg.Caps.Timeout = DefaultTimeout
	}
	if cfg.Caps.MaxPDFBytes <= 0 {
		cfg.Caps.MaxPDFBytes = DefaultMaxPDFBytes
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Engine{cfg: cfg, log: log, sem: make(chan struct{}, cfg.MaxConcurrent)}
}

// Close stops the browser.
func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	e.stopLocked()
	return nil
}

func (e *Engine) stopLocked() {
	if e.alloc != nil {
		e.alloc()
		e.alloc, e.browser = nil, nil
	}
}

// Flags that make the browser offline, deterministic and quiet.
func (e *Engine) flags(p Prepared) []chromedp.ExecAllocatorOption {
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts,
		chromedp.ExecPath(p.Path),
		// A proxy that nothing listens on, and no bypass for loopback: a
		// request that is not intercepted dies at connect.
		chromedp.Flag("proxy-server", "http://127.0.0.1:9"),
		chromedp.Flag("proxy-bypass-list", "<-loopback>"),
		chromedp.Flag("host-resolver-rules", "MAP * ~NOTFOUND"),
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-component-update", true),
		chromedp.Flag("disable-sync", true),
		chromedp.Flag("disable-extensions", true),
		chromedp.Flag("disable-crash-reporter", true),
		chromedp.Flag("disable-dev-shm-usage", true),
		chromedp.Flag("no-pings", true),
		chromedp.Flag("disable-features", "Translate,MediaRouter,OptimizationHints,InterestFeedContentSuggestions"),
		// Stable text metrics and colours across hosts, for reproducible output.
		chromedp.Flag("font-render-hinting", "none"),
		chromedp.Flag("force-color-profile", "srgb"),
	)
	if e.cfg.NoSandbox {
		opts = append(opts, chromedp.NoSandbox)
	}
	for _, f := range append(append([]string{}, p.Flags...), e.cfg.ExtraFlags...) {
		name, val, hasVal := strings.Cut(strings.TrimPrefix(f, "--"), "=")
		if hasVal {
			opts = append(opts, chromedp.Flag(name, val))
		} else {
			opts = append(opts, chromedp.Flag(name, true))
		}
	}
	if len(p.Env) > 0 {
		opts = append(opts, chromedp.Env(p.Env...))
	}
	return opts
}

func (e *Engine) resolvePath() (string, error) {
	if e.cfg.Path != "" {
		return e.cfg.Path, nil
	}
	if p := os.Getenv("CHROMIUM_PATH"); p != "" {
		return p, nil
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("no Chromium found: set CHROMIUM_PATH")
}

// browserCtx returns a live browser context, starting Chromium if needed.
func (e *Engine) browserCtx(ctx context.Context) (context.Context, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errs.New(errs.Internal, "the engine is closed")
	}
	tel := e.cfg.Telemetry
	if e.browser != nil && e.browser.Err() == nil {
		_, span := tel.Start(ctx, "chromium.launch", attribute.String(telemetry.KeyChromiumKind, telemetry.KindWarm))
		span.End()
		tel.ChromiumStart(ctx, telemetry.KindWarm)
		return e.browser, nil
	}
	e.stopLocked()

	lctx, span := tel.Start(ctx, "chromium.launch", attribute.String(telemetry.KeyChromiumKind, telemetry.KindCold))
	defer span.End()
	bctx, err := e.launchLocked(lctx)
	if err != nil {
		span.SetStatus(codes.Error, "")
		// A render that ran out of time or was cancelled while the browser
		// started is not a browser that failed to start.
		if lctx.Err() == nil {
			tel.ChromiumFailure(ctx)
		}
		return nil, err
	}
	tel.ChromiumStart(ctx, telemetry.KindCold)
	return bctx, nil
}

// launchLocked starts the browser; e.mu is held.
func (e *Engine) launchLocked(ctx context.Context) (context.Context, error) {
	if e.prep == nil {
		p := Prepared{}
		if e.cfg.Prepare != nil {
			var err error
			if p, err = e.cfg.Prepare(ctx); err != nil {
				e.log.ErrorContext(ctx, "chromium prepare failed", slog.String(telemetry.KeyErrorCode, "Internal"))
				return nil, errs.Wrap(errs.Internal, err, "chromium is not available")
			}
		}
		if p.Path == "" {
			path, err := e.resolvePath()
			if err != nil {
				e.log.ErrorContext(ctx, "chromium not found")
				return nil, errs.Wrap(errs.Internal, err, "chromium is not available")
			}
			p.Path = path
		}
		e.prep = &p
	}

	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), e.flags(*e.prep)...)
	bctx, cancelBrowser := chromedp.NewContext(allocCtx)
	cancel := func() { cancelBrowser(); cancelAlloc() }

	started := make(chan error, 1)
	go func() { started <- chromedp.Do(bctx) }()
	select {
	case err := <-started:
		if err != nil {
			cancel()
			e.log.ErrorContext(ctx, "chromium failed to start")
			return nil, errs.Wrap(errs.Internal, err, "chromium failed to start")
		}
	case <-time.After(startTimeout):
		cancel()
		return nil, errs.New(errs.Internal, "chromium did not start in time")
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	}
	e.alloc, e.browser = cancel, bctx
	return bctx, nil
}

// resetBrowser discards the browser after a failure that may have left it
// wedged (a render that timed out, a crash).
func (e *Engine) resetBrowser(bctx context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.browser == bctx {
		e.stopLocked()
	}
}

// Render implements engine.Engine.
func (e *Engine) Render(ctx context.Context, req engine.Request) (*engine.Result, error) {
	if req.Bundle == nil {
		return nil, errs.Invalid("no bundle")
	}
	opt, err := req.Options.Resolve(e.cfg.Caps.Timeout)
	if err != nil {
		return nil, err
	}
	timeout := e.cfg.Caps.Timeout
	if opt.Timeout > 0 {
		timeout = opt.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	select {
	case e.sem <- struct{}{}:
		defer func() { <-e.sem }()
	case <-ctx.Done():
		return nil, e.ctxError(ctx, timeout)
	}

	bctx, err := e.browserCtx(ctx)
	if err != nil {
		return nil, err
	}
	res, err := e.render(ctx, bctx, req.Bundle, opt)
	if err != nil {
		if ctx.Err() != nil {
			// A render that ran out of time may have left the browser
			// busy; start fresh next time.
			e.resetBrowser(bctx)
			return nil, e.ctxError(ctx, timeout)
		}
		var te *errs.Error
		if errors.As(err, &te) {
			return nil, err
		}
		if bctx.Err() != nil {
			e.resetBrowser(bctx)
		}
		e.log.ErrorContext(ctx, "render failed", slog.String(telemetry.KeyErrorCode, "Internal"))
		return nil, errs.Wrap(errs.Internal, err, "the renderer failed")
	}
	return res, nil
}

func (e *Engine) ctxError(ctx context.Context, timeout time.Duration) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errs.New(errs.Timeout, "the render did not finish within %s", timeout.Round(time.Millisecond))
	}
	return errs.Wrap(errs.Internal, ctx.Err(), "the render was cancelled")
}

// interceptor answers every request the page makes.
type interceptor struct {
	bundle  *bundle.Bundle
	mu      sync.Mutex
	blocked *engine.BlockedRecorder
	missing int
}

func (ic *interceptor) handle(ctx context.Context, ev *fetch.EventRequestPaused) {
	d := engine.Decide(ev.Request.Method, ev.Request.URL)
	var err error
	switch d.Action {
	case engine.Serve:
		f, ok := ic.bundle.Lookup(d.Path)
		if !ok {
			// Browsers ask for /favicon.ico on their own; a bundle that
			// has none is not a broken bundle.
			if d.Path != "/favicon.ico" {
				ic.mu.Lock()
				ic.missing++
				ic.mu.Unlock()
			}
			body := []byte("not found")
			_, err = chromedp.Call(ctx, fetch.FulfillRequest, fetch.FulfillRequestParams{
				RequestID: ev.RequestID, ResponseCode: 404, Body: body,
				ResponseHeaders: headers("text/plain; charset=utf-8", len(body)),
			})
			break
		}
		_, err = chromedp.Call(ctx, fetch.FulfillRequest, fetch.FulfillRequestParams{
			RequestID: ev.RequestID, ResponseCode: 200, Body: f.Data,
			ResponseHeaders: headers(f.ContentType, len(f.Data)),
		})
	case engine.Pass:
		_, err = chromedp.Call(ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: ev.RequestID})
	default:
		ic.mu.Lock()
		ic.blocked.Add(d.Host)
		ic.mu.Unlock()
		_, err = chromedp.Call(ctx, fetch.FailRequest, fetch.FailRequestParams{
			RequestID: ev.RequestID, ErrorReason: network.ErrorReasonBlockedByClient,
		})
	}
	_ = err // the tab may already be gone; the render's own error path reports it
}

func headers(contentType string, n int) []*fetch.HeaderEntry {
	return []*fetch.HeaderEntry{
		{Name: "Content-Type", Value: contentType},
		{Name: "Content-Length", Value: strconv.Itoa(n)},
		{Name: "Cache-Control", Value: "no-store"},
		{Name: "Access-Control-Allow-Origin", Value: "*"},
		{Name: "X-Content-Type-Options", Value: "nosniff"},
	}
}

func (e *Engine) render(ctx, bctx context.Context, b *bundle.Bundle, o engine.Resolved) (*engine.Result, error) {
	var copts []chromedp.ContextOption
	if !e.cfg.SharedBrowserContext {
		copts = append(copts, chromedp.WithNewBrowserContext())
	}
	tabCtx, cancelTab := chromedp.NewContext(bctx, copts...)
	defer cancelTab()
	// The request's deadline closes the tab, which unblocks any call below.
	stop := context.AfterFunc(ctx, cancelTab)
	defer stop()

	// Open the tab first: the listener below needs it.
	if err := chromedp.Do(tabCtx); err != nil {
		return nil, err
	}
	ic := &interceptor{bundle: b, blocked: engine.NewBlockedRecorder(10)}
	// The listener runs on the goroutine that reads the browser's messages
	// and must not call into the browser itself: hand each event off.
	err := chromedp.Listen(tabCtx, func(ev any) {
		switch ev := ev.(type) {
		case *fetch.EventRequestPaused:
			go ic.handle(tabCtx, ev)
		case *page.EventJavascriptDialogOpening:
			// alert/confirm/prompt would block the page forever.
			go func() {
				_, _ = chromedp.Call(tabCtx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: false})
			}()
		}
	})
	if err != nil {
		return nil, err
	}

	entry := url.URL{Scheme: "https", Host: engine.VirtualHost, Path: "/" + b.Entry()}
	err = chromedp.Do(tabCtx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			if _, err := chromedp.Call(ctx, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Media: o.Media}); err != nil {
				return err
			}
			_, err := chromedp.Call(ctx, fetch.Enable, fetch.EnableParams{
				Patterns: []*fetch.RequestPattern{{URLPattern: "*"}},
			})
			return err
		}),
		chromedp.Navigate(entry.String()),
	)
	if err != nil {
		return nil, err
	}
	// Fonts load lazily; printing before they are ready prints fallbacks.
	if _, err := chromedp.Run(tabCtx, chromedp.Evaluate[bool](`document.fonts.ready.then(() => true)`, chromedp.EvalAwaitPromise)); err != nil {
		return nil, err
	}
	if err := waitReady(tabCtx, o); err != nil {
		return nil, err
	}
	res, err := chromedp.Call(tabCtx, page.PrintToPDF, page.PrintToPDFParams{
		Landscape:           new(o.Landscape),
		DisplayHeaderFooter: new(o.DisplayHeaderFooter),
		PrintBackground:     new(o.PrintBackground),
		Scale:               o.Scale,
		PaperWidth:          o.WidthIn,
		PaperHeight:         o.HeightIn,
		MarginTop:           new(o.MarginTop),
		MarginRight:         new(o.MarginRight),
		MarginBottom:        new(o.MarginBottom),
		MarginLeft:          new(o.MarginLeft),
		PreferCSSPageSize:   new(o.PreferCSSPageSize),
		GenerateTaggedPDF:   new(true),
		HeaderTemplate:      o.HeaderTemplate,
		FooterTemplate:      o.FooterTemplate,
		// One page past the cap: enough to know the cap is exceeded
		// without printing a document of unbounded length.
		PageRanges: "1-" + strconv.Itoa(e.cfg.Caps.MaxPages+1),
	})
	if err != nil {
		return nil, err
	}
	pdf := res.Data

	if int64(len(pdf)) > e.cfg.Caps.MaxPDFBytes {
		return nil, errs.TooBig("the rendered PDF exceeds the %d byte limit", e.cfg.Caps.MaxPDFBytes)
	}
	pages, err := toolbox.PageCount(ctx, pdf)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err, "the renderer produced an unreadable PDF")
	}
	if pages > e.cfg.Caps.MaxPages {
		return nil, errs.TooBig("the document has more than %d pages", e.cfg.Caps.MaxPages)
	}
	ic.mu.Lock()
	defer ic.mu.Unlock()
	return &engine.Result{
		PDF: pdf, Pages: pages, Blocked: ic.blocked.Count, BlockedHosts: ic.blocked.Hosts, Missing: ic.missing,
	}, nil
}

// waitReady blocks until the page's ready signal fires, if one was asked for.
func waitReady(ctx context.Context, o engine.Resolved) error {
	if !o.ReadyFlag && o.ReadySelector == "" {
		return nil
	}
	var conds []string
	if o.ReadyFlag {
		conds = append(conds, "window.__pdfReady === true")
	}
	if o.ReadySelector != "" {
		sel, _ := json.Marshal(o.ReadySelector)
		conds = append(conds, "document.querySelector("+string(sel)+") !== null")
	}
	expr := strings.Join(conds, " && ")

	rctx, cancel := context.WithTimeout(ctx, o.ReadyTimeout)
	defer cancel()
	for {
		ok, err := chromedp.Run(rctx, chromedp.Evaluate[bool](expr))
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if rctx.Err() != nil {
				return readyTimeout(o)
			}
			var ex *chromedp.ExceptionError
			if errors.As(err, &ex) && strings.Contains(ex.Error(), "not a valid selector") {
				return errs.Invalid("ready.selector is not a valid CSS selector")
			}
			return err
		}
		if ok {
			return nil
		}
		select {
		case <-rctx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return readyTimeout(o)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func readyTimeout(o engine.Resolved) error {
	return errs.New(errs.Timeout, "the page did not signal ready within %s", o.ReadyTimeout.Round(time.Millisecond))
}
