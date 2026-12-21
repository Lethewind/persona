package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The plugin API (docs/extensions/extensions.md "The hub's API"). /api/v1/plugins/<id>/… is relayed to the plugin, so the hub's own
// routes live under the reserved "-" segment: /api/v1/plugins/-/… and /api/v1/plugins/<id>/-/….

// ExtensionDetail is one plugin with its form, settings and permissions (GET /api/v1/plugins/{id}/-/).
type ExtensionDetail struct {
	ExtensionView
	Publisher       string `json:"publisher,omitempty"`
	Homepage        string `json:"homepage,omitempty"`
	Origin          string `json:"origin,omitempty"`
	PreviousVersion string `json:"previous_version,omitempty"`
	// Rollback is the server-computed Roll back affordance, using the same acceptance as
	// POST …/rollback (extension.Registry.RollbackTargetFor). It is always present on a detail;
	// Available false means no rollback is accepted right now. Version names what rollback restores
	// (the previous package version, or the yielded compiled-in built-in's version with Target
	// "builtin"). Additive: older clients ignore the object and keep using previous_version.
	Rollback           extwire.RollbackView       `json:"rollback"`
	ReadOnly           bool                       `json:"read_only,omitempty"` // hub.json's: changed there only
	Form               *extension.Schema          `json:"form,omitempty"`
	Config             json.RawMessage            `json:"config,omitempty"`
	Revision           string                     `json:"revision,omitempty"`
	Secrets            []ExtensionSecretView      `json:"secrets,omitempty"`
	Permissions        []extension.PermissionLine `json:"permissions"`
	PendingPermissions []extension.PermissionLine `json:"pending_permissions,omitempty"`
	PendingDigest      string                     `json:"pending_permissions_digest,omitempty"`
	PendingVersion     string                     `json:"pending_version,omitempty"`
	// UI are the pages it draws, opened from its settings (plugin_page, and nav_page also on the main navigation;
	// POST /api/v1/plugins/{id}/-/ui/{ui}).
	UI []UIPlace `json:"ui,omitempty"`
	// Contributions are every contribution with its switch (docs/extensions/extensions.md "Contribution switches"); contributes
	// (the ids by point) stays as it was.
	Contributions []ContributionView          `json:"contributions,omitempty"`
	Depends       []extension.DependencyState `json:"depends,omitempty"`
	ExtensionPack []extension.PackMember      `json:"extension_pack,omitempty"`
	// PackMembersFollow, on a pack, says its Enabled switch switches its installed members too (#1830); a hub without it
	// switches the pack alone. PackOff are the members switching it off switched off, the ones switching it on turns on;
	// PackOn the installed members that are on, the ones switching it off would switch off.
	PackMembersFollow bool            `json:"pack_members_follow,omitempty"`
	PackOff           []string        `json:"pack_off,omitempty"`
	PackOn            []DependentView `json:"pack_on,omitempty"`
	// NodeMachines is the field of Form that picks the computers its program runs on (an extension with one,
	// docs/extensions/extensions.md "Programs that run on computers"): the apps show that program's state on each (Nodes) in the
	// field's rows.
	NodeMachines string `json:"node_machines,omitempty"`
	// SecretsCleared are the secrets this change deleted (PUT …/-/config moving a direct usage source's address to
	// another host deletes its key, docs/extensions/extensions.md "Usage extensions"). An error answer carries it too when they
	// went before the configuration could not be saved.
	SecretsCleared []string `json:"secrets_cleared,omitempty"`
	// SecretUsers: for a secret provider, the other extensions' secrets that hold its references (secret_refs.go).
	SecretUsers []SecretUserView `json:"secret_users,omitempty"`
	// HandoffRules: for a secret provider, the Always rules of hand-offs of its values (secret_handoff_rules.go).
	HandoffRules []HandoffRuleView `json:"handoff_rules,omitempty"`
	// DataDir is its data directory on the manager's machine, the one its program is given there (an attached package
	// keeps it): for the master token over loopback and the admin UI only, never a device; none for one installed from
	// remote:, one from hub.json or manager.json, or one with no program on the manager.
	DataDir string `json:"data_dir,omitempty"`
	// TurnOffWarnings are what switching it off or uninstalling it takes away besides its own entries, in the request's
	// language, for the clients' confirmations: the Lark bot's tokens when one of its contributions supplies them
	// (bots_tokens.go botTokenTurnOffWarnings). A pack counts the members switching it off switches off.
	TurnOffWarnings []string `json:"turn_off_warnings,omitempty"`
	// Schedules are the owner-facing Automatic runs rows for every job of the extension's FULL manifest (#13402,
	// design section 8), in manifest order including jobs switched off: each carries the translated title, the typed
	// rule with the server-worded rule_text, the server-computed state (on/off/held), next_run while on and the
	// newest last_run with localized status_text. Omitted when the manifest declares no scheduled jobs. The
	// per-job switch is the existing contributions switch (Contributions above, point `schedules`); clients only
	// draw these typed values.
	Schedules []extwire.ExtensionScheduleView `json:"schedules,omitempty"`
}

