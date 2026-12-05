package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/apigateway"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lambda"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/s3"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// Stack holds the resources the program created.
type Stack struct {
	Function *lambda.Function
	Role     *iam.Role
	Bucket   *s3.Bucket
	Key      *kms.Key
	API      *apigateway.RestApi
	Stage    *apigateway.Stage
	Domain   *apigateway.DomainName
}

// rpcPath is the Connect service's URL prefix: every RPC is
// POST /truvity.pdf.v1.PdfService/<Method>.
const rpcPath = "truvity.pdf.v1.PdfService"

// Build declares all resources for cfg.
func Build(ctx *pulumi.Context, cfg *Config) (*Stack, error) {
	s := &Stack{}
	name := cfg.Name
	tags := pulumi.ToStringMap(cfg.Tags)
	fnName := name

	// Logs: created up front so the retention is ours, not Lambda's default.
	logGroup, err := cloudwatch.NewLogGroup(ctx, name+"-logs", &cloudwatch.LogGroupArgs{
		Name:            pulumi.Sprintf("/aws/lambda/%s", fnName),
		RetentionInDays: pulumi.Int(cfg.LogRetentionDays),
		Tags:            tags,
	})
	if err != nil {
		return nil, err
	}

	// Role: assumable by Lambda only. Its permissions come last, once the
	// bucket and key exist.
	assume, err := json.Marshal(policyDoc{Version: "2012-10-17", Statement: []statement{{
		Effect:    "Allow",
		Principal: map[string]any{"Service": "lambda.amazonaws.com"},
		Action:    "sts:AssumeRole",
	}}})
	if err != nil {
		return nil, err
	}
	roleArgs := &iam.RoleArgs{
		Name:             pulumi.String(name),
		AssumeRolePolicy: pulumi.String(assume),
		Tags:             tags,
	}
	if cfg.PermissionsBoundaryArn != "" {
		roleArgs.PermissionsBoundary = pulumi.String(cfg.PermissionsBoundaryArn)
	}
	s.Role, err = iam.NewRole(ctx, name+"-role", roleArgs)
	if err != nil {
		return nil, err
	}

	// Storage: a KMS key only the role and the break-glass principals can
	// use, and a private bucket encrypted with it.
	if err := buildStorage(ctx, cfg, s, tags); err != nil {
		return nil, err
	}

	// The role's permissions: log writes, the bucket, the key (through S3
	// only), and network interfaces when in a VPC.
	inVPC := len(cfg.SubnetIDs) > 0
	rolePolicy, err := iam.NewRolePolicy(ctx, name+"-policy", &iam.RolePolicyArgs{
		Name: pulumi.String(name),
		Role: s.Role.ID(),
		Policy: pulumi.All(logGroup.Arn, s.Bucket.Arn, s.Key.Arn).ApplyT(func(a []any) (string, error) {
			b, err := json.Marshal(RolePolicy(a[0].(string), a[1].(string), a[2].(string), cfg.Region, inVPC, cfg.stsAudience()))
			return string(b), err
		}).(pulumi.StringOutput),
	})
	if err != nil {
		return nil, err
	}

	// Function: a container image. The AWS Lambda Web Adapter inside it
	// forwards API Gateway requests to pdf-server on :8080.
	env := map[string]string{
		"PDF_S3_BUCKET": cfg.BucketName,
		"PDF_LOG_LEVEL": "info",
	}
	if cfg.DomainName != "" && cfg.BasePath != "" {
		env["AWS_LWA_REMOVE_BASE_PATH"] = "/" + cfg.BasePath
	}
	for k, v := range cfg.telemetryEnv() {
		env[k] = v
	}
	for k, v := range cfg.ExtraEnv {
		env[k] = v
	}
	fnArgs := &lambda.FunctionArgs{
		Name:          pulumi.String(fnName),
		Role:          s.Role.Arn,
		PackageType:   pulumi.String("Image"),
		ImageUri:      pulumi.String(cfg.ImageURI),
		Architectures: pulumi.StringArray{pulumi.String("arm64")},
		MemorySize:    pulumi.Int(cfg.MemorySize),
		Timeout:       pulumi.Int(cfg.TimeoutSeconds),
		EphemeralStorage: &lambda.FunctionEphemeralStorageArgs{
			Size: pulumi.Int(cfg.EphemeralStorageMB),
		},
		// Reserved concurrency is a cap carved out of the account's shared
		// pool, so one client loop cannot drain every other function.
		ReservedConcurrentExecutions: pulumi.Int(cfg.reservedConcurrencyValue()),
		Environment:                  &lambda.FunctionEnvironmentArgs{Variables: pulumi.ToStringMap(env)},
		Tags:                         tags,
	}
	if inVPC {
		fnArgs.VpcConfig = &lambda.FunctionVpcConfigArgs{
			SubnetIds:        pulumi.ToStringArray(cfg.SubnetIDs),
			SecurityGroupIds: pulumi.ToStringArray(cfg.SecurityGroupIDs),
		}
	}
	s.Function, err = lambda.NewFunction(ctx, name+"-fn", fnArgs,
		pulumi.DependsOn([]pulumi.Resource{logGroup, rolePolicy}))
	if err != nil {
		return nil, err
	}

	if err := buildAPI(ctx, cfg, s, tags); err != nil {
		return nil, err
	}

	ctx.Export("functionName", s.Function.Name)
	ctx.Export("functionArn", s.Function.Arn)
	ctx.Export("bucketName", s.Bucket.Bucket)
	ctx.Export("keyArn", s.Key.Arn)
	ctx.Export("apiId", s.API.ID())
	ctx.Export("stageName", s.Stage.StageName)
	ctx.Export("invokeUrl", s.Stage.InvokeUrl)

	if cfg.DomainName != "" {
		if err := buildDomain(ctx, cfg, s, tags); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// buildStorage declares the key and the bucket. The bucket policy goes last
// of all: it locks out everyone but the role and break-glass, so every other
// call that manages the bucket has to land before it.
func buildStorage(ctx *pulumi.Context, cfg *Config, s *Stack, tags pulumi.StringMap) error {
	name := cfg.Name
	var err error

	s.Key, err = kms.NewKey(ctx, name+"-key", &kms.KeyArgs{
		Description:       pulumi.Sprintf("%s: encrypts the renderer's inputs and outputs", name),
		EnableKeyRotation: pulumi.Bool(true),
		Policy: s.Role.Arn.ApplyT(func(roleArn string) (string, error) {
			b, err := json.Marshal(KeyPolicy(roleArn, cfg.BreakGlassArns, cfg.Region))
			return string(b), err
		}).(pulumi.StringOutput),
		Tags: tags,
	})
	if err != nil {
		return err
	}
	if _, err := kms.NewAlias(ctx, name+"-key-alias", &kms.AliasArgs{
		Name:        pulumi.String(cfg.KeyAlias),
		TargetKeyId: s.Key.KeyId,
	}); err != nil {
		return err
	}

	s.Bucket, err = s3.NewBucket(ctx, name+"-bucket", &s3.BucketArgs{
		Bucket: pulumi.String(cfg.BucketName),
		Tags:   tags,
	})
	if err != nil {
		return err
	}
	// Versioning is deliberately not enabled: a superseded object is the
	// same bytes, and nothing here is worth keeping.
	pab, err := s3.NewBucketPublicAccessBlock(ctx, name+"-public-access", &s3.BucketPublicAccessBlockArgs{
		Bucket:                s3Bucket(s),
		BlockPublicAcls:       pulumi.Bool(true),
		BlockPublicPolicy:     pulumi.Bool(true),
		IgnorePublicAcls:      pulumi.Bool(true),
		RestrictPublicBuckets: pulumi.Bool(true),
	})
	if err != nil {
		return err
	}
	owner, err := s3.NewBucketOwnershipControls(ctx, name+"-ownership", &s3.BucketOwnershipControlsArgs{
		Bucket: s3Bucket(s),
		Rule:   &s3.BucketOwnershipControlsRuleArgs{ObjectOwnership: pulumi.String("BucketOwnerEnforced")},
	})
	if err != nil {
		return err
	}
	sse, err := s3.NewBucketServerSideEncryptionConfiguration(ctx, name+"-sse", &s3.BucketServerSideEncryptionConfigurationArgs{
		Bucket: s3Bucket(s),
		Rules: s3.BucketServerSideEncryptionConfigurationRuleArray{&s3.BucketServerSideEncryptionConfigurationRuleArgs{
			ApplyServerSideEncryptionByDefault: &s3.BucketServerSideEncryptionConfigurationRuleApplyServerSideEncryptionByDefaultArgs{
				SseAlgorithm:   pulumi.String("aws:kms"),
				KmsMasterKeyId: s.Key.Arn,
			},
			BucketKeyEnabled: pulumi.Bool(true),
		}},
	})
	if err != nil {
		return err
	}
	life, err := s3.NewBucketLifecycleConfiguration(ctx, name+"-lifecycle", &s3.BucketLifecycleConfigurationArgs{
		Bucket: s3Bucket(s),
		Rules: s3.BucketLifecycleConfigurationRuleArray{
			expireRule("expire-inputs", "in/"),
			expireRule("expire-outputs", "out/"),
			&s3.BucketLifecycleConfigurationRuleArgs{
				Id:     pulumi.String("abort-multipart"),
				Status: pulumi.String("Enabled"),
				Filter: &s3.BucketLifecycleConfigurationRuleFilterArgs{Prefix: pulumi.String("")},
				AbortIncompleteMultipartUpload: &s3.BucketLifecycleConfigurationRuleAbortIncompleteMultipartUploadArgs{
					DaysAfterInitiation: pulumi.Int(1),
				},
			},
		},
	})
	if err != nil {
		return err
	}

	_, err = s3.NewBucketPolicy(ctx, name+"-bucket-policy", &s3.BucketPolicyArgs{
		Bucket: s3Bucket(s),
		Policy: pulumi.All(s.Bucket.Arn, s.Role.Arn).ApplyT(func(a []any) (string, error) {
			b, err := json.Marshal(BucketPolicy(a[0].(string), a[1].(string), cfg.BreakGlassArns, cfg.BucketVpcEndpointIDs))
			return string(b), err
		}).(pulumi.StringOutput),
	}, pulumi.DependsOn([]pulumi.Resource{pab, owner, sse, life}))
	return err
}

func s3Bucket(s *Stack) pulumi.StringInput { return s.Bucket.ID().ToStringOutput() }

func expireRule(id, prefix string) *s3.BucketLifecycleConfigurationRuleArgs {
	return &s3.BucketLifecycleConfigurationRuleArgs{
		Id:         pulumi.String(id),
		Status:     pulumi.String("Enabled"),
		Filter:     &s3.BucketLifecycleConfigurationRuleFilterArgs{Prefix: pulumi.String(prefix)},
		Expiration: &s3.BucketLifecycleConfigurationRuleExpirationArgs{Days: pulumi.Int(1)},
	}
}

// buildAPI declares the private REST API: POST /truvity.pdf.v1.PdfService/{method}
// and GET /healthz, both proxied to the function with IAM authorisation.
func buildAPI(ctx *pulumi.Context, cfg *Config, s *Stack, tags pulumi.StringMap) error {
	name := cfg.Name
	apiPolicy, err := json.Marshal(invokePolicy(cfg, "execute-api:/*"))
	if err != nil {
		return err
	}
	s.API, err = apigateway.NewRestApi(ctx, name+"-api", &apigateway.RestApiArgs{
		Name:                      pulumi.String(name),
		Description:               pulumi.String("PDF renderer (private)"),
		DisableExecuteApiEndpoint: pulumi.Bool(false),
		// Connect's binary protobuf codec is not text: API Gateway has to
		// pass bodies through base64, and the Lambda Web Adapter decodes
		// them. JSON works either way.
		BinaryMediaTypes: pulumi.ToStringArray(binaryMediaTypes),
		EndpointConfiguration: &apigateway.RestApiEndpointConfigurationArgs{
			Types:          pulumi.String("PRIVATE"),
			VpcEndpointIds: pulumi.ToStringArray(cfg.VpcEndpointIDs),
		},
		Policy: pulumi.String(apiPolicy),
		Tags:   tags,
	})
	if err != nil {
		return err
	}

	invokeURI := pulumi.Sprintf("arn:%s:apigateway:%s:lambda:path/2015-03-31/functions/%s/invocations",
		cfg.Partition, cfg.Region, s.Function.Arn)

	service, err := apigateway.NewResource(ctx, name+"-service", &apigateway.ResourceArgs{
		RestApi:  s.API.ID(),
		ParentId: s.API.RootResourceId,
		PathPart: pulumi.String(rpcPath),
	})
	if err != nil {
		return err
	}
	rpc, err := apigateway.NewResource(ctx, name+"-rpc", &apigateway.ResourceArgs{
		RestApi:  s.API.ID(),
		ParentId: service.ID(),
		PathPart: pulumi.String("{method}"),
	})
	if err != nil {
		return err
	}
	health, err := apigateway.NewResource(ctx, name+"-healthz", &apigateway.ResourceArgs{
		RestApi:  s.API.ID(),
		ParentId: s.API.RootResourceId,
		PathPart: pulumi.String("healthz"),
	})
	if err != nil {
		return err
	}

	resources := map[string]*apigateway.Resource{"rpc": rpc, "healthz": health}
	var wired []pulumi.Resource
	for _, r := range apiRoutes {
		res, ok := resources[r.ID]
		if !ok {
			return fmt.Errorf("route %q has no API resource", r.ID)
		}
		method, err := apigateway.NewMethod(ctx, name+"-"+r.ID+"-"+r.Verb, &apigateway.MethodArgs{
			RestApi:       s.API.ID(),
			ResourceId:    res.ID(),
			HttpMethod:    pulumi.String(r.Verb),
			Authorization: pulumi.String(methodAuthorization),
		})
		if err != nil {
			return err
		}
		integ, err := apigateway.NewIntegration(ctx, name+"-"+r.ID+"-lambda", &apigateway.IntegrationArgs{
			RestApi:               s.API.ID(),
			ResourceId:            res.ID(),
			HttpMethod:            method.HttpMethod,
			IntegrationHttpMethod: pulumi.String("POST"),
			Type:                  pulumi.String(integrationType),
			Uri:                   invokeURI,
			// The integration waits as long as the function may run, and
			// never longer than API Gateway allows.
			TimeoutMilliseconds: pulumi.Int(cfg.TimeoutSeconds * 1000),
		})
		if err != nil {
			return err
		}
		wired = append(wired, method, integ)
	}

	if _, err = lambda.NewPermission(ctx, name+"-invoke", &lambda.PermissionArgs{
		Action:    pulumi.String("lambda:InvokeFunction"),
		Function:  s.Function.Name,
		Principal: pulumi.String("apigateway.amazonaws.com"),
		SourceArn: pulumi.Sprintf("%s/*/*", s.API.ExecutionArn),
	}); err != nil {
		return err
	}

	deployment, err := apigateway.NewDeployment(ctx, name+"-deployment", &apigateway.DeploymentArgs{
		RestApi:  s.API.ID(),
		Triggers: pulumi.StringMap{"config": pulumi.String(configHash(cfg))},
	}, pulumi.DependsOn(wired), pulumi.ReplaceOnChanges([]string{"triggers"}))
	if err != nil {
		return err
	}
	stageArgs := &apigateway.StageArgs{
		RestApi:    s.API.ID(),
		Deployment: deployment.ID(),
		StageName:  pulumi.String(cfg.StageName),
		Tags:       tags,
	}
	if cfg.AccessLogs {
		accessLogs, err := cloudwatch.NewLogGroup(ctx, name+"-access-logs", &cloudwatch.LogGroupArgs{
			Name:            pulumi.Sprintf("/aws/apigateway/%s/%s", name, cfg.StageName),
			RetentionInDays: pulumi.Int(cfg.LogRetentionDays),
			Tags:            tags,
		})
		if err != nil {
			return err
		}
		stageArgs.AccessLogSettings = &apigateway.StageAccessLogSettingsArgs{
			DestinationArn: accessLogs.Arn,
			Format:         pulumi.String(AccessLogFormat),
		}
	}
	s.Stage, err = apigateway.NewStage(ctx, name+"-stage", stageArgs)
	return err
}

// AccessLogFormat is what the API's access log records: the path (which never
// carries the query string), the status and the request id API Gateway
// requires in every format. No caller, no address, no header.
const AccessLogFormat = `{"requestId":"$context.requestId","path":"$context.path","status":"$context.status"}`

// buildDomain declares the private custom domain, its access associations
// (one per execute-api endpoint), the domain policy and the mapping.
func buildDomain(ctx *pulumi.Context, cfg *Config, s *Stack, tags pulumi.StringMap) error {
	name := cfg.Name
	domPolicy, err := json.Marshal(invokePolicy(cfg, "execute-api:/*"))
	if err != nil {
		return err
	}
	s.Domain, err = apigateway.NewDomainName(ctx, name+"-domain", &apigateway.DomainNameArgs{
		DomainName:             pulumi.String(cfg.DomainName),
		RegionalCertificateArn: pulumi.String(cfg.DomainCertificateArn),
		EndpointConfiguration: &apigateway.DomainNameEndpointConfigurationArgs{
			Types:         pulumi.String("PRIVATE"),
			IpAddressType: pulumi.String("dualstack"),
		},
		Policy: pulumi.String(domPolicy),
		Tags:   tags,
	})
	if err != nil {
		return err
	}
	ids := append([]string(nil), cfg.VpcEndpointIDs...)
	sort.Strings(ids)
	for _, id := range ids {
		_, err := apigateway.NewDomainNameAccessAssociation(ctx, name+"-assoc-"+id,
			&apigateway.DomainNameAccessAssociationArgs{
				AccessAssociationSource:     pulumi.String(id),
				AccessAssociationSourceType: pulumi.String("VPCE"),
				DomainNameArn:               s.Domain.Arn,
				Tags:                        tags,
			})
		if err != nil {
			return err
		}
	}
	mapping := &apigateway.BasePathMappingArgs{
		RestApi:      s.API.ID(),
		StageName:    s.Stage.StageName,
		DomainName:   s.Domain.DomainName,
		DomainNameId: s.Domain.DomainNameId,
	}
	if cfg.BasePath != "" {
		mapping.BasePath = pulumi.String(cfg.BasePath)
	}
	if _, err := apigateway.NewBasePathMapping(ctx, name+"-mapping", mapping); err != nil {
		return err
	}
	ctx.Export("domainName", s.Domain.DomainName)
	ctx.Export("domainNameId", s.Domain.DomainNameId)
	return nil
}

// apiRoute is one method of the API: POST /<rpcPath>/{method} and GET
// /healthz. The table drives both the resources and configHash, so a route
// cannot change without the stage being redeployed.
type apiRoute struct {
	ID        string
	Verb      string
	PathParts []string
}

var apiRoutes = []apiRoute{
	{ID: "rpc", Verb: "POST", PathParts: []string{rpcPath, "{method}"}},
	{ID: "healthz", Verb: "GET", PathParts: []string{"healthz"}},
}

// binaryMediaTypes lets API Gateway pass any body through base64, which the
// Lambda Web Adapter decodes (Connect's protobuf codec is not text).
var binaryMediaTypes = []string{"*/*"}

const (
	methodAuthorization = "AWS_IAM"
	integrationType     = "AWS_PROXY"
)

// configHash changes whenever something that shapes the API's behaviour
// changes, so the deployment is replaced and the stage picks it up: the
// routes (path, verb), the authorisation and integration type, the
// integration timeout, the binary media types, the resource policy and the
// stage name. Anything that is part of the API's surface and is declared
// above belongs here.
func configHash(cfg *Config) string {
	b, _ := json.Marshal(struct {
		Policy             policyDoc
		Stage              string
		Mode               string
		Routes             []apiRoute
		BinaryMediaTypes   []string
		Authorization      string
		IntegrationType    string
		IntegrationTimeout int
	}{
		invokePolicy(cfg, "x"), cfg.StageName, "connect-rpc-v1",
		apiRoutes, binaryMediaTypes, methodAuthorization, integrationType, cfg.TimeoutSeconds * 1000,
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
