package api

import (
	"context"
	"sync"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/truvity/pdf/bundle"
	"github.com/truvity/pdf/engine"
	"github.com/truvity/pdf/errs"
	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
	"github.com/truvity/pdf/storage"
	"github.com/truvity/pdf/toolbox"
)

// service implements pdfv1connect.PdfServiceHandler.
type service struct{ h *Handler }

// Input content types CreateInput accepts.
var inputTypes = map[string]bool{
	"application/zip": true,
	"text/html":       true,
	"application/pdf": true,
	"image/png":       true,
	"image/jpeg":      true,
	"image/webp":      true,
}

func (s *service) CreateInput(ctx context.Context, req *connect.Request[pdfv1.CreateInputRequest]) (*connect.Response[pdfv1.CreateInputResponse], error) {
	h, m := s.h, req.Msg
	caller, err := h.d.Caller(req.Header())
	if err != nil {
		return nil, err
	}
	if !storage.ValidHash(m.Sha256) {
		return nil, errs.Invalid("sha256 must be 64 lowercase hex digits")
	}
	if m.Size <= 0 {
		return nil, errs.Invalid("size must be positive")
	}
	if m.Size > h.d.Config.MaxInputBytes {
		return nil, errs.TooBig("an input is limited to %d bytes", h.d.Config.MaxInputBytes)
	}
	if !inputTypes[m.ContentType] {
		return nil, errs.Invalid("content_type must be application/zip, text/html, application/pdf, image/png, image/jpeg or image/webp")
	}
	key := storage.InputKey(caller, m.Sha256)
	ctx, cancel := context.WithTimeout(ctx, h.d.Config.StoreTimeout)
	defer cancel()
	if _, ok, err := h.d.Store.Head(ctx, key); err != nil {
		return nil, err
	} else if ok {
		return connect.NewResponse(&pdfv1.CreateInputResponse{Exists: true}), nil
	}
	up, err := h.d.Store.PresignPut(ctx, key, m.Size, m.Sha256, h.d.Config.PresignTTL)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&pdfv1.CreateInputResponse{
		UploadUrl:     up.URL,
		UploadHeaders: up.Headers,
		ExpiresAt:     timestamppb.New(up.ExpiresAt),
	}), nil
}

func (s *service) Render(ctx context.Context, req *connect.Request[pdfv1.RenderRequest]) (*connect.Response[pdfv1.RenderResponse], error) {
	h, m := s.h, req.Msg
	caller, err := h.d.Caller(req.Header())
	if err != nil {
		return nil, err
	}
	if !storage.ValidHash(m.InputSha256) {
		return nil, errs.Invalid("input_sha256 must be 64 lowercase hex digits")
	}
	opts, entry := renderOptions(m.Options)
	res, err := opts.Resolve(h.d.Config.RenderTimeout)
	if err != nil {
		return nil, err
	}
	outHash := storage.Digest("render", m.InputSha256, entry, res.Canonical(), h.d.Version)
	outKey := storage.OutputKey(caller, outHash)
	if out, ok, err := h.existing(ctx, outKey, outHash); err != nil || ok {
		return respond(&pdfv1.RenderResponse{Output: out}, err)
	}
	data, err := h.loadInputs(ctx, caller, []string{m.InputSha256})
	if err != nil {
		if errs.CodeOf(err) == errs.NotFound {
			// A concurrent call may have finished and consumed the input.
			if out, ok, herr := h.existing(ctx, outKey, outHash); herr == nil && ok {
				return connect.NewResponse(&pdfv1.RenderResponse{Output: out}), nil
			}
		}
		return nil, err
	}
	out, err := h.renderBundle(ctx, outKey, outHash, data[0], entry, opts)
	if err != nil {
		return nil, err
	}
	h.consume(ctx, caller, m.InputSha256)
	return connect.NewResponse(&pdfv1.RenderResponse{Output: out}), nil
}

