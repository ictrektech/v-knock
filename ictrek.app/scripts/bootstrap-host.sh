#!/bin/sh
# Provision the V-Knock host agent from the app package.
#
# The VOS platform starts this service together with the application. It
# registers the device against the control service, stores the enrollment on
# the host and hands the host agent to systemd. The host agent restores the
# managed credentials into the application runtime directory and keeps them
# there across reboots and upgrades.
#
# The service stays alive so the platform keeps seeing a healthy application
# stack. Before it idles it releases the host filesystem and drops every
# capability, so the container cannot touch the device any more.
set -u

host_root=/host
control_url=${KNOCK_BOOTSTRAP_CONTROL_URL:-}
control_ip=${KNOCK_BOOTSTRAP_CONTROL_IP:-}
config_dir=$host_root/etc/vos-knock
scratch=$host_root/run/vos-knock-bootstrap

log() { printf 'v-knock bootstrap: %s\n' "$1" >&2; }

provision() {
    if [ -z "$control_url" ]; then
        log "this package does not declare an HTTPS control endpoint"
        return 1
    fi
    case "$control_url" in
        https://*) ;;
        *) log "the control endpoint must use HTTPS"; return 1 ;;
    esac

    umask 077
    install -d -m 0700 "$config_dir" || return 1
    install -d -m 0700 "$scratch" || return 1

    if [ -s "$config_dir/enrollment.json" ]; then
        # The host already carries an enrollment. Keep it: a deployed device
        # must not be re-enrolled behind the operator's back.
        enrollment_source=/etc/vos-knock/enrollment.json
    else
        printf '%s\n' "$control_url" > "$scratch/control-url" || return 1
        if [ -n "$control_ip" ]; then
            printf '%s\n' "$control_ip" > "$scratch/control-ip" || return 1
        fi
        if ! KNOCK_API_URL_FILE="$scratch/control-url" \
             KNOCK_ENROLLMENT_CREDENTIAL_PATH="$config_dir/device-credential" \
             /usr/bin/frpc knock self-enroll-device > "$scratch/identity.json"; then
            log "the control service did not accept the device registration"
            return 1
        fi
        uuid=$(sed -n 's/.*"uuid"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$scratch/identity.json")
        if [ -z "$uuid" ]; then
            log "the control service did not return a device identity"
            return 1
        fi
        token=$(cat "$config_dir/device-credential")
        {
            printf '{"control_url":"%s","device_uuid":"%s","device_token":"%s"' "$control_url" "$uuid" "$token"
            if [ -n "$control_ip" ]; then
                printf ',"control_ip":"%s"' "$control_ip"
            fi
            printf '}\n'
        } > "$scratch/enrollment.json" || return 1
        enrollment_source=/run/vos-knock-bootstrap/enrollment.json
    fi

    install -d -m 0750 "$host_root/usr/local/libexec/vos-knock" || return 1
    cp /usr/local/libexec/vos-knock/install_host.sh "$scratch/install_host.sh" || return 1
    chmod 0750 "$scratch/install_host.sh" || return 1

    # The installer runs on the host: it creates the locked support account, the
    # systemd units and the managed credential directory.
    nsenter -t 1 -m -u -i -n -p -- /bin/bash -c \
        "VKNOCK_DEFER_START=1 bash /run/vos-knock-bootstrap/install_host.sh < $enrollment_source" || return 1
    log "the host agent is scheduled for vos_support"
    return 0
}

attempt=1
provisioned=0
while [ "$attempt" -le 30 ]; do
    if provision; then
        provisioned=1
        break
    fi
    attempt=$((attempt + 1))
    log "provisioning attempt $attempt failed, retrying"
    sleep 10
done

if [ "$provisioned" = 1 ]; then
    printf 'ok\n' > "$config_dir/bootstrap-status" 2>/dev/null || true
else
    log "the host agent is not provisioned; the next application start retries it"
    printf 'failed\n' > "$config_dir/bootstrap-status" 2>/dev/null || true
fi

# Give the host filesystem and every capability back before idling.
umount "$host_root" 2>/dev/null || umount -l "$host_root" 2>/dev/null || true
exec su -s /bin/sh nobody -c 'exec /bin/sleep infinity'
