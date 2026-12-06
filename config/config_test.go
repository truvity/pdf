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
		"pages":             {"PDF_MAX_PAGES": "-1"},
		"pages text":        {"PDF_MAX_PAGES": "many"},
		"timeout":           {"PDF_RENDER_TIMEOUT": "soon"},
		"bool":              {"PDF_NO_SANDBOX": "maybe"},
		"level":             {"PDF_LOG_LEVEL": "loud"},
		"inline cap":        {"PDF_MAX_INLINE_BYTES": "6000000"},
		"ttl":               {"PDF_PRESIGN_TTL": "3h"},
		"lambda no bucket":  {"AWS_LAMBDA_FUNCTION_NAME": "f"},
		"input over 50 MiB": {"PDF_MAX_INPUT_BYTES": "52428801"},
		"input text":        {"PDF_MAX_INPUT_BYTES": "lots"},
		"convert timeout":   {"PDF_CONVERT_TIMEOUT": "soon"},
	} {
		if _, err := config.FromEnv(env(m)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestConvertTimeoutAndInputCap(t *testing.T) {
	c, err := config.FromEnv(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	// The input cap stays at 25 MiB until the devel measurement passes; the
	// Convert deadline is below Lambda's 29 s kill.
	if c.MaxInputBytes != 25<<20 || c.ConvertTimeout != 26*time.Second {
		t.Fatalf("defaults: input %d, convert timeout %v", c.MaxInputBytes, c.ConvertTimeout)
	}
	c, err = config.FromEnv(env(map[string]string{"PDF_MAX_INPUT_BYTES": "52428800", "PDF_CONVERT_TIMEOUT": "20s"}))
	if err != nil || c.MaxInputBytes != 50<<20 || c.ConvertTimeout != 20*time.Second {
		t.Fatalf("overrides: %+v %v", c, err)
	}
}

func TestMemoryLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want int64
	}{
		"not on lambda":       {nil, 0},
		"2048 MB":             {map[string]string{"AWS_LAMBDA_FUNCTION_MEMORY_SIZE": "2048"}, 1825361100},
		"explicit GOMEMLIMIT": {map[string]string{"AWS_LAMBDA_FUNCTION_MEMORY_SIZE": "2048", "GOMEMLIMIT": "1GiB"}, 0},
		"not a number":        {map[string]string{"AWS_LAMBDA_FUNCTION_MEMORY_SIZE": "lots"}, 0},
		"zero":                {map[string]string{"AWS_LAMBDA_FUNCTION_MEMORY_SIZE": "0"}, 0},
	} {
		if got := config.MemoryLimit(env(tc.env)); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
	// 85% of 2048 MB, to the byte.
	if got := config.MemoryLimit(env(map[string]string{"AWS_LAMBDA_FUNCTION_MEMORY_SIZE": "2048"})); got != 1825361100 {
		t.Errorf("2048 MB: %d", got)
	}
}
