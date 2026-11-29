# Satchel Registry API Contract (v1)

This document specifies the HTTP and JSON contract that `satchel search` expects
from a skill catalogue. Implement this contract to host a private, team, or
community catalogue that works with `satchel search --registry <url>`,
`SATCHEL_REGISTRY_URL`, or `[registry] url` in `config.toml`.

The default public catalogue
([`richardcase/satchel-registry`](https://github.com/richardcase/satchel-registry))
implements this contract at
`https://richardcase.github.io/satchel-registry/v1/index.json`.

---

## 1. Transport and HTTP Semantics

- **Method & URL:** `GET <registry-url>`. Only `https://` and `http://` URLs
  with a non-empty host are accepted by `satchel`.
- **Content type:** `application/json; charset=utf-8` (gzip / brotli transport
  compression is recommended; Go's HTTP client handles gzip transparently).
- **Maximum response size:** `16 MiB` uncompressed. Responses larger than
  `16 MiB` are rejected.
- **Caching & conditional requests (recommended):**
  - `satchel` caches the fetched catalogue locally under
    `<store root>/registry-cache/<url-hash>.json` for **24 hours** (TTL).
  - Each distinct catalogue URL gets its own cache file, so switching between
    the default registry and a custom `--registry` URL never collides.
  - When a cached entry expires and the previous response included an `ETag`
    header, `satchel` sends `If-None-Match: <etag>`.
  - A `304 Not Modified` response refreshes the local cache timestamp without
    re-downloading the body.
- **Offline / error fallback:** Any non-`200` (other than `304` with a cached
  body) or transport failure causes `satchel` to fall back to the last-known-good
  cached response for that URL, regardless of TTL. `satchel` returns an error
  only when both the network fetch and the cache are unavailable.

---

## 2. Versioning and Evolution

- The top-level JSON document carries an integer `schema_version` field. The
  current version is **`1`**.
- **Forward compatibility within v1:** Clients **must** ignore unknown JSON
  fields so new optional attributes can be added without breaking older
  versions of `satchel`.
- **Major version bumps:** Clients reject any document whose `schema_version`
  is greater than the highest version they understand (`> 1`) with an error
  instructing the user to upgrade `satchel`.
- **Legacy bare-array compatibility:** Pre-v1 static files formatted as a bare
  JSON array (`[ { "name": "...", "source": "...", "description": "..." } ]`)
  are still decoded by `satchel` for backward compatibility, but new catalogues
  **must** publish the v1 envelope object below.

---

## 3. Response Schema (`/v1/index.json`)

### Top-Level Envelope

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `schema_version` | integer | Yes | Must be `1`. |
| `generated_at` | string (RFC 3339 UTC) | No | Timestamp when the catalogue index was generated (for example `"2026-11-29T06:00:00Z"`). |
| `skills` | array of `SkillEntry` | Yes | All indexed skills. Must be `[]` (not `null`) when empty. |

### `SkillEntry` Object

| Field | Type | Required | Description & Constraints |
| --- | --- | --- | --- |
| `name` | string | Yes | Display name of the skill. Must be a single safe path segment (non-empty, not `.`, no `..`, no `/` or `\`, no NUL byte) matching `satchel`'s `ValidateSkillName`. |
| `source` | string | Yes | Installable source string accepted directly by `satchel install <source>` (for example `owner/repo`, `owner/repo/path/to/skill`, `https://host/group/repo.git//subpath`, `oci://registry/repo:tag`, or `plugin@marketplace`). |
| `description` | string | Yes | Short human-readable summary of what the skill does. Matched by `satchel search`. |
| `repo` | string | No | Canonical upstream repository identifier (for example `anthropics/skills`). |
| `tags` | array of string | No | Free-form lowercase keywords matched by `satchel search` and `--tag`. |
| `agents` | array of string | No | Declared compatible agent names (for example `["claude", "codex"]`). **Empty or omitted means unrestricted** (compatible with all agents, matching `SKILL.md` frontmatter semantics). |
| `stars` | integer | No | Upstream repository star count (`>= 0`). Displayed by `satchel search` and used for ranking. |
| `repo_updated_at` | string (RFC 3339 UTC) | No | Last push/update timestamp of the upstream repository. |
| `license` | string | No | SPDX license identifier (for example `"Apache-2.0"`, `"MIT"`). |
| `curated` | boolean | No | `true` if explicitly curated by the catalogue maintainer; `false` or omitted for auto-discovered entries. Curated entries rank ahead of non-curated entries and are selectable with `satchel search --curated`. |

### Minimal Valid Example

A custom or internal team catalogue can be a single static JSON file hosted on
GitHub Pages, S3, GCS, nginx, or any internal HTTP server:

```json
{
  "schema_version": 1,
  "generated_at": "2026-11-29T06:00:00Z",
  "skills": [
    {
      "name": "internal-deploy",
      "source": "https://git.internal.example/platform/skills.git//deploy",
      "description": "Standard deployment checklist for internal services.",
      "tags": ["deploy", "platform"],
      "agents": ["claude", "codex"],
      "curated": true
    }
  ]
}
```

---

## 4. Optional Companion Endpoint (`/v1/meta.json`)

Catalogues that also serve a web UI or monitoring checks may publish a summary
document alongside `index.json`. `satchel search` does **not** require or fetch
this endpoint.

```json
{
  "schema_version": 1,
  "generated_at": "2026-11-29T06:00:00Z",
  "skill_count": 686,
  "curated_count": 686,
  "discovered_count": 0,
  "repo_count": 22
}
```

---

## 5. Configuring `satchel` to Use a Custom Catalogue

`satchel search` resolves the catalogue URL in this precedence order (highest
first):

1. `--registry <url>` CLI flag (per invocation):
   ```bash
   satchel search deploy --registry https://skills.internal.example/v1/index.json
   ```
2. `SATCHEL_REGISTRY_URL` environment variable:
   ```bash
   export SATCHEL_REGISTRY_URL=https://skills.internal.example/v1/index.json
   satchel search deploy
   ```
3. `[registry]` table in `~/.config/satchel/config.toml`:
   ```toml
   [registry]
   url = "https://skills.internal.example/v1/index.json"
   ```
4. Built-in default (`https://richardcase.github.io/satchel-registry/v1/index.json`).

---

## 6. Security and Trust Boundary

- A catalogue provides **discovery metadata only**. It never supplies skill
  files directly to `satchel`.
- When a user installs a skill returned by `satchel search`, `satchel install`
  still parses the `source` string independently, fetches from the origin git
  repository / OCI registry / plugin marketplace, and enforces every path-safety
  and symlink containment check on the fetched files.
- Before `satchel search` fetches any catalogue for the first time, it requires
  the user to acknowledge a disclaimer that third-party skills are unaudited by
  `satchel` and used at the user's own risk.
