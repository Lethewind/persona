# Assistant conversation sharing

Persona assistant conversations can be published as public, read-only links while reusing
the independent public viewer (`web/public-share`), sharing origin, capability token
format, preview-then-confirm flow, expiry rules, and revocation pipeline defined in
[agent-sharing.md](agent-sharing.md).

Agent-session routes (`/api/v1/sessions/{mid}/{sid}/share-*` and `/api/v1/agent-shares*`)
continue to refuse assistant conversations with `source_unsupported`. Assistant
conversation sharing uses dedicated routes under `/api/v1/assistant-shares`.

## Conversation eligibility

Assistant conversation sharing does not refuse conversations by conversation role or
origin. Main, direction, ordinary, aside, derived (`spawned`), scheduled-task (`task`,
`weekly_review`), inbox, Lark `/agent`, extension, guest/meeting, and background
supervisor conversations all flow through the same catalog, preview, create, edit, and
revoke pipeline.

Two hard gates apply:

1. **Health space (`space == "health"`)**: refused in phase 1 with `409 source_unsupported`
   ("This kind of conversation can't be shared.").
2. **Content filter**: structural filtering determines what is publishable. If nothing
   publishable remains after filtering, catalog and preview return `empty_after_filter`
   with the list and counts of hidden categories, and link creation is refused. Empty
   links are never created.

## Structural filtering and preview parity

The projection engine (`server/internal/assistantshare/projection.go`) reads active
post-clear segments from the Manager conversation ledger and builds a single sanitized
projection used for both preview and publication so the preview is byte-identical to
the published content.

Only two classes of content can be published as messages:

- **Owner-typed text**: captured before context injection into `assistant_share_receipts`
  (`server/internal/assistant/sharedelegation/assistant_receipt.go`) when the owner sends
  a message directly from an authenticated client.
- **Final assistant reply per completed turn**: intermediate replies and tool calls are
  not messages of their own.

**Work details (`show_tools`)** use the same option as Agent session shares and are off by
default. The projection attaches the turn's work to its final reply as `execution`, in
conversation order: each intermediate reply (`kind:"text"`) and each tool call
(`kind:"tool"`, with `name`, `arguments` and the `results` matched by tool-use ID). Names,
arguments and results are sanitized like an Agent session's (credential redaction, display
clipping); `tool_id` is a hash of the tool-use ID, re-hashed per share namespace. A component
that cannot be published whole (a cut ledger row, a result over the ledger limit, text the
sanitizer refuses, a call that never got a result) is skipped without failing the share. Thinking, images,
visualizations and folds are never published, and turns the filter drops (relayed,
unattended, cards, delegation briefs, incomplete prompts; see below) never contribute work
details. With
`show_tools:false` readers, previews and the owner's message pages receive no `execution`
field at all. Work details can include tool output such as mail or calendar data, which is
why the owner turns them on explicitly and sees them in the preview first.

Turning `show_tools` on is a widening update, like Agent shares: it needs
`expected_content_version` and a matching preview (the server prepares one when the request
has no `preview_id`). Turning it off is narrowing. Both advance the content version. New
shares keep their work details sealed even with `show_tools` off, as Agent shares do, so
turning it on later reveals them; shares sealed before work details existed have none, and
turning `show_tools` on for them reveals work only for turns ingested afterwards. Work
details never cost a share text it could carry without them: the oldest turns lose their
work details first when a snapshot or live share would otherwise grow past the budget in
`fitAssistantShareWork` (`server/internal/devices/sharing_assistant.go`).

Categories dropped structurally by record type and envelope markers (never by keyword
guessing) are reported in `omissions` and `omission_counts`:

| Omission code | Hidden category |
| --- | --- |
| `context_snapshot` | Injected context snapshots and system context |
| `forwarded_content` | Forwarded originals and `<persona-context>` attachments |
| `relayed_turn` | Relayed turns (external/guest/peer inputs) and the assistant's reply to them |
| `tool_output` | Tool calls, results, thinking, and intermediate narration as messages (calls, results and narration still appear as work details when `show_tools` is on) |
| `unattended_turn` | Unattended turns (supervision wakes, patrols, follow-ups, scheduled runs) in mixed conversations |
| `compaction_summary` | Context compaction summaries |
| `card_or_approval` | Approval, live, plan, review, and question cards |
| `delegation_brief` | Internal delegation brief at the start of a derived conversation |
| `incomplete_or_unclosed` | Truncated long messages (`complete == false`) or unclosed structural tags/card fences |
| `unfinished_turn` | Trailing turns whose assistant reply has not completed |

