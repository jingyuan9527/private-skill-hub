# Publish a fixed read-only share

Publish a fixed read-only share lets the administrator create a capability URL for one exact version, then lets a human or Agent read its install page/manifest and fetch the matching ZIP without a main-site session.

## Sub-features

- `share-create` creates a mandatory-expiry link fixed to a selected version and returns the raw capability URL once.
- `share-page` renders the install HTML from the immutable snapshot.
- `share-manifest` returns JSON for `Accept: application/json`, including file digests and an absolute ZIP URL.
- `share-download` returns a ZIP whose bytes and digest match the manifest.
- `share-revoke` and archive/delete deny HTML, JSON, and ZIP access; an old link never revives after unarchive.

## How to get to it (user POV)

- In a Skill detail choose the `分享` tab, select a version and expiry (`1 天`, `7 天`, `30 天`, `90 天`), then choose `创建分享`.
- Open the returned `/s/<token>` URL in a browser or request it with `Accept: application/json`; use its ZIP link to download.
- Return to the `分享` tab and choose `撤销` to stop access immediately.

## Driving it with verify-skill-web

Preconditions:

- The instance is healthy and the verification Skill exists at a known id/version.
- Use the real login session for share management; the `/s/<token>` recipient must use a separate unauthenticated HTTP client.
- The public base URL is the recorded loopback URL for local verification.

- **Create.** Open the Skill detail `分享` tab, choose a fixed version and `7 天`, then choose `创建分享`. The response/UI shows `/s/<token>` once; only the hash is stored. Capture the token only in the run's evidence, never in committed files.
- **Human read.** Request the returned URL without cookies. The install page shows the Skill name/summary, exact version, file list, and ZIP link; no other Skill appears.
- **Agent read.** Request the same URL with `Accept: application/json` and separately with `Accept: text/html;q=1, application/json;q=0.8`. The former returns a JSON manifest with `schemaVersion`, fixed version, files/checksums, and an absolute ZIP URL carrying the same capability; the latter stays HTML.
- **Download proof.** Follow the manifest's ZIP URL without an admin session. Compute SHA-256 of the received bytes and compare it with `package.sha256`; inspect ZIP members to confirm the fixed version, not the latest version.
- **Revoke/archive proof.** Choose `撤销` (or archive the Skill), then repeat HTML/JSON/ZIP requests: all must be denied. If the Skill is archived, unarchive it and verify the old token remains denied.
- **Evidence.** Save redacted response status/headers/body excerpts plus digest comparison under `artifacts/verify-skill-web/share-version/`; include the feature id and whether each request used a browser session or an unauthenticated client.

## Gotchas

- A share is fixed at creation time. Creating a new version must not change the old link's content or ZIP.
- Expiry is server-enforced; the UI default is 7 days and maximum is 90 days. Do not treat a client-side date display as enforcement.
- `Accept` quality values decide HTML vs JSON; test the same URL with both headers. Browsers and wildcard clients default to HTML.
- The raw token is a bearer capability: don't put it in committed proof files or server logs. Store only a redacted URL and digests unless the run is explicitly reviewing the one-time creation response.
- The HTML/JSON/ZIP routes intentionally bypass the admin cookie; don't "fix" a 200 unauthenticated share request by requiring login.
- Revoking, archiving, or deleting must affect all three representations at once. Unarchive must not resurrect a revoked capability.

### Maintenance note

This map is maintained by the project tests and the share API/UI contract. Update the route/selector recipes if share management changes.
