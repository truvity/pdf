package main

import "sort"

type policyDoc struct {
	Version   string      `json:"Version"`
	Statement []statement `json:"Statement"`
}

type statement struct {
	Sid       string         `json:"Sid,omitempty"`
	Effect    string         `json:"Effect"`
	Principal any            `json:"Principal,omitempty"`
	Action    any            `json:"Action"`
	Resource  any            `json:"Resource,omitempty"`
	Condition map[string]any `json:"Condition,omitempty"`
}

const policyVersion = "2012-10-17"

// SignatureAgeMillis is the oldest a pre-signed signature may be when used:
// five minutes, matching the X-Amz-Expires the service signs (300 seconds).
const SignatureAgeMillis = "300000"

// invokePolicy allows the configured principals to invoke through the
// configured endpoints and denies every other path in.
func invokePolicy(cfg *Config, resource string) policyDoc {
	ids := sorted(cfg.VpcEndpointIDs)
	return policyDoc{Version: policyVersion, Statement: []statement{
		{
			Effect:    "Allow",
			Principal: map[string]any{"AWS": sorted(cfg.InvokerPrincipals)},
			Action:    "execute-api:Invoke",
			Resource:  resource,
			Condition: map[string]any{"StringEquals": map[string]any{"aws:SourceVpce": ids}},
		},
		{
			Effect:    "Deny",
			Principal: "*",
			Action:    "execute-api:Invoke",
			Resource:  resource,
			Condition: map[string]any{"StringNotEquals": map[string]any{"aws:SourceVpce": ids}},
		},
	}}
}

// BucketPolicy only denies; access itself is the function role's identity
// policy. Deny statements, in the order they are built:
//   - DenyInsecureTransport: no plain HTTP, for anyone;
//   - DenyStaleSignatures: a query-string (pre-signed) request whose signature
//     is older than five minutes is refused for ALL principals, with no
//     exemption, so it binds the URLs the function role signs as well;
//   - DenyHeaderSignedExceptRoleAndBreakGlass: header-signed requests are
//     refused unless the principal is the function role or break-glass (the
//     deployer goes through break-glass);
//   - DenyEveryoneElse: every action is refused unless the principal is the
//     function role or break-glass (a pre-signed URL carries its signer's
//     identity, so the URLs the role signs pass here and are bound by the
//     age rule above);
//   - optionally, DenyObjectAccessOutsideTheVpcEndpoints: pre-signed requests
//     must arrive through the listed VPC endpoints. Header-signed calls are
//     not subject to it, so the function's own calls are not affected.
func BucketPolicy(bucketArn, roleArn string, breakGlass, vpces []string) policyDoc {
	both := []string{bucketArn, bucketArn + "/*"}
	objects := bucketArn + "/*"
	admitted := append([]string{roleArn}, sorted(breakGlass)...)
	stmts := []statement{
		{
			Sid: "DenyInsecureTransport", Effect: "Deny", Principal: "*", Action: "s3:*", Resource: both,
			Condition: map[string]any{"Bool": map[string]any{"aws:SecureTransport": "false"}},
		},
		{
			Sid: "DenyStaleSignatures", Effect: "Deny", Principal: "*",
			Action: []string{"s3:GetObject", "s3:PutObject"}, Resource: objects,
			Condition: map[string]any{
				"StringEquals":       map[string]any{"s3:authType": "REST-QUERY-STRING"},
				"NumericGreaterThan": map[string]any{"s3:signatureAge": SignatureAgeMillis},
			},
		},
		{
			Sid: "DenyHeaderSignedExceptRoleAndBreakGlass", Effect: "Deny", Principal: "*", Action: "s3:*", Resource: both,
			Condition: map[string]any{
				"StringEquals": map[string]any{"s3:authType": "REST-HEADER"},
				"ArnNotLike":   map[string]any{"aws:PrincipalArn": admitted},
			},
		},
		{
			Sid: "DenyEveryoneElse", Effect: "Deny", Principal: "*", Action: "s3:*", Resource: both,
			Condition: map[string]any{"ArnNotLike": map[string]any{"aws:PrincipalArn": admitted}},
		},
	}
	if len(vpces) > 0 {
		stmts = append(stmts, statement{
			Sid: "DenyObjectAccessOutsideTheVpcEndpoints", Effect: "Deny", Principal: "*",
			Action:   []string{"s3:GetObject", "s3:PutObject"},
			Resource: objects,
			Condition: map[string]any{
				"StringEquals":    map[string]any{"s3:authType": "REST-QUERY-STRING"},
				"StringNotEquals": map[string]any{"aws:SourceVpce": sorted(vpces)},
			},
		})
	}
	return policyDoc{Version: policyVersion, Statement: stmts}
}

