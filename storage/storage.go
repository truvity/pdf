// Package storage is where inputs and outputs live between requests.
//
// Objects are addressed by keys derived from their content:
//
//	in/<caller>/<sha256 of the input>
//	out/<caller>/<sha256 of operation | input hashes | canonical options | renderer version>
//
// so uploading the same bytes twice, or asking for the same render twice, is
// the same object: every write is idempotent. <caller> is a short stable hash
// of the calling principal, which keeps callers' objects apart.
//
// Clients move bytes through pre-signed URLs, never through the API, so a
// request body never has to carry a document (Lambda and API Gateway both cap
// it). Two implementations: S3 (the deployed one) and a directory (local use
// and tests) that signs its own URLs and serves them under /v1/objects/.
package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Info describes a stored object.
type Info struct {
	Size int64
	// Pages is the page count recorded when the object was stored (outputs
	// only; zero when unknown).
	Pages int
}

// Upload tells a client how to PUT an object.
type Upload struct {
	URL string
	// Headers the client must send exactly as given (they are part of the
	// signature): Content-Length and x-amz-checksum-sha256.
	Headers   map[string]string
	ExpiresAt time.Time
}

// Store is an object store with content-derived keys.
type Store interface {
	// Head reports whether key exists.
	Head(ctx context.Context, key string) (Info, bool, error)
	// Get reads key, failing with errs.TooLarge above limit bytes and
	// errs.NotFound when it does not exist.
	Get(ctx context.Context, key string, limit int64) ([]byte, error)
	// Put stores data under key unless the key already exists (keys are
	// content-derived, so the existing object has the same bytes). created
	// is false when it did. pages is recorded with the object for Head.
	Put(ctx context.Context, key string, data []byte, pages int) (created bool, err error)
	// Delete removes key; a missing key is not an error.
	Delete(ctx context.Context, key string) error
	// PresignPut returns a URL that accepts exactly size bytes whose SHA-256
	// is sha256hex, and nothing else, until ttl passes.
	PresignPut(ctx context.Context, key string, size int64, sha256hex string, ttl time.Duration) (Upload, error)
	// PresignGet returns a download URL valid for ttl.
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
}

var (
	hashPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	callerPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)
	keyPattern    = regexp.MustCompile(`^(in|out)/[0-9a-f]{16}/[0-9a-f]{64}$`)
)

// ValidHash reports whether s is a lowercase hex SHA-256.
func ValidHash(s string) bool { return hashPattern.MatchString(s) }

// ValidKey reports whether key has the shape this package generates.
func ValidKey(key string) bool { return keyPattern.MatchString(key) }

// CallerID is the short stable id of a principal: the first 16 hex digits of
// the SHA-256 of its normalised identity.
func CallerID(principal string) string {
	sum := sha256.Sum256([]byte(principal))
	return hex.EncodeToString(sum[:8])
}

// InputKey is the key of an uploaded input.
func InputKey(caller, sha256hex string) string { return key("in", caller, sha256hex) }

// OutputKey is the key of a produced PDF.
func OutputKey(caller, hash string) string { return key("out", caller, hash) }

func key(kind, caller, hash string) string {
	if !callerPattern.MatchString(caller) || !hashPattern.MatchString(hash) {
		// A programming error: callers pass CallerID and hex digests only.
		panic(fmt.Sprintf("storage: bad key parts for %s", kind))
	}
	return kind + "/" + caller + "/" + hash
}

// Digest hashes the parts of a derivation with unambiguous framing, so
// ("ab","c") and ("a","bc") differ.
func Digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:", len(p))
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SHA256Hex is the hex SHA-256 of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ObjectPrefix is the path under which a directory store serves objects.
const ObjectPrefix = "/v1/objects/"

// KeyFromPath extracts the key from an ObjectPrefix path.
func KeyFromPath(p string) (string, bool) {
	k, ok := strings.CutPrefix(p, ObjectPrefix)
	return k, ok && ValidKey(k)
}

// ContentTypeOf names the type of a stored output by its first bytes: a PDF,
// or a PNG or WebP thumbnail. Anything else is application/octet-stream.
func ContentTypeOf(data []byte) string {
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	switch {
	case bytes.Contains(head, []byte("%PDF-")):
		return "application/pdf"
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	}
	return "application/octet-stream"
}
