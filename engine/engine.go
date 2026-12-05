// Package engine defines what rendering HTML to PDF means for this service,
// independent of the browser that does it.
//
// The Engine interface takes a bundle and options and returns PDF bytes.
// Everything that can be decided without a browser lives here and is unit
// tested without one: option validation and unit conversion, and the
// offline policy that decides which requests a page may make.
package engine

import (
	"context"
	"time"

	"github.com/truvity/pdf/bundle"
)

// Engine renders a bundle to a PDF.
type Engine interface {
	// Render prints the bundle's entry document. The returned error is an
	// *errs.Error (InvalidInput, TooLarge, Timeout, Internal).
	Render(ctx context.Context, req Request) (*Result, error)
	// Close releases the browser. An Engine is safe for concurrent use
	// until Close.
	Close() error
}

// Request is one render.
type Request struct {
	Bundle  *bundle.Bundle
	Options Options
}

// Caps bound what a single render may cost. Zero values take the defaults.
type Caps struct {
	// MaxPages: a document that would print more pages is refused (TooLarge).
	MaxPages int
	// Timeout bounds the whole render: load, scripts, ready wait and print.
	Timeout time.Duration
	// MaxPDFBytes bounds the printed document.
	MaxPDFBytes int64
}

// Result is a printed document and what the render observed.
type Result struct {
	PDF   []byte
	Pages int
	// Blocked is the number of requests the offline policy failed, and
	// BlockedHosts the first few distinct hosts (or schemes) among them.
	// No paths or query strings are recorded.
	Blocked      int
	BlockedHosts []string
	// Missing counts requests for bundle files that do not exist (404).
	Missing int
}
