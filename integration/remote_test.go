//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
	"github.com/truvity/pdf/gen/truvity/pdf/v1/pdfv1connect"
)

// These tests run against a deployed endpoint, signed with SigV4 (an API
// Gateway REST API with IAM authorisation). They are skipped unless
// PDF_ENDPOINT is set:
//
//	PDF_ENDPOINT=https://pdf.example.com  just integration
//
// Credentials come from the default AWS chain (environment, profile, role);
// PDF_ENDPOINT_REGION overrides the signing region (default AWS_REGION). The
// service name signed is execute-api. Uploads and downloads go straight to
// the pre-signed URLs, which carry their own signature, so only the RPCs
// are signed here. The client must run where the endpoint and the bucket are
// reachable (inside the VPC).

// sigV4 signs every request with the default credentials.
type sigV4 struct {
	next http.RoundTripper
	sign func(*http.Request, string) error
}

func (s *sigV4) RoundTrip(r *http.Request) (*http.Response, error) {
	var raw []byte
	if r.Body != nil {
		var err error
		if raw, err = io.ReadAll(r.Body); err != nil {
			return nil, err
		}
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.ContentLength = int64(len(raw))
	}
	sum := sha256.Sum256(raw)
	if err := s.sign(r, hex.EncodeToString(sum[:])); err != nil {
		return nil, err
	}
	return s.next.RoundTrip(r)
}

func remote(t *testing.T) (endpoint string, client pdfv1connect.PdfServiceClient, rt http.RoundTripper) {
	t.Helper()
	endpoint = strings.TrimRight(os.Getenv("PDF_ENDPOINT"), "/")
	if endpoint == "" {
		t.Skip("PDF_ENDPOINT is not set")
	}
	ctx := context.Background()
	var opts []func(*awsconfig.LoadOptions) error
	if r := os.Getenv("PDF_ENDPOINT_REGION"); r != "" {
		opts = append(opts, awsconfig.WithRegion(r))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		t.Fatalf("aws config: %v", err)
	}
	if cfg.Region == "" {
		t.Fatal("no region: set PDF_ENDPOINT_REGION or AWS_REGION")
	}
	signer := v4.NewSigner()
	signed := &sigV4{next: http.DefaultTransport}
	signed.sign = func(r *http.Request, payloadHash string) error {
		creds, err := cfg.Credentials.Retrieve(r.Context())
		if err != nil {
			return err
		}
		return signer.SignHTTP(r.Context(), creds, r, payloadHash, "execute-api", cfg.Region, time.Now())
	}
	hc := &http.Client{Timeout: 90 * time.Second, Transport: signed}
	return endpoint, pdfv1connect.NewPdfServiceClient(hc, endpoint), signed
}

func TestRemoteHealthz(t *testing.T) {
	endpoint, _, rt := remote(t)
	// /healthz is signed like everything else.
	req, _ := http.NewRequest(http.MethodGet, endpoint+"/healthz", nil)
	resp, err := (&http.Client{Timeout: 30 * time.Second, Transport: rt}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "ok") {
		t.Fatalf("healthz: %d %s", resp.StatusCode, truncate(b))
	}
}

func TestRemoteRenderInlineBlocksTheNetwork(t *testing.T) {
	_, c, _ := remote(t)
	out, pdf := mustRender(t, c, `<!doctype html><meta charset=utf-8><h1>Remote smoke</h1><img src="https://example.com/x.png">`,
		&pdfv1.RenderOptions{PageSize: pageName("A4")})
	if len(pdf) == 0 || out.Stats == nil || out.Stats.BlockedRequests < 1 {
		t.Fatalf("the external image should have been blocked: %+v", out)
	}
}

func TestRemoteUploadRenderIsIdempotent(t *testing.T) {
	_, c, _ := remote(t)
	doc := zipFiles(t, map[string]string{"index.html": "<h1>Remote upload " + time.Now().Format(time.RFC3339Nano) + "</h1>"})
	first, err := renderZip(t, c, doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	fetchPDF(t, first)
	r, err := c.Render(context.Background(), connect.NewRequest(&pdfv1.RenderRequest{InputSha256: sha(doc)}))
	if err != nil {
		t.Fatalf("repeat: %v", err)
	}
	if r.Msg.Output.OutputSha256 != first.OutputSha256 || r.Msg.Output.Stats != nil {
		t.Fatalf("the repeat should return the stored output: %+v", r.Msg.Output)
	}
}

func TestRemoteTypedErrors(t *testing.T) {
	_, c, _ := remote(t)
	_, err := c.Render(context.Background(), connect.NewRequest(&pdfv1.RenderRequest{InputSha256: sha([]byte("never uploaded " + time.Now().String()))}))
	if code(err) != connect.CodeNotFound || ownCode(err) != "NotFound" {
		t.Fatalf("missing input: %v", err)
	}
	_, err = c.Render(context.Background(), connect.NewRequest(&pdfv1.RenderRequest{InputSha256: "nope"}))
	if code(err) != connect.CodeInvalidArgument || ownCode(err) != "InvalidInput" {
		t.Fatalf("bad hash: %v", err)
	}
}
