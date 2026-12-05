// Package app wires configuration, the object store, the Chromium engine and
// the API handler. The server binary calls it, and so do the integration
// tests, so they cannot drift apart.
package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/truvity/pdf/api"
	"github.com/truvity/pdf/config"
	"github.com/truvity/pdf/engine"
	"github.com/truvity/pdf/engine/chromium"
	"github.com/truvity/pdf/storage"
	"github.com/truvity/pdf/telemetry"
	"github.com/truvity/pdf/toolbox"
)

// Version is the renderer version, set at build time (-ldflags -X). It is
// part of every output key.
var Version = "dev"

// App is a built service.
type App struct {
	Handler http.Handler
	Config  config.Config
	Logger  *slog.Logger
	// Telemetry is the service's traces and metrics.
	Telemetry *telemetry.Telemetry
	// Dir is the directory store, when that is the one in use (tests point
	// its URLs at their server).
	Dir     *storage.Dir
	closers []io.Closer
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// New builds the service from the process environment.
func New(getenv func(string) string, logOut io.Writer) (*App, error) {
	cfg, err := config.FromEnv(getenv)
	if err != nil {
		return nil, err
	}
	logger := telemetry.NewLogger(logOut, cfg.LogLevel)
	tel := telemetry.Setup(context.Background(), telemetry.Options{
		Getenv: getenv, Version: Version, FlushTimeout: cfg.TelemetryFlushTimeout, Logger: logger,
	})
	a := &App{Config: cfg, Logger: logger, Telemetry: tel}
	a.closers = append(a.closers, closerFunc(func() error { tel.Shutdown(context.Background()); return nil }))

	var store storage.Store
	if cfg.S3Bucket != "" {
		awsCfg, err := awsconfig.LoadDefaultConfig(context.Background())
		if err != nil {
			return nil, fmt.Errorf("load AWS configuration: %w", err)
		}
		store = telemetry.WrapStore(storage.NewS3(s3.NewFromConfig(awsCfg), cfg.S3Bucket), tel)
	} else {
		root := cfg.StoreDir
		if root == "" {
			if root, err = os.MkdirTemp("", "pdf-store-"); err != nil {
				return nil, err
			}
			a.closers = append(a.closers, closerFunc(func() error { return os.RemoveAll(root) }))
		}
		base := cfg.PublicURL
		if base == "" {
			base = localBase(cfg.Listen)
		}
		d, err := storage.NewDir(root, base)
		if err != nil {
			return nil, err
		}
		a.Dir, store = d, telemetry.WrapStore(d, tel)
		logger.Warn("using the local directory store: nothing expires and URLs die with the process; set PDF_S3_BUCKET for a real deployment")
	}

	ccfg := chromium.Config{
		Path:                 cfg.ChromiumPath,
		NoSandbox:            cfg.NoSandbox,
		ExtraFlags:           cfg.ChromiumFlags,
		SharedBrowserContext: cfg.SharedBrowserContext,
		MaxConcurrent:        cfg.MaxConcurrency,
		Logger:               logger,
		Telemetry:            tel,
		Caps: engine.Caps{
			MaxPages:    cfg.MaxPages,
			Timeout:     cfg.RenderTimeout,
			MaxPDFBytes: cfg.MaxOutputBytes,
		},
	}
	if config.InLambda(getenv) {
		ccfg.ExtraFlags = append(append([]string{}, chromium.LambdaFlags...), ccfg.ExtraFlags...)
	}
	eng := chromium.New(ccfg)
	a.closers = append(a.closers, eng)

	caller := api.LocalCaller
	if cfg.TrustRequestContext {
		caller = api.LWACaller
	}
	a.Handler = api.New(api.Deps{
		Engine: eng, Fonts: &toolbox.Lazy{Paths: fontFiles(cfg)}, Thumbs: toolbox.Thumbnailer{Pdftoppm: cfg.Pdftoppm, Cwebp: cfg.Cwebp},
		Store: store, Config: cfg, Logger: logger, Telemetry: tel, Version: Version, Caller: caller,
	})
	return a, nil
}

// localBase turns a listen address into an origin for the directory store.
func localBase(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// Close stops the browser and removes a temporary store.
func (a *App) Close() error {
	var first error
	for _, c := range a.closers {
		if err := c.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Getenv is os.Getenv, named for call sites.
func Getenv(k string) string { return strings.TrimSpace(os.Getenv(k)) }

// fontFiles is the configured list, else the fonts found on this machine.
func fontFiles(cfg config.Config) []string {
	if len(cfg.FontFiles) > 0 {
		return cfg.FontFiles
	}
	return toolbox.DefaultFontFiles()
}
