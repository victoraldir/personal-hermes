# Hermes Architecture

## Overview

Hermes is an AI agent running on a single EC2 spot instance in AWS, managed by an Auto Scaling Group (ASG) for zero-effort instance lifecycle management.

```
┌─────────────────────────────────────────────────────────────────────────────┐
│                              AWS Region: eu-central-1                        │
│                                                                              │
│  ┌────────────────────────────────────────────────────────────────────────┐  │
│  │  VPC: 10.0.0.0/16  (single-AZ, public subnet only)                      │  │
│  │                                                                         │  │
│  │  ┌──────────────────────────────────────────────────────────────────┐  │  │
│  │  │  Subnet: 10.0.0.0/24 (AZ: eu-central-1a)                         │  │  │
│  │  │                                                                   │  │  │
│  │  │  ┌──────────────────────────────────────────────────────────────┐ │  │  │
│  │  │  │  ASG: HermesStack-asg  (min=1, max=1, desired=1)             │ │  │  │
│  │  │  │  ┌────────────────────────────────────────────────────────┐  │ │  │  │
│  │  │  │  │  EC2 Instance: t4g.small (ARM64)                      │  │ │  │  │
│  │  │  │  │  ┌─────────────────────────────────────────────────┐   │  │ │  │  │
│  │  │  │  │  │  Root Volume: 20GB gp3 (DeleteOnTermination)    │   │  │ │  │  │
│  │  │  │  │  └─────────────────────────────────────────────────┘   │  │ │  │  │
│  │  │  │  │  ┌─────────────────────────────────────────────────┐   │  │ │  │  │
│  │  │  │  │  │  Persistent Volume: 50GB gp3 (RETAIN)        │   │  │ │  │  │
│  │  │  │  │  │  Tags: Purpose=hermes-data, Project=hermes   │   │  │ │  │  │
│  │  │  │  │  │  Mounted at: /dev/sdf → /mnt/hermes           │   │  │ │  │  │
│  │  │  │  │  └─────────────────────────────────────────────────┘   │  │ │  │  │
│  │  │  │  │  ┌─────────────────────────────────────────────────┐   │  │ │  │  │
│  │  │  │  │  │  Hermes Agent (systemd service)               │   │  │ │  │  │
│  │  │  │  │  │  - Binary: /mnt/hermes/hermes-agent/venv/bin/  │   │  │ │  │  │
│  │  │  │  │  │  - Config: /mnt/hermes/.hermes/               │   │  │ │  │  │
│  │  │  │  │  │  - Env: /mnt/hermes/.env (from Secrets Mgr)   │   │  │ │  │  │
│  │  │  │  │  │  - Logs: /var/log/hermes-gateway.log          │   │  │ │  │  │
│  │  │  │  │  └─────────────────────────────────────────────────┘   │  │ │  │  │
│  │  │  │  └────────────────────────────────────────────────────────┘  │ │  │  │
│  │  │  │                                                                   │  │
│  │  │  │  Security Group: HermesStack-sg                                │  │
│  │  │  │  - Outbound: all allowed                                        │  │
│  │  │  │  - Inbound: none (SSM only via Session Manager)                 │  │
│  │  │  └──────────────────────────────────────────────────────────────────┘  │  │
│  │  └───────────────────────────────────────────────────────────────────────┘  │
│  │                                                                            │  │
│  │  S3 Bucket: hermes-data-eu-central-1 (RETAIN, versioned)                    │  │
│  │                                                                            │  │
│  └────────────────────────────────────────────────────────────────────────────┘  │
│                                                                              │
│  ┌──────────────────────────────────────────────────────────────────────────┐   │
│  │  IAM Role: HermesStack-instance-role                                     │   │
│  │  - AmazonSSMManagedInstanceCore                                         │   │
│  │  - ec2:Describe*/List*                                                    │   │
│  │  - ec2:AttachVolume/CreateTags                                           │   │
│  │  - secretsmanager:GetSecretValue (hermes/*) scoped                       │   │
│  │  - ssm:GetParameter (parameter/*) scoped                                 │   │
│  │  - CloudWatch Logs (create/put/describe)                                  │   │
│  └──────────────────────────────────────────────────────────────────────────┘   │
│                                                                              │
│  ┌──────────────────────────────────────────────────────────────────────────┐   │
│  │  EventBridge Schedules                                                    │   │
│  │  ┌────────────────────┐    ┌────────────────────┐                       │   │
│  │  │  HermesStopSchedule │    │ HermesStartSchedule │                       │   │
│  │  │  cron: 0 20 * * ?   │    │ cron: 0 5 * * ?    │                       │   │
│  │  │  (20:00 UTC stop)   │    │ (05:00 UTC start)  │                       │   │
│  │  └─────────┬──────────┘    └─────────┬──────────┘                       │   │
│  │            │                          │                                   │   │
│  │            ▼                          ▼                                   │   │
│  │  ┌───────────────────────────────────────────────────────────────────────┐│   │
│  │  │  HermesToggleFunction (Node.js Lambda, single function)               ││   │
│  │  │  Receives: {"action": "stop"} or {"action": "start"}                 ││   │
│  │  │                                                                       ││   │
│  │  │  STOP action:                                                         ││   │
│  │  │    1. autoscaling:SuspendProcesses (all scaling processes)            ││   │
│  │  │    2. ec2:StopInstances (instance enters Stopped, EBS preserved)      ││   │
│  │  │                                                                       ││   │
│  │  │  START action:                                                        ││   │
│  │  │    1. ec2:StartInstances                                              ││   │
│  │  │    2. autoscaling:ResumeProcesses (restore scaling processes)         ││   │
│  │  └───────────────────────────────────────────────────────────────────────┘│   │
│  └──────────────────────────────────────────────────────────────────────────┘   │
│                                                                              │
└─────────────────────────────────────────────────────────────────────────────┘
```

