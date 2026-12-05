package main

import (
	"errors"
	"fmt"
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
	// Tags are applied to every taggable resource.
	Tags map[string]string

	// ImageURI is the Lambda container image (Chromium, the AWS Lambda Web
	// Adapter and pdf-server; see the repository Dockerfile) in a registry
	// the account can pull from. Required.
	ImageURI string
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

	MemorySize       int
	TimeoutSeconds   int
	LogRetentionDays int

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
		c.TimeoutSeconds = 60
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
	}
	if c.BucketName == "" {
		errs = append(errs, errors.New("pdf:bucketName is required"))
	}
	if len(c.BreakGlassArns) == 0 {
		errs = append(errs, errors.New("pdf:breakGlassArns needs at least one principal: the bucket and key policies admit only the function role and these"))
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
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > 900 {
		errs = append(errs, fmt.Errorf("pdf:timeoutSeconds %d out of range", c.TimeoutSeconds))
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