func (s *service) RenderInline(ctx context.Context, req *connect.Request[pdfv1.RenderInlineRequest]) (*connect.Response[pdfv1.RenderInlineResponse], error) {
	h, m := s.h, req.Msg
	caller, err := h.d.Caller(req.Header())
	if err != nil {
		return nil, err
	}
	if len(m.Bundle) == 0 {
		return nil, errs.Invalid("bundle is required")
	}
	if int64(len(m.Bundle)) > h.d.Config.MaxInlineBytes {
		return nil, errs.TooBig("an inline bundle is limited to %d bytes; upload it with CreateInput", h.d.Config.MaxInlineBytes)
	}
	addBytesIn(ctx, len(m.Bundle))
	opts, entry := renderOptions(m.Options)
	res, err := opts.Resolve(h.d.Config.RenderTimeout)
	if err != nil {
		return nil, err
	}
	sum := storage.SHA256Hex(m.Bundle)
	outHash := storage.Digest("render", sum, entry, res.Canonical(), h.d.Version)
	outKey := storage.OutputKey(caller, outHash)
	if out, ok, err := h.existing(ctx, outKey, outHash); err != nil || ok {
		return respond(&pdfv1.RenderInlineResponse{Output: out}, err)
	}
	out, err := h.renderBundle(ctx, outKey, outHash, m.Bundle, entry, opts)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&pdfv1.RenderInlineResponse{Output: out}), nil
}

func (s *service) Convert(ctx context.Context, req *connect.Request[pdfv1.ConvertRequest]) (*connect.Response[pdfv1.ConvertResponse], error) {
	h, m := s.h, req.Msg
	// The whole call, store reads and writes included, must end before the
	// platform kills the process (Lambda: 29 s), so the caller gets a typed
	// deadline_exceeded and the call is logged and counted.
	ctx, cancelCall := context.WithTimeout(ctx, h.d.Config.ConvertTimeout)
	defer cancelCall()
	caller, err := h.d.Caller(req.Header())
	if err != nil {
		return nil, err
	}
	if !storage.ValidHash(m.InputSha256) {
		return nil, errs.Invalid("input_sha256 must be 64 lowercase hex digits")
	}
	kind := m.GetOptions().GetKind()
	if kind != pdfv1.ConvertKind_CONVERT_KIND_IMAGE_TO_PDF && kind != pdfv1.ConvertKind_CONVERT_KIND_RESIZE {
		return nil, errs.Invalid("options.kind must be CONVERT_KIND_IMAGE_TO_PDF or CONVERT_KIND_RESIZE")
	}
	name := m.GetOptions().GetPageSize().GetName()
	if name == "" {
		if m.GetOptions().GetPageSize().GetCustom() != nil {
			return nil, errs.Invalid("convert takes a named page size (A4 or Letter)")
		}
		name = "A4"
	}
	size, err := toolbox.ParsePageSize(name)
	if err != nil {
		return nil, err
	}
	layout, err := imageLayout(kind, size, m.GetOptions().GetImageLayout())
	if err != nil {
		return nil, err
	}
	// The layout is part of the identity of the output: without it two
	// layouts of one input would share a stored result.
	// The layout is appended only when it is not the default, so the keys of
	// fit-page and RESIZE results are the ones they always had.
	parts := []string{"convert", kind.String(), string(size), m.InputSha256, h.d.Version}
	if layout == layoutWidthFit {
		parts = append(parts, layout)
	}
	outHash := storage.Digest(parts...)
	outKey := storage.OutputKey(caller, outHash)
	if out, ok, err := h.existing(ctx, outKey, outHash); err != nil || ok {
		return respond(&pdfv1.ConvertResponse{Output: out}, err)
	}
	data, err := h.loadInputs(ctx, caller, []string{m.InputSha256})
	if err != nil {
		if errs.CodeOf(err) == errs.NotFound {
			if out, ok, herr := h.existing(ctx, outKey, outHash); herr == nil && ok {
				return connect.NewResponse(&pdfv1.ConvertResponse{Output: out}), nil
			}
		}
		return nil, err
	}
	_, cspan := h.span(ctx, "convert")
	pdf, err := withDeadline(ctx, h.logPanic, func() ([]byte, error) {
		switch {
		case kind == pdfv1.ConvertKind_CONVERT_KIND_RESIZE:
			return toolbox.Resize(ctx, data[0], size, toolbox.PDFLimits{MaxPages: h.d.Config.MaxPages})
		case layout == layoutWidthFit:
			return toolbox.ImageToPDFWidthFit(ctx, data[0], toolbox.ImageLimits{MaxPixels: h.d.Config.MaxPixels})
		default:
			return toolbox.ImageToPDF(ctx, data[0], size, toolbox.ImageLimits{MaxPixels: h.d.Config.MaxPixels})
		}
	})
	cspan.End()
	if err != nil {
		return nil, err
	}
	out, err := h.store(ctx, outKey, outHash, pdf, h.pageCount(ctx, pdf), nil)
	if err != nil {
		return nil, err
	}
	h.consume(ctx, caller, m.InputSha256)
	return connect.NewResponse(&pdfv1.ConvertResponse{Output: out}), nil
}

