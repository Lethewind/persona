# Extension settings: the host-owned layout

This is the shared interaction contract for extension settings in Persona. Web implements it first; Apple and Android clients should follow the same order and behavior in their own design systems. This document does not introduce a new visual style.

## Ownership

The host renders every extension's settings page, including built-in, configured, attached and market-installed extensions. An extension supplies only its declared configuration fields, setup/authentication flow and capability-specific configuration. It cannot replace, rename, reorder or implement the host's enablement, information, update or removal controls. A custom extension page is not a substitute for this settings page.

Lifecycle writes use the extension's owning manager and extension ID together. Two managers may have an extension with the same ID; selecting one must never read or change the other.

On the web, an installed extension can need configuration before it can draw its page. Opening a link to that page
shows the missing settings reported by its manager and an action to open that installation's settings. After saving,
use the browser's Back button to reopen the original page.

## Sections, in order

1. **Enabled** — the first control, before setup and configuration.
2. **Extension configuration** — setup/sign-in, declared settings, secrets and capability-specific controls, followed by that configuration's Save action. If there are no configurable fields, show **No configuration required** under the section's heading. Otherwise every group in it (Pages, Settings, a form's own groups, Secrets) has a heading of its own and the section's heading is not shown; the section keeps its name for assistive technology (#8853).
3. **Information** — a read-only identity and provenance summary.
4. **Updates** — update availability, manual checks/review, automatic upgrades and rollback history.
5. **Danger zone** — uninstall, last on the page, with explicit confirmation.

Daily controls come first. Read-only identity precedes maintenance; removing an extension is deliberately separated from configuration and update actions. Use the existing Settings cards, typography, spacing and semantic colors. Headings, controls and confirmations are localized in English, Simplified Chinese and Japanese. Button labels remain on one line; narrow layouts may stack rows, not truncate the explanation of an unavailable action.

Unsupported lifecycle capabilities are **visible but disabled, with a reason**. Do not silently omit the Updates or Danger zone sections. A temporary offline/busy state is different from an unsupported capability and must not change the page's section order.

## Standard controls and text

Canonical English wording is listed below; each client localizes it through its resources, not through extension-provided text.

### Enabled

- Label: **Enabled**. The switch reflects the manager's persisted preference, not runtime health.
- Explanation: **When off, this extension's capabilities are unavailable. Your configuration is kept.**
- A missing required setting or secret appears as **Needs setup**, not as a second enable switch. Configuration remains editable while disabled.
- While changing enablement, disable repeat submissions. After success, refresh the manager's canonical state; after failure, retain the previous value and show an actionable error.
- For packs, show the host's explanation of member behavior and a confirmation when changing members. Never imply disabling the pack itself has changed each member unless the manager confirms it.

### Extension configuration

- Label: **Extension configuration**, shown only over **No configuration required** (see above). The form's ungrouped fields are headed **Settings**.
- The header's **Still needs** line opens the secret it names: the first one not set that is required or whose title the line contains (the hub writes a missing secret's own title into `needs_setup`). Anything else it names (a dependency, a configuration an upgrade no longer takes) stays plain text, as does the line where the page offers no secrets to set (a read-only extension) (#8853).
- Authentication, a connection test, choosing a computer and additional module-specific controls belong here. These are not lifecycle controls.
- Save applies only configuration; toggling Enabled or Auto-upgrade must not submit a dirty configuration form.
- Never return a stored secret to the client. Show its saved state, provide an empty replacement input and preserve it when left unchanged. Configuration validation and authentication errors stay inside this section.
- An extension entry list (#9504) draws one card per entry, using its `name` or first nonempty text field as the title. **Add entry** stops at the declared maximum. Removal asks first and explains that the entry and its saved secret are deleted when the configuration is saved. Each saved entry's **Secret** button opens the existing write-only dialog, titled with both entry and secret; an unsaved entry says to save first instead. Dynamic entry secrets do not appear again in the fixed Secrets group. A network-bound address explains that saving a changed address clears that entry's secret. Entry IDs and browser-only draft keys are never editable fields or secret inputs.
- A plain object list (#26266) draws one card per item without per-entry secrets or deletion confirmation for sealed credentials. When a list has non-empty defaults, clearing all rows saves an explicit `[]` and offers **Restore defaults** to return to the schema defaults.
- In Assistant, read the current list before replacing it with `persona_settings`. Each replacement requires approval.
  The card shows added and removed rows, changed fields and order changes. Review the details before approving.
  Send `[]` to keep a list empty or `null` to restore its default. To undo an edit, submit the previous list and approve it.
  Secret-backed lists and lists with sensitive names remain available only in the extension editor.
- Linked **model** (`format: model`) and **reasoning effort** (`format: effort`) fields (#26266) load models from the sibling launcher (and optional machine) field. Each model shows its display name and ID alongside **Use launcher default**; `fixed` channels restrict selection to listed models while `passthrough` channels allow custom ID entry with suggestions. Reasoning effort offers only the levels supported by the selected model. Interactive launcher or model switches clear fields that no longer apply, while already-saved unlisted models, missing launchers, or unsupported efforts remain intact with an inline warning. Clients that do not implement these formats render a plain text box.
- A configuration check or sign-in action is distinct from **Check for updates**.

### Information

Show rows in this order:

| Label | Value / boundary |
| --- | --- |
| **Version** | Current installed version; **Not provided** when missing. Do not infer a version from a repository URL. |
| **Extension ID** | Stable machine-readable extension ID, selectable for support. |
| **Source** | **Built-in**, **Configured (manager.json)**, **Attached**, **Development**, or **Installed** according to manager-owned metadata. |
| **Extension type** | The extension's contribution category in plain words, such as **Connector** or **Voice chat**. The hub's internal category key is never shown. |
| **Runtime** | Declared runtime kind, or **Not provided**. Runtime connectivity is a separate status, not Enabled. |
| **Installed from** | Host-provided installation provenance when available; **Not provided** otherwise. Never expose local installation directories or credentials as provenance. |

The page title and description come from the localized extension manifest; the information labels and source classifications come from the host. Manager identity, when needed to disambiguate copies, is host chrome, not extension content. Optional **Publisher**, **Command-line tools**, **Homepage** and **Warning** rows follow the required identity rows when that metadata is present. Homepages must be valid HTTPS links; warnings retain the manager's explanation.

An extension installed outside an extension market gets one plain sentence here saying that Persona will not update it automatically and where to update, remove, or configure it. Updates and Danger zone then state only their own consequence (“Check its source for a new version.” / “Remove it at its source.”), so the same source notice is not repeated down the page.

Keep the host's existing contribution switches, isolation status, declared permissions, dependencies and pack-member details. These form an advanced, host-owned part of Information after the identity rows; extensions cannot supply or override their controls. They must not interrupt the extension configuration form or appear after the Danger zone. Disclosure sections may reduce visual noise, but do not hide a failed isolation state or a dependency blocker.

### Updates

- Heading: **Updates**.
- Show the current update status first, then **Check for updates**, any available **Review** / **Upgrade** action, **Auto-upgrade**, and rollback/history last.
- **Check for updates** refreshes the owning manager's available updates. Keep the current page and configuration drafts. It never installs anything.
- A renamed extension is in its market under its new ID: **Check for updates** also matches the catalog item whose `rename_from` is this extension, and **Review** previews that item: the market page under `upgrade.rename_to` (web, Android), or in place with the installed ID, accepting a preview whose `rename_from` is this extension (Apple). A market page opened with the old ID (a link from before the rename) finds the item by its `replaces`. The row says the ID changes (the hub's `detail`, or the app's own text for a version **Check for updates** found), never "permissions changed" or "upgrades automatically": a new ID always waits for the owner's confirmation (#2511).
- An extension that moved to the official market: its own market dropped it, and the hub's `upgrade` names the official market with `moved_from` set to the extension's own market (#36381). **Check for updates** reads the details again before calling the extension gone, and does not when they carry that candidate. The update status and the Auto-upgrade note say the extension is now provided by the official extension market. **Review** previews it from `upgrade.market`: on the market page (web), or in place, accepting a preview from that market (Apple).
- **Upgrade** previews the new version and permissions before installation. A version needing consent uses **Review** and cannot be auto-approved. Cancellation does not change the installed version.
- **Auto-upgrade** is the saved per-extension preference, not a claim that an upgrade is currently running. Explain that compatible updates run automatically and permission changes require review.
- While the extension is disabled, retain its saved Auto-upgrade value and show **Auto-upgrade is paused while this extension is off.** A global pause must also be distinguished from the per-extension preference.
- Built-in reason: **Built-in extensions are updated with Persona.** Disable checking, auto-upgrade and upgrade actions.
- Configured/attached/non-market reason: **This extension is not managed by an extension market. Update it at its source.** Disable market update actions. An attached process stays externally managed; turning it off does not uninstall that process.
- A removed/unavailable market is not an up-to-date result. Explain that the source cannot be checked, retain the saved preference and expose the failure/retry without claiming success.
- While checking/installing/rolling back, show the corresponding progress and prevent duplicate writes. Keep the last known version until completion is confirmed. Failures and lost operations show an error and a recovery path rather than a permanent spinner.
- Rollback appears only when there is a retained older version; absence of a rollback version is not an unavailable standard action that needs an empty button. Show the prior version and require confirmation through the existing preview flow.

### Danger zone

- Heading: **Danger zone**. Label and action: **Uninstall**.
- Built-in reason: **Built-in extensions cannot be uninstalled. Turn the extension off instead.**
- Configured/attached reason: **This extension is managed outside the extension market. Remove it at its source.**
- Unsupported Uninstall is visible and disabled with the relevant reason. A missing market does not prevent removing an otherwise removable local installation.
- For supported installations, preview the manager's dependency/blocker report before confirmation. Blocked removal explains what depends on this extension; it must not proceed.
- Confirmation identifies the extension and version. Default: **keep extension data**. The **Keep extension data** checkbox starts on; turning it off is the explicit choice to delete extension data. Cancel sends no uninstall request.
- Packs offer **Uninstall together** only when the manager supports removing members; explain the member set and dependency blockers. Do not silently remove unrelated or externally managed extensions.
- Navigate back to the extension list only after confirmed success. On failure stay on the page with configuration and errors intact.

## Web implementation and API boundary

In **Settings › Integrations & Extensions**, `web/src/views/settings/IntegrationDetail.tsx` places configuration,
connection and maintenance in the shared detail sections. `web/src/views/settings/ExtensionSettingsPage.tsx` supplies
About, Updates and lifecycle copy. `web/src/views/settings/integrations/ExtensionConfiguration.tsx` renders fields and
write-only secret dialogs. The exposure summary calls the hub's contribution category **Extension type**. Permission
descriptions explain the declared hosts and the agent-runtime connection in user terms. The market's package preview
is opened separately for installation consent.

No new server fields are needed for this web implementation: the established `source`, `origin`, `read_only`, `attached`, `auto_upgrade`, `auto_upgrade_paused`, `upgrade` and `previous_version` responses already distinguish the supported full-rights market operations. `origin` is manager-owned installation metadata, not a manifest setting. Web does not offer owner-only local/attached management actions or infer privileges from an arbitrary source URL. Global automatic-upgrade state and manual catalog refresh explicitly target the same manager as the extension. Actual authorization remains enforced by the existing manager endpoints.

An extension page's action may ask Web to open its own settings with proposed ordinary values
(`persona://settings/extensions/<id>?set=<url-encoded JSON object>`). The existing form overlays only known non-secret,
non-entry-list fields from that object onto its draft; the saved configuration remains the base, and Save is still the
only write. The hub bounds and validates the object before the link reaches Web. Apple and Android do not apply this
prefill slice yet.

Entry-list editing (#9504) is an explicit later addition to this boundary. Web, Android and Apple send `entry_lists=1` on the initial detail read and every detail-returning configuration, secret, lifecycle or contribution write. Plain object-list editing (#26266) adds `object_lists=1` alongside `entry_lists=1` (Web and the Apple extension page send both; the Apple Integrations editor sends only `entry_lists=1` and leaves object lists to that page). Without the matching query flag the hub leaves raw configuration intact but filters the corresponding list fields (and dynamic secret rows); non-opted configuration writes preserve the saved arrays, including when an old draft omitted them or held a stale copy. An immediate fixed-field save from a capable page (the machine switches) adds `preserve_entries=1` alongside the opt-in flags, selecting the same preserving write without losing the opted-in response. A stale immediate save therefore cannot delete entries, plain list rows, or secrets added elsewhere. Entry-list and object-list editing are never a hidden raw-JSON fallback.

## Apple implementation and API boundary

Both iOS and macOS route extension details through `apple/Persona/Views/Settings/ExtensionsViews.swift`. Its `ExtensionDetailView` supplies only authentication, custom-page links, connector configuration, schema fields (including declared entry lists via `ExtensionEntryListSection`), secrets and the configuration Save action to `ExtensionSettingsView`. All detail reads and detail-returning writes opt in with `entry_lists=1`, and immediate fixed-field saves (`saveNow`) add `preserve_entries=1`; dynamic entry secrets open the shared write-only `ExtensionSecretSheet` (`SecretField`) titled with both entry and secret only after the entry is saved, and are omitted from the fixed Secrets group. The same SwiftUI shell renders Enabled, Information, Updates, Auto-upgrade and Danger zone on both platforms; there is no per-extension opt-in or separate Mac lifecycle implementation. Contribution switches, dependencies, pack members and permissions remain host-owned advanced information, after the required identity rows and before Updates.

The shared route covers built-in, market-installed, locally installed, configured, development and attached extensions, including extensions added later. Connector/channel/bot business settings and market installation/consent pages are not substitute extension settings pages; their own business switches are unchanged.

`ExtensionSettingsLifecycle` and `ExtensionSettingsPolicy` use existing manager-bound APIs. Checking refreshes only the selected market, validates that the market and extension are still available, and retains configuration drafts. Upgrade opens the existing permissions/dependency preview and requires final user confirmation. On a hub with `extension_operations`, **Review** previews as an operation, as the market page does (#3692): the request answers at once, the market page's operation card (`ExtensionOperationSection`) follows the download and checks right after Updates, with Cancel while it downloads and the reason plus Retry when it fails, Review stays disabled while it runs, and the Update sheet opens when the operation waits for consent; **Update** goes on with the same operation (the sheet closes at once and the card shows the install), closing the sheet without it cancels the operation. Every request names the extension's manager. A hub without operations still answers the preview synchronously, with a spinner until it does. Before this, a slow package download held one request until the phone's 120-second timeout, under a bare spinner. Global pause and the persisted per-extension automatic-upgrade preference are distinct. The Apple DTO now decodes the existing `attached` and `sandbox` payloads; an inactive requested sandbox remains visible. The hub's `kind` is a contribution category, not an execution runtime, so the Runtime row shows Not provided rather than relabeling that category. Local paths and arbitrary source URLs are not displayed as provenance.

### Existing API gaps (no server changes)

- **Installed execution-runtime metadata is missing.** `ExtensionView.kind` is computed by `Manifest.Kind()` from contribution categories such as connectors, voice or UI; it is not `manifest.runtime.kind`. The settings response does not expose the installed declaration's runtime kind/mode. Runtime therefore remains visible as **Not provided**. A future read-only runtime field is needed; neither a contribution category nor a newer market preview can establish the current installed runtime.

- **Safe uninstall preflight is missing.** The manager has destructive `DELETE .../{id}/-/` with dependency enforcement, but no read-only report of reverse dependencies, blockers and the proposed pack removal set. A DELETE must never be used as a preview: it succeeds and removes the extension when there is no blocker. Apple therefore renders Uninstall disabled, with **This manager does not provide a safe uninstall preview. Remove the extension at its source.** Built-in and externally managed extensions retain their specific reasons. The existing `keep_data=1` write parameter is not missing; it must be carried with a default-on Keep extension data choice when safe preflight becomes available. This settings shell currently sends no uninstall request.
- **Rollback preview is missing.** The manager exposes the retained `previous_version` and a rollback POST, but no version/permission/dependency preview contract for rollback confirmation. Apple keeps the version in Updates with **This manager does not provide a rollback preview.** It does not send a speculative rollback request.
- **Capability flags are not explicit.** There are no universal `can_update`, `can_uninstall` or action-reason fields. Apple derives only established market actions from manager-owned source, origin, attached/read-only state and saved automatic-upgrade metadata. Unknown actions remain disabled; extension form fields cannot grant lifecycle authority.

These gaps require a separately scoped manager API change before Apple can enable those removal/rollback actions. They do not justify silently omitting standard sections or changing the server in this UI task. Public screenshot acceptance uses three synthetic extensions representing built-in, market-installed and configured sources, on both platforms in light and dark; it does not claim production/device or TestFlight verification.

## Compatibility and authority

Version, provenance, builtin/configured/attached classification, available update and local installation state are read from manager-owned extension responses. The client must not let a manifest setting called `enabled`, `version` or `auto_upgrade` replace these standard controls: such a field is an extension-specific setting only, scoped under Extension configuration.

Clients talking to older managers must fail closed for lifecycle actions whose capability is unknown: show them disabled with **This manager does not provide this action.** Do not invent a request from a displayed source URL. The host may derive support from the established installed/builtin/market metadata when that contract is explicit, but an extension cannot grant itself uninstall or upgrade authority.

Offline managers retain their last-known information. Show the offline explanation and disable lifecycle writes and connection-dependent checks, not the entire page. Do not wipe or present an empty settings form as authoritative if settings could not be read. Retry uses the same manager-bound read operation.

The Web catalog waits for the owning assistant's projection capability before choosing its read path. A confirmed
older assistant uses legacy reads. A temporary outage uses the existing Settings alert and Retry for that assistant.
The catalog reports availability for all projection sources. A detail reports availability for the sources used to
resolve and render that integration. A legacy address that resolves to an owner returns the owner's detail.

### Configuration revision

`GET /api/v1/extensions/{id}/-/` pairs an editable extension's saved `config` with an opaque `revision`.
Send that value as `expected_revision` alongside `config` in `PUT /api/v1/extensions/{id}/-/config` to save from
that read. The registry verifies the revision at commit. A mismatch returns HTTP 409 with `code: "settings_moved"`
and the latest `current: {config, revision}`. That response includes the configuration visible in the detail
and excludes secret values. Older managers omit `revision`. Omitting `expected_revision` keeps the legacy save
behavior, including entry-list preservation for clients that do not opt in to editing lists.

The Web editor keeps its draft on a conflict, rebases it on the returned configuration and asks the user to
review and save again. It refreshes the extension detail when the conflict response lacks the current configuration.

The revision covers the registry's saved settings. For a versioned Volcengine update, the Assistant's separate
meeting transcription choice is applied after the registry accepts the configuration. A choice-only save leaves
the registry revision in place. If the Assistant becomes unavailable at that step, re-read the detail before
retrying the choice.

### Information access revision

`GET /api/v1/assistant/extension-trust` gives each stored item an opaque `revision` alongside its `extension`,
`trust`, and `categories`. The response's `default_revision` advertises revision support and is the baseline
for any unlisted extension. Such an extension is treated as `third_party` with no grants.

Send the item or default revision from the same Assistant as `expected_revision` alongside `trust` and
`categories` in `PUT /api/v1/assistant/extension-trust/{id}`. The database transaction checks the revision
before replacing the trust and grants. It returns the saved item on success. HTTP 409 with
`code: "extension_trust_moved"` includes the latest item in `current`, with its revision. Omitting the
expectation keeps the legacy unconditional replacement.

The Web information-access card draws the current grants after a conflict and waits for a new choice. Each choice
starts from the grants on screen, so a rejected change cannot restore a grant that another device revoked.

### Connected work summary

`GET /api/v1/assistant/external-source-bindings/summary` reports `target_status` as `open`, `completed`, or
`cancelled` for a live to-do. A failed start awaiting retry is open. Current and legacy review cancellations
are cancelled. Both closed statuses still carry `target_done: true`. Directions, bindings without a live to-do,
and routing lookup responses omit `target_status`.

The standard list follows the existing [external source binding contract](../protocol/protocol.md#external-source-bindings).
Closed rows are hidden by default, and `include_done=true` or `1` includes them after the open rows. To load the
closed list independently, send `done_only=true` or `1`. It takes precedence over `include_done` and keeps
provider and channel filtering, deduplication, and the closed rows' order. Omitting `done_only` or sending
`false` or `0` preserves the standard list. A repeated or invalid value returns HTTP 400 with
`code: "invalid_done_only"`.

`total_count` counts the returned rows, and `omitted_done_count` counts the closed rows excluded from the default
view. Zero counts are omitted and an empty result still has a `bindings` array. Every summary advertises the
independent list with `done_only_supported: true`. Older managers omit this capability and `target_status`.
Their clients can keep using the `include_done` view and the legacy `target_done` indication.

In Web Settings, **Show finished work** fetches the independent summary on supported managers and keeps the active
rows and controls available during loading and retry. Finished work has its own first five visible rows so active
work cannot exhaust their space. The existing expansion control reveals more rows in either part. Completed and
cancelled use separate labels when the manager reports their status.

## Inventory before the web unification

All settings pages listed by the live hub were opened before implementation: built-in computer control, browser control, messages, voice and messaging bot; market-installed connectors, community/monitoring integrations and runtime integrations; a locally installed example and quota integrations. Private extension names, configuration values and provenance are intentionally excluded from this public inventory.

| Kind | Previous standard items and placement | Inconsistency addressed |
| --- | --- | --- |
| Built-in with configuration | Enabled, Settings, then Version / Source / Runtime | Updates and removal absent, with no common reason. |
| Built-in without fields | Enabled, then information | No explicit empty configuration section. |
| Market-installed | Enabled, Upgrades / Auto-upgrade / Review or Upgrade / Rollback, Settings, information, Actions / Remove | Maintenance interrupts setup; removal uses a generic Actions heading and a different verb. Manual checks are detached from individual settings. |
| Installed outside a market | Enabled, optional Settings, information, optional Actions | No consistent update capability explanation; removal depends on local installation metadata. |
| Attached / configured | Enabled, optional Settings, information | Externally managed lifecycle is not consistently explained. |

The web implementation must have one shared settings shell. Tests cover its order, supported and unsupported actions, no-field extensions, manager identity, failures and uninstall data defaults. Browser acceptance opens at least three different real extension pages in light and dark mode after deployment; screenshots must be cropped or redacted to remove accounts, conversations, computer names, installation URLs and secrets before being posted publicly.