// KeyPolicy admits the function role, only through S3, and the break-glass
// principals. There is no account-root statement on purpose: IAM policies
// elsewhere in the account cannot widen who may use this key.
func KeyPolicy(roleArn string, breakGlass []string, region string) policyDoc {
	return policyDoc{Version: policyVersion, Statement: []statement{
		{
			Sid: "FunctionRoleThroughS3", Effect: "Allow",
			Principal: map[string]any{"AWS": roleArn},
			Action:    []string{"kms:Encrypt", "kms:Decrypt", "kms:GenerateDataKey", "kms:DescribeKey"},
			Resource:  "*",
			Condition: map[string]any{"StringEquals": map[string]any{"kms:ViaService": "s3." + region + ".amazonaws.com"}},
		},
		{
			Sid: "BreakGlass", Effect: "Allow",
			Principal: map[string]any{"AWS": sorted(breakGlass)},
			Action:    "kms:*",
			Resource:  "*",
		},
	}}
}

// WebIdentityStatement lets the function role ask STS for the identity token
// the OTLP extension exchanges. sts:IdentityTokenAudience is a multi-valued key
// (the API takes a list of audiences), so it needs ForAllValues:StringEquals: a
// plain StringEquals is an implicit deny when the request carries the audience
// as a list. ForAllValues also passes on an empty set, which is safe here only
// because Audience is a required parameter of GetWebIdentityToken. The signing
// algorithm and the lifetime are pinned to what the extension asks for.
func WebIdentityStatement(audience string) statement {
	return statement{
		Sid: "OtlpIdentityToken", Effect: "Allow",
		Action:   []string{"sts:GetWebIdentityToken"},
		Resource: []string{"*"},
		Condition: map[string]any{
			"ForAllValues:StringEquals": map[string]any{"sts:IdentityTokenAudience": []string{audience}},
			"StringEquals":              map[string]any{"sts:SigningAlgorithm": "ES384"},
			"NumericLessThanEquals":     map[string]any{"sts:DurationSeconds": "300"},
		},
	}
}

// RolePolicy is the function role's permissions, and no more. A non-empty
// stsAudience adds the identity-token statement for the telemetry extension.
func RolePolicy(logGroupArn, bucketArn, keyArn, region string, inVPC bool, stsAudience string) policyDoc {
	stmts := []statement{
		{
			Sid: "Logs", Effect: "Allow",
			Action:   []string{"logs:CreateLogStream", "logs:PutLogEvents"},
			Resource: []string{logGroupArn + ":*"},
		},
		{
			// GetObject covers HEAD; DeleteObject consumes inputs.
			Sid: "Objects", Effect: "Allow",
			Action:   []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject"},
			Resource: []string{bucketArn + "/*"},
		},
		{
			// Without ListBucket, S3 answers 403 for a missing key, and the
			// service could not tell "absent" from "denied".
			Sid: "ListForHead", Effect: "Allow",
			Action:   []string{"s3:ListBucket"},
			Resource: []string{bucketArn},
		},
		{
			Sid: "KeyThroughS3", Effect: "Allow",
			Action:    []string{"kms:Encrypt", "kms:Decrypt", "kms:GenerateDataKey"},
			Resource:  []string{keyArn},
			Condition: map[string]any{"StringEquals": map[string]any{"kms:ViaService": "s3." + region + ".amazonaws.com"}},
		},
	}
	if inVPC {
		stmts = append(stmts, statement{
			Sid: "NetworkInterfaces", Effect: "Allow",
			Action: []string{
				"ec2:CreateNetworkInterface",
				"ec2:DescribeNetworkInterfaces",
				"ec2:DeleteNetworkInterface",
			},
			Resource: []string{"*"},
		})
	}
	if stsAudience != "" {
		stmts = append(stmts, WebIdentityStatement(stsAudience))
	}
	return policyDoc{Version: policyVersion, Statement: stmts}
}

func sorted(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
