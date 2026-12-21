# Agent session sharing

This contract applies to web, Android and Apple clients. Sharing is a manager-owned,
read-only publication of sanitized, sealed logical messages. It is not a terminal
subscription, a transcript download, or an alternate login credential.

## Deployment and transport

Conversation and Agent session share links work out of the box on a hub with an
internet-reachable address (#26752). When no separate sharing address is set,
the hub uses its own public address (`public_url` or `public.advertise`, or an
online entry hub's public address when the primary hub sits behind a private
network) and serves `/share/{token}`, `/share-assets/…`, and the anonymous
`GET /api/public/agent-shares/{token}` route alongside the authenticated app.
Published web pages (`artifacts.public_origin`, arbitrary owner HTML) keep
their separate origin requirement and are not affected by this default.

A separate sharing address (`sharing.public_origin` in `hub.json`, or set from
the app below) is optional hardening. When a separate host or port is
configured, the hub serves only `/share/{token}`, `/share-assets/…`, favicons,
review share routes, and the exact public GET API on that host; every other
path returns 404, including the application shell, admin, health, pairing,
WebSocket, manifests and workers. In both same-origin and separate-origin
modes, the independent viewer (`public-share/index.html` plus its isolated
`share-assets/` bundle) runs with zero main-app scripts, strict CSP,
`noindex`/`noarchive`/`nofollow`, `no-referrer`, `no-store`, `X-Frame-Options:
DENY`, and no app credentials or cookies needed or forwarded; invalid share
paths return 404 with those same headers and never fall through to the app
shell. The web service worker passes `/share`, `/share/`, `/share-assets/`,
and `/api/` directly to the network without intercepting them.

Both HTTP and HTTPS are supported; HTTPS is preferred when choosing a default
and recommended overall. Any configured origin must have no userinfo, path,
query, fragment, or invalid port, and links never use unvalidated request Host
or forwarded headers. A missing independent build fails closed and is not
replaced with the app shell; creation is unavailable until the hub hands an
origin to the manager. When a hub is reached through a paired entry hub, the
primary hub advertises its active sharing origin and isolation mode in its
mesh record so the entry hub serves the public viewer and forwards the
credential-stripped public share API back to the primary hub.

### Sharing site set in the app (#26515, #26752)

When `hub.json` has no `sharing.public_origin`, the hub defaults to its own
internet-reachable address (`source: "default"`) and needs no setup step. If
the hub is configured only with private-network addresses (so outsiders could
not open a link), `GET /api/v1/sharing/site` reports `origin: ""`,
`ready: false`, `private_network: true`, and the Share dialog and Settings ›
Hub › Sharing links explain plainly that sharing needs an internet address and
offer a one-click button to use the public browser address when the owner
opened Persona through a reverse proxy.

The owner of a single-owner hub can also set an optional separate sharing
address (or clear it to return to the hub's default address) in one step from
Settings › Hub › Sharing links (`GET`/`PUT /api/v1/sharing/site`,
`server/internal/hub/publicshare/sharing_site.go`). The hub accepts what a person types (a
missing `https://`, one trailing slash), holds it to `canonicalShareOrigin`,
and refuses private/local addresses (`site_private_address`), origins that
conflict with published pages, previews, or the sandbox origin
(`site_conflict`), and any origin in private network mode
(`site_private_network`). The value is stored in Postgres (settings
`sharing_site`, with `same_origin`, who set it, and when), takes effect at
once (the dispatcher reads it per request, managers receive it immediately,
and entry hubs receive it via mesh records) and is read again at start, where
one that no longer passes the checks is ignored and logged. `hub.json` wins
when it sets an origin (`source: "config"`, read-only in the app). Who may set
it: a full device credential on a primary hub with at most one owner subject
that is, or by this request becomes (first-share enrollment below), the sole
owner's. Otherwise `403` with `site_needs_admin`, `site_member_hub`,
`site_config` or `site_private_network`.

`GET` answers `{origin,default_origin?,source,ready,http,private_network?,can_edit,reason?}`:
`source` is `"config"`, `"settings"`, `"default"`, or `""`; `ready` is true
when an origin is in force and the public viewer is installed; `http` is true
when links travel without encryption; `private_network` is true when no
internet-reachable address is available; `reason` says why `can_edit` is false.

### Independent HTTP ingress

For an unprivileged separate port without changing the hub's socket-activation
configuration, run the standalone public-only ingress from the installed binary:

```sh
personad share-http --listen :18081 \
  --upstream http://127.0.0.1:18080 \
  --public-origin http://share.example.test:18081 \
  --hub-config <private hub configuration>
```

Choose unused ports from the deployment's own configuration, not these examples.
Set `sharing.public_origin` to the same public origin. The hub loads it at startup;
`admin/reload` does not update sharing. When an existing automatic release process
is in use, wait for its normal release and verify the serving configuration before
starting the ingress. Do not restart, switch or redeploy the hub solely to open the
sharing port without separate authorization. A URL change by itself is not proof
that the running process has loaded it.

This command starts no hub, manager, runtime or database. It accepts only an
explicit HTTP origin with an unprivileged port and a literal-loopback HTTP upstream.
It rejects unexpected Host, nonpublic/encoded/absolute paths, bodies, upgrades and
non-GET methods before contacting the hub. The upstream Host is fixed to the
sharing authority, client credentials and forwarded headers are removed, and
upstream cookies, redirects, login challenges and compressed/oversized bodies fail
closed. Every response has the restrictive sharing headers; request paths and
capabilities are never logged. Only the viewer, isolated `.js`/`.css` assets and
exact anonymous capability API are eligible.

The ingress bounds accepted connections (64), simultaneous relays (16), request
and response headers (16 KiB), upstream requests (10 seconds) and fully buffered
responses (1 MiB). The upstream retains its own capability and token/IP limits.
The private Unix-owned mode0600 configuration must also contain
`sharing.ingress_key`: 32 independently random bytes encoded as 64 hexadecimal
characters, never copied into command arguments, URLs, logs or client state.
Configure the key and origin before the hub's normal configuration lifecycle;
this ingress reads the existing file without starting another hub.

The ingress MAC binds its actual TCP peer IP, timestamp and exact GET authority,
path and query. Only the exact anonymous capability API arriving on literal
loopback verifies that proof, within 30 seconds, and uses its canonical IP for the
existing IPv4 / IPv6 /64 budget. The key grants no account, management or content
access; the publication capability and ownership checks remain mandatory. Client
forwarding/proof headers are removed before the ingress creates its own proof.
No general X-Forwarded-For or proxy-protocol trust is enabled. The original direct
public ingress still budgets its actual peer when no authenticated proof exists.

Before opening its listener, the command makes one bounded anonymous probe and
requires the hub's proof acknowledgement. A legacy, unconfigured or wrongly keyed
upstream cannot open the sharing listener. Losing acknowledgement on an API
response blocks subsequent anonymous relays until the separate ingress service is
started again after verification; it never falls back to one shared loopback
budget. The acknowledgement and proof are never returned to readers. This
restores IP isolation, not a guarantee against distributed load; all resource and
per-token bounds remain in force.

Run it under a separate user service for persistence. Stop that service to close
only the sharing port; it never signals or changes the upstream hub. Removing the
sharing origin also requires the hub's normal configuration lifecycle. Use the
same origin again for existing links: their origin cannot be reconstructed or
retargeted from tokenless metadata. Check anonymous HTTP behavior at the configured
origin; local browser checks do not prove external-network reachability.

HTTP preview responses include `requires_insecure_transport_ack:true` and a
localized `transport_warning`: the bearer link and selected content cross the
network without encryption and may be obtained by a network observer. Creation
and widening require `acknowledgement.insecure_transport:true` on HTTP, in addition
to sensitivity confirmation. HTTPS previews return false and no transport warning.

All sharing responses, errors included, use no-store, nosniff, no-referrer,
noindex/noarchive, a strict self-only script/style/connect CSP, no workers, no
framing, no form submission, and same-origin resource policy. The sharing relay
has a positive response-header allowlist: managers cannot set cookies, redirect,
challenge for login, or supply arbitrary response headers. Public pages and APIs
never inherit app cookies, bearer credentials, manager selectors, or operation
receipts. Deployment proxy/access logs must mask both capability-bearing paths;
application logs mask them too and suppress sharing panic payloads.

## Trusted ownership

Owner identity is the pair of enrolling authority and random subject UUID, not a
device name, GitHub login, native role, session creator label, or first share.
The closed administrative API requires its existing persisted administrator
session, access scope, JSON write checks and `X-Persona-CSRF` protection.

| Administrative request | JSON fields / result |
| --- | --- |
| `GET /api/v1/admin/owner-subjects` | `{subjects:[{owner_subject,label,revision}]}` |
| `GET /api/v1/admin/owner-subjects/overview` | `{subjects:[{owner_subject,label,revision,devices,sessions,shares}],managers:[{id,name,online,sharing_capable,owner_subject,owner_label?,binding_revision,bound_at?,auto_bound?}],enrollment_audits?,attribution_audits?,inventory_partial?}`; batch overview across Hub DB and connected sharing-capable managers; devices carry optional `auto_enrolled`/`approved_by_device_name`, sessions carry optional `attribution_actor_kind`/`attribution_device_name`, audit feeds stay bounded without raw admin hashes, and share entries carry `target_kind`, `revision`, status and expiry metadata only, never bodies, tokens or token hashes |
| `POST /api/v1/admin/owner-subjects` | `{label,reason}` → 201 `{owner_subject,revision,label}` |
| `PUT /api/v1/admin/owner-subjects/{subject}` | `{label,expected_revision,reason}` → `{owner_subject,label,revision}`; advances revision and records an append-only `subject_renamed` audit entry |
| `GET /api/v1/admin/managers/{id}/owner` | `{manager_id,owner_subject:null or UUID,binding_revision,bound_at?}` (see [assistant-sharing.md](assistant-sharing.md)) |
| `PUT /api/v1/admin/managers/{id}/owner` | `{owner_subject,expected_revision,reason}` → audited manager-owner binding |
| `DELETE /api/v1/admin/managers/{id}/owner` | `{expected_revision,reason}` → audited manager unbind |
| `DELETE /api/v1/admin/shares/{share_id}` | `{manager_id?,expected_revision,reason}` (non-empty `reason` required) → `{share_id,revision,status:"revoked",target_kind,owner_subject,manager_id,audit_id,notified_credentials}`; revokes any active Agent or assistant share, records `share_revocation_audit`, and notifies the link owner without exposing shared bodies or link secrets |
| `GET /api/v1/admin/devices/{credential_id}/owner` | `{credential_id,owner_subject:null or UUID,binding_revision,revoked}` |
| `PUT /api/v1/admin/devices/{credential_id}/owner` | `{owner_subject,expected_revision,reason}` → binding |
| `DELETE /api/v1/admin/devices/{credential_id}/owner` | `{expected_revision,reason}` → retired binding; credential revoked atomically |
| `GET /api/v1/admin/sessions?machine_id={mid}&q={query}&limit={n}` | `{machine?,sessions:[{machine_id,machine_name,session_id,title,agent?,status?,cwd?,updated_at?,owner_subject,owner_label?,owner_revision,attributed_at?,attribution_actor_kind?,attribution_device_name?,claim_candidate_subject?,claim_candidate_label?,claim_recorded_at?}],total,inventory_partial?}`; single batch ownership and pending-claim candidate lookup per manager |
| `GET /api/v1/admin/sessions/{mid}/{sid}/ownership-inspection` | `{verification_id,verification_version,incarnation,owner_subject,owner_revision,source_kind,complete,message_count,preview,expires_at}` |
| `POST /api/v1/admin/sessions/{mid}/{sid}/owner` | `{verification_id,verification_version,owner_subject,expected_owner_revision:0,confirmed:true,reason}` → `{owner_subject,owner_revision,incarnation,audit_id}` |

Only an existing, live, ordinary full-role device credential may be enrolled.
Master, pairing, answer-only, Link, peer and extension credentials cannot enroll.
Initial binding revision is zero. Reassignment is not supported; identical
confirmation is an audited no-op. Withdrawal retains the binding and advances its
revision. Every existing SQL credential-revocation path retires its binding.
Replacement during token exchange never inherits the replaced credential's subject.
Multiple explicitly enrolled credentials can share a subject; revoking one does
not revoke the subject's publications or the other credentials.

### Single-owner QR browser auto-enrollment

On a primary hub with **exactly one** verified `owner_subject`, when an actively
enrolled ordinary `full` device approves a browser sign-in via QR
(`POST /api/v1/auth/browser-login/approve`) and the browser completes the two-digit
confirmation (`POST /api/v1/auth/browser-login/confirm`), the hub atomically enrolls
the newly issued `kind: web`, `role: full` credential to that same sole
`owner_subject` (`AutoEnrollSingleOwnerBrowserDevice` in
`server/internal/db/owner_subjects.go`):

- **Strict gating**: runs only after the two-digit confirmation succeeds and live
  `approver` verification passes, and before `replaceDeviceToken` revokes any prior
  web credential named in `replaces`. It never runs on `/approve`, on wrong-code
  voids, on denied or revoked approvers, on member hubs, on zero-owner hubs, on
  multi-owner hubs, or when the approving device is unenrolled or non-ordinary.
  Unenrolled approvers never inherit enrollment from `replaces`.
- **Race safety**: acquires `LOCK TABLE owner_subjects IN SHARE MODE` followed by
  deterministic-order `device_tokens` row locks (`FOR SHARE` on the approver,
  `FOR UPDATE` on the new web credential), re-verifies sole ownership and live
  enrollment inside the transaction, and uses `ON CONFLICT (credential_id) DO NOTHING`
  so concurrent owner creation, approver withdrawal, or confirmation retries cannot
  race or duplicate audit rows.
- **Audit trail**: records an append-only `owner_enrollment_audit` row with
  `action = 'auto_enrolled'`, `administrator = 'system:auto'`,
  `approving_credential_id`, and a sanitized reason naming the approving device.
  Hub Admin surfaces automatic enrollment provenance on both **Devices** and
  **Sharing** (`auto_enrolled`, `approved_by_device_name`, and the audit feed).

### Single-owner first-share enrollment (#26515)

The owner of a single-owner hub shares from their own devices on first use, with no
Hub Admin visit. When a sharing management request (or `PUT /api/v1/sharing/site`)
on a primary hub comes from a live ordinary `full` credential that is not bound,
the hub calls `AutoEnrollFirstShareDevice` (`server/internal/db/owner_subjects.go`)
and admits the request again:

- **Zero owner subjects** (a fresh install): it creates the first owner subject with
  a default name in the request's language (`sharing.default_owner_name`, "Owner"
  in English; renamed in Hub Admin › Sharing) and binds the credential to it.
- **Exactly one owner subject**: it binds the credential to that owner.
- **Two or more owner subjects**: nothing; the request is refused with
  `owner_enrollment_required` as before, and an administrator approves each new
  device in Hub Admin › Devices. Member hubs never enroll locally.

Revoked, answer-only, Link, peer, extension, pairing, master and manager credentials,
and credentials already bound (also retired bindings or bindings under another
authority) are left alone. The transaction locks `owner_subjects` first (`SHARE ROW
EXCLUSIVE` when it creates the first subject, so concurrent first shares create one
owner; `SHARE` otherwise, so a concurrent `CreateOwnerSubject` cannot turn the hub
multi-owner mid-enrollment), then the `device_tokens` row, then inserts the binding.
Both writes are append-only `owner_enrollment_audit` rows by `system:auto`
(`subject_created`, `auto_enrolled` with an empty approving credential and a reason
naming the device), shown as automatic enrollment in Hub Admin. To require approval
for every new device, an administrator adds a second owner subject; owner subjects are
never deleted, so the hub stays multi-owner from then on.

Owner artifact endpoints (Published pages) enroll the same way on a single-owner hub through
`AutoEnrollArtifactOwnerDevice`, which shares this transaction, its locks and its audit, binds only live
interactive owner devices and never creates an owner (`docs/server/web-publishing.md`, "Owner devices (#27892)").

Owner subjects can be created and renamed (with `expected_revision` and an audit
reason), but **retirement and merging of owner subjects are intentionally not
supported**. Every subject UUID is an immutable audit and BOLA isolation anchor
referenced by `owner_bindings`, `owner_enrollment_audit`, `session_share_ownership`,
`session_attribution_audit`, and `agent_shares` across independent manager
databases. Retiring a subject would require cascading revocation semantics across
distributed managers, and merging subjects would rewrite immutable ownership
history or violate the non-merging invariant across enrolling authorities. To
stop a specific device from managing or creating shares, withdraw that device's
binding on Hub Admin › `Devices` (which atomically revokes its credential).

### Hub Admin sharing management

On the primary hub, Hub Admin provides two coordinated surfaces (member hubs
refuse mutations with `409 member_hub` and direct administrators to the primary
hub):

- **Hub Admin › `Devices`** (`web/src/admin/pages/Devices.tsx`): shows per-device
  sharing enrollment status (including `Auto-enrolled` provenance and approving
  device name for single-owner QR sign-ins), enrolls eligible full-access
  credentials, and withdraws enrollment (revoking the credential).
- **Hub Admin › `Sharing`** (`web/src/admin/pages/Sharing.tsx`):
  - **Sharing owners**: lists registered assistants with one-time owner binding
    controls (bind, change owner, unbind), lists every owner subject with its
    bound devices (active, revoked, and automatic QR enrollment provenance),
    attributed sessions (computer, title, and attribution provenance such as
    `Self-claimed`, `Confirmed by owner`, or `Claimed by admin`), tokenless
    sharing links for both Agent sessions and assistant conversations (status,
    kind, and expiry only), and a bounded **Recent audit activity** feed showing
    enrollment audits (including automatic QR enrollments) and session
    attribution audits (including owner self-claims). Provides create and audited
    rename dialogs, and allows administrators to revoke any active link after
    entering a mandatory reason (audited and delivered to the link owner without
    exposing link bodies or secrets; administrators cannot create, preview, or
    extend shares).
  - **Claim sessions**: lets administrators browse and search sessions by
    computer without hand-typing IDs, displays each session's title, recent
    activity, current owner status, and any Step 1 pending-claim candidate
    (`Pending confirmation: <owner>`), requires loading `ownership-inspection`
    (source type, completeness, message count, sanitized preview, and expiry
    countdown; pre-selecting any recorded candidate without bypassing review),
    and requires choosing an owner plus confirming in a dedicated
    confirmation dialog before calling `POST /api/v1/admin/sessions/{mid}/{sid}/owner`
    with an automatically populated audit `reason`. Failure responses (`409`
    for `inspection_changed`, `source_incomplete`, `source_unsupported`,
    `source_limit`, `source_changed`, `node_outdated`, `mesh_machine_unsupported`,
    `manager_unsupported`, `ownership_conflict`, and `authority_unavailable`;
    `503` for `machine_offline` and disconnected `authority_unavailable`) are
    surfaced in plain language without relaxing preview or immutability checks.

Members refuse local enrollment and attribution. App management travels through
the existing member-to-center boundary; only the center produces trusted caller
context. Owner identities are not silently merged or imported after center changes.
Management admission reads live credential/binding rows, not the 30-second auth
cache, and holds the credential's shared Postgres row lock through the bounded
relay. Revocation takes the conflicting write lock. An operation completed before
committed revocation wins; already delivered content cannot be recalled.

## Creation receipts and source capability

The authenticated hub captures the original human submission **before** adding
project or to-do context. Its trusted `Caller` and `Submission` travel in the
existing `devicewire.NodeCall` or `assistantwire.HTTPRequest` envelope; client
headers and arbitrary node parameters cannot install them. Ordinary background
manager calls are system calls and borrow no human owner.

## Delegated session attribution

Sessions delegated by an assistant (`agent_start` and `task_plan`) follow a
separate, fail-closed two-step trust model that covers both local manager calls
(`CallNode`, Path A) and hub-relayed calls (`device.call`, Path B). In every
delegated path, the first prompt is assistant-synthesized and is never written
to `share_submission_receipts` (`Submission` is always omitted).

### To-do linking separation and un-upgraded node compatibility

Upgraded nodes advertise optional capability `todo_creation_id.v1` alongside
`creation_receipt.v1`. On upgraded nodes, manager-assigned `todo_creation_id`
carries to-do auto-linking separately from opaque sharing `creation_id` and
`incarnation`, and untrusted callers cannot supply or forge `todo_creation_id`,
`creation_id`, `incarnation`, `share_mode`, or `share_delegation`.

Un-upgraded nodes that do not advertise `todo_creation_id.v1` retain legacy
to-do auto-linking (`creation_id=todo_*` and `incarnation=start_*`) on both
Path A and Path B, skip delegated sharing verification, record no pending-claim
candidate, and receive no direct ownership.

### Step 1: Pending-claim candidates and owner self-confirmation

A newly created delegated session (`resume_session_id == ""`, excluding resumed,
imported, forked, or discovered sessions) on a `todo_creation_id.v1`-capable
node receives a **pending-claim candidate** (`session_share_claim_candidates`,
never direct `session_share_ownership`) only when all of the following hold:

- The center hub live-admitted (`AdmitOwner`) an enrolled full-role device on
  the current human message (`POST /api/v1/sessions/{mid}/{sid}/messages`) or
  conversation start (`POST /api/v1/assistant/conversations` via a one-time
  `ShareTurnStartProof` consumed by `sharing.bind_conversation_turn`), minting
  a 30-minute bounded-use `share_delegation_turns` token bound to
  `(manager_id, conversation_machine_id, conversation_session_id, client_msg_id)`.
  Any non-delivered message revokes its token immediately.
- Live turn verification (`server/internal/assistant/sharedelegation/turn.go`)
  confirms the conversation is user-opened, is not unattended (checked before
  and after fetching the latest turn), and every non-tool-result user item in
  the turn is a hub-vouched submission from the same enrolled owner with no
  external, relayed, injected, task, or wake items.
- The center hub re-verifies the token live at dispatch time
  (`sharing.verify_delegation`), checking TTL, use limit, `device_tokens FOR
  SHARE` non-revocation, and active `owner_bindings`.

The following delegated starts **never** record a pending-claim candidate and
remain `ownership_unbound` (administrator attribution only):

- Relayed turns delivered via `conversation_send` (for example, a main
  conversation relaying work to a supervisor conversation); turn tokens are not
  forwarded across relay chains.
- Unattended turns: scheduled tasks, patrols, supervision rounds, `StartGrant`
  automatic starts, automatic retries, and continuations.
- Sticky "last human device" state (`OriginDeviceID` or prior turns).
- Turns containing external, injected, task, wake, or mixed-owner items.
- Resumed (`resume_session_id != ""`), forked, imported, or discovered sessions.
- Calls from unenrolled devices, on member hubs, or targeting un-upgraded nodes
  without `todo_creation_id.v1`.

Tool results inside a verified human turn (a prompt-injection surface) can at
most produce a Step 1 **candidate**, never direct ownership.

Only the matching enrolled candidate on the primary hub sees `"can_claim": true`
(with `"claim_kind": "candidate"`) in `GET /api/v1/sessions/{mid}/{sid}/share-catalog`.
Confirming ownership requires loading a sealed preview checkpoint
(`GET /api/v1/sessions/{mid}/{sid}/ownership-claim`, which enforces `Inspect: false`
strict incarnation matching) and explicitly submitting
`POST /api/v1/sessions/{mid}/{sid}/ownership-claim`. Confirmation enforces the same
write boundary as `POST /api/v1/agent-shares` (CSRF/Origin, bearer scope, single
`X-Persona-Manager`, and `409 member_hub` refusal on member hubs), live re-verifies
`issuer`, `owner_subject`, `assignment_generation`, device non-revocation, and
unchanged session incarnation, promotes the candidate atomically to immutable
`session_share_ownership`, and records an audit entry with
`actor_kind = 'candidate_device'`. Non-candidates receive `404`, and existing
ownership can never be overwritten.

### Single-owner self-claim of unattributed sessions

On a primary hub with **exactly one** verified `owner_subject`, that sole owner
can also self-claim an unattributed Agent session (for example, started from a
local CLI, Antigravity Desktop, or before device enrollment, with no pending-claim
candidate) directly in the Share dialog from any actively enrolled ordinary `full`
device, reusing the same sanitized preview-and-confirm `ownership-claim` flow:

- **Catalog advertisement**: `GET /api/v1/sessions/{mid}/{sid}/share-catalog`
  returns `can_share: false`, `reason: "ownership_unbound"`, `can_claim: true`,
  and `claim_kind: "single_owner"` only when the primary hub verified sole ownership
  for the admitted caller (`IsSoleOwnerSubject` in `server/internal/db/owner_subjects.go`).
  If the connected node lacks `share_projection.v1` (or `share_projection_agy.v1`
  for Antigravity sessions), `share-catalog` returns `reason: "node_outdated"`
  without `can_claim`.
- **Preview and safety parity**: `GET /api/v1/sessions/{mid}/{sid}/ownership-claim`
  enforces every safety check applied by Hub Admin claim—the machine must belong
  directly to this primary hub (mesh/derived machines fail with
  `409 mesh_machine_unsupported`), assistant conversations fail with
  `409 source_unsupported`, node capability and compatibility are verified
  (`409 node_outdated` / `409 manager_unsupported` / `503 machine_offline`),
  the session must exist and produce a complete sanitized preview (`Inspect: true`,
  matching Hub Admin inspection), and the 5-minute sealed checkpoint is bound to
  the caller's `(issuer, credential_id, binding_revision)`.
- **Race-safe confirmation and audit**: `POST /api/v1/sessions/{mid}/{sid}/ownership-claim`
  uses `AdmitOwnerWithSingleOwnerFence` (`server/internal/db/owner_subjects.go`)
  to hold `LOCK TABLE owner_subjects IN SHARE MODE` alongside `device_tokens FOR SHARE`
  across the bounded relay so a concurrent `CreateOwnerSubject` cannot race with
  confirmation. The manager re-verifies unchanged projection and incarnation,
  commits immutable `session_share_ownership` under the session advisory lock
  (`ConfirmOwnerSelfClaim` in `server/internal/db/session_share_claims.go`), and
  writes an append-only `session_attribution_audit` entry with
  `actor_kind = 'owner_self_claim'`, `reason = 'owner_self_claimed'`,
  `credential_id`, and `binding_revision`. Existing ownership is immutable
  (`409 ownership_conflict`).
- **Multi-owner hubs unchanged**: when two or more `owner_subjects` exist,
  `SingleOwnerSelfClaim` is never set; unattributed sessions without a Step 1
  candidate stay administrator-only (`404` on `/ownership-claim`, no `can_claim`
  on `/share-catalog`).

### Step 2: Owner-started task plan cards (direct ownership)

When an enrolled owner personally taps **Start** on a task plan card
(`POST /api/v1/task-plans/{id}/start`) on the primary hub:

- The center hub performs live `AdmitOwner` and attaches a request-scoped,
  one-time, plan-bound `SharePlanStartProof` (domain-separated from turn-start
  proofs).
- After persisting task to-do IDs for eligible new-session items, the manager
  checks `task_plan_share_origins` (failing closed on storage errors) and calls
  `sharing.issue_plan_grants` on the center hub.
- **Cross-owner protection**: if `task_plan_share_origins` recorded owner A and
  a different enrolled owner B taps Start, the plan still starts normally (`200`
  without a new `403`), receives no Step 2 grant and no Step 1 candidate, and
  remains `ownership_unbound` (administrator attribution only).
- **Unattended plan cards**: if no row exists in `task_plan_share_origins` (for
  example, a plan drafted during a patrol or supervision round), an enrolled
  owner personally tapping Start still receives Step 2 direct ownership grants.
- Each eligible item receives a one-time, 5-minute grant in
  `share_plan_start_grants` (`UNIQUE (manager_id, plan_id, task_index, todo_id)`)
  held strictly in manager memory. On first dispatch to a
  `todo_creation_id.v1`-capable node, Path A and Path B verify and atomically
  consume the grant on the center hub with live `device_tokens FOR SHARE` and
  `owner_bindings` checks, then write a direct ownership intent via
  `BeginSessionCreation` (`Submission = nil`).
- **Degradation without fallback**: if a Step 2 grant cannot be used—because it
  expired after 5 minutes (including items waiting behind a prerequisite,
  admission, or workspace gate), was lost when the manager restarted, was
  dropped after a first dispatch failure or retry, failed live revocation
  verification, or targeted an un-upgraded node—the session starts normally as
  `ownership_unbound` (administrator attribution only) and **never falls back
  to a Step 1 pending-claim candidate**.
- Direct `agent_start` dispatches, automatic plan starts, and `StartGrant`
  starts never use Step 2.

Sharing-authority handover follows the hub's trusted roster: its staged entries
and machines recorded as kept by their manager. Removing a kept machine from
hub.json does not remove its authority. The keeper/owner filter and live routing
generation validation still apply; reported-only machines and mesh-member-carried
(derived) machines receive no sharing authority on the primary hub. Calling
sharing routes for a mesh-member-carried machine fails closed with
`409 mesh_machine_unsupported` (rather than pretending the computer is offline
or unavailable) without leaking session existence to unauthorized callers.
This does not change the separate handover of actual machine configuration.

A computer that reaches the primary hub only through a mesh member ("entry hub")
can instead pair directly with the primary hub over an opaque HTTP `CONNECT`
raw-TLS link tunnel ([mesh.md](mesh.md) ("Link tunnel through a member"),
[link.md](../operations/link.md) ("Outbound proxy")). In that mode the computer
is a standard direct known computer on the primary hub: the primary hub issues
and verifies its `role=link` credential in real time, terminates the inner
pinned TLS session itself, issues `ShareAuthority`, and stores all session
ownership and claim records centrally. The entry hub accepts `CONNECT` only for
the primary hub's synthetic tunnel target, relays opaque TLS ciphertext over the
existing primary-dialed mesh link without opening an inbound port on the primary
hub, and cannot read or tamper with credentials or shared session content (a
substituted certificate fails `persona-link`'s `fp` pin check with
`pin_mismatch`). Deleting the computer on the primary hub immediately revokes
its link credential and retires its `ShareAuthority`, causing old public share
links to return 404.

The manager persists a creation intent and sends opaque creation/incarnation IDs
only to nodes advertising `creation_receipt.v1`. Terminal, asynchronous, runtime
launcher and engine-runtime start returns record those IDs in node state. The
manager decoder, database DTO, state SQL and load path retain them. A matching
**persisted** state receipt reconciles ownership independently of start-reply
arrival order; failed persistence leaves ownership unbound. Resume, import,
discovery, fork and copying never claim an existing session.

Managers advertise `agent_sharing.v1`; nodes advertise `share_projection.v1`,
`share_projection_agy.v1` (for the `agy-jsonl.v1` Antigravity CLI/Desktop adapter), and
`creation_receipt.v1`. Old peers remain connected but cannot publish unsupported
content. Source projection is `session.share_projection` with
`{session_id,incarnation,previous?}`; the trusted inspection variant can recover
an existing node incarnation without claiming it. Clients cannot supply file paths.

### Creation outcome diagnostics

Local `share_creation` lines contain only a JSON object with `session_id`, `step`
and an allowlisted `result`. UUID and bounded synthetic session IDs are accepted;
other identifiers become `invalid`, and a not-yet-known ID becomes `pending`.
Content, owner/credential identities, creation/incarnation IDs, capabilities,
paths, machine names and raw error strings are never included. These are local
logs, not public DTOs, permissions or new durable state.

| Step | What its result establishes |
| --- | --- |
| `manager_prepare` | The intent was created, or preparation skipped/failed because storage, caller, authority, resume or node capability did not qualify. Emitted after the start reply supplies its session ID. |
| `node_reply` | Returned creation identities match the manager's prepared identities, are missing, or differ. Values themselves are not logged. |
| `node_receipt` | The real node updated memory and invoked its persistence callback, lacked a callback, or skipped the receipt. |
| `node_notify` | The one-way write was sent without durable acknowledgement, lacked a peer, or failed. Existing reconnect/switch-state handling is preserved. |
| `manager_persist` | State arrived with/without both receipt fields, its database write committed, or storage/input failed. |

`sent_unacknowledged` is deliberately not called persisted. Likewise,
`committed_with_receipt` proves the state write succeeded, not that an unknown or
mismatched intent acquired ownership. Existing database reconciliation and catalog
ownership checks remain the authority. Counts may be obtained from these fixed
step/result codes; they never use session IDs as metric labels.

For a bounded synthetic reproduction, reduce only exact-session log lines to
step/result presence and counts. Do not publish its actual identifiers or inspect
unrelated conversation logs. Missing lines from an older node or unavailable log
stream are an observability limitation, not proof that a stage did not execute.

Supported complete sources:

- Native Claude JSONL, including runtime sessions such as Paseo that name a locally
  available Claude transcript. Branch evidence and complete records are retained.
- Codex append-only `event_msg`/`item_completed` rollout records with explicit
  task-start/task-complete boundaries. Duplicate `response_item` model context
  is never published.
- Antigravity CLI (`agy-<uuid>` and live panes resolved to a conversation UUID)
  and Antigravity Desktop (`desktop-agy-<uuid>`) untruncated JSONL logs
  (`agy-jsonl.v1`) at `<root>/brain/<uuid>/.system_generated/logs/transcript_full.jsonl`:
  - Root resolution stays isolated by session kind so both can coexist on one
    computer: `agy` CLI uses `$ANTIGRAVITY_CLI_CONFIG_DIR` or
    `~/.gemini/antigravity-cli` (plus multi-account roots discovered from live
    `agy` processes); Antigravity Desktop uses `$ANTIGRAVITY_APP_DATA_DIR`,
    `~/.gemini/antigravity`, or `~/.gemini/antigravity-ide`. Files are opened
    confined inside `brain/<uuid>` and must be regular files (no symlinks).
  - Completeness: `transcript_full.jsonl` retains full, untruncated steps across
    `CHECKPOINT` compaction. The clipped `transcript.jsonl` export (and any row
    carrying `truncated_fields`) is refused as `source_incomplete`; the mutable
    `conversations/<uuid>.db` database clears early steps in place on compaction
    and is never read. Very long tool outputs spilled to external
    `.system_generated/steps/<n>/output.txt` side files are outside the
    prefix-hashed JSONL and are omitted as `component_incomplete` (never read
    from side files or exposed as clipped notices, even with `show_tools` on).
  - Turn boundaries and tamper detection: a `PLANNER_RESPONSE` with
    `status:"DONE"`, non-empty content, and empty `tool_calls` closes an
    assistant turn. Parallel `GENERIC` results pair by
    `step_index - planner_step_index - 1` (out-of-order late arrivals are
    accepted only within the active, unclosed tool batch; gaps from canceled
    steps are never guessed; background wakes after a final answer open a
    separate assistant turn rather than merging into the prior turn). `thinking`,
    media, `CHECKPOINT`, and `SYSTEM_MESSAGE` rows are structurally excluded.
    Because the host binaries can rewrite or prune the log in place or append
    rewind branches with earlier `step_index` values, every refresh verifies
    source identity, size, prefix/partial hashes, and active branch digest;
    rewrites or prunes fail closed as `source_changed` and post-frontier rewinds
    fail closed as `branch_changed`, pausing `include_future` while preserving
    sealed history.
  - Provenance: native `USER_INPUT` (`source:"USER_EXPLICIT"`) cannot
    distinguish direct local typing from external RPC (`SendUserCascadeMessage`),
    peer/A2A delivery, assistant prompts, or `/compact`, so it is omitted as
    `unknown_provenance` (the same rule as Codex `UserMessage`). Human messages
    come exclusively from verified, delivered `share_submission_receipts`. As a
    result, for conversations typed directly in `agy` CLI or Antigravity Desktop
    outside Persona, a share includes the assistant's completed turns (and tool
    execution when `show_tools` is enabled) but not the locally typed prompts.
    Both `share-catalog` and `share-preview` show the exact messages and
    omission counts before link creation so there are no silent gaps.

