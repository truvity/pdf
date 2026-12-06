# Packaging and deployment

## What is deployed

A **container image** running on AWS Lambda (arm64), with `pdf-server` behind
the [AWS Lambda Web Adapter](https://github.com/awslabs/aws-lambda-web-adapter)
(LWA). LWA runs as a Lambda extension: it receives the API Gateway invocation
and replays it as an ordinary HTTP/1.1 request to `pdf-server` on `:8080`
(readiness: `GET /healthz`), then turns the HTTP response back into the
invocation result. The server is therefore a plain `net/http` program, the
same binary runs locally and in containers, and no Lambda-specific code lives
in this repository. LWA also forwards the API Gateway request context in the
`x-amzn-request-context` header, which is how the service learns who is
calling (see [api.md](api.md)).

The image is the one place a **container** is chosen over the usual zip
artifact (named exception: "Chromium renderer"): Chromium and its fonts and
libraries are too large and too distro-dependent to ship as a function zip
with any confidence, and a container image sidesteps the zip size limits and
the extract-at-cold-start dance entirely.

```text
Dockerfile
  public.ecr.aws/awsguru/aws-lambda-adapter:<pinned>   -> /opt/extensions/lambda-adapter
  truvity/observability otlp-lambda-layer (arm64 zip,
    SHA-256 checked against the release checksums.txt)  -> /opt/extensions/otlp-lambda
  golang builder                                      -> /usr/local/bin/pdf-server
  debian slim + chromium + fonts (Noto, Noto CJK, DejaVu)
```

Debian rather than Amazon Linux: Amazon Linux 2023 has no Chromium package.
LWA ships the Runtime Interface Client, so a non-AWS base image works.

`just image` builds it locally (`docker buildx build --platform linux/arm64`,
no push). CI builds the image on every pull request, on a native arm64 runner
(no emulation), and runs `just integration-image` against it; nothing is
pushed. **This repository publishes no image.** Where the image is pushed,
what it is called and how it is scanned are decisions of the release process;
pin the base images by digest before the first release.

> **Not yet verified on a real Lambda.** The server, the offline guarantees
> and the whole upload, render, download flow are integration-tested against a
> desktop Chromium and the local directory store; the S3 store is tested
> against a fake S3 on a loopback port. Nobody has yet run the image on
> Lambda: library availability, fonts, the Chromium flag set (`--no-zygote
> --single-process` and software GL are added when `AWS_LAMBDA_FUNCTION_NAME`
> is set), `/tmp` use and cold-start time are expectations. Treat the first
> deployment as the test.

## Alternative: a zip

Not built or shipped from here. A function zip would need `pdf-server` as
`bootstrap` (it already speaks LWA's HTTP model; add LWA as a layer and set
`AWS_LAMBDA_EXEC_WRAPPER=/opt/bootstrap`) plus a Chromium delivered in a layer
(for example an arm64 build of the `@sparticuz/chromium` pack, extracted to
`/tmp` at cold start, with `LD_LIBRARY_PATH`, fonts and `HOME` set) and
`CHROMIUM_PATH` pointing at it. It trades image handling for a cold-start
extraction and a 250 MB unzipped limit across function and layers. The release
archives (`pdf-server_<version>_<os>_<arch>.tar.gz`) carry the server for
that route and for local and Kubernetes use.

## Storage

The service keeps its inputs and outputs in one S3 bucket (`PDF_S3_BUCKET`)
and hands clients pre-signed URLs for it, so request bodies stay tiny and the
body limits of Lambda (6 MB) and API Gateway (10 MB) never apply to documents.
Locally, with no bucket, it uses a directory and signs its own URLs, served
under `/v1/objects/`; that store never expires anything.

## Telemetry

The server uses the OpenTelemetry Go SDK directly. It is configured only
through `OTEL_*` variables, puts every attribute through one allowlist, starts
its counters at zero and flushes for at most 2 s at the end of a request. The
code is the `telemetry` package.

**Configuration is the standard `OTEL_*` environment and nothing else.** With
no `OTEL_EXPORTER_OTLP_ENDPOINT` (or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` /
`..._METRICS_ENDPOINT`) there is no exporter: the service still logs and
still starts spans (so log lines carry trace ids), and exports nothing.
Only OTLP over HTTP with protobuf bodies is built in: another
`OTEL_EXPORTER_OTLP_PROTOCOL` is logged and leaves that signal without an
exporter, and `OTEL_SDK_DISABLED=true`, `OTEL_TRACES_EXPORTER=none` and
`OTEL_METRICS_EXPORTER=none` are honoured. Export is best effort. At the end of
each call, before the response is written (the sandbox may freeze as soon as it
is sent), the server flushes traces and metrics and waits at most
`PDF_TELEMETRY_FLUSH_TIMEOUT` (default 2 s); a slow or failing export never
fails the call, and an SDK error is logged as a fixed message with no error
text (at most one per 30 s).

| Setting | Value here |
| --- | --- |
| `service.name` | `pdf` (`OTEL_SERVICE_NAME` overrides) |
| `service.version` | the release (`-X ...app.Version`) |
| `service.instance.id` | `AWS_LAMBDA_LOG_STREAM_NAME` (one per execution environment), else the host name |
| `deployment.environment.name` | from `OTEL_RESOURCE_ATTRIBUTES`; the Pulumi program sets it from `pdf:telemetry.environment` |
| sampler | parent-based; roots at ratio 0.1 unless `OTEL_TRACES_SAMPLER` is set |
| propagation | W3C Trace Context only (`traceparent`, `tracestate`); no baggage |

**Spans.** The Connect interceptor (otelconnect, trusting the caller's trace
context) makes the server span `truvity.pdf.v1.PdfService/<Method>`; children
are `storage.get`, `storage.put`, `chromium.launch` (`pdf.chromium.kind` =
`cold` or `warm`), `render`, `convert`, `merge`, `fill`, `thumbnail` and
`inspect`.

**Metrics** (no gauges; every counter an alert may read starts at zero for
every method and outcome before the first call):

| Name | Kind | Attributes |
| --- | --- | --- |
| `pdf.requests` | counter | `rpc.method`, `pdf.outcome` = `ok`, `rejected` (the caller's mistake or giving up), `not_found`, `error` (only this one is a failure) |
| `pdf.render.duration` | histogram, seconds | `rpc.method` |
| `pdf.pages` | histogram | `rpc.method` |
| `pdf.cache.hits` | counter | `rpc.method` |
| `pdf.chromium.starts` | counter | `pdf.chromium.kind` = `cold`, `warm` |
| `pdf.chromium.failures` | counter | none |

**One attribute allowlist** (`telemetry/allow.go`) is applied before anything
leaves the process: to spans (an exporter wrapper, which also drops the status
description, free text), to metrics (a view that keeps only `rpc.method`,
`pdf.outcome` and `pdf.chromium.kind`: bounded cardinality) and to log lines
(the log handler). Allowed: `rpc.method`, `rpc.system.name`,
`rpc.response.status_code`, `error.type`, `pdf.outcome`, `pdf.error_code`,
`pdf.caller` (the 16-hex hash of the caller, never the principal),
`pdf.page_count`, `pdf.bytes.in`, `pdf.bytes.out`, `pdf.cache_hit`,
`pdf.cold_start`, `pdf.duration_ms`, `pdf.chromium.kind`,
`pdf.blocked_requests`, `pdf.rendered`, `request.id`, `server.address`,
`service.version`. Nothing else, so never HTML, PDF bytes, field names or
values, URLs or presigned query strings. The resource is not filtered: it is
set by the deployment.

**Logs** are one JSON object per line on stderr with the OpenTelemetry log
data model's names: `timestamp` (RFC 3339), `severity_text`,
`severity_number`, `body` (a fixed message chosen in code), `attributes`
(allowlisted only) and, when a span is active, `trace_id` and `span_id`. There
is no OTLP log exporter: the runtime collects stderr.

The extension (0.118.3 and later) maps these fields to the OTLP log data
model: `severity_text` and `severity_number` become the record's severity,
`body` its body, `attributes` its attributes, and `trace_id`, `span_id` and
`timestamp` are lifted. It still accepts the older `level`, `msg` and `time`
keys, which this service does not write. The mapping is described in the
extension's `aws-lambda.md`.

### The extension and the environment

The image carries the OTLP Lambda extension (`/opt/extensions/otlp-lambda`).
It listens on `127.0.0.1:4318`, gets an identity token for the function role
from STS (`sts:GetWebIdentityToken`), trades it at the issuer for an access
token and forwards the SDK's OTLP to the door, synchronously and fail-open. The
Dockerfile build stage downloads `otlp-lambda-layer_<version>_linux_arm64.zip`
from the public release, verifies it against the release's `checksums.txt` and
copies `extensions/*` to `/opt/extensions/`; Renovate bumps `OTLP_LAMBDA_VERSION`.
The values are deployment configuration, never in the image:

| Variable | Set by | Meaning |
| --- | --- | --- |
| `OTLP_LAMBDA_ISSUER` | `pdf:telemetry.issuerUrl` | the issuer's base URL |
| `OTLP_LAMBDA_AUDIENCE` | `pdf:telemetry.stsAudience` (`otlp`) | the audience asked of STS; the role policy pins it |
| `OTLP_LAMBDA_ENDPOINT` | `pdf:telemetry.otlpEndpoint` | the OTLP/HTTP base URL of the door, `https` |
| `OTLP_LAMBDA_OTLP_AUDIENCE` | `pdf:telemetry.otlpAudience` (`otlp`) | the exchange's audience and client id |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | the program | `http://127.0.0.1:4318`, the extension |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | the program | `http/protobuf` |
| `OTEL_SERVICE_NAME` | the program | `pdf` |
| `OTEL_RESOURCE_ATTRIBUTES` | the program | `deployment.environment.name=<pdf:telemetry.environment>` |

The extension's other settings (`OTLP_LAMBDA_PLATFORM_LOGS`,
`OTLP_LAMBDA_FUNCTION_LOGS`, the Telemetry API buffers, the token refresh) keep
their defaults; `OTLP_LAMBDA_FUNCTION_LOGS` stays `true` because the server
ships its logs on stderr and has no OTLP log exporter (set it to `false` only
if one is added, or each line arrives twice). The Pulumi program refuses a
credential-looking `OTEL_*` or `OTLP_*` name in `pdf:extraEnv`.

Account and network prerequisites (the extension's documentation): the account
has outbound identity federation enabled; the roster at the issuer admits the
function role; the function can reach the regional STS endpoint, the issuer
and the door (a function in a VPC without a NAT needs an STS interface
endpoint, and this program does not create it). With no `pdf:telemetry` the
function has no OTLP environment and no `sts:GetWebIdentityToken`, and the
server exports nothing.

## The Pulumi program

`deploy/` is a separate Go module (`github.com/truvity/pdf/deploy`). It
declares, from stack configuration only:

- **Lambda**: an image function (arm64, memory 2048, timeout 29 s, `/tmp`
  2048 MB, reserved concurrency 5), its role (optional permissions boundary), a
  log group (7 days) and, optionally, a VPC config. Every taggable resource
  carries the tag `project=platform`.
- **Bucket**: Block Public Access (all four), BucketOwnerEnforced, SSE-KMS with
  a dedicated customer-managed key and bucket keys, **no versioning**, a
  lifecycle that expires `in/` and `out/` after 1 day and aborts incomplete
  multipart uploads after 1 day.
- **Bucket policy** (all denies; access itself is the role's identity policy):
  1. no plain HTTP (`aws:SecureTransport = false`), for anyone;
  2. `s3:GetObject` and `s3:PutObject` are refused for ALL principals when
     `s3:authType = REST-QUERY-STRING` and `s3:signatureAge > 300000`. There is
     no principal exemption, so the five-minute limit binds the URLs the
     function role signs as well (a pre-signed URL carries its signer's
     identity);
  3. every action is refused for header-signed requests
     (`s3:authType = REST-HEADER`) unless the principal is the function role or
     a break-glass principal (the deployer goes through break-glass);
  4. every action is refused unless `aws:PrincipalArn` is the function role or
     a break-glass principal;
  5. optionally, `GetObject`/`PutObject` through pre-signed URLs only from the
     listed VPC endpoints (`aws:SourceVpce`). It applies to
     `REST-QUERY-STRING` requests only, so the function's own header-signed
     calls are not affected.

  The service signs every URL with `X-Amz-Expires=300` (the configured TTL is
  capped at five minutes), so the policy and the signer agree.
- **Key policy**: the function role, only through S3 (`kms:ViaService`), and
  the break-glass principals. No account-root statement.
- **Telemetry (optional, `pdf:telemetry`)**: the environment above and one
  role statement, `sts:GetWebIdentityToken` on `*` with
  `ForAllValues:StringEquals` on `sts:IdentityTokenAudience` pinned to the
  configured audience (a plain `StringEquals` is an implicit deny: the key is
  multi-valued), `sts:SigningAlgorithm` = `ES384` and `sts:DurationSeconds` at
  most 300. Mirrors the telemetry arguments of a typical audit library, without
  the layer: the extension is in the image.
- **Access logs (optional, `pdf:accessLogs`)**: the stage writes a JSON line
  per request to its own log group (same retention): the request id API Gateway
  requires, `$context.path` (which never carries the query string) and
  `$context.status`, nothing else. API Gateway needs the account's CloudWatch
  role for this, which the program does not manage.
- **Role policy**: log writes; `s3:GetObject/PutObject/DeleteObject` on the
  bucket's objects; `s3:ListBucket` (so a missing key is 404, not 403);
  `kms:Encrypt/Decrypt/GenerateDataKey` on the key through S3; network
  interfaces only when in a VPC.
- **API**: a `PRIVATE` REST API with a resource policy that allows only the
  configured IAM roles, only through the configured VPC endpoints (and denies
  everything else), `AWS_IAM` on every method, binary media types so the
  protobuf codec survives, `POST /truvity.pdf.v1.PdfService/{method}` and
  `GET /healthz` proxied to the function, and a stage (default `v1`).
- Optionally a **private custom domain** (for example `pdf.internal.example.com`)
  with an ACM certificate, one access association per VPC endpoint, a domain
  policy and a base path mapping (passed to LWA as `AWS_LWA_REMOVE_BASE_PATH`).

| Config key (`pdf:`)       | Required | Meaning |
| ------------------------- | -------- | ------- |
| `aws:region`              | yes      | region of the stack |
| `imageUri`                | yes      | the container image, in a registry the account can pull from, **pinned by digest**: `<repository>@sha256:<64 hex digits>` (a tag is refused: a re-pushed tag does not update the function). For example `<registry host>/shared/pdf/images/pdf@sha256:...` |
| `bucketName`              | yes      | the bucket (names are global) |
| `breakGlassArns`          | yes      | IAM **role** ARNs (`arn:<partition>:iam::<12-digit account>:role/<path and name>`, no wildcards, at least one) admitted by the bucket and key policies besides the role. **Include the identity that runs this program**; see "Lock-out risk" below |
| `invokerPrincipals`       | yes      | IAM role ARNs allowed to call the API (the SigV4 allow-list) |
| `vpcEndpointIds`          | yes      | execute-api endpoints the API is reachable through (`aws:SourceVpce`) |
| `bucketVpcEndpointIds`    | no       | restrict object access to these S3 endpoints |
| `subnetIds`, `securityGroupIds` | no (together) | put the function in a VPC |
| `permissionsBoundaryArn`  | no       | boundary for the function role |
| `domainName`, `domainCertificateArn`, `basePath` | no | private custom domain and mapping |
| `extraEnv`                | no       | extra function environment |
| `keyAlias`                | no       | KMS alias of the bucket key; default `alias/<name>`. Set it where keys are named per vendor, for example `alias/<vendor>/pdf` |
| `timeoutSeconds`          | no       | function and API integration timeout, 1 to 29 (default 29). API Gateway REST integrations stop waiting at 29 s, so a longer function would keep running and billing after the caller got a 504; the value is refused above 29. The default render timeout (25 s) fits |
| `ephemeralStorageMb`      | no       | `/tmp`, 512 to 10240 (default 2048; see below) |
| `reservedConcurrency`     | no       | cap on concurrent executions, carved out of the account's shared pool (default 5; `-1` for none; `0` is refused) |
| `tags`                    | no       | extra tags. `project=platform` is always set; `project` may be given another value but not emptied |
| `name`, `partition`, `stageName`, `memorySize`, `logRetentionDays` | no | naming and sizing (defaults: `pdf`, `aws`, `v1`, 2048, 7) |

**`/tmp` sizing.** The default 2048 MB comes from the limits in
[api.md](api.md): one render may hold an input (25 MiB by default, 50 MiB at most), its unzipped bundle
(100 MiB) and its output (100 MiB) at once, plus a Chromium profile and cache
(allowance 256 MiB), for each of the 2 concurrent renders: (25 + 100 + 100 +
256) x 2 = 962 MiB. That is doubled for temporary copies and rounded up to a
multiple of 1024: 2048 MB. Lambda's own default of 512 MB does not cover one
maximum-size render. Raise it if you raise `PDF_MAX_*` or `PDF_MAX_CONCURRENCY`.

**Reserved concurrency.** A function with no reservation draws on the
account's shared pool and can starve every other function in it (a client
loop is enough). The reservation also counts against that pool: the account
keeps at least 100 unreserved executions, so it cannot be set arbitrarily high.

**Lock-out risk (`breakGlassArns`).** The bucket policy and the KMS key policy
have **no account-root statement**: they admit the function role and the
break-glass roles and nobody else. If the list does not contain a role you can
actually assume (the deployer's, and ideally a second, separate break-glass
role), nobody can read the bucket, change its policy or administer the key, and
the only repair is the AWS account's root user. The program checks that every
entry is a role ARN of the configured partition, not that you can assume it.
Use the role's full ARN including its path (for an SSO role, the
`aws-reserved/sso.amazonaws.com/<region>/` path). Check the value in `pulumi
preview` before the first `up`; a permissions boundary that denies
`kms:ScheduleKeyDeletion` still lets a break-glass role do so, which is what
the key policy is for.

Clients need a network path to **both** the private API (through the
execute-api VPC endpoint) and the bucket (through an S3 endpoint) to upload
and download.

The program has never been previewed or applied from this repository:
`cd deploy && go test ./...` runs it against Pulumi mocks, asserts the policy
documents and compares the resource list with `deploy/testdata/*.golden`
(`UPDATE_GOLDEN=1` rewrites them). A `pulumi preview` in a sandbox account is
the first thing to do with it. Applying the bucket policy last, after
everything else that manages the bucket, is deliberate (it locks out all but
the role and break-glass).

API Gateway REST integrations time out at 29 seconds unless the limit is
raised for your account; the program does not rely on a raise: the function
and integration timeout default to 29 s and are refused above it, and the
default render timeout (25 s) fits. The API deployment is replaced (and the
stage redeployed) whenever the routes, the integration, the binary media
types, the resource policy or the stage name change.
