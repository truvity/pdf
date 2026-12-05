package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

// Config is everything the program needs. Nothing is hard-coded: accounts,
// networks, principals and names all come from stack configuration (namespace
// "pdf").
type Config struct {
	// Name prefixes every resource and the Lambda function name.
	Name string
	// Region is the AWS region of the stack (used to compose the integration URI).
	Region string
	// Partition is the AWS partition used to compose ARNs.
	Partition string
	// Tags are applied to every taggable resource. defaults adds
	// project=platform when the key is absent; the key can be overridden but
	// not emptied (the estate treats an untagged KMS key as claimable).
	Tags map[string]string

	// ImageURI is the Lambda container image (Chromium, the AWS Lambda Web
	// Adapter and pdf-server; see the repository Dockerfile) in a registry
	// the account can pull from. Required, and pinned by digest
	// (repo@sha256:<64 hex>): a mutable tag that is re-pushed would not
	// update the function.
	ImageURI string
	// KeyAlias is the KMS alias of the bucket key, "alias/<name>" when unset.
	// Estates that name keys per vendor set it (for example
	// "alias/<vendor>/pdf").
	KeyAlias string
	// ExtraEnv is merged into the function environment.
	ExtraEnv map[string]string

	// BucketName is the S3 bucket for inputs and outputs. Required: bucket
	// names are global, so the estate chooses it.
	BucketName string
	// BreakGlassArns are the only principals besides the function role that
	// the bucket policy and the KMS key policy admit (ARN patterns allowed in
	// the bucket policy). At least one is required, and it must include the
	// identity that runs this program: the policies lock everyone else out,
	// the deployer included.
	BreakGlassArns []string
	// BucketVpcEndpointIDs, when set, restrict object access to requests that
	// arrive through these VPC endpoints (aws:SourceVpce).
	BucketVpcEndpointIDs []string

	MemorySize int
	// TimeoutSeconds is the function timeout and the API integration
	// timeout; at most maxTimeoutSeconds (API Gateway REST integrations stop
	// waiting at 29 s, and the function would keep running and billing).
	TimeoutSeconds int
	// EphemeralStorageMB is the function's /tmp size, see
	// defaultEphemeralStorageMB.
	EphemeralStorageMB int
	// ReservedConcurrency caps the function's concurrent executions (carved
	// out of the account's shared pool). Nil defaults to
	// defaultReservedConcurrency; -1 means no reservation.
	ReservedConcurrency *int
	LogRetentionDays    int

	// PermissionsBoundaryArn is attached to the function role when set.
	PermissionsBoundaryArn string

	// SubnetIDs and SecurityGroupIDs put the function in a VPC when both are set.
	SubnetIDs        []string
	SecurityGroupIDs []string

	// InvokerPrincipals are the IAM principals (ARNs) allowed to call the API.
	InvokerPrincipals []string
	// VpcEndpointIDs are the execute-api interface endpoints the API is
	// reachable through (aws:SourceVpce condition).
	VpcEndpointIDs []string

	// Telemetry, when set, wires the function's OpenTelemetry to the OTLP
	// door with the function role's own identity and no secret: the OTLP
	// extension in the image (Dockerfile) trades the role's identity token
	// for an access token. Nil leaves the function with no OTLP environment
	// and without sts:GetWebIdentityToken: the server then logs and exports
	// nothing.
	Telemetry *TelemetryConfig
	// AccessLogs writes the API's access log to its own log group: the
	// request path (never the query string) and the status, with the request
	// id API Gateway requires. It needs the account's API Gateway CloudWatch
	// role, which this program does not manage.
	AccessLogs bool

	// StageName of the REST API.
	StageName string

	// DomainName is the private custom domain; empty skips the domain.
	DomainName string
	// DomainCertificateArn is the ACM certificate for DomainName.
	DomainCertificateArn string
	// BasePath maps the domain to the stage; empty maps the root.
	BasePath string
}

