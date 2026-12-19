# Skill Hub verification map

This directory is the maintained source for verifying the user-facing behavior of Private Skill Hub. Read this index before driving the app, then use the matching feature file as the recipe. The primary user surface is the embedded React console at `/app`; `/login`, share install pages, and ZIP downloads are server-rendered surfaces on the same real app.

## Baseline preconditions

- Read `.agents/skills/verify-skill-web/SKILL.md` and launch with `pwsh -NoProfile -File .agents/skills/verify-skill-web/scripts/run-verification.ps1 serve`.
- Never use the normal data directory or a running personal instance for verification. The helper creates a new `skill-web-verify-<id>` data directory and chooses an unused loopback port.
- Run `run-verification.ps1 doctor` before every drive. It must report the recorded PID owns the recorded port, `/healthz` is `200`, `/version` contains a build label, and `/login` has the password form.
- The verification password is generated per run and is available only in `artifacts/verify-skill-web/current-run.json`; never print it into shared logs.
- Start with no Skills. Default categories are persisted at first startup. A failed launch or doctor check must be reported with its command and exit code; do not weaken the journey.

## Driving conventions

- Start every recipe from the disposable baseline state unless the feature says otherwise.
- Prefer the React console's accessible labels and visible text over CSS position. The helper `drive-feature.ps1` uses the real Chrome/CDP browser path for the mapped proof.
- For HTTP read-back, use the authenticated session from the real login flow and public `/api/app/*` endpoints; do not write the SQLite file to manufacture a pass.
- Treat a toast alone as insufficient. Reopen or reload the Skill from the list and verify the resulting content, version, ZIP, share response, or backup payload.
- Don't drive the same instance from two browser profiles at once unless the recipe is explicitly proving optimistic conflict behavior.
- Record the feature ID, base URL, run ID, action/endpoint, observable state, and evidence paths with every proof.

## Proof and skip reporting

- UI proof requires a browser screenshot and a text/accessibility snapshot that names the feature's resulting state. The browser action and the resulting state belong in `browser.json`.
- HTTP/API proof includes request method/path, status, and a relevant response excerpt or digest. It is valid for server behavior but is not a substitute for the browser journey when the recipe names a UI entry point.
- If Chrome, Go, a configured import root, or a real public GitHub source is unavailable, report the unmet precondition and preserve the failure output. Never claim a skipped UI path was verified through an API call.
- Cleanup must stop only the recorded process and remove only the recorded scratch directory. Proof artifacts under `artifacts/verify-skill-web/` survive.

## Feature entry contract

Each feature file starts with an H1 title and one paragraph describing the user-visible behavior. It then uses exactly four H2 sections in this order:

1. `Sub-features` lists short IDs with one line for each behavior.
2. `How to get to it (user POV)` lists the real user entry points.
3. `Driving it with verify-skill-web` starts with `Preconditions:` and uses labeled bullets pairing each action with an exact command and observable result.
4. `Gotchas` lists traps that can waste or invalidate a run.

Keep implementation details out of this map. Name specific user paths, visible labels, required state, commands, and observable proof.

## Features

- [Create and read a Skill](./create-skill.md) covers the React overview, create form, persisted detail, Markdown preview, and versions/ZIP reads.
- [Import and organize a package](./import-organize.md) covers ZIP candidate scan, the UI selection/confirmation flow, and category/tag/search behavior.
- [Publish a fixed read-only share](./share-version.md) covers creating a fixed-version share, HTML install page, JSON manifest, ZIP download, expiry/revocation behavior.
- [Back up and restore the repository](./backup-restore.md) covers complete export, optional encryption, validation failures, and whole-repository replacement.
- [Deploy and upgrade safely](./deploy-upgrade.md) covers the production container, health/version endpoints, migration snapshot, failure no-listen, and paired rollback.
