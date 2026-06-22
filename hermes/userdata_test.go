package hermes

import (
	"strings"
	"testing"
)

func TestBuildUserDataScript(t *testing.T) {
	script := buildUserDataScript("eu-central-1")

	checks := []struct {
		name     string
		contains string
	}{
		{"has shebang", "#!/bin/bash"},
		{"uses correct region", "eu-central-1"},
		{"installs git", "git"},
		{"installs hermes agent", "NousResearch/hermes-agent"},
		{"hermes install uses --skip-browser", "--skip-browser"},
		{"checks if hermes already on persistent volume", "HERMES_BIN=\"/mnt/hermes/hermes-agent/venv/bin/hermes\""},
		{"skips install if hermes exists on volume", "Hermes already installed on persistent volume, skipping install"},
		{"migration uses no-clobber to protect user config", "cp -an"},
		{"creates hermes user", "useradd -m -s /bin/bash hermes"},
		{"installs uv as hermes user", "sudo -u hermes -i bash -c 'curl -LsSf https://astral.sh/uv/install.sh"},
		{"sets up hermes .bashrc PATH", "export PATH=\"$HOME/.local/bin"},
		{"fetches OPENROUTER secret", "OPENROUTER_API_KEY"},
		{"fetches NOUS_PORTAL secret", "NOUS_PORTAL_API_KEY"},
		{"creates systemd unit", "hermes-gateway.service"},
		{"systemd working dir is persistent volume", "WorkingDirectory=/mnt/hermes"},
		{"systemd exec start is persistent volume", "ExecStart=/mnt/hermes/hermes-agent/venv/bin/hermes gateway"},
		{"systemd env file is persistent volume", "EnvironmentFile=/mnt/hermes/.env"},
		{"enables service", "systemctl enable hermes-gateway.service"},
		{"idempotent guard", "hermes-bootstrap.complete"},
		{"uses --skip-broken for resilience", "--skip-broken"},
		{"chown hermes user contents", "chown -R hermes:hermes /home/hermes"},
		{"mounts persistent volume", "/mnt/hermes"},
		{"mounts via blkid idempotent check", "blkid \"$DATA_DEV\""},
		{"formats with xfs", "mkfs.xfs"},
		{"fstab entry uses UUID", "UUID=$DISK_UUID /mnt/hermes xfs"},
		{"HERMES_HOME points to persistent volume", "HERMES_HOME=/mnt/hermes"},
		{"fetches data volume ID from tag", "tag:Purpose,Values=hermes-data"},
		{"finds AZ with IMDSv2 token", "X-aws-ec2-metadata-token"},
		{"uses describe-volumes for tag lookup", "aws ec2 describe-volumes"},
		{"attaches volume with ec2 attach-volume", "aws ec2 attach-volume"},
		{"falls back to SSM parameter for volume", "/hermes/data-volume-id"},
		{"tags volume on SSM fallback discovery", "aws ec2 create-tags"},
		{"symlinks home hermes to persistent volume", "ln -sfn /mnt/hermes /home/hermes/.hermes"},
		{"installs docker", "dnf install -y docker"},
		{"enables docker service", "systemctl enable --now docker"},
		{"adds hermes to docker group", "usermod -aG docker hermes"},
		{"restarts ssm agent after dnf upgrade", "systemctl restart amazon-ssm-agent.service"},
		{"sudoers grants NOPASSWD:ALL", "NOPASSWD:ALL"},
		{"symlinks cron/bots to EBS", "ln -sfn /mnt/hermes/cron/bots /home/hermes/cron/bots"},
		{"deploys boot health check script", "boot-health-check.sh"},
		{"installs boot health timer", "hermes-boot-health.timer"},
		{"enables boot health timer", "systemctl enable hermes-boot-health.timer"},
		{"creates health-check.env for telegram alerts", "health-check.env"},
	}

	for _, c := range checks {
		if !strings.Contains(script, c.contains) {
			t.Errorf("%s: script missing %q", c.name, c.contains)
		}
	}
}

func TestBase64UserData(t *testing.T) {
	script := "#!/bin/bash\necho hello\n"
	encoded := base64UserData(script)
	if !strings.HasPrefix(encoded, "IyEvYmluL2Jhc2g") {
		t.Errorf("base64 encoding incorrect: got prefix %q", encoded[:20])
	}
}