// TelemetryConfig is the optional telemetry wiring (stack configuration key
// "pdf:telemetry"), the same shape as the audit library's TelemetryArgs
// without the layer: the extension is part of the image.
type TelemetryConfig struct {
	// OTLPEndpoint is the OTLP/HTTP base URL of the door, https: a bearer
	// token crosses it. Required.
	OTLPEndpoint string `json:"otlpEndpoint"`
	// IssuerURL is the base URL of the issuer the extension trades the role's
	// identity token at. Required.
	IssuerURL string `json:"issuerUrl"`
	// STSAudience is the audience asked of STS for the identity token and the
	// value the role's policy pins with sts:IdentityTokenAudience. Default
	// "otlp".
	STSAudience string `json:"stsAudience"`
	// OTLPAudience is the exchange's audience and client id. Default "otlp".
	OTLPAudience string `json:"otlpAudience"`
	// Environment is the cluster the telemetry belongs to (kernel, devel,
	// stage or prod): the resource attribute deployment.environment.name.
	// Required.
	Environment string `json:"environment"`
}

const (
	// maxTimeoutSeconds is the API Gateway REST integration limit.
	maxTimeoutSeconds = 29
	// defaultReservedConcurrency is small on purpose: a devel account's
	// concurrency is one pool shared by every function in it.
	defaultReservedConcurrency = 5
	// defaultProjectTag is the value of the "project" tag when none is set.
	defaultProjectTag = "platform"
)

// Sizing of /tmp, in MiB. These are the documented limits of docs/api.md
// (PDF_MAX_INPUT_BYTES 25 MiB, PDF_MAX_BUNDLE_BYTES 100 MiB unzipped,
// PDF_MAX_OUTPUT_BYTES 100 MiB, PDF_MAX_CONCURRENCY 2) plus a Chromium
// profile and cache per concurrent render. One render may hold an input, its
// unzipped bundle and its output at once; the profile is an allowance, not a
// limit. The sum is doubled for temporary copies (thumbnail pages, a
// download in flight while the next render starts) and rounded up to a
// multiple of 1024.
const (
	tmpInputMiB       = 25
	tmpBundleMiB      = 100
	tmpOutputMiB      = 100
	tmpProfileMiB     = 256
	tmpConcurrency    = 2
	tmpHeadroomFactor = 2
)

// defaultEphemeralStorageMB is (25 + 100 + 100 + 256) x 2 renders = 962, doubled
// for headroom = 1924, rounded up to 2048 MB. Lambda's default is 512.
func defaultEphemeralStorageMB() int {
	need := (tmpInputMiB + tmpBundleMiB + tmpOutputMiB + tmpProfileMiB) * tmpConcurrency * tmpHeadroomFactor
	return (need + 1023) / 1024 * 1024
}

func (c *Config) reservedConcurrencyValue() int {
	if c.ReservedConcurrency == nil {
		return defaultReservedConcurrency
	}
	return *c.ReservedConcurrency
}

func (c *Config) defaults() {
	if c.Name == "" {
		c.Name = "pdf"
	}
	if c.Partition == "" {
		c.Partition = "aws"
	}
	if c.MemorySize == 0 {
		c.MemorySize = 2048
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = maxTimeoutSeconds
	}
	if c.EphemeralStorageMB == 0 {
		c.EphemeralStorageMB = defaultEphemeralStorageMB()
	}
	if c.KeyAlias == "" {
		c.KeyAlias = "alias/" + c.Name
	}
	if c.ReservedConcurrency == nil {
		n := defaultReservedConcurrency
		c.ReservedConcurrency = &n
	}
	if c.Tags == nil {
		c.Tags = map[string]string{}
	}
	if _, set := c.Tags["project"]; !set {
		c.Tags["project"] = defaultProjectTag
	}
	if c.LogRetentionDays == 0 {
		c.LogRetentionDays = 7
	}
	if c.StageName == "" {
		c.StageName = "v1"
	}
	c.BasePath = strings.Trim(c.BasePath, "/")
	if t := c.Telemetry; t != nil {
		if t.STSAudience == "" {
			t.STSAudience = "otlp"
		}
		if t.OTLPAudience == "" {
			t.OTLPAudience = "otlp"
		}
	}
}

