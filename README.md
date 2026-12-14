# V-Knock Remote Support

V-Knock is a VOS application for giving an engineer temporary access to the
device. It uses [Knock](https://github.com/huluxiaohuowa/knock) for the
developer console and relay. V-Knock follows the ordinary VOS installation,
enable, disable and upgrade flow and has no PGV dependency.

The page uses the VOS display language and updates immediately when you switch between Chinese and English.
Incoming offers and open sessions have separate queues. Choose a 15, 30 or 60 minute preset or enter a custom duration. Finished sessions appear under **Support history on this device**.

[简体中文](README_zh.md) · [Operator and API reference](V-KNOCK.md)

## Screenshot

![V-Knock 0.0.5 with two incoming offers, an open session and the minutes or hours selector.](docs/screenshots/client-en.png)
V-Knock 0.0.5 with two incoming offers, an open session and the minutes or hours selector.

## Request support from the device

1. In the VOS app drawer, open **Remote Support** as a system or platform
   administrator.
2. Select a work duration in minutes or hours and choose **Request support**.
   A developer has 30 minutes to claim the request.
3. Share the local device UUID and the six-digit pairing code shown under **Open sessions** with the developer. The work timer starts when they verify the code and claim the request with their public key.
4. Review progress under **Open sessions**, or choose
   **End support** to terminate the selected session immediately.

## Respond to an incoming offer

1. In **Awaiting approval**, check the engineer, pairing code, work duration,
   and approval deadline.
2. Choose **Approve** or **Decline** directly. Approval authorizes the shown duration.
   The timer begins after V-Knock installs the engineer’s temporary public key.
3. One device can run several sessions. Each session has its own timer,
   SSH key, relay bindings and **End support** action.

When both bindings are ready, the developer receives a working SSH command
and a link to the VOS management page. VOS sign-in applies to the Web link.
V-Knock removes the engineer’s temporary key and stops both mappings when
the session ends or expires.

## Setup and troubleshooting

The normal installation uses the managed relay configured by the operator.
**Advanced settings** allows an administrator to supply a replacement or
restore the default. The inputs are write-only and show the configuration
mode. Use **API and help** for the device control API and refer to
[Operator and API reference](V-KNOCK.md) for provisioning details.

A host that never ran the V-Knock installer still works. The application
container keeps the relay tunnel, confirms which built-in host account the
host accepts and reports that account with the session. The device page
shows the account in use.

If a request expires, start a new one. If a session remains in preparation,
check that the operator has enrolled the device and provisioned its
support watcher. An administrator can decline or end any session visible
on the device.

## Release a VOS package

1. Build and push the Linux AMD64 and ARM64 service images. Record the tags in
   Feishu under `AMD_with_mxn100` and `ARM_without_cuda`, respectively.
2. From a clean checkout, run `./ictrek.app/scripts/update_version.sh`.
   It pushes the version bump and the `vos-v-knock-v*` trigger tag.
3. Verify the VOS release workflow. It reads the image tags from Feishu,
   builds the pull package, publishes a GitHub Release and uploads the
   package to the VOS App Store stable channel.
4. Refresh the default source in VOS App Store and verify the app and its
   version by searching for **V-Knock**. The workflow can also publish a
   previously released version to the store.

GitHub Actions uses `FRPS_CONFIG` and `KNOCK_CONFIG_KEY` to seal relay defaults. VOS must supply the matching runtime key. See [Deployment and API](V-KNOCK.md) for device enrollment and watcher requirements.

Finished sessions are saved on the device in the VOS app data volume for access across upgrades and when the support service is unreachable.

Managed hosts authorize the dedicated `vos_support` account with a temporary SSH public key, then remove it at session end. The managed account joins the host `sudo` and `docker` groups, so a new support login can also run `docker` directly. The GitHub release includes the host provisioning script. Before submitting support, V-Knock checks the VOS host and restores a missing managed account or sudo rule. The sudo rule persists across sessions. If a developer declines your request, the VOS app shows the result and you can request support again. The VOS page shows its own UUID and reports when it receives a developer offer. The VOS app data volume preserves the device UUID. The host installer enables automatic enrollment and watcher recovery after a host restart.

Established sessions tolerate brief Knock control API failures. The watcher retries within the current server’s heartbeat window, while the authorized end time and explicit cancellation still apply.
With a resumable managed relay, an offline session stays authorized until
its original expiry. Its two ports work again when the device reconnects.
The app and host agent log the same session ID for stop requests and
interruptions. An administrator's end request has `source=vos_admin`;
the agent records interruptions as `source=host_agent`.

During a managed relay upgrade, each approved session keeps its assigned relay. Reconnect using the same SSH command or VOS link shown in Knock.

### App and host agent updates

Open **About** in the app header to see the installed V-Knock version and running image. Normal releases match the Knock server. For a packaging-only fix, use update_version.sh --package-only. It reuses the verified server-matched image and reserves the next final patch for the corresponding server release.

After installing the V-Knock host installer for this version, the host checks for app image updates and switches its support agent after existing sessions finish. The VOS app UI can update separately while the host still carries the original SSH and VOS connections.

If Docker DNS cannot resolve the control hostname, the deployment operator can include its approved address in `control_ip` in the enrollment JSON. The HTTPS URL and certificate hostname stay the same. Run the host installer with that JSON on stdin.

## VOS-managed setup

On a VOS deployment with the trusted V-Knock host action enabled, install or upgrade V-Knock through the normal App Store flow. VOS starts the host component and V-Knock registers the device automatically. The app keeps the existing request, approval, and connection workflow. Operators configure the host bootstrap and enrollment grant as part of VOS provisioning.

### Set up support on a new VOS host

Installing V-Knock from the VOS App Store is enough. The package starts a `v-knock-host-bootstrap` service next to the application. It registers the device over HTTPS, stores the enrollment in `/etc/vos-knock/enrollment.json` on the VOS host and hands `vos-knock-host.service` to systemd. The bootstrap service idles as an unprivileged process once the host agent is in place and records the outcome in `/etc/vos-knock/bootstrap-status`. Device approval and pairing remain part of the normal support workflow.

Run `sudo bash v-knock-host-install.sh --auto` on the VOS host only to repair a host whose bootstrap did not complete. Use the installer from the same GitHub release as the app.

For a deployment that enables automatic enrollment, set `KNOCK_BOOTSTRAP_CONTROL_URL` in the app package release and optionally set `KNOCK_BOOTSTRAP_CONTROL_IP` for networks where Docker cannot resolve that hostname. The URL and IP are published in the package and must contain no credentials. Previous enrollments can continue using their existing configuration.

If the host support service is missing, the app reports that setup is needed before requesting support.

## VOS offline startup / 离线启动

离线启动需要本机已缓存所选平台的镜像，且原存储已挂载并可写。应用会自动重建临时运行目录。请保留数据中的隐藏文件 .vos-volume-id。若日志出现 VOS storage not ready，请恢复原存储和标记后重新启用应用。离线时依赖外网的功能仍需联网。API、端口和认证方式保持不变。 远程协助仍需控制端可达。

Offline startup requires cached images for the selected platform and the original writable storage. The app recreates its temporary runtime directory. Keep the hidden .vos-volume-id file with the data. If the log shows VOS storage not ready, restore the original mount and marker before enabling the app again. Online features still require connectivity. APIs, ports and authentication are unchanged. Remote support requires a reachable control service.