Runtime Item-only streams without a complete native source/checkpoint are denied
as `source_unsupported`; this includes runtimes whose current bridge exports only
bounded display items. Codex `history_mutation` formats are denied until their
adapter can prove branch continuity. Any unrecognized non-complete projection
reason from a node is also normalized to `source_unsupported`.

**Assistant conversations remain refused on Agent-session sharing routes.**
Dedicated assistant-conversation sharing is served on its own routes and
documented in [assistant-sharing.md](assistant-sharing.md). Sessions identified
as assistant conversations (`proto.Session.Assistant == true`, including main,
direction/space, meeting, and ordinary assistant conversations) still fail
closed with `source_unsupported` across every Agent-sharing entry point on the
hub and manager (`share-catalog`, `share-preview` create/read,
`POST /api/v1/agent-shares`, `GET /api/v1/agent-shares/{share_id}`,
`PATCH /api/v1/agent-shares/{share_id}` including `include_future` refresh,
`ownership-claim`, admin `ownership-inspection`, and admin attribution), without
revealing more than the existing authorization and not-found rules allow; public
reads continue to return the uniform 404. As defense in depth, the node's
`session.share_projection` RPC also refuses identifiable assistant conversations
with `source_unsupported`.

An unknown user/peer origin is omitted, not
promoted from `role=user`. Native explicit human provenance and sanitized,
successfully delivered app-submission receipts are eligible. A receipt is not
proof of model consumption or an assistant-parent association. An asynchronous
initial-prompt registration alone leaves its submission delivery unknown; it is
omitted unless authoritative native provenance resolves it. No echo/timestamp
heuristic authorizes an ambiguous source row. Sessions whose selectable content
ends up empty after omissions are refused as `source_incomplete`, and empty
selections are rejected (`400 invalid_selection`) rather than creating an empty
share link.

