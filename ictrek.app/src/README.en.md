# V-Knock Remote Support

The page updates immediately when you switch the VOS display language between Chinese and English.

Open **Remote Support** from the VOS app drawer. A VOS administrator can
choose a work duration and request support, then share the local device UUID and six-digit code with the developer. For an incoming offer, check the developer and requested duration, then approve or decline directly.
Several developers can work concurrently. Ending a session or reaching its
deadline removes that session’s key and closes its two relay bindings.
Incoming offers and open sessions have separate queues. Choose a 15, 30 or 60 minute preset or enter a custom duration. Finished sessions appear under **Support history on this device**.

Operations provisions the default relay. Advanced settings only shows the
active mode and accepts a new configuration or restores the default.
Open **API and help** in the app for its device API. The app requires no PGV.

Finished sessions are saved on this device and retained across ordinary VOS upgrades.

If the control hostname cannot be resolved, the deployment administrator can provide an approved `control_ip` in the host enrollment JSON. The app still verifies the HTTPS certificate against the hostname.

### About and upgrades

Open **About** in the app header to see version `__APP_VERSION__` and the running image. The app serves this metadata as JSON at `GET about.json` relative to its VOS app page. The response has string fields `version` and `image`; it includes build metadata only and does not require an app bearer token.

### App-only installation

Installing V-Knock alone runs only the application container for the selected architecture. Without a separately installed host agent, the app uses host account mode (`host_account`). A working external agent takes precedence (`host_agent`). The app does not mount the host root, create host accounts or install system services. Upgrading does not remove previously installed host services. The device API and approval flow are unchanged.

## Offline startup and storage

Offline startup requires cached images for the selected platform and the original writable storage. The app recreates its temporary runtime directory. Keep the hidden .vos-volume-id file with the data. If the log shows VOS storage not ready, restore the original mount and marker before enabling the app again. Online features still require connectivity. APIs, ports and authentication are unchanged. Remote support requires a reachable control service. If the first start left only an empty .vos-volume-id in the data directory and no separate verification file, the app recovers on the next start. If other data accompanies an empty marker or the files disagree, check the original volume and keep both files intact.
