package config_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/truvity/pdf/config"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDefaults(t *testing.T) {
	c, err := config.FromEnv(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":8080" || c.MaxPages != 200 || c.RenderTimeout != 25*time.Second || c.NoSandbox {
		t.Fatalf("defaults: %+v", c)
	}
	if c.PresignTTL != 5*time.Minute || c.TrustRequestContext || c.S3Bucket != "" {
		t.Fatalf("store defaults: %+v", c)
	}
	if c.MaxInlineBytes != 4<<20 || c.MaxRequestBytes() <= c.MaxInlineBytes {
		t.Fatalf("inline = %d, request = %d", c.MaxInlineBytes, c.MaxRequestBytes())
	}
}

func TestOverrides(t *testing.T) {
	c, err := config.FromEnv(env(map[string]string{
		"PDF_S3_BUCKET":      "bkt",
		"PDF_PRESIGN_TTL":    "2m",
		"PDF_MAX_PAGES":      "7",
		"PDF_RENDER_TIMEOUT": "3s",
		"PDF_LOG_LEVEL":      "debug",
		"PDF_CHROMIUM_FLAGS": "--a --b=1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.S3Bucket != "bkt" || c.PresignTTL != 2*time.Minute || c.MaxPages != 7 || c.RenderTimeout != 3*time.Second ||
		c.LogLevel != slog.LevelDebug || len(c.ChromiumFlags) != 2 {
		t.Fatalf("overrides: %+v", c)
	}
}

func TestLambdaImpliesNoSandbox(t *testing.T) {
	c, err := config.FromEnv(env(map[string]string{"AWS_LAMBDA_FUNCTION_NAME": "f", "PDF_S3_BUCKET": "b"}))
	if err != nil || !c.NoSandbox || !c.TrustRequestContext {
		t.Fatalf("lambda: %+v %v", c, err)
	}
}

func TestRefusals(t *testing.T) {
	for name, m := range map[string]map[string]string{
		"pages":            {"PDF_MAX_PAGES": "-1"},
		"pages text":       {"PDF_MAX_PAGES": "many"},
		"timeout":          {"PDF_RENDER_TIMEOUT": "soon"},
		"bool":             {"PDF_NO_SANDBOX": "maybe"},
		"level":            {"PDF_LOG_LEVEL": "loud"},
		"inline cap":       {"PDF_MAX_INLINE_BYTES": "6000000"},
		"ttl":              {"PDF_PRESIGN_TTL": "3h"},
		"lambda no bucket": {"AWS_LAMBDA_FUNCTION_NAME": "f"},
	} {
		if _, err := config.FromEnv(env(m)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