## Component Responsibilities

### Auto Scaling Group (ASG)
- **Name**: `HermesStack-asg`
- **Min/Max/Desired**: 1/1/1
- **Instance protection**: New instances protected from scale-in
- **Spot price**: $0.01/hr max
- **Spot allocation**: `one-time` — ASG handles re-launch on interruption (no persistent request)
- **Interruption behavior**: `stop` (instance stopped, not terminated, when spot capacity lost)
- **No lifecycle hook** — volume attachment handled directly in userdata

### Launch Template
- **Name**: `HermesStack-lt`
- **AMI**: `al2023-ami-minimal-kernel-default-arm64` (resolved via SSM at deploy time)
- **Instance type**: `t4g.small` (ARM64, burstable)
- **IMDSv2**: Required (hop limit: 2)
- **Security groups**: HermesStack-sg (SSM-only inbound)
- **UserData**: Bootstrap script (base64-encoded)
- **Tags**: `Purpose=hermes-data`, `Project=hermes` propagated to root EBS via TagSpecifications

### Persistent Data Volume
- **Size**: 50GB gp3
- **Encryption**: AES-256 (AWS managed)
- **RemovalPolicy**: RETAIN (survives stack delete/recreate)
- **Tags**: `Purpose=hermes-data`, `Project=hermes` (CDK-managed)
- **Mount point**: `/mnt/hermes`
- **Discovery**: By tag (`Purpose=hermes-data`) in same AZ → SSM parameter fallback → auto-tag on fallback
- **Attachment**: Via `aws ec2 attach-volume` in userdata (idempotent error handling)

### Bootstrap Script (UserData)
Runs on first boot of each new instance. Idempotent — skips if `/var/lib/hermes-bootstrap.complete` exists.

**Phase 1**: Idempotency guard (`/var/lib/hermes-bootstrap.complete`)

**Phase 2**: IMDSv2 metadata
- Fetch instance ID and AZ via IMDSv2 token-based calls (al2023 minimal has no `ec2-metadata`)

