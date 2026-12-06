# API v1: PdfService (Connect over HTTP/1.1)

The service is a ConnectRPC service, `truvity.pdf.v1.PdfService`, defined in
[`proto/truvity/pdf/v1/pdf.proto`](../proto/truvity/pdf/v1/pdf.proto). Every
method is unary: one request, one response, over HTTP/1.1 (no streaming, no
HTTP/2: API Gateway buffers whole bodies, and the server does not enable h2c).
The Connect protocol carries each call as `POST /truvity.pdf.v1.PdfService/<Method>`
with a body in either codec, chosen by `Content-Type`:

| Codec         | Content-Type         | Use |
| ------------- | -------------------- | --- |
| JSON          | `application/json`   | curl, scripts, debugging |
| binary proto  | `application/proto`  | generated clients (the default of connect-go) |

Plain `GET /healthz` sits outside Connect, for the Lambda Web Adapter's
readiness check: `{"status":"ok"}`, and it starts no browser.

Every response carries `X-Request-Id` (a caller-supplied `X-Request-Id` of
8-64 letters, digits, `.`, `_` and `-` is kept; otherwise one is generated)
and `Cache-Control: no-store`.

## Documents never travel in the API

Lambda and API Gateway cap request and response bodies (6 MB and 10 MB), far
below a real bundle or PDF. So bytes move through **pre-signed URLs** and the
API only names them:

```text
client                               service                      bucket
  | CreateInput(sha256,size,type) ->    |                            |
  |<- upload_url + upload_headers       |                            |
  | PUT bytes ------------------------------------------------------>|
  | Render(input_sha256, options) ->    |<-- read input, check hash -|
  |                                     |--- render, write output -->|
  |<- download_url, page_count, size    |                            |
  | GET download_url ------------------------------------------------>|
```

**The pre-signed URLs are in the response messages, not HTTP redirects.** An
earlier design answered `303 See Other` with a `Location`; Connect responses
are messages, so the URLs are fields (`upload_url`, `download_url`) and the
HTTP status is always 200 for a success.

Objects are addressed by hashes, so everything is idempotent:

- An **input** is stored under `in/<caller>/<sha256 of its bytes>`.
- An **output** is stored under `out/<caller>/<sha256 of the operation, the
  input hashes, the canonical options and the renderer version>`. That
  derivation hash is the `output_sha256` in the response: it identifies the
  output, it is **not** the hash of the PDF's bytes.
- `<caller>` is a short stable hash of the calling principal (the IAM role,
  with its session name dropped), taken from the API Gateway request context
  that the Lambda Web Adapter forwards in `x-amzn-request-context`. A caller
  can neither see nor name another caller's objects. A local server has one
  fixed caller.

Upload and download URLs live five minutes (`expires_at`). Objects live
longer (the bucket expires `in/` and `out/` after a day), so repeating a call
after a URL has expired returns a fresh URL for the same object.

## Methods

### CreateInput

`CreateInput(sha256, size, content_type)` registers an input and returns how
to upload it.

- `sha256`: lowercase hex SHA-256 of the bytes; `size`: their exact length
  (at most `PDF_MAX_INPUT_BYTES`: 25 MiB by default, 50 MiB at most); `content_type`: one of
  `application/zip`, `text/html`, `application/pdf`, `image/png`,
  `image/jpeg`, `image/webp`.
- If the object exists: `exists: true` and no URL. Nothing to upload.
- Otherwise `upload_url` and `upload_headers`. PUT the bytes to the URL with
  **exactly** these headers (`Content-Length` and `x-amz-checksum-sha256`).
  The signature covers the key, the length and the checksum: the URL accepts
  those bytes and nothing else, and the store verifies the checksum on
  receipt. An upload that does not match fails (`400`/`403` from the store)
  and leaves nothing behind.

### Render

`Render(input_sha256, options)` prints an uploaded HTML document or zip bundle
(index.html plus assets; sniffed from the bytes) to PDF.

Steps: derive the output id, return the stored output at once if it exists
(even if the input has since been consumed), otherwise read the input, verify
its hash, render offline, store the output with a conditional write (so two
renders of one key are safe and the first wins), delete the input and return.
The response carries `output`:

| Field            | Meaning |
| ---------------- | ------- |
| `output_sha256`  | identifier of the output (see above) |
| `download_url`   | pre-signed GET of the PDF, `application/pdf` |
| `expires_at`     | when `download_url` stops working |
| `page_count`, `size` | pages and bytes of the PDF |
| `stats`          | what the offline renderer refused: `blocked_requests`, `blocked_hosts` (at most ten), `missing_files`. Set only when this call rendered; absent for a stored answer |

