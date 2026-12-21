# Web Publishing

Web publishing lets an owner, the built-in assistant, or an eligible coding Agent session on the owner's computers publish static HTML pages and multi-file static sites (including bundled single-page applications) to a dedicated, configurable public origin (`artifacts.public_origin`). Published pages are served directly by the center Hub from content-addressed local storage, independent of any computer or Manager staying online.

When `artifacts.public_origin` is unset, web publishing is completely disabled.

## Configuration (`hub.json`)

All publishing settings live under the optional `artifacts` object in `hub.json` (never hard-coded in the server or clients):

```json
{
  "artifacts": {
    "public_origin": "https://pages.example.com",
    "alias_origins": [],
    "mode": "path",
    "default_network": "standard",
    "standard_cdn_hosts": [
      "https://cdnjs.cloudflare.com",
      "https://cdn.jsdelivr.net",
      "https://unpkg.com",
      "https://cdn.tailwindcss.com",
      "https://code.jquery.com"
    ],
    "default_allow_downloads": false,
    "banner": false,
    "secret_scan": true,
    "allow_indexing": false,
    "limits": {
      "max_site_bytes": 52428800,
      "max_file_bytes": 10485760,
      "max_files_per_site": 1000,
      "max_total_hub_bytes": 5368709120,
      "max_active_per_owner": 100,
      "max_pending_drafts_per_owner": 20,
      "max_versions_per_site": 20,
      "rate_limit_ip_per_min": 120,
      "rate_limit_token_per_min": 240,
      "max_state_value_bytes": 262144,
      "max_state_bytes_per_page": 10485760,
      "max_state_keys_per_page": 5000,
      "max_state_bytes_per_owner": 104857600,
      "max_state_total_hub_bytes": 1073741824,
      "max_preview_state_bytes": 1048576,
      "max_preview_state_keys": 200
    }
  }
}
```

### Keys and defaults

| Key | Default | Description |
| --- | --- | --- |
| `artifacts.public_origin` | `""` (disabled) | Canonical `https://host[:port]` origin (`http://` allowed only for loopback hosts such as `http://pages.localhost:18660` in local development). No path, query, fragment, or userinfo. |
| `artifacts.alias_origins` | `[]` | Optional extra origins that also dispatch to published sites; each must pass the same host isolation check. |
| `artifacts.mode` | `"path"` | URL layout. Phase 1 supports `"path"` (`https://<origin>/s/<token>/`). Subdomain mode is reserved for a later phase. |
| `artifacts.default_network` | `"standard"` | Default network policy for new drafts (`"offline"`, `"standard"`, or `"open"`). |
| `artifacts.standard_cdn_hosts` | Five common HTTPS CDNs | HTTPS origins permitted for scripts, styles, and fonts at network level `"standard"`. |
| `artifacts.default_allow_downloads` | `false` | Whether `allow-downloads` is enabled by default on new publishes. |
| `artifacts.banner` | `false` | Injects a small static attribution footer into served entry HTML when enabled. |
| `artifacts.secret_scan` | `true` | Scans text files for secret-looking patterns (warn-only on first publish; forces confirmation fallback on auto-update). |
| `artifacts.allow_indexing` | `false` | When `false`, serves `X-Robots-Tag: noindex, noarchive, nofollow` and `robots.txt` `Disallow: /`. |
| `artifacts.cert_file` / `artifacts.key_file` | `""` | Optional TLS certificate and private key for `artifacts.public_origin`, served by `public.tls_listen` via SNI and reloaded automatically. Requires `public.tls_listen`. |
| `artifacts.limits.*` | See example above | Per-site, per-file, file-count, hub-wide deduplicated storage, per-owner active/draft quotas, version retention, and HTML page-open rate limits. |
| `artifacts.limits.max_state_*`, `max_preview_state_*` | See example above | Page storage quotas: one value (256 KiB), one page across both scopes (10 MiB, 5000 keys), one owner's pages together (100 MiB), every page on the hub (1 GiB), and one pre-publish preview's temporary data (1 MiB, 200 keys). |

### Startup origin isolation check

At Hub startup (`checkArtifacts()` and `checkPrivateNetworkOnly()`):

- `artifacts.public_origin` is refused whenever `security.private_network_only` is enabled.
- `artifacts.public_origin` and every `artifacts.alias_origins` entry are compared against `public_url`, `public.advertise`, `public.link_advertise`, `sharing.public_origin`, `preview.domain`, `preview.allowed_ancestors`, and `sandbox_origin`.
- Comparison normalizes hostnames by lowercasing, removing brackets and ports, and stripping trailing dots.
- **Refused**: the same host, a parent domain, or a child domain of any protected Hub origin (for example, `example.com` or `sub.app.example.com` when `public_url` is `https://app.example.com`).
- **Allowed**: sibling subdomains (for example, `pages.example.com` alongside `app.example.com`, `share.example.com`, and `preview.example.com`), independent domains, and `pages.localhost` alongside bare `localhost` (RFC 6761 single-label loopback TLD) for local development.

## Storage Layout

- Immutable file blobs are stored on the center Hub under `<hub_dir>/artifacts/blobs/<sha256[0:2]>/<sha256>` (`0700` directories, `0600` files), staged via atomic rename from `<hub_dir>/artifacts/tmp/`.
- Identical files across versions and sites share a single blob; Postgres (`published_artifact_blobs`, `published_artifacts`, `published_artifact_versions`, `published_artifact_drafts`, `published_artifact_previews`, `published_artifact_audit`) stores manifests and metadata only. Page storage keeps its own tables ("Page storage" below).
- Unreferenced blobs older than one hour are swept by a background garbage collector (`SweepArtifactGarbage`) after expired previews and drafts are cleaned up. Soft revocation (`DELETE /api/v1/artifacts/{id}` or `POST /api/v1/admin/artifacts/{id}/revoke`) preserves version rows so the owner can still republish; permanent deletion removes the artifact and all of its version manifests, enabling the next garbage-collection sweep past the grace period to reclaim exclusive blobs while retaining blobs shared with other sites or active pending drafts.
- Capability links are 256-bit random tokens (`43`-character unpadded base64url). Postgres stores:
  - `token_hash`: SHA-256 hex digest used for O(1) public serving lookups.
  - `token_sealed`: AES-256-GCM ciphertext encrypted with a dedicated 32-byte key derived from the Hub's `secret.key` via HKDF-SHA256 with purpose label `persona/artifacts/link-seal/v1` (never the raw `secret.key`).
- If `secret.key` is missing or replaced, published pages continue serving normally via `token_hash`; only re-copying the saved link fails cleanly (`409 link_key_unavailable`) without silently recreating a missing key file. Hub administrators never see links, hashes, or sealed tokens.

## Public Serving, Previews, and Exact CSP Headers

