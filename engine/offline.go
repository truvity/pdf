package engine

import (
	"net/url"
	"strings"
)

// VirtualHost is the origin a bundle is served from. The name is in the
// reserved .invalid TLD, so it cannot resolve on any network even if every
// other safeguard failed.
const VirtualHost = "bundle.pdf.invalid"

// VirtualOrigin is the origin as a URL prefix, without a trailing slash.
const VirtualOrigin = "https://" + VirtualHost

// Action is what the interceptor does with a request.
type Action int

const (
	// Block fails the request. It is counted.
	Block Action = iota
	// Serve answers from the bundle.
	Serve
	// Pass lets the browser handle it: it carries its own bytes (data:,
	// about:blank) or was made by the page itself (blob:).
	Pass
)

// Decision is the outcome of Decide.
type Decision struct {
	Action Action
	// Path is the bundle path for Serve ("/css/site.css").
	Path string
	// Host is what to record for a Block: the host, or the scheme when the
	// URL has none. Never a path or a query.
	Host string
}

// Decide applies the offline rule to one request. It is the whole policy:
// the bundle's own files, data: URLs and a few inert schemes are allowed,
// everything else is blocked. It is a pure function so the rule can be
// tested exhaustively without a browser.
func Decide(method, rawURL string) Decision {
	lower := strings.ToLower(rawURL)
	switch {
	case strings.HasPrefix(lower, "data:"):
		return Decision{Action: Pass}
	case lower == "about:blank" || lower == "about:srcdoc":
		return Decision{Action: Pass}
	case strings.HasPrefix(lower, "blob:"+strings.ToLower(VirtualOrigin)+"/"):
		return Decision{Action: Pass}
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return Decision{Action: Block, Host: "invalid"}
	}
	host := u.Hostname()
	if u.Scheme == "https" && u.User == nil && strings.EqualFold(host, VirtualHost) &&
		(u.Port() == "" || u.Port() == "443") {
		switch method {
		case "GET", "HEAD":
			return Decision{Action: Serve, Path: u.EscapedPath()}
		}
		return Decision{Action: Block, Host: strings.ToLower(host)}
	}
	if host == "" {
		return Decision{Action: Block, Host: strings.ToLower(u.Scheme)}
	}
	return Decision{Action: Block, Host: strings.ToLower(host)}
}

// BlockedRecorder counts blocked requests and remembers a few distinct
// hosts. It is safe for use from one goroutine at a time; callers lock.
type BlockedRecorder struct {
	Count int
	Hosts []string
	limit int
}

// NewBlockedRecorder keeps at most limit distinct hosts.
func NewBlockedRecorder(limit int) *BlockedRecorder { return &BlockedRecorder{limit: limit} }

// Add records one blocked request.
func (r *BlockedRecorder) Add(host string) {
	r.Count++
	if len(r.Hosts) >= r.limit {
		return
	}
	for _, h := range r.Hosts {
		if h == host {
			return
		}
	}
	r.Hosts = append(r.Hosts, host)
}