// The canonical names of the image layouts, as they enter the output digest.
const (
	layoutFitPage  = "fit-page"
	layoutWidthFit = "width-fit"
)

// imageLayout validates options.image_layout against the kind and page size
// and returns the layout's canonical name ("" for a kind that has none).
func imageLayout(kind pdfv1.ConvertKind, size toolbox.PageSize, l pdfv1.ImageLayout) (string, error) {
	if kind != pdfv1.ConvertKind_CONVERT_KIND_IMAGE_TO_PDF {
		if l != pdfv1.ImageLayout_IMAGE_LAYOUT_UNSPECIFIED {
			return "", errs.Invalid("options.image_layout applies to CONVERT_KIND_IMAGE_TO_PDF only")
		}
		return "", nil
	}
	switch l {
	case pdfv1.ImageLayout_IMAGE_LAYOUT_UNSPECIFIED, pdfv1.ImageLayout_IMAGE_LAYOUT_FIT_PAGE:
		return layoutFitPage, nil
	case pdfv1.ImageLayout_IMAGE_LAYOUT_WIDTH_FIT:
		if size != toolbox.A4 {
			return "", errs.Invalid("options.page_size must be unset or A4 with IMAGE_LAYOUT_WIDTH_FIT")
		}
		return layoutWidthFit, nil
	}
	return "", errs.Invalid("options.image_layout is not a known layout")
}

// withDeadline runs fn and returns its result, or ctx's error as soon as ctx
// ends, whichever comes first. The image decoders and parts of pdfcpu do not
// look at the context, and a call that cannot return before the platform's
// kill defeats a deadline. An abandoned fn runs to its end in the background
// and its result is dropped: it keeps its CPU and the memory of its input
// until it finishes, so a timeout does not free resources at once.
//
// fn runs on its own goroutine, which the recover of ServeHTTP does not
// cover: a panic in a decoder or in pdfcpu is contained here and returned as
// an Internal error, after onPanic has logged it (it must not log the panic
// value, which can carry document content).
func withDeadline(ctx context.Context, onPanic func(context.Context), fn func() ([]byte, error)) ([]byte, error) {
	type result struct {
		pdf []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				onPanic(ctx)
				done <- result{nil, errs.New(errs.Internal, "internal error")}
			}
		}()
		pdf, err := fn()
		done <- result{pdf, err}
	}()
	select {
	case r := <-done:
		return r.pdf, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *service) Merge(ctx context.Context, req *connect.Request[pdfv1.MergeRequest]) (*connect.Response[pdfv1.MergeResponse], error) {
	h, m := s.h, req.Msg
	caller, err := h.d.Caller(req.Header())
	if err != nil {
		return nil, err
	}
	cfg := h.d.Config
	if len(m.InputSha256S) == 0 {
		return nil, errs.Invalid("input_sha256s must not be empty")
	}
	if len(m.InputSha256S) > cfg.MaxMergeInputs {
		return nil, errs.TooBig("at most %d inputs can be merged", cfg.MaxMergeInputs)
	}
	for i, sha := range m.InputSha256S {
		if !storage.ValidHash(sha) {
			return nil, errs.Invalid("input_sha256s[%d] must be 64 lowercase hex digits", i)
		}
	}
	parts := append([]string{"merge", h.d.Version}, m.InputSha256S...)
	outHash := storage.Digest(parts...)
	outKey := storage.OutputKey(caller, outHash)
	if out, ok, err := h.existing(ctx, outKey, outHash); err != nil || ok {
		return respond(&pdfv1.MergeResponse{Output: out}, err)
	}
	pdfs, err := h.loadInputs(ctx, caller, m.InputSha256S)
	if err != nil {
		if errs.CodeOf(err) == errs.NotFound {
			if out, ok, herr := h.existing(ctx, outKey, outHash); herr == nil && ok {
				return connect.NewResponse(&pdfv1.MergeResponse{Output: out}), nil
			}
		}
		return nil, err
	}
	var total int64
	for _, p := range pdfs {
		total += int64(len(p))
	}
	if total > cfg.MaxOutputBytes {
		return nil, errs.TooBig("the inputs together exceed the %d byte limit", cfg.MaxOutputBytes)
	}
	_, span := h.span(ctx, "merge")
	pdf, err := toolbox.Merge(ctx, pdfs, toolbox.PDFLimits{MaxPages: cfg.MaxPages})
	span.End()
	if err != nil {
		return nil, err
	}
	out, err := h.store(ctx, outKey, outHash, pdf, h.pageCount(ctx, pdf), nil)
	if err != nil {
		return nil, err
	}
	h.consume(ctx, caller, m.InputSha256S...)
	return connect.NewResponse(&pdfv1.MergeResponse{Output: out}), nil
}

