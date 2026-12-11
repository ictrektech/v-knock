#!/bin/sh
# Provision the V-Knock host agent from the app package.
#
# The VOS platform runs this service once during installation (manifest
# lifecycle: docker-compose-service). It registers the device against the
# control service, stores the enrollment on the host and hands the host agent
# to systemd. The host agent restores the managed credentials into the app
# runtime directory and keeps them there across reboots and upgrades.
set -eu

host_root=/host
control_url=${KNOCK_BOOTSTRAP_CONTROL_URL:-}
control_ip=${KNOCK_BOOTSTRAP_CONTROL_IP:-}
config_dir=$host_root/etc/vos-knock
scratch=$host_root/run/vos-knock-bootstrap

if [ -z "$control_url" ]; then
    echo "This V-Knock package does not declare an HTTPS control endpoint" >&2
    exit 1
fi
case "$control_url" in
    https://*) ;;
    *) echo "The V-Knock control endpoint must use HTTPS" >&2; exit 1 ;;
esac

umask 077
install -d -m 0700 "$config_dir"
install -d -m 0700 "$scratch"

if [ -s "$config_dir/enrollment.json" ]; then
    # The host already carries an enrollment. Keep it: a deployed device must
    # not be re-enrolled behind the operator's back.
    echo "Keeping the existing V-Knock host enrollment"
    enrollment_source=/etc/vos-knock/enrollment.json
else
    printf '%s\n' "$control_url" > "$scratch/control-url"
    if [ -n "$control_ip" ]; then
        printf '%s\n' "$control_ip" > "$scratch/control-ip"
    fi
    KNOCK_API_URL_FILE="$scratch/control-url" \
    KNOCK_ENROLLMENT_CREDENTIAL_PATH="$config_dir/device-credential" \
        /usr/bin/frpc knock self-enroll-device > "$scratch/identity.json"
    uuid=$(sed -n 's/.*"uuid"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$scratch/identity.json")
    if [ -z "$uuid" ]; then
        echo "The control service did not return a device identity" >&2
        exit 1
    fi
    token=$(cat "$config_dir/device-credential")
    {
        printf '{"control_url":"%s","device_uuid":"%s","device_token":"%s"' "$control_url" "$uuid" "$token"
        if [ -n "$control_ip" ]; then
            printf ',"control_ip":"%s"' "$control_ip"
        fi
        printf '}\n'
    } > "$scratch/enrollment.json"
    enrollment_source=/run/vos-knock-bootstrap/enrollment.json
fi

install -d -m 0750 "$host_root/usr/local/libexec/vos-knock"
cp /usr/local/libexec/vos-knock/install_host.sh "$scratch/install_host.sh"
chmod 0750 "$scratch/install_host.sh"

# The installer runs on the host: it creates the locked support account, the
# systemd units and the managed credential directory.
nsenter -t 1 -m -u -i -n -p -- /bin/bash -c \
    "VKNOCK_DEFER_START=1 bash /run/vos-knock-bootstrap/install_host.sh < $enrollment_source"
