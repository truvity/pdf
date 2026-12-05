package api

import (
	"bytes"
	"context"
	"image"
	"sort"
	"strconv"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/truvity/pdf/errs"
	pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
	"github.com/truvity/pdf/storage"
	"github.com/truvity/pdf/toolbox"
)

// Bounds on a FillForm request.
const (
	maxFieldName = 1024
	maxFillMinSz = 72
)

func (s *service) FillForm(ctx context.Context, req *connect.Request[pdfv1.FillFormRequest]) (*connect.Response[pdfv1.FillFormResponse], error) {
	h, m := s.h, req.Msg
	caller, err := h.d.Caller(req.Header())
	if err != nil {
		return nil, err
	}
	if !storage.ValidHash(m.TemplateSha256) {
		return nil, errs.Invalid("template_sha256 must be 64 lowercase hex digits")
	}
	if len(m.Fields) > toolbox.MaxFillFields {
		return nil, errs.TooBig("at most %d fields can be filled in one call", toolbox.MaxFillFields)
	}
	if ms := m.GetFont().GetMinSize(); ms < 0 || ms > maxFillMinSz {
		return nil, errs.Invalid("font.min_size must be between 0 and %d", maxFillMinSz)
	}
	names := make([]string, 0, len(m.Fields))
	for n := range m.Fields {
		if n == "" || len(n) > maxFieldName {
			return nil, errs.Invalid("a field name must be 1 to %d bytes", maxFieldName)
		}
		names = append(names, n)
	}
	sort.Strings(names)
	parts := []string{"fillform", h.d.Version, m.TemplateSha256, strconv.FormatBool(m.Flatten),
		strconv.FormatBool(m.GetFont().GetReplaceUnmapped()), strconv.FormatFloat(m.GetFont().GetMinSize(), 'g', -1, 64)}
	for _, n := range names {
		parts = append(parts, n, m.Fields[n])
	}
	outHash := storage.Digest(parts...)
	outKey := storage.OutputKey(caller, outHash)
	if out, ok, err := h.existing(ctx, outKey, outHash); err != nil || ok {
		return respond(&pdfv1.FillFormResponse{Output: out}, err)
	}
	data, err := h.loadInputs(ctx, caller, []string{m.TemplateSha256})
	if err != nil {
		if errs.CodeOf(err) == errs.NotFound {
			if out, ok, herr := h.existing(ctx, outKey, outHash); herr == nil && ok {
				return connect.NewResponse(&pdfv1.FillFormResponse{Output: out}), nil
			}
		}
		return nil, err
	}
	fonts, err := h.d.Fonts.Get()
	if err != nil {
		return nil, err
	}
	_, span := h.span(ctx, "fill")
	pdf, err := toolbox.FillForm(ctx, data[0], m.Fields, toolbox.FillOptions{
		Flatten:         m.Flatten,
		ReplaceUnmapped: m.GetFont().GetReplaceUnmapped(),
		MinSize:         m.GetFont().GetMinSize(),
		Fonts:           fonts,
	})
	span.End()
	if err != nil {
		return nil, err
	}
	out, err := h.store(ctx, outKey, outHash, pdf, h.pageCount(ctx, pdf), nil)
	if err != nil {
		return nil, err
	}
	// The template is kept: it is filled again with other values.
	return connect.NewResponse(&pdfv1.FillFormResponse{Output: out}), nil
}

func (s *service) Thumbnail(ctx context.Context, req *connect.Request[pdfv1.ThumbnailRequest]) (*connect.Response[pdfv1.ThumbnailResponse], error) {
	h, m := s.h, req.Msg
	caller, err := h.d.Caller(req.Header())
	if err != nil {
		return nil, err
	}
	if !storage.ValidHash(m.InputSha256) {
		return nil, errs.Invalid("input_sha256 must be 64 lowercase hex digits")
	}
	page, width := int(m.Page), int(m.WidthPx)
	if page == 0 {
		page = 1
	}
	if width == 0 {
		width = toolbox.DefaultThumbnailWidth
	}
	if page < 1 {
		return nil, errs.Invalid("page must be 1 or more")
	}
	if width < toolbox.MinThumbnailWidth || width > toolbox.MaxThumbnailWidth {
		return nil, errs.Invalid("width_px must be between %d and %d", toolbox.MinThumbnailWidth, toolbox.MaxThumbnailWidth)
	}
	var format toolbox.ImageFormat
	switch m.Format {
	case pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_UNSPECIFIED, pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_PNG:
		format = toolbox.PNG
	case pdfv1.ThumbnailFormat_THUMBNAIL_FORMAT_WEBP:
		format = toolbox.WebP
	default:
		return nil, errs.Invalid("format must be THUMBNAIL_FORMAT_PNG or THUMBNAIL_FORMAT_WEBP")
	}
	outHash := storage.Digest("thumbnail", h.d.Version, m.InputSha256, strconv.Itoa(page), strconv.Itoa(width), string(format))
	outKey := storage.OutputKey(caller, outHash)
	if resp, ok, err := h.existingThumbnail(ctx, outKey, outHash, page); err != nil || ok {
		return respond(resp, err)
	}
	data, err := h.loadInputs(ctx, caller, []string{m.InputSha256})
	if err != nil {
		if errs.CodeOf(err) == errs.NotFound {
			if resp, ok, herr := h.existingThumbnail(ctx, outKey, outHash, page); herr == nil && ok {
				return connect.NewResponse(resp), nil
			}
		}
		return nil, err
	}
	pages, err := toolbox.PageCount(ctx, data[0])
	if err != nil {
		return nil, err
	}
	_, span := h.span(ctx, "thumbnail")
	th, err := h.d.Thumbs.Render(ctx, data[0], page, width, format)
	span.End()
	if err != nil {
		return nil, err
	}
	sctx, cancel := context.WithTimeout(ctx, h.d.Config.StoreTimeout)
	defer cancel()
	if _, err := h.d.Store.Put(sctx, outKey, th.Data, pages); err != nil {
		return nil, err
	}
	url, err := h.d.Store.PresignGet(sctx, outKey, h.d.Config.PresignTTL)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&pdfv1.ThumbnailResponse{
		OutputSha256: outHash,
		DownloadUrl:  url,
		ExpiresAt:    timestamppb.New(h.now().Add(h.d.Config.PresignTTL)),
		ContentType:  format.ContentType(),
		WidthPx:      int32(th.Width),
		HeightPx:     int32(th.Height),
		Size:         int64(len(th.Data)),
		Page:         int32(page),
		PageCount:    int32(pages),
	}), nil
}

