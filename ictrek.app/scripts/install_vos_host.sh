#!/usr/bin/env bash
# Called by the VOS host unit after its worker has approved the app package.
set -euo pipefail
umask 077
[[ $(id -u) == 0 ]]

policy=/etc/vos/v-knock
managed=/etc/vos-knock
installer="$(dirname "$(realpath "$0")")/install_host.sh"
[[ -f "$installer" && ! -L "$installer" ]]
[[ $(stat -c '%u:%a' "$policy") == 0:700 ]]
for field in approved-image control-url control-ca.pem config-key; do
    [[ -f "$policy/$field" && ! -L "$policy/$field" && $(stat -c '%u:%a' "$policy/$field") == 0:600 ]]
done
expected=$(<"$policy/approved-image")
[[ "$expected" =~ ^[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}$ ]]
image=$(docker image inspect --format '{{.Id}}' "$expected")
container=$(docker ps --filter label=io.vos.platform.managed=true \
    --format '{{.ID}} {{.Label "com.docker.compose.service"}}' |
    awk '$2 == "v-knock-amd" || $2 == "v-knock-arm" { print $1 }')
[[ -n "$container" && "$container" != *$'\n'* ]]
[[ $(docker inspect --format '{{.Image}}' "$container") == "$image" ]]

[[ ! -L "$managed" ]]
install -d -m 0700 "$managed"
exec 9>"$managed/platform-bootstrap.lock"
flock 9

if [[ -f "$managed/enrollment.json" && ! -L "$managed/enrollment.json" &&
      $(stat -c '%u:%a' "$managed/enrollment.json") == 0:600 ]]; then
    exec bash "$installer" < "$managed/enrollment.json"
fi

scratch=$(mktemp -d "$managed/.platform-bootstrap.XXXXXX")
extract=
cleanup() {
    if [[ -n "$extract" ]]; then
        docker rm "$extract" >/dev/null || true
    fi
    rm -rf "$scratch"
}
trap cleanup EXIT
extract=$(docker create --pull=never --network=none "$image")
docker cp "$extract:/usr/bin/frpc" "$scratch/frpc"
chmod 0700 "$scratch/frpc"
docker exec "$container" /usr/bin/frpc knock device-uuid > "$scratch/device-uuid"
[[ -f "$policy/enrollment-grant" && ! -L "$policy/enrollment-grant" &&
   $(stat -c '%u:%a' "$policy/enrollment-grant") == 0:600 ]]
KNOCK_DEVICE_UUID_FILE="$scratch/device-uuid" \
    KNOCK_API_URL_FILE="$policy/control-url" \
    KNOCK_API_CA_FILE="$policy/control-ca.pem" \
    KNOCK_ENROLLMENT_CREDENTIAL_PATH="$managed/platform-device-token" \
    "$scratch/frpc" knock enroll-device < "$policy/enrollment-grant"

python3 - "$policy" "$managed/platform-device-token" > "$scratch/enrollment.json" <<'PY'
import json
from pathlib import Path
import sys

policy, credential = map(Path, sys.argv[1:])
json.dump({
    "control_url": (policy / "control-url").read_text().strip(),
    "control_ca": (policy / "control-ca.pem").read_text(),
    "device_token": credential.read_text().strip(),
    "config_key": (policy / "config-key").read_text().strip(),
}, sys.stdout)
PY
bash "$installer" < "$scratch/enrollment.json"
