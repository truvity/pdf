// Package config reads the service's settings from environment variables.
// Every variable has a default that is safe; nothing here names an account,
// bucket or host of any particular deployment.
package config

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// Config is the full runtime configuration.
type Config struct {
	// Listen is the address of the net/http server (cmd/pdf-server). Behind
	// the Lambda Web Adapter this is the port it forwards to (8080).
	Listen string

	// S3Bucket selects the S3 store; empty selects the directory store.
	S3Bucket string
	// StoreDir is the directory store's root (default: a fresh temporary
	// directory per process). Development only: nothing expires.
	StoreDir string
	// PublicURL is the origin the directory store issues URLs against
	// (default http://127.0.0.1 plus the listen port).
	PublicURL string
	// PresignTTL is how long upload and download URLs live.
	PresignTTL time.Duration
	// TrustRequestContext derives the caller from the x-amzn-request-context
	// header that the Lambda Web Adapter forwards. It is on in Lambda and off
	// elsewhere: any client could forge the header on a plain server.
	TrustRequestContext bool

	// MaxInputBytes caps each uploaded input (a PDF, an image, a bundle zip).
	// At most MaxInputLimit.
	MaxInputBytes int64
	// MaxInlineBytes caps the bundle of a RenderInline call. The default is
	// 4 MiB: base64 (JSON codec, or API Gateway's binary encoding) makes it
	// a third larger, and the whole request must stay under Lambda's 6 MB.
	MaxInlineBytes int64
	// MaxBundleBytes caps a bundle after unzipping; MaxBundleFiles its files.
	MaxBundleBytes int64
	MaxBundleFiles int
	// MaxMergeInputs caps Merge inputs.
	MaxMergeInputs int
	// MaxPages caps the pages of a render.
	MaxPages int
	// MaxPixels caps an image's pixels.
	MaxPixels int64
	// MaxOutputBytes caps any produced PDF.
	MaxOutputBytes int64

	RenderTimeout time.Duration
	// ConvertTimeout bounds one whole Convert call: the store reads and
	// writes and the conversion. It is below Lambda's 29 s kill so that the
	// caller gets deadline_exceeded instead of a dropped connection.
	ConvertTimeout time.Duration
	StoreTimeout   time.Duration
	MaxConcurrency int

	// Chromium.
	ChromiumPath  string
	NoSandbox     bool
	ChromiumFlags []string
	// SharedBrowserContext reuses one browser context for all renders.
	SharedBrowserContext bool

	// FontFiles are the TrueType fonts FillForm draws values with, in order
	// of preference (PDF_FONT_FILES, comma-separated). Empty means the ones
	// found in the usual system font directories.
	FontFiles []string
	// Pdftoppm and Cwebp name the thumbnail helpers (default: on the PATH).
	Pdftoppm string
	Cwebp    string

	// TelemetryFlushTimeout bounds the wait for an export of traces and
	// metrics at the end of each call (PDF_TELEMETRY_FLUSH_TIMEOUT). The
	// call never fails because of it. Only matters with OTEL_EXPORTER_OTLP_*
	// set.
	TelemetryFlushTimeout time.Duration

	LogLevel slog.Level
}

// MaxRequestBytes is the largest request body the server reads: the inline
// bundle in its base64 form plus room for the options.
func (c Config) MaxRequestBytes() int64 { return c.MaxInlineBytes*4/3 + 1<<20 }

// Default values.
const (
	DefaultListen         = ":8080"
	DefaultMaxInput       = 25 << 20
	MaxInputLimit         = 50 << 20
	DefaultMaxInline      = 4 << 20
	MaxInlineLimit        = 4*1024*1024 + 512*1024
	DefaultMaxBundle      = 100 << 20
	DefaultMaxFiles       = 1000
	DefaultMaxMerge       = 50
	DefaultMaxPages       = 200
	DefaultMaxPixels      = 40_000_000
	DefaultMaxOutput      = 100 << 20
	DefaultRenderTimeout  = 25 * time.Second
	DefaultConvertTimeout = 26 * time.Second
	DefaultStoreTimeout   = 20 * time.Second
	DefaultPresignTTL     = 5 * time.Minute
	MaxPresignTTL         = 5 * time.Minute
	DefaultConcurrency    = 2
	lambdaFunctionNameEnv = "AWS_LAMBDA_FUNCTION_NAME"
)

