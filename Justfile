# Development commands for pdf

# Disable go.work (parent workspace interferes with standalone module builds)
export GOWORK := "off"

# Format all Go files
fmt:
    golangci-lint fmt ./...

# Build every command (compile check; also builds the Pulumi program in deploy/)
build:
    go build ./...
    cd deploy && go build ./...

# go vet, both modules
vet:
    go vet ./...
    cd deploy && go vet ./...

# Unit tests: no Chromium, no network, no cloud. Includes the Pulumi
# program's mock tests (deploy/).
test:
    go test ./... -coverprofile=coverage.out
    cd deploy && go test ./...

# Run linters. `config verify` first: `run` accepts unknown top-level keys
# silently, so a settings block in the wrong place is otherwise invisible.
lint:
    golangci-lint config verify
    GOTOOLCHAIN=local golangci-lint run ./...
    GOTOOLCHAIN=local golangci-lint run --build-tags integration ./...
    cd deploy && GOTOOLCHAIN=local golangci-lint run ./...

# Integration tests: the real HTTP server with a real Chromium (devbox
# `chromium`) and poppler (`pdftotext`, `pdftoppm`). Renders the fixtures in
# testdata/ and compares text and rasterised pages with the goldens.
#   UPDATE_GOLDEN=1 just integration   rewrites the golden PNGs and text.
# The Chromium sandbox is switched off: CI runners forbid the user
# namespaces it needs, and the page has no network to attack from anyway.
# Set PDF_ENDPOINT (and AWS credentials) to also run the SigV4 tests against
# a deployed endpoint; they are skipped when it is unset.
# The TypeScript, Python and Kotlin clients are run against the same server in
# `clients-integration`, which this recipe ends with.
integration:
    PDF_NO_SANDBOX=1 go test -tags integration -count=1 -timeout 10m ./integration/... ./engine/chromium/...
    hack/clients-integration.sh

# The integration tests inside the built image: the same Chromium, poppler and
# libraries as on Lambda, whatever the host has. CI runs it on an arm64 runner,
# so the image it tests is the Lambda architecture; nothing is pushed. The test
# binaries are built on the host (the image has no Go toolchain) for the
# architecture of the local docker engine, and the repository is mounted
# read-only. The tests point
# fontconfig at the fonts in testdata/fonts themselves, so the goldens do not
# depend on the image's fonts either. Needs docker.
integration-image:
    #!/usr/bin/env bash
    set -euo pipefail
    arch=$(docker version --format '{{{{.Server.Arch}}')
    docker buildx build --platform "linux/$arch" --build-arg VERSION=local --tag pdf:integration --load .
    mkdir -p dist
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -tags integration -o dist/integration.test ./integration
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -tags integration -o dist/chromium.test ./engine/chromium
    run() { docker run --rm --platform "linux/$arch" --entrypoint "/src/dist/$1" \
        -v "$PWD:/src:ro" -w "/src/$2" -e PDF_NO_SANDBOX=1 -e CHROMIUM_PATH=/usr/bin/chromium pdf:integration -test.count=1 -test.timeout=10m; }
    run integration.test integration
    run chromium.test engine/chromium

# Regenerate the synthetic AcroForm templates in testdata/fixtures/forms. The
# output is reproducible byte for byte, so a regenerated file that differs is
# a change to hack/genforms.
fixtures:
    go run ./hack/genforms -out testdata/fixtures/forms

# Run Go vulnerability check
vuln:
    govulncheck ./...

# Scan tracked files for leaked particulars (account ids, ARNs, internal
# hostnames, tokens) — this repo is public and its history cannot be
# unpublished.
leak-canary:
    hack/leak-canary.sh

# Run go mod tidy (both modules)
tidy:
    go mod tidy
    cd deploy && go mod tidy

# Clean build artifacts
clean:
    rm -rf dist/ coverage.out

# Lint the schema (buf STANDARD rules).
proto-lint:
    buf lint

