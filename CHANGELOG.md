# Changelog

Release notes are written per tag, newest first.

## Unreleased

- Convert: `ConvertOptions.image_layout` (`ImageLayout`) selects the page
  layout of `CONVERT_KIND_IMAGE_TO_PDF`. `IMAGE_LAYOUT_FIT_PAGE` is the
  default and the behaviour until now. `IMAGE_LAYOUT_WIDTH_FIT` is the layout
  of an existing consumer converter: a page 595 pt wide with a 20 pt margin,
  the image scaled to the content width and top-aligned, the page as tall as
  the image needs (at least 842 pt), and at most 14400 pt, above which the
  image is scaled down and centred. The layout is part of the output's key,
  so two layouts of one input never share a stored result. The new field is
  backward compatible; the generated clients are regenerated.
  The layout applies to images only: PDF `RESIZE` stays fit-into-A4 (or
  Letter), which differs from a fixed-width converter for Letter, landscape
  and tall pages (documented in `docs/api.md`).
- `PDF_MAX_PAGES` is enforced on Merge (all inputs together) and on Convert
  `CONVERT_KIND_RESIZE`, not only on Render. `toolbox.Resize` and
  `toolbox.Merge` take a `PDFLimits` argument.
- Convert has its own deadline, `PDF_CONVERT_TIMEOUT` (default 26 s), below
  the 29 s at which Lambda and API Gateway give up: a call that overruns it
  fails with `deadline_exceeded` (`Timeout`) and is logged and counted.
- On Lambda the Go runtime's soft memory limit is set at start to 85% of the
  function's memory, so the collector works harder instead of Lambda killing
  the process; an explicit `GOMEMLIMIT` wins.
- `PDF_MAX_INPUT_BYTES` may be raised to 50 MiB; a larger value is refused at
  start. The default stays 25 MiB until the large-input measurement passes.
- Harden the Pulumi program before its first deploy (`deploy/`):
  `pdf:keyAlias` sets the KMS alias (default `alias/<name>`); every taggable
  resource carries `project=platform`, `pdf:tags` adds to it and a `project`
  tag cannot be emptied; `pdf:timeoutSeconds` defaults to 29 and is refused
  above 29 (the API Gateway REST integration limit), and the integration
  timeout follows it; `pdf:ephemeralStorageMb` sets `/tmp` (default 2048, from
  the documented input, bundle and output limits plus a Chromium profile per
  concurrent render); `pdf:imageUri` must be pinned by digest;
  `pdf:reservedConcurrency` caps the function (default 5, `-1` for none);
  `configHash` covers the routes, the integration, the binary media types and
  the resource policy, so any API change redeploys the stage;
  `pdf:breakGlassArns` entries must be IAM role ARNs, and the lock-out risk
  (no account-root statement in the bucket and key policies) is documented.
  Changed defaults: timeout 60 s to 29 s, `/tmp` 512 MB to 2048 MB, reserved
  concurrency none to 5; an existing stack must set a digest-pinned image.
- CI builds the container image (arm64, no push) and runs
  `just integration-image` on a native arm64 runner. The Dockerfile's stale
  note about an unpinned Lambda Web Adapter digest is removed.
- Build with Go 1.27.4 (toolchain, devbox, image builder), which carries the
  fixes for the standard-library advisories `govulncheck` reported against
  1.27.0; golangci-lint moves to 2.15.0, the first release built with it.
  The README's Go install line names a release (`@vVERSION`) instead of
  `@latest`, and every `renovate.json` rule has a description.
- Add client libraries, generated from the schema and committed: Go (the
  generated code moved from `internal/gen` to `gen/truvity/pdf/v1`, so it can
  be imported), TypeScript `@truvity/pdf` (Connect-ES v2), Python
  `truvity-pdf` (messages and an `httpx` client) and Kotlin
  `com.truvity:pdf` (connect-kotlin 0.7.4, protobuf 3.25.3). A `v*` tag
  publishes npm and Maven to GitHub Packages (temporary; a token with
  `read:packages` is needed to install, although the packages are public) and
  attaches the Python wheel and sdist, the npm tarball and the jars to the
  release. `just clients` builds them; `just proto-drift` covers all
  generated code; `just integration` runs each client against a local server.
