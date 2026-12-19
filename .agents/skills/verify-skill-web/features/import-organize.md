# Import and organize a package

Import and organize lets the administrator scan a ZIP or configured directory before saving, choose a candidate, preserve package files, and then find the Skill using categories, tags, and keyword search.

## Sub-features

- `import-scan` scans a ZIP via `POST /api/app/import/scan` and returns candidate roots and file lists without writing a Skill.
- `import-confirm` confirms `scanId`/`candidate` with `mode=new` or an explicit `mode=version` duplicate choice.
- `organize-filter` creates/stops categories and tags and applies category/tag filters.
- `search-match` searches name, summary, tags, `SKILL.md`, and attachment filenames.

## How to get to it (user POV)

- Choose `导入 Skill` in the React console, select `ZIP 包` or `本地目录`, choose a file/directory, and choose `扫描候选`.
- Select a candidate, fill the confirmation form, and choose `确认导入`; for a duplicate choose `新增为独立 Skill` or append to an existing result.
- Choose `分类与标签` in the sidebar to manage categories/tags, and use `搜索 Skill` plus the category/tag selects on the overview.

## Driving it with verify-skill-web

Preconditions:

- The instance is started and doctored by `run-verification.ps1`.
- For ZIP proof, create a disposable ZIP containing `demo/SKILL.md` and at least one nested attachment; for directory proof set `SKILLS_IMPORT_ROOT` to a disposable root before launch.
- The logged-in session has a CSRF token from the real login response or `/app` meta tag.

- **Scan only.** In the browser choose `导入 Skill`, select `ZIP 包`, upload the disposable ZIP, and choose `扫描候选`. The candidate list shows `demo` and its filename count; `/api/app/skills` remains unchanged. Use `drive-feature.ps1 -Feature import-organize` as the reference browser proof for the same path.
- **Confirm selection.** Choose the candidate and `确认导入`. The detail view shows the imported Skill and its version; a reload from `/app` still shows it. For a same-name second scan, choose the explicit new/version control and verify the chosen version outcome.
- **Filter/search.** Create a tag/category in `分类与标签`, attach it on the detail `归属` panel, then return to `/app` and use `搜索 Skill`, `筛选主分类`, and `筛选标签`. The generated proof records the filtered `/api/app/skills?q=...&category=...&tag=...` response and the visible card.
- **Proof.** Preserve `artifacts/verify-skill-web/import-organize/browser.json` and `browser.png`; include the scanned candidate, selected mode, resulting Skill id, and read-back query in the proof JSON.

## Gotchas

- The scan route returns candidate `files` as filename strings; the UI renders `c.files.length`. An older numeric response breaks the real UI even if the API status is `200`; verify the React candidate list, not only JSON.
- The scan result is in-memory and keyed by `scanId`; a restart invalidates it. Rescan instead of reusing an old id.
- ZIP safety rejects symlinks, traversal, duplicates, and configured size/file limits. A rejected package must leave no Skill visible.
- A same-name import never auto-merges; the second confirmation must explicitly choose new vs append-version.
- Directory import is only available when `SKILLS_IMPORT_ROOT` is configured; no arbitrary host path is accepted.

### Maintenance note

This map is maintained by the project tests and changes in the import API/UI. Update selectors and the source precondition when the import panel changes.
