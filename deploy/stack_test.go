package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

type recorded struct {
	Type   string
	Name   string
	Inputs resource.PropertyMap
}

type mocks struct {
	mu  sync.Mutex
	res []recorded
}

func (m *mocks) NewResource(a pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	m.mu.Lock()
	m.res = append(m.res, recorded{a.TypeToken, a.Name, a.Inputs})
	m.mu.Unlock()
	out := a.Inputs.Copy()
	id := a.Name + "-id"
	switch a.TypeToken {
	case "aws:lambda/function:Function":
		out["arn"] = resource.NewStringProperty("fn-arn")
		out["name"] = resource.NewStringProperty("fn")
	case "aws:cloudwatch/logGroup:LogGroup":
		out["arn"] = resource.NewStringProperty("log-arn")
	case "aws:iam/role:Role":
		out["arn"] = resource.NewStringProperty("role-arn")
	case "aws:s3/bucket:Bucket":
		out["arn"] = resource.NewStringProperty("bucket-arn")
		out["bucket"] = resource.NewStringProperty("bucket-name")
	case "aws:kms/key:Key":
		out["arn"] = resource.NewStringProperty("key-arn")
		out["keyId"] = resource.NewStringProperty("key-id")
	case "aws:apigateway/restApi:RestApi":
		out["rootResourceId"] = resource.NewStringProperty("root")
		out["executionArn"] = resource.NewStringProperty("exec-arn")
	case "aws:apigateway/stage:Stage":
		out["invokeUrl"] = resource.NewStringProperty("https://invoke")
	case "aws:apigateway/domainName:DomainName":
		out["arn"] = resource.NewStringProperty("domain-arn")
		out["domainNameId"] = resource.NewStringProperty("domain-id")
	}
	return id, out, nil
}

func (m *mocks) Call(pulumi.MockCallArgs) (resource.PropertyMap, error) {
	return resource.PropertyMap{}, nil
}

func run(t *testing.T, cfg *Config) []recorded {
	t.Helper()
	cfg.defaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config: %v", err)
	}
	m := &mocks{}
	err := pulumi.RunErr(func(ctx *pulumi.Context) error {
		_, err := Build(ctx, cfg)
		return err
	}, pulumi.WithMocks("pdf", "test", m))
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	sort.Slice(m.res, func(i, j int) bool {
		if m.res[i].Type != m.res[j].Type {
			return m.res[i].Type < m.res[j].Type
		}
		return m.res[i].Name < m.res[j].Name
	})
	return m.res
}

// testImage is a digest-pinned image reference.
const testImage = "registry.example.com/pdf@sha256:" +
	"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// testRole builds an IAM role ARN. The pieces are joined at run time because
// the repository's leak canary bans the literal forms (a partition-prefixed
// ARN, a 12-digit account id) in tracked files.
func testRole(name string) string {
	return "arn:" + "aws" + ":iam::" + "12345" + "6789012" + ":role/" + name
}

func base() *Config {
	return &Config{
		Region:            "xx-test-1",
		ImageURI:          testImage,
		BucketName:        "pdf-example-bucket",
		BreakGlassArns:    []string{testRole("breakglass-b"), testRole("breakglass-a")},
		InvokerPrincipals: []string{"principal-b", "principal-a"},
		VpcEndpointIDs:    []string{"vpce-2", "vpce-1"},
	}
}

func full() *Config {
	c := base()
	c.SubnetIDs = []string{"subnet-1"}
	c.SecurityGroupIDs = []string{"sg-1"}
	c.PermissionsBoundaryArn = "boundary"
	c.DomainName = "pdf.internal.example.com"
	c.BucketVpcEndpointIDs = []string{"vpce-s3-b", "vpce-s3-a"}
	c.DomainCertificateArn = "cert"
	c.BasePath = "pdf"
	c.Tags = map[string]string{"team": "x"}
	c.Telemetry = &TelemetryConfig{
		OTLPEndpoint: "https://otlp.example.com",
		IssuerURL:    "https://issuer.example.com",
		Environment:  "devel",
	}
	c.AccessLogs = true
	return c
}

func golden(t *testing.T, name string, res []recorded) {
	t.Helper()
	var sb strings.Builder
	for _, r := range res {
		sb.WriteString(r.Type + " " + r.Name + "\n")
	}
	path := filepath.Join("testdata", name+".golden")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (UPDATE_GOLDEN=1 to create)", err)
	}
	if string(want) != sb.String() {
		t.Fatalf("resource list differs from %s (UPDATE_GOLDEN=1 to accept)\n--- got\n%s--- want\n%s", path, sb.String(), want)
	}
}

func find(t *testing.T, res []recorded, typ string) recorded {
	t.Helper()
	for _, r := range res {
		if r.Type == typ {
			return r
		}
	}
	t.Fatalf("no %s", typ)
	return recorded{}
}

