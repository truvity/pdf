// Command deploy is the Pulumi program that runs truvity/pdf on AWS Lambda
// behind a private API Gateway REST API. All values come from stack
// configuration (namespace "pdf"); see README.md.
package main

import (
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

func main() {
	pulumi.Run(func(ctx *pulumi.Context) error {
		cfg, err := LoadConfig(ctx)
		if err != nil {
			return err
		}
		_, err = Build(ctx, cfg)
		return err
	})
}
