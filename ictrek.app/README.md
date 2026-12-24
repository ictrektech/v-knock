# v-knock VOS package

## Immediate VOS publication

The release administrator configures `VOS_DISPATCH_TOKEN` in the restricted `vos-appstore` environment. Store credentials stay exclusively in `ictrektech/vos-publisher`.

The release workflow submits the release digest to the central publisher and waits for the stable download to match the packaged bytes. Check the appstore job for the delivery link. If it fails, retry the failed job for the same release. Developers need no local dispatch credentials or central repository access.
