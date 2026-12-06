// Command pdf-server serves the PdfService (Connect over HTTP/1.1) with
// net/http: locally, in containers and on Lambda behind the AWS Lambda Web
// Adapter, which forwards API Gateway requests to this server.
//
// HTTP/2 is not enabled (no h2c): the adapter and API Gateway speak
// HTTP/1.1, and unary Connect needs nothing more.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/truvity/pdf/config"
	"github.com/truvity/pdf/internal/app"
	"github.com/truvity/pdf/telemetry"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "pdf-server:", err)
		os.Exit(1)
	}
}

func run() error {
	a, err := app.New(app.Getenv, os.Stderr)
	if err != nil {
		return err
	}
	defer func() { _ = a.Close() }()
	// A soft limit on the Go heap, below the function's memory, so a large
	// input makes the collector work harder instead of Lambda killing the
	// process.
	if limit := config.MemoryLimit(app.Getenv); limit > 0 {
		debug.SetMemoryLimit(limit)
		a.Logger.Info("memory limit set", slog.Int64("memory_limit_bytes", limit))
	}

	srv := &http.Server{
		Addr:              a.Config.Listen,
		Handler:           a.Handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      a.Config.RenderTimeout + 2*a.Config.StoreTimeout + 10*time.Second,
		IdleTimeout:       60 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	a.Logger.Info("listening", slog.String(telemetry.KeyServerAddr, a.Config.Listen), slog.String(telemetry.KeyVersion, app.Version))

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
	return nil
}
