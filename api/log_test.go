package api_test

import (
	"io"
	"log/slog"

	"github.com/truvity/pdf/telemetry"
)

// newLogger is the logger the server uses, at debug level.
func newLogger(w io.Writer) *slog.Logger { return telemetry.NewLogger(w, slog.LevelDebug) }
