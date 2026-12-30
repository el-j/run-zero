package builder

import (
	"fmt"
	"strings"
)

// robustnessSnippet makes provisioning survive a flaky mirror, a busy apt lock and
// Ubuntu's own background updates, and names the command that failed otherwise.
const robustnessSnippet = `set -eE
trap 'rc=$?; echo "==> FAILED (exit $rc) at line $LINENO: $BASH_COMMAND"' ERR
retry() {
  local n=1 delay="${RUNZERO_RETRY_DELAY:-5}"
  until "$@"; do
    if [ "$n" -ge 5 ]; then echo "==> Giving up after $n attempts: $*"; return 1; fi
    echo "==> Attempt $n failed, retrying in ${delay}s: $*"
    sleep "$delay"
    n=$((n + 1)); delay=$((delay * 2))
  done
}
export DEBIAN_FRONTEND=noninteractive
sudo systemctl mask --now apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service unattended-upgrades.service || true
echo 'Acquire::Retries "5"; Acquire::http::Timeout "30"; Acquire::https::Timeout "30"; DPkg::Lock::Timeout "300";' | sudo tee /etc/apt/apt.conf.d/00runzero-robust > /dev/null`

// curlFetch downloads with retries; a file is only written to with -o or -O.
const curlFetch = "curl -fsSL --retry 5 --retry-all-errors --connect-timeout 20"

// requiredPackages must exist after the toolchain script, which goes on after a
// failed apt command. The Dockerfile checks the same ones.
const requiredPackages = "libicu-dev git jq python3 build-essential"

// nodeCheckSnippet fails the build when the toolchain script, which goes on after
// a failed nvm, left no Node.js. nvm.sh must not run under this script's errexit.
const nodeCheckSnippet = `bash -c '[ -s "$HOME/.nvm/nvm.sh" ] || exit 1; . "$HOME/.nvm/nvm.sh"; node --version && npm --version' || { echo "==> Node.js is missing after the toolchain provisioning"; exit 1; }`

// DockerEngineSnippet generates the shell script to install dockerd with cgroupfs driver.
func DockerEngineSnippet() string {
	return `sudo install -m 0755 -d /etc/apt/keyrings
` + curlFetch + ` https://download.docker.com/linux/ubuntu/gpg -o /tmp/docker.asc
sudo install -m 0644 /tmp/docker.asc /etc/apt/keyrings/docker.asc
DOCKER_APT_ARCH=$(dpkg --print-architecture)
DOCKER_APT_CODENAME=$(. /etc/os-release && echo "$VERSION_CODENAME")
echo "deb [arch=$DOCKER_APT_ARCH signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $DOCKER_APT_CODENAME stable" | \
  sudo tee /etc/apt/sources.list.d/docker.list > /dev/null
retry sudo apt-get update -y
retry sudo apt-get install -y --no-install-recommends docker-ce docker-ce-cli containerd.io docker-compose-plugin
sudo usermod -aG docker runner
sudo tee /etc/docker/daemon.json > /dev/null <<'DAEMONJSON'
{
  "exec-opts": ["native.cgroupdriver=cgroupfs"],
  "registry-mirrors": ["http://host.orb.internal:49502"],
  "insecure-registries": ["host.orb.internal:49502"]
}
DAEMONJSON
sudo systemctl enable docker`
}

// RunnerDownloadSnippet generates the download and unpack script for the Actions runner.
func RunnerDownloadSnippet(arch, runnerVersion string) string {
	tarArch := "arm64"
	if arch == "amd64" || arch == "x64" || arch == "x86_64" {
		tarArch = "x64"
	}
	if runnerVersion == "" {
		runnerVersion = DefaultRunnerVersion
	}
	url := fmt.Sprintf("https://github.com/actions/runner/releases/download/v%s/actions-runner-linux-%s-%s.tar.gz",
		runnerVersion, tarArch, runnerVersion)

	return fmt.Sprintf(`mkdir -p /home/runner/actions-runner && cd /home/runner/actions-runner
%s -O %q
tar xzf "./actions-runner-linux-%s-%s.tar.gz"
rm -f "./actions-runner-linux-%s-%s.tar.gz"
retry sudo ./bin/installdependencies.sh`, curlFetch, url, tarArch, runnerVersion, tarArch, runnerVersion)
}

// FullProvisionScript combines logging, env vars, docker, toolchain, and runner download.
func FullProvisionScript(arch, runnerVersion, customScript string) string {
	var sb strings.Builder
	sb.WriteString("exec > " + provisionLogPath + " 2>&1\n")
	sb.WriteString(robustnessSnippet + "\n")
	fmt.Fprintf(&sb, "export ARCH=%q\n", arch)
	sb.WriteString(DockerEngineSnippet() + "\n")
	if strings.TrimSpace(customScript) != "" {
		// Run the toolchain script as its own bash process, exactly like the Dockerfile
		// does: it is written without `set -e` (nvm's shell functions return non-zero
		// in normal operation), so it must not inherit this script's errexit.
		sb.WriteString("cat > /tmp/runzero-provision-toolchain.sh <<'RUNZERO_PROVISION_EOF'\n")
		sb.WriteString(customScript + "\n")
		sb.WriteString("RUNZERO_PROVISION_EOF\n")
		sb.WriteString("bash /tmp/runzero-provision-toolchain.sh \"$ARCH\"\n")
		sb.WriteString("for p in " + requiredPackages + "; do dpkg -s \"$p\" > /dev/null 2>&1 || { echo \"==> Package $p is missing after the toolchain provisioning\"; exit 1; }; done\n")
		sb.WriteString(nodeCheckSnippet + "\n")
	}
	sb.WriteString(RunnerDownloadSnippet(arch, runnerVersion) + "\n")
	sb.WriteString("echo \"Base image provisioning complete.\"\n")
	return sb.String()
}