// respond returns resp, or the error if there is one.
func respond[T any](msg *T, err error) (*connect.Response[T], error) {
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(msg), nil
}

// renderOptions converts the wire options to the engine's and splits out the
// bundle entry.
func renderOptions(o *pdfv1.RenderOptions) (engine.Options, string) {
	var out engine.Options
	if o == nil {
		return out, ""
	}
	switch sz := o.PageSize.GetSize().(type) {
	case *pdfv1.PageSize_Name:
		out.PageSize = engine.PageSize{Name: sz.Name}
	case *pdfv1.PageSize_Custom:
		out.PageSize = engine.PageSize{Width: sz.Custom.GetWidth(), Height: sz.Custom.GetHeight()}
	}
	if mg := o.Margin; mg != nil {
		out.Margin = &engine.Margin{Top: mg.Top, Right: mg.Right, Bottom: mg.Bottom, Left: mg.Left}
	}
	out.Landscape = o.Landscape
	out.Scale = o.Scale
	out.PrintBackground = o.PrintBackground
	out.HeaderTemplate = o.HeaderTemplate
	out.FooterTemplate = o.FooterTemplate
	out.PreferCSSPageSize = o.PreferCssPageSize
	out.Media = o.Media
	if r := o.Ready; r != nil {
		out.Ready = &engine.Ready{Flag: r.Flag, Selector: r.Selector, TimeoutMs: int(r.TimeoutMs)}
	}
	out.TimeoutMs = int(o.TimeoutMs)
	return out, o.Entry
}

// existing returns the stored output when there is one.
func (h *Handler) existing(ctx context.Context, outKey, outHash string) (*pdfv1.Output, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, h.d.Config.StoreTimeout)
	defer cancel()
	info, ok, err := h.d.Store.Head(ctx, outKey)
	if err != nil || !ok {
		return nil, false, err
	}
	out, err := h.output(ctx, outKey, outHash, info.Pages, info.Size, nil)
	if err == nil {
		markCacheHit(ctx)
	}
	return out, err == nil, err
}

// output builds the response message with a fresh download URL.
func (h *Handler) output(ctx context.Context, outKey, outHash string, pages int, size int64, stats *pdfv1.RenderStats) (*pdfv1.Output, error) {
	ttl := h.d.Config.PresignTTL
	url, err := h.d.Store.PresignGet(ctx, outKey, ttl)
	if err != nil {
		return nil, err
	}
	return &pdfv1.Output{
		OutputSha256: outHash,
		DownloadUrl:  url,
		ExpiresAt:    timestamppb.New(h.now().Add(ttl)),
		PageCount:    int32(pages),
		Size:         size,
		Stats:        stats,
	}, nil
}