// Validate reports every configuration problem at once.
func (c *Config) Validate() error {
	var errs []error
	if c.Region == "" {
		errs = append(errs, errors.New("aws:region is required"))
	}
	if c.ImageURI == "" {
		errs = append(errs, errors.New("pdf:imageUri is required (the container image)"))
	} else if !imageDigestRE.MatchString(c.ImageURI) {
		errs = append(errs, fmt.Errorf("pdf:imageUri %q must be pinned by digest (<repository>@sha256:<64 hex digits>): "+
			"a re-pushed tag does not update the function", c.ImageURI))
	}
	if !keyAliasRE.MatchString(c.KeyAlias) || strings.HasPrefix(c.KeyAlias, "alias/aws/") {
		errs = append(errs, fmt.Errorf("pdf:keyAlias %q must be alias/<name> (letters, digits, / _ -), up to 256 characters, and not under alias/aws/", c.KeyAlias))
	}
	if v, ok := c.Tags["project"]; !ok || strings.TrimSpace(v) == "" {
		errs = append(errs, errors.New("pdf:tags must carry a non-empty project tag (default \"platform\"): an untagged KMS key can be claimed by another project"))
	}
	if c.BucketName == "" {
		errs = append(errs, errors.New("pdf:bucketName is required"))
	}
	if len(c.BreakGlassArns) == 0 {
		errs = append(errs, errors.New("pdf:breakGlassArns needs at least one principal: the bucket and key policies admit only the function role and these"))
	}
	roleARN := roleARNRE(c.Partition)
	for i, arn := range c.BreakGlassArns {
		if !roleARN.MatchString(arn) {
			errs = append(errs, fmt.Errorf("pdf:breakGlassArns[%d] %q must be an IAM role ARN (arn:%s:iam::<12-digit account>:role/<name>), no wildcards: "+
				"a wrong value locks out everyone but the function role, and only the account's root user can repair it", i, arn, c.Partition))
		}
	}
	if len(c.InvokerPrincipals) == 0 {
		errs = append(errs, errors.New("pdf:invokerPrincipals needs at least one principal ARN"))
	}
	if len(c.VpcEndpointIDs) == 0 {
		errs = append(errs, errors.New("pdf:vpcEndpointIds needs at least one execute-api endpoint id"))
	}
	if (len(c.SubnetIDs) == 0) != (len(c.SecurityGroupIDs) == 0) {
		errs = append(errs, errors.New("pdf:subnetIds and pdf:securityGroupIds go together"))
	}
	if c.DomainName != "" && c.DomainCertificateArn == "" {
		errs = append(errs, errors.New("pdf:domainCertificateArn is required with pdf:domainName"))
	}
	if c.MemorySize < 128 || c.MemorySize > 10240 {
		errs = append(errs, fmt.Errorf("pdf:memorySize %d out of range", c.MemorySize))
	}
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > maxTimeoutSeconds {
		errs = append(errs, fmt.Errorf("pdf:timeoutSeconds %d out of range 1-%d: API Gateway REST integrations stop waiting at 29 s, "+
			"so a longer function would keep running and billing after the caller got a 504", c.TimeoutSeconds, maxTimeoutSeconds))
	}
	if c.EphemeralStorageMB < 512 || c.EphemeralStorageMB > 10240 {
		errs = append(errs, fmt.Errorf("pdf:ephemeralStorageMb %d out of range 512-10240", c.EphemeralStorageMB))
	}
	if n := c.reservedConcurrencyValue(); n != -1 && (n < 1 || n > 1000) {
		errs = append(errs, fmt.Errorf("pdf:reservedConcurrency %d must be 1-1000, or -1 for no reservation (0 would throttle every call)", n))
	}
	if t := c.Telemetry; t != nil {
		if !strings.HasPrefix(t.OTLPEndpoint, "https://") {
			errs = append(errs, fmt.Errorf("pdf:telemetry.otlpEndpoint %q must be an https URL: a bearer token crosses it", t.OTLPEndpoint))
		}
		if !strings.HasPrefix(t.IssuerURL, "https://") {
			errs = append(errs, fmt.Errorf("pdf:telemetry.issuerUrl %q must be an https URL", t.IssuerURL))
		}
		if t.Environment == "" {
			errs = append(errs, errors.New("pdf:telemetry.environment is required (deployment.environment.name)"))
		}
	}
	for k := range c.ExtraEnv {
		u := strings.ToUpper(k)
		if !strings.HasPrefix(u, "OTEL_") && !strings.HasPrefix(u, "OTLP_") {
			continue
		}
		for _, bad := range []string{"HEADERS", "TOKEN", "SECRET", "PASSWORD", "CREDENTIAL"} {
			if strings.Contains(u, bad) {
				errs = append(errs, fmt.Errorf("pdf:extraEnv %q could carry a credential: a function's environment is not a place for one", k))
			}
		}
	}
	return errors.Join(errs...)
}

