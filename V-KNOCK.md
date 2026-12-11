# V-Knock device client

V-Knock is the VOS device-side integration for
[Knock](https://github.com/huluxiaohuowa/knock), built on FRP v0.72.0.
The normal `frpc -c frpc.toml` command retains the upstream relay behavior.

## Device operations

- Customer starts support with a work duration chosen in minutes or hours. The authorization
  starts when a developer claims the request with their public key. The
  claim window is 30 minutes from request creation. If a developer declines
  the request, the main page displays a notification and the device keeps the
  denied entry in its history. The customer can submit a new request immediately.
  Existing session and history APIs report the result as `state: "denied"`.
- A developer offers support with their public key and requested duration.
  A developer can offer support only for a device they have supported
  before. The customer has 30 minutes to approve or decline the stated
  duration. The work timer begins when the device writes the public key.
- For a customer request, V-Knock displays the six-digit pairing code. Share it and the local device UUID with the developer so they can verify the request in Knock before claiming it. The customer approves or declines a developer offer directly. Access ends when the selected time runs out or the customer ends the session.

During development, device operations are available as commands:

```sh
frpc knock start-ssh 30
frpc knock list
frpc knock approve-ssh SESSION_ID
frpc knock deny SESSION_ID
frpc knock end SESSION_ID
```

Run the device watcher once under a supervisor using `frpc knock watch-ssh`.
Use `frpc knock serve-ssh SESSION_ID` for a single supervised session.
The watcher activates approved sessions and resumes authorized sessions
when the managed relay advertises support for it. The
session restricts the developer key to its own loopback source address.
Different developers can work concurrently and are disconnected
independently. For an established session, the watcher retries temporary
control-plane failures for approximately eight seconds from the last successful
heartbeat while the relay is available. An explicit cancellation or the
authorized end time still stops access. A lost SSH transport can require
reconnection even when control-plane retries succeed. When the managed relay
supports resumption, the app keeps retrying until the original authorization
expires. The session may report `reconnecting` while offline and the
developer can reconnect using the same SSH and VOS ports after recovery.
Explicit end and the original expiry still revoke access. Older relays
and advanced relay overrides retain the short retry window.

For stop attribution, match `session_id` in the VOS app container and
host agent logs. `source=vos_admin` records an authenticated end request
from the VOS app endpoint and whether Knock confirmed it.
`source=host_agent` records runtime interruption, recovery or shutdown.
Diagnostic reasons include `timeout`, `network_error`, `relay_unavailable`,
`authorization_expired`, `local_shutdown`, `http_<status>` and `local_error`.
When the operator rolls out a managed relay, a newly approved session
may carry the optional integer `relay_port` (1–65535) in the Knock session
response. The client applies that FRP listener port for this session and
its reconnects. Automatically enrolled hosts get the relay address and a scoped credential
from the control service. Legacy enrolled hosts use the managed config. If the field is absent or the relay is
explicitly overridden, the client uses its configured listener port.
Developers keep using the SSH and VOS ports shown for the session.
An eligible device session also reports `resume_supported: true` when
resumption is enabled. The host agent uses this capability automatically.
The browser uses the same VOS app endpoints for `reconnecting` sessions.
The relay credential stays with the host agent.
The watcher adds an expiry to each key and removes the key
when its proxy closes. The developer retains their private key. The VOS
HTTPS endpoint on 1180 is forwarded through its own temporary relay port. The VOS login
continues to apply and the browser validates the VOS endpoint certificate.
Keep access to the relay range limited to the intended operators.

## Devices without the host installer

A VOS host that never ran the host installer has no managed account, no
dedicated SSH listener and no host agent. V-Knock still supports that host.
The application container keeps the relay tunnel itself and the developer
logs in with a built-in host account.

The container confirms the host accounts before it serves a session. It
tries every candidate in `KNOCK_FALLBACK_ACCOUNTS` and reports the first
one the host accepts, so the device decides which account to use. The
control service only checks that the reported account is a non-root name
and never approves a single device.

The fallback uses these settings:

- `KNOCK_FALLBACK_SSH_TARGET` — the host SSH service as the container sees
  it. Defaults to `${VOS_HOST_GW_IP}:22`.
- `KNOCK_FALLBACK_WEB_TARGET` — the VOS gateway that serves the device
  pages. Defaults to `${VOS_HOST_GW_IP}:1180`.
- `KNOCK_FALLBACK_ACCOUNTS` — comma-separated `user:password` candidates.
  Defaults to `ictrek:ictrek,vivibit:vivibit_inc`.

The host agent owns every session while it runs. The container takes a
session over only after the host agent stops answering its preflight
check. Nothing of the installer is assumed to exist: the fallback creates
no account, no listener and no host file.

`GET /app/com.ictrek.v-knock/api/knock/device` reports `access_mode`. It
is `host_agent` while the host agent runs and `host_account` when the
fallback serves the device. The session response carries the account in
`user`.

## Provisioning

The installer supplies `KNOCK_API_URL` or `KNOCK_API_URL_FILE` (HTTPS, loopback HTTP for tests),
`KNOCK_DEVICE_TOKEN` or `KNOCK_DEVICE_TOKEN_FILE` through the runtime secret mechanism,
optional `KNOCK_API_CA_FILE` for an operator-managed CA (the container path
is `/state/control-ca.pem`), and
`KNOCK_RELAY_CONFIG_FILE` as a protected file in FRP's client configuration
format. This file sets the relay hostname and port, relay credentials and TLS
policy. `-c` is a development fallback when no managed relay file is set.
Use an HTTPS hostname or IP with a matching certificate. Update the protected
configuration to move the default relay. New sessions pick up the new configuration. The build and
release artifacts contain no live relay token.

The release workflow seals the FRP default settings from `FRPS_CONFIG` using
the Base64-encoded 32-byte `KNOCK_CONFIG_KEY`. The public package carries only
the authenticated ciphertext in `KNOCK_ENCRYPTED_RELAY_CONFIG`. Provide the
matching key to the device via a VOS-managed runtime secret and point
`KNOCK_CONFIG_KEY_FILE` at it. The watcher receives the same ciphertext and
key-file path from the deployment runtime. The watcher decrypts into memory
when preparing a session. It gives the resulting configuration directly to
frpc and creates no plaintext default relay file. Existing deployments can
still use a protected legacy relay file with an unsealed package. A custom
relay override takes priority over the packaged default.

For a fresh VOS device using a control server that allows automatic enrollment,
install the app from the VOS App Store. The package starts a
`v-knock-host-bootstrap` service next to the application. It registers the
device, stores the enrollment in `/etc/vos-knock/enrollment.json` on the VOS
host and hands `vos-knock-host.service` to systemd. The service idles as an
unprivileged process once the host agent is in place and records the outcome
in `/etc/vos-knock/bootstrap-status`. The package supplies the HTTPS control
URL and may supply a fallback IP. The installer generates and stores the device
credential locally, registers it, and starts the host watcher.

Run `sudo bash v-knock-host-install.sh --auto` on the VOS host only to repair a
host whose bootstrap did not complete. Use the script from the same release as
the app.

The installer calls `PUT /api/v1/sessions/device-self-enrollment` over that HTTPS
URL. It sends the generated 64-character lowercase hexadecimal credential as
a Bearer token and an empty body. HTTP 201 creates the identity. HTTP 200 on a
retry returns the same identity. Both return JSON with the string `uuid`.
HTTP 400 means the request body is invalid, 401 means the credential is invalid
or already reserved for another role, 404 means the operator has not enabled
the feature, 409 means the identity conflicts, 429 means retry after the
`Retry-After` interval, and 500 means the registry could not save the identity.

The host watcher requests its session credential from
`POST /api/v1/sessions/{id}/resume` after approval. The request uses the enrolled
device Bearer credential and an empty body. The success response returns
`token` and `relay_host`; the session also identifies the relay listener port in
`relay_port`. The token permits only the two channels for the approved session
and is not provided to the browser.

For a site that provisions credentials separately, run the same release script
as root with the original device enrollment fields on stdin.
The JSON fields are `control_url` (HTTPS URL), `control_ca` (PEM), `device_token`
and `config_key` (Base64-encoded relay key). Set the optional `control_ip`
to the approved IPv4 or IPv6 address of the HTTPS control endpoint when
the device cannot resolve its hostname. The app and host watcher connect
directly to that address and preserve the hostname in TLS and HTTP.
Omit the field to use the system resolver and proxy configuration.
The device API paths and request bodies stay the same. The script creates the locked
`vos_support` account, verifies noninteractive sudo and launches a
key-only loopback listener and the watcher. Before the VOS app sends a customer request
or approves a developer offer, the watcher checks the local SSH and VOS services.
It recreates a missing locked `vos_support` account and restores the managed
passwordless sudo rule if it was removed. An existing account or sudo rule
that conflicts with the managed configuration requires operator action.
The installer and host preflight ensure the account belongs to the host `sudo` and `docker` groups. A fresh SSH login can run `docker` directly or via `sudo docker`. The group memberships and sudo rule persist.
The session key and both relay mappings are revoked at the end.
The existing authenticated `POST /app/com.ictrek.v-knock/api/knock/sessions/start-ssh`
and `POST /app/com.ictrek.v-knock/api/knock/sessions/{id}/approve-ssh` request bodies
and successful responses are unchanged. HTTP 503 with
`{"error":"support_host_not_ready"}` means the host check failed and the action
was never sent to the control server. Check the host agent and local setup before retrying. VOS app storage keeps `/state/device-uuid`. The app creates a version-4 UUID on
first install or an upgrade with a missing UUID. An existing UUID is reused.
The VOS page displays the local UUID. The authenticated application endpoint `GET /app/com.ictrek.v-knock/api/knock/device` returns HTTP 200 with `{"uuid":"..."}`. When the configured host preflight socket does not exist on the app filesystem, the same response includes `"host_setup_required":true`. Otherwise the field is omitted. This check only reads the socket path and does not run host preflight or change account settings. The host service reports it with the enrolled device token so the server can
display it alongside the device’s existing nicknames and support history.
When the VOS page loads a pending developer offer, it posts to `/app/com.ictrek.v-knock/api/knock/sessions/{id}/received` with an empty body. This records receipt without approving the offer. A failed identity report returns HTTP 503 and
`{"error":"support_device_identity_unavailable"}` before start or approval.

The deployment installer runs from its release file once and stores the
enrollment in the host's root-only system configuration. It enables
`vos-knock-host.service`, which waits for VOS and restores the device watcher
and dedicated SSH listener after the VOS host boots. The customer uses the
normal VOS app workflow after startup.

Set `KNOCK_SSH_TARGET` to a dedicated loopback IP and port of a key-only SSH
listener. Prefer port 22 when the dedicated listener can bind that port.
Set `KNOCK_SSH_USER` to an existing, authorized non-root Linux account on the device.
That user is the one shown in the developer’s SSH command. Verify it with
`getent passwd "$KNOCK_SSH_USER"` before enabling the watcher. Permit only that account on this listener, disable
password and keyboard-interactive authentication, and point that listener
at the separate `KNOCK_SSH_KEY_FILE` absolute path named
`knock_authorized_keys`. The parent directory belongs to that account or
an appropriate system service user. The watcher needs write access there and must use the SSH listener’s local timezone.
Never point the watcher at the system's existing authorized-keys file.
Set `KNOCK_WEB_TARGET` if the VOS gateway is on a different local IP. Port 1180 is required and the default is `127.0.0.1:1180`.
No PGV dependency is required.

For an optional custom relay, configure a writable, private
`KNOCK_RELAY_OVERRIDE_FILE` absolute path ending in .json. Use
`frpc knock relay status` to get only `{"mode":"default"}` or
`{"mode":"custom"}`. `frpc knock relay set` reads `host`, `port` and
`token` from a JSON object on stdin, writes the private config atomically
and emits no stored values. `frpc knock relay reset` restores the managed
default. The custom relay must implement the Knock dynamic port allocation
protocol used by this client. The VOS page shows the same write-only controls under **Advanced settings**.

The [API reference](https://github.com/huluxiaohuowa/knock/blob/main/KNOCK.md)
covers routes, enums, constraints and terminal behavior. The VOS admin page is served by `frpc knock app`. It uses the same-origin VOS
OAuth2 bridge and verifies the application-specific bearer token and the
current system or platform administrator role. The app page stores no relay
credentials in the browser. Run the host-side watcher against the same
private state directory used by the web service.
The operator installs the host-side key-only SSH listener and watcher and
registers the device token on the control server.

## 简体中文

客户选择时长并发起后，将本机 UUID 和六位配对码告知开发者。开发者在 Knock 验证配对码并提交公钥接单后开始计时。开发者也可对曾协助过的设备发起并填写时长，客户直接批准或拒绝，设备写入公钥后开始计时。SSH 用开发者自持私钥配合限时公钥登录。协助同时提供
1180 的 VOS 页面。设备端仍然使用原有的 VOS 登录。协助结束或到期时，
设备停止临时转发并撤销公钥。

未运行宿主安装脚本的设备同样可用：应用容器自行维持中继隧道，并确认宿主机
接受的内置账号后随会话上报，服务端只校验账号名不是 root，不做逐台审批。

默认中继由部署方通过受保护的配置文件预置。更换默认服务器时更新受管地址
或预置配置即可。高级设置的 CLI 只报告默认或自定义状态，保存与重置接口均
不回显已有内容。运行环境和命令见上文。此组件无需 PGV。


### Local VOS history

The device keeps up to 200 terminal sessions in the normal VOS app data
volume. A normal upgrade keeps this volume. The device archives completed
sessions that it actually received and can still show them when the
coordination service is unavailable. Records contain no public keys, relay
endpoints, tokens, or passwords.

VOS administrators call `GET /app/com.ictrek.v-knock/api/knock/history` with
the same app OAuth Bearer token used for the session API. There are no
query args or request body. A successful response is HTTP 200 with an
array, newest first. Each entry has `id`, `pairing_code` (string),
`state` (`ended`, `denied`, or `expired`), `duration_minutes` (integer),
`created_at` (RFC 3339), and, if supplied, `developer_id` and `initiator`
(`customer` or `developer`). An empty archive returns `[]`. HTTP 403
`vos_admin_required` means the caller needs a VOS admin app token. HTTP 503
`history_unavailable` means the local archive cannot be read.
