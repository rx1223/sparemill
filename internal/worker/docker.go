package worker

// Docker and its data live solely on this job's disposable VM disk. Install
// from Docker's signed Ubuntu repository, then verify the unprivileged daemon
// before giving a job its JIT configuration. Do not fall back to a system daemon.
const dockerBootstrap = `set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
install -d -m 0755 /etc/apt/keyrings
curl --proto '=https' --fail --retry 3 -fsS https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
chmod 0644 /etc/apt/keyrings/docker.asc
cat >/etc/apt/sources.list.d/docker.sources <<'APT'
Types: deb
URIs: https://download.docker.com/linux/ubuntu
Suites: noble
Components: stable
Signed-By: /etc/apt/keyrings/docker.asc 9DC858229FC7DD38854AE2D88D81803C0EBFCD88
APT

# Prevent package installation from activating a privileged daemon or socket.
systemctl mask docker.service docker.socket containerd.service
apt-get -o Acquire::Retries=3 -q update
apt-get -o Acquire::Retries=3 -qy --no-install-recommends install \
    apparmor uidmap dbus-user-session slirp4netns \
    docker-ce docker-ce-cli containerd.io docker-ce-rootless-extras docker-buildx-plugin
test ! -S /run/docker.sock
test ! -S /run/containerd/containerd.sock
if id -nG ci | grep -qw docker; then exit 1; fi

# Include every subordinate UID mapped by the container user namespace in
# the same egress policy as ci. Keep Ubuntu's AppArmor defaults in place.
ci_uid=$(id -u ci)
mapped=0
while IFS=: read -r who first count; do
    if [[ "$who" != ci && "$who" != "$ci_uid" ]]; then continue; fi
    range="$first-$((first + count - 1))"
    iptables -I OUTPUT -m owner --uid-owner "$range" -j LOCALCI_OUT
    ip6tables -I OUTPUT -m owner --uid-owner "$range" -j LOCALCI_OUT
    mapped=$((mapped + count))
done </etc/subuid
test "$mapped" -ge 65536

# Start a real systemd user manager, independent of the Multipass SSH session.
loginctl enable-linger ci
systemctl start "user@$ci_uid.service"
runtime="/run/user/$ci_uid"
as_ci() {
    sudo -n -H -u ci env XDG_RUNTIME_DIR="$runtime" \
        DBUS_SESSION_BUS_ADDRESS="unix:path=$runtime/bus" "$@" </dev/null
}
cd /home/ci
as_ci dockerd-rootless-setuptool.sh install
test -S "$runtime/docker.sock"
test "$(stat -c %u "$runtime/docker.sock")" = "$ci_uid"
as_ci docker --host "unix://$runtime/docker.sock" info --format '{{json .SecurityOptions}}' | grep -q '"name=rootless"'
as_ci docker buildx version
touch /etc/sparemill-rootless
`
