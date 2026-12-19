# Back up and restore the repository

Back up and restore lets the administrator download an independently held, versioned backup of all user content and optionally restore it as a whole-repository replacement with validation before any live data changes.

## Sub-features

- `backup-export` creates a consistent manifest + payload archive containing Skills, versions, files, categories, tags, sources, archive state, and modes.
- `backup-exclude` omits access passwords, sessions, deployment config, and share links.
- `backup-encrypt` optionally protects with an independent backup password; wrong password/tamper/truncation fails before replacement.
- `backup-restore` validates/stages the whole backup, then replaces user content while preserving login/deployment settings.
- `backup-share-clear` makes all current share links invalid after a successful restore.

## How to get to it (user POV)

- Choose `备份与恢复` in the React console, optionally enter a `备份密码（可选）`, then choose `下载完整备份`.
- To restore, choose a backup ZIP, enter its `备份密码（若有）` if encrypted, tick `我已了解这会替换当前资料库`, and choose `整库恢复`.
- The equivalent server-rendered management route is `/backup`; its export/restore forms share the same contract.

## Driving it with verify-skill-web

Preconditions:

- The verification instance has at least one Skill with two versions and an archived item; note the current counts and a share id if one exists.
- Use only the disposable verification data directory; restore is destructive to the current repository contents.
- Keep the exported backup in the run's evidence directory outside the server data directory.

- **Export.** Choose `下载完整备份`, leave the optional password blank for a plain archive. The download is a ZIP with `manifest.json` and `payload.json`; the manifest lists format/schema version, payload digest, and each file's path/size/SHA-256. Run a read-only check and record that password/session/share-link data are absent.
- **Encrypted failure.** Export again with a fresh independent password, then attempt restore with a wrong password or modify one payload byte. Both must fail before the live repository changes; compare before/after Skill digests or counts.
- **Restore.** Restore the valid export using the matching password if encrypted. The UI/HTTP returns success and the Skill/version/category/tag/source/archive content matches the backup. A Skill created after export must disappear; a current share link must be denied; login configuration and the current deployment origin remain usable.
- **Prove replacement, not merge.** Before restore create a post-export marker Skill, then restore. Verify the marker is absent through `/api/app/skills` and the archived item is still present/archived.
- **Evidence.** Keep the backup archive name/digest (not its secret password), manifest summary, before/after list response, failed-restore responses, and post-restore reload proof under `artifacts/verify-skill-web/backup-restore/`.

## Gotchas

- An encrypted backup's password is independent of the main login password. Losing it is unrecoverable; don't commit it to the repository.
- A backup is not a session/secret copy: restoring must not restore an old login session, share token, or deployment configuration.
- Proof must include a post-restore validation; a successful upload status alone can hide partial replacement or stale share access.
- Restore is whole-repository replacement, not merge. Existing data absent from the backup is intentionally removed.
- The internal migration snapshot is diagnostic rollback material, not a downloadable user backup.

### Maintenance note

This map is maintained by the project backup tests and backup UI/API. Update the recipe if the archive format version or restore fields change.
