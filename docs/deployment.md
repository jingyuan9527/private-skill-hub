# Single-host deployment

The supported production shape is one application container on a Linux host, a named data volume, and an existing HTTPS reverse proxy. The container has no published host port.

## Prepare configuration

1. Create a password file outside the repository, for example `/etc/skill-hub/access-password`, readable only by the operator and root. Put the single admin password in it followed by a newline.
2. Copy `.env.example` to an operator-managed file and replace each example value.
3. Set `SKILLS_IMAGE` to a published release tag or an immutable `@sha256:...` digest. Do not use a floating `latest` tag in production.
4. Set `SKILLS_PUBLIC_BASE_URL` to the public HTTPS origin.
5. Set `SKILLS_TRUSTED_PROXIES` to the reverse proxy's IP address or CIDR as seen by the container. Do not trust an entire shared network unless every peer in it is controlled.
6. Set `SKILLS_ACCESS_PASSWORD_HOST_FILE` to the host password-file path. Compose mounts it at `/run/secrets/skills_access_password`; the container never stores this value in its database or image.

## Run and attach the proxy

Run `docker compose --env-file <operator-env-file> up -d`. The application listens on internal port 8080 and stores SQLite plus files in the `skill-data` named volume.

Configure the reverse proxy to reach the Compose service on the same host. It must terminate TLS, preserve the external host, and set `X-Forwarded-Proto: https`. The app rejects direct production requests that did not arrive through a trusted proxy. `/healthz` is the container health endpoint; its own loopback probe is allowed for container health, while `/version` returns the build version through the proxy.

Use `docker compose ps` and `docker inspect --format '{{json .State.Health}}' <container>` to inspect health. The image runs as UID/GID 65532 with a read-only root filesystem and no Linux capabilities.

## Upgrade and rollback

Change `SKILLS_IMAGE` to a new release tag or digest and run `docker compose up -d`; the named volume stays mounted. Before changing a persistent schema, the application creates a private, verified snapshot of the SQLite database and the complete `files` tree under `internal-snapshots/pre-migration-<from>-to-<to>-<id>/` in the data volume. The snapshot is written and checksummed before migration, and the application does not start listening if the snapshot or migration fails. A successful migration removes nothing; the internal snapshots remain available for diagnosis and are not a substitute for an operator's downloaded external backup.

Do not point an older image at a volume whose database schema is newer than that image supports; startup must fail instead of guessing. To roll back to an older image, restore a paired backup taken by that older version into the data volume through the application's restore flow before starting the older image. The restore flow validates the backup before replacing the live contents, and successful restore keeps the deployment password, repository settings, and login behavior independent of the backup.

## CI and registry

`.github/workflows/ci.yml` tests every pull request and main-branch push, builds a non-root/read-only image for smoke verification, and publishes `linux/amd64` and `linux/arm64` tags only on `v*` tags. Published tags include the release tag and `sha-<full commit>`, plus a retained digest and build attestation. The public GHCR package needs no registry credential to pull.