// ExtensionSecretView is a declared secret and whether it has a value (never the value).
type ExtensionSecretView struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Set         bool   `json:"set"`
	// List and EntryTitle associate a live entry secret with its list; Name is its stable entry/storage ID.
	List       string `json:"list,omitempty"`
	EntryTitle string `json:"entry_title,omitempty"`
	// Hint is a set secret's last four characters, when its spec asks (hint "last4", #5906); never more of it.
	Hint string `json:"hint,omitempty"`
	// Reference: the secret holds a reference, not a value (secret_refs.go); never a hint then.
	Reference *SecretReferenceView `json:"reference,omitempty"`
}

func (ps *extensions) detailSnapshot(ctx context.Context, id string) (ExtensionDetail, bool) {
	p := ps.reg.Snapshot(id)
	if p == nil {
		return ExtensionDetail{}, false
	}
	return ps.detail(ctx, p), true
}

// switched is the detail a switch answers, with what did not follow it (switchExtension).
func (ps *extensions) switched(ctx context.Context, id string, warnings []string) (ExtensionDetail, bool) {
	d, ok := ps.detailSnapshot(ctx, id)
	if !ok {
		return ExtensionDetail{}, false
	}
	if len(warnings) > 0 {
		d.Warnings = append(slices.Clone(d.Warnings), warnings...)
	}
	return d, true
}

func entryNetworkForm(form *extension.Schema, m *extension.Manifest) *extension.Schema {
	if form == nil {
		return nil
	}
	out := *form
	out.Fields = slices.Clone(form.Fields)
	for i := range out.Fields {
		list := &out.Fields[i]
		if !list.EntryList() || list.Items == nil {
			continue
		}
		item := *list.Items
		item.Fields = slices.Clone(list.Items.Fields)
		list.Items = &item
		for _, network := range m.Permissions.ConfiguredNetworks() {
			if network.Malformed || network.List != list.Name {
				continue
			}
			for j := range list.Items.Fields {
				if list.Items.Fields[j].Name == network.Field {
					list.Items.Fields[j].ClearsSecret = true
				}
			}
		}
	}
	return &out
}

func (ps *extensions) detail(ctx context.Context, p *extension.Extension) ExtensionDetail {
	m := p.Full
	l := ps.h.contextLang(ctx)
	form := p.L10n.Schema(l, p.Schema)  // the form's text in the request's language (#897); p.Schema is shared
	form = withoutIPhonePhones(p, form) // each iPhone's own consent, never set from a form (iphone.go)
	form = entryNetworkForm(form, m)
	d := ExtensionDetail{ExtensionView: ps.view(ctx, p), Publisher: m.Publisher, Homepage: m.Homepage, Origin: p.Record.Origin,
		PreviousVersion: p.Record.PreviousVersion, ReadOnly: p.ReadOnly(), Form: form, Permissions: extension.ExplainWith(l, m, ps.reg.Config(p)),
		Contributions: ps.contributionViews(p), Depends: ps.reg.DependenciesContext(ctx, m), ExtensionPack: m.ExtensionPack}
	// The Automatic runs rows are server-decided values in the request language; nil when the manifest has no jobs,
	// so the field is omitted from the answer.
	d.Schedules = ps.scheduleViews(ctx, p, l)
	if next := p.PendingBuiltin; next != nil {
		d.PendingPermissions = extension.AddedWithTranslations(l, m, next, ps.reg.Config(p), p.L10n)
		d.PendingDigest, d.PendingVersion = extension.Digest(next), next.Version
	}
	if version, builtin, ok := ps.reg.RollbackTargetFor(p); ok {
		d.Rollback = extwire.RollbackView{Available: true, Version: version}
		if builtin {
			d.Rollback.Target = "builtin"
		} else {
			d.Rollback.Target = "previous"
		}
	}
	if m.IsPack() {
		d.PackMembersFollow = true
		if cur := ps.reg.Snapshot(p.Record.ID); cur != nil {
			d.PackOff = cur.Record.PackOff
		}
		d.PackOn = ps.packMembersOn(p)
	}
	gone := []string{p.Record.ID}
	for _, member := range d.PackOn {
		gone = append(gone, member.ID)
	}
	d.TurnOffWarnings = ps.h.botTokenTurnOffWarnings(ctx, gone, l)
	if implied := ps.impliedEvents(p); len(implied) > 0 { // revocable: DELETE …/-/implied-events (event_scope_grants.go)
		d.Permissions = append(d.Permissions, extension.ImpliedEventsLine(l, implied))
	}
	if d.Permissions == nil {
		d.Permissions = []extension.PermissionLine{}
	}
	if who := principalOf(ctx); (who.Owner || who.Admin) && p.Legacy == nil && m.Runtime != nil &&
		(p.Record.Remote == nil || p.Record.AttachedPackage()) {
		d.DataDir = ps.reg.DataDir(p.Record.ID)
	}
	if m.NodeProgram() != nil { // not cua / ego / imessage: built in, their machines show as they always did
		d.NodeMachines = m.Node.Machines
		d.Form = nodeConfirmForm(l, form, m, d.Name)
	}
	caller := principalOf(ctx)
	for _, u := range ps.localizeUI(l, ps.uiPlaces("", "", extwire.UIPlatform(caller.Client), caller.UICapabilities)) {
		if u.Extension == p.Record.ID && extension.FullPage(u.Placement) {
			d.UI = append(d.UI, u)
		}
	}
	if !p.ReadOnly() { // hub.json's settings may hold keys: never sent
		d.Config, d.Revision = ps.reg.ConfigSnapshot(p)
		if p.Record.Source == extension.SourceDev {
			d.Revision = ""
		}
		set := ps.reg.SecretsSet(ctx, p)
		var plain map[string]string // read when a secret is set: shown by its end, or a reference
		loadPlain := func() {
			if plain == nil {
				plain, _ = ps.reg.Secrets(ctx, p.Record.ID)
			}
		}
		for _, s := range m.Secrets {
			if set[s.Name] {
				loadPlain()
			}
			shown := p.L10n.Secret(l, s)
			view := ExtensionSecretView{Name: s.Name, Title: shown.Title, Description: shown.Description, Required: s.Required, Set: set[s.Name]}
			if ref, ok := extension.ReferenceOf(plain[s.Name]); ok {
				view.Reference = ps.secretReferenceView(ctx, ref)
			} else {
				view.Hint = extension.SecretHint(s, plain[s.Name])
			}
			d.Secrets = append(d.Secrets, view)
		}
		if form != nil {
			var config map[string]json.RawMessage
			_ = json.Unmarshal(d.Config, &config)
			for _, f := range form.EntryListFields() {
				var entries []map[string]json.RawMessage
				_ = json.Unmarshal(config[f.Name], &entries)
				for _, entry := range entries {
					var id string
					if json.Unmarshal(entry["_id"], &id) != nil || id == "" {
						continue
					}
					if set[id] {
						loadPlain()
					}
					spec := *f.Secret
					view := ExtensionSecretView{Name: id, Title: spec.Title, Description: spec.Description, Required: spec.Required,
						Set: set[id], List: f.Name, EntryTitle: extensionEntryTitle(f, entry)}
					if ref, ok := extension.ReferenceOf(plain[id]); ok {
						view.Reference = ps.secretReferenceView(ctx, ref)
					} else {
						view.Hint = extension.SecretHint(spec, plain[id])
					}
					d.Secrets = append(d.Secrets, view)
				}
			}
		}
		d.SecretUsers = ps.secretUsers(ctx, p, l)
	}
	if p.Full != nil && len(p.Full.SecretProviders()) > 0 { // a read-only provider's rules apply all the same
		d.HandoffRules = ps.h.handoffRulesOf(ctx, p.Record.ID)
	}
	return d
}

