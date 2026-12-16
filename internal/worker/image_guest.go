package worker

// Pin archive hashes, including the architecture-specific Node build.
// https://nodejs.org/dist/v22.23.4/SHASUMS256.txt
// https://registry.npmjs.org/pnpm/10.16.1 (dist.integrity, SHA-512)
const installImageTools = `set -eu
cd /tmp
case "$1" in
    arm64) node_hash=6287aa46b6c375d816e63ae66d024fbbfd70404825aabdfdf898a970871d2f4b ;;
    x64) node_hash=1805bcd35e6815559bd2eb97db438d3fdb0eb3a5e6a977b7c1badca76337e9ce ;;
    *) exit 1 ;;
esac
pnpm_hash=0e155aa2629db8672b49e8475da6226aa4bdea85fdcdfdc15350874946d4f3c91faaf64cbdc4a5d1ab8002f473d5c3fcedcd197989cf0390f9badd3c04678706
download() {
    curl --proto '=https' --proto-redir '=https' --fail --location --silent --show-error --retry 3 -o "$1" "$2"
}
download node.tar.xz "https://nodejs.org/dist/v22.23.4/node-v22.23.4-linux-$1.tar.xz"
printf '%s  node.tar.xz\n' "$node_hash" | sha256sum -c -
tar -xJf node.tar.xz -C /usr/local --strip-components=1 --no-same-owner
download pnpm.tgz https://registry.npmjs.org/pnpm/-/pnpm-10.16.1.tgz
printf '%s  pnpm.tgz\n' "$pnpm_hash" | sha512sum -c -
install -d /opt/sparemill-pnpm
tar -xzf pnpm.tgz -C /opt/sparemill-pnpm --strip-components=1 --no-same-owner
ln -s /opt/sparemill-pnpm/bin/pnpm.cjs /usr/local/bin/pnpm
ln -s /opt/sparemill-pnpm/bin/pnpx.cjs /usr/local/bin/pnpx
rm node.tar.xz pnpm.tgz
test "$(node -v)" = v22.23.4
test "$(pnpm -v)" = 10.16.1

# No cloned host keys. Generate a fresh set before sshd's own config check.
cat > /etc/systemd/system/sparemill-hostkeys.service <<'UNIT'
[Unit]
Before=ssh.service
[Service]
Type=oneshot
ExecStart=/usr/bin/ssh-keygen -A
[Install]
RequiredBy=ssh.service
UNIT
systemctl enable sparemill-hostkeys.service
rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub
ln -sf /etc/machine-id /var/lib/dbus/machine-id
truncate -s 0 /etc/machine-id
`

// A clone is a fresh boot. Kernel firewall rules and the safety shutdown
// timer do not persist across boots and must be installed again before JIT.
const prepareClone = `set -eu
# Only expose a fixed stage number to the host. Cloud-init 23.4+ returns
# 2 for nonfatal errors. Wait for completion and independently validate
# the clone even if cloud-init recorded recoverable warnings.
stage=41
trap 'exit "$stage"' ERR
cloud_rc=0
cloud-init status --wait >/dev/null || cloud_rc=$?
case "$cloud_rc" in
    0) ;;
    2)
        report=$(cloud-init status --format json) || test "$?" -eq 2
        printf '%s' "$report" | python3 -c '
import json, sys
state = json.load(sys.stdin)
sys.exit(0 if state.get("status") == "done" and not state.get("errors") else 1)'
        unset report ;;
    *) exit "$stage" ;;
esac
stage=42
# Check the booted guest too. Linux reserves some RAM for the kernel.
test "$(nproc --all)" = "$1"
kib=$(awk '/^MemTotal:/ {print $2}' /proc/meminfo)
test "$kib" -le "$(($2 * 1024))"
test "$kib" -ge "$(($2 * 700))"
shift 2
test -s /etc/machine-id
test -s /etc/ssh/ssh_host_ed25519_key.pub
test ! -e /run/sparemill-jit
test ! -e /opt/actions-runner/.runner
test ! -e /opt/actions-runner/.credentials
test ! -e /opt/actions-runner/_work
test -x /opt/actions-runner/bin/Runner.Listener
stage=43
umask 077
marker=$(mktemp /etc/.sparemill-owner.XXXXXXXX)
printf '%s' "$1" > "$marker"
chmod 0400 "$marker"
mv "$marker" /etc/local-ci-owner
stage=44
shutdown -P +370
stage=45
` + guestNetwork + `
stage=46
cd /tmp
test "$(sudo -n -H -u ci node -v)" = v22.23.4
stage=47
test "$(sudo -n -H -u ci pnpm -v)" = 10.16.1
stage=48
printf '%s' "$1" > /run/sparemill-warm
`
