# Hermes Agent CDK Stack

Provisions a cheap EC2 spot instance (t4g.small, ARM64) on AWS to host the
[Hermes Agent](https://hermes-agent.nousresearch.com/) in `eu-central-1`.

## What's deployed

| Resource | Details |
|---|---|
| VPC | New VPC, single AZ, public subnet only (no NAT) |
| EC2 | t4g.small, Amazon Linux 2023 ARM64, 20GB gp3, spot (max $0.01/hr) |
| IAM | Role with SSM, Secrets Manager, S3, CloudWatch Logs access |
| S3 | Versioned bucket for `~/.hermes/` backups |
| Scheduler | EventBridge + Lambda stop instance at 20:00 UTC (22:00 GMT+2), start at 05:00 UTC (07:00 GMT+2) |
| Security | SSM Session Manager only — no SSH port open |

The instance bootstrap (user data) installs Python 3.11, Node.js 22, uv, ripgrep,
ffmpeg, the Hermes agent, and runs it as a systemd service. API keys are pulled
from AWS Secrets Manager at boot.

## Estimated cost

~**$3-5/month** in `eu-central-1` (mostly spot price for t4g.small + EBS + Secrets Manager).

## Prerequisites

- Go 1.25+
- Node.js 20+ (for the CDK CLI)
- AWS CLI configured with credentials

## Setup

```bash
npm install -g aws-cdk
go mod download
```

## Deploy

```bash
# One-time per AWS account/region
cdk bootstrap aws://ACCOUNT_ID/eu-central-1

# Create the stack
cdk deploy
```

The stack outputs the SSM connect command:

```
ConnectCommand: aws ssm start-session --target <instance-id> --region eu-central-1
```

## Adding API keys

After deploy, create secrets in AWS Secrets Manager with names under the `hermes/`
prefix. The user data script fetches any of these at boot:

```bash
aws secretsmanager create-secret \
  --name hermes/OPENROUTER_API_KEY \
  --secret-string "sk-or-..."

aws secretsmanager create-secret \
  --name hermes/TELEGRAM_BOT_TOKEN \
  --secret-string "123456:ABC..."
```

Supported secret names:
- `OPENROUTER_API_KEY`
- `NOUS_PORTAL_API_KEY`
- `TELEGRAM_BOT_TOKEN`
- `DISCORD_BOT_TOKEN`
- `SLACK_BOT_TOKEN`
- `SLACK_APP_TOKEN`

After adding secrets, reboot the instance (or run `sudo systemctl restart hermes-gateway`).

## Connecting

```bash
aws ssm start-session --target <instance-id> --region eu-central-1
```

Then verify Hermes is running:

```bash
systemctl status hermes-gateway
hermes doctor
```

## Teardown

```bash
cdk destroy
```

Note: the S3 bucket has `RemovalPolicy.RETAIN` so backups survive stack deletion.
Delete it manually if you want a full teardown.

## Orphan instances

If a `cdk deploy` fails partway, CloudFormation may leave orphan EC2 instances
behind (resources created before tags are applied). Use these targets to find
and clean them up:

```bash
make check-orphans   # list orphans (instances without Project=hermes tag)
make clean-orphans   # terminate them (asks for confirmation)
```

A `Check Hermes Orphans` GitHub Actions workflow runs daily at 07:00 UTC and
automatically terminates any orphans it finds. The deploy pipeline also runs a
cleanup step after every deploy (including failed ones) so orphans left behind
by a botched `cdk deploy` are removed on the next run.

## Make targets

- `make sso` — refresh AWS SSO credentials
- `make synth` / `make diff` / `make deploy` — CDK operations
- `make start` / `make stop` — manually start/stop the instance
- `make connect` — open SSM session to the running instance
- `make check-orphans` / `make clean-orphans` — find/remove orphan instances

## Layout

```
.
├── main.go                      # CDK app entry
├── cdk.json                     # CDK CLI config
├── go.mod / go.sum
└── hermes/
    ├── types.go                 # Stack props + helpers
    ├── hermes-stack.go          # All resources
    ├── userdata.go              # Bootstrap shell script
    └── userdata_test.go         # Smoke tests for the script
```