func extensionEntryTitle(list extension.Field, entry map[string]json.RawMessage) string {
	for pass := range 2 {
		for _, field := range list.Items.Fields {
			if pass == 0 && field.Name != "name" {
				continue
			}
			var value string
			if json.Unmarshal(entry[field.Name], &value) == nil && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
	}
	return ""
}

// actorOr is actor, or def for the master token over loopback.
func actorOr(r *http.Request, def string) string {
	if principalOf(r.Context()).ID == "" {
		return def
	}
	return actor(r)
}

// actor is who changes a plugin, for its audit.
func actor(r *http.Request) string {
	p := principalOf(r.Context())
	if p.ID == "" {
		return "hub token"
	}
	return "device:" + p.ID
}

// fromThisMachine says whether r carries the master token over loopback: installing runs code on this machine, so
// only its owner there (`personad plugin`) may; a phone may not (docs/extensions/extensions.md "Installing"). The hub judged it and
// says so (extwire.HeaderOwner): its credentials stay with it.
func (h *Manager) fromThisMachine(r *http.Request) bool { return principalOf(r.Context()).Owner }

const extensionRequestMost = extension.ConfigMost + extension.SecretMost + 4096

func readExtensionJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, extensionRequestMost)).Decode(v); err != nil {
		writeExtensionResponseError(w, r, http.StatusBadRequest, "bad_request", err)
		return false
	}
	return true
}

func (ps *extensions) writeConfigConflict(w http.ResponseWriter, r *http.Request, id string) {
	type configState struct {
		Config   json.RawMessage `json:"config"`
		Revision string          `json:"revision"`
	}
	var current *configState
	if p := ps.reg.Snapshot(id); p != nil && !p.ReadOnly() && p.Record.Source != extension.SourceDev {
		var d ExtensionDetail
		d.Config, d.Revision = ps.reg.ConfigSnapshot(p)
		current = &configState{Config: d.Config, Revision: d.Revision}
	}
	message := extension.ErrSettingsMoved.Error()
	if i18n.FromRequest(r) != "" {
		message = i18n.Localize(extension.ErrSettingsMoved, ps.h.requestLang(r))
	}
	writeCode(w, http.StatusConflict, "settings_moved", message, map[string]any{"current": current})
}

func retentionChoice(r *http.Request, key string, body *bool, fallback bool) (bool, bool) {
	values, present := r.URL.Query()[key]
	if !present {
		if body != nil {
			return *body, true
		}
		return fallback, true
	}
	if body != nil || len(values) != 1 || !slices.Contains([]string{"1", "0", "true", "false"}, values[0]) {
		return false, false
	}
	return values[0] == "1" || values[0] == "true", true
}