`RenderOptions` (all optional): `page_size` (`name`: `A4` default or `Letter`;
or `custom{width,height}` as CSS lengths with a unit), `margin` (10mm default),
`landscape`, `scale` (0.1 to 2), `print_background` (default true),
`header_template` / `footer_template` (Chromium's `date`, `title`, `url`,
`pageNumber`, `totalPages` classes; 64 KiB each), `prefer_css_page_size`,
`media` (`print` or `screen`), `ready` (`flag`: wait for
`window.__pdfReady === true`; `selector`: wait for an element; `timeout_ms`,
default 10 s; running out is a `DeadlineExceeded`), `timeout_ms` (never above
the server's) and `entry` (the document inside a zip, default `index.html`).

The renderer is offline. Only the bundle's own files (virtual origin
`https://bundle.pdf.invalid`) and `data:` URLs load; everything else, including
`fetch()`, XHR, WebSocket, navigation and popups, is failed and counted in
`stats`. A blocked request does not fail the render. For non-Latin text, ship
the font in the bundle.

### RenderInline

`RenderInline(bundle, options)` is Render for a small document sent in the
request: `bundle` is one HTML document or a zip, at most
`PDF_MAX_INLINE_BYTES` (default 4 MiB: the JSON codec and API Gateway's binary
encoding both add a third, and a Lambda request must stay under 6 MB). The
response is the same `output`. Use CreateInput for anything bigger.

### Convert

`Convert(input_sha256, options)` with `options.kind`:

- `CONVERT_KIND_IMAGE_TO_PDF`: PNG, JPEG or WebP to a one-page PDF, honouring
  JPEG EXIF orientation. Images above `PDF_MAX_PIXELS` (40 million) are
  refused. `options.image_layout` says how the image is placed:
  - `IMAGE_LAYOUT_FIT_PAGE` (the default, also when unset): fitted and
    centred on the page size; the page is landscape for a wide image.
  - `IMAGE_LAYOUT_WIDTH_FIT`: a page 595 points wide with a 20 point margin;
    the image is scaled to the 555 point content width (small images are
    scaled up), top-aligned, and the page grows with it: its height is the
    image height plus 40, at least 842 and at most 14400 points (200 inches,
    the limit of common PDF viewers). An image that would need a taller page
    is scaled down, keeping its aspect ratio, until the page is 14400 high,
    and is centred horizontally. This is the layout of an existing
    consumer converter, which has no height limit: the two agree below the cap.
    `page_size` must be unset or `A4`.
- `CONVERT_KIND_RESIZE`: every page of a PDF scaled to the page size. A PDF
  with more than `PDF_MAX_PAGES` pages is refused (`TooLarge`).
  `image_layout` must be unset. Resize is fit-into-the-page-size, not
  width-fit: each page keeps its aspect ratio and is centred on an A4 (or
  Letter) page, and landscape stays landscape. A converter that scales every
  page to a fixed width (595 pt) and lets the height vary gives different
  output for Letter, landscape and tall pages; only A4 portrait pages agree.

`options.page_size` is `A4` (default) or `Letter` by name.

The layout is part of the output's identity (the key of the stored result),
so the same input converted with two layouts gives two results, never one
cached for the other.

A Convert call, store reads and writes included, is bounded by
`PDF_CONVERT_TIMEOUT` (26 s by default, below the 29 s at which API Gateway
and Lambda give up). A call that runs out of it fails with
`deadline_exceeded` (`Timeout`); do not retry it unchanged, the retry would
take as long.

### Merge

`Merge(input_sha256s)` concatenates uploaded PDFs in the order given, at most
`PDF_MAX_MERGE_INPUTS` (50), and at most `PDF_MAX_PAGES` pages in all. The order is part of the output's identity.

### FillForm

`FillForm(template_sha256, fields, flatten, font)` fills the AcroForm fields of
an uploaded PDF and returns an `Output` like the others. `fields` maps the
fully qualified field name (the partial names joined with `.`; `Inspect`
lists them) to its value. A name the template does not have is
`invalid_argument` and the message names it. Setting a field to `""` clears
it. The template is **not consumed**: fill it again with other values without
uploading it again (it expires with the bucket lifecycle).