Standalone scheduled-task conversations (`task`, `weekly_review`) keep the assistant's
completed report turns and set `automated_summary_warning: true` so the preview warns
the owner that an automated summary may contain private workspace facts.

## Ownership and lifecycle

Assistant ownership binds a manager (assistant) to a verified sharing owner subject rather
than requiring per-conversation claims:

- **Single-owner automatic binding**: When the hub's authority has exactly one sharing owner
  subject and only the built-in `assistant` manager is registered (with no existing binding
  and no prior explicit administrator `unbound` audit entry), the hub automatically binds
  `assistant` to that owner on the first assistant-sharing or `web_publish` resolution
  (`EnsureSingleOwnerBuiltinManagerBinding` in `server/internal/db/manager_owner_bindings.go`).
  The binding is serialized under `SHARE` locks on `owner_subjects` and `bus_identities` plus
  an issuer advisory lock, writes an append-only `manager_owner_binding_audit` entry with
  `administrator: "system:auto"`, and is surfaced in Hub Admin as automatic (`auto_bound`).
  Existing bindings are never modified, and if an administrator explicitly unbinds the
  manager (`action: "unbound"`), automatic binding is permanently disabled until an
  administrator binds it again.
- **Multi-owner or multi-manager hubs**: Unchanged; an administrator must bind each manager
  explicitly under **Hub Admin › Sharing › Sharing owners › Assistants**.
- **Related single-owner ergonomics**: Single-owner hubs also automatically enroll
  QR-approved browser credentials to the sole owner and let the sole owner self-claim
  unattributed Agent sessions after sanitized preview confirmation (see
  [agent-sharing.md](agent-sharing.md), "Single-owner QR browser auto-enrollment" and
  "Single-owner self-claim of unattributed sessions").

| Administrative request | Behavior |
| --- | --- |
| `GET /api/v1/admin/managers/{id}/owner` | Returns `{manager_id,owner_subject,binding_revision,bound_by,...}` |
| `PUT /api/v1/admin/managers/{id}/owner` | `{owner_subject,expected_revision,reason}` binds or rebinds the manager and writes `manager_owner_binding_audit` |
| `DELETE /api/v1/admin/managers/{id}/owner` | `{expected_revision,reason}` unbinds the manager and writes `manager_owner_binding_audit` |

The primary hub checks the current manager-owner binding for assistant management
and public reads (`server/internal/hub/publicshare/sharing_admin_assistant.go`).

- An unbound manager returns `manager_owner_unbound` for creation, `/link`, and widening
  (pointing to **Hub Admin › Sharing › Sharing owners › Assistants**). The recorded owner
  can still view, narrow, or revoke an existing share.
- Enrolled devices belonging to a different owner subject receive uniform `404 not_found`
  with no existence leak.
- Managers without attached computers still receive a manager-scoped sharing routing
  handle (`EnsureManagerShareHandle` in `server/internal/db/assistant_sharing.go`) so
  assistant shares work on zero-machine deployments.

Lifecycle semantics (`server/internal/devices/sharing_assistant.go`):

- **`include_future`**: tracks per-segment ledger frontiers across segment switches,
  machine switches, and engine switches.
- **Pause triggers**: `/clear` pauses with `conversation_cleared`; conversation edits or
  rewinds pause with `source_changed`; archiving pauses with `conversation_archived`.
  Sealed history stays readable until revoked or expired; resuming requires a fresh
  preview.
- **Fail-closed guards**: truncated long messages, lagging ledger coverage, and
  unfinished trailing turns are never published.
- **Deletion**: deleting a conversation atomically revokes its active share links in
  Postgres (`revokeConversationSharesTx`), causing public reads to return uniform 404.

## Management API

Assistant sharing routes use the same enrolled device bearer header, explicit
`X-Persona-Manager`, JSON write checks, and owner-only link recovery as Agent
session sharing.