func (ps *extensions) purgeMissing(w http.ResponseWriter, r *http.Request, id, actor string) bool {
	if ps.reg.Snapshot(id) != nil {
		return false
	}
	ps.packageMu.Lock()
	defer ps.packageMu.Unlock()
	warnings, err := leftover(ps.reg.PurgeRetained(r.Context(), id, actor), nil)
	switch {
	case errors.Is(err, os.ErrNotExist):
		writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
	case err != nil:
		writeExtensionResponseError(w, r, http.StatusConflict, "uninstall_failed", err)
	default:
		writeJSON(w, uninstalled(map[string]any{"ok": true, "removed_members": []string{}}, warnings))
	}
	return true
}

func (h *Manager) installConsent(w http.ResponseWriter, r *http.Request, preview, digest string, choice *bool) *http.Request {
	discard, valid := retentionChoice(r, "discard_retained", choice, false)
	if !valid {
		writeExtensionResponseError(w, r, http.StatusBadRequest, "bad_request", i18n.Err("configuration.bad_request"))
		return nil
	}
	if discard && !h.fromThisMachine(r) {
		writeExtensionResponseError(w, r, http.StatusForbidden, "this_machine_only", i18n.Err("hub-extension_routes.owner_only"))
		return nil
	}
	return r.WithContext(extension.WithInstallConsent(r.Context(), extension.PreviewRef{PreviewID: preview, Digest: digest, DiscardRetained: discard}))
}

