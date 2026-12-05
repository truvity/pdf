package toolbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "golang.org/x/image/webp" // registers the WebP decoder for DecodeConfig

	"github.com/truvity/pdf/errs"
)

// Thumbnail limits.
const (
	MinThumbnailWidth     = 16
	MaxThumbnailWidth     = 4096
	DefaultThumbnailWidth = 400
	maxToolOutput         = 64 << 20
)

// ImageFormat is the format of a thumbnail.
type ImageFormat string

// The thumbnail formats.
const (
	PNG  ImageFormat = "png"
	WebP ImageFormat = "webp"
)

// ContentType is the MIME type of the format.
func (f ImageFormat) ContentType() string { return "image/" + string(f) }

// Thumbnailer rasterises one page of a PDF with poppler's pdftoppm; WebP is
// the PNG converted with cwebp (libwebp). Both programs must be on the PATH,
// or named here.
type Thumbnailer struct {
	Pdftoppm string
	Cwebp    string
}

// Thumbnail is a rendered page.
type Thumbnail struct {
	Data          []byte
	Width, Height int
}

// Render rasterises page (1-based) at the given width in pixels. The height
// follows the page's aspect ratio, with the page's rotation applied.
func (t Thumbnailer) Render(ctx context.Context, pdf []byte, page, width int, format ImageFormat) (*Thumbnail, error) {
	if !IsPDF(pdf) {
		return nil, errs.New(errs.UnsupportedType, "the input is not a PDF")
	}
	if width < MinThumbnailWidth || width > MaxThumbnailWidth {
		return nil, errs.Invalid("width_px must be between %d and %d", MinThumbnailWidth, MaxThumbnailWidth)
	}
	if format != PNG && format != WebP {
		return nil, errs.Invalid("format must be png or webp")
	}
	n, err := PageCount(ctx, pdf)
	if err != nil {
		return nil, err
	}
	if page < 1 || page > n {
		return nil, errs.Invalid("page %d does not exist: the PDF has %d pages", page, n)
	}
	dir, err := os.MkdirTemp("", "pdf-thumb-")
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err, "no scratch space")
	}
	defer func() { _ = os.RemoveAll(dir) }()
	in := filepath.Join(dir, "in.pdf")
	if err := os.WriteFile(in, pdf, 0o600); err != nil {
		return nil, errs.Wrap(errs.Internal, err, "no scratch space")
	}
	bin := orDefault(t.Pdftoppm, "pdftoppm")
	if _, err := exec.LookPath(bin); err != nil {
		return nil, errs.New(errs.Internal, "pdftoppm is not installed (poppler-utils)")
	}
	pg := strconv.Itoa(page)
	args := []string{"-png", "-f", pg, "-l", pg, "-scale-to-x", strconv.Itoa(width), "-scale-to-y", "-1", "-singlefile", in, filepath.Join(dir, "page")}
	if err := run(ctx, dir, bin, args...); err != nil {
		return nil, err
	}
	png, err := readLimited(filepath.Join(dir, "page.png"))
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err, "the page could not be rendered")
	}
	out := png
	if format == WebP {
		cw := orDefault(t.Cwebp, "cwebp")
		if _, err := exec.LookPath(cw); err != nil {
			return nil, errs.New(errs.Internal, "cwebp is not installed (webp)")
		}
		dst := filepath.Join(dir, "page.webp")
		if err := run(ctx, dir, cw, "-quiet", "-q", "85", "-m", "4", filepath.Join(dir, "page.png"), "-o", dst); err != nil {
			return nil, err
		}
		if out, err = readLimited(dst); err != nil {
			return nil, errs.Wrap(errs.Internal, err, "the image could not be converted")
		}
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err, "the rendered image is unreadable")
	}
	return &Thumbnail{Data: out, Width: cfg.Width, Height: cfg.Height}, nil
}

func orDefault(s, d string) string {
	if s != "" {
		return s
	}
	return d
}

func readLimited(p string) ([]byte, error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if st.Size() > maxToolOutput {
		return nil, errors.New("output too large")
	}
	return os.ReadFile(p)
}

// run executes a helper program with a minimal environment. Its output is
// never passed on: it can quote the document.
func run(ctx context.Context, dir, bin string, args ...string) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "XDG_CACHE_HOME=" + dir, "LC_ALL=C.UTF-8"}
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &limitedBuffer{b: &stderr, max: 4096}
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := strings.ToLower(stderr.String())
		if strings.Contains(msg, "password") {
			return errs.Wrap(errs.UnsupportedType, err, "encrypted PDFs are not supported")
		}
		return errs.Wrap(errs.InvalidInput, fmt.Errorf("%s: %w", filepath.Base(bin), err), "the page could not be rendered")
	}
	return nil
}

type limitedBuffer struct {
	b   *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.b.Len(); room > 0 {
		l.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