var (
	imageDigestRE = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)
	keyAliasRE    = regexp.MustCompile(`^alias/[a-zA-Z0-9/_-]{1,250}$`)
)

// roleARNRE matches an IAM role ARN of the partition: account of 12 digits,
// a role name and optional path, no wildcards.
func roleARNRE(partition string) *regexp.Regexp {
	return regexp.MustCompile(`^arn:` + regexp.QuoteMeta(partition) + `:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$`)
}

// LoadConfig reads the stack configuration.
func LoadConfig(ctx *pulumi.Context) (*Config, error) {
	cfg := config.New(ctx, "pdf")
	c := &Config{
		Name:                   cfg.Get("name"),
		Partition:              cfg.Get("partition"),
		Region:                 config.New(ctx, "aws").Get("region"),
		ImageURI:               cfg.Get("imageUri"),
		BucketName:             cfg.Get("bucketName"),
		MemorySize:             cfg.GetInt("memorySize"),
		TimeoutSeconds:         cfg.GetInt("timeoutSeconds"),
		EphemeralStorageMB:     cfg.GetInt("ephemeralStorageMb"),
		KeyAlias:               cfg.Get("keyAlias"),
		LogRetentionDays:       cfg.GetInt("logRetentionDays"),
		PermissionsBoundaryArn: cfg.Get("permissionsBoundaryArn"),
		StageName:              cfg.Get("stageName"),
		DomainName:             cfg.Get("domainName"),
		DomainCertificateArn:   cfg.Get("domainCertificateArn"),
		BasePath:               cfg.Get("basePath"),
		AccessLogs:             cfg.GetBool("accessLogs"),
	}
	for key, dst := range map[string]any{
		"tags":                 &c.Tags,
		"extraEnv":             &c.ExtraEnv,
		"subnetIds":            &c.SubnetIDs,
		"securityGroupIds":     &c.SecurityGroupIDs,
		"invokerPrincipals":    &c.InvokerPrincipals,
		"vpcEndpointIds":       &c.VpcEndpointIDs,
		"breakGlassArns":       &c.BreakGlassArns,
		"bucketVpcEndpointIds": &c.BucketVpcEndpointIDs,
		"telemetry":            &c.Telemetry,
	} {
		if err := cfg.TryObject(key, dst); err != nil && !errors.Is(err, config.ErrMissingVar) {
			return nil, fmt.Errorf("pdf:%s: %w", key, err)
		}
	}
	if n, err := cfg.TryInt("reservedConcurrency"); err == nil {
		c.ReservedConcurrency = &n
	} else if !errors.Is(err, config.ErrMissingVar) {
		return nil, fmt.Errorf("pdf:reservedConcurrency: %w", err)
	}
	c.defaults()
	return c, c.Validate()
}

// stsAudience is the audience the role's policy pins, empty without telemetry.
func (c *Config) stsAudience() string {
	if c.Telemetry == nil {
		return ""
	}
	return c.Telemetry.STSAudience
}

// extensionLoopback is where the OTLP extension listens; the SDK exports there
// and the extension holds the credential.
const extensionLoopback = "http://127.0.0.1:4318"

// telemetryEnv is the environment of a function with telemetry: the
// extension's own settings and the SDK's, which point at the extension's
// loopback proxy. No secret: the extension trades the function role's identity
// for a token. The server logs JSON on stderr, which the extension forwards;
// nothing here turns that off.
func (c *Config) telemetryEnv() map[string]string {
	t := c.Telemetry
	if t == nil {
		return nil
	}
	return map[string]string{
		"OTLP_LAMBDA_ISSUER":        t.IssuerURL,
		"OTLP_LAMBDA_AUDIENCE":      t.STSAudience,
		"OTLP_LAMBDA_ENDPOINT":      t.OTLPEndpoint,
		"OTLP_LAMBDA_OTLP_AUDIENCE": t.OTLPAudience,

		"OTEL_EXPORTER_OTLP_ENDPOINT": extensionLoopback,
		"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
		"OTEL_SERVICE_NAME":           "pdf",
		"OTEL_RESOURCE_ATTRIBUTES":    "deployment.environment.name=" + t.Environment,
	}
}
