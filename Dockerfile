# The deployed form of the service: a container image for AWS Lambda, running
# pdf-server behind the AWS Lambda Web Adapter (LWA). The adapter turns API
# Gateway invocations into plain HTTP requests to the server on :8080, so the
# server is an ordinary net/http program and runs the same everywhere else.
#
# Debian rather than Amazon Linux: Amazon Linux 2023 has no Chromium package.
# The Runtime Interface Client ships with LWA, so a non-AWS base image works.
#
# Build (no push):  just image
#   docker buildx build --platform linux/arm64 -t pdf:local .
#
# NOT YET RUN ON A REAL LAMBDA: the Chromium flags, fonts and cold start are
# expectations (docs/packaging.md).
#
# Base images are pinned as tag@digest and Renovate keeps both current
# (renovate.json sets pinDigests). The LWA digest is not filled in here: it
# lives on public.ecr.aws, which the offline authoring of this repository did
# not query; Renovate's first run adds it, or run `docker buildx imagetools
# inspect` on the tag and paste the digest before the first release.

FROM public.ecr.aws/awsguru/aws-lambda-adapter:1.1.0@sha256:17cfd08eff1dfea3f6a9a1e9c65fdac80aa4919b6085e746615530f43f57d2f1 AS lwa

# The OTLP Lambda extension (truvity/observability, otlp-lambda): a small
# external extension that listens on 127.0.0.1:4318, trades the function role's
# identity for a token and forwards the SDK's OTLP to the telemetry door
# (docs/packaging.md, "Telemetry"). The zip is fetched from the release, which
# is public, and checked against the release's own checksums.txt; nothing is
# built here. Renovate bumps the version (renovate.json); the arm64 asset
# matches the Lambda architecture the stack sets.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS otlp
# renovate: datasource=github-releases depName=truvity/observability
ARG OTLP_LAMBDA_VERSION=0.118.3
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl unzip \
 && rm -rf /var/lib/apt/lists/*
WORKDIR /otlp
RUN set -eu; \
    base="https://github.com/truvity/observability/releases/download/v${OTLP_LAMBDA_VERSION}"; \
    zip="otlp-lambda-layer_${OTLP_LAMBDA_VERSION}_linux_arm64.zip"; \
    curl -fsSL --retry 3 -o "${zip}" "${base}/${zip}"; \
    curl -fsSL --retry 3 -o checksums.txt "${base}/checksums.txt"; \
    grep -F "  ${zip}" checksums.txt > expected.txt; \
    test "$(wc -l < expected.txt)" -eq 1; \
    sha256sum -c expected.txt; \
    unzip -q "${zip}" -d layer; \
    test -f layer/extensions/otlp-lambda; \
    mkdir -p /out/extensions; \
    cp layer/extensions/* /out/extensions/; \
    chmod 0755 /out/extensions/*

FROM golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ENV CGO_ENABLED=0 GOEXPERIMENT=jsonv2
RUN go build -trimpath \
      -ldflags "-s -w -X github.com/truvity/pdf/internal/app.Version=${VERSION}" \
      -o /out/pdf-server ./cmd/pdf-server

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates chromium fonts-dejavu-core fonts-noto-core fonts-noto-cjk \
      fonts-liberation fonts-droid-fallback poppler-utils webp \
 && rm -rf /var/lib/apt/lists/*

COPY --from=lwa /lambda-adapter /opt/extensions/lambda-adapter
COPY --from=otlp /out/extensions/ /opt/extensions/
COPY --from=build /out/pdf-server /usr/local/bin/pdf-server

# Lambda's filesystem is read-only except /tmp: Chromium's profile and caches
# go there.
ENV HOME=/tmp \
    XDG_CACHE_HOME=/tmp/.cache \
    XDG_CONFIG_HOME=/tmp/.config \
    CHROMIUM_PATH=/usr/bin/chromium \
    PDF_LISTEN=:8080 \
    AWS_LWA_PORT=8080 \
    AWS_LWA_READINESS_CHECK_PATH=/healthz \
    AWS_LWA_INVOKE_MODE=buffered

# The OTLP extension is configured by the deployment (OTLP_LAMBDA_* for the
# extension, OTEL_* for the SDK); with none of it set the server exports
# nothing and the extension has nothing to forward (docs/packaging.md).
#
# PDF_S3_BUCKET is set by the deployment; the server refuses to start on
# Lambda without it.
ENTRYPOINT ["/usr/local/bin/pdf-server"]