| Request | Response |
| --- | --- |
| `GET /api/v1/assistant-shares/conversations/{mid}/{sid}/share-catalog?limit=100` | Catalog with `omissions`, `omission_counts`, `automated_summary_warning`, and `reason:"empty_after_filter"` when nothing publishable remains |
| `POST /api/v1/assistant-shares/conversations/{mid}/{sid}/share-preview` | Byte-identical preview with `can_create`, `omissions`, `omission_counts`, `automated_summary_warning`; messages carry `execution` when `show_tools` is `true` |
| `GET /api/v1/assistant-shares/conversations/{mid}/{sid}/share-preview/{preview_id}` | Paginated preview |
| `POST /api/v1/assistant-shares` | 201 `{share,public_url}`; refuses empty previews; `show_tools` (default `false`) must match the acknowledged preview |
| `GET /api/v1/assistant-shares?machine=&session_id=` | `{shares:ShareMetadata[]}` for the conversation, with `public_url` on recoverable active shares |
| `GET /api/v1/assistant-shares/{share_id}` | `{share,can_widen,reason}`, with `share.public_url` when recoverable |
| `GET /api/v1/assistant-shares/{share_id}/messages` | Sealed messages for offline narrowing |
| `PATCH /api/v1/assistant-shares/{share_id}` | Narrowing, expiry, replacement, `include_future`, or `show_tools` update → `{share}`, with `share.public_url` when recoverable |
| `POST /api/v1/assistant-shares/{share_id}/link` | Empty body or `{}` → 200 `{share,public_url,preserved_previous}`. Recovers the copyable link or issues the share's single additional link. |
| `DELETE /api/v1/assistant-shares/{share_id}` | Owner revocation with `{expected_revision}` |

Assistant shares use the same `agent_shares` storage and
[link recovery contract](agent-sharing.md#recover-or-issue-a-link). The manager
stores SHA-256 hashes in `token_hash` and `secondary_token_hash` and encrypts the
copyable token in `token_sealed` with AES-256-GCM under its `secret.key`. The
column participates in key rotation and is cleared on revocation, including
revocation during conversation deletion. Plaintext tokens and URLs are excluded
from stored metadata and logs.

The enrolled owner can recover a URL from an active, unexpired share when
the token matches the current public routing handle and a stored hash. `/link`
also requires a current manager-owner binding and returns the same URL on
repeat calls when recovery succeeds. For a legacy hash-only share it can issue
one additional link and set `preserved_previous:true`
while keeping the original token hash. If the share already has a secondary
hash and recovery fails, `/link` returns `409 share_link_unrecoverable` and
preserves both hashes and the ciphertext. Either token can serve the same
publication until expiry or revocation while its routing and authority remain
valid.

Public reads continue to use `GET /api/public/agent-shares/{token}` on the configured
independent sharing origin (`sharing.public_origin`). They verify the presented
token against the stored hashes. The response carries the authoritative
`target_kind` (`assistant`; every legacy/agent value normalizes to `agent`) so the
web viewer labels assistant messages with the frozen assistant `agent_label`
(Persona by default) and keeps the generic Agent word for Agent sessions; older
hubs without the field fail safe to Agent.

## Audited admin revoke

Hub administrators can revoke any active share link—both assistant conversation shares
and Agent-session shares—via `DELETE /api/v1/admin/shares/{share_id}`:

- Request body: `{manager_id?,expected_revision,reason}` with a mandatory non-empty
  `reason` (1–1000 characters) and CSRF protection.
- The manager atomically revokes the share and writes an append-only row to
  `share_revocation_audit`.
- The primary hub sends a targeted high-priority notification only to active enrolled
  devices of the link's owner subject.
- The overview (`GET /api/v1/admin/owner-subjects/overview`) and revoke response return
  metadata only (`share_id`, `target_kind`, `revision`, `status`, `audit_id`,
  `notified_credentials`). Administrators never see shared conversation bodies or link
  secrets and cannot create, preview, or extend shares.

## Client surfaces

- **Web chat** (`web/src/views/shell/chat/ChatView.tsx`, `web/src/sharing/SharingDialog.tsx`):
  every assistant conversation exposes **Share…** in its header menu (`⋯`, or the main
  chat title menu), routes to `/api/v1/assistant-shares`, offers the same work-details
  toggle as Agent shares (off by default), shows hidden-category breakdowns and
  automated-summary warnings, and blocks empty links.
- **Hub Admin** (`web/src/admin/pages/Sharing.tsx`): adds the **Assistants** binding card
  (bind, change owner, unbind), displays both assistant and Agent share metadata, and
  provides **Revoke…** with a required reason dialog.
