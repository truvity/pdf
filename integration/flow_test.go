//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
)

// TestRepeatedRenderReturnsTheSameOutputWithoutRendering: the output is named
// by what it was derived from, so asking again, even after the input has
// been consumed, answers from the stored object.
func TestRepeatedRenderReturnsTheSameOutputWithoutRendering(t *testing.T) {
	srv := startServer(t, nil)
	doc := zipDir(t, reportDir)
	opts := &pdfv1.RenderOptions{PageSize: pageName("Letter")}

	first, err := renderZip(t, srv.client, doc, opts)
	if err != nil {
		t.Fatal(err)
	}
	if first.Stats == nil {
		t.Fatal("the first call must render")
	}
	pdf1 := fetchPDF(t, first)

	// No upload this time: the input is gone, the answer is not.
	r, err := srv.client.Render(context.Background(), connect.NewRequest(&pdfv1.RenderRequest{InputSha256: sha(doc), Options: opts}))
	if err != nil {
		t.Fatalf("repeat: %v", err)
	}
	second := r.Msg.Output
	if second.OutputSha256 != first.OutputSha256 || second.PageCount != first.PageCount || second.Size != first.Size {
		t.Fatalf("not the same output:\n%v\n%v", first, second)
	}
	if second.Stats != nil {
		t.Fatal("the repeat rendered again")
	}
	if !bytes.Equal(fetchPDF(t, second), pdf1) {
		t.Fatal("the stored bytes changed")
	}
	if n := strings.Count(srv.logs.String(), `"pdf.rendered":true`); n != 1 {
		t.Fatalf("the server rendered %d times", n)
	}

	// Other options are another output.
	other, err := renderZip(t, srv.client, doc, &pdfv1.RenderOptions{PageSize: pageName("A4")})
	if err != nil || other.OutputSha256 == first.OutputSha256 {
		t.Fatalf("different options, same output: %v", err)
	}
}

// TestConcurrentIdenticalRendersConverge: several callers asking for the same
// thing at once all get the one output.
func TestConcurrentIdenticalRendersConverge(t *testing.T) {
	srv := startServer(t, map[string]string{"PDF_MAX_CONCURRENCY": "4"})
	var wg sync.WaitGroup
	ids := make([]string, 4)
	sizes := make([]int64, 4)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := renderHTML(srv.client, "<h1>concurrent</h1>", nil)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i], sizes[i] = out.OutputSha256, int64(len(fetchPDF(t, out)))
		}()
	}
	wg.Wait()
	for i := range ids {
		if ids[i] == "" || ids[i] != ids[0] || sizes[i] != sizes[0] {
			t.Fatalf("outputs differ: %v %v", ids, sizes)
		}
	}
}

// TestUploadIsBoundToItsHash: the pre-signed PUT takes exactly the bytes whose
// SHA-256 and size CreateInput was told, and nothing else.
func TestUploadIsBoundToItsHash(t *testing.T) {
	srv := startServer(t, nil)
	good := []byte("<h1>the document</h1>")
	resp, err := srv.client.CreateInput(context.Background(), connect.NewRequest(&pdfv1.CreateInputRequest{
		Sha256: sha(good), Size: int64(len(good)), ContentType: "text/html",
	}))
	if err != nil || resp.Msg.Exists || resp.Msg.UploadUrl == "" || resp.Msg.ExpiresAt == nil {
		t.Fatalf("CreateInput: %v %+v", err, resp)
	}
	put := func(body []byte) int {
		req, _ := http.NewRequest(http.MethodPut, resp.Msg.UploadUrl, bytes.NewReader(body))
		for k, v := range resp.Msg.UploadHeaders {
			req.Header.Set(k, v)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			return -1
		}
		_ = r.Body.Close()
		return r.StatusCode
	}
	// Same length, different bytes: the checksum refuses it.
	if got := put([]byte("<h1>THE DOCUMENT</h1>")); got == http.StatusOK {
		t.Fatal("a different document was accepted under the hash")
	}
	// Different length: the signed Content-Length refuses it.
	if got := put(append(good, '!')); got == http.StatusOK {
		t.Fatal("a longer upload was accepted")
	}
	// Nothing was stored, so rendering the hash finds no input.
	_, err = srv.client.Render(context.Background(), connect.NewRequest(&pdfv1.RenderRequest{InputSha256: sha(good)}))
	if code(err) != connect.CodeNotFound {
		t.Fatalf("a refused upload left an input: %v", err)
	}
	// The exact bytes work.
	if got := put(good); got != http.StatusOK {
		t.Fatalf("the exact upload: %d", got)
	}
	again, err := srv.client.CreateInput(context.Background(), connect.NewRequest(&pdfv1.CreateInputRequest{
		Sha256: sha(good), Size: int64(len(good)), ContentType: "text/html",
	}))
	if err != nil || !again.Msg.Exists || again.Msg.UploadUrl != "" {
		t.Fatalf("an uploaded input should report exists and no URL: %v %+v", err, again)
	}
	out, err := srv.client.Render(context.Background(), connect.NewRequest(&pdfv1.RenderRequest{InputSha256: sha(good)}))
	if err != nil {
		t.Fatal(err)
	}
	fetchPDF(t, out.Msg.Output)
}

// TestDownloadURLOpensOnlyItsObject: a download URL is a capability for one
// object; it does not open others.
func TestDownloadURLOpensOnlyItsObject(t *testing.T) {
	srv := startServer(t, nil)
	a, err := renderHTML(srv.client, "<p>one</p>", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := renderHTML(srv.client, "<p>two</p>", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Swap the object name of a's URL for b's: the signature must fail.
	ua, ub := a.DownloadUrl, b.DownloadUrl
	keyA := ua[strings.Index(ua, "/out/")+1 : strings.Index(ua, "?")]
	keyB := ub[strings.Index(ub, "/out/")+1 : strings.Index(ub, "?")]
	forged := strings.Replace(ua, keyA, keyB, 1)
	resp, err := http.Get(forged)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("a URL signed for one object opened another")
	}
}
