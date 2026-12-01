#!/usr/bin/env bash
# Run on the VOS host as root after installing V-Knock. Provisioning JSON comes
# over stdin. Registration and relay credentials stay in the VOS runtime tmpfs.
set -euo pipefail

[[ $(id -u) == 0 ]] || { echo "V-Knock host provisioning requires root" >&2; exit 1; }
runtime=/run/vos/apps/com.ictrek.v-knock
managed=$runtime/managed
ssh_runtime=/run/v-knock-ssh
[[ -d "$runtime" && $(findmnt -T "$runtime" -n -o FSTYPE) == tmpfs ]] ||
    { echo "Install V-Knock through VOS first" >&2; exit 1; }

account=vos_support
marker='VOS Knock managed support'
if getent passwd "$account" >/dev/null; then
    entry=$(getent passwd "$account")
    IFS=: read -r _ _ uid _ gecos _ _ <<< "$entry"
    [[ "$uid" != 0 && "$gecos" == "$marker" && $(passwd -S "$account" | awk '{print $2}') == L ]] ||
        { echo "Existing vos_support account is not a locked V-Knock account" >&2; exit 1; }
else
    useradd --system --create-home --comment "$marker" --shell /bin/bash "$account"
    passwd -l "$account" >/dev/null
fi

sudoers=/etc/sudoers.d/vos-knock-support
rule='vos_support ALL=(ALL:ALL) NOPASSWD: ALL'
if [[ -e "$sudoers" ]]; then
    [[ ! -L "$sudoers" && $(cat "$sudoers") == "$rule" ]] ||
        { echo "Existing sudo policy conflicts with V-Knock" >&2; exit 1; }
else
    temp=$(mktemp /etc/sudoers.d/.vos-knock-XXXXXX)
    trap 'rm -f "$temp"' EXIT
    printf '%s\n' "$rule" > "$temp"
    chmod 0440 "$temp"
    visudo -cf "$temp" >/dev/null
    mv "$temp" "$sudoers"
    trap - EXIT
fi

container=$(docker ps --filter label=com.docker.compose.service=v-knock-amd --filter status=running --format '{{.ID}}')
if [[ -z "$container" ]]; then
    container=$(docker ps --filter label=com.docker.compose.service=v-knock-arm --filter status=running --format '{{.ID}}')
fi
[[ -n "$container" && "$container" != *$'\n'* ]] || { echo "Expected one running V-Knock instance" >&2; exit 1; }
install -d -m 0700 "$managed"
python3 -c '
import base64, json, os, pathlib, sys
from urllib.parse import urlsplit
data = json.load(sys.stdin)
url = urlsplit(data["control_url"])
assert url.scheme == "https" and url.hostname and not url.username
assert len(data["device_token"]) >= 32
assert len(base64.b64decode(data["config_key"], validate=True)) == 32
assert "BEGIN CERTIFICATE" in data["control_ca"]
directory = pathlib.Path(sys.argv[1])
for name, key in (("control-url", "control_url"), ("device-token", "device_token"),
                  ("control-ca.pem", "control_ca"), ("config-key", "config_key")):
    temporary = directory / (name + ".next")
    fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as handle:
        handle.write(data[key] + "\n")
    temporary.replace(directory / name)
' "$managed"
docker cp "$container:/usr/bin/frpc" "$managed/frpc"
chmod 0700 "$managed/frpc"
[[ $("$managed/frpc" knock ssh-users) == "$account" ]]

[[ ! -L "$ssh_runtime" ]] || exit 1
install -d -m 0711 "$ssh_runtime" "$ssh_runtime/keys" "$ssh_runtime/keys/$account"
if [[ ! -e "$ssh_runtime/host-key" ]]; then
    ssh-keygen -q -N '' -t ed25519 -f "$ssh_runtime/host-key"
fi
cat > "$ssh_runtime/sshd_config" <<CONFIG
ListenAddress 127.0.0.1
Port 22182
HostKey $ssh_runtime/host-key
PidFile $ssh_runtime/sshd.pid
AuthorizedKeysFile $ssh_runtime/keys/%u/knock_authorized_keys
AllowUsers $account
UsePAM yes
AuthenticationMethods publickey
PubkeyAuthentication yes
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
AllowTcpForwarding no
AllowAgentForwarding no
X11Forwarding no
PermitUserEnvironment no
CONFIG
/usr/sbin/sshd -t -f "$ssh_runtime/sshd_config"
systemctl stop vos-knock-watcher.service vos-knock-sshd.service 2>/dev/null || true
systemctl reset-failed vos-knock-watcher.service vos-knock-sshd.service 2>/dev/null || true
systemd-run --quiet --unit vos-knock-sshd --collect --property Restart=on-failure \
    /usr/sbin/sshd -D -e -f "$ssh_runtime/sshd_config"

sealed=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$container" |
    sed -n 's/^KNOCK_ENCRYPTED_RELAY_CONFIG=//p')
[[ "$sealed" == v1:* ]]
state=$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/state"}}{{println .Source}}{{end}}{{end}}' "$container")
args=(
    --setenv="KNOCK_API_URL_FILE=$managed/control-url"
    --setenv="KNOCK_DEVICE_TOKEN_FILE=$managed/device-token"
    --setenv="KNOCK_API_CA_FILE=$managed/control-ca.pem"
    --setenv="KNOCK_CONFIG_KEY_FILE=$managed/config-key"
    --setenv="KNOCK_ENCRYPTED_RELAY_CONFIG=$sealed"
    --setenv="KNOCK_SSH_TARGET=127.0.0.1:22182"
    --setenv="KNOCK_HOST_PREFLIGHT_SOCKET=$managed/preflight.sock"
    --setenv="KNOCK_SSH_KEYS_DIR=$ssh_runtime/keys"
)
if [[ "$state" == /* ]]; then
    args+=(--setenv="KNOCK_RELAY_OVERRIDE_FILE=$state/relay-override.json")
fi
KNOCK_API_URL_FILE="$managed/control-url" KNOCK_API_CA_FILE="$managed/control-ca.pem" \
    KNOCK_DEVICE_TOKEN_FILE="$managed/device-token" "$managed/frpc" knock list >/dev/null
systemd-run --quiet --unit vos-knock-watcher --collect --property Restart=on-failure \
    "${args[@]}" "$managed/frpc" knock watch-ssh
for attempt in {1..20}; do
    [[ ! -S "$managed/preflight.sock" ]] || break
    sleep .1
done
[[ -S "$managed/preflight.sock" ]]
systemctl is-active --quiet vos-knock-watcher.service
echo "V-Knock host agent running for vos_support"