// store writes the PDF (idempotently) and builds its response.
func (h *Handler) store(ctx context.Context, outKey, outHash string, pdf []byte, pages int, stats *pdfv1.RenderStats) (*pdfv1.Output, error) {
	if int64(len(pdf)) > h.d.Config.MaxOutputBytes {
		return nil, errs.TooBig("the result exceeds the %d byte limit", h.d.Config.MaxOutputBytes)
	}
	sctx, cancel := context.WithTimeout(ctx, h.d.Config.StoreTimeout)
	defer cancel()
	if _, err := h.d.Store.Put(sctx, outKey, pdf, pages); err != nil {
		return nil, err
	}
	return h.output(sctx, outKey, outHash, pages, int64(len(pdf)), stats)
}

// renderBundle prints data (an HTML document or a zip) and stores the result.
func (h *Handler) renderBundle(ctx context.Context, outKey, outHash string, data []byte, entry string, opts engine.Options) (*pdfv1.Output, error) {
	cfg := h.d.Config
	var (
		b   *bundle.Bundle
		err error
	)
	if isZip(data) {
		b, err = bundle.FromZip(data, entry, bundle.Limits{
			MaxZipBytes:          cfg.MaxInputBytes,
			MaxUncompressedBytes: cfg.MaxBundleBytes,
			MaxFiles:             cfg.MaxBundleFiles,
		})
	} else {
		if entry != "" {
			return nil, errs.Invalid("options.entry applies to a zip bundle only")
		}
		b, err = bundle.FromHTML(string(data), cfg.MaxInputBytes)
	}
	if err != nil {
		return nil, err
	}
	rctx, span := h.span(ctx, "render")
	res, err := h.d.Engine.Render(rctx, engine.Request{Bundle: b, Options: opts})
	span.End()
	if err != nil {
		return nil, err
	}
	return h.store(ctx, outKey, outHash, res.PDF, res.Pages, &pdfv1.RenderStats{
		BlockedRequests: int32(res.Blocked),
		BlockedHosts:    res.BlockedHosts,
		MissingFiles:    int32(res.Missing),
	})
}

func isZip(b []byte) bool {
	// A local file header, or the end record of an empty archive.
	return len(b) >= 4 && b[0] == 'P' && b[1] == 'K' && ((b[2] == 3 && b[3] == 4) || (b[2] == 5 && b[3] == 6))
}

// loadInputs reads and verifies uploaded inputs, four at a time, in order.
func (h *Handler) loadInputs(ctx context.Context, caller string, shas []string) ([][]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, h.d.Config.StoreTimeout)
	defer cancel()
	out := make([][]byte, len(shas))
	errAt := make([]error, len(shas))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, sha := range shas {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			key := storage.InputKey(caller, sha)
			b, err := h.d.Store.Get(ctx, key, h.d.Config.MaxInputBytes)
			switch {
			case errs.CodeOf(err) == errs.NotFound:
				err = errs.New(errs.NotFound, "input %d is not uploaded, or has expired: call CreateInput and upload it", i+1)
			case err == nil && storage.SHA256Hex(b) != sha:
				// Content-addressed storage guarantees this cannot happen
				// unless the store is damaged; refuse and drop the object.
				_ = h.d.Store.Delete(ctx, key)
				err = errs.New(errs.ChecksumMismatch, "input %d does not match its sha256; upload it again", i+1)
			}
			out[i], errAt[i] = b, err
		}()
	}
	wg.Wait()
	for _, err := range errAt {
		if err != nil {
			return nil, err
		}
	}
	for _, b := range out {
		addBytesIn(ctx, len(b))
	}
	return out, nil
}

// consume deletes inputs after a successful call. A failure is harmless: the
// bucket lifecycle removes them anyway.
func (h *Handler) consume(ctx context.Context, caller string, shas ...string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.d.Config.StoreTimeout)
	defer cancel()
	seen := map[string]bool{}
	for _, sha := range shas {
		if !seen[sha] {
			seen[sha] = true
			_ = h.d.Store.Delete(ctx, storage.InputKey(caller, sha))
		}
	}
}

func (h *Handler) pageCount(ctx context.Context, pdf []byte) int {
	n, err := toolbox.PageCount(ctx, pdf)
	if err != nil {
		return 0
	}
	return n
}
