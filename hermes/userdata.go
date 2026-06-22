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
echo 'hermes ALL=(ALL) NOPASSWD: /usr/bin/systemctl restart hermes-gateway, /usr/bin/systemctl start hermes-gateway, /usr/bin/systemctl stop hermes-gateway, /usr/bin/systemctl status hermes-gateway, /usr/bin/systemctl daemon-reload' > /etc/sudoers.d/hermes-gateway
chmod 440 /etc/sudoers.d/hermes-gateway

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
