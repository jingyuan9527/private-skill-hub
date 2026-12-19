# Create and read a Skill

Create and read a Skill lets the administrator open the embedded React console, author a first version with a required category, read its safe Markdown preview, and confirm the Skill survives a reload from the server-backed list.

## Sub-features

- `create-open` opens the authoring form from the React overview.
- `create-save` validates name, summary, primary category, and `SKILL.md`, then creates `v1`.
- `create-read` opens the detail view and safely renders headings, paragraphs, lists, and code blocks.
- `create-reload` proves the list/detail comes from persisted application state, not browser-only data.
- `create-download` proves the current version downloads as a canonical ZIP.

## How to get to it (user POV)

- Open `http://127.0.0.1:<port>/login`, enter the configured access password, and submit `登录`.
- Open `/app` (the embedded React management console), choose `新建 Skill`, fill `名称`, `简介`, `主分类`, and `SKILL.md`, then choose `保存 Skill`.
- Open `概览` on a Skill card, choose `版本历史` or `附件` to inspect persisted content, and use `下载规范 ZIP` for the download.

## Driving it with verify-skill-web

Preconditions:

- Run `pwsh -NoProfile -File .agents/skills/verify-skill-web/scripts/run-verification.ps1 serve` from the repository root.
- Run `pwsh -NoProfile -File .agents/skills/verify-skill-web/scripts/run-verification.ps1 doctor` and require exit code `0`.
- The disposable data directory has no Skills with the generated verification name.
- Headless Chrome is available at the recorded `CHROME_PATH` or the Windows default path.

- **Open console.** Use the real `/login` page and then navigate to `/app`. Run `pwsh -NoProfile -File .agents/skills/verify-skill-web/scripts/drive-feature.ps1 -Feature create-skill`. The browser log shows a successful login and the React overview heading `我的 Skill 库`.
- **Create Skill.** Choose `新建 Skill`, fill a unique `名称`, `简介` `Saved by the real-browser verification skill`, `主分类` `其他`, and `SKILL.md` `# Verify note` plus a paragraph, then choose `保存 Skill`. The browser lands on a detail view whose heading contains the unique name and whose text contains `v1` and the Markdown body.
- **Confirm persistence.** Reload `/app` and query the authenticated `/api/app/skills?q=<unique-name>` route through the browser context. The resulting list contains exactly the created Skill; `artifacts/verify-skill-web/create-skill/http-evidence.json` records the response.
- **Proof.** Run `drive-feature.ps1` produces `artifacts/verify-skill-web/create-skill/browser.json`, `detail.text.txt`, `detail.aria.txt`, `detail.png`, and `http-evidence.json`. The screenshot and text include the unique name, `v1`, and the Markdown content. Confirm the evidence files exist after cleanup.

## Gotchas

- `/login` is server-rendered; only `/app` is the React shell. Do not wait for React elements on `/login`.
- The password is generated per run in `current-run.json`; don't hard-code or echo it. Login throttling applies after repeated failures, so use the recorded value.
- React input needs native value setters plus `input`/`change` events; assigning `.value` alone is not enough. Use the shipped CDP driver rather than hand-editing the DOM.
- Do not assert the toast only. Reload or read `/api/app/skills` to prove persistence.
- The Markdown renderer is deliberately safe and does not render external images, raw HTML, or scripts. Test inert text, not an external fetch.

### Maintenance note

This map is maintained by the project tests and changes in `frontend/src/main.jsx` / the `/api/app/*` contract. Update the recipe when a stable label or route changes; keep evidence directories immutable per proof.
