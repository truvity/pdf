// Package errs defines the typed errors every layer of the service returns.
//
// A Code is part of the public API (docs/api.md): clients switch on it. The
// message is for a person and never contains request content (HTML, URLs,
// PDF bytes), because messages are logged and returned to callers.
package errs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// Code classifies a failure.
type Code string

const (
	// InvalidInput means the request is malformed or refers to something the
	// service may not touch (a bad option, a malformed hash).
	InvalidInput Code = "InvalidInput"
	// UnsupportedType means the input is well-formed but of a kind the operation
	// does not handle (an encrypted PDF, an unknown image format).
	UnsupportedType Code = "UnsupportedType"
	// TooLarge means an input, an output or a page count exceeds a cap.
	TooLarge Code = "TooLarge"
	// Timeout means the render or a fetch ran out of time.
	Timeout Code = "Timeout"
	// NotFound means a stored input the request names does not exist (never
	// uploaded, expired, or already consumed).
	NotFound Code = "NotFound"
	// Forbidden means the caller's identity could not be established.
	Forbidden Code = "Forbidden"
	// ChecksumMismatch means stored bytes do not hash to the name they were
	// stored under (or an upload did not match its signed checksum).
	ChecksumMismatch Code = "ChecksumMismatch"
	// Internal means anything else. The message is generic.
	Internal Code = "Internal"
)

// Error is a typed error. Cause is kept for errors.Is/As and tests; it is
// never serialised.
type Error struct {
	Code    Code
	Message string
	Cause   error
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Cause }

// New builds an Error.
func New(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Wrap builds an Error that keeps cause for errors.Is/As.
func Wrap(code Code, cause error, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Cause: cause}
}

// Invalid is shorthand for New(InvalidInput, ...).
func Invalid(format string, args ...any) *Error { return New(InvalidInput, format, args...) }

// TooBig is shorthand for New(TooLarge, ...).
func TooBig(format string, args ...any) *Error { return New(TooLarge, format, args...) }

// CodeOf returns the code of err, mapping context errors to Timeout and
// anything untyped to Internal.
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return Timeout
	}
	return Internal
}

// Public returns the error as it may be shown to a caller: typed errors keep
// their message, everything else becomes a generic Internal.
func Public(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return New(Timeout, "the operation timed out")
	}
	return New(Internal, "internal error")
}

// Status maps a code to its HTTP status.
func (c Code) Status() int {
	switch c {
	case InvalidInput:
		return http.StatusBadRequest
	case UnsupportedType:
		return http.StatusUnsupportedMediaType
	case TooLarge:
		return http.StatusRequestEntityTooLarge
	case Timeout:
		return http.StatusGatewayTimeout
	case NotFound:
		return http.StatusNotFound
	case Forbidden:
		return http.StatusForbidden
	case ChecksumMismatch:
		return http.StatusPreconditionFailed
	default:
		return http.StatusInternalServerError
	}
}
