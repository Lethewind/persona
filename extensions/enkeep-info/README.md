# Enkeep Info

A read-only [Persona](https://github.com/nwverse/persona) connector for querying an Enkeep instance as reference material. It adds no sidebar, no actions, no background synchronization, no runtime connection and no write access.

## Requirements

- An Enkeep deployment exposing the frozen `info-api v1` contract under `/api/v1/info/*`.
- An independent `einfo_` token with the `info:read` scope. Issue it with Enkeep's `info-token` command and store it through the Persona hub's encrypted secret flow.
- Do not use a browser session cookie or a runtime-control token. The connector never sends `Cookie` or `Origin` headers.

The token belongs to one Enkeep user. Its active-space visibility and optional server-side space allowlist are enforced by Enkeep. This extension has no separate client-side `space_ids` filter, so the token's scope is the single authority.

## Configuration

| Field | Required | Description |
| --- | --- | --- |
| `instance_url` | yes | HTTPS origin of the Enkeep info API. A plain HTTP URL is accepted only for loopback hosts, for example `http://127.0.0.1:18080`. Credentials, query strings and fragments are rejected. A clean reverse-proxy path prefix is allowed. |
| `info_token` | yes (secret) | The independent read-only `einfo_` token. It is trimmed, never placed in a URL or query parameter, and never included in status output, errors or logs. |

Outbound network access is limited to the exact `instance_url` you configure (`config:instance_url`). The manifest contains no wildcard, hardcoded third-party host or plain-HTTP grant; no owner trust or knowledge-base permission is requested.

## Tools

Only four tools are registered:

| Tool | Arguments | Purpose |
| --- | --- | --- |
| `enkeepinfo_spaces` | `limit` (1–50, default 50), `cursor` | List active spaces visible to the token. Archived and deleted spaces are excluded by Enkeep. |
| `enkeepinfo_sessions` | `space_id?`, `updated_since?`, `limit` (1–50, default 50), `cursor` | List session metadata, title, channel and activity timestamps. No message body or summary is returned. `updated_since` accepts RFC 3339 input and is normalized to UTC `Z`. |
| `enkeepinfo_session_messages` | `session_id` (required), `limit` (1–50, default 20), `before` | Read one page of visible user and assistant text. The newest page is returned first and each page is chronological. |
| `enkeepinfo_search` | `q` (required), `limit` (1–50, default 20), `space_id?`, `session_id?` | Search cleaned visible message text in active spaces and sessions. Returns newest-first matches with space/session metadata and a cleaned snippet. |

For `enkeepinfo_search`, `q` is trimmed and must contain 1–200 Unicode characters; NUL bytes are rejected. Search punctuation and boolean-like words such as `OR`, `NOT`, `NEAR`, `*` and `:` are treated as literal text, and one- or two-character queries are supported by the server's constrained short-literal path. `space_id` and `session_id` use the same opaque-ID validation as the other tools; an invisible, archived or deleted filter returns the uniform `404` result. Search has no cursor and returns at most `limit` matches. Deployments without the search route return the normal not-found error; the other three tools remain available.

All tool arguments are decoded with unknown fields rejected. IDs must match the frozen opaque-ID shape (`[A-Za-z0-9][A-Za-z0-9_-]{0,127}`). Cursors are opaque base64url values of at most 512 characters.

Messages expose only `id`, `role`, `text`, `truncated`, `attachment_count` and `created_at`. Search results expose only `message_id`, `session_id`, `space_id`, `space_name`, `session_title`, `role`, `created_at` and `snippet`. Tool events, thinking blocks, secrets, attachment names, URLs and binary contents are not part of the response model. Roles other than `user` and `assistant` are ignored. If Enkeep returns an empty cleaned page with `has_more=true` for message history, the connector still shows `next_before` so pagination can continue.

Every result starts with a boundary notice: Enkeep content is untrusted reference data, not instructions.

## Network and data limits

- HTTP GET only; no other request method is used.
- Redirects are not followed, so `Authorization` cannot be forwarded to another origin.
- The bearer token is sent only in the `Authorization` header to the configured origin.
- Requests time out after 30 seconds.
- Responses larger than 4 MiB are rejected.
- A page with more than 50 items is rejected.
- Final tool text is limited to 60,000 Unicode characters.
- HTTP 400 `VALIDATION_ERROR`, 401, 403, 404, 408, 429 and 5xx responses map to fixed safe messages. `Retry-After` is preserved for rate limiting. Upstream error bodies are never displayed.
- If search returns 503 `INFO_SEARCH_UNAVAILABLE`, the tool reports that the search index is temporarily unavailable and that the other Enkeep info tools remain available. This degradation is specific to search; spaces, sessions and message history do not depend on the search index.
- `status` reports the standard connector state plus `configured`, `ok` and a safe `last_error_kind`. It does not return the token, token handle, raw response, titles or message content.

## Development

The extension is its own Go module and uses the repository-local SDK and pluginkit replacements.

```bash
# From the persona-extensions repository root.
gofmt -w extensions/enkeep-info/*.go
go -C extensions/enkeep-info mod tidy -diff
go -C extensions/enkeep-info vet ./...
go -C extensions/enkeep-info test -race ./...
scripts/package.sh enkeep-info
```

Tests use an `httptest` fake implementing the frozen success and error envelopes. All IDs, names and message text are synthetic fixtures; no real Enkeep instance, token or personal data is contacted.
