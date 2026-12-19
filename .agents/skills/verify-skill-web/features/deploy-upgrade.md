# Deploy and upgrade safely

Deploy and upgrade lets an operator run one production image with a persistent data volume and existing HTTPS reverse proxy, and safely upgrade a persistent repository across schema versions with a verified pre-migration snapshot and paired rollback.

## Sub-features

- `deploy-healthz` exposes readiness from the persistent repository and a container-native health probe.
- `deploy-version` exposes the immutable build version through trusted proxy access.
- `upgrade-snapshot` writes a verified database+files snapshot before applying a new schema.
- `upgrade-fail-closed` refuses to listen if snapshot or migration fails.
- `upgrade-rollback` rejects an old binary on newer data and restores an old paired backup to return the old image to service.

## How to get to it (user POV)

- Run `docker compose --env-file <operator-file> up -d` using the public GHCR image tag/digest; configure the existing HTTPS reverse proxy to reach the internal service port.
- Watch `docker compose ps`, `docker inspect` health, and the proxy's `/healthz`/`/version` endpoints.
- For an upgrade, change `SKILLS_IMAGE` to the new tag/digest, start it against the same named data volume, inspect `internal-snapshots/pre-migration-*`, then verify restored content.
- For rollback, restore the paired old backup through the old version's `/backup` flow before starting the old image.

## Driving it with verify-skill-web

Preconditions:

- Docker daemon and the published GHCR image (or a locally built equivalent image) are available. Docker is unavailable in a pure host-only test environment; report that limitation instead of simulating a container result.
- A disposable named volume or bind directory exists and is writable only by the verification run.
- The production config supplies an HTTPS public base URL and exact trusted proxy CIDR; never expose the app directly on a public port.

- **Smoke.** Start the production image with a disposable volume. `GET /healthz` is `200 {"status":"ok"}`; `/app` and `/version` are reachable only from the trusted proxy path; a direct untrusted request is rejected. The container runs as UID/GID `65532` with a read-only root filesystem and its internal health probe exits `0`.
- **Successful upgrade.** Start the previous release image and create a Skill through the real login/React path. Switch to the new image with the same volume. The app serves only after migration; `internal-snapshots/pre-migration-<from>-to-<to>-*/manifest.json` exists and its database/file sizes/digests match the snapshot; the Skill and its history are still readable.
- **Fail safe.** Copy the old data to a second disposable volume, force an incomplete/invalid migration fixture, start the new image, and confirm the process exits without listening; the original schema/data remains intact and the failure is recorded.
- **Paired rollback.** Confirm the old image refuses the upgraded volume with a `database schema is newer` diagnostic. Restore the old image's exported backup into a clean volume through the real restore flow, then start the old image and confirm the pre-upgrade Skill is readable. Do not point the old image at the upgraded volume directly.
- **Evidence.** Record commands, image digests/tags, container user/read-only inspection, health/version responses, snapshot manifest hash/list, failure exit code/no-listen observation, and rollback responses under `artifacts/verify-skill-web/deploy-upgrade/`.

## Gotchas

- The GitHub Actions `verify` job runs Go integration tests; the `image` job builds a real image and runs the adjacent-version upgrade script. A local host without Docker can validate code/tests but not claim container proof.
- Production mode rejects requests unless the peer is a configured trusted proxy and `X-Forwarded-Proto: https` is present. Loopback `/healthz` is allowed only for the container's own probe.
- The migration snapshot contains the whole files tree and database; do not delete it as a normal backup or skip its checksum validation.
- An old image must fail closed on newer schema data; rollback is an old-backup restore, never a direct old-container restart on the upgraded volume.
- GHCR publishing is tag-triggered (`v*`); a plain main push verifies/builds but does not publish the release image.

### Maintenance note

This map is maintained by the Go upgrade/image tests, CI workflow, Compose/Docker configuration, and deployment documentation. Update it when container contracts or migration schema versions change.
