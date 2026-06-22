SHELL := /bin/zsh
export AWS_PROFILE ?= sso
export AWS_REGION ?= eu-central-1

.PHONY: help install sso synth deploy diff destroy test clean connect connect-cmd start stop

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}'

install: ## Install CDK CLI and go deps
	npm install -g aws-cdk
	go mod download

sso: ## Login to AWS SSO (opens browser)
	aws sso login --profile $(AWS_PROFILE)

synth: ## Synthesize CloudFormation
	cdk synth

diff: ## Show what would change
	cdk diff

deploy: ## Deploy the stack
	cdk deploy --require-approval never

destroy: ## Tear down the stack
	cdk destroy

test: ## Run unit tests
	go test ./...

clean: ## Remove build artifacts
	rm -rf cdk.out bin/

connect-cmd: ## Print the SSM connect command for the running instance
	@aws ec2 describe-instances \
		--filters "Name=tag:Project,Values=hermes" "Name=instance-state-name,Values=running" \
		--query "Reservations[].Instances[].[InstanceId,PublicIpAddress]" \
		--output text | head -1 | awk '{printf "aws ssm start-session --target %s --region $(AWS_REGION)\n", $$1}'

connect: ## Open an SSM session to the running instance
	@ID=$$(aws ec2 describe-instances \
		--filters "Name=tag:Project,Values=hermes" "Name=instance-state-name,Values=running" \
		--query "Reservations[].Instances[].InstanceId" \
		--output text | head -1); \
	if [ -z "$$ID" ]; then \
		echo "No running hermes instance found."; exit 1; \
	fi; \
	aws ssm start-session --target $$ID --region $(AWS_REGION)

stop: ## Stop the hermes instance
	@aws lambda invoke \
		--function-name HermesStackToggleFunction \
		--payload '{"action":"stop"}' \
		--region $(AWS_REGION) \
		--log-type Tail \
		--query 'LogResult' \
		--output text | base64 -d || echo "Lambda invocation failed"

start: ## Start the hermes instance
	@aws lambda invoke \
		--function-name HermesStackToggleFunction \
		--payload '{"action":"start"}' \
		--region $(AWS_REGION) \
		--log-type Tail \
		--query 'LogResult' \
		--output text | base64 -d || echo "Lambda invocation failed"