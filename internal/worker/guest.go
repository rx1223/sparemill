package worker

// The only user supplied to a workflow is ci. Administrative bootstrap runs to
// completion before the JIT configuration is introduced into the VM.
const prepareGuest = `set -eu
export DEBIAN_FRONTEND=noninteractive
apt-get -o Acquire::Retries=3 -q update
apt-get -o Acquire::Retries=3 -qy install ca-certificates curl git unzip iptables procps xz-utils
useradd --create-home --shell /bin/bash ci
` + guestNetwork

const guestNetwork = `ci_uid=$(id -u ci)
iptables -N LOCALCI_OUT
iptables -I OUTPUT -m owner --uid-owner "$ci_uid" -j LOCALCI_OUT
for range in 0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 169.254.0.0/16 172.16.0.0/12 192.168.0.0/16 198.18.0.0/15 224.0.0.0/4; do
    iptables -A LOCALCI_OUT -d "$range" -j REJECT
done
# Ubuntu's local DNS stub resolves names on behalf of the unprivileged user.
# IPv6 egress uses public global unicast only. Loopback remains available to test servers.
ip6tables -N LOCALCI_OUT
ip6tables -A OUTPUT -m owner --uid-owner "$ci_uid" -j LOCALCI_OUT
ip6tables -A LOCALCI_OUT -d ::1/128 -j RETURN
ip6tables -A LOCALCI_OUT -d 2000::/3 -j RETURN
ip6tables -A LOCALCI_OUT -j REJECT
`

const bootstrap = prepareGuest + `version=$1
arch=$2
checksum=$3
install -d /opt/actions-runner
cd /opt/actions-runner
url="https://github.com/actions/runner/releases/download/v${version}/actions-runner-linux-${arch}-${version}.tar.gz"
curl --proto '=https' --proto-redir '=https' --fail --location --silent --show-error --retry 3 -o /tmp/runner.tar.gz "$url"
printf '%s  /tmp/runner.tar.gz\n' "$checksum" | sha256sum -c -
tar -xzf /tmp/runner.tar.gz
rm /tmp/runner.tar.gz
./bin/installdependencies.sh
chown -R ci:ci /opt/actions-runner

# systemd owns the listener independently of the Multipass SSH session. A
# successful oneshot stays active (exited) and a failed one stays failed.
cat > /etc/systemd/system/sparemill-listener.service <<'UNIT'
[Service]
Type=oneshot
RemainAfterExit=yes
TimeoutStartSec=infinity
StandardInput=file:/run/sparemill-jit
StandardOutput=null
StandardError=null
ExecStart=/bin/bash -ec 'rm /run/sparemill-jit && exec /usr/bin/sudo -n -H -u ci /bin/bash /usr/local/lib/local-ci-start'
UNIT
systemctl daemon-reload
`

// The manager opens the root-only tmpfs file as stdin; ExecStart unlinks it
// before handing control to the workflow account. No JIT is stored on disk.
const controlRunner = `set -eu
case "$1" in
    submit)
        umask 077
        IFS= read -r jit
        printf '%s\n' "$jit" > /run/sparemill-jit
        unset jit
        exec systemctl start sparemill-listener.service ;;
    status)
        marker=$(cat /etc/local-ci-owner)
        printf '%s\n' "$marker"
        exec systemctl show -p ActiveState --value sparemill-listener.service ;;
    *) exit 2 ;;
esac`

const dockerEnvironment = `if test -f /etc/sparemill-rootless; then
    export XDG_RUNTIME_DIR="/run/user/$(id -u)"
    export DOCKER_HOST="unix://$XDG_RUNTIME_DIR/docker.sock"
fi
`

const startRunner = `set -eu
cd /opt/actions-runner
` + dockerEnvironment + `IFS= read -r jit
setsid ./run.sh --jitconfig "$jit" </dev/null &
listener=$!
unset jit
# If the queued job was cancelled before GitHub dispatched it, retire this idle VM.
(
    for i in $(seq 1 120); do
        if pgrep -x -u "$(id -u)" Runner.Worker >/dev/null; then exit 0; fi
        sleep 5
    done
    kill -KILL -- "-$listener" 2>/dev/null || true
) &
guard=$!
trap 'kill "$guard" 2>/dev/null || true' EXIT
wait "$listener"
`

// Multipass reconstructs exec arguments for a remote shell. Install scripts
// once so subsequent commands only pass fixed, separate path and mode words.
const guestScripts = `
cat > /usr/local/lib/local-ci-control <<'SPAREMILL_SCRIPT'
` + controlRunner + `
SPAREMILL_SCRIPT
cat > /usr/local/lib/local-ci-start <<'SPAREMILL_SCRIPT'
` + startRunner + `
SPAREMILL_SCRIPT
`
