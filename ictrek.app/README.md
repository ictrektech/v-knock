# v-knock VOS package

## Store publication via Console

After the GitHub release, the separate `appstore` job uses V-Scheduler's pinned publisher. Restrict the `vos-appstore` environment to the trusted release branch and this app's trigger tags. Set the direct asset manager origin `VOS_APPSTORE_URL` (scheme, host and port only) and the Console login `VOS_CONSOLE_USERNAME` and `VOS_CONSOLE_PASSWORD` in that environment.

The job verifies the GitHub digest and manifest ID `com.ictrek.v-knock`, publishes to `apps-prod` on `stable` via OIDC, then checks the version and downloaded bytes. If publication fails, check the store before retrying only the failed job. Existing versions are never overwritten.
