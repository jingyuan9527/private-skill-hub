---
name: verify-skill-web
description: Verify the private Skill Hub through its real built Go application and embedded React UI. Use when changing login, Skill CRUD/versioning, import, sharing, backup, deployment, or when a user-facing proof is needed.
---

# Verify the private Skill Hub

Prefer the real application over unit-only checks. The primary surface is the browser console at `/app` (React + Vite assets embedded in the Go binary); the server-rendered `/login`, share install pages, ZIP downloads, and JSON APIs are secondary surfaces used by the same app. Every verification run uses a disposable data directory, a free loopback port, and a process or container owned by that run. Never drive a shared instance, a mock UI, or a test-only setter.

## Launch

From the repository root, build and start a fresh instance with the project-local helper. It uses a temporary data directory, a random free loopback port, the static embedded frontend, and a test password supplied only to the child process.

```powershell
pwsh -NoProfile -File .agents/skills/verify-skill-web/scripts/run-verification.ps1 serve
```

The helper prints JSON and writes the same state to `artifacts/verify-skill-web/current-run.json`. A successful launch means:

- `GET /healthz` returns `200` with `{"status":"ok"}`;
- `/login` contains the access-password form;
- `/app` redirects to `/login` before authentication;
- the process PID, port, data directory, executable, and log path are recorded by this run.

The server is built from `cmd/skill-web` using Go 1.24+; no frontend build is needed for the current checked-in embedded bundle, but contributors changing `frontend/` must first run `cd frontend; npm ci; npm run build` and commit the regenerated `internal/web/appdist` assets (Docker/CI does this too). The app starts in local HTTP mode only for this isolated loopback verification; production requires an HTTPS public base URL and trusted proxy configuration.

Stop the instance and delete only its scratch data, while keeping evidence:

```powershell
pwsh -NoProfile -File .agents/skills/verify-skill-web/scripts/run-verification.ps1 stop
```

The helper refuses to kill an unrelated process name; it records the exact PID and starts that process itself. If launch fails before a state file exists, rerun from a clean process and inspect `artifacts/verify-skill-web/verification.log`.

## Doctor

Run this read-only check before driving any feature:

```powershell
pwsh -NoProfile -File .agents/skills/verify-skill-web/scripts/run-verification.ps1 doctor
```

It verifies the recorded process is still alive, the recorded URL/health endpoint answers, the recorded port is listening for that process, the version/build is readable, and the recorded data directory belongs to this run. Exit code `0` means the instance is worth driving. It does not authenticate or mutate anything; a doctor failure is reported with the exact failed check rather than bypassed.

## Drive

Use the real browser console for UI proofs. `drive-feature.ps1` launches an isolated headless Chrome profile against the recorded URL, logs in through the real `/login` form, and drives React controls through stable roles/names/placeholders. It records browser actions and results.

```powershell
pwsh -NoProfile -File .agents/skills/verify-skill-web/scripts/drive-feature.ps1 -Feature create-skill
```

The first mapped proof is `create-skill`: log in, choose `新建 Skill`, fill `名称`, `简介`, choose `主分类`, fill `SKILL.md`, click `保存 Skill`, then verify the React detail view shows the created name, summary, category, and `v1`; reopen it from `/app` and confirm persistence in the server-backed list. For HTTP-only checks, use the same authenticated session/CSRF flow against public endpoints such as `/api/app/*`; never replace a UI journey with a direct DB write.

Stable React handles currently in the console:

- Login page: password textbox (name `password`), button text `登录`.
- React overview: `/app`, `新建 Skill`, `导入 Skill`, `搜索 Skill` (aria-label), `筛选主分类`, `筛选标签`, `管理分类`.
- Create form: labels `名称`, `简介`, `主分类`, `SKILL.md`; button `保存 Skill`.
- Skill detail: tab buttons `概览`, `版本历史`, `附件`, `分享`; actions `编辑`, `归档`, `下载规范 ZIP`.
- Version history: rows with `vN`, `恢复此版本`, `版本比较`, two version selects, `比较`.
- Import: source buttons `ZIP 包`, `公开 GitHub`, `本地目录`; `扫描候选`; candidate rows; `确认导入`.
- Backup: `/app/backup`, `备份密码（可选）`, `下载完整备份`, `备份 ZIP`, `我已了解这会替换当前资料库`, `整库恢复`.

The verification HTTP contract for a fresh instance is available at `GET /healthz`, `GET /version`, `GET /login`, `POST /login`, and the authenticated `/api/app/*` JSON routes. For share-link proofs use `GET /s/{token}` (HTML by default; `Accept: application/json` returns the manifest) and `GET /s/{token}/download`; those routes intentionally require no admin session.

## Evidence

Every proof writes under `artifacts/verify-skill-web/` and must include the feature ID, mapped feature file, endpoint or action, and resulting state. `drive-feature.ps1` writes `create-skill/browser.json`, a screenshot `create-skill/detail.png`, an accessibility snapshot `create-skill/detail.aria.txt`, and `create-skill/http-evidence.json` containing the real HTTP responses. A valid proof captures both the action (request/click) and the resumed state (reloaded detail/list), not only a toast. For operations with side effects, verify the side effect through a second read or visible state (for example: list after reload, ZIP member contents, share denial after revoke, backup manifest and restore result). Preserve evidence through cleanup; cleanup removes only the run's process, disposable data directory, and browser profile.

## Cleanup

Always run `run-verification.ps1 stop` after a failed or successful drive. The helper removes the recorded disposable data directory and process state but never removes `artifacts/verify-skill-web/`. Confirm the proof files still exist afterward. A leftover process or unknown state file is a failed cleanup; inspect `current-run.json` and report the exact PID rather than killing by process name.

## Helpers

- `scripts/run-verification.ps1 serve` — build/start an isolated instance and write run state.
- `scripts/run-verification.ps1 doctor` — read-only liveness/version/readiness checks.
- `scripts/run-verification.ps1 stop` — stop the recorded process and remove scratch state only.
- `scripts/drive-feature.ps1 -Feature create-skill` — real Chrome/CDP UI drive plus evidence.
- `features/README.md` and feature files — maintained user-perspective map; add or update a feature recipe when the UI or API changes.