Attribution seals a complete bounded source, binds administrator/source/
incarnation/assignment, and reopens and verifies the exact checkpoint before an
append-only attestation commits. Existing ownership is immutable. Replacement,
rewrite, changed authority, stale inspection or incomplete source returns 409.
This is an administrator's explicit ownership attestation, not inferred evidence.

## Selection and DTOs

All client IDs are opaque; RFC3339 timestamps are UTC. Public and editor IDs are
share-local, not native transcript, tool or catalog IDs. Integers are revisions,
not timestamps. Swift clients should model `Selection` as an enum with exactly
these mutually exclusive shapes, optional execution with a tagged enum, and
nullable cursors/reasons explicitly rather than as empty strings.

```text
Selection = {mode:"all"}
          | {mode:"from",from_message_id:string}
          | {mode:"individual",message_ids:string[]}

PublicMessage = {message_id,role:"user"|"assistant",text,execution?:Execution[]}
Execution = {kind:"text",text}
          | {kind:"tool",tool_id,name,arguments,results:{text}[]}
          | {kind:"agent",tool_id,text}

ShareMetadata = {
  share_id,revision,content_version,selection:{mode,count},
  include_future,show_tools,created_at,updated_at,expires_at,
  status:"active"|"revoked"|"expired",
  publication_status:"frozen"|"live"|"paused",pause_reason:string|null,public_url?:string
}
```