// FromEnv builds a Config from getenv (os.Getenv in production).
func FromEnv(getenv func(string) string) (Config, error) {
	c := Config{
		Listen:                DefaultListen,
		PresignTTL:            DefaultPresignTTL,
		MaxInputBytes:         DefaultMaxInput,
		MaxInlineBytes:        DefaultMaxInline,
		MaxBundleBytes:        DefaultMaxBundle,
		MaxBundleFiles:        DefaultMaxFiles,
		MaxMergeInputs:        DefaultMaxMerge,
		MaxPages:              DefaultMaxPages,
		MaxPixels:             DefaultMaxPixels,
		MaxOutputBytes:        DefaultMaxOutput,
		RenderTimeout:         DefaultRenderTimeout,
		ConvertTimeout:        DefaultConvertTimeout,
		StoreTimeout:          DefaultStoreTimeout,
		MaxConcurrency:        DefaultConcurrency,
		LogLevel:              slog.LevelInfo,
		TelemetryFlushTimeout: 2 * time.Second,
	}
	var errs []string
	bad := func(name string, err error) { errs = append(errs, fmt.Sprintf("%s: %v", name, err)) }

	str := func(name string, dst *string) {
		if v := getenv(name); v != "" {
			*dst = v
		}
	}
	i64 := func(name string, dst *int64) {
		if v := getenv(name); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				bad(name, fmt.Errorf("must be a positive integer"))
				return
			}
			*dst = n
		}
	}
	num := func(name string, dst *int) {
		var n int64
		if v := getenv(name); v != "" {
			i64(name, &n)
			if n > 0 {
				*dst = int(n)
			}
		}
	}
	dur := func(name string, dst *time.Duration) {
		if v := getenv(name); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				bad(name, fmt.Errorf("must be a positive duration such as 25s"))
				return
			}
			*dst = d
		}
	}
	boolean := func(name string, dst *bool) {
		if v := getenv(name); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				bad(name, fmt.Errorf("must be true or false"))
				return
			}
			*dst = b
		}
	}

	str("PDF_LISTEN", &c.Listen)
	str("PDF_S3_BUCKET", &c.S3Bucket)
	str("PDF_STORE_DIR", &c.StoreDir)
	str("PDF_PUBLIC_URL", &c.PublicURL)
	dur("PDF_PRESIGN_TTL", &c.PresignTTL)
	c.TrustRequestContext = InLambda(getenv)
	boolean("PDF_TRUST_REQUEST_CONTEXT", &c.TrustRequestContext)

	i64("PDF_MAX_INPUT_BYTES", &c.MaxInputBytes)
	i64("PDF_MAX_INLINE_BYTES", &c.MaxInlineBytes)
	i64("PDF_MAX_BUNDLE_BYTES", &c.MaxBundleBytes)
	num("PDF_MAX_BUNDLE_FILES", &c.MaxBundleFiles)
	num("PDF_MAX_MERGE_INPUTS", &c.MaxMergeInputs)
	num("PDF_MAX_PAGES", &c.MaxPages)
	i64("PDF_MAX_PIXELS", &c.MaxPixels)
	i64("PDF_MAX_OUTPUT_BYTES", &c.MaxOutputBytes)
	dur("PDF_RENDER_TIMEOUT", &c.RenderTimeout)
	dur("PDF_CONVERT_TIMEOUT", &c.ConvertTimeout)
	dur("PDF_STORE_TIMEOUT", &c.StoreTimeout)
	num("PDF_MAX_CONCURRENCY", &c.MaxConcurrency)

	str("CHROMIUM_PATH", &c.ChromiumPath)
	boolean("PDF_NO_SANDBOX", &c.NoSandbox)
	boolean("PDF_SHARED_BROWSER_CONTEXT", &c.SharedBrowserContext)
	if v := getenv("PDF_CHROMIUM_FLAGS"); v != "" {
		c.ChromiumFlags = strings.Fields(v)
	}
	if v := getenv("PDF_FONT_FILES"); v != "" {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				c.FontFiles = append(c.FontFiles, p)
			}
		}
	}
	dur("PDF_TELEMETRY_FLUSH_TIMEOUT", &c.TelemetryFlushTimeout)
	str("PDF_PDFTOPPM", &c.Pdftoppm)
	str("PDF_CWEBP", &c.Cwebp)
	if v := getenv("PDF_LOG_LEVEL"); v != "" {
		if err := c.LogLevel.UnmarshalText([]byte(v)); err != nil {
			bad("PDF_LOG_LEVEL", fmt.Errorf("must be debug, info, warn or error"))
		}
	}

	// A Lambda has no user namespaces; the sandbox cannot start there.
	if InLambda(getenv) {
		c.NoSandbox = true
		if c.S3Bucket == "" {
			bad("PDF_S3_BUCKET", fmt.Errorf("is required on Lambda: the directory store does not survive an invocation"))
		}
	}
	if c.MaxInputBytes > MaxInputLimit {
		bad("PDF_MAX_INPUT_BYTES", fmt.Errorf("must not exceed 50 MiB (%d bytes)", MaxInputLimit))
	}
	if c.MaxInlineBytes > MaxInlineLimit {
		bad("PDF_MAX_INLINE_BYTES", fmt.Errorf("must not exceed 4.5 MiB (the synchronous Lambda request limit is 6 MB, and base64 adds a third)"))
	}
	if c.PresignTTL > MaxPresignTTL {
		bad("PDF_PRESIGN_TTL", fmt.Errorf("must not exceed 5m (the bucket policy refuses older signatures)"))
	}
	if len(errs) > 0 {
		return c, fmt.Errorf("invalid configuration: %s", strings.Join(errs, "; "))
	}
	return c, nil
}

// Memory limit of the Go runtime on Lambda.
const (
	lambdaMemoryEnv = "AWS_LAMBDA_FUNCTION_MEMORY_SIZE"
	goMemLimitEnv   = "GOMEMLIMIT"
	// MemoryLimitPercent is the share of the function's memory the Go heap
	// may grow to before the collector works harder, instead of Lambda
	// killing the process for running out of memory.
	MemoryLimitPercent = 85
)

// MemoryLimit returns the soft memory limit, in bytes, to give the Go
// runtime: MemoryLimitPercent of the memory the Lambda function is
// configured with (AWS_LAMBDA_FUNCTION_MEMORY_SIZE, in MB). It returns 0,
// meaning "leave the runtime alone", off Lambda and when GOMEMLIMIT is set,
// so an operator's explicit value always wins.
//
// It is read at start, not baked into the image as GOMEMLIMIT, because the
// function's memory is a setting of each deployment (pdf:memorySize).
func MemoryLimit(getenv func(string) string) int64 {
	if getenv(goMemLimitEnv) != "" {
		return 0
	}
	mb, err := strconv.ParseInt(getenv(lambdaMemoryEnv), 10, 64)
	if err != nil || mb <= 0 {
		return 0
	}
	return mb << 20 * MemoryLimitPercent / 100
}

// InLambda reports whether the process runs on AWS Lambda.
func InLambda(getenv func(string) string) bool { return getenv(lambdaFunctionNameEnv) != "" }