- **Text fields** (single-line, multi-line, comb) and **combo boxes**: the value is
  drawn with a font embedded in the output, chosen for each character from the
  bundled fonts in order: Liberation Sans (Latin, Cyrillic, Greek), DejaVu
  Sans, then Droid Sans Fallback (CJK). Characters of different scripts in one
  value use different fonts. A character no bundled font has is
  `invalid_argument` naming the code point, or `?` with
  `font.replace_unmapped`. The template's size and colour (`/DA`) and
  alignment (`/Q`) are kept; a value that does not fit is shrunk down to
  `font.min_size` (default 6 pt) and then clipped. Multi-line values wrap at
  spaces and between CJK characters. A value above `MaxLen` is refused.
- **Check boxes and radio groups**: the value is the name of an "on" state
  (`Yes`, or the radio button's export name); for a check box `true`/`yes`/`on`/`1`
  select it and `""`/`off`/`false`/`no`/`0` clear it. Any other value is refused.
- A combo box that is not editable accepts only its options.
- `flatten` draws every field's appearance into the page content as form
  XObjects (text stays text, selectable and searchable) and removes the
  widgets and the AcroForm. Hidden fields are dropped; other annotations stay.

Not supported, each refused with `invalid_argument` (`InvalidInput`, or
`UnsupportedType` for an encrypted template): list
boxes, push buttons, signature fields, password and file-selection text
fields, widgets with a rotation (`/MK /R`), right-to-left and Arabic shaping
(Latin, Cyrillic, Greek and CJK are tested; Arabic and Hebrew would draw
unshaped and in logical order) and encrypted templates. A `/DA` that does not
reduce to a gray, RGB or CMYK colour is drawn in black. A caller's form templates that use only single- and
multi-line text fields in Helvetica meet none of these limits (the templates in
`testdata/fixtures/forms` are of that kind).

### Thumbnail

`Thumbnail(input_sha256, page, width_px, format)` rasterises one page of an
uploaded PDF with poppler's `pdftoppm` (WebP is that PNG converted with
`cwebp`). `page` is 1-based (0 means 1), `width_px` is 16 to 4096 (0 means
400), `format` is `THUMBNAIL_FORMAT_PNG` (default) or `THUMBNAIL_FORMAT_WEBP`.
The height follows the page. The response carries `download_url`,
`content_type`, `width_px`, `height_px`, `size`, `page` and `page_count`.
The image is stored like an output, so repeating the call answers from the
store. The input is not consumed.

### Inspect

`Inspect(input_sha256)` returns `page_count`, `pages` (size in points with the
page's rotation applied, and the rotation), `fields` (fully qualified name,
type, read-only, pages, current value) and `encrypted`. Nothing is stored and
the input is not consumed. A PDF that needs a password reports
`encrypted: true` and no pages. Page sizes are the MediaBox.

## Errors

Failures are Connect errors: an HTTP status, a `code` and a `message` in JSON,
and the `Pdf-Error-Code` header (error metadata) carrying the service's own
code where several share one Connect code. Messages never contain request
content, hashes or URLs.

| Condition | Connect code | `Pdf-Error-Code` |
| --------- | ------------ | ---------------- |
| malformed hash, size, option or bundle; a corrupt zip, image or PDF | `invalid_argument` | `InvalidInput` |
| a file that is not the type the operation needs | `invalid_argument` | `UnsupportedType` |
| size, pixel, page, merge-input or output cap exceeded | `resource_exhausted` | `TooLarge` |
| the input was never uploaded, expired, or was consumed | `not_found` | `NotFound` |
| stored bytes do not hash to their name | `failed_precondition` | `ChecksumMismatch` |
| the caller's identity could not be established | `permission_denied` | `Forbidden` |
| render, ready-wait or convert ran out of time | `deadline_exceeded` | `Timeout` |
| anything else | `internal` | `Internal` |

## Calling it

JSON codec with curl, against a local server (`pdf-server` with no
`PDF_S3_BUCKET` uses a local directory store and signs its own URLs):

```bash
base=http://127.0.0.1:8080/truvity.pdf.v1.PdfService
url=$(curl -s "$base/RenderInline" -H 'content-type: application/json' \
  -d "{\"bundle\": \"$(printf '<h1>Hello</h1>' | base64 -w0)\"}" | jq -r .output.downloadUrl)
curl -s "$url" -o hello.pdf
```

Uploading an input first:

```bash
sha=$(sha256sum bundle.zip | cut -d' ' -f1)
size=$(stat -c %s bundle.zip)
resp=$(curl -s "$base/CreateInput" -H 'content-type: application/json' \
  -d "{\"sha256\":\"$sha\",\"size\":\"$size\",\"contentType\":\"application/zip\"}")
# PUT to .uploadUrl with the headers in .uploadHeaders, then:
curl -s "$base/Render" -H 'content-type: application/json' -d "{\"inputSha256\":\"$sha\"}"
```

