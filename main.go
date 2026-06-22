package main

import (
	"os"

	"github.com/aws/aws-cdk-go/awscdk/v2"
	jsii "github.com/aws/jsii-runtime-go"
	"github.com/vmontes/personal-hermes/hermes"
)

const defaultRegion = "eu-central-1"

func main() {
	defer jsii.Close()

	app := awscdk.NewApp(nil)

	region := os.Getenv("CDK_DEFAULT_REGION")
	if region == "" {
		region = defaultRegion
	}

	env := &awscdk.Environment{Region: jsii.String(region)}
	if account := os.Getenv("CDK_DEFAULT_ACCOUNT"); account != "" {
		env.Account = jsii.String(account)
	}

	hermes.NewHermesStack(app, "HermesStack", &hermes.HermesStackProps{
		StackProps: awscdk.StackProps{
			Env: env,
		},
	})

	app.Synth(nil)
}