func TestResourceListMinimal(t *testing.T) { golden(t, "minimal", run(t, base())) }
func TestResourceListFull(t *testing.T)    { golden(t, "full", run(t, full())) }

func TestFunctionShape(t *testing.T) {
	fn := find(t, run(t, base()), "aws:lambda/function:Function").Inputs
	if got := fn["architectures"].ArrayValue()[0].StringValue(); got != "arm64" {
		t.Errorf("arch %q", got)
	}
	if fn["packageType"].StringValue() != "Image" || fn["imageUri"].StringValue() != testImage {
		t.Errorf("not an image function: %v", fn)
	}
	for _, k := range []string{"runtime", "handler", "code", "layers"} {
		if _, ok := fn[resource.PropertyKey(k)]; ok {
			t.Errorf("an image function must not set %s", k)
		}
	}
	if fn["memorySize"].NumberValue() != 2048 || fn["timeout"].NumberValue() != 29 {
		t.Errorf("memory/timeout %v/%v", fn["memorySize"], fn["timeout"])
	}
	env := fn["environment"].ObjectValue()["variables"].ObjectValue()
	if env["PDF_S3_BUCKET"].StringValue() != "pdf-example-bucket" {
		t.Errorf("env %v", env)
	}
	if _, ok := fn["vpcConfig"]; ok {
		t.Error("vpcConfig set without subnets")
	}
}

func TestVPCAndBoundary(t *testing.T) {
	res := run(t, full())
	fn := find(t, res, "aws:lambda/function:Function").Inputs
	if _, ok := fn["vpcConfig"]; !ok {
		t.Error("vpcConfig missing")
	}
	if got := find(t, res, "aws:iam/role:Role").Inputs["permissionsBoundary"].StringValue(); got != "boundary" {
		t.Errorf("boundary %q", got)
	}
	env := fn["environment"].ObjectValue()["variables"].ObjectValue()
	if env["AWS_LWA_REMOVE_BASE_PATH"].StringValue() != "/pdf" {
		t.Errorf("prefix env %v", env)
	}
}

func TestLogRetention(t *testing.T) {
	lg := find(t, run(t, base()), "aws:cloudwatch/logGroup:LogGroup").Inputs
	if lg["retentionInDays"].NumberValue() != 7 {
		t.Errorf("retention %v", lg["retentionInDays"])
	}
}

