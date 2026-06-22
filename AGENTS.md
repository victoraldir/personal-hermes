# Agent Instructions

## Architecture

AWS CDK infrastructure for Hermes Agent deployment:
- `main.go`: CDK app entry point, defaults to `eu-central-1`
- `hermes/`: CDK stack implementation
- Creates EC2 spot instance (t4g.small ARM64) with scheduled stop/start

## Commands

**Required setup order:**
```bash
npm install -g aws-cdk
go mod download
```

**Deploy flow:**
```bash
make sso                  # refresh AWS credentials first
cdk bootstrap            # one-time per account/region
make deploy              # or cdk deploy --require-approval never
```

**Instance management:**
```bash
make start / make stop   # manual instance control
make connect             # SSM session to running instance
make connect-cmd         # prints SSM command
```

**Orphan cleanup:**
```bash
make check-orphans       # list untagged t4g.small instances
make clean-orphans       # terminate orphans (asks confirmation)
```

## Testing

- `go test ./...` runs userdata script validation
- `make synth` / `make diff` for CDK operations
- CI runs: test → synth → deploy (main branch only)

## Secrets

API keys via AWS Secrets Manager with `hermes/` prefix:
- `OPENROUTER_API_KEY`, `TELEGRAM_BOT_TOKEN`, etc.
- Instance pulls secrets at boot, restart service after adding keys

## Quirks

- Uses spot instances (max $0.01/hr) for cost savings
- EventBridge schedule: stop 20:00 UTC, start 05:00 UTC
- S3 bucket has `RemovalPolicy.RETAIN` - survives stack deletion
- GitHub Actions auto-terminates orphans daily + after failed deploys
- AWS profile defaults to `sso`, region to `eu-central-1`
- No SSH port - SSM Session Manager only