(JSON field names are lowerCamelCase, and `int64` values are strings, as the
Connect JSON codec specifies.) Generated clients for Go, TypeScript, Python
and Kotlin are described under "Clients" in the [README](../README.md#clients);
or generate your own from the proto.

A deployed, private endpoint additionally requires SigV4 (`execute-api`) on
every call; see [packaging.md](packaging.md).

## Configuration

Environment variables; the defaults are the limits above.

| Variable                      | Default          | Meaning |
| ----------------------------- | ---------------- | ------- |
| `PDF_LISTEN`                  | `:8080`          | listen address |
| `PDF_S3_BUCKET`               | unset            | the S3 bucket; unset selects the local directory store. Required on Lambda |
| `PDF_STORE_DIR`               | temp dir         | directory store root (development; nothing expires) |
| `PDF_PUBLIC_URL`              | `http://127.0.0.1` + port | origin the directory store issues URLs against |
| `PDF_PRESIGN_TTL`             | `5m`             | upload and download URL lifetime (at most 5m: the bucket policy refuses older signatures) |
| `PDF_TRUST_REQUEST_CONTEXT`   | on in Lambda, off elsewhere | take the caller from `x-amzn-request-context` (forgeable on a plain server) |
| `PDF_MAX_INPUT_BYTES`         | 25 MiB           | one uploaded input; at most 50 MiB (a larger value stops the process at start) |
| `PDF_MAX_INLINE_BYTES`        | 4 MiB            | RenderInline bundle (at most 4.5 MiB) |
| `PDF_MAX_BUNDLE_BYTES`        | 100 MiB          | bundle after unzipping |
| `PDF_MAX_BUNDLE_FILES`        | 1000             | zip entries |
| `PDF_MAX_MERGE_INPUTS`        | 50               | |
| `PDF_MAX_PAGES`               | 200              | pages per rendered, merged or resized PDF (for a merge, all inputs together) |
| `PDF_MAX_PIXELS`              | 40,000,000       | image pixels |
| `PDF_MAX_OUTPUT_BYTES`        | 100 MiB          | produced PDF |
| `PDF_RENDER_TIMEOUT`          | `25s`            | one render, including the ready wait |
| `PDF_CONVERT_TIMEOUT`         | `26s`            | one whole Convert call, store reads and writes included |
| `PDF_STORE_TIMEOUT`           | `20s`            | one store operation |
| `PDF_MAX_CONCURRENCY`         | 2                | renders at once per process |
| `CHROMIUM_PATH`               | search `PATH`    | Chromium executable |
| `PDF_NO_SANDBOX`              | `false`          | start Chromium with `--no-sandbox` (implied on Lambda) |
| `PDF_CHROMIUM_FLAGS`          | unset            | extra Chromium flags, space separated |
| `PDF_SHARED_BROWSER_CONTEXT`  | `false`          | one browser context for all renders instead of one per render |
| `PDF_FONT_FILES`              | the fonts found | comma-separated TrueType (glyf) files FillForm draws with, in order of preference. Default: Liberation Sans, DejaVu Sans and Droid Sans Fallback from the usual font directories |
| `PDF_PDFTOPPM`, `PDF_CWEBP`   | search `PATH`    | the thumbnail helpers |
| `PDF_LOG_LEVEL`               | `info`           | `debug`, `info`, `warn`, `error` |
| `PDF_TELEMETRY_FLUSH_TIMEOUT` | `2s`             | the longest a call waits for the export of its traces and metrics before the response; the call never fails for it (only with `OTEL_EXPORTER_OTLP_*` set) |
| `OTEL_*`                      | unset            | the OpenTelemetry SDK's own settings; no exporter without `OTEL_EXPORTER_OTLP_ENDPOINT`. See [packaging.md](packaging.md#telemetry) |

A value that does not parse stops the process at start with every problem
listed. API Gateway REST integrations time out at 29 seconds by default; the
render timeout (25 s) and the convert timeout (26 s) are chosen to fit.

### Memory limit

On Lambda the server sets the Go runtime's soft memory limit to 85% of the
function's memory (`AWS_LAMBDA_FUNCTION_MEMORY_SIZE`: 1,825,361,100 bytes at
2048 MB) when it starts, and logs it. A heap that grows towards the limit
makes the collector work harder, where without it Lambda would kill the
process for running out of memory. It is read at start and not set as
`GOMEMLIMIT` in the image, because the function's memory is a setting of each
deployment (`pdf:memorySize`). An explicit `GOMEMLIMIT` in the environment
wins and nothing is set. The limit covers the Go heap only: the Chromium
process of a render uses memory beside it.