**Phase 3**: Persistent volume
- Discover volume by tag (`Purpose=hermes-data`) in same AZ
- Fallback: SSM parameter `/hermes/data-volume-id` (migration bridge for pre-tag volumes)
- On SSM fallback: auto-tag volume with `Purpose=hermes-data`, `Project=hermes`
- Attach via `aws ec2 attach-volume --device /dev/sdf` (idempotent — catches "already attached")
- Wait for device to appear ( Nitro renames /dev/sdf → /dev/nvme1n1)
- Idempotent XFS format (only if no filesystem)
- Idempotent fstab entry (UUID-based)
- Mount at `/mnt/hermes`

**Phase 4**: System setup
- dnf update
- Install: git, python3.11, jq, tar, gzip, amazon-ssm-agent, docker
- Enable and restart SSM agent after dnf upgrades

**Phase 5**: Tool installation
- uv (Python package manager) as hermes user
- Node.js 22 + npm
- Docker (enabled, hermes user added to docker group)

**Phase 6**: Hermes agent install (as hermes user)
- Skip if `/mnt/hermes/hermes-agent/venv/bin/hermes` exists
- Pull from `https://raw.githubusercontent.com/NousResearch/hermes-agent/main/scripts/install.sh`
- Migrate existing `~/.hermes` to `/mnt/hermes` using `cp -an` (preserve user config)
- Symlink `/home/hermes/.hermes → /mnt/hermes`

**Phase 7**: Secrets
- Write `/mnt/hermes/.env` with `HERMES_HOME=/mnt/hermes`
- Fetch from AWS Secrets Manager: `hermes/OPENROUTER_API_KEY`, `hermes/NOUS_PORTAL_API_KEY`, `hermes/TELEGRAM_BOT_TOKEN`, `hermes/DISCORD_BOT_TOKEN`, `hermes/SLACK_BOT_TOKEN`, `hermes/SLACK_APP_TOKEN`

**Phase 8**: Systemd service
- `hermes-gateway.service` — runs as hermes user, restarts always
- Logs to `/var/log/hermes-gateway.log`
- Symlink `/usr/local/bin/hermes`

**Phase 9**: Finalize
- chown `/home/hermes` and `/mnt/hermes` to hermes
- Touch `/var/lib/hermes-bootstrap.complete`

### Toggle Lambda (HermesToggleFunction)
Single Lambda handles both stop and start based on the `action` field in the event payload.

**STOP action** (triggered by EventBridge at 20:00 UTC):
1. Call `autoscaling:SuspendProcesses` — suspends all ASG scaling processes (prevents ASG from launching replacement)
2. Call `ec2:StopInstances` — instance enters `Stopped` state, EBS volumes preserved

**START action** (triggered by EventBridge at 05:00 UTC):
1. Call `ec2:StartInstances` — instance enters `Running` state
2. Call `autoscaling:ResumeProcesses` — restores ASG scaling processes

**Why SuspendProcesses instead of SetDesiredCapacity(0)?**
- `SetDesiredCapacity(0)` on an ASG with min=1 **terminates** the instance (not stops)
- User requirement: "stop without terminating" — instance must persist in `Stopped` state
- SuspendProcesses + StopInstances achieves: instance stays stopped, ASG doesn't replace it

### S3 Bucket
- **Name**: `hermes-data-eu-central-1`
- **Versioning**: enabled
- **Encryption**: S3-managed (AES-256)
- **RemovalPolicy**: RETAIN
- Lifecycle: noncurrent versions expire after 30 days, incomplete multipart uploads after 7 days

## State Persistence

| Resource | Survives Deploy? | Survives Stack Delete? | Discovery |
|---|---|---|---|
| Data volume (50GB) | ✅ (RETAIN) | ✅ (RETAIN) | Tag `Purpose=hermes-data` + AZ |
| S3 bucket | ✅ (RETAIN) | ✅ (RETAIN) | Name: `hermes-data-{region}` |
| Hermes agent + config | ✅ (on data volume) | ✅ (on data volume) | `/mnt/hermes/hermes-agent` |
| SSM param `/hermes/data-volume-id` | ✅ (migration bridge) | ❌ (deleted with stack) | Tag lookup primary, SSM fallback |