// existingThumbnail answers a repeated call from the stored image.
func (h *Handler) existingThumbnail(ctx context.Context, outKey, outHash string, page int) (*pdfv1.ThumbnailResponse, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, h.d.Config.StoreTimeout)
	defer cancel()
	info, ok, err := h.d.Store.Head(ctx, outKey)
	if err != nil || !ok {
		return nil, false, err
	}
	b, err := h.d.Store.Get(ctx, outKey, h.d.Config.MaxOutputBytes)
	if err != nil {
		return nil, false, err
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, false, errs.Wrap(errs.Internal, err, "the stored image is unreadable")
	}
	url, err := h.d.Store.PresignGet(ctx, outKey, h.d.Config.PresignTTL)
	if err != nil {
		return nil, false, err
	}
	markCacheHit(ctx)
	return &pdfv1.ThumbnailResponse{
		OutputSha256: outHash,
		DownloadUrl:  url,
		ExpiresAt:    timestamppb.New(h.now().Add(h.d.Config.PresignTTL)),
		ContentType:  storage.ContentTypeOf(b),
		WidthPx:      int32(cfg.Width),
		HeightPx:     int32(cfg.Height),
		Size:         info.Size,
		Page:         int32(page),
		PageCount:    int32(info.Pages),
	}, true, nil
}

func (s *service) Inspect(ctx context.Context, req *connect.Request[pdfv1.InspectRequest]) (*connect.Response[pdfv1.InspectResponse], error) {
	h, m := s.h, req.Msg
	caller, err := h.d.Caller(req.Header())
	if err != nil {
		return nil, err
	}
	if !storage.ValidHash(m.InputSha256) {
		return nil, errs.Invalid("input_sha256 must be 64 lowercase hex digits")
	}
	data, err := h.loadInputs(ctx, caller, []string{m.InputSha256})
	if err != nil {
		return nil, err
	}
	_, span := h.span(ctx, "inspect")
	info, err := toolbox.Inspect(ctx, data[0])
	span.End()
	if err != nil {
		return nil, err
	}
	resp := &pdfv1.InspectResponse{Encrypted: info.Encrypted, PageCount: int32(len(info.Pages))}
	for _, p := range info.Pages {
		resp.Pages = append(resp.Pages, &pdfv1.PageInfo{WidthPt: p.Width, HeightPt: p.Height, Rotation: int32(p.Rotation)})
	}
	for _, f := range info.Fields {
		ff := &pdfv1.FormField{Name: f.Name, Type: fieldType(f.Type), ReadOnly: f.ReadOnly, Value: f.Value}
		for _, p := range f.Pages {
			ff.Pages = append(ff.Pages, int32(p))
		}
		resp.Fields = append(resp.Fields, ff)
	}
	return connect.NewResponse(resp), nil
}

func fieldType(t toolbox.FieldType) pdfv1.FormFieldType {
	switch t {
	case toolbox.FieldText:
		return pdfv1.FormFieldType_FORM_FIELD_TYPE_TEXT
	case toolbox.FieldCheckbox:
		return pdfv1.FormFieldType_FORM_FIELD_TYPE_CHECKBOX
	case toolbox.FieldRadio:
		return pdfv1.FormFieldType_FORM_FIELD_TYPE_RADIO
	case toolbox.FieldCombo:
		return pdfv1.FormFieldType_FORM_FIELD_TYPE_COMBO
	case toolbox.FieldList:
		return pdfv1.FormFieldType_FORM_FIELD_TYPE_LIST
	case toolbox.FieldButton:
		return pdfv1.FormFieldType_FORM_FIELD_TYPE_BUTTON
	case toolbox.FieldSignature:
		return pdfv1.FormFieldType_FORM_FIELD_TYPE_SIGNATURE
	}
	return pdfv1.FormFieldType_FORM_FIELD_TYPE_UNSPECIFIED
}
