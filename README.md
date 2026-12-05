# pdf

[![CI](https://github.com/truvity/pdf/actions/workflows/ci.yaml/badge.svg)](https://github.com/truvity/pdf/actions/workflows/ci.yaml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

A small, stateless, offline HTML-to-PDF renderer: Chromium prints an HTML
bundle, pdfcpu converts images and merges documents, and a ConnectRPC API
(unary calls over HTTP/1.1) puts both behind one `net/http` server that runs
locally, in a container, or as an AWS Lambda behind the AWS Lambda Web Adapter
and an API Gateway REST API. Documents move through pre-signed URLs of the
service's own S3 bucket, never through the API, and every object is named by a
hash of its content, so every call is idempotent.

| What                        | Where                                                          |
| --------------------------- | -------------------------------------------------------------- |
| `pdf-server` (net/http)     | `pdf-server_<version>_<os>_<arch>.tar.gz`, GitHub release      |
| Container image (Lambda)    | built from `Dockerfile` (`just image`); published by the release process, not from here |
| API schema                  | `proto/truvity/pdf/v1/pdf.proto` (ConnectRPC, buf)             |
| Go packages                 | `github.com/truvity/pdf/...` (`engine`, `toolbox`, `storage`, `api`, ...) |
| Pulumi program              | `deploy/` (separate Go module, not published)                  |

## Who it is for

Teams that need to turn their own HTML into PDF inside their own network,
without sending documents to a third-party service and without giving a
browser the run of the network. It assumes you can run a Linux process with
Chromium (locally via devbox, in a container, or as the container image on
Lambda) and an S3 bucket for the deployed form.

It deliberately does not install Chromium for you, has no accounts or queues,
keeps documents for a day at most, and does not render pages from the
internet: the page being printed can reach nothing but its own bundle.

## The model

Three nouns:

- **Input**: bytes you upload, named by their SHA-256: an HTML document or a
  zip bundle (`index.html` plus assets), an image, or a PDF. You register one
  with `CreateInput` and PUT it to the pre-signed URL it returns.
- **Operation**: `Render` (bundle to PDF with an offline Chromium), `Convert`
  (image to PDF, or resize a PDF to A4 or Letter) and `Merge`, `FillForm`
  (fill and optionally flatten AcroForm fields, with fonts embedded for Latin,
  Cyrillic, Greek and CJK), `Thumbnail` (a page as PNG or WebP) and `Inspect`
  (pages, form fields, encryption), plus `RenderInline` for a small bundle
  sent in the request.
- **Output**: a PDF (or, for `Thumbnail`, an image) stored under a hash derived from the operation, the
  inputs, the options and the renderer version. The response carries a
  pre-signed download URL. Asking again for the same thing returns the same
  output without doing the work.

The API is the Connect service `truvity.pdf.v1.PdfService`
([proto](proto/truvity/pdf/v1/pdf.proto)): unary calls over HTTP/1.1, JSON or
binary protobuf. The service's only network I/O is its own bucket.

## Install and a worked example

Download a release (pin the version you tested; this is the shape, not a
version to copy):

```bash
VERSION=1.2.3   # replace with the release you intend to run
curl -fsSLO "https://github.com/truvity/pdf/releases/download/v${VERSION}/pdf-server_${VERSION}_linux_amd64.tar.gz"
tar -xzf "pdf-server_${VERSION}_linux_amd64.tar.gz" pdf-server
```

Run it next to a Chromium. With no bucket configured it keeps objects in a
temporary directory and signs its own URLs, so this runs without any cloud:

```bash
CHROMIUM_PATH=/usr/bin/chromium PDF_LISTEN=127.0.0.1:8080 ./pdf-server &

base=http://127.0.0.1:8080/truvity.pdf.v1.PdfService
url=$(curl -s "$base/RenderInline" -H 'content-type: application/json' \
  -d "{\"bundle\": \"$(printf '<!doctype html><h1>Hello</h1><p>Привет, Γειά σου, 你好</p>' | base64 -w0)\"}" \
  | jq -r .output.downloadUrl)
curl -s "$url" -o hello.pdf
```

Larger bundles are uploaded first (`CreateInput`, then a PUT to the URL it
returns) and rendered by hash. The full reference, with the upload example, is
in [docs/api.md](docs/api.md). The generated clients below speak this API in
Go, TypeScript, Python and Kotlin; or generate your own from the proto.

## Clients

One schema (`proto/truvity/pdf/v1/pdf.proto`), four clients, all generated from
it and committed (`just proto` regenerates them, `just proto-drift` fails when
they are stale). `VERSION` below is a release without the `v`, for example
`1.2.3`.

| Language   | Package                              | Where it comes from                               | Token needed |
| ---------- | ------------------------------------ | ------------------------------------------------- | ------------ |
| Go         | `github.com/truvity/pdf`             | the module itself                                 | no           |
| Python     | `truvity-pdf`                        | a wheel attached to the GitHub release            | no           |
| TypeScript | `@truvity/pdf`                       | GitHub Packages (npm)                             | **yes**      |
| Kotlin/JVM | `com.truvity:pdf`                    | GitHub Packages (Maven)                           | **yes**      |

> **A token is needed for the npm and Maven packages, although they are
> public.** GitHub Packages asks for authentication on every install, even for
> a public package: you need a GitHub account and a **classic personal access
> token with `read:packages`** (fine-grained tokens cannot read packages).
> This holds for anyone outside the organisation too, partners and customers
> included. It is temporary: GitHub Packages is a stopgap, and the packages
> will move to npmjs, PyPI and Maven Central, where none of this is needed.
> Python (the release assets) and Go need no token.

### Go

```bash
go get github.com/truvity/pdf@vVERSION
```

```go
import (
    pdfv1 "github.com/truvity/pdf/gen/truvity/pdf/v1"
    "github.com/truvity/pdf/gen/truvity/pdf/v1/pdfv1connect"
)

client := pdfv1connect.NewPdfServiceClient(http.DefaultClient, "http://127.0.0.1:8080")
resp, err := client.RenderInline(ctx, connect.NewRequest(&pdfv1.RenderInlineRequest{Bundle: html}))
```

### TypeScript (`@truvity/pdf`)

Point the `@truvity` scope at GitHub Packages and give npm your token, in the
project's or your home `.npmrc`:

```ini
@truvity:registry=https://npm.pkg.github.com
//npm.pkg.github.com/:_authToken=${NODE_AUTH_TOKEN}
```

```bash
export NODE_AUTH_TOKEN=<your token>   # a classic token with read:packages
npm install @truvity/pdf @connectrpc/connect @connectrpc/connect-node
```

```ts
import { create } from "@bufbuild/protobuf";
import { createConnectTransport } from "@connectrpc/connect-node";
import { createPdfClient, RenderInlineRequestSchema } from "@truvity/pdf";

const pdf = createPdfClient(
  createConnectTransport({ baseUrl: "http://127.0.0.1:8080", httpVersion: "1.1" }),
);
const { output } = await pdf.renderInline(
  create(RenderInlineRequestSchema, { bundle: new TextEncoder().encode("<h1>Hello</h1>") }),
);
```

It is ESM with types, for Connect-ES v2 (`@bufbuild/protobuf` 2.x,
`@connectrpc/connect` 2.x). In a browser use `@connectrpc/connect-web`.

### Python (`truvity-pdf`)

The wheel and the sdist are attached to each
[GitHub release](https://github.com/truvity/pdf/releases); install by URL, no
token:

```bash
pip install https://github.com/truvity/pdf/releases/download/vVERSION/truvity_pdf-VERSION-py3-none-any.whl
```

```python
from truvity_pdf import PdfClient, pdf_pb2

with PdfClient("http://127.0.0.1:8080") as pdf:
    out = pdf.render_inline(pdf_pb2.RenderInlineRequest(bundle=b"<h1>Hello</h1>")).output
```

It is the protobuf messages plus a small `httpx` client (`PdfClient`, and
`AsyncPdfClient`); Python 3.10 or newer.

### Kotlin / JVM (`com.truvity:pdf`)

Add the repository with your GitHub user name and token (in
`~/.gradle/gradle.properties`: `gpr.user=...`, `gpr.token=...`) to
`build.gradle.kts`:

```kotlin
repositories {
    mavenCentral()
    maven {
        url = uri("https://maven.pkg.github.com/truvity/pdf")
        credentials {
            username = providers.gradleProperty("gpr.user").orNull
            password = providers.gradleProperty("gpr.token").orNull
        }
    }
}

dependencies {
    implementation("com.truvity:pdf:VERSION")
}
```

```kotlin
val pdf = PdfClients.create("http://127.0.0.1:8080")   // com.truvity.pdf.PdfClients
val response = pdf.renderInline(renderInlineRequest { bundle = ByteString.copyFromUtf8("<h1>Hello</h1>") })
```

It brings connect-kotlin 0.7.4 (OkHttp) and protobuf-java 3.25.3, the versions
this service's own consumers use; the classes are in package `truvity.pdf.v1`.

### CI consumers

In **GitHub Actions** the job's own `GITHUB_TOKEN` is enough, with
`packages: read`:

```yaml
permissions:
  contents: read
  packages: read

steps:
  - uses: actions/setup-node@<sha>      # pin by commit SHA
    with:
      node-version: "24"
      registry-url: https://npm.pkg.github.com
      scope: "@truvity"
  - run: npm ci
    env:
      NODE_AUTH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
```

`setup-node` writes the `.npmrc` for you; if you keep your own, this is the
line (the token comes from the environment, never from the file):

```ini
//npm.pkg.github.com/:_authToken=${NODE_AUTH_TOKEN}
```

For **Gradle**, read the credentials from the environment:

```kotlin
maven {
    url = uri("https://maven.pkg.github.com/truvity/pdf")
    credentials {
        username = System.getenv("GITHUB_ACTOR")
        password = System.getenv("GITHUB_TOKEN")
    }
}
```

and pass `GITHUB_ACTOR: ${{ github.actor }}` and
`GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}` to the step that runs Gradle.

A workflow in a **repository of another organisation** can read the package
with its own `GITHUB_TOKEN` only after the package grants that repository
access (package settings, "Manage Actions access"). Without that grant, use a
personal access token with `read:packages`, held as a secret.

## Security model

- **Offline renderer.** Every request the page makes is intercepted through
  the DevTools Fetch domain. Only the bundle's own files (virtual origin
  `https://bundle.pdf.invalid`) and `data:` URLs are fulfilled; everything
  else, including `fetch()`, XHR, WebSocket, navigation and popups, is failed
  and counted. The count and up to ten blocked hosts are returned in the
  response (`stats`). As defence in depth, Chromium starts with a black-hole
  proxy and a host resolver that resolves nothing.
- **Bounded.** Caps on input, bundle, output and inline size, zip entries,
  decompressed size, image pixels, merge inputs, pages and render time.
  Scripts are time-boxed by the render timeout; a runaway script costs one
  request, after which the browser is replaced.
- **Hashes and pre-signed URLs only.** Callers name objects by SHA-256, never
  by path or URL, and cannot name another caller's objects (keys carry a hash
  of the caller's principal). A pre-signed upload URL accepts exactly the bytes
  whose length and SHA-256 it was issued for; URLs live five minutes. The
  service makes no outbound request other than to its own bucket (and, when
  telemetry is on, to the OTLP extension on loopback, which holds the
  credential).
- **A locked-down bucket.** Public access blocked, SSE-KMS with a dedicated
  key only the function role (through S3) and break-glass can use, no
  versioning, a one-day lifecycle, and a bucket policy that denies plain HTTP,
  unsigned object access and every principal but the function role and
  break-glass.
- **No content in telemetry.** One JSON log line per call (OpenTelemetry log
  data model, on stderr) and OpenTelemetry traces and metrics, all through one
  attribute allowlist: method, outcome, caller hash, sizes, page count,
  durations. Never bodies, HTML, field names or values, hashes of content,
  keys or URLs ([packaging.md](docs/packaging.md#telemetry)).
- **Typed errors.** Connect codes mapped from the service's own
  (`InvalidInput`, `NotFound`, `TooLarge`, `Timeout`, ...), with a request id;
  internal causes never reach the caller.
- **Private by deployment.** The Pulumi program creates a `PRIVATE` API
  Gateway REST API whose resource policy allows only configured IAM roles
  through configured VPC endpoints, and requires SigV4 on every method.

## Consumers

None yet. This repository is new; consumers are listed here when they adopt
it, by repository and surface (HTTP API or Go module), never by version.

## Neighbours

- [truvity/ci-workflows](https://github.com/truvity/ci-workflows): the shared
  CI, release and auto-release workflows this repository calls.
- [truvity/policy](https://github.com/truvity/policy): the component contract
  (C1-C13) this repository is judged against.
- [pdfcpu](https://github.com/pdfcpu/pdfcpu) and
  [chromedp](https://github.com/chromedp/chromedp): the libraries doing the
  PDF and browser work.

## Documentation

- [docs/api.md](docs/api.md): the PdfService, the upload and download flow,
  error codes, limits and every environment variable.
- [docs/packaging.md](docs/packaging.md): the container image, the Lambda Web
  Adapter, the bucket and its policies, the Pulumi program's configuration and
  what is not yet verified.
- [proto/truvity/pdf/v1/pdf.proto](proto/truvity/pdf/v1/pdf.proto): the schema.

## The rule that makes this repository public

This repository is public, and its history cannot be unpublished. Nothing
that belongs to a particular estate (account ids, ARNs, internal hostnames,
tokens, registry hosts) is ever committed: every such value is an input
(environment variable or Pulumi stack configuration) with no default.
`hack/leak-canary.sh` scans every tracked file for those shapes and is part
of `just check`, so CI fails on a leak.

## Status

Working and tested locally: the offline Chromium renderer, the image and PDF
toolbox, the Connect API, the upload, render and download flow against the
local directory store, the S3 store against a fake S3 on a loopback port, and
the Pulumi program (unit-tested with mocks, including the policy documents;
never previewed or applied from this repository).

Not verified: the container image on a real Lambda (Chromium flags, fonts,
cold start), the Lambda Web Adapter with API Gateway's binary encoding, the S3
store and the bucket and key policies against real AWS, and a deployed
private API Gateway domain. The SigV4 integration tests exist and run when
`PDF_ENDPOINT` is set. See [docs/packaging.md](docs/packaging.md).

## Development

```bash
devbox shell        # pinned Go, golangci-lint, goreleaser, Chromium, poppler
just check          # build, vet, lint, test (both modules), leak-canary, buf lint/breaking/drift
just integration    # real Chromium: text, geometry, goldens, offline proofs, the whole flow; then each client against a local server
just proto          # regenerate the Go, TypeScript, Python and Kotlin code from the schema (committed)
just clients        # build and smoke-test the three client libraries into dist/clients
just image          # build the container image locally (needs docker; pushes nothing)
just integration-image  # build the image and run the integration tests inside it
just snapshot       # goreleaser snapshot of the server archives
```

Goldens: `UPDATE_GOLDEN=1 just integration` rewrites the expected page
rasters under `testdata/golden/`; review the PNG diff before committing. They
do not depend on the machine's fonts: the integration tests point fontconfig
at the fonts in `testdata/fonts/` (Liberation Sans, a Droid Sans Fallback
subset; licences beside them) with hinting off, and the report fixture embeds
its own web fonts, so a laptop, CI and the image render the same pixels.
`UPDATE_GOLDEN=1 go test ./...` in `deploy/` rewrites the resource-list
goldens. To exercise a deployed endpoint, set `PDF_ENDPOINT` (and AWS
credentials in the environment) before `just integration`; those tests are
skipped otherwise.

## Releasing

Releases are cut from `CHANGELOG.md` headings and `v*` tags through the
shared release workflow (`.goreleaser.yaml`: the server archives and
checksums; the container image is built from the `Dockerfile`). The same tag
publishes the client libraries (`.github/workflows/release.yaml`): npm and
Maven to GitHub Packages for now, the Python wheel and sdist as release
assets. Auto-release is armed only when the repository
variables `AUTO_RELEASE` and `ACCESS_ROSTER_ISSUER` are set; patch releases
then follow merged dependency bumps, and minors and majors are always manual.

## Licence

MIT, see [LICENSE](LICENSE).