One selection unit is a genuine human input or a completed assistant turn's final
/latest text. Intermediate narration and proven tool associations are execution,
initially collapsed by clients. Tools-off removes the entire execution field,
including names, arguments, results and intermediate text. Thinking, attachments,
images, active cards and runtime identity metadata are structurally excluded.
Full allowed logical text is normalized and sanitized before display clipping;
credential assignments, bearer tokens, credential-bearing URLs and complete or
unterminated private-key blocks are redacted. Unknown prose can still be sensitive:
preview plus explicit sensitivity acknowledgement remains mandatory.

Native reply timestamps and trusted submission receipt times are used only to
interleave displayed conversation content. They never prove provenance or future
eligibility and are not public DTO fields. If an adapter omits timestamps, its
native order is retained and receipt input follows it; clock skew can also affect
cross-source ordering.

## Management API

Use an enrolled ordinary device bearer header, explicit `X-Persona-Manager`, JSON
writes, and same-origin browser metadata. No cookies, URL tokens, capability-token
login, conflicting query manager, or silent default-manager fallback. Session
routes also require that the named manager currently owns the machine.

| Request | Response |
| --- | --- |
| `GET /api/v1/sessions/{mid}/{sid}/share-catalog?limit=100` | `{can_share,reason,can_include_future,can_claim?,snapshot_id,snapshot_version,expires_at,complete,total_messages,omitted_messages,omissions,messages:[{message_id,role,text,selectable}],next_cursor}` |
| Catalog continuation with `snapshot_id`, `cursor`, `limit` | Same sealed complete catalog; all/from resolve against the complete catalog, not loaded pages |
| `GET /api/v1/sessions/{mid}/{sid}/ownership-claim?limit=100` | Candidate-only sealed preview checkpoint (`Inspect: false` strict incarnation match) → `{verification_id,verification_version,incarnation,source_kind,complete,message_count,preview,next_cursor,expires_at}` |
| `POST /api/v1/sessions/{mid}/{sid}/ownership-claim` | `{verification_id,verification_version,confirmed:true}` → `{owner_subject,owner_revision,incarnation,audit_id}`; primary hub only (`409 member_hub` on members), live re-checks device binding/revocation and session incarnation |
| `POST /api/v1/sessions/{mid}/{sid}/share-preview` | Exact proposed policy below → `{preview_id,expires_at,policy_version:1,selected_count,omitted_count,messages,next_cursor,requires_insecure_transport_ack,transport_warning}` |
| `GET /api/v1/sessions/{mid}/{sid}/share-preview/{preview_id}?cursor=&limit=100` | Same bound preview |
| `POST /api/v1/agent-shares` | Creation below → 201 `{share:ShareMetadata,public_url}` |
| `GET /api/v1/sharing/site` | The hub's own route, no manager header → `{origin,source,ready,http,can_edit,reason?}` ("Sharing site set in the app") |
| `PUT /api/v1/sharing/site` | `{origin}` (empty clears) → the same view; `400 site_invalid`, `site_same_as_app`, `site_conflict`; `403 site_needs_admin`, `site_member_hub`, `site_config`, `site_private_network` |
| `GET /api/v1/agent-shares?machine=&session_id=` | `{shares:ShareMetadata[]}` for the same owner subject across devices, with `public_url` on recoverable active shares |
| `GET /api/v1/agent-shares/{share_id}` | `{share,can_widen,reason}`, with `share.public_url` when recoverable |
| `GET /api/v1/agent-shares/{share_id}/messages?cursor=&limit=100` | `{revision,content_version,messages,next_cursor}` from sealed content, without reaching the node |
| `PATCH /api/v1/agent-shares/{share_id}` | Policy change below → `{share}`, with `share.public_url` when recoverable |
| `POST /api/v1/agent-shares/{share_id}/link` | Empty body or `{}` → 200 `{share,public_url,preserved_previous}`. Recovers the copyable link or issues the share's single additional link. |
| `DELETE /api/v1/agent-shares/{share_id}` | `{expected_revision}` → `{share_id,revision,status:"revoked"}` |