- The OTLP Lambda extension in the image is 0.118.3, which maps the log fields
  `severity_text`, `severity_number`, `body` and `attributes` to the OTLP data
  model (`level`, `msg` and `time` are still accepted).
- Integration goldens no longer depend on the host's fonts: the tests point
  fontconfig at committed fonts (Liberation Sans, OFL; a subset of Droid Sans
  Fallback, Apache-2.0) with fixed rendering settings, and FillForm uses them.
  `just integration-image` runs the integration tests inside the built image.
  `toolbox.Font.SubsetKeeping` keeps chosen tables in a subset.
- Add telemetry: OpenTelemetry traces
  (otelconnect plus spans for storage, browser launch, render, convert,
  merge, fill, thumbnail, inspect), metrics (`pdf.requests`,
  `pdf.render.duration`, `pdf.pages`, `pdf.cache.hits`,
  `pdf.chromium.starts`, `pdf.chromium.failures`; counters start at zero) and
  JSON logs in the OpenTelemetry log data model on stderr, configured by
  `OTEL_*` only, behind one attribute allowlist, with a bounded flush at the
  end of each call (`PDF_TELEMETRY_FLUSH_TIMEOUT`). The log line's field names
  change (`rpc.method`, `pdf.duration_ms`, ...).
- The image carries the OTLP Lambda extension (verified against the release
  checksums); the Pulumi program gains optional `pdf:telemetry`
  (`sts:GetWebIdentityToken` pinned to the audience) and `pdf:accessLogs`
  (path and status only).
- Add `FillForm`: fill AcroForm text fields, check boxes, radio groups and
  combo boxes of an uploaded PDF, with fonts embedded for Latin, Cyrillic,
  Greek and CJK values, optionally flattened.
- Add `Thumbnail` (PNG or WebP of one page, with poppler) and `Inspect` (page
  count and sizes, form fields, encrypted flag).
- The image gains poppler-utils, webp, fonts-liberation and
  fonts-droid-fallback; `PDF_FONT_FILES`, `PDF_PDFTOPPM` and `PDF_CWEBP`.
- Outputs are served with the content type of their bytes (PDF, PNG, WebP).
- Bucket policy: the five-minute signature-age limit now binds every pre-signed
  request, including URLs signed by the function role (no principal
  exemption); header-signed requests are refused unless from the function
  role or break-glass; the optional VPC endpoint condition applies to
  pre-signed requests only. The presigner caps `X-Amz-Expires` at 300 s.
- Pin the Dockerfile base images by digest; Renovate keeps them current.

## v0.1.0

First release (hand-cut: the heading exists before the tag because the
component contract requires a version heading).

- Add the HTML-to-PDF renderer: an offline Chromium engine (every request
  intercepted; only the bundle and `data:` URLs are served), with caps on
  input size, pages and time, a ready signal, and print options.
- Add the pdfcpu toolbox: image to PDF (PNG, JPEG, WebP; EXIF orientation),
  resize to A4 or Letter, merge.
- Add the API: the ConnectRPC service `truvity.pdf.v1.PdfService` (unary calls
  over HTTP/1.1, JSON or binary protobuf; schema checked and generated with
  buf, generated code committed) with `CreateInput`, `Render`, `RenderInline`,
  `Convert` and `Merge`, plus `GET /healthz`. Documents never travel in the API:
  inputs are uploaded and outputs downloaded through pre-signed URLs of the
  service's own S3 bucket. Objects are named by content-derived hashes
  (`in/<caller>/<sha256>`, `out/<caller>/<sha256 of the derivation>`), so every
  call is idempotent and a repeated render returns the stored output. Typed
  errors map to Connect codes; no request content is logged.
- Add storage behind an interface: S3 (conditional writes, pre-signed URLs
  bound to size and SHA-256) and a local directory store that signs its own
  URLs, for development and tests.
- Add the `pdf-server` binary and a container image definition (`Dockerfile`,
  `just image`): pdf-server and Chromium behind the AWS Lambda Web Adapter. No
  image is published from this repository.
- Add the Pulumi program in `deploy/`: the image Lambda with its role and
  logs; a private bucket (public access blocked, SSE-KMS with a dedicated key,
  no versioning, one-day lifecycle, deny-based bucket policy); a private REST
  API whose resource policy admits configured roles through configured VPC
  endpoints; an optional private custom domain.
