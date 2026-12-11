#!/usr/bin/env bash
# Run on the VOS host as root after installing V-Knock. Provisioning JSON comes
# over stdin during deployment. The root-only enrollment is reused at boot.
set -euo pipefail

[[ $(id -u) == 0 ]] || { echo "V-Knock host provisioning requires root" >&2; exit 1; }

config_dir=/etc/vos-knock
enrollment=$config_dir/enrollment.json
installed=/usr/local/libexec/vos-knock/install_host.sh
unit=/etc/systemd/system/vos-knock-host.service
runtime=/run/vos/apps/com.ictrek.v-knock
managed=$runtime/managed
ssh_runtime=/run/v-knock-ssh
agent=$ssh_runtime/agent
refresh_unit=/etc/systemd/system/vos-knock-host-refresh.service

if [[ ${1:-} == --auto && $# == 1 ]]; then
    container_id=$(docker ps --filter label=io.vos.platform.managed=true \
        --format '{{.ID}} {{.Label "com.docker.compose.service"}}' |
        awk '$2 == "v-knock-amd" || $2 == "v-knock-arm" { print $1 }')
    [[ -n "$container_id" && "$container_id" != *$'\n'* ]] || { echo 'Install and start V-Knock from the VOS App Store first' >&2; exit 1; }
    if [[ -s "$enrollment" && ! -L "$enrollment" && $(stat -c '%u:%a' "$enrollment") == 0:600 ]]; then
        exec bash "$0" < "$enrollment"
    fi
    install -d -m 0700 "$config_dir"
    scratch=$(mktemp -d "$config_dir/.automatic-enrollment.XXXXXX")
    trap 'rm -rf "$scratch"' EXIT
    control=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$container_id" | sed -n 's/^KNOCK_BOOTSTRAP_CONTROL_URL=//p')
    control_ip=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$container_id" | sed -n 's/^KNOCK_BOOTSTRAP_CONTROL_IP=//p')
    [[ "$control" == https://* ]] || { echo 'This V-Knock package does not specify an HTTPS enrollment endpoint' >&2; exit 1; }
    printf '%s\n' "$control" > "$scratch/control-url"
    if [[ -n "$control_ip" ]]; then
        printf '%s\n' "$control_ip" > "$scratch/control-ip"
    fi
    image=$(docker inspect --format '{{.Image}}' "$container_id")
    extract=$(docker create --pull=never --network=none "$image")
    trap 'docker rm "$extract" >/dev/null; rm -rf "$scratch"' EXIT
    docker cp "$extract:/usr/bin/frpc" "$scratch/frpc"
    chmod 0700 "$scratch/frpc"
    KNOCK_API_URL_FILE="$scratch/control-url" KNOCK_ENROLLMENT_CREDENTIAL_PATH="$config_dir/automatic-device-token" \
        "$scratch/frpc" knock self-enroll-device > "$scratch/identity.json"
    python3 - "$control" "$control_ip" "$scratch/identity.json" "$config_dir/automatic-device-token" > "$scratch/enrollment.json" <<'PY'
import json
import sys
from pathlib import Path

control, address, identity, token = sys.argv[1:]
data = {"control_url": control, "device_uuid": json.loads(Path(identity).read_text())["uuid"],
        "device_token": Path(token).read_text().strip()}
if address:
    data["control_ip"] = address
json.dump(data, sys.stdout)
PY
    bash "$0" < "$scratch/enrollment.json"
    exit 0
fi

agent_binary() {
    local mount_options
    mount_options=$(findmnt -T "$ssh_runtime" -n -o OPTIONS)
    if [[ ,$mount_options, == *,noexec,* ]]; then
        printf '%s/frpc\n' "$(dirname "$installed")"
    else
        printf '%s/frpc\n' "$agent"
    fi
}

find_container() {
    docker ps --filter label=io.vos.platform.managed=true \
        --filter 'label=com.docker.compose.service' --format '{{.ID}} {{.Label "com.docker.compose.service"}}' |
        awk '$2 == "v-knock-amd" || $2 == "v-knock-arm" { print $1 }'
}

# Platform-managed installations pin the V-Knock image outside of app storage.
# Copy the agent from a fresh, stopped container made from that image ID.
check_platform_image() {
    local running=$1 expected=$2 installed
    installed=$(docker image inspect --format '{{.Id}}' "$expected") || return
    [[ $(docker inspect --format '{{.Image}}' "$running") == "$installed" ]] || return 1
    printf '%s\n' "$installed"
}

copy_agent_binary() (
    local running=$1 dest=$2 expected image extract
    if [[ ! -e /etc/vos/v-knock/approved-image ]]; then
        docker cp "$running:/usr/bin/frpc" "$dest"
        return
    fi
    expected=$(</etc/vos/v-knock/approved-image)
    [[ "$expected" =~ ^[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}$ ]] || exit 1
    image=$(check_platform_image "$running" "$expected") || {
        echo "V-Knock app image is not approved by VOS" >&2
        exit 1
    }
    extract=$(docker create --pull=never --network=none "$image")
    trap 'docker rm "$extract" >/dev/null' EXIT
    docker cp "$extract:/usr/bin/frpc" "$dest"
)

if [[ ${1:-} == --restore && $# == 1 ]]; then
    [[ -f "$enrollment" && ! -L "$enrollment" && $(stat -c "%u:%a" "$enrollment") == 0:600 ]]
    exec < "$enrollment"
elif [[ ${1:-} == --refresh && $# == 1 ]]; then
    container=$(find_container)
    [[ -n "$container" && "$container" != *$'\n'* ]] || exit 0
    image=$(docker inspect --format '{{.Image}}' "$container")
    if systemctl is-active --quiet vos-knock-watcher.service && [[ -S "$managed/preflight.sock" ]] &&
        [[ -f "$agent/image" && $(<"$agent/image") == "$image" ]]; then
        exit 0
    fi
    [[ ! -L "$ssh_runtime" ]] || exit 1
    install -d -m 0711 "$ssh_runtime"
    exec 9>"$ssh_runtime/upgrade.lock"
    flock -n 9 || exit 0
    if systemctl is-active --quiet vos-knock-watcher.service; then
        current=$agent
        current_binary=$(agent_binary)
        if [[ ! -f "$agent/image" || ! -x "$current_binary" ]]; then
            current=$managed
            current_binary=$managed/frpc
        fi
        sessions=$(KNOCK_API_URL_FILE="$current/control-url" KNOCK_API_CA_FILE="$current/control-ca.pem" \
            KNOCK_DEVICE_TOKEN_FILE="$current/device-token" "$current_binary" knock list) || exit 0
        busy=$(printf '%s' "$sessions" | python3 -c 'import json,sys; print(any(s["state"] in ("approved", "ready", "reconnecting") for s in json.load(sys.stdin)))')
        [[ $busy == False ]] || exit 0
    fi
    exec "$installed" --restore
elif [[ $# == 0 ]]; then
    source_path=${BASH_SOURCE[0]:-}
    [[ -f "$source_path" ]] || { echo "Run the V-Knock release installer from its file" >&2; exit 1; }
    [[ ! -t 0 ]] || {
        echo "Usage: bash v-knock-host-install.sh < /path/to/enrollment.json" >&2
        exit 1
    }
    install -d -m 0700 "$config_dir" "$(dirname "$installed")"
    python3 -c '
import base64, ipaddress, json, os, pathlib, sys, tempfile, uuid
from urllib.parse import urlsplit

try:
    record = json.load(sys.stdin)
    automatic = isinstance(record, dict) and "device_uuid" in record
    required = ({"control_url", "device_token", "device_uuid"} if automatic else
                {"control_url", "control_ca", "device_token", "config_key"})
    if not isinstance(record, dict) or required - record.keys() or record.keys() - (required | {"control_ip"}):
        raise ValueError
    if any(not isinstance(value, str) for value in record.values()):
        raise ValueError
    url = urlsplit(record["control_url"])
    if url.scheme != "https" or not url.hostname or url.username or url.query or url.fragment:
        raise ValueError
    if len(record["device_token"]) < 32 or any(c.isspace() for c in record["device_token"]):
        raise ValueError
    if automatic:
        identity = uuid.UUID(record["device_uuid"])
        if identity.version != 4 or str(identity) != record["device_uuid"]:
            raise ValueError
    else:
        if len(base64.b64decode(record["config_key"], validate=True)) != 32 or "BEGIN CERTIFICATE" not in record["control_ca"]:
            raise ValueError
    if "control_ip" in record:
        address = ipaddress.ip_address(record["control_ip"])
        if "%" in str(address):
            raise ValueError
        record["control_ip"] = str(address)
except (ValueError, TypeError):
    sys.exit("Invalid V-Knock enrollment JSON. Pass the nonempty, device-specific enrollment file on stdin.")
path = pathlib.Path(sys.argv[1])
with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as temp:
    json.dump(record, temp)
    temporary = pathlib.Path(temp.name)
    temp.flush()
    os.fsync(temp.fileno())
temporary.replace(path)
' "$enrollment"
    install -m 0750 "$source_path" "$installed.next"
    mv -f "$installed.next" "$installed"
    cat > "$unit.next" <<'UNIT'
[Unit]
Description=Restore V-Knock support after VOS host startup
Wants=network-online.target docker.service
After=network-online.target docker.service
ConditionPathExists=/etc/vos-knock/enrollment.json
StartLimitIntervalSec=0

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/libexec/vos-knock/install_host.sh --restore
ExecStop=-/usr/bin/systemctl stop vos-knock-watcher.service vos-knock-sshd.service
Restart=on-failure
RestartSec=12s
TimeoutStartSec=45s

[Install]
WantedBy=multi-user.target
UNIT
    chmod 0644 "$unit.next"
    mv -f "$unit.next" "$unit"
    cat > "$refresh_unit" <<'UNIT'
[Unit]
Description=Apply V-Knock host agent updates after support drains
Requires=docker.service
After=docker.service vos-knock-host.service

[Service]
Type=oneshot
ExecStart=/usr/local/libexec/vos-knock/install_host.sh --refresh
TimeoutStartSec=45s
UNIT
    cat > /etc/systemd/system/vos-knock-host-refresh.timer <<'TIMER'
[Unit]
Description=Check the installed V-Knock application for a host agent update

[Timer]
OnBootSec=30s
OnUnitInactiveSec=15s

[Install]
WantedBy=timers.target
TIMER
    systemctl daemon-reload
    systemctl enable vos-knock-host.service >/dev/null 2>&1
    systemctl enable --now vos-knock-host-refresh.timer >/dev/null 2>&1
    if [[ ${VKNOCK_DEFER_START:-0} == 1 ]]; then
        # The installer runs before the app container exists, so the host agent
        # cannot restore the managed credentials yet. Hand the unit to systemd
        # and let it retry until the application is running.
        systemctl enable --now --no-block vos-knock-host.service >/dev/null 2>&1 || true
        echo "V-Knock host agent scheduled for vos_support"
        exit 0
    fi
    if systemctl is-active --quiet vos-knock-watcher.service; then
        systemctl start --no-block vos-knock-host-refresh.service
        echo "V-Knock host agent update scheduled after active support ends"
    else
        systemctl start vos-knock-host.service
        echo "V-Knock host agent running for vos_support"
    fi
    exit 0
else
    echo "Usage: v-knock-host-install.sh" >&2
    exit 1
fi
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

container=$(find_container)
[[ -n "$container" && "$container" != *$'\n'* ]] || { echo "Expected one running V-Knock instance" >&2; exit 1; }
[[ ! -L "$ssh_runtime" ]] || exit 1
install -d -m 0711 "$ssh_runtime"
install -d -m 0700 "$agent" "$managed"
python3 -c '
import base64, json, os, stat, sys, uuid
from urllib.parse import urlsplit

data = json.load(sys.stdin)
url = urlsplit(data["control_url"])
assert url.scheme == "https" and url.hostname and not url.username
assert len(data["device_token"]) >= 32
if "device_uuid" not in data:
    assert len(base64.b64decode(data["config_key"], validate=True)) == 32
    assert "BEGIN CERTIFICATE" in data["control_ca"]
for directory in sys.argv[1:]:
    dirfd = os.open(directory, os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        info = os.fstat(dirfd)
        assert info.st_uid == 0 and stat.S_IMODE(info.st_mode) == 0o700
        entries = [("control-url", "control_url"), ("device-token", "device_token"),
                   ("control-ca.pem", "control_ca"), ("config-key", "config_key"),
                   ("control-ip", "control_ip"), ("enrolled-uuid", "device_uuid")]
        for name, key in entries:
            if key not in data:
                try:
                    os.unlink(name, dir_fd=dirfd)
                except FileNotFoundError:
                    pass
                continue
            temporary = name + "." + uuid.uuid4().hex
            try:
                fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600, dir_fd=dirfd)
                with os.fdopen(fd, "w") as handle:
                    handle.write(data[key] + "\n")
                os.replace(temporary, name, src_dir_fd=dirfd, dst_dir_fd=dirfd)
            finally:
                try:
                    os.unlink(temporary, dir_fd=dirfd)
                except FileNotFoundError:
                    pass
    finally:
        os.close(dirfd)
' "$managed" "$agent"
binary=$(agent_binary)
copy_agent_binary "$container" "$binary.next"
chmod 0700 "$binary.next"
mv -f "$binary.next" "$binary"
if ! docker exec "$container" /usr/bin/frpc knock register-device >/dev/null; then
    echo "V-Knock could not reach the control API from the app container. Check HTTPS and DNS, or supply the approved control_ip in the enrollment file." >&2
    exit 1
fi
"$binary" knock ensure-host-account
[[ $("$binary" knock ssh-users) == "$account" ]]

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
if ! systemctl is-active --quiet vos-knock-sshd.service; then
    systemctl reset-failed vos-knock-sshd.service 2>/dev/null || true
    systemd-run --quiet --unit vos-knock-sshd --collect --property Restart=on-failure \
        /usr/sbin/sshd -D -e -f "$ssh_runtime/sshd_config"
fi

sealed=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$container" |
    sed -n 's/^KNOCK_ENCRYPTED_RELAY_CONFIG=//p')
[[ -f "$agent/enrolled-uuid" || "$sealed" == v1:* ]]
state=$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/state"}}{{println .Source}}{{end}}{{end}}' "$container")
args=(
    --setenv="KNOCK_API_URL_FILE=$agent/control-url"
    --setenv="KNOCK_DEVICE_TOKEN_FILE=$agent/device-token"
    --setenv="KNOCK_API_CA_FILE=$agent/control-ca.pem"
    --setenv="KNOCK_CONFIG_KEY_FILE=$agent/config-key"
    --setenv="KNOCK_HOST_UPGRADE_LOCK=$ssh_runtime/upgrade.lock"
    --setenv="KNOCK_ENCRYPTED_RELAY_CONFIG=$sealed"
    --setenv="KNOCK_SSH_TARGET=127.0.0.1:22182"
    --setenv="KNOCK_HOST_PREFLIGHT_SOCKET=$managed/preflight.sock"
    --setenv="KNOCK_SSH_KEYS_DIR=$ssh_runtime/keys"
)
if [[ -f "$agent/enrolled-uuid" ]]; then
    args+=(--setenv=KNOCK_SESSION_RELAY=1)
fi
if [[ "$state" == /* ]]; then
    args+=(--setenv="KNOCK_RELAY_OVERRIDE_FILE=$state/relay-override.json")
fi
KNOCK_API_URL_FILE="$agent/control-url" KNOCK_API_CA_FILE="$agent/control-ca.pem" \
    KNOCK_DEVICE_TOKEN_FILE="$agent/device-token" "$binary" knock list >/dev/null
systemctl stop vos-knock-watcher.service 2>/dev/null || true
systemctl reset-failed vos-knock-watcher.service 2>/dev/null || true
systemd-run --quiet --unit vos-knock-watcher --collect --property Restart=on-failure \
    "${args[@]}" "$binary" knock watch-ssh
for attempt in {1..20}; do
    [[ ! -S "$managed/preflight.sock" ]] || break
    sleep .1
done
[[ -S "$managed/preflight.sock" ]]
systemctl is-active --quiet vos-knock-watcher.service
docker inspect --format '{{.Image}}' "$container" > "$agent/image"
echo "V-Knock host agent running for vos_support"