A denied catalog contains only `{can_share:false,reason,can_include_future:false,
can_claim?:true,messages:[]}`, no content or handles (`can_claim:true` is
returned only when `reason:"ownership_unbound"` and the calling enrolled device
matches the pending candidate on the primary hub). Capability reasons and sharing
failure codes distinguish why sharing is blocked so clients can show
plain-language guidance without collapsing every failure into "unavailable":

| Code | Typical HTTP status | Meaning |
| --- | --- | --- |
| `source_unsupported` | 409 (or denied catalog `reason`) | This kind of conversation cannot be shared, regardless of runtime or cause (unsupported source/bridge, assistant conversation, or unrecognized non-complete projection reason). |
| `source_incomplete` | 409 (or denied catalog `reason`) | Source history is incomplete, malformed, or lacks a complete checkpoint; presented in the same "can't be shared" class as `source_unsupported`. |
| `source_limit` | 409 (or denied catalog `reason`) | Source exceeds the sharing size or message budget. |
| `source_changed` | 409 | Source history changed while preparing inspection or projection. |
| `inspection_changed`, `ownership_conflict`, `member_hub` | 409 | Candidate confirmation or admin attribution failed because the sealed preview expired/changed, the session already has an immutable owner, or the request targeted a member hub. |
| `node_outdated` | 409 (or denied catalog `reason`) | Persona on the target computer is too old to implement `session.share_projection` (missing `share_projection.v1`, missing `share_projection_agy.v1` for an Antigravity session, legacy protocol, or RPC unknown-method error). |
| `machine_offline` | 503 (or denied catalog `reason`) | The target computer is offline, disconnected, restarting, or timed out while projecting the session. |
| `mesh_machine_unsupported` | 409 (or denied catalog `reason`) | The target computer is carried by a mesh member hub (derived machine), where sharing authority is not issued; re-pair it directly with the primary hub over the member link tunnel to enable sharing. |
| `manager_unsupported` | 409 (or denied catalog `reason`) | The connected manager lacks `agent_sharing.v1` or is too old for the node's sharing projection. |
| `authority_unavailable` | 409 / 503 (or denied catalog `reason`) | Sharing authority is stale/missing for a non-derived machine, or the responsible manager/store is unreachable. |
| `ownership_unbound`, `not_owner`, `owner_enrollment_required` | 403 / 409 (or denied catalog `reason`) | Ownership or device-enrollment preconditions are not met. |
| `share_link_unrecoverable` | 409 | The owner requested `/link` for a share that already has an additional link, and the stored capability could not be recovered. The request leaves both links in place. |

