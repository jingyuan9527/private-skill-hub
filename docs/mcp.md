# MCP maintenance channel

Skill Vault can be maintained by external Agents through an embedded
[Model Context Protocol](https://modelcontextprotocol.io/) endpoint. The
channel is separate from the browser admin session: it uses its own named
Bearer keys, has no management/security powers, and retains no MCP session
state on the server.

## Endpoint and authentication

- Endpoint: `https://<your-public-origin>/mcp`
- Transport: **Streamable HTTP**, stateless, POST-only, JSON-RPC 2.0.
  `GET /mcp` returns `405 Method Not Allowed`; there is no SSE stream and no
  `Mcp-Session-Id`.
- Production deployments accept `/mcp` only when the request reaches the
  service through a trusted reverse proxy with `X-Forwarded-Proto: https`.
  A direct or plain-HTTP request receives `403`.
- Authorization: `Authorization: Bearer mcp_<secret>` on **every** request.
  Browser cookies, admin sessions and CSRF tokens are never accepted as MCP
  authentication.
- Missing, malformed, unknown and revoked keys all receive the same
  `401 Unauthorized` response.
- Request body limit: derived from the configured import limits so the JSON
  envelope can carry any attachment the Skill validation accepts:
  `1.5 × max(SKILLS_IMPORT_MAX_FILE_BYTES, SKILLS_IMPORT_MAX_TOTAL_BYTES) + 2 MiB`,
  with a 4 MiB minimum. With the defaults (10 MiB per file, 50 MiB total) the
  MCP body cap is 77 MiB. Requests above the cap receive `413 Payload Too Large`;
  attachments that fit the body but exceed the per-file/total/count limits return
  an MCP tool error (`isError: true`) without changing the Skill.

If the instance runs with `SKILLS_LOCAL_HTTP=1` (local acceptance only),
plain `http://127.0.0.1:<port>/mcp` is allowed.

## Managing keys

Open **MCP 接入** in the admin console (`/app/mcp`) or call the authenticated
admin API:

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/api/app/mcp/keys` | List key metadata: `id`, `name`, `createdAt`, `lastUsedAt`, `revokedAt` |
| `POST` | `/api/app/mcp/keys` | Create a named key (`{"name": "Codex desktop"}`) |
| `POST` | `/api/app/mcp/keys/{id}/revoke` | Revoke a key immediately and permanently |

The `POST /api/app/mcp/keys` response is the only time the plaintext secret is
returned (`"key": "mcp_…"`). The database stores only its SHA-256 hash, never
the plaintext. Keys are not written to logs, backups or exports, and backup
restore does not touch them. Revoked keys stay revoked across restarts.
The management API uses the admin session and requires `X-CSRF-Token`, exactly
like the rest of `/api/app/*`.

## Protocol

JSON-RPC 2.0 requests are sent with `Content-Type: application/json`.

| Method | Behavior |
| --- | --- |
| `initialize` | Negotiates `2025-06-18` or `2025-03-26` and returns `serverInfo` + the `tools` capability only |
| `notifications/initialized` | JSON-RPC notification; returns `202 Accepted` with no body |
| `ping` | Returns `{}` |
| `tools/list` | Returns every maintenance tool with its JSON Schema |
| `tools/call` | Runs `{name, arguments}` and returns the result |

Errors are layered:

- HTTP `401` / `403`: authentication or transport boundary failure.
- JSON-RPC `-32700` parse error, `-32600` invalid request, `-32601` unknown
  method, `-32602` invalid or unknown tool/params.
- A valid tool call that fails for a business reason (conflict, not found,
  validation, disabled category/tag, unsafe attachment path) returns a normal
  MCP tool result with `isError: true` and `structuredContent.error.message`.

Successful tool results include both a human-readable `content[0].text`
mirror and machine-readable `structuredContent`. No resources, prompts,
sampling or logging capabilities are advertised.

## Tools

### Discovery and reading

| Tool | Arguments | Returns |
| --- | --- | --- |
| `list_skills` | optional `query`, `category`, `tag`, `archived` | `skills[]` with id, name, summary, category, version, revision, tags, archive state |
| `get_skill` | `id` | Full Skill: metadata, current `markdown`, tags, source info and complete `files[]` inventory |
| `list_skill_versions` | `id` | `versions[]`, newest first, with source and restore provenance |
| `get_skill_version` | `id`, `version` | Immutable version metadata, `markdown` and complete `files[]` |
| `compare_skill_versions` | `id`, `from`, `to` | Readable line `diff` between two versions |

### Creation and maintenance

| Tool | Arguments | Behavior |
| --- | --- | --- |
| `create_skill` | `name`, `summary`, `category`, `markdown`; optional `attachments[]`, `tags[]` | Creates v1 atomically with the full file set and tags |
| `update_skill` | `id`, `expectedVersion`, `expectedRevision`; optional `name`, `summary`, `category`, `markdown`, `attachments[]`, `tags[]` | Metadata-only changes bump revision only; markdown/attachment changes create an immutable new version |
| `restore_skill_version` | `id`, `sourceVersion`, `expectedVersion`, `expectedRevision` | Restores the complete immutable file set of an older version as a new version |

`expectedVersion` is the latest version number and `expectedRevision` the
Skill revision returned by a prior read. If either is stale the call fails
with a conflict tool error and changes nothing. This is the Agent-side
equivalent of the browser's optimistic concurrency check.

`update_skill` checks `expectedVersion` and `expectedRevision` in the same
transaction as the write. Even a request that would only delete tags or
attachments, or rewrite markdown/metadata, is rejected on stale input, so a
slower Agent cannot clobber a concurrent edit or resurrect deleted content.

### Organization and state

| Tool | Arguments |
| --- | --- |
| `list_categories` | optional `includeInactive` |
| `create_category` | `name` |
| `stop_category` | `name` (cannot disable a category used by an active Skill) |
| `move_skill_category` | `id`, `category`, `expectedRevision` (a fresh revision is required; stale input returns a conflict) |
| `list_tags` | optional `includeInactive` |
| `create_tag` | `name` |
| `stop_tag` | `name` (cannot disable a tag used by an active Skill) |
| `assign_skill_tags` | `id`, `tags[]` (complete replacement set), `expectedRevision` (a fresh revision is required; stale input returns a conflict) |
| `archive_skill` | `id`, `expectedRevision` (archive revokes share links) |
| `unarchive_skill` | `id`, `expectedRevision` |

Every write that targets an existing Skill (`update_skill`,
`restore_skill_version`, `move_skill_category`, `assign_skill_tags`,
`archive_skill`, `unarchive_skill`) requires `expectedRevision` from a prior
read and increments the revision exactly once on success. A stale revision
never mutates the Skill.

### Attachments

Every read returns a `files[]` inventory entry for each file in the version:
`path`, byte `size`, SHA-256, Unix `mode`, plus `text` for UTF-8 text-like
files (`.md`, `.txt`, `.json`, `.yaml`, `.yml`) or `dataBase64` for other
files. `SKILL.md` is returned as both `markdown` and a `files[]` entry.

Writes use the same list shape, each item being:

```json
{"path": "references/guide.md", "text": "Guide contents", "mode": 420}
```

or `{"path": "assets/logo.png", "dataBase64": "iVBORw0…"}`.

- `attachments` omitted on `update_skill` leaves existing attachments alone.
- `attachments: []` removes all non-`SKILL.md` files.
- A non-empty list is the **complete** attachment set for the new version.
- `SKILL.md` must be supplied through `markdown`, not as an attachment.
- Paths are relative, use `/`, and are rejected if absolute, containing `..`,
  backslashes, NUL, duplicates or trailing `/`.
- `mode` defaults to `0644`; the maximum is `0777`.
- Attachments must be non-empty, and the file count / per-file / total byte
  limits match `SKILLS_IMPORT_MAX_FILES`, `SKILLS_IMPORT_MAX_FILE_BYTES` and
  `SKILLS_IMPORT_MAX_TOTAL_BYTES`.
- A failed write rolls back atomically: existing current version, revision and
  attachments do not change.

## Deliberately excluded

MCP keys are full **Skill maintenance** credentials for this single-admin
project, but they cannot:

- permanently delete Skills;
- change the admin password, repository/deployment settings or sessions;
- create, list or revoke MCP keys;
- export/restore backups or perform upgrades and rollbacks;
- access or manage share links or raw server files.

Use the admin console for those operations. Revoke any key that may have
leaked from **MCP 接入**; revocation takes effect immediately.

## Client example

```json
{
  "mcpServers": {
    "skill-vault": {
      "type": "http",
      "url": "https://skills.example.com/mcp",
      "headers": {
        "Authorization": "Bearer mcp_REPLACE_WITH_YOUR_KEY"
      }
    }
  }
}
```

Most Streamable-HTTP MCP clients send this automatically. A raw request can be
tested with:

```sh
curl -sS https://skills.example.com/mcp \
  -H 'Authorization: Bearer mcp_REPLACE_WITH_YOUR_KEY' \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'
```

Agent-side setup: call `initialize`, send the
`notifications/initialized` notification, call `tools/list`, then use
`tools/call` with `create_skill`/`update_skill` together with
`expectedVersion`/`expectedRevision` from a fresh `get_skill`.