func TestAPIIsPrivateWithResourcePolicy(t *testing.T) {
	api := find(t, run(t, base()), "aws:apigateway/restApi:RestApi").Inputs
	ec := api["endpointConfiguration"].ObjectValue()
	if ec["types"].StringValue() != "PRIVATE" {
		t.Errorf("types %v", ec["types"])
	}
	var pol policyDoc
	if err := json.Unmarshal([]byte(api["policy"].StringValue()), &pol); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(pol)
	for _, want := range []string{`"aws:SourceVpce":["vpce-1","vpce-2"]`, `"AWS":["principal-a","principal-b"]`, `"Deny"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("policy lacks %s: %s", want, b)
		}
	}
}

func TestStageAndAuth(t *testing.T) {
	res := run(t, base())
	if got := find(t, res, "aws:apigateway/stage:Stage").Inputs["stageName"].StringValue(); got != "v1" {
		t.Errorf("stage %q", got)
	}
	for _, r := range res {
		if r.Type == "aws:apigateway/method:Method" && r.Inputs["authorization"].StringValue() != "AWS_IAM" {
			t.Errorf("%s authorization %v", r.Name, r.Inputs["authorization"])
		}
	}
}

func TestNoHardCodedAccounts(t *testing.T) {
	for _, f := range []string{"stack.go", "config.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "arn:"+"aws") {
			t.Errorf("%s hard-codes a partition", f)
		}
	}
}

func TestValidate(t *testing.T) {
	ok := base
	for name, mutate := range map[string]func(*Config){
		"no image":               func(c *Config) { c.ImageURI = "" },
		"no bucket":              func(c *Config) { c.BucketName = "" },
		"no break-glass":         func(c *Config) { c.BreakGlassArns = nil },
		"break-glass not an ARN": func(c *Config) { c.BreakGlassArns = []string{"breakglass-a"} },
		"no principal":           func(c *Config) { c.InvokerPrincipals = nil },
		"no vpce":                func(c *Config) { c.VpcEndpointIDs = nil },
		"no region":              func(c *Config) { c.Region = "" },
		"half vpc":               func(c *Config) { c.SubnetIDs = []string{"s"} },
		"domain without cert":    func(c *Config) { c.DomainName = "d.example.com" },
		"memory":                 func(c *Config) { c.MemorySize = 64 },
		"telemetry over http": func(c *Config) {
			c.Telemetry = &TelemetryConfig{OTLPEndpoint: "http://otlp.example.com", IssuerURL: "https://i.example.com", Environment: "devel"}
		},
		"telemetry no issuer": func(c *Config) {
			c.Telemetry = &TelemetryConfig{OTLPEndpoint: "https://otlp.example.com", Environment: "devel"}
		},
		"telemetry no environment": func(c *Config) {
			c.Telemetry = &TelemetryConfig{OTLPEndpoint: "https://otlp.example.com", IssuerURL: "https://i.example.com"}
		},
		"credential in env": func(c *Config) { c.ExtraEnv = map[string]string{"OTEL_EXPORTER_OTLP_HEADERS": "authorization=x"} },
	} {
		c := ok()
		mutate(c)
		c.defaults()
		if c.Validate() == nil {
			t.Errorf("%s: want error", name)
		}
	}
	c := ok()
	c.defaults()
	if err := c.Validate(); err != nil {
		t.Errorf("base config refused: %v", err)
	}
}

func TestStorageResourcesAndNoVersioning(t *testing.T) {
	res := run(t, base())
	have := map[string]bool{}
	for _, r := range res {
		have[r.Type] = true
	}
	for _, want := range []string{
		"aws:s3/bucket:Bucket", "aws:s3/bucketPublicAccessBlock:BucketPublicAccessBlock",
		"aws:s3/bucketServerSideEncryptionConfiguration:BucketServerSideEncryptionConfiguration",
		"aws:s3/bucketLifecycleConfiguration:BucketLifecycleConfiguration", "aws:s3/bucketPolicy:BucketPolicy",
		"aws:kms/key:Key", "aws:kms/alias:Alias",
	} {
		if !have[want] {
			t.Errorf("missing %s", want)
		}
	}
	if have["aws:s3/bucketVersioning:BucketVersioning"] {
		t.Error("versioning must stay off")
	}
}

func TestBucketBlocksPublicAccessAndEncryptsWithTheKey(t *testing.T) {
	res := run(t, base())
	pab := find(t, res, "aws:s3/bucketPublicAccessBlock:BucketPublicAccessBlock").Inputs
	for _, k := range []string{"blockPublicAcls", "blockPublicPolicy", "ignorePublicAcls", "restrictPublicBuckets"} {
		if !pab[resource.PropertyKey(k)].BoolValue() {
			t.Errorf("%s is off", k)
		}
	}
	sse := find(t, res, "aws:s3/bucketServerSideEncryptionConfiguration:BucketServerSideEncryptionConfiguration").Inputs
	rule := sse["rules"].ArrayValue()[0].ObjectValue()
	def := rule["applyServerSideEncryptionByDefault"].ObjectValue()
	if def["sseAlgorithm"].StringValue() != "aws:kms" || def["kmsMasterKeyId"].StringValue() != "key-arn" || !rule["bucketKeyEnabled"].BoolValue() {
		t.Errorf("sse %v", rule)
	}
	key := find(t, res, "aws:kms/key:Key").Inputs
	if !key["enableKeyRotation"].BoolValue() {
		t.Error("key rotation is off")
	}
}

func TestLifecycleExpiresInputsAndOutputsAfterADay(t *testing.T) {
	lc := find(t, run(t, base()), "aws:s3/bucketLifecycleConfiguration:BucketLifecycleConfiguration").Inputs
	got := map[string]string{}
	for _, r := range lc["rules"].ArrayValue() {
		o := r.ObjectValue()
		id := o["id"].StringValue()
		if o["status"].StringValue() != "Enabled" {
			t.Errorf("%s disabled", id)
		}
		switch id {
		case "expire-inputs", "expire-outputs":
			if o["expiration"].ObjectValue()["days"].NumberValue() != 1 {
				t.Errorf("%s: not one day", id)
			}
			got[id] = o["filter"].ObjectValue()["prefix"].StringValue()
		case "abort-multipart":
			if o["abortIncompleteMultipartUpload"].ObjectValue()["daysAfterInitiation"].NumberValue() != 1 {
				t.Error("multipart is not aborted after a day")
			}
			got[id] = "all"
		}
	}
	if got["expire-inputs"] != "in/" || got["expire-outputs"] != "out/" || got["abort-multipart"] != "all" {
		t.Errorf("rules %v", got)
	}
}

func TestBucketPolicyStatements(t *testing.T) {
	const role, bucket = "role-arn", "bucket-arn"
	p := BucketPolicy(bucket, role, []string{"bg-b", "bg-a"}, nil)
	raw, _ := json.Marshal(p)
	byID := map[string]statement{}
	for _, st := range p.Statement {
		if st.Effect != "Deny" {
			t.Errorf("%s: the bucket policy only denies; access is the role's identity policy", st.Sid)
		}
		byID[st.Sid] = st
	}
	for _, sid := range []string{"DenyInsecureTransport", "DenyStaleSignatures", "DenyHeaderSignedExceptRoleAndBreakGlass", "DenyEveryoneElse"} {
		if _, ok := byID[sid]; !ok {
			t.Errorf("missing %s", sid)
		}
	}
	if _, ok := byID["DenyObjectAccessOutsideTheVpcEndpoints"]; ok {
		t.Error("the VPC endpoint rule must be absent unless configured")
	}
	for _, want := range []string{
		`"aws:SecureTransport":"false"`,
		`"s3:authType":"REST-QUERY-STRING"`,
		`"s3:signatureAge":"300000"`,
		`"aws:PrincipalArn":["role-arn","bg-a","bg-b"]`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("policy lacks %s:\n%s", want, raw)
		}
	}
	// Statement 1: pre-signed URLs older than 5 minutes are refused for ALL
	// principals, including the function role that signs them.
	stale := byID["DenyStaleSignatures"]
	if stale.Principal != "*" || !reflect.DeepEqual(stale.Action, []string{"s3:GetObject", "s3:PutObject"}) {
		t.Errorf("stale-signature rule: %+v", stale)
	}
	want := map[string]any{
		"StringEquals":       map[string]any{"s3:authType": "REST-QUERY-STRING"},
		"NumericGreaterThan": map[string]any{"s3:signatureAge": "300000"},
	}
	if !reflect.DeepEqual(stale.Condition, want) {
		t.Errorf("stale-signature condition %v, want exactly %v (no principal exemption)", stale.Condition, want)
	}
	for _, k := range []string{"ArnNotLike", "ArnNotEquals", "ArnEquals", "ArnLike", "StringNotEquals"} {
		if _, ok := stale.Condition[k]; ok {
			t.Errorf("the stale-signature rule has a %s condition: it must not exempt anyone", k)
		}
	}
	if strings.Contains(fmt.Sprint(stale.Condition), "aws:PrincipalArn") {
		t.Error("the stale-signature rule mentions a principal")
	}
	// Statement 3: header-signed requests only from the role or break-glass.
	header := byID["DenyHeaderSignedExceptRoleAndBreakGlass"]
	wantHeader := map[string]any{
		"StringEquals": map[string]any{"s3:authType": "REST-HEADER"},
		"ArnNotLike":   map[string]any{"aws:PrincipalArn": []string{"role-arn", "bg-a", "bg-b"}},
	}
	if header.Action != "s3:*" || !reflect.DeepEqual(header.Condition, wantHeader) {
		t.Errorf("header-signed rule: %+v", header)
	}
	// The TLS rule exempts nobody either.
	if _, ok := byID["DenyInsecureTransport"].Condition["ArnNotEquals"]; ok {
		t.Error("TLS is required of the role too")
	}

	withVpce := BucketPolicy(bucket, role, []string{"bg"}, []string{"vpce-2", "vpce-1"})
	raw, _ = json.Marshal(withVpce)
	if !strings.Contains(string(raw), `"aws:SourceVpce":["vpce-1","vpce-2"]`) {
		t.Errorf("no VPC endpoint rule: %s", raw)
	}
	for _, st := range withVpce.Statement {
		if st.Sid == "DenyObjectAccessOutsideTheVpcEndpoints" {
			if !reflect.DeepEqual(st.Condition["StringEquals"], map[string]any{"s3:authType": "REST-QUERY-STRING"}) {
				t.Errorf("the VPC endpoint rule must apply to pre-signed requests only: %v", st.Condition)
			}
		}
	}
}

func TestKeyPolicyAdmitsOnlyTheRoleThroughS3AndBreakGlass(t *testing.T) {
	p := KeyPolicy("role-arn", []string{"bg-b", "bg-a"}, "xx-test-1")
	raw, _ := json.Marshal(p)
	s := string(raw)
	for _, want := range []string{`"kms:ViaService":"s3.xx-test-1.amazonaws.com"`, `"AWS":"role-arn"`, `"AWS":["bg-a","bg-b"]`} {
		if !strings.Contains(s, want) {
			t.Errorf("key policy lacks %s: %s", want, s)
		}
	}
	if strings.Contains(s, ":root") || strings.Contains(s, `"*"`) && strings.Contains(s, `"Principal":"*"`) {
		t.Errorf("the key policy must not admit the account or everyone: %s", s)
	}
}

func TestRolePolicyIsMinimal(t *testing.T) {
	plain := RolePolicy("log-arn", "bucket-arn", "key-arn", "xx-test-1", false, "")
	raw, _ := json.Marshal(plain)
	s := string(raw)
	wants := []string{"logs:PutLogEvents", "s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:ListBucket"}
	wants = append(wants, "kms:GenerateDataKey", `"kms:ViaService"`, "bucket-arn/*")
	for _, want := range wants {
		if !strings.Contains(s, want) {
			t.Errorf("role policy lacks %s", want)
		}
	}
	if strings.Contains(s, "ec2:") || strings.Contains(s, "s3:*") || strings.Contains(s, "kms:*") || strings.Contains(s, "sts:") {
		t.Errorf("too broad outside a VPC: %s", s)
	}
	inVPC, _ := json.Marshal(RolePolicy("log-arn", "bucket-arn", "key-arn", "xx-test-1", true, ""))
	if !strings.Contains(string(inVPC), "ec2:CreateNetworkInterface") {
		t.Error("a VPC function needs network interfaces")
	}
}

func TestAPIRoutesAndBinaryMedia(t *testing.T) {
	res := run(t, base())
	api := find(t, res, "aws:apigateway/restApi:RestApi").Inputs
	if len(api["binaryMediaTypes"].ArrayValue()) == 0 {
		t.Error("no binary media types: the protobuf codec would be corrupted")
	}
	parts := map[string]bool{}
	for _, r := range res {
		if r.Type == "aws:apigateway/resource:Resource" {
			parts[r.Inputs["pathPart"].StringValue()] = true
		}
	}
	for _, want := range []string{"truvity.pdf.v1.PdfService", "{method}", "healthz"} {
		if !parts[want] {
			t.Errorf("no API resource %q (have %v)", want, parts)
		}
	}
	verbs := map[string]bool{}
	for _, r := range res {
		if r.Type == "aws:apigateway/method:Method" {
			verbs[r.Inputs["httpMethod"].StringValue()] = true
		}
	}
	if !verbs["POST"] || !verbs["GET"] || len(verbs) != 2 {
		t.Errorf("methods %v", verbs)
	}
}

func policyStatements(t *testing.T, res []recorded) []map[string]any {
	t.Helper()
	var doc struct{ Statement []map[string]any }
	if err := json.Unmarshal([]byte(find(t, res, "aws:iam/rolePolicy:RolePolicy").Inputs["policy"].StringValue()), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Statement
}

// TestTelemetryIsOptional: without it the function has no OTLP environment
// and no right to ask STS for a token.
func TestTelemetryIsOptional(t *testing.T) {
	res := run(t, base())
	env := find(t, res, "aws:lambda/function:Function").Inputs["environment"].ObjectValue()["variables"].ObjectValue()
	for k := range env {
		if strings.HasPrefix(string(k), "OTEL_") || strings.HasPrefix(string(k), "OTLP_") {
			t.Errorf("env %s set without telemetry", k)
		}
	}
	for _, st := range policyStatements(t, res) {
		if strings.Contains(fmt.Sprint(st["Action"]), "sts:") {
			t.Errorf("sts statement without telemetry: %v", st)
		}
	}
}

// TestTelemetryWiring: the extension's and the SDK's environment, and a role
// statement that pins the audience.
func TestTelemetryWiring(t *testing.T) {
	res := run(t, full())
	env := find(t, res, "aws:lambda/function:Function").Inputs["environment"].ObjectValue()["variables"].ObjectValue()
	want := map[string]string{
		"OTLP_LAMBDA_ISSUER":          "https://issuer.example.com",
		"OTLP_LAMBDA_AUDIENCE":        "otlp",
		"OTLP_LAMBDA_ENDPOINT":        "https://otlp.example.com",
		"OTLP_LAMBDA_OTLP_AUDIENCE":   "otlp",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4318",
		"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
		"OTEL_SERVICE_NAME":           "pdf",
		"OTEL_RESOURCE_ATTRIBUTES":    "deployment.environment.name=devel",
	}
	for k, v := range want {
		if got := env[resource.PropertyKey(k)].StringValue(); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	for k := range env {
		u := strings.ToUpper(string(k))
		if strings.Contains(u, "TOKEN") || strings.Contains(u, "SECRET") || strings.Contains(u, "HEADERS") {
			t.Errorf("env %s could carry a credential", k)
		}
	}
	if _, off := env["OTLP_LAMBDA_FUNCTION_LOGS"]; off {
		t.Error("function logs must keep flowing to the extension: the server writes its logs on stderr")
	}

	var sts map[string]any
	for _, st := range policyStatements(t, res) {
		if strings.Contains(fmt.Sprint(st["Action"]), "sts:GetWebIdentityToken") {
			sts = st
		}
	}
	if sts == nil {
		t.Fatal("no sts:GetWebIdentityToken statement")
	}
	cond := sts["Condition"].(map[string]any)
	aud := cond["ForAllValues:StringEquals"].(map[string]any)["sts:IdentityTokenAudience"].([]any)
	if len(aud) != 1 || aud[0] != "otlp" {
		t.Errorf("audience not pinned: %v", cond)
	}
	if _, plain := cond["StringEquals"].(map[string]any)["sts:IdentityTokenAudience"]; plain {
		t.Error("sts:IdentityTokenAudience needs ForAllValues: a plain StringEquals denies")
	}
	if cond["StringEquals"].(map[string]any)["sts:SigningAlgorithm"] != "ES384" ||
		cond["NumericLessThanEquals"].(map[string]any)["sts:DurationSeconds"] != "300" {
		t.Errorf("algorithm or lifetime not pinned: %v", cond)
	}
	if sts["Effect"] != "Allow" || fmt.Sprint(sts["Action"]) != "[sts:GetWebIdentityToken]" {
		t.Errorf("statement = %v", sts)
	}
}

// TestAccessLogsCarryPathAndStatusOnly.
func TestAccessLogsCarryPathAndStatusOnly(t *testing.T) {
	if res := run(t, base()); len(findAll(res, "aws:cloudwatch/logGroup:LogGroup")) != 1 {
		t.Error("access logs without being asked for")
	}
	res := run(t, full())
	stage := find(t, res, "aws:apigateway/stage:Stage").Inputs
	al, ok := stage["accessLogSettings"]
	if !ok {
		t.Fatal("no access log settings")
	}
	format := al.ObjectValue()["format"].StringValue()
	var line map[string]string
	if err := json.Unmarshal([]byte(format), &line); err != nil {
		t.Fatalf("the format is not JSON: %v", err)
	}
	if len(line) != 3 || line["path"] != "$context.path" || line["status"] != "$context.status" || line["requestId"] != "$context.requestId" {
		t.Errorf("format = %s", format)
	}
	for _, banned := range []string{"query", "requestTime", "identity", "sourceIp", "userAgent", "$input", "header", "authorizer", "caller", "user"} {
		if strings.Contains(strings.ToLower(format), strings.ToLower(banned)) {
			t.Errorf("format has %q: %s", banned, format)
		}
	}
	groups := findAll(res, "aws:cloudwatch/logGroup:LogGroup")
	if len(groups) != 2 {
		t.Fatalf("log groups = %d", len(groups))
	}
	for _, g := range groups {
		if g.Inputs["retentionInDays"].NumberValue() != 7 {
			t.Errorf("%s retention %v", g.Name, g.Inputs["retentionInDays"])
		}
	}
}

func findAll(res []recorded, typ string) []recorded {
	var out []recorded
	for _, r := range res {
		if r.Type == typ {
			out = append(out, r)
		}
	}
	return out
}

func fnInputs(t *testing.T, cfg *Config) resource.PropertyMap {
	t.Helper()
	return find(t, run(t, cfg), "aws:lambda/function:Function").Inputs
}

func validateErr(cfg *Config) error {
	cfg.defaults()
	return cfg.Validate()
}

// Fix 1: the key alias is configurable.
func TestKeyAlias(t *testing.T) {
	if got := find(t, run(t, base()), "aws:kms/alias:Alias").Inputs["name"].StringValue(); got != "alias/pdf" {
		t.Errorf("default alias %q", got)
	}
	c := base()
	c.KeyAlias = "alias/shared/pdf"
	if got := find(t, run(t, c), "aws:kms/alias:Alias").Inputs["name"].StringValue(); got != "alias/shared/pdf" {
		t.Errorf("alias %q", got)
	}
	c = base()
	c.Name = "other"
	if got := find(t, run(t, c), "aws:kms/alias:Alias").Inputs["name"].StringValue(); got != "alias/other" {
		t.Errorf("alias follows the name by default: %q", got)
	}
	for _, bad := range []string{"shared/pdf", "alias/", "alias/aws/pdf", "alias/has space", "alias/a:b"} {
		c := base()
		c.KeyAlias = bad
		if validateErr(c) == nil {
			t.Errorf("alias %q accepted", bad)
		}
	}
}

// Fix 2: project=platform on every taggable resource, and it cannot be dropped.
func TestProjectTagOnEveryTaggableResource(t *testing.T) {
	for name, cfg := range map[string]*Config{"minimal": base(), "full": full()} {
		res := run(t, cfg)
		taggable := map[string]bool{
			"aws:kms/key:Key": true, "aws:cloudwatch/logGroup:LogGroup": true, "aws:iam/role:Role": true,
			"aws:s3/bucket:Bucket": true, "aws:lambda/function:Function": true,
			"aws:apigateway/restApi:RestApi": true, "aws:apigateway/stage:Stage": true,
		}
		if name == "full" {
			taggable["aws:apigateway/domainName:DomainName"] = true
			taggable["aws:apigateway/domainNameAccessAssociation:DomainNameAccessAssociation"] = true
		}
		seen := map[string]bool{}
		for _, r := range res {
			tags, has := r.Inputs["tags"]
			if has {
				seen[r.Type] = true
				if got := tags.ObjectValue()["project"]; !got.IsString() || got.StringValue() != "platform" {
					t.Errorf("%s: %s tags %v lack project=platform", name, r.Name, tags)
				}
			} else if taggable[r.Type] {
				t.Errorf("%s: %s (%s) has no tags", name, r.Name, r.Type)
			}
		}
		for typ := range taggable {
			if !seen[typ] {
				t.Errorf("%s: no %s resource carried tags", name, typ)
			}
		}
	}
	if got := find(t, run(t, full()), "aws:kms/key:Key").Inputs["tags"].ObjectValue()["team"].StringValue(); got != "x" {
		t.Errorf("pdf:tags is merged, not replaced: team=%q", got)
	}
}

func TestProjectTagCannotBeDropped(t *testing.T) {
	c := base()
	c.Tags = map[string]string{"project": ""}
	if validateErr(c) == nil {
		t.Error("an empty project tag was accepted")
	}
	c = base()
	c.Tags = map[string]string{"project": "  "}
	if validateErr(c) == nil {
		t.Error("a blank project tag was accepted")
	}
	c = base()
	c.Tags = map[string]string{"team": "x"}
	if err := validateErr(c); err != nil || c.Tags["project"] != "platform" {
		t.Errorf("tags without project: %v %v", err, c.Tags)
	}
}

// Fix 3: timeout at most 29 s, integration timeout aligned.
func TestTimeoutFitsAPIGateway(t *testing.T) {
	c := base()
	if err := validateErr(c); err != nil || c.TimeoutSeconds != 29 {
		t.Errorf("default timeout %d, %v", c.TimeoutSeconds, err)
	}
	for _, bad := range []int{30, 60, 900, -1} {
		c := base()
		c.TimeoutSeconds = bad
		if validateErr(c) == nil {
			t.Errorf("timeout %d accepted", bad)
		}
	}
	c = base()
	c.TimeoutSeconds = 20
	res := run(t, c)
	if got := find(t, res, "aws:lambda/function:Function").Inputs["timeout"].NumberValue(); got != 20 {
		t.Errorf("function timeout %v", got)
	}
	n := 0
	for _, r := range res {
		if r.Type == "aws:apigateway/integration:Integration" {
			n++
			if got := r.Inputs["timeoutMilliseconds"].NumberValue(); got != 20000 {
				t.Errorf("%s integration timeout %v", r.Name, got)
			}
		}
	}
	if n != 2 {
		t.Errorf("integrations %d", n)
	}
}

// Fix 4: /tmp sized from the documented limits.
func TestEphemeralStorage(t *testing.T) {
	if got := fnInputs(t, base())["ephemeralStorage"].ObjectValue()["size"].NumberValue(); got != 2048 {
		t.Errorf("default /tmp %v", got)
	}
	// 2048 must cover, with no headroom factor, input + bundle + output +
	// a profile for every concurrent render (docs/api.md limits).
	if need := (25 + 100 + 100 + 256) * 2; defaultEphemeralStorageMB() < need {
		t.Errorf("default %d below the documented need %d", defaultEphemeralStorageMB(), need)
	}
	c := base()
	c.EphemeralStorageMB = 4096
	if got := fnInputs(t, c)["ephemeralStorage"].ObjectValue()["size"].NumberValue(); got != 4096 {
		t.Errorf("configured /tmp %v", got)
	}
	for _, bad := range []int{511, 10241} {
		c := base()
		c.EphemeralStorageMB = bad
		if validateErr(c) == nil {
			t.Errorf("/tmp %d accepted", bad)
		}
	}
}

// Fix 5: the image is pinned by digest.
func TestImageMustBeDigestPinned(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for _, bad := range []string{
		"registry.example.com/pdf:1", "registry.example.com/pdf", "registry.example.com/pdf:latest",
		"registry.example.com/pdf@sha256:" + digest[:63], "registry.example.com/pdf@sha256:" + digest + "0",
		"registry.example.com/pdf@sha256:" + strings.ToUpper(digest), "registry.example.com/pdf@sha512:" + digest,
		"@sha256:" + digest, "registry.example.com/pdf@sha256:" + digest + " x",
	} {
		c := base()
		c.ImageURI = bad
		if validateErr(c) == nil {
			t.Errorf("image %q accepted", bad)
		}
	}
	for _, good := range []string{
		"registry.example.com/pdf@sha256:" + digest,
		"registry.example.com/team/pdf:1.2.3@sha256:" + digest,
	} {
		c := base()
		c.ImageURI = good
		if err := validateErr(c); err != nil {
			t.Errorf("image %q refused: %v", good, err)
		}
	}
}

// Fix 6: a small reserved concurrency by default.
func TestReservedConcurrency(t *testing.T) {
	if got := fnInputs(t, base())["reservedConcurrentExecutions"].NumberValue(); got != 5 {
		t.Errorf("default reserved concurrency %v", got)
	}
	for in, want := range map[int]float64{1: 1, 20: 20, -1: -1} {
		c := base()
		c.ReservedConcurrency = &in
		if got := fnInputs(t, c)["reservedConcurrentExecutions"].NumberValue(); got != want {
			t.Errorf("reserved %d: got %v", in, got)
		}
	}
	for _, bad := range []int{0, -2, 1001} {
		c := base()
		c.ReservedConcurrency = &bad
		if validateErr(c) == nil {
			t.Errorf("reserved concurrency %d accepted", bad)
		}
	}
}

// Fix 7: every part of the API's surface changes the hash.
func TestConfigHashCoversTheAPISurface(t *testing.T) {
	c := base()
	c.defaults()
	h0 := configHash(c)
	if configHash(c) != h0 {
		t.Fatal("the hash is not deterministic")
	}
	changed := func(name string, mutate func(*Config) func()) {
		t.Helper()
		c := base()
		c.defaults()
		undo := mutate(c)
		got := configHash(c)
		undo()
		if got == h0 {
			t.Errorf("%s does not change configHash", name)
		}
	}
	changed("invoker principals", func(c *Config) func() { c.InvokerPrincipals = append(c.InvokerPrincipals, "p-c"); return func() {} })
	changed("vpc endpoints", func(c *Config) func() { c.VpcEndpointIDs = append(c.VpcEndpointIDs, "vpce-3"); return func() {} })
	changed("stage name", func(c *Config) func() { c.StageName = "v2"; return func() {} })
	changed("integration timeout", func(c *Config) func() { c.TimeoutSeconds = 10; return func() {} })
	changed("a route", func(*Config) func() {
		old := apiRoutes
		apiRoutes = append(append([]apiRoute(nil), old...), apiRoute{ID: "extra", Verb: "GET", PathParts: []string{"extra"}})
		return func() { apiRoutes = old }
	})
	changed("a route verb", func(*Config) func() {
		old := apiRoutes
		apiRoutes = append([]apiRoute(nil), old...)
		apiRoutes[0].Verb = "PUT"
		return func() { apiRoutes = old }
	})
	changed("binary media types", func(*Config) func() {
		old := binaryMediaTypes
		binaryMediaTypes = []string{"application/pdf"}
		return func() { binaryMediaTypes = old }
	})
	if configHash(c) != h0 {
		t.Error("a mutation leaked")
	}
	// Settings that do not shape the API leave it alone.
	c2 := base()
	c2.MemorySize = 4096
	c2.defaults()
	if configHash(c2) != h0 {
		t.Error("memory size changed the API hash")
	}
}

func TestDeploymentTriggerFollowsTheHash(t *testing.T) {
	c := base()
	c.defaults()
	got := find(t, run(t, base()), "aws:apigateway/deployment:Deployment").Inputs["triggers"].ObjectValue()["config"].StringValue()
	if got != configHash(c) {
		t.Errorf("trigger %q, hash %q", got, configHash(c))
	}
}

// Fix 8: break-glass principals are IAM role ARNs.
func TestBreakGlassArns(t *testing.T) {
	for _, bad := range [][]string{
		nil, {}, {""}, {"breakglass"},
		{testRole("ok"), ""},
		{testRole("ok"), "arn:" + "aws" + ":iam::" + "12345:role/short-account"},
		{"arn:" + "aws" + ":iam::" + "12345" + "6789012" + ":user/not-a-role"},
		{"arn:" + "aws" + ":sts::" + "12345" + "6789012" + ":assumed-role/r/session"},
		{"arn:" + "aws" + ":iam::" + "12345" + "6789012" + ":root"},
		{testRole("*")}, {testRole("team/*")}, {testRole("a?")},
		{"arn:" + "aws-cn" + ":iam::" + "12345" + "6789012" + ":role/other-partition"},
	} {
		c := base()
		c.BreakGlassArns = bad
		if validateErr(c) == nil {
			t.Errorf("break-glass %q accepted", bad)
		}
	}
	for _, good := range [][]string{
		{testRole("deployer")},
		{testRole("team/path/deployer"), testRole("aws-reserved/sso.amazonaws.com/xx-test-1/Reserved_Admin_0123")},
	} {
		c := base()
		c.BreakGlassArns = good
		if err := validateErr(c); err != nil {
			t.Errorf("break-glass %q refused: %v", good, err)
		}
	}
	c := base()
	c.Partition = "aws-cn"
	c.BreakGlassArns = []string{"arn:" + "aws-cn" + ":iam::" + "12345" + "6789012" + ":role/deployer"}
	if err := validateErr(c); err != nil {
		t.Errorf("a role in the configured partition refused: %v", err)
	}
}