func (h *Manager) extensionRoutes(api *http.ServeMux) {
	h.extensionUIRoutes(api)
	h.extensionImageRoutes(api)
	h.extensionUploadRoutes(api)
	h.extensionLogoRoutes(api)
	h.extensionSystemRoutes(api)
	h.marketRoutes(api)
	h.operationRoutes(api)
	h.upgradeRoutes(api)
	h.auditRoutes(api)
	h.extensionDevRoutes(api)
	h.storageRoutes(api)
	h.sandboxRoutes(api)
	h.contributionRoutes(api)
	h.offloadRoutes(api)
	h.cloudRoutes(api)
	h.declaredRoutes(api)
	ps := func() *extensions { return h.extensions }
	h.legacyExtensionRoutes(api, "/api/v1/plugins", "/api/v1/extensions")
	api.HandleFunc("GET /api/v1/extensions", func(w http.ResponseWriter, r *http.Request) {
		key := extKey(r, "extensions", "plugins")
		if ps() == nil {
			writeExtensionJSON(w, r, map[string]any{key: []ExtensionView{}})
			return
		}
		writeExtensionJSON(w, r, map[string]any{key: ps().listCtx(r.Context()), "can_install": ps().reg.HasStore(), "markets": h.marketStore() != nil && ps().reg.HasStore()})
	})
	// The hub's own routes under a plugin: what changes it is for a device with full rights.
	full := func(f func(w http.ResponseWriter, r *http.Request, p *extension.Extension)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if principalOf(r.Context()).Role != roleFull {
				writeExtensionResponseErr(w, r, http.StatusForbidden, i18n.ErrEnglish("extension-status.read_only_device"))
				return
			}
			var p *extension.Extension
			if ps() != nil {
				p = ps().reg.Snapshot(r.PathValue("id"))
			}
			if p == nil {
				writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
				return
			}
			r.SetPathValue("id", p.Record.ID) // Owner aliases route to the committed public identity.
			f(w, r, p)
		}
	}
	h.authRoutes(api, full)
	h.eventGrantRoutes(api, full)
	h.assistantDataRoutes(api, full)
	h.workspaceRoutes(api, full)
	// Installing, upgrading and removing run or delete code on this machine: the master token over loopback only.
	owner := func(f http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !h.fromThisMachine(r) {
				writeExtensionResponseError(w, r, http.StatusForbidden, "this_machine_only", i18n.Err("hub-extension_routes.owner_only"))
				return
			}
			if ps() == nil {
				writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "no_plugins", i18n.ErrEnglish("extension-status.not_set_up"))
				return
			}
			f(w, r)
		}
	}
	drain := owner(func(w http.ResponseWriter, r *http.Request) {
		var req ExtensionDrainRequest
		if !readExtensionJSON(w, r, &req) {
			return
		}
		if req.Action != "" && !req.Action.Valid() || req.TimeoutMS < 0 || req.TimeoutMS > int(maxDrainTimeout.Milliseconds()) {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "bad_request", errors.New("invalid drain action or timeout"))
			return
		}
		req.Reason = "manager_roll"
		writeJSON(w, h.DrainExtensions(r.Context(), req))
	})
	drainStatus := owner(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		req := ExtensionDrainRequest{Action: extension.DrainActionStatus, ExtensionIDs: drainIDs(q["id"])}
		if q.Has("timeout_ms") {
			ms, err := strconv.Atoi(q.Get("timeout_ms"))
			if err != nil || ms <= 0 || ms > int(maxDrainTimeout.Milliseconds()) {
				writeExtensionResponseError(w, r, http.StatusBadRequest, "bad_request", errors.New("invalid status timeout"))
				return
			}
			req.TimeoutMS = ms
		}
		writeJSON(w, h.DrainExtensions(r.Context(), req))
	})
	// marketOr is owner for installing, upgrading, rolling back and removing, or a device with full rights when it is a
	// plugin of a registered market (its package pinned by the market's index; docs/extensions/extensions.md "Extension marketplace").
	marketOr := func(w http.ResponseWriter, r *http.Request, ofMarket func() bool) bool {
		if ps() == nil {
			writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "no_plugins", i18n.ErrEnglish("extension-status.not_set_up"))
			return false
		}
		if h.fromThisMachine(r) || (principalOf(r.Context()).Role == roleFull && ofMarket()) {
			return true
		}
		writeExtensionResponseError(w, r, http.StatusForbidden, "this_machine_only", i18n.Err("hub-extension_routes.market_only"))
		return false
	}
	api.HandleFunc("GET /api/v1/extensions/{id}/-/{$}", full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
		p = ps().reg.Snapshot(p.Record.ID)
		if p == nil {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, ps().detail(r.Context(), p)))
	}))
	api.HandleFunc("PUT /api/v1/extensions/{id}/-/enabled", full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
		var in struct {
			Enabled bool `json:"enabled"`
			// Cascade: switching off one others depend on switches them off too (else 409 has_dependents).
			Cascade bool `json:"cascade"`
		}
		if !readExtensionJSON(w, r, &in) {
			return
		}
		warnings, ok := h.switchExtension(w, r, p, in.Enabled, in.Cascade, actor(r))
		if !ok {
			return
		}
		d, ok := ps().switched(r.Context(), p.Record.ID, warnings)
		if !ok {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, d))
	}))
	api.HandleFunc("POST /api/v1/extensions/{id}/-/restart", full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
		if err := ps().restart(r.Context(), p, actor(r)); err != nil {
			writeExtensionResponseError(w, r, http.StatusConflict, "disabled", err)
			return
		}
		d, ok := ps().detailSnapshot(r.Context(), p.Record.ID)
		if !ok {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, d))
	}))
	api.HandleFunc("PUT /api/v1/extensions/{id}/-/config", full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
		var in struct {
			Config           json.RawMessage `json:"config"`
			ExpectedRevision json.RawMessage `json:"expected_revision"`
		}
		if !readExtensionJSON(w, r, &in) {
			return
		}
		reg := ps().reg
		revision, err := extensionConfigExpectedRevision(reg, p, in.ExpectedRevision)
		if err != nil {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "bad_request", err)
			return
		}
		if p.Record.ID == imessageExtensionID { // one Mac only, the other named (imessage_extension.go)
			if fe := h.imessageOneMac(in.Config); fe != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				// The sentence alone as the error too: the web app shows it as is (the Chinese "not saved: …"), not as
				// "machines: …".
				_ = json.NewEncoder(w).Encode(map[string]any{"error": fe.Message, "code": "invalid_config", "field": fe.Path, "message": fe.Message})
				return
			}
		}
		// The iPhones that consented are each iPhone's own word, kept as stored (iphone.go).
		kept, err := h.keepIPhonePhones(p, in.Config)
		if err != nil { // never the request's own phones: refused, not passed on
			writeExtensionResponseError(w, r, http.StatusInternalServerError, "internal", err)
			return
		}
		in.Config = kept
		// Only an opted-in full editor may change entry lists (entry_lists=1) or plain object lists (object_lists=1).
		// An immediate save can explicitly preserve both while still receiving the opted-in detail; older full-config
		// drafts always preserve the hub's current arrays.
		preserveEntries := r.URL.Query().Get("preserve_entries") == "1"
		preserveLists := r.URL.Query().Get("entry_lists") != "1" || preserveEntries
		preserveObjects := r.URL.Query().Get("object_lists") != "1" || preserveEntries
		cleared, err := reg.SaveConfigPreserving(r.Context(), p.Record.ID, in.Config, actor(r), preserveLists, preserveObjects, revision)
		if err != nil {
			var fe *extension.FieldError
			if errors.As(err, &fe) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": fe.Text(h.requestLang(r)), "code": "invalid_config", "field": fe.Path, "message": fe.MessageText(h.requestLang(r))})
				return
			}
			if errors.Is(err, extension.ErrSettingsMoved) {
				ps().writeConfigConflict(w, r, p.Record.ID)
				return
			}
			if writeSettingsCheckError(w, r, err) {
				return
			}
			status, code := http.StatusConflict, "read_only"
			if errors.Is(err, extension.ErrSecretNotCleared) {
				status, code = http.StatusInternalServerError, "secret_not_cleared"
			}
			if len(cleared) == 0 {
				writeExtensionResponseError(w, r, status, code, err)
				return
			}
			summary := i18n.Localize(err, h.contextLang(r.Context()))
			extra := map[string]any{"secrets_cleared": cleared}
			if i18n.FromRequest(r) != "" {
				var detail string
				summary, detail = extensionErrorCopy(h.requestLang(r), err, "extension-status.failed")
				if detail != "" {
					extra["detail"] = detail
				}
			}
			writeCode(w, status, code, summary, extra)
			return
		}
		p = ps().reg.Snapshot(p.Record.ID)
		if p == nil {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		if p.Full != nil && len(p.Full.Items(codeIntelPoint)) > 0 {
			h.codeIntelChanged() // the computers it runs on may have changed
		}
		d := ps().detail(r.Context(), p)
		if len(cleared) > 0 {
			d.SecretsCleared = cleared
		}
		writeExtensionJSON(w, r, detailOut(r, d))
	}))
	api.HandleFunc("PUT /api/v1/extensions/{id}/-/secrets/{name}", full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
		var in struct {
			Value string `json:"value"`
			// Reference instead of a value (op://…): the owner's standing approval to hand this extension its value.
			Reference string `json:"reference"`
		}
		if !readExtensionJSON(w, r, &in) {
			return
		}
		set := func() error {
			return ps().reg.SetSecret(r.Context(), p.Record.ID, r.PathValue("name"), in.Value, actor(r))
		}
		switch {
		case in.Reference != "" && in.Value != "":
			writeExtensionResponseError(w, r, http.StatusBadRequest, "invalid_secret", i18n.Err("extension-status.secret_value_or_reference"))
			return
		case in.Reference != "":
			set = func() error {
				return ps().reg.SetSecretReference(r.Context(), p.Record.ID, r.PathValue("name"), in.Reference, actor(r))
			}
		}
		if err := set(); err != nil {
			code := "invalid_secret"
			if errors.As(err, new(keyNeedsURLError)) { // a direct usage source's key is for its address (extension_usage_query.go)
				code = "needs_url"
			}
			if writeSettingsCheckError(w, r, err) {
				return
			}
			writeExtensionResponseError(w, r, http.StatusBadRequest, code, err)
			return
		}
		d, ok := ps().detailSnapshot(r.Context(), p.Record.ID)
		if !ok {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, d))
	}))
	// An Always rule of a hand-off of the provider's values (secret_handoff_rules.go): removed, the next hand-off asks.
	api.HandleFunc("DELETE /api/v1/extensions/{id}/-/handoff-rules/{rule}", full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
		n, err := h.removeHandoffRules(r.Context(), p.Record.ID, r.PathValue("rule"))
		if err != nil {
			writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "rules_unavailable", err)
			return
		}
		if n == 0 {
			writeExtensionResponseError(w, r, http.StatusNotFound, "no_rule", i18n.Err("hub-extension_routes.no_handoff_rule"))
			return
		}
		h.logf("plugin %s: hand-off rule %s removed by %s", p.Record.ID, r.PathValue("rule"), actor(r)) // a rule's id: hex
		d, ok := ps().detailSnapshot(r.Context(), p.Record.ID)
		if !ok {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, d))
	}))
	api.HandleFunc("DELETE /api/v1/extensions/{id}/-/secrets/{name}", full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
		if err := ps().reg.DeleteSecret(r.Context(), p.Record.ID, r.PathValue("name"), actor(r)); err != nil {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "invalid_secret", err)
			return
		}
		d, ok := ps().detailSnapshot(r.Context(), p.Record.ID)
		if !ok {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, d))
	}))

	api.HandleFunc("POST /api/v1/extensions/-/preview", owner(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Source  string `json:"source"`
			Upgrade string `json:"upgrade,omitempty"`
			// Async: answer at once with the operation, and preview in the background (#3277).
			Async bool `json:"async,omitempty"`
		}
		if !readExtensionJSON(w, r, &in) {
			return
		}
		kind := opInstall
		if in.Upgrade != "" {
			kind = opUpgrade
		}
		job := previewJob{kind: kind, id: in.Upgrade, actor: opActor(r, "personad extension"), lang: h.requestLang(r),
			run: func(ctx context.Context) (*extension.Preview, error) {
				pv, err := ps().reg.Preview(ctx, in.Source, in.Upgrade)
				if err != nil {
					return nil, err
				}
				h.resolveBundle(extension.WithoutProgress(ctx), pv, "")
				return pv, nil
			}}
		op, pv, err := h.launch(r.Context(), job, nil, in.Async)
		switch {
		case in.Async:
			h.writeOp(w, op)
		case err != nil:
			writeExtensionResponseError(w, r, http.StatusBadRequest, "invalid_plugin", err)
		default:
			writeExtensionJSON(w, r, withOperation(pv.In(h.requestLang(r)), op))
		}
	}))
	api.HandleFunc("POST /api/v1/extensions/-/install", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			PreviewID       string `json:"preview_id"`
			Digest          string `json:"permissions_digest"`
			DiscardRetained *bool  `json:"discard_retained,omitempty"`
			// Bundle are the previews that install with it (its preview's bundle), each with its digest.
			Bundle []bundleRef `json:"bundle,omitempty"`
			Async  bool        `json:"async,omitempty"`
		}
		if !readExtensionJSON(w, r, &in) || !marketOr(w, r, func() bool { return h.ofMarketPreview(in.PreviewID, in.Bundle) }) {
			return
		}
		r = h.installConsent(w, r, in.PreviewID, in.Digest, in.DiscardRetained)
		if r == nil {
			return
		}
		h.installRequest(w, r, "", in.PreviewID, in.Digest, in.Bundle, in.Async, "install_failed")
	})
	api.HandleFunc("POST /api/v1/extensions/{id}/-/upgrade", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ApproveBuiltin  bool        `json:"approve_builtin,omitempty"`
			DiscardRetained *bool       `json:"discard_retained,omitempty"`
			PreviewID       string      `json:"preview_id"`
			Digest          string      `json:"permissions_digest"`
			Bundle          []bundleRef `json:"bundle,omitempty"`
			Async           bool        `json:"async,omitempty"`
		}
		if !readExtensionJSON(w, r, &in) || !marketOr(w, r, func() bool { return !in.ApproveBuiltin && h.ofMarketPreview(in.PreviewID, in.Bundle) }) {
			return
		}
		if in.ApproveBuiltin {
			if in.PreviewID != "" || len(in.Bundle) != 0 || in.Async || in.DiscardRetained != nil || r.URL.Query().Has("discard_retained") {
				writeExtensionResponseError(w, r, http.StatusBadRequest, "bad_request", i18n.Err("configuration.bad_request"))
				return
			}
			plugins, id := ps(), r.PathValue("id")
			plugins.packageMu.Lock()
			defer plugins.packageMu.Unlock()
			if err := plugins.reg.ApproveBuiltinUpgrade(r.Context(), id, in.Digest, actor(r)); err != nil {
				writeExtensionChangeError(w, r, http.StatusConflict, "upgrade_failed", err)
				return
			}
			writeExtensionJSON(w, r, detailOut(r, plugins.detail(r.Context(), plugins.reg.Snapshot(id))))
			return
		}
		r = h.installConsent(w, r, in.PreviewID, in.Digest, in.DiscardRetained)
		if r != nil {
			h.installRequest(w, r, r.PathValue("id"), in.PreviewID, in.Digest, in.Bundle, in.Async, "upgrade_failed")
		}
	})
	fromMarket := func(r *http.Request) func() bool {
		return func() bool {
			p := ps().reg.Snapshot(r.PathValue("id"))
			return p != nil && extension.FromMarket(p.Record.Origin) != ""
		}
	}
	api.HandleFunc("POST /api/v1/extensions/{id}/-/rollback", func(w http.ResponseWriter, r *http.Request) {
		if ps := ps(); ps != nil {
			ps.packageMu.Lock()
			defer ps.packageMu.Unlock()
		}
		if !marketOr(w, r, fromMarket(r)) {
			return
		}
		p, err := h.rollbackExtension(r.Context(), r.PathValue("id"), actorOr(r, "personad extension"))
		if err != nil {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "rollback_failed", err)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, ps().detail(r.Context(), p)))
	})
	// An installed package attached to its program running on its own, and back (extension.Registry.Attach): from this
	// machine only, as installing from remote: is (it names sockets here).
	api.HandleFunc("POST /api/v1/extensions/{id}/-/attach", owner(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Source string `json:"source"` // remote:rpc=<socket>,http=<socket>
		}
		if !readExtensionJSON(w, r, &in) {
			return
		}
		ps().packageMu.Lock()
		defer ps().packageMu.Unlock()
		p, err := ps().reg.Attach(r.Context(), r.PathValue("id"), in.Source, actorOr(r, "personad extension"))
		if err != nil {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "attach_failed", err)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, ps().detail(r.Context(), p)))
	}))
	api.HandleFunc("POST /api/v1/extensions/{id}/-/detach", owner(func(w http.ResponseWriter, r *http.Request) {
		ps().packageMu.Lock()
		defer ps().packageMu.Unlock()
		p, err := ps().reg.Detach(r.Context(), r.PathValue("id"), actorOr(r, "personad extension"))
		if err != nil {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "detach_failed", err)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, ps().detail(r.Context(), p)))
	}))
	api.HandleFunc("DELETE /api/v1/extensions/{id}/-/{$}", func(w http.ResponseWriter, r *http.Request) {
		if !marketOr(w, r, fromMarket(r)) {
			return
		}
		id, q, who := r.PathValue("id"), r.URL.Query(), actorOr(r, "personad extension")
		keepData, valid := retentionChoice(r, "keep_data", nil, true)
		if !valid {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "bad_request", i18n.Err("configuration.bad_request"))
			return
		}
		if !keepData && h.fromThisMachine(r) && ps().purgeMissing(w, r, id, who) {
			return
		}
		// cascade=1: the extensions that depend on it are switched off (else 409 has_dependents); members=1: a pack's
		// members go with it.
		h.uninstallOp(w, r, id, uninstallOptions{keepData: keepData, members: q.Get("members") == "1", cascade: q.Get("cascade") == "1", owner: h.fromThisMachine(r), failureStatus: http.StatusBadRequest, actor: who}, q.Get("async") == "1")
	})

	// A plugin's program on a computer: the app's requests to it (extension_nodes.go).
	api.HandleFunc("/api/v1/extensions/{id}/-/machines/{mid}/", h.serveNodeExtensionHTTP)
	api.HandleFunc("/api/v1/extensions/{id}/", func(w http.ResponseWriter, r *http.Request) {
		// Resolve the reserved owner controls before looking up a program or forwarding any bytes.
		if r.PathValue("id") == "-" {
			switch r.URL.Path {
			case "/api/v1/extensions/-/drain":
				if r.Method != http.MethodPost {
					w.Header().Set("Allow", http.MethodPost)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				drain(w, r)
				return
			case "/api/v1/extensions/-/drain-status":
				if r.Method != http.MethodGet {
					w.Header().Set("Allow", http.MethodGet)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				drainStatus(w, r)
				return
			}
		}
		// A plugin can do anything the hub can (it may hold its token): not for an answer-only device. An extension
		// gets here with the scope to call this one (extensions.call:<id>).
		if answerOnly(r) {
			writeExtensionResponseErr(w, r, http.StatusForbidden, i18n.ErrEnglish("extension-status.read_only_device"))
			return
		}
		id := r.PathValue("id")
		var hp *hubExtension
		if ps() != nil {
			hp = ps().get(id)
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/extensions/"+id)
		// /transcription/ and /meeting-audio/ are the manager's only: meeting audio never comes from an app.
		if hp == nil || hp.proxy == nil || hp.proc == nil || strings.HasPrefix(rest, "/-/") || transcriptionPath(rest) || meetingAudioPath(rest) {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		if err := h.dispatchHTTP(hp, w, r); err != nil {
			writeExtensionResponseErr(w, r, http.StatusBadGateway, fmt.Errorf("plugin %s is not answering: %w", id, err))
		}
	})
}

func (manager *Manager) dispatchHTTP(runtime *hubExtension, out http.ResponseWriter, req *http.Request) error {
	end, err := runtime.proc.BeginHTTP(req.Context())
	if err != nil {
		return err
	}
	defer end()
	if req.Context().Value(installationHTTP{}) != nil {
		ctx, cancel := context.WithTimeout(req.Context(), host.ReadyWithin)
		defer cancel()
		if err := runtime.proc.Wait(ctx); err != nil {
			return err
		}
	}
	manager.setCallerHeaders(req)
	runtime.serveExtensionHTTP(out, req)
	return nil
}

// listCtx is list with the request's context (for what needs the database).
func (ps *extensions) listCtx(ctx context.Context) []ExtensionView {
	out := []ExtensionView{}
	for _, p := range ps.reg.Snapshots() {
		out = append(out, ps.view(ctx, p))
	}
	return out
}

// nodeConfirmForm is the form with the computers' field asking before a machine is switched on (x-confirm), unless the
// manifest asks something of its own: switching one on starts a program there (plan "7" "Showing permissions"). A copy:
// the plugin's own schema is shared.
func nodeConfirmForm(l i18n.Lang, s *extension.Schema, m *extension.Manifest, name string) *extension.Schema {
	if s == nil {
		return nil
	}
	out := *s
	out.Fields = slices.Clone(s.Fields)
	for i := range out.Fields {
		if out.Fields[i].Name == m.Node.Machines && out.Fields[i].Confirm == "" {
			out.Fields[i].Confirm = i18n.T(l, "hub-extension_routes.node_confirm", i18n.Args{"name": name})
		}
	}
	return &out
}

// ofMarketPreview says whether preview previewID and the previews of its bundle are a registered market's, which a
// device with full rights may install. An install uses its previews up while its operation still runs. So when the
// registry no longer has previewID, it still counts if a market's install took over the operation that was waiting
// for consent with it (claimOpOfPreview): a second install of it (a double click, two clients) is then
// installing_already while that install runs, and fails as an expired preview after it ended, instead of 403
// this_machine_only. That holds as long as the claimed operation is kept (opKeep, opMost, or until it is deleted);
// then it is 403 again. A bundle member the registry still has must be a market's either way; one that is gone cannot
// be installed. The registry is asked first: an install claims its preview before using it up.
func (h *Manager) ofMarketPreview(previewID string, bundle []bundleRef) bool {
	reg := h.extensions.reg
	ok, elsewhere := reg.PreviewMarketOf(previewID) != "", false
	for _, b := range bundle {
		if reg.PreviewMarketOf(b.PreviewID) == "" {
			ok = false
			elsewhere = elsewhere || reg.PreviewOf(b.PreviewID) != nil
		}
	}
	return ok || (!elsewhere && reg.PreviewOf(previewID) == nil && h.claimedByMarket(previewID))
}

// installRequest is an install (upgrade "") or upgrade call as an operation: the one its preview made, or a new one.
// async answers 202 with it at once; else the answer is the extension's detail, as it always was.
func (h *Manager) installRequest(w http.ResponseWriter, r *http.Request, upgrade, previewID, digest string, refs []bundleRef, async bool, code string) {
	ps := h.extensions
	actor := actorOr(r, "personad extension")
	op, err := h.opForInstall(ps.reg.PreviewOf(previewID), previewID, opActor(r, actor), h.requestLang(r))
	if err != nil {
		writeExtensionResponseError(w, r, http.StatusConflict, "installing_already", err)
		return
	}
	if async {
		ctx := context.WithoutCancel(r.Context())
		go func() { _, _ = h.installOp(ctx, op, upgrade, previewID, digest, refs, actor) }()
		h.writeOp(w, op)
		return
	}
	p, err := h.installOp(r.Context(), op, upgrade, previewID, digest, refs, actor)
	if err != nil {
		writeExtensionChangeError(w, r, http.StatusBadRequest, code, err)
		return
	}
	writeExtensionJSON(w, r, withOperation(detailOut(r, ps.detail(r.Context(), p)), op))
}
