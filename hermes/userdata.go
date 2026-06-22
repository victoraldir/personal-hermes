package hermes

import (
	"encoding/base64"
	"fmt"
)

const userDataTemplate = `#!/bin/bash
exec > >(tee -a /var/log/hermes-bootstrap.log) 2>&1

echo "=== Hermes bootstrap started at $(date -u) ==="
echo "Region: %s"

if [ -f /var/lib/hermes-bootstrap.complete ]; then
  echo "Bootstrap already completed, skipping."
  exit 0
fi

echo "=== Updating system packages ==="
dnf update -y || echo "WARN: dnf update failed, continuing."

echo "=== Ensuring SSM agent is installed ==="
if ! rpm -q amazon-ssm-agent >/dev/null 2>&1; then
  dnf install -y --skip-broken amazon-ssm-agent 2>&1 | tail -3 || echo "WARN: ssm install failed"
fi
systemctl enable amazon-ssm-agent.service || echo "WARN: ssm agent enable failed"

echo "=== Installing base dependencies (best-effort) ==="
dnf install -y --skip-broken --nobest git python3.11 jq tar gzip amazon-ssm-agent 2>&1 | tail -5 || true

echo "=== Starting SSM agent (after dnf may have upgraded the binary) ==="
# dnf update / dnf install may have replaced the ssm agent binary in place.
# The systemd service needs a restart to pick up the new binary, otherwise
# the running process is stale and won't register with the SSM service.
systemctl restart amazon-ssm-agent.service || echo "WARN: ssm agent restart failed"
systemctl status amazon-ssm-agent.service --no-pager || true

echo "=== Creating hermes user ==="
if ! id -u hermes >/dev/null 2>&1; then
  useradd -m -s /bin/bash hermes
fi

# Set up hermes user's shell environment so venv + uv are on PATH for sudo -i sessions.
cat > /home/hermes/.bashrc <<'BASHRC'
# Added by Hermes bootstrap
export PATH="$HOME/.local/bin:$HOME/.hermes/hermes-agent/venv/bin:/usr/local/bin:$PATH"
BASHRC
chown hermes:hermes /home/hermes/.bashrc

echo "=== Installing uv (as hermes user) ==="
sudo -u hermes -i bash -c 'curl -LsSf https://astral.sh/uv/install.sh | sh' || echo "WARN: uv install failed"

echo "=== Installing Node.js 22 (best-effort) ==="
dnf install -y --skip-broken nodejs npm 2>&1 | tail -5 || true

echo "=== Installing Chromium (for Hermes agent browser automation) ==="
amazon-linux-extras install -y chromiums 2>&1 | tail -3 || dnf install -y --skip-broken chromium 2>&1 | tail -3 || echo "WARN: chromium install failed"

echo "=== Installing Docker ==="
dnf install -y docker 2>&1 | tail -5 || true
systemctl enable --now docker
usermod -aG docker hermes

# === Persistent volume setup ===
echo "=== Attaching and mounting persistent data volume ==="

# IMDSv2 token-based metadata (required for al2023 minimal)
TOKEN=$(curl -s -X PUT "http://169.254.169.254/latest/api/token" -H "X-aws-ec2-metadata-token-ttl-seconds: 300")
AZ=$(curl -s -H "X-aws-ec2-metadata-token: $TOKEN" http://169.254.169.254/latest/meta-data/placement/availability-zone)
INSTANCE_ID=$(curl -s -H "X-aws-ec2-metadata-token: $TOKEN" http://169.254.169.254/latest/meta-data/instance-id)
echo "Instance ID: $INSTANCE_ID, AZ: $AZ"

# Try tag-based lookup first (preferred for new deployments)
VOLUME_ID=$(aws ec2 describe-volumes --region %s \
  --filters "Name=tag:Purpose,Values=hermes-data" "Name=availability-zone,Values=$AZ" \
  --query "Volumes[0].VolumeId" --output text 2>/dev/null)

# Fallback to SSM parameter (for existing volumes created before the tag was added).
# If found via SSM, tag the volume so future lookups use the tag path.
if [ -z "$VOLUME_ID" ] || [ "$VOLUME_ID" = "None" ]; then
  echo "Volume not found by tag, trying SSM parameter fallback..."
  VOLUME_ID=$(aws ssm get-parameter --name "/hermes/data-volume-id" --region %s --query Parameter.Value --output text 2>/dev/null)
  if [ -n "$VOLUME_ID" ] && [ "$VOLUME_ID" != "None" ]; then
    echo "Found via SSM parameter: $VOLUME_ID — tagging for future use..."
    aws ec2 create-tags --resources "$VOLUME_ID" \
      --tags "Key=Purpose,Value=hermes-data" "Key=Project,Value=hermes" \
      --region %s 2>/dev/null || true
  fi
fi

if [ -z "$VOLUME_ID" ] || [ "$VOLUME_ID" = "None" ]; then
  echo "ERROR: Could not find data volume (tried tag lookup and SSM fallback)" >&2
  exit 1
fi
echo "Data volume ID: $VOLUME_ID"

# Attach the volume to this instance
echo "Attaching volume $VOLUME_ID to instance $INSTANCE_ID at /dev/sdf..."
aws ec2 attach-volume --volume-id "$VOLUME_ID" --instance-id "$INSTANCE_ID" --device /dev/sdf --region %s 2>&1 || {
  # If attach fails because it's already attached, that's fine (idempotent)
  echo "WARN: attach-volume returned non-zero (volume may already be attached)"
}

# Wait for the device to appear. Nitro renames /dev/sdf -> /dev/nvme1n1.
DATA_DEV=""
for i in $(seq 1 10); do
  for dev in /dev/sdf /dev/nvme1n1; do
    if [ -b "$dev" ]; then DATA_DEV="$dev"; break 2; fi
  done
  echo "Waiting for data volume device... ($i)"
  sleep 3
done

if [ -z "$DATA_DEV" ]; then
  echo "ERROR: data volume device not found after attach" >&2
  exit 1
fi

echo "Using device: $DATA_DEV"
mkdir -p /mnt/hermes

# Idempotent format: only mkfs if device has no filesystem yet.
if ! blkid "$DATA_DEV" >/dev/null 2>&1; then
  echo "Formatting $DATA_DEV with XFS..."
  mkfs.xfs "$DATA_DEV"
fi

DISK_UUID=$(blkid -s UUID -o value "$DATA_DEV")
if ! grep -q "UUID=$DISK_UUID" /etc/fstab; then
  echo "UUID=$DISK_UUID /mnt/hermes xfs defaults,nofail 0 2" >> /etc/fstab
fi
mount | grep -q " /mnt/hermes " || mount "UUID=$DISK_UUID" /mnt/hermes
chown hermes:hermes /mnt/hermes
chmod 755 /mnt/hermes

# === Hermes install (as hermes user) ===
HERMES_BIN="/mnt/hermes/hermes-agent/venv/bin/hermes"
if [ -x "$HERMES_BIN" ]; then
  echo "=== Hermes already installed on persistent volume, skipping install ==="
else
  echo "=== Installing hermes agent (as hermes user) ==="
  sudo -u hermes -i bash -c 'source ~/.bashrc && curl -fsSL https://raw.githubusercontent.com/NousResearch/hermes-agent/main/scripts/install.sh | bash -s -- --skip-browser' || echo "WARN: hermes installer returned non-zero"

  echo "=== Adjusting hermes paths to persistent volume ==="
  # First-time migration: copy fresh install to persistent volume.
  # Uses -n (no-clobber) so any existing user config on the volume is never overwritten.
  if [ -d /home/hermes/.hermes ] && [ ! -L /home/hermes/.hermes ]; then
    echo "Migrating existing hermes data to persistent volume..."
    cp -an /home/hermes/.hermes/. /mnt/hermes/ 2>/dev/null || true
    rm -rf /home/hermes/.hermes
  fi
fi
ln -sfn /mnt/hermes /home/hermes/.hermes
chown -h hermes:hermes /home/hermes/.hermes

HERMES_HOME="/mnt/hermes"
HERMES_ENV="$HERMES_HOME/.env"

echo "=== Fetching secrets from AWS Secrets Manager ==="
cat > "$HERMES_ENV" <<'EOF'
# Hermes environment - populated from AWS Secrets Manager
# Edit secrets in AWS console: Secrets Manager -> hermes/*
HERMES_HOME=/mnt/hermes
EOF
chown hermes:hermes "$HERMES_ENV"
chmod 600 "$HERMES_ENV"

# Pull each secret value and write to .env
fetch_secret() {
  local name="$1"
  local value
  if ! value=$(aws secretsmanager get-secret-value --secret-id "hermes/$name" --region %s --query SecretString --output text 2>/dev/null); then
    echo "WARN: secret hermes/$name not found, skipping."
    return 0
  fi
  echo "${name}='${value}'" >> "$HERMES_ENV"
  chmod 600 "$HERMES_ENV"
}

fetch_secret "OPENROUTER_API_KEY"
fetch_secret "NOUS_PORTAL_API_KEY"
fetch_secret "TELEGRAM_BOT_TOKEN"
fetch_secret "DISCORD_BOT_TOKEN"
fetch_secret "SLACK_BOT_TOKEN"
fetch_secret "SLACK_APP_TOKEN"

chown hermes:hermes "$HERMES_ENV"

echo "=== Setting up systemd hermes-gateway service ==="
cat > /etc/systemd/system/hermes-gateway.service <<'UNIT'
[Unit]
Description=Hermes Agent Gateway
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=hermes
Group=hermes
WorkingDirectory=/mnt/hermes
EnvironmentFile=/mnt/hermes/.env
ExecStart=/mnt/hermes/hermes-agent/venv/bin/hermes gateway
Restart=always
RestartSec=10
StandardOutput=append:/var/log/hermes-gateway.log
StandardError=append:/var/log/hermes-gateway.log

[Install]
WantedBy=multi-user.target
UNIT

echo "=== Symlinking hermes binary system-wide ==="
ln -sf /mnt/hermes/hermes-agent/venv/bin/hermes /usr/local/bin/hermes
chmod +x /mnt/hermes/hermes-agent/venv/bin/hermes 2>/dev/null || true

systemctl daemon-reload
systemctl enable hermes-gateway.service
systemctl restart hermes-gateway.service

echo "=== Granting hermes sudo for service management ==="
cat > /etc/sudoers.d/hermes <<'SUDOERS'
hermes ALL=(ALL) NOPASSWD:ALL
SUDOERS
chmod 0440 /etc/sudoers.d/hermes

echo "=== Ensuring cron bot state lives on EBS (persistent) ==="
mkdir -p /mnt/hermes/cron/bots
# If cron/bots already exists as a real dir on root, migrate contents then symlink.
# If it's already a symlink pointing at EBS, leave it alone.
if [ -L /home/hermes/cron/bots ]; then
  echo "cron/bots already a symlink, skipping."
elif [ -d /home/hermes/cron/bots ]; then
  echo "Migrating cron/bots from root to EBS..."
  cp -an /home/hermes/cron/bots/. /mnt/hermes/cron/bots/ 2>/dev/null || true
  rm -rf /home/hermes/cron/bots
  ln -sfn /mnt/hermes/cron/bots /home/hermes/cron/bots
else
  # Directory doesn't exist yet — just create the symlink proactively.
  ln -sfn /mnt/hermes/cron/bots /home/hermes/cron/bots
fi
chown -h hermes:hermes /home/hermes/cron/bots
chown hermes:hermes /mnt/hermes/cron/bots

echo "=== Deploying boot health check ==="
cat > /mnt/hermes/personal-hermes/scripts/boot-health-check.sh <<'HEALTHSCRIPT'
#!/usr/bin/env bash
set -uo pipefail

HERMES_HOME="${HERMES_HOME:-/mnt/hermes}"
MOUNT_POINT="/mnt/hermes"
STATE_DIR="${HERMES_HOME}/state/boot-health"
LOG_FILE="${STATE_DIR}/history.log"
RESULT_FILE="${STATE_DIR}/last-check.json"
JOBS_JSON="${HERMES_HOME}/cron/jobs.json"
HERMES_GATEWAY_UNIT="${HERMES_GATEWAY_UNIT:-hermes-gateway.service}"
RECENT_TICK_THRESHOLD_SEC="${RECENT_TICK_THRESHOLD_SEC:-1200}"
GATEWAY_MIN_AGE_SEC="${GATEWAY_MIN_AGE_SEC:-10}"
TELEGRAM_BOT_TOKEN="${TELEGRAM_BOT_TOKEN:-}"
TELEGRAM_CHAT_ID="${TELEGRAM_CHAT_ID:-}"

mkdir -p "${STATE_DIR}"

log() {
    local msg="[$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)] $*"
    echo "${msg}" | tee -a "${LOG_FILE}" >&2
}

fail() {
    local code="$1"
    local detail="$2"
    local ts
    ts=$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)

    local mount_status="fail"
    mountpoint -q "${MOUNT_POINT}" && mount_status="ok"

    local payload
    payload=$(cat <<EOF
{
  "timestamp": "${ts}",
  "status": "fail",
  "code": "${code}",
  "detail": "${detail}",
  "checks": {
    "mount": "${mount_status}",
    "gateway": "${GW_STATE:-unknown}",
    "cron_jobs": ${JOB_COUNT:-0},
    "last_tick_age_sec": ${RECENT_TICK_AGE:--1}
  }
}
EOF
)
    echo "${payload}" > "${STATE_DIR}/FAILURE-$(date -u +%%Y%%m%%dT%%H%%M%%SZ).json"
    echo "${payload}" > "${RESULT_FILE}"
    log "FAIL [${code}]: ${detail}"

    if [[ -n "${TELEGRAM_BOT_TOKEN}" && -n "${TELEGRAM_CHAT_ID}" ]]; then
        local msg="⚠️ Hermes boot health check FAILED

Code: ${code}
Detail: ${detail}
Time: ${ts}
Host: $(hostname)
Instance: $(curl -s --max-time 2 http://169.254.169.254/latest/meta-data/instance-id 2>/dev/null || echo unknown)

Last result: ${STATE_DIR}/last-check.json"
        curl -sS --max-time 10 -X POST \
            "https://api.telegram.org/bot${TELEGRAM_BOT_TOKEN}/sendMessage" \
            -d "chat_id=${TELEGRAM_CHAT_ID}" \
            --data-urlencode "text=${msg}" >/dev/null 2>&1 || true
    fi

    exit 1
}

GW_STATE="unknown"
JOB_COUNT=0
RECENT_TICK_AGE=-1
JOB_ID=""

if ! mountpoint -q "${MOUNT_POINT}"; then
    fail "MOUNT_MISSING" "EBS volume not mounted at ${MOUNT_POINT}"
fi

GW_STATE=$(systemctl is-active "${HERMES_GATEWAY_UNIT}" 2>/dev/null | tr -d '\n' | head -c 32)
GW_RC=${PIPESTATUS[0]}
if [[ -z "${GW_STATE}" || ${GW_RC} -ne 0 ]]; then
    GW_STATE="unknown"
fi
if [[ "${GW_STATE}" != "active" ]]; then
    fail "GATEWAY_INACTIVE" "${HERMES_GATEWAY_UNIT} state='${GW_STATE}'"
fi

GW_ACTIVE_SINCE=$(systemctl show "${HERMES_GATEWAY_UNIT}" \
    --property=ActiveEnterTimestamp --value 2>/dev/null || echo "")
GW_AGE_SEC=0
if [[ -n "${GW_ACTIVE_SINCE}" ]]; then
    GW_ACTIVE_EPOCH=$(date -d "${GW_ACTIVE_SINCE}" +%%s 2>/dev/null || echo 0)
    if (( GW_ACTIVE_EPOCH > 0 )); then
        GW_AGE_SEC=$(( $(date +%%s) - GW_ACTIVE_EPOCH ))
    fi
fi
if (( GW_AGE_SEC < GATEWAY_MIN_AGE_SEC )); then
    fail "GATEWAY_CRASHLOOP" \
        "${HERMES_GATEWAY_UNIT} active for only ${GW_AGE_SEC}s — likely crash loop"
fi

if [[ -f "${JOBS_JSON}" ]]; then
    JOB_COUNT=$(python3 -c "
import json
try:
    d = json.load(open('${JOBS_JSON}'))
    print(len(d.get('jobs', [])))
except Exception:
    print(0)
" 2>/dev/null || echo 0)
else
    JOB_COUNT=0
fi
if (( JOB_COUNT == 0 )); then
    fail "NO_CRON_JOBS" "No cron jobs registered in ${JOBS_JSON}"
fi

NOW_EPOCH=$(date +%%s)
RECENT_TICK_AGE=-1
JOB_ID=""

if [[ -d "${HERMES_HOME}/cron/output" ]]; then
    while IFS= read -r -d '' jdir; do
        jid=$(basename "${jdir}")
        latest_line=$(find "${jdir}" -type f -printf '%%T@ %%p\n' 2>/dev/null \
            | sort -rn | head -1)
        if [[ -n "${latest_line}" ]]; then
            latest_epoch=${latest_line%%%% *}
            latest_epoch=${latest_epoch%%.*}
            age=$(( NOW_EPOCH - latest_epoch ))
            if (( RECENT_TICK_AGE == -1 || age < RECENT_TICK_AGE )); then
                RECENT_TICK_AGE=${age}
                JOB_ID=${jid}
            fi
        fi
    done < <(find "${HERMES_HOME}/cron/output" -mindepth 1 -maxdepth 1 -type d -print0 2>/dev/null)
fi

if (( RECENT_TICK_AGE == -1 )); then
    fail "NO_CRON_OUTPUT" \
        "No cron job has ever produced output (${HERMES_HOME}/cron/output/ empty)"
fi
if (( RECENT_TICK_AGE > RECENT_TICK_THRESHOLD_SEC )); then
    fail "CRON_STALE" \
        "Most recent cron tick was ${RECENT_TICK_AGE}s ago (>=$((RECENT_TICK_THRESHOLD_SEC/60))min). Job ${JOB_ID} appears stalled."
fi

RESULT=$(cat <<EOF
{
  "timestamp": "$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)",
  "status": "ok",
  "checks": {
    "mount": "ok",
    "gateway": "${GW_STATE}",
    "gateway_age_sec": ${GW_AGE_SEC},
    "cron_jobs": ${JOB_COUNT},
    "last_tick_age_sec": ${RECENT_TICK_AGE},
    "last_tick_job": "${JOB_ID}"
  }
}
EOF
)
echo "${RESULT}" > "${RESULT_FILE}"
log "OK: gateway=${GW_STATE} (${GW_AGE_SEC}s), jobs=${JOB_COUNT}, last_tick=${RECENT_TICK_AGE}s ago"
exit 0
HEALTHSCRIPT

chmod +x /mnt/hermes/personal-hermes/scripts/boot-health-check.sh

cat > /etc/systemd/system/hermes-boot-health.service <<'SVCUNIT'
[Unit]
Description=Hermes Boot Health Check
After=hermes-gateway.service network-online.target
Wants=network-online.target

[Service]
Type=oneshot
User=root
Group=root
EnvironmentFile=-/etc/hermes/health-check.env
ExecStart=/mnt/hermes/personal-hermes/scripts/boot-health-check.sh
TimeoutStartSec=60
StandardOutput=journal
StandardError=journal
SVCUNIT

cat > /etc/systemd/system/hermes-boot-health.timer <<'TMRUNIT'
[Unit]
Description=Hermes Boot Health Check Timer

[Timer]
OnBootSec=15min
Persistent=false
AccuracySec=30s
Unit=hermes-boot-health.service

[Install]
WantedBy=timers.target
TMRUNIT

# Create health-check env with Telegram credentials from Secrets Manager
mkdir -p /etc/hermes
cat > /etc/hermes/health-check.env <<HCENV
TELEGRAM_BOT_TOKEN=$(grep '^TELEGRAM_BOT_TOKEN=' /mnt/hermes/.env 2>/dev/null | cut -d= -f2 | tr -d "'\"" || echo "")
TELEGRAM_CHAT_ID=$(grep '^TELEGRAM_BOOT_ALERT_CHAT_ID=' /mnt/hermes/.env 2>/dev/null | cut -d= -f2 | tr -d "'\"" || echo "")
HCENV
chmod 600 /etc/hermes/health-check.env

systemctl daemon-reload
systemctl enable hermes-boot-health.timer
systemctl start hermes-boot-health.timer

echo "=== Final ownership normalization ==="
chown -R hermes:hermes /home/hermes /mnt/hermes 2>/dev/null || true

echo "=== Bootstrap complete ==="
touch /var/lib/hermes-bootstrap.complete
`

func buildUserDataScript(region string) string {
	return fmt.Sprintf(userDataTemplate, region, region, region, region, region, region)
}

func base64UserData(script string) string {
	return base64.StdEncoding.EncodeToString([]byte(script))
}
