package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/truvity/pdf/errs"
	"github.com/truvity/pdf/storage"
)

// CallerFunc returns the id of the calling principal (storage.CallerID).
type CallerFunc func(http.Header) (string, error)

// LocalCaller is the one fixed caller of a local, unauthenticated server.
func LocalCaller(http.Header) (string, error) { return storage.CallerID("local"), nil }

// RequestContextHeader is the header the Lambda Web Adapter fills with the
// API Gateway request context.
const RequestContextHeader = "x-amzn-request-context"

// LWACaller derives the caller from the API Gateway request context that the
// Lambda Web Adapter forwards. Use it only where the adapter is the sole way
// in (on Lambda): a plain server would let any client forge the header.
func LWACaller(h http.Header) (string, error) {
	raw := h.Get(RequestContextHeader)
	if raw == "" {
		return "", errs.New(errs.Forbidden, "the caller identity is missing")
	}
	var rc struct {
		Identity struct {
			UserArn string `json:"userArn"`
			Caller  string `json:"caller"`
		} `json:"identity"`
	}
	if err := json.Unmarshal([]byte(raw), &rc); err != nil {
		return "", errs.New(errs.Forbidden, "the caller identity is unreadable")
	}
	p := rc.Identity.UserArn
	if p == "" {
		p = rc.Identity.Caller
	}
	if p == "" {
		return "", errs.New(errs.Forbidden, "the request carries no caller identity")
	}
	return storage.CallerID(normalisePrincipal(p)), nil
}

// normalisePrincipal drops the session name of an assumed role, so every
// session of one role is one caller: arn:...:assumed-role/Role/session
// becomes arn:...:assumed-role/Role.
func normalisePrincipal(p string) string {
	const marker = ":assumed-role/"
	i := strings.Index(p, marker)
	if i < 0 {
		return p
	}
	rest := p[i+len(marker):]
	if j := strings.Index(rest, "/"); j >= 0 {
		rest = rest[:j]
	}
	return p[:i+len(marker)] + rest
}
