package hermes

import (
	"github.com/aws/aws-cdk-go/awscdk/v2"
)

type HermesStackProps struct {
	awscdk.StackProps
}

func ptr[T any](v T) *T { return &v }

func strPtr(s string) *string { return ptr(s) }