## Deployment Behavior

### CDK Deploy (stack update)
1. CloudFormation updates the Launch Template if userdata/config changed
2. ASG performs **rolling replacement** — new instance launches, old instance terminates after new instance passes health checks
3. Data volume survives replacement (RETAIN)
4. Userdata finds volume by tag, attaches it, then skips installation (idempotency guard)
5. No orphan instances — ASG owns lifecycle, old instance replaced not duplicated

### Scheduled Stop (20:00 UTC)
1. EventBridge triggers Lambda with `{"action": "stop"}`
2. Lambda suspends ASG scaling processes
3. Lambda calls `ec2:StopInstances` — instance stops, EBS preserved
4. ASG reports instance as `Stopped` but doesn't replace it (processes suspended)

### Scheduled Start (05:00 UTC)
1. EventBridge triggers Lambda with `{"action": "start"}`
2. Lambda calls `ec2:StartInstances` — instance starts
3. Lambda resumes ASG scaling processes
4. Hermes agent reconnects automatically (systemd service with `Restart=always`)

### Spot Interruption
- If AWS needs the spot capacity back, the instance is **stopped** (not terminated)
- Data volume preserved (EBS root also preserved since interruption stops rather than terminates)
- When spot capacity returns, the ASG resumes the stopped instance
- If the ASG determines the instance cannot be resumed (e.g., AZ issue), it terminates and launches a replacement

### Stack Delete
- ASG is deleted → instance is terminated (root EBS deleted, data volume preserved due to RETAIN)
- S3 bucket retained
- Data volume retained (RETAIN policy)
- On stack recreation, userdata finds the volume by tag and re-attaches it

## Cost

| Resource | Specification | Cost |
|---|---|---|
| EC2 t4g.small spot | ARM64, 2 vCPU, 2 GB RAM | ~$0.004/hr (at $0.01 max price) |
| Data volume (gp3) | 50 GB, 3k IOPS, 125 MB/s | ~$4.50/month |
| S3 bucket | Minimal writes | ~$0.03/month |
| Lambda (1 function) | Node.js 128MB, infrequent | ~$0.00/month |
| EventBridge (2 rules) | Cron-based | ~$0.00/month |
| **Total** | | **~$3-4/month** (when running 24/7) |

With 15h/day schedule (20:00–05:00 UTC = 9h off): ~$2.10/month

## Key Differences from Previous (CfnInstance) Design

| Aspect | Old (CfnInstance) | New (ASG + Toggle Lambda) |
|---|---|---|
| Instance replacement | Creates new, then deletes old (orphan window) | Rolling replacement (old replaced after new is healthy) |
| Spot interruption | Persistent request (could leave orphans) | ASG-managed (clean lifecycle, `one-time`) |
| Volume attachment | CfnVolumeAttachment (coupled to instance ID) | Userdata `aws ec2 attach-volume` (tag-based discovery) |
| Volume discovery | SSM parameter (lost on stack delete) | EC2 tag (survives everything) + SSM fallback bridge |
| Schedule mechanism | `ec2:StopInstances` / `ec2:StartInstances` directly | SuspendProcesses + StopInstances / StartInstances + ResumeProcesses |
| Instance stop behavior | `ec2:StopInstances` directly | Suspend ASG processes first, then stop (keeps ASG from replacing) |
| Lambda count | 2 (stop + start) | 1 (toggle, receives action from EventBridge) |
| Orphan cleanup | Required (3 mechanisms: Makefile, deploy post-step, daily cron) | Not needed (ASG owns lifecycle) |
| IAM policies | `ReadOnlyAccess` (too broad) | Scoped: SSMManagedInstanceCore, describe*, attach/create tags, scoped secrets |