# Breaking-change detection against master. Skipped (with a message) while
# master has no proto yet, and in a checkout that has no master ref.
proto-breaking:
    #!/usr/bin/env bash
    set -euo pipefail
    for ref in master origin/master; do
        if git rev-parse --verify -q "$ref" >/dev/null && git cat-file -e "$ref:proto/truvity/pdf/v1/pdf.proto" 2>/dev/null; then
            buf breaking --against ".git#branch=$ref"
            exit 0
        fi
    done
    echo "no baseline: master has no proto/truvity/pdf/v1/pdf.proto yet, skipping buf breaking"

# Regenerate the Go, TypeScript, Python and Kotlin code from the schema. The
# result is committed.
proto:
    buf generate

# Every directory the generators write to (buf.gen.yaml). Each one holds
# generated files and nothing handwritten.
generated := "gen clients/ts/src/gen clients/python/src/truvity_pdf/gen clients/kotlin/src/gen"

# Fail when the committed generated code (Go and the three clients) is not what
# the schema generates.
proto-drift: proto
    #!/usr/bin/env bash
    set -euo pipefail
    if [ -n "$(git status --porcelain -- {{generated}})" ]; then
        git status --short -- {{generated}} >&2
        echo "generated code differs from what buf generate produces: run 'just proto' and commit" >&2
        exit 1
    fi

# The whole schema gate.
proto-check: proto-lint proto-breaking proto-drift

# The client libraries: build, type-check and smoke-test each one, and leave
# the artifacts in dist/clients (npm tarball, Python wheel and sdist, Kotlin
# jars). They are published from a tag by .github/workflows/release.yaml. With
# a version (`just clients 1.2.3`) the artifacts are stamped with it, which
# edits package.json, pyproject.toml and the lockfiles: the release workflow
# does that on a checkout it throws away. `just integration` also runs them
# against a local server.
clients version="": (clients-ts version) (clients-python version) (clients-kotlin version)

# @truvity/pdf: tsc to ESM and types, the smoke test, an npm tarball.
clients-ts version="":
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p dist/clients
    cd clients/ts
    npm ci --silent
    if [ -n "{{version}}" ]; then npm version "{{version}}" --no-git-tag-version --allow-same-version >/dev/null; fi
    npm test
    npm pack --silent --pack-destination ../../dist/clients

# truvity-pdf: the tests, a wheel and an sdist, and an import from the wheel alone.
clients-python version="":
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p dist/clients
    cd clients/python
    if [ -n "{{version}}" ]; then uv version "{{version}}" >/dev/null; fi
    uv run pytest -q
    rm -f ../../dist/clients/truvity_pdf-*
    uv build --out-dir ../../dist/clients
    uv run --isolated --no-project --with ../../dist/clients/truvity_pdf-*.whl python -c 'import truvity_pdf; print("wheel imports:", truvity_pdf.__version__)'

# com.truvity:pdf: compile, the smoke test, the jar and the sources jar.
clients-kotlin version="":
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p dist/clients
    cd clients/kotlin
    rm -rf build/libs
    gradle --no-daemon build {{ if version != "" { "-PreleaseVersion=" + version } else { "" } }}
    cp build/libs/*.jar ../../dist/clients/

# The clients against a local pdf-server (also part of `integration`).
clients-integration:
    hack/clients-integration.sh

# Everything CI runs on a pull request, minus `integration` (which needs
# Chromium and runs as its own job) and `snapshot`.
check: build vet lint test leak-canary proto-check

# Build the container image locally (no push): Chromium, fonts, the AWS Lambda
# Web Adapter and pdf-server, for linux/arm64 as on Lambda. Needs docker.
image:
    docker buildx build --platform linux/arm64 --build-arg VERSION=local --tag pdf:local --load .

# Build a snapshot release locally (no push, no tag): the server archives.
snapshot:
    goreleaser release --snapshot --clean