Reachability is checked before node capability so an offline computer reports
`machine_offline` rather than `node_outdated` or `source_unsupported`, and
missing `share_projection.v1` (or missing `share_projection_agy.v1` for an Antigravity
session) on a live computer reports `node_outdated`.
Clients must map structural codes only and never surface arbitrary upstream
error text. Public anonymous reads (`GET /api/public/agent-shares/{token}`)
continue to collapse non-rate-limit, non-`share_changed` failures to the
uniform 404.

Create preview:

```json
{"operation":"create","snapshot_id":"<opaque>","snapshot_version":"<opaque>","selection":{"mode":"all"},"include_future":false,"show_tools":false,"expires_in_days":3}
```

Creation uses that exact policy:

```json
{"client_request_id":"<UUID>","machine":"<opaque>","session_id":"<opaque>","snapshot_id":"<opaque>","snapshot_version":"<opaque>","selection":{"mode":"all"},"include_future":false,"show_tools":false,"expires_in_days":3,"acknowledgement":{"sensitive_content":true,"policy_version":1,"preview_id":"<opaque>","insecure_transport":true}}
```

An optional `"title"` (sanitized to one line of at most 200 characters) is the page's
heading: clients send the chat's name as they show it (the name Persona gave an Agent,
the user's rename), since the session the hub's node lists may carry the runtime's own
title (#27787). Without it the hub uses that listed title.

Future and tools default off; lifetime defaults to 3 days. Only 1, 3, 7 and 30 days
are accepted. Every later expiry is capped at creation plus 30 days. The capability
is canonical base64url of a 16-byte opaque roster routing handle plus a CSPRNG
32-byte secret (64 characters, 256 bits of secret entropy).
An identical committed creation replay returns 409 `creation_already_committed`
with tokenless metadata; a changed request under the same UUID returns 409
`idempotency_conflict`. After a lost creation response, check the owner list for
the share and its recoverable URL.

Update preview uses `operation:"update"`, `share_id`, `expected_revision`,
`expected_content_version`, proposed optional `include_future`, `show_tools`,
`expires_at`, and optionally all three catalog/selection replacement fields.
Omitted policy fields preserve existing values. Without replacement, omit all
catalog/selection fields; the server uses the sealed selections.

Safe PATCH narrowing needs only `expected_revision`, optional
`remove_message_ids` (editor IDs), `show_tools:false`, `include_future:false`, or
a shorter `expires_at`. It works without the source or current source authority.
Replacement, tools-on, future-on/reactivation, or expiry extension needs
`expected_content_version` and an exact matching preview acknowledgement.
`remove_message_ids` and selection replacement are mutually exclusive.
Policy changes advance revision; public content changes advance content version.
Revoked and expired capabilities cannot be revived.

### Recover or issue a link

The manager stores the SHA-256 hash of the complete original token in
`agent_shares.token_hash`. `secondary_token_hash` holds the hash of an optional
additional token on the same share. `token_sealed` holds the one copyable token
encrypted with AES-256-GCM using the manager's `secret.key`. The sealing registry
includes this column for manager key rotation. The manager uses the plaintext
transiently to issue or recover a link. Stored share headers, bodies, and logs
exclude plaintext tokens and URLs.

The enrolled owner can receive `public_url` from create, list, detail, update, and
`/link`. Recovery requires an active, unexpired share, a usable public origin,
and a decrypted token that matches one of the row's hashes and the current
routing handle. Other owner subjects, administrators, anonymous callers, and
system callers cannot recover a URL. Owner responses that carry a URL use
`Cache-Control: no-store`. Revocation clears `token_sealed` and disables both
links. Expired shares omit the URL and both links stop serving content.

`/link` requires current sharing authority. It returns a recoverable URL
idempotently, with `preserved_previous` set to whether an additional token exists.
Revoked or expired shares return `404 not_found`.
When recovery fails and `secondary_token_hash` is empty, including for a legacy
hash-only share, the server can issue one additional token. It stores the new
hash and ciphertext on that share, preserves the original hash, and returns
`preserved_previous:true`. Both tokens share the same policy, expiry, and
revocation lifecycle.

If recovery fails after an additional link was issued, `/link` returns
`409 share_link_unrecoverable` before changing either stored hash or the
ciphertext. Public reads use the hashes independently of the ciphertext.
A retired routing handle or lost sharing authority can still
prevent either link from resolving.

## Future publication and public read

The manager retains a durable incarnation, adapter version, opaque source/branch
identity, complete-record boundary, observed physical EOF, accepted-prefix hash,
partial-prefix evidence, submission sequence, first-seen identities, exclusions,
and enabled-window frontier. Every ingestion rehashes the accepted prefix even
when size/inode is unchanged. A row begun before enable-time EOF is old even if
its newline or final answer arrives later. Pending receipts/completions keep their
first-seen eligibility. Only finalized complete logical messages are appended.

Creation with future-on captures a fresh frontier separately from the historical
preview: content between snapshot and enable-time frontier is not silently added.
Reactivation similarly skips the disabled interval. Future-off freezes content.
Unverifiable continuity, rewind/rewrite, replacement or limits pause publication
and retain sealed history. A bounded durable scheduler visits up to 100 queued
shares per cycle, rotating by last ingestion time; ordinary cadence is 15 seconds,
not a latency guarantee under unavailable or slow nodes. It never changes Follow
state or opens an anonymous terminal subscription.

```http
GET /api/public/agent-shares/{token}?limit=100&cursor=<opaque>
```

```text
{revision,content_version,expires_at,publication_status,
 poll_after_seconds:15|30,target_kind:"assistant"|"agent",
 title?,agent?,agent_label?,model?,created_at?,total_messages?,open_at?,
 messages:PublicMessage[],next_cursor:string|null}
```

`target_kind` is authoritative for the viewer's speaker labels. It is always present
from current hubs; a sealed Agent share whose body predates the field (or whose
creation had no live session metadata) normalizes the empty value to `"agent"`, so a
metadata-less legacy Agent share is never rendered as the Persona assistant. Older
hubs that omit `target_kind` are treated by the web viewer as `agent` (fail safe to
the generic Agent word); absence of `agent` alone is not treated as evidence of an
assistant share. `agent_label` is the frozen header name (for an assistant share it
is the Persona brand when the snapshot has no custom name).

Public reads consume prepared Postgres content only. The token selects one original
manager routing identity, with no fan-out/default fallback. The manager hashes the
presented token, matches either stored hash, and scopes cursors to the presented
token's hash. Manager removal retires its handle permanently. Moving or
recreating a machine advances its assignment identity. Every successful public
response carries separate private authority
metadata in the bus envelope; the hub verifies it against the current authoritative
roster and removes it. Moving a machine back does not revive old capabilities.
Unknown/unavailable authority, invalid token, revoked or expired shares return the
same generic 404 before cursor details. Stale revision/content cursors return 409
`share_changed`. Cursor handles expire in five minutes, are reused for equivalent
positions, and have bounded retention.

The owner's messages (`role:"user"`) are shown as plain text, line breaks kept and
never read as Markdown, as the apps' chat bubbles show them: a command's `'*/.*'` or a
`1) … 2) …` list stays as typed (#27787). Replies are rendered from Markdown.
The catalog's `recent_messages` (the Share dialog's "Latest messages") carry each
message's first lines as written, cut at a line break near 240 characters, so a reply's
table or list still renders as one there.

The viewer uses escaped plain text and a separate emitted dependency graph without
authenticated bootstrap, PWA, telemetry or credential storage. Requests use
`credentials:"omit"`, `cache:"no-store"`, rejected redirects, one poll in flight,
15-second live or 30-second static validation, hidden-tab pause, stale-content
hiding before resume validation, local-expiry clearing, response fencing and
Retry-After/backoff. No token or shared content is persisted in the browser.

Budgets: 64 KiB write bodies; 1,000 explicit IDs; 20 active shares per subject per
manager store; 1,000 retained shares per subject. Quota counts use scalar indexed
state, and lists read only prepared metadata headers (32 KiB maximum per header),
never every retained publication body. The header, active flag and sealed body
commit together; each listed header is checked against current session ownership.
Complete source 16 MiB / 10,000
logical messages; complete component 1 MiB; displayed text 32 KiB after sanitizing;
public page 100 messages / 512 KiB; stored publication 16 MiB / 10,000 messages;
256 transient handles per actor/kind and 64 MiB transient actor data. Anonymous
admission is IP 60/min burst 20, token-hash 120/min burst 30, concurrency 32, with
bounded TTL limiter storage that evicts its least recently seen source rather
than refusing everyone. IPv6 sources count per /64; malformed capabilities spend
only the source budget. At most two owner-admitted management relays run at once
(others wait up to 3 seconds, then get 429 `busy`), preserving hub pool capacity.
Ownership checks within a share transaction reuse its connection, so readers
waiting for the writer fence never need an extra pool connection. Node projections
run outside that fence; commit compares revision, content version and frontier
hash. Committed creation retries and unchanged-future narrowing do not need a live
node. Limits fail closed; they are not hub-global owner
quotas across independent manager databases.

## Security verification checklist

Use synthetic sessions only. `spec/fixtures/agent-sharing.json` is the shared DTO
fixture; real database tests run through `dbtest.Main` against an isolated test
fixture, never the production database.

- OWASP API1/BOLA: two subjects cannot inspect, mutate or enumerate each other's
  shares; two explicitly enrolled devices of one subject can manage the same share.
- API2/authentication: live DB admission, every credential revocation path,
  cross-process admission lock, forged caller/submission, unbound legacy sessions.
- API3/property exposure: no native IDs, cookies, execution with tools off,
  hidden peer/child messages, thinking, attachments, credentials or private-key blocks.
- API4/resource use: source/component/body/page/storage/handle/owner quotas,
  limiter bursts, concurrency/deadlines and scheduler rotation.
- API5/function authorization: closed admin/CSRF boundary, ordinary enrolled device
  management only, exact anonymous exemption in direct and center dispatch.
- API6/sensitive flows: preview bound to policy/actor/incarnation/assignment/revisions,
  tokenless creation replay, encrypted owner-only recovery, one additional link
  per share, and no expiry/revoke revival.
- API8/configuration: independent HTTP or HTTPS origin, HTTP warning/ack, missing
  public build, strict CSP/security headers on success/error/panic, no app fallback.
- API9/inventory: explicit manager/node capabilities and honest source denials,
  consistent web/Android/Apple DTOs and opaque revision cursors.
- API10/unsafe upstream consumption: coherent complete source capture, rehash on
  same-length rewrite, partial EOF/first-seen frontiers, response-body bounds and
  positive relay-header policy. No arbitrary manager error text reaches public JSON.
- Delegated attribution threats: prompt injection through tool results or
  external items never grants direct ownership; unattended, relayed, retried,
  continued, `StartGrant`, resumed/forked, and sticky-cache turns receive
  neither candidate nor direct ownership; cross-owner candidate inspection and
  confirmation return `404` and cross-owner plan-card Start grants no ownership;
  turn tokens and plan-start grants enforce replay limits, TTL, domain
  separation, and live revocation; reserved parameters (`creation_id`,
  `incarnation`, `todo_creation_id`, `share_mode`, `share_delegation`) cannot be
  forged by clients or nodes; delegated first prompts never enter
  `share_submission_receipts`; member hubs refuse candidate confirmation and
  delegation grants; un-upgraded nodes keep legacy to-do auto-linking without
  claiming ownership.

Synthetic local tests are not evidence of a deployed commit, an installed client,
an anonymous production browser, or a delivered runtime prompt. Those checks
remain separate acceptance steps after local verification and merge.
