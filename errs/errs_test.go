package errs_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/truvity/pdf/errs"
)

func TestCodeOfAndPublic(t *testing.T) {
	typed := fmt.Errorf("wrapped: %w", errs.TooBig("too big"))
	if got := errs.CodeOf(typed); got != errs.TooLarge {
		t.Fatalf("CodeOf typed = %s", got)
	}
	if got := errs.CodeOf(context.DeadlineExceeded); got != errs.Timeout {
		t.Fatalf("CodeOf deadline = %s", got)
	}
	untyped := errors.New("secret detail https://bucket/x?X-Amz-Signature=abc")
	pub := errs.Public(untyped)
	if pub.Code != errs.Internal || pub.Message != "internal error" {
		t.Fatalf("untyped error leaked: %+v", pub)
	}
}

func TestStatus(t *testing.T) {
	cases := map[errs.Code]int{
		errs.InvalidInput:     http.StatusBadRequest,
		errs.UnsupportedType:  http.StatusUnsupportedMediaType,
		errs.TooLarge:         http.StatusRequestEntityTooLarge,
		errs.Timeout:          http.StatusGatewayTimeout,
		errs.NotFound:         http.StatusNotFound,
		errs.Forbidden:        http.StatusForbidden,
		errs.ChecksumMismatch: http.StatusPreconditionFailed,
		errs.Internal:         http.StatusInternalServerError,
		errs.Code("anything"): http.StatusInternalServerError,
	}
	for c, want := range cases {
		if got := c.Status(); got != want {
			t.Errorf("%s: %d, want %d", c, got, want)
		}
	}
}