- Published pages are served at `https://<public_origin>/s/<token>/` and pre-publish previews are served on the **same publishing origin** under `https://<public_origin>/p/<preview_token>/`.
- Untrusted site or preview content is **never** served on the App, share, preview, or admin origins. Requests to `/api/public/artifacts/site/*` or `/api/public/artifacts/preview/*` on any non-artifact host always return uniform `404`.
- Requests to `/s/<token>` (no trailing slash) return `307 Temporary Redirect` to `/s/<token>/` with `Cache-Control: no-store` before any database lookup so relative URLs resolve without leaking token existence.
- Member hubs forward matched publishing-origin requests (either locally configured or advertised by the primary hub's mesh record when non-conflicting) over the authenticated mesh tunnel to the center Hub with zero member-hub caching.
- On a member hub without local `artifacts.public_origin`, all owner HTTP requests (`/api/v1/artifacts*`, `/api/v1/artifact-drafts*`) and manager bus RPCs (`artifacts.config`, `artifacts.blobs.has`, `artifacts.blob.put`, `artifacts.draft.submit`, `artifacts.draft.bind_interaction`, `artifacts.draft.withdraw`, `artifacts.unpublish`, `artifacts.conversation.list`, `artifacts.state.list`, `artifacts.state.get`, `artifacts.state.set`, `artifacts.state.delete`, `artifacts.state.bind_interaction`, `artifacts.state.cancel`, `artifacts.guest_append.set`), along with confirmation cards and `EventArtifactDraftSettled` / `EventArtifactStateSettled` notifications, forward transparently to the primary hub over the authenticated mesh link. Member-originated bus callers are scoped separately from local managers on the primary hub (`mesh:<member_hub_id>:<manager_id>`) while preserving single-owner built-in assistant auto-bind and full provenance metadata. User-facing errors on member-hub forwarding never expose hub-role distinctions (`503 unavailable` when temporarily unreachable).
- Every response (HTML and every static asset) includes:
  - `Cache-Control: no-store` (revocation, expiration, and global pause take effect immediately)
  - `X-Content-Type-Options: nosniff`
  - `Referrer-Policy: no-referrer`
  - `Cross-Origin-Opener-Policy: same-origin`
  - `Access-Control-Allow-Origin: *` (never `Access-Control-Allow-Credentials`, never `Set-Cookie`) and `Cross-Origin-Resource-Policy: cross-origin` on the page's files, so ES modules, stylesheets, fonts, and `fetch('./data.json')` keep working. Only the platform routes under a page ("Page storage" below) may set the owner cookie, and they never send CORS headers
  - `X-Frame-Options: DENY` on `/s/` responses (omitted on `/p/` previews, which are governed by exact `frame-ancestors`)
  - `X-Robots-Tag: noindex, noarchive, nofollow` unless `allow_indexing` is `true` (always set on `/p/` previews)
- Non-existent tokens, malformed tokens, expired sites, owner-revoked sites, admin-revoked sites, missing files, and a globally paused Hub all return an identical uniform `404 Not Found`.
- A request carrying `Service-Worker: script` (a Service Worker registration fetching its script) always gets `404`: pages have a real origin, and a worker could otherwise keep serving a page from its cache after the page was taken offline.
- The publishing origin accepts only `GET` and `HEAD`, except `PUT`, `POST` and `DELETE` on a page's `__state/` routes and `POST` on its `__persona/logout`; any other method is the uniform `404`.

### Exact `Content-Security-Policy` headers by network level

Let `<sitePrefix>` be `https://<public_origin>/s/<token>/` (for example `https://pages.example.com/s/<token>/`). All levels enforce `sandbox` **with** `allow-same-origin` (pages get the publishing origin as their origin, so `localStorage`, `sessionStorage` and IndexedDB work and page storage requests carry a real `Origin`; the sandbox stays for the per-page download, popup and modal switches) and **without** `allow-top-navigation`. When downloads are explicitly enabled on a published page, ` allow-downloads` is appended to the `sandbox` directive.

#### `offline`

```text
default-src 'none'; script-src <sitePrefix> 'unsafe-inline'; style-src <sitePrefix> 'unsafe-inline'; img-src <sitePrefix> data: blob:; font-src <sitePrefix> data:; media-src <sitePrefix> data: blob:; connect-src <sitePrefix>; form-action <sitePrefix>; frame-src 'none'; object-src 'none'; base-uri <sitePrefix>; frame-ancestors 'none'; sandbox allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals
```

#### `standard` (default)

With the default `standard_cdn_hosts` (`https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com https://cdn.tailwindcss.com https://code.jquery.com`), `connect-src` and `form-action` stay strictly inside `<sitePrefix>`:

```text
default-src 'none'; script-src <sitePrefix> 'unsafe-inline' https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com https://cdn.tailwindcss.com https://code.jquery.com; style-src <sitePrefix> 'unsafe-inline' https://fonts.googleapis.com https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com https://cdn.tailwindcss.com https://code.jquery.com; img-src <sitePrefix> data: blob: https:; font-src <sitePrefix> data: https://fonts.gstatic.com https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com https://cdn.tailwindcss.com https://code.jquery.com; media-src <sitePrefix> data: blob: https:; connect-src <sitePrefix>; form-action <sitePrefix>; frame-src 'none'; object-src 'none'; base-uri <sitePrefix>; frame-ancestors 'none'; sandbox allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals
```

#### `open`

```text
default-src <sitePrefix> https: data: blob:; script-src <sitePrefix> 'unsafe-inline' 'unsafe-eval' https: data: blob:; style-src <sitePrefix> 'unsafe-inline' https: data:; img-src <sitePrefix> https: data: blob:; font-src <sitePrefix> https: data:; media-src <sitePrefix> https: data: blob:; connect-src <sitePrefix> https: wss:; form-action <sitePrefix> https:; frame-src https:; object-src 'none'; base-uri <sitePrefix>; frame-ancestors 'none'; sandbox allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals
```

#### Pre-publish previews (`/p/<preview_token>/`)

Previews use `<previewPrefix> = https://<public_origin>/p/<preview_token>/`, replace `frame-ancestors 'none'` with `frame-ancestors <exact configured App origins>` (derived from `public_url` and `public.advertise`, plus non-conflicting App origins advertised by authenticated group members so previews load when browsing through a member hub), and restrict the sandbox directive to `sandbox allow-scripts allow-same-origin allow-forms allow-modals` (no `allow-popups`, no `allow-downloads`). An app that frames a preview must give its `<iframe sandbox>` `allow-same-origin` too, or the preview's browser storage and page storage calls fail (the frame is on the publishing origin, never the app's, so this does not give it the app's origin).

## Page storage

Published pages can keep data across reloads and devices (#26565). Who it serves: the owner, whose small tools (checklists, trackers, boards) remember what they hold; visitors read what the owner publishes and are never asked to sign in, and on a page whose owner turned it on they can add entries (comments, sign-ups, votes) without an account (#27556).

- **Browser storage**: pages have the publishing origin, so `localStorage`, `sessionStorage`, IndexedDB and the Cache API work. They are shared by every page on the origin (about 5 MB together, and browsers may clear them), so the injected runtime prefixes names per page, and Agents are told to keep only temporary, this-device state there.
- **Cloud storage** (`window.persona.storage`): JSON values under keys in three scopes: `mine` (only the owner reads and writes), `public-read` (the owner writes, anyone with the link reads) and `guest-append` (off for every page until the owner turns it on; then anyone with the link adds entries, everyone reads them, nobody edits them and the owner deletes them: "Guest entries" below). Visitors write nothing else.

### Page runtime injection

Every `text/html` file of a published page or preview gets one inline `<script>` right after its real `<head>` start tag, or, without one, before the first element other than `<html>` (doctypes, comments, blank text and a byte-order mark are skipped). Every network level's `script-src` already allows `'unsafe-inline'`, so the CSP does not change. The script carries the page's namespace (`sha256("persona-page:" + artifact_id)`, first 12 hex digits, so a page republished under a new link keeps its browser data; previews use `sha256("persona-preview:" + preview token hash)`), its base path (`/s/<token>/` or `/p/<preview_token>/`) and whether it is a preview. The upload check refuses a top-level `__persona/` or `__state/` folder (`cleanArtifactRelPath`): those names are the hub's.

### Owner sign-in

The owner is recognized on the publishing origin by the cookie `__Host-persona_owner` (`HttpOnly; Secure; SameSite=Lax; Path=/`, host-only, 30 days, renewed with the same value when more than an hour passed since the last renewal); on a plain-HTTP loopback publishing origin in development it is `persona_owner_dev` without `Secure`. The database keeps only hashes. The HTML is identical for the owner and visitors; the runtime asks `__state/_session`.

1. **Opening a page from Persona**: the app calls `POST /api/v1/artifacts/owner-session` with `{"artifact_id"}` and opens the returned `claim_url`; sharing and copying use `public_url` only. The iPhone app (#26631) opens live pages in its own web view with one persistent data store of a fixed identity (previews keep a throwaway one), so the sign-in and the pages' browser data survive relaunches; when a page's own sign-in asks for the owner inside that view, the app mints a session for the asked `return_to` and loads it instead of leaving for the web app, "Open in Safari as Owner" hands Safari a fresh `claim_url`, and "Sign Out of All Pages" also clears that store.
2. **Signing in from a page** (a new browser): the page's sign-in sends the browser to `GET /s/<token>/__persona/login?return_to=…`, which redirects (`302`) to the Persona web app's `/artifacts/sign-in?return_to=…`; the app calls `owner-session` with `{"return_to"}` (signing in first if needed) and replaces the location with `claim_url`. Through an entry hub, the redirect goes to that hub's web app, where the owner is already signed in.
3. **Claim**: `GET /s/<token>/__persona/claim?c=<code>` consumes the code only on a top-level navigation (`Sec-Fetch-Dest: document`, not a prefetch); anything else, or a used, expired or revoked code, is a `303` to the page as a visitor. Success sets a new 256-bit session id as the cookie (never the code) with `Cache-Control: no-store` and `Referrer-Policy: no-referrer`, and redirects (`303`) to `return_to`.

`return_to` is always a path under the page that minted it (`/s/<token>/…`, an optional query), else the page's home, so sign-in never leads to another site. A session ends when the owner signs out on the page (`POST /s/<token>/__persona/logout`), signs out of all pages (`POST /api/v1/artifacts/owner-sessions/revoke-all`), or removes the device that signed it in. Taking a page offline, expiry and the global pause leave sessions alone (the page answers `404`); a republished link is recognized at once because the cookie covers the whole publishing origin. A session counts only for pages of the owner who started it.

### Routes under a page

All under the page's base path; a preview (`/p/<preview_token>/`) has only `__state` (the previewer is the owner of the preview's temporary data, `mode: "preview"`), never sign-in. Every `__state` request and the sign-out carry `X-Persona-State: 1` (else `403 FORBIDDEN`), and every write's `Origin` must be the publishing origin or one of its aliases (compared on the center, never by `Host`).

| Method | Path | Who | Answer |
| --- | --- | --- | --- |
| `GET` | `__persona/login?return_to=` | anyone | `302` to the web app's `/artifacts/sign-in` |
| `GET` | `__persona/claim?c=` | holder of a code | sets the cookie, `303` to `return_to` |
| `POST` | `__persona/logout` | anyone | ends this browser's session, clears the cookie, `{"mode":"visitor"}` |
| `GET` | `__state/_session` | anyone | `{"mode":"owner"\|"visitor"\|"preview","canWriteMine":bool,"canWritePublic":bool,"canAppend":bool}` (the writes false while the data is read-only; `canAppend` while `guest-append` takes entries, always in a preview) |
| `GET` | `__state/_quota` | owner, preview | `{"used_bytes","max_bytes","used_keys","max_keys","max_value_bytes"}` for the page |
| `GET` | `__state/{scope}/list?prefix=&limit=&cursor=&include_values=1` | `public-read`, `guest-append`: anyone; `mine`: owner | `{"items":[{key,scope,rev,bytes,updated_at[,value]}],"next_cursor":string\|null}`: 100 items by default, at most 200, or 50 and 512 KiB of values with `include_values` |
| `POST` | `__state/{scope}/batch-get` | as list | body `{"keys":[…]}` (at most 50) → `{"items":{"<key>":item}}`, missing keys left out |
| `GET` | `__state/{scope}/item?key=` | as list | the item `{key,scope,value,rev,bytes,updated_at}` with `ETag: "<rev>"`, or `null` when the key does not exist |
| `PUT` | `__state/{scope}/item?key=` | owner, preview | body `{"value":…}` (`Content-Type: application/json`, at most 300 KiB), optional `If-Match: "<rev>"` (`"0"`: create only if absent) → the item with its `ETag`; `guest-append` is `403 APPEND_ONLY` for everyone |
| `DELETE` | `__state/{scope}/item?key=` | owner, preview | optional `If-Match` → `{"deleted":bool}` |
| `POST` | `__state/guest-append/append` | anyone, while `canAppend` | body `{"value":…,"prefix":"…"}` (`Content-Type: application/json`, at most 16 KiB; `prefix` optional) → `201` with the new item and `ETag: "1"` |

Keys are 1–128 bytes of `A-Z a-z 0-9 . _ : / -` without `..`, sent in the query because an encoded path is a `404`. Values are any JSON up to 256 KiB (a guest entry: 4 KiB), stored as written (object key order survives). A `guest-append` item also carries `by`: `"guest"` or `"owner"`, set by the hub. Every answer is `Cache-Control: no-store` JSON without CORS headers. Errors are `{"code","error"}` with a localized `error`:

| Status | `code` | Meaning |
| --- | --- | --- |
| `401` | `OWNER_REQUIRED` | a visitor reading `mine`, writing, or asking for the quota |
| `403` | `STATE_LOCKED` | the owner made the page's data read-only |
| `403` | `FORBIDDEN` | the `X-Persona-State` header or a write's `Origin` is missing or wrong |
| `403` | `GUEST_APPEND_DISABLED` | an append to a page whose owner has not turned `guest-append` on (or turned it off) |
| `403` | `APPEND_ONLY` | a `PUT` in `guest-append`: entries are only added |
| `409` | `CONFLICT` | `If-Match` did not hold; `current` carries the item as it is now (`null` when absent) |
| `409` | `QUOTA_EXCEEDED` | past the page, owner or hub limit (for an append: the page's guest entries are full) |
| `413` | `VALUE_TOO_LARGE` | one value past its limit; an append also says `max_value_bytes` |
| `400` | `INVALID_KEY`, `INVALID_VALUE` | a bad key, scope, cursor or list option; a value that is not JSON, or a body that is not `{"value":…}` |
| `429` | `RATE_LIMITED` | with `Retry-After` and `retry_after` (seconds) |
| `404` | `NOT_FOUND` | the page is offline, expired, paused, deleted or unknown, or the route does not exist |
| `503` | `UNAVAILABLE` | try again: storage cannot be reached right now (also when an entry hub cannot reach the center) |

### Page runtime API

The injected runtime defines `window.persona.storage`; every call waits for `__state/_session` first, and failures reject with a `PersonaStorageError` (`code` from the error table above, `status`, `message` in the visitor's language, `retryable` for `RATE_LIMITED` and `UNAVAILABLE`, `retryAfter` in seconds for `RATE_LIMITED`, `current` for `CONFLICT`). Calls a visitor may not make fail locally with `OWNER_REQUIRED`, and bad keys, scopes or oversized values fail locally before any request.

| Member | Does |
| --- | --- |
| `ready` | a promise of `{mode, canWriteMine, canWritePublic, canAppend}` |
| `mode` | `"initializing"`, `"owner"`, `"visitor"` or `"preview"` |
| `signIn({returnTo?})`, `signOut()`, `onAuthChange(fn)` | owner sign-in on the page; `onAuthChange` returns an unsubscribe function |
| `get(scope, key)`, `getMany(scope, keys)` | an item `{key, scope, value, rev, bytes, updatedAt[, by]}` or `null`; a map of the keys found |
| `set(scope, key, value, {ifMatch?})`, `delete(scope, key, {ifMatch?})` | owner writes (`mine`, `public-read`); `delete` also removes a guest entry; `set` on `guest-append` is `APPEND_ONLY` |
| `list(scope, {prefix?, limit?, cursor?, includeValues?})` | `{items, nextCursor}` in key order |
| `append("guest-append", value, {prefix?})` | adds one guest entry and returns its item; anyone may call it while `canAppend` |
| `quota()` | the owner's page usage and limits |

### Guest entries

The `guest-append` scope (#27556) is for pages that take input from the people they are shared with: comment threads, an RSVP list, a guestbook, votes. The platform renders nothing; the page ships its own UI and uses the scope as storage. Each Persona instance serves one owner, so there is no per-visitor identity: the caps below are what keep anonymous writes cheap.

- **Off by default.** A page takes entries only while `published_artifacts.guest_append_enabled` is on and its data is not read-only. The owner turns it on or off with `PATCH /api/v1/artifacts/{id}` `{"guest_append_enabled": bool}` or through the assistant: `web_publish` action `guest_append` with `enabled: true` stages the change and raises the same hub-gated `OutwardWrite` confirmation card a `public-read` write uses (no model can answer it; it applies only when the owner confirms on an interactive device), and `enabled: false` applies at once. Turning it off keeps the entries readable; nothing new is added until it is on again.
- **Append only.** `POST __state/guest-append/append` stores the value under a key the hub picks: the page's optional `prefix` (up to 102 key bytes, to group entries, for example per thread) then 13 digits of Unix milliseconds, `-` and 12 random hex digits, so `list` returns entries in the order they were added and nobody can address another entry before it exists. Entries are never overwritten (`PUT` is `APPEND_ONLY`); only the owner deletes them (on the page while signed in, `DELETE /api/v1/artifacts/{id}/state/item?scope=guest-append`, or `web_publish` `state_delete`). Everyone reads them with `list`, `get` and `batch-get`. Each item says `by: "guest"` or `by: "owner"` (the owner's page appending), which a page cannot forge.
- **Caps**, enforced on the center hub: an entry's compacted JSON at most 4 KiB, a request body at most 16 KiB, 10 appends per minute with a burst of 5 per client address (IPv6 per /64) per page on top of the anonymous limits, and at most 1000 entries and 1 MiB per page. Guest entries have their own caps apart from the owner's page quota, and also count toward the owner's and the hub's totals. Through an entry hub, the center charges the client's address, which the entry hub forwards.
- **Opaque.** The hub stores entries as JSON and never renders them; every `__state` answer is JSON with `nosniff` and a `default-src 'none'` CSP. Pages must render entries as text, never as HTML.
- **Previews** take entries into their temporary data without the switch, so the owner can try a page's input before publishing it; they never reach the page.
- **The owner's view** (#28512). The web app's page data dialog has a Visitors tab while the page takes entries or holds any: each entry's value as plain text (never HTML), who added it (`by`) and when, with prefix search, delete and clear (scope `guest-append`). The dialog's page usage and its breakdown count the entries, and its export (scope `all`) and read-only lock cover them. The iPhone app's page data sheet does not list them yet.

A page uses it like this:

```js
const st = window.persona.storage;
const { canAppend } = await st.ready;            // show the form only when true
try {
  const item = await st.append("guest-append", { name, text }, { prefix: "thread-1/" });
} catch (err) {
  // err.code: VALUE_TOO_LARGE (over 4 KiB), RATE_LIMITED (try again after err.retryAfter seconds),
  // QUOTA_EXCEEDED (the page is full), GUEST_APPEND_DISABLED (the owner turned it off), UNAVAILABLE (try again)
}
const { items, nextCursor } = await st.list("guest-append", { prefix: "thread-1/", includeValues: true });
// items: [{ key, rev, bytes, updatedAt, value, by: "guest" | "owner" }], oldest first
```

### Rate limits

Apart from page opens, per minute with a burst: anonymous requests 60 (30) per address (IPv6 per /64) and 300 (100) per page; the owner 120 (40) per session; sign-in and claim 20 (10) per address; a preview 60 (20); guest appends 10 (5) per address per page, on top of the others. An owner cookie that turns out not to be valid is charged as anonymous. At most 64 platform requests run at once.

### Quotas and lifecycle

The quotas are `artifacts.limits.max_state_*` and `max_preview_state_*` (Configuration above), checked in the write's transaction (the page's usage row locked `FOR UPDATE`; the owner and hub totals under an advisory lock when the data grows). The data hangs on the stable `artifact_id`: a new version, rollback (which restores the page, not its data), takedown, expiry and republishing under a new link all keep it, and the owner can still view, export and clear it while the page is offline. Permanent deletion removes it in the same transaction (`ON DELETE CASCADE`), and the audit row records no key or value. A preview never reads or writes the page's data, even for a new version of an existing page; its temporary data goes with the preview. The garbage sweep removes unclaimed expired codes and sessions expired or revoked more than seven days ago. Tables: `published_artifact_state`, `published_artifact_state_meta` (per-scope bytes and keys, `guest_append_*` included), `published_artifact_owner_sessions`, `published_artifact_preview_state`, and `published_artifacts.owner_state_locked` and `guest_append_enabled`.

### Owner devices (#27892)

Every owner artifact endpoint admits only a live interactive owner device: an ordinary `full` credential of the owner's own browser, phone or computer, never a master, Link/node, manager, assistant, extension, watch, view-link, scoped, read-only or pairing credential (`403 human_owner_required`). On a hub with no owner subject the device is the hub's single user (`hub:<hub id>`). On a registered hub it must be bound to an owner:

- **Exactly one owner**: the first owner artifact request from an unbound device (opening Published pages, the apps' availability check, a page's owner sign-in, answering a publishing card) binds it to that owner, with no owner or administrator step. `AutoEnrollArtifactOwnerDevice` (`server/internal/db/owner_subjects.go`) runs the first share's transaction, locks and `system:auto` audit (`docs/server/agent-sharing.md`, "Single-owner first-share enrollment (#26515)"), binds only interactive owner devices and never creates an owner. The request is then admitted again whether or not it made the binding itself, so concurrent first requests from one device all succeed with one binding and one audit row.
- **Not enrolled otherwise** (two or more owners, or a binding made by another enrolling authority): nothing is bound; the answer is `403 owner_enrollment_required`, whose message says that the person who manages the hub allows the device in Hub Admin › Devices, and that a hub with more than one owner needs this for each new device. The web app's Published pages and page sign-in screens show that explanation with Retry. A failure to enroll (a lock timeout, the database) is `503 unavailable`, never a request for approval, on the endpoints and on the publishing and page-data confirmation cards alike.

### Owner API

Live interactive owner device only (as every owner artifact endpoint), answered by the center and forwarded there from an entry hub (`503 unavailable` when it cannot be reached, in words that name no hub):

| Method | Path | Body / query | Answer |
| --- | --- | --- | --- |
| `POST` | `/api/v1/artifacts/owner-session` | `{"artifact_id"}` or `{"return_to":"/s/<token>/…"}` (exactly one) | `{"public_url","claim_url","claim_expires_at"}`; `404 not_found` for a page that is not the owner's or not online by `return_to`, `409 not_active` by `artifact_id` |
| `POST` | `/api/v1/artifacts/owner-sessions/revoke-all` | | `{"revoked":n}` |
| `GET` | `/api/v1/artifacts/{id}/state` | `scope` (default `mine`; also `public-read`, `guest-append`), `prefix`, `limit`, `cursor`, `include_values` | the page list's `items` (with `updated_by`: `owner_page`, `owner_app`, `assistant` or `guest`) and `next_cursor`, plus `usage` (`mine_bytes`, `mine_keys`, `public_read_bytes`, `public_read_keys`, `guest_append_bytes`, `guest_append_keys`), `owner_bytes`, `limits` (`max_value_bytes`, `max_page_bytes`, `max_page_keys`, `max_owner_bytes`) and `locked`; for online, expired and offline pages |
| `GET` | `/api/v1/artifacts/{id}/state/item` | `scope`, `key` | `{"item":{…}}`, `404 not_found` when absent |
| `DELETE` | `/api/v1/artifacts/{id}/state/item` | `scope`, `key`, optional `If-Match` | `{"deleted":bool}`; allowed while the data is read-only |
| `DELETE` | `/api/v1/artifacts/{id}/state` | `scope=all\|mine\|public-read\|guest-append` (default `all`) | `{"deleted":n}` |
| `GET` | `/api/v1/artifacts/{id}/state/export` | `scope=all\|mine\|public-read\|guest-append` | a JSON attachment `{"format":"persona.artifact.state.v1","artifact_id","title","version","exported_at","scopes":{"mine":{"<key>":{value,rev,updated_at,updated_by}},…}}`; never a link, cookie or token |
| `PATCH` | `/api/v1/artifacts/{id}` | `owner_state_locked: bool`, `guest_append_enabled: bool` (with `expected_revision`, like every field) | the artifact |

Artifact DTOs (`GET /api/v1/artifacts`, `GET /api/v1/artifacts/{id}` and every owner mutation) carry `state_bytes` and `state_key_count` (every scope), `owner_state_locked` and `guest_append_enabled`. Hub Admin's listing carries per-page `state_bytes` and `state_key_count` and the hub's totals, never keys or values.

The iPhone app's page data sheet (`apple/Persona/Views/WebPublishing/ArtifactStateSheet.swift`, #28536) offers `guest-append` as a third scope, Visitors, while the page takes entries (`guest_append_enabled`), holds any, or the scope is shown. It lists them with `include_values` and shows each entry's value as plain text (`WebPublishing.stateEntryText`: a string as written, a flat object as `name: … · text: …` in the page's order, anything else as compact JSON; drawn verbatim, never as Markdown or a link), who added it (`by`) and when; the entry's page shows the whole value as JSON. Swipe or the entry's page deletes one, the menu clears the scope. This Page counts every scope, with a line breaking it down by scope while Visitors is offered, and the read-only lock's hint names visitors.

### New versions and update drafts

A new version of a live page is a draft with `target_artifact_id`: an upload (`POST /api/v1/artifact-drafts` with the HTML or
ZIP bytes and the options in the query, or JSON with `html`), or a `web_publish` call that names the page. The hub refuses a
page that was taken down or expired (`409 not_active`). What the request leaves out comes from the page: its title,
summary, network level and downloads, and its expiry: the draft's `suggested_expiry_days` is `-1` (keep the current expiry),
and its DTO and confirmation card carry the page's `current_expires_at`, or `current_expiry_long_term` for a page without
one. Publishing it without `expires_in_days` (or with `-1`) keeps the expiry; any other value replaces it. `draft_id` (query
or JSON) updates that pending `owner_upload` draft in place (`200` instead of `201`, a new revision), so a client whose owner
goes back to edit leaves no second draft; a client declines its uncommitted draft when the owner cancels.
`POST /api/v1/artifacts/{id}/restore` also answers `409 not_active` on a page that is not online (#26812).

The clients (web `web/src/views/artifacts/PublishedPages.tsx`; iPhone `apple/Persona/Views/WebPublishing/UploadArtifactSheet.swift`
with `UploadArtifactModel.swift`, #26825) use one upload form for a new page and a new version: an HTML file, a ZIP or pasted
HTML, the lifetime in the same step (Keep current first for a new version, with a line that says the expiry stays or what it
changes from and to), and Publish directly or Preview first; a draft with warnings always goes to review. Restore is offered
only on a page that is online, after a confirmation that it makes a new version from the old one at the same link.

### Store API for assistant actions

Assistant and Agent reads and writes go through the store in `server/internal/db` (`artifacts_state.go`), scoped by `(issuer, owner_subject, artifact_id)`: `GetArtifactState`, `GetArtifactStateMany`, `ListArtifactState`, `SetArtifactState` and `DeleteArtifactState` (with `By: db.ArtifactStateByAssistant` and the hub's `artifactStateLimits()`), returning `ErrArtifactStateConflict` (an `*ArtifactStateConflictError` with the current item), `ErrArtifactStateLocked`, `ErrArtifactStateQuotaExceeded`, `ErrArtifactStateValueTooLarge`, `ErrArtifactStateInvalidKey`, `ErrArtifactStateInvalidValue`, `ErrArtifactStateInvalidScope`, `ErrArtifactStateAppendOnly` (a set in `guest-append`) or `ErrArtifactNotFound`. Guest entries are added only with `AppendArtifactState` (or `AppendArtifactPreviewState`; keys from `NewArtifactGuestAppendKey`, `ErrArtifactGuestAppendDisabled` while the page is off) and the switch is `SetArtifactGuestAppend`. The read-only lock applies to page and assistant writes and to appends, not to the owner's app.

## Callers: Assistant Conversations and Agent Sessions

Both built-in assistant conversations (`source_kind: "assistant_tool"`) and eligible coding Agent sessions on the owner's trusted computers (`source_kind: "agent_session"`) can draft pages with the `web_publish` MCP tool.

The default-on `web-publishing` standard extension supplies `web_publish`, `review_shares_list` and `review_comments_get`. The built-in and marketplace programs use the same manifest and source. With a verified installed package, the manager also accepts the native MCP names through the same caller checks and confirmation flow. The existing module switch follows the active installation. Disabling or uninstalling it removes the tools without cancelling an owner decision already in progress. The hub continues serving published URLs from stored snapshots until expiry or withdrawal.

The extension prepares publishing requests from the action, switch, expiry and presence of each source. Page contents, file paths and state values stay with the manager. The manager checks the original caller and request, issues confirmation cards and settles admitted calls even if the extension stops. For review tools it checks the requested filters and sends only the requested review snapshot for formatting. It wraps the returned text as untrusted external data. The extension has no hub or database grant.

### Published pages and review links

`server/internal/assistant/webpublishadapt/snapshots.go` binds draft submission, status listing and unpublishing to the verified caller. Only an interactive owner Assistant conversation can unpublish through this tool. Submitting a draft does not grant permission to publish it.

A review link (`/r/<token>`) opens a viewer, not a published HTML page. For each `/api/public/reviews/<token>` request, including asset reads, `server/internal/hub/publicshare` checks the stored token digest, revocation, expiry and any signed invitation. A reviewer cookie identifies the visitor; it does not replace the link or grant owner access. The viewer reads frozen Markdown and assets from Postgres, never the source conversation. Locking a review stops new comments, while revoking it denies reads too. A replacement snapshot gets its own link and does not redirect the old one.

### Caller identity and `source_path` defaults

- Agent sessions (Claude Code, Codex, Antigravity CLI, and Antigravity Desktop) reach `web_publish` through Persona's local MCP server and node socket (`mcp.call` / `cli.call`). For Antigravity Desktop-opened conversations, the node reconciles a scoped `"persona-desktop"` entry in `~/.gemini/config/mcp_config.json` and restricts Desktop callers to the phase-1 allowlist (`web_publish` only, vouched by the local `antigravity-desktop` companion and kernel process lineage with strict live-session checks).
- Caller identity `(machine, session)` is derived strictly from OS process lineage or runtime ownership attested by the node (`a2aCaller` / `runtimeAgentCaller` / `authorizeDesktopCaller`) and never accepted from tool arguments or forged request fields.
- When `source_path` is provided without an explicit `machine`, it reads from the caller's own computer (and resolves relative paths against the session's working directory on that computer). `from_view` remains limited to assistant conversations.
- Drafts, published pages, and confirmation cards record origin provenance: `source_kind` (`owner_upload`, `assistant_tool`, or `agent_session`), `source_machine_id`, `source_machine_name`, `source_session_id`, `source_session_title`, and (when the session works on a task) `source_todo_id` and `source_todo_title`. The Hub HTTP API exposes these fields on `/api/v1/artifacts` and `/api/v1/artifact-drafts` (enriching live computer and session titles with stored snapshots as fallback), and the confirmation card renders a clear `"Drafted by Agent session <title> on <computer>"` provenance line.

### Mandatory owner gate and strict auto-update isolation

- Every first publish of an Agent-drafted page requires an isolated preview and explicit owner confirmation on an interactive owner device (phone or web app) before any public URL is created.
- `web_publish` confirmation cards are marked `OutwardWrite` and hard-blocked from `agent.delegate` auto-answering so no model can approve publication on the owner's behalf.
- Same-session auto-update applies only when the owner explicitly enabled it for that exact `(owner, manager, source_kind, machine, session)`. Auto-update is never inherited from an assistant conversation to an Agent session, from an Agent session to an assistant conversation, or across different Agent sessions or computers.
- Agents can never turn auto-update on, widen `network_level`, enable `allow_downloads`, publish drafts, restore versions, or republish revoked pages; all of those remain strictly human-only. Turning a page's `guest-append` scope on is likewise applied only after the owner confirms its card.
- Scheduled routines, background supervision, and Agent sessions working on routine-origin tasks are draft-only (`allow_auto_update_opt_in: false`, no auto-update) and have read-only access to published page cloud state (`state_list` and `state_get` only; `state_set`, `state_delete` and `guest_append` are refused).
- Page cloud state actions (`state_list`, `state_get`, `state_set`, `state_delete`) follow the same caller boundaries: external origins are refused fail-closed, Agent sessions may only access pages they published, and interactive assistant conversations may access all of the owner's pages. Reading any scope and writing or deleting `mine` apply directly (recording `updated_by = "assistant"`), and so does deleting a `guest-append` entry (the assistant never writes one: `append_only`); writing or deleting `public-read` stages a Hub-gated confirmation card marked `OutwardWrite` (hard-blocked from `agent.delegate`) and applies with `updated_by = "assistant"` only after interactive owner confirmation. Returned page state carries `"data_trust": "untrusted_page_state"`, caps `state_list` `include_values` at 64 KiB total (default limit 50, max 100), and truncates `state_get` values over 64 KiB with the original byte size.

### External-origin exclusions (fail closed)

Sessions driven by external content never receive `web_publish` in per-session tool discovery and are refused fail-closed on invocation (`server/internal/assistant/webpublishadapt/origin.go`):

- **Session & caller verification**: non-built-in managers, missing or unrecognized sessions, untrusted computers, archived/deleted/directory-hidden sessions, and web-bundle review sessions are refused.
- **Direct external markers**: guest/visitor/meeting/bot-group/bot-handoff sessions (`GuestOf`), extension-opened sessions (`OpenedBy != ""` or `ConversationOrigin.Ext != ""`), task-reporting conversations (`IsReporter`, e.g., Lark `/agent` `report_tasks`), dashboard page routines (`PageRoutineOf`), outward assistant conversations (`OutwardReader`), and any non-empty session or node-attested origin outside the explicit owner allowlist (`user`, `channel`, `task`, `spawned`, `weekly_review`) are refused.
- **Inbox-driven sessions**: any session referenced by an Inbox item (`Agent`, `Handling`, `Chain` `agent`/`agent_stopped` links, or Agent `Handoffs`) is refused.
- **Hub-recorded non-owner Agent starts**: any Agent session started through `POST /api/v1/sessions` with an extension or scoped token is recorded via `agents.external_origin` and refused.
- **Task (to-do) origin propagation**: for any Agent linked to one or more to-dos (including dedicated task workspaces), if a to-do was created from an Inbox item (`InboxItem != ""`) or its `Origin`, `ConversationID`, `Supervision.Supervisor`, or `TaskPlan.Conversation` fails any external-origin check above, the Agent is refused.
- **Transitive subagent / custody ancestry**: for any session with a recorded parent (in `assistant_custody`, A2A launches, dispatch, `task_spawn`, or runtime hierarchy fields `ParentSessionID`, `RootSessionID`, `FoldedUnder`), the gate walks ancestors up to depth 16 and refuses if any ancestor is external, if a subagent has no verifiable parent, or if depth exceeds 16.
- **Fail-closed on unreadable state**: if any backing store (guests, origins, external agent origins, Inbox, reporters, to-dos, task plans, custody, A2A launches, or schedule) cannot be read, the call is refused.

## Threat Model and Security Boundaries

| Threat | Mitigation |
| --- | --- |
| Same-origin credential theft (`localStorage`, cookies, Hub APIs) | Published sites and pre-publish previews are served exclusively on `artifacts.public_origin`, checked at startup to reject same-host and parent/child overlaps with all protected Hub origins. Admin and web-shell cookies use `__Host-` host-only semantics. |
| Cross-page interference in path mode | Not a security boundary, by design: every page on a hub is made by its one owner or the owner's Agents, and visitors only view what the owner shares. Pages share the publishing origin (`CSP: sandbox` with `allow-same-origin`), so one page's script could technically read another page's browser storage or call its `__state` routes. The injected page runtime prefixes browser-storage names per page only so pages do not overwrite each other. CSP fetch/script/connect/form directives stay scoped to `<public_origin>/s/<token>/`. |
| Owner sign-in on pages and cross-site requests | The owner cookie is `HttpOnly`, `Secure`, `SameSite=Lax`, host-only (`__Host-` prefix); shared links never carry it; one-time claim codes last 60 seconds, are used once, are consumed only by a real top-level navigation and end in a `303` to a clean URL; codes, cookies, keys and values never reach the request log (`/s/<capability>`, hidden query). Every `__state` request carries `X-Persona-State: 1`, every write's `Origin` must be the publishing origin, `__state` sends no CORS headers, and `X-Frame-Options: DENY` stays. Removing a device or "sign out of all pages" ends its page sessions at the next request. |
| Unattended or prompt-injected publication / privilege escalation (assistant or Agent sessions) | Agent sessions run arbitrary tools and read untrusted repositories/web pages, so prompt injection is assumed. Defenses: (1) mandatory owner preview and confirmation card clearly identifying `"Drafted by Agent session X on computer Y"`, hard-blocked from `agent.delegate`; (2) publishing a draft, restoring a version, republishing, turning auto-update on, widening the network level, and enabling downloads are strictly **human-only** (accepted only from a live interactive owner device credential or direct owner answer to a Hub-tracked confirmation card, with no bus RPC); (3) secret scanning and conservative network/download defaults; (4) fail-closed external-origin exclusions blocking Inbox, Lark `/agent`, guest, and extension-initiated sessions and their subagents. Taking down an active page (`artifacts.unpublish`, `web_publish` `action: "unpublish"`) only reduces public exposure and is permitted only for interactive owner assistant conversations that most recently published that exact page (`source_kind = "assistant_tool"`, matching owner, manager, machine, and conversation); it records `revoked_by_kind = "assistant"` and an `assistant_revoke` audit row, and the owner can republish at any time. |
| TOCTOU tampering between preview and confirmation | Confirmation binds `expected_revision` and `content_sha256` (covering sorted manifest, `network_level`, and `allow_downloads`). Any change fails closed with `409 draft_changed` and invalidates old preview tokens. |
| Unintended auto-update escalation or secret leaks | Auto-update commits only when enabled by the owner, active and unexpired, invoked interactively from the exact originating `(manager, source_kind, machine, session)`, without widening `network_level` or enabling `allow_downloads`, and with zero secret-scan findings. Any violation falls back to owner confirmation; every auto-update records a version, and rollback disables auto-update. |
| Cross-owner access & admin link exposure | Single-user hubs (no `owner_subjects`) require no owner enrollment while still rejecting machine/manager credentials; registered hubs isolate sites and drafts per `owner_subject` and bind assistant drafts via `manager_owner_bindings` (automatically binding the built-in `assistant` manager on single-owner hubs with only the built-in manager unless explicitly unbound by an administrator). Hub Admin sees only tokenless inventory and has global pause, audited force-offline, and audited permanent-deletion controls. |
| Stale cache, existence oracle, and token logging | Uniform `404` across unknown, malformed, expired, revoked, permanently deleted, and globally paused states; `Cache-Control: no-store` on all responses; 256-bit tokens masked as `<capability>` in request logs and panic recovery. |
| Archive traversal, zip bombs, and quota exhaustion | Strict relative-path validation, symlink/special-file rejection, extension-to-MIME allowlist, credential filename filtering, bounded streaming zip extraction, per-owner/hub quotas, and IPv6 `/64` + token rate limiting on HTML opens (excluding subresources from the page-open bucket). |

## Permanent Deletion API

Revoking a published page (`DELETE /api/v1/artifacts/{id}` for owners, `POST /api/v1/admin/artifacts/{id}/revoke` for Hub Admin) takes the page offline (`status = "revoked"`) while keeping its metadata and version history so the owner can republish it with a fresh link. Permanent deletion is a separate, explicit, irreversible action available **only for pages that are already in `revoked` status**.

### Owner permanent delete

- **Endpoint**: `POST /api/v1/artifacts/{id}/permanent-delete`
- **Auth**: Live interactive human owner device bearer token (`Authorization: Bearer <device-token>`, center Hub only). Refuses master, node/link, manager, assistant, extension, watch, scoped, read-only, and pair credentials (`403 human_owner_required`); an interactive device that is not enrolled and can't be enrolled automatically gets `403 owner_enrollment_required` ("Owner devices (#27892)" above). No bus RPC exists.
- **Request body** (`Content-Type: application/json`):
  ```json
  {
    "expected_revision": 4
  }
  ```
  - `expected_revision` (integer, required, `>= 1`): must match the artifact's current `revision`.
- **Success response** (`200 OK`, `Cache-Control: no-store`):
  ```json
  {
    "artifact_id": "art_0123456789abcdef",
    "deleted": true,
    "audit_id": "42"
  }
  ```

### Hub Admin permanent delete

- **Endpoint**: `POST /api/v1/admin/artifacts/{id}/permanent-delete`
- **Auth**: Hub Admin session cookie (`__Host-persona_admin`) + `X-Persona-CSRF` header + same-origin checks (center Hub only; member hubs return `409 member_hub`).
- **Request body** (`Content-Type: application/json`):
  ```json
  {
    "expected_revision": 4,
    "reason": "Retention cleanup after takedown"
  }
  ```
  - `expected_revision` (integer, required, `>= 1`): must match the artifact's current `revision`. (`POST /api/v1/admin/artifacts/{id}/revoke` also returns the post-revoke `revision` in its JSON response so administrators can chain force-offline and permanent deletion cleanly.)
  - `reason` (string, required, trimmed length 1–500): recorded in `published_artifact_audit` and sent to the page's owner.
- **Success response** (`200 OK`, `Cache-Control: no-store`):
  ```json
  {
    "artifact_id": "art_0123456789abcdef",
    "deleted": true,
    "reason": "Retention cleanup after takedown",
    "audit_id": "43",
    "notified_credentials": 2
  }
  ```
- **Owner notification**: following the Hub Admin share-revocation pattern (`notifyShareRevokedByAdmin` in `server/internal/hub/publicshare/sharing_admin_assistant.go`), the center Hub sends a high-priority (`P0` alert) push and WebSocket/Web Push notification (`kind: "artifact_deleted_by_admin"`, `artifact_id`) exclusively to active credentials belonging to the page's owner (`OwnerSubjectActiveCredentials` on registered hubs; active interactive human device credentials on single-user hubs).

### Atomicity, uniform 404, GC, and audit guarantees

- **Single atomic transaction**: locks pending drafts targeting `{id}` and the `published_artifacts` row, verifies existence, `revision == expected_revision`, and `status == "revoked"`, transitions any pending drafts with `target_artifact_id = {id}` to `withdrawn` (emitting `EventArtifactDraftSettled` to their manager after commit), deletes all `published_artifact_previews` for the artifact and those withdrawn drafts, deletes all rows in `published_artifact_versions` for `{id}`, deletes the `published_artifacts` row, and writes one minimal row to `published_artifact_audit`.
- **No republish or re-target**: after commit, `POST /api/v1/artifacts/{id}/republish`, `POST /api/v1/artifact-drafts` with `target_artifact_id = {id}`, and any previously pending draft targeting `{id}` cannot recreate or republish `{id}`.
- **Uniform 404 (no existence oracle)**: every access path after permanent deletion — public share URLs (`/s/<token>/...`), preview URLs (`/p/<preview_token>/...` for both the artifact and revoked drafts), owner endpoints (`GET /api/v1/artifacts/{id}`, `/link`, `/versions`, `POST /preview-token`, `PATCH`, `DELETE`, `POST /republish`, `POST /restore`, `POST /permanent-delete`, `POST /api/v1/artifact-drafts` targeting `{id}`), and admin endpoints (`POST /api/v1/admin/artifacts/{id}/revoke`, `POST /api/v1/admin/artifacts/{id}/permanent-delete`) — returns the same `404` status, headers, body, and database lookup path as an ID or token that never existed. Both owner (`GET /api/v1/artifacts`) and admin (`GET /api/v1/admin/artifacts`) listings omit deleted artifacts completely.
- **Garbage collection**: deleting the artifact and its version manifests drops all blob references held exclusively by that artifact (and by its withdrawn pending drafts), allowing `SweepArtifactGarbage` to remove unreferenced rows from `published_artifact_blobs` and their files from disk past the grace window while preserving blobs still shared by other sites or active pending drafts.
- **Minimal audit trail**: `published_artifact_audit` stores only `issuer`, `artifact_id`, `action` (`"owner_permanent_delete"` or `"admin_permanent_delete"`), actor (`"owner:<owner_subject>[/<credential_id>]"` or admin session ID hash), `reason` (`""` for owner deletions; mandatory trimmed reason for admin deletions), and `created_at`. No page title, HTML/body content, file names, or URLs are recorded.

### Error codes

Every error response includes `Cache-Control: no-store` and JSON `{"error": "<localized message>", "code": "<code>"}`:

| HTTP status | `code` | Scope | Meaning |
| --- | --- | --- | --- |
| `400` | `invalid_request` | Owner & Admin | Malformed JSON body or missing/`<= 0` `expected_revision` |
| `400` | `reason_required` | Admin | Blank `reason` or `reason` longer than 500 characters |
| `401` | `login_required` | Admin | Missing or expired Hub Admin session |
| `403` | `human_owner_required` | Owner | Non-human, non-interactive, or revoked credential, or member hub |
| `403` | `owner_enrollment_required` | Owner | Interactive owner device not enrolled under an owner of this hub and not enrollable here (two or more owners, or bound by another enrolling authority); single-owner hubs enroll it on first use |
| `403` | `csrf` | Admin | Missing or invalid CSRF header or cross-origin write |
| `404` | `not_found` | Owner & Admin | Artifact does not exist, belongs to another owner, or was already permanently deleted |
| `409` | `member_hub` | Admin | Request sent to a member hub rather than the center Hub |
| `409` | `revision_conflict` | Owner & Admin | Stale `expected_revision` (including concurrent edits or republishing) |
| `409` | `not_active` | Owner | Target artifact is revoked or expired and cannot be updated in place (republish first to mint a new link) |
| `409` | `not_revoked` | Owner & Admin | Artifact is not currently in `revoked` status (take it offline first) |
| `500` / `503` | `unavailable` | Owner & Admin | Store unavailable or internal error |
