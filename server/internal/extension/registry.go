package extension

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Where a plugin comes from.
const (
	SourceBuiltin   = "builtin"   // compiled into personad; a row keeps its switch and settings
	SourceHubJSON   = "hub.json"  // hub.json's plugins[]: read-only here, never in the database
	SourceInstalled = "installed" // a package installed on the hub's machine, or a remote plugin
)

// SecretMost is the largest secret value kept.
const SecretMost = 16 << 10

// Record is a plugin's row (table plugins): what the user installed and chose.
type Record struct {
	standardBuiltin bool
	// memoryOnlyBuiltin marks a compiled standard built-in whose slot had no persisted installation at load.
	// It is process state only: never stored, marshaled or sent to a client. The first owner write inserts the
	// row and clears it. Runtime identity uses the nonzero generation below until then.
	memoryOnlyBuiltin bool
	superseded        *Record  // original installation, immutable while the compiled program serves its slot
	ID                string   `json:"id"`
	StorageID         string   `json:"storage_id,omitempty"`
	PreviousID        string   `json:"previous_id,omitempty"`
	Aliases           []string `json:"aliases,omitempty"`
	// Transaction-only compare-and-swap guards. ExpectedOrigin is a pointer so an expected empty origin is checked
	// too; nil means the caller does not pin it.
	ExpectedSource    string           `json:"-"`
	ExpectedOrigin    *string          `json:"-"`
	ExpectedUpdatedAt time.Time        `json:"-"`
	Reconnect         *storageDecision `json:"-"`
	ExpectedRetention time.Time        `json:"-"`
	ExpectedID        string           `json:"-"`
	ExpectedVersion   string           `json:"-"`
	ExpectedConfig    json.RawMessage  `json:"-"`
	// BuiltinPredecessor marks state handed to a same-ID official package by the host.
	BuiltinPredecessor bool `json:"builtin_predecessor,omitempty"`
	// LegacyDataOwner is durable proof that this installed row continues a real persisted built-in installation.
	// Unlike BuiltinPredecessor it is never set for a handoff from an in-memory shell without a stored predecessor.
	LegacyDataOwner bool `json:"-"`
	// PredatesOwnerProof preserves a pre-migration default for this installation only.
	PredatesOwnerProof bool `json:"-"`
	// DeleteSecrets removes these sealed rows in the same transaction as the record write.
	DeleteSecrets []string `json:"-"`
	// PutSecrets seals and saves these names in the same transaction as a first installation insert.
	PutSecrets      map[string]string `json:"-"`
	NewInstallation bool              `json:"-"`
	Source          string            `json:"source"`
	Origin          string            `json:"origin,omitempty"`
	// MarketKey is the verified market key (official, or a private market's owner key) captured from this installed package's
	// catalog entry, never inferred from the market's current mutable identity.
	MarketKey       string `json:"market_key,omitempty"`
	PackageDigest   string `json:"-"`
	Version         string `json:"version"`
	PreviousVersion string `json:"previous_version,omitempty"`
	// PreviousOrigin and PreviousMarketKey are PreviousVersion's own Origin and MarketKey, kept by the upgrade that
	// replaced it so a rollback restores that version's provenance, never the newer one's. An empty PreviousOrigin
	// (a row upgraded before they were kept) is no snapshot: a rollback then drops the verified key.
	PreviousOrigin    string `json:"previous_origin,omitempty"`
	PreviousMarketKey string `json:"previous_market_key,omitempty"`
	// PreviousPackageDigest is PreviousVersion's full package fingerprint, captured by the upgrade that replaced it.
	// Rows upgraded before fingerprints were kept leave it empty; rollback then verifies what it can and applies the
	// legacy policy for non-official packages. It is never exposed in the API.
	PreviousPackageDigest string           `json:"-"`
	WebBundleLineage      webBundleLineage `json:"web_bundle_lineage,omitzero"`
	Manifest              json.RawMessage  `json:"manifest"`
	Granted               Permissions      `json:"granted"`
	GrantedDigest         string           `json:"granted_digest,omitempty"`
	Enabled               bool             `json:"enabled"`
	Config                json.RawMessage  `json:"config,omitempty"`
	Remote                *Remote          `json:"remote,omitempty"`
	// DisabledContributions are the contributions the user switched off ("<point>/<id>", docs/extensions/extensions.md "Contribution switches"):
	// they do not take effect while the rest of the extension runs. A connector's switch is the connector's own.
	DisabledContributions []string `json:"disabled_contributions,omitempty"`
	// PackOff, on an extension pack, are the members switching the pack off switched off (docs/extensions/extensions.md
	// "Dependencies, exports and packs", #1830): switching the pack back on turns these on again and no others.
	PackOff     []string  `json:"pack_off,omitempty"`
	InstalledAt time.Time `json:"installed_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (r Record) UsesPublicRuntime() bool {
	return r.Source == SourceInstalled || r.Source == SourceBuiltin && r.standardBuiltin
}

// SupersedesPackage reports whether a built-in still uses the independent installation's settings.
func (r Record) SupersedesPackage() bool { return r.superseded != nil }

// Remote is a plugin that runs elsewhere and is reached on these sockets.
type Remote struct {
	RPCSocket  string `json:"rpc_socket,omitempty"`
	HTTPSocket string `json:"http_socket,omitempty"`
	// Package: it is the installed package's program, attached (Attach); the package stays. Without it, the extension
	// was installed from remote: and has no package.
	Package bool `json:"package,omitempty"`
}

// AttachedPackage: an installed package whose program runs on its own and is reached on Remote's sockets (Attach). Its
// package stays installed and still takes effect (skills, instructions, gates); Detach runs it from there again.
func (r Record) AttachedPackage() bool {
	return r.Source == SourceInstalled && r.Remote != nil && r.Remote.Package
}

// Store keeps the registry (the hub's Postgres: tables plugins, plugin_secrets, plugin_audit).
type Store interface {
	Extensions(ctx context.Context) ([]Record, error)
	PutExtension(ctx context.Context, r Record) error
	// DeleteExtension deletes the row and its secrets.
	DeleteExtension(ctx context.Context, id string) error
	// ExtensionSecrets are the sealed secrets by name.
	ExtensionSecrets(ctx context.Context, id string) (map[string]string, error)
	PutExtensionSecret(ctx context.Context, id, name, sealed string) error
	DeleteExtensionSecret(ctx context.Context, id, name string) error
	AddExtensionAudit(ctx context.Context, id, action, actor string, detail json.RawMessage) error
}

// Sealer seals secrets with the manager's secret.key (the same as mail passwords and launchers' keys).
type Sealer interface {
	Seal(plain string) (string, error)
	Open(sealed string) (string, error)
}

// Extension is one registered extension.
type Extension struct {
	Record                Record
	bootstrapFailed       bool
	builtinDefaultEnabled bool
	PendingBuiltin        *Manifest `json:"-"`
	// Manifest is what takes effect: the manifest without the contributions the user switched off (Without). Full is
	// the manifest as installed: what the extension may do (permissions, the ids it holds) and every contribution the
	// user can switch.
	Manifest *Manifest
	Full     *Manifest
	Schema   *Schema
	// Dir is the package's directory ("" for one installed from remote: or a hub.json plugin).
	Dir string
	// L10n are the package's translations of its manifest's text (l10n.go), read with it; never changed after.
	L10n Translations
	// webBundles pins the verified bytes independently of the installed package directory.
	webBundles webBundleSnapshots
	// Problem is why it cannot run on this hub (engines, a missing package); it is then not started.
	Problem  string
	Warnings []string
	// problemErr retains the message for responses in the request's language; Problem stays the log/CLI text.
	problemErr error
	// Legacy is a hub.json plugin's entry, as written (its command is a path on the machine, not in a package).
	Legacy any
	// DevelopedSince is when a SourceDev one was first loaded. A reload is an installation of its own and keeps this.
	DevelopedSince time.Time
}

// WebBundleSnapshot returns a verified page from the installed package, when present.
func (p *Extension) WebBundleSnapshot(pageID string) *WebBundleSnapshot { return p.webBundles[pageID] }

// ReadOnly reports whether registry edits are blocked.
func (p *Extension) ReadOnly() bool {
	return p.readOnlyCode() != ""
}

func (p *Extension) readOnlyCode() string {
	switch {
	case errors.Is(p.problemErr, ErrIdentity):
		return "identity_conflict"
	case p.bootstrapFailed:
		return "bootstrap_failed"
	case p.Record.Source == SourceHubJSON:
		return "read_only"
	}
	return ""
}

// ProblemText is the compatibility problem in the client's language, when a translation is available.
func (p *Extension) ProblemText(l i18n.Lang) string {
	if p.Record.Source == SourceInstalled && errors.Is(p.problemErr, ErrIdentity) {
		_, err := p.ReadOnlyError()
		return i18n.Localize(err, l)
	}
	if p.problemErr != nil && p.problemErr.Error() == p.Problem {
		return i18n.ExtensionStatusText(l, i18n.Localize(p.problemErr, l))
	}
	return i18n.ExtensionStatusText(l, p.Problem)
}

// Change is what the registry tells the hub after it changed a plugin.
type Change struct {
	ID   string
	Kind string // installed | upgraded | rolled_back | removed | enabled | disabled | config | secret | attached | detached
	// Old is the plugin before the change (removed, upgraded, rolled back).
	Old *Extension
	// Actor is the audited operator for the plan-driven install/upgrade change ("admin UI", an automatic
	// upgrade actor, …); empty for changes not started by a plan.
	Actor string
}

// Registry is every plugin the hub knows: built-in, from hub.json and installed.
type Registry struct {
	storage    reconnectPolicy
	Bootstraps map[string]BuiltinBootstrap
	dir        string // <data dir>/plugins
	store      Store  // nil: nothing is kept (no database), nothing installs
	seal       Sealer
	build      int64
	platform   string

	// CheckPreexisting decides whether a standard module must serve an older
	// installation itself. A refusal isolates the package as an identity conflict.
	// Called with the operation lock held, outside mu so the host can verify the market.
	CheckPreexisting func(*Extension) (supersede bool, err error)

	// VerifyContribution checks a fresh package against the host's alias
	// contract and signed market. Called outside mu, like CanEnable.
	VerifyContribution func(context.Context, *Extension) VerifiedProvenance
	// OnChange is called after each change, outside the registry's lock.
	OnChange func(Change)
	// Logf is the hub's log (what Load did about an interrupted uninstall); nil: nothing is logged.
	Logf func(format string, args ...any)
	// LegacyReusedTools keeps reused host-tool links under tools/<slot>/machine-<name>-<hash>/bin
	// (deferring migration on Load and writing legacy-compatible paths on Install/Upgrade) while an
	// unconfirmed upgrade or an N-1 supervisor may still roll back to a pre-v11 binary.
	LegacyReusedTools func() bool
	// RemoteManifest asks a remote plugin for its manifest (the hub's host; initialize, or GET /manifest).
	RemoteManifest func(ctx context.Context, r Remote) (*Manifest, error)
	// CanEnable says why a plugin (its record and manifest) may not be on now, nil when it may: asked before it is
	// switched on, installed (on at once) or upgraded while on. A rollback is not asked (it goes back to a version
	// that ran; the hub rolls back a broken upgrade itself).
	CanEnable func(ctx context.Context, rec Record, m *Manifest) error
	// PlanCandidates gives the main preview the joint upgrade graph; PlanGuard keeps market trust unchanged while committing.
	PlanCandidates func(context.Context, *Manifest, string) []*Manifest
	PlanGuard      func(context.Context, []*Preview) (func(), error)
	// HeldInstall says why package m may not be previewed for a new install while its module is switched off
	// (HoldModule), nil when it may; the host then turns the module on before it commits. official: the official market
	// signed the package. Nil refuses every one with ErrIdentity.
	HeldInstall func(ctx context.Context, m *Manifest, official bool) error
	// InitialInstallEnabled decides a genuinely new install record's Enabled
	// value; nil keeps the default on. An error fails the install before write.
	InitialInstallEnabled func(ctx context.Context, id string) (bool, error)
	// BoundSecrets names the secrets of p that hold only for its configuration old, so changing it to next deletes
	// them (a direct usage source's key goes with its HTTPS address, docs/extensions/extensions.md "Usage extensions").
	// Both are the configurations with the schema's defaults. SetConfig deletes them before it saves next, in the same
	// operation SetSecret runs in, so a secret never pairs with a configuration it was not set for. Nil: none.
	BoundSecrets func(p *Extension, old, next json.RawMessage) []string
	// SecretNeeds says why secret name of p may not be set under its configuration config (with the defaults), nil
	// when it may: SetSecret asks it in the same operation SetConfig runs in. Nil: any may.
	SecretNeeds func(p *Extension, name string, config json.RawMessage) error
	// SettingsCheck asks an extension that declares settings_check whether its settings and secrets as they would be
	// after a change work (#5906): an error saves nothing. Called outside the registry's operation, with the values in
	// plain text, never kept.
	SettingsCheck        func(ctx context.Context, p *Extension, config json.RawMessage, secrets map[string]string) error
	MeetingTranscription func(context.Context, *Extension, *bool) (bool, error)
	// TriageRulesExempt says a package manifest does not need the conventional top-level triage_rules setting even
	// though it contributes an inbox connector: its inbox role is admitted as a compiled-in connector's official
	// hand-off successor and the host runs the same inbox admission as for the built-in (#16271, the imessage
	// package). The source and verifiedOfficial arguments carry the install provenance the registry established, so
	// the composition root limits the exemption to the verified official-market hand-off slot; the manifest's id and
	// shape alone never prove its source. The composition root owns the product-specific shape; nil keeps the
	// generic gate for every package.
	TriageRulesExempt func(m *Manifest, source Source, verifiedOfficial bool) bool
	// HostClaim reports whether package m (with its install source and the market's
	// verifiedOfficial signature) may declare contribution id under point even though
	// the hub reserves that id, because the composition has a host-managed offer or a
	// verified successor for the slot. The composition owns the product-specific rule;
	// the manifest id alone never proves the source. Nil keeps the strict hub-ownership
	// rule for every point.
	HostClaim func(m *Manifest, source Source, verifiedOfficial bool, point, id string) bool
	// MayRemove says why the installed extension of rec may not leave now, nil when it may: asked before it is uninstalled,
	// whether its data stays or not, and before an upgrade or a rollback gives its slot another id. Nil: any may.
	MayRemove func(ctx context.Context, rec Record) error

	operationMu sync.Mutex // serializes package/record changes, including plan recovery and cleanup
	planProblem error      // while a commit confirmation or package recovery is unresolved, no new writes; wait for a reload
	mu          registryMu // Unlock advances the write generation that MCPToolOffers' cache is keyed by
	extensions  map[string]*Extension
	mcpOffers   atomic.Pointer[mcpToolOffers]
	// settingsEpoch is odd while a mutation is active and even after its last overlapping mutation finishes.
	settingsEpoch  map[string]uint64
	settingsActive map[string]int
	reserved       map[string]map[string]string // point → contribution id → who has it (the hub's own)
	previews       map[string]*Preview
	now            func() time.Time
	// yields: built-in plugins an installed one of the same id takes the place of (Yields); yielded: those put aside.
	handoffs map[string]bool
	// autoHandoffs are the built-in ids whose host explicitly opted into the
	// unattended built-in-to-market handoff (AllowAutoBuiltinHandoff).
	autoHandoffs map[string]bool
	yields       map[string]bool
	yielded      map[string]*Extension
	// devSecrets are the secrets of the extensions being written (SourceDev), in memory only.
	devSecrets map[string]map[string]string
	// refSchemes: the schemes each extension's secrets reference, by id (secret_refs.go), noted at each read.
	refSchemes map[string][]string
	// readiness is the dependency check's last answer for the plugins' lease round (readiness_cache.go).
	readiness readinessCache
	// keptOff are built-in extensions held off whatever their rows say (KeepOff).
	keptOff map[string]*keptOff
	// moduleHolds: the ids of modules an installed extension may supply (HoldModule), each with whether the modules
	// setting switched it off. dormant: the rows of those ids Load set aside (dormant.go).
	moduleHolds map[string]moduleHold
	dormant     map[string]Record
}

// keptOff is a built-in held off (KeepOff): what switching it on answers, and its row's own switch. The hold is not
// the owner's choice, so it never reaches the database: a row written meanwhile keeps the switch it had (put).
type keptOff struct {
	why error
	row bool // the row's switch; the default AddBuiltin was given while there is no row
}

// RegistryOption sets a host-owned hook on a new registry.
type RegistryOption func(*Registry)

// WithInitialInstallEnabled supplies InitialInstallEnabled for a host that
// decides a fresh alias install's initial state from its saved module switch.
func WithInitialInstallEnabled(enabled func(ctx context.Context, id string) (bool, error)) RegistryOption {
	return func(r *Registry) { r.InitialInstallEnabled = enabled }
}

// NewRegistry is a registry for the hub of build, keeping packages under dir.
func NewRegistry(dir string, store Store, seal Sealer, build int64, options ...RegistryOption) *Registry {
	r := &Registry{dir: dir, store: store, seal: seal, build: build, platform: runtime.GOOS + "-" + runtime.GOARCH,
		extensions: map[string]*Extension{}, reserved: map[string]map[string]string{}, previews: map[string]*Preview{}, now: time.Now,
		handoffs: map[string]bool{}, autoHandoffs: map[string]bool{}, yields: map[string]bool{}, yielded: map[string]*Extension{},
		moduleHolds: map[string]moduleHold{}, dormant: map[string]Record{}}
	for _, option := range options {
		option(r)
	}
	return r
}

// Yields marks the built-in plugin id as one an installed plugin of the same id takes the place of, while it moves out
// of personad into a package (Telegram, docs/plans/plan-extensions.md): installing that plugin puts the built-in aside (the hub
// stops its program before the installed one starts), uninstalling it brings the built-in back.
func (r *Registry) Yields(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.yields[id] = true
}

// yielding says whether cur is a built-in an installed plugin may take the place of. Called with r.mu held.
func (r *Registry) yielding(cur *Extension) bool {
	return cur != nil && cur.Record.Source == SourceBuiltin && r.yields[cur.Record.ID]
}

// Dirs.
func (r *Registry) installedDir(id, version string) string {
	return filepath.Join(r.dir, "installed", id, version)
}

// DataDir is a plugin's own directory for its caches and data (deleted with it).
func (r *Registry) DataDir(id string) string { return filepath.Join(r.dir, "data", r.storageKey(id)) }

// HasStore says whether installs are possible.
func (r *Registry) HasStore() bool { return r.store != nil }

// Reserve marks contribution ids the hub has itself (its built-in connectors), so no plugin takes them.
func (r *Registry) Reserve(point string, ids ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reserved[point] == nil {
		r.reserved[point] = map[string]string{}
	}
	for _, id := range ids {
		r.reserved[point][id] = "the hub"
	}
}

// AddHubJSON registers a hub.json plugin: its manifest made by the hub from the entry (legacy is the entry).
func (r *Registry) AddHubJSON(m *Manifest, legacy any, enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.extensions[m.ID] != nil {
		return fmt.Errorf("plugin %q: duplicate id", m.ID)
	}
	raw, _ := json.Marshal(m)
	mutation := r.settingsWriteLocked(m.ID)
	r.extensions[m.ID] = &Extension{Record: Record{ID: m.ID, Source: SourceHubJSON, Version: m.Version, Manifest: raw,
		Granted: m.Permissions, GrantedDigest: Digest(m), Enabled: enabled}, Manifest: m.Without(nil), Full: m, Legacy: legacy}
	mutation.finishLocked()
	return nil
}

// AddBuiltin registers a plugin compiled into personad (its program at dir, if any). Its switch and settings come
// from its row once Load reads it; enabled is the default.
func (r *Registry) AddBuiltin(m *Manifest, dir string, enabled bool) error {
	return r.addBuiltin(m, dir, enabled, nil, false)
}

func (r *Registry) AddStandardBuiltin(m *Manifest, enabled bool, translations Translations) error {
	if m.Permissions.FullHub() {
		return errors.New("standard built-ins must use named hub scopes")
	}
	if _, err := CheckEngines(m, r.build); err != nil {
		return err
	}
	if err := r.checkAdmission(m, Source{Kind: SourceBuiltin}, false); err != nil {
		return err
	}
	return r.addBuiltin(m, "", enabled, translations, true)
}

func (r *Registry) addBuiltin(m *Manifest, dir string, enabled bool, translations Translations, standard bool) error {
	schema, err := ParseSchema(m.Configuration)
	if err != nil {
		return err
	}
	if err := m.checkSpeechProvider(schema); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.extensions[m.ID] != nil {
		return fmt.Errorf("plugin %q: duplicate id", m.ID)
	}
	if standard {
		if err := r.conflictsBuiltin(m); err != nil {
			return err
		}
	}
	row := builtinRecord(m, standard)
	row.Enabled = enabled
	mutation := r.settingsWriteLocked(m.ID)
	r.extensions[m.ID] = &Extension{Record: row, Manifest: m.Without(row.DisabledContributions), Full: m,
		Schema: schema, Dir: dir, L10n: translations, builtinDefaultEnabled: enabled}
	mutation.finishLocked()
	return nil
}

func builtinRecord(m *Manifest, standard bool) Record {
	row := Record{ID: m.ID, Source: SourceBuiltin, standardBuiltin: standard}
	if standard {
		row.DisabledContributions = m.StartsOff(nil, nil)
	}
	row.adoptBuiltinManifest(m)
	return row
}

// AddBuiltinTranslated is AddBuiltin for a manifest written in English, with its text in the other languages (a
// built-in has no package to read l10n/ from).
func (r *Registry) AddBuiltinTranslated(m *Manifest, dir string, enabled bool, ts Translations) error {
	return r.addBuiltin(m, dir, enabled, ts, false)
}

// KeepOff holds the built-in extension id (registered, before Load) switched off whatever its row says; switching it
// on answers why. For a built-in that took over a hub.json entry written disabled (docs/extensions/extensions.md "Built-in voice extension"):
// hub.json has the last word on it, its settings and secrets stay editable, and its row keeps its own switch for when
// hub.json lets it run.
func (r *Registry) KeepOff(id string, why error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.extensions[id]
	if p == nil || p.Record.Source != SourceBuiltin {
		return
	}
	if r.keptOff == nil {
		r.keptOff = map[string]*keptOff{}
	}
	r.keptOff[id] = &keptOff{why: why, row: p.Record.Enabled}
	p.Record.Enabled = false
}

// Load reads the rows: installed plugins, and the switches and settings of built-in ones. A row whose package is gone
// or that this hub cannot run is kept and listed with its problem.
func (r *Registry) Load(ctx context.Context) error {
	unlock, err := r.beginOperation()
	if err != nil {
		return err
	}
	defer unlock()
	r.bootstrapBuiltins(ctx)
	defer r.isolateConflicts()
	if r.store == nil {
		return nil
	}
	// Before reading rows, restore the row a removed default-on built-in would
	// have had on a server that really ran it; Load then sets it aside as the
	// orphan the existing takeover adopts (#45504).
	if backfill, ok := r.store.(RetiredBuiltinBackfillStore); ok {
		r.backfillRetiredBuiltins(ctx, backfill)
	}
	rows, err := r.store.Extensions(ctx)
	if err != nil {
		return err
	}
	r.recoverUninstalls(ctx, rows) // before the rows are read: a package put back is found where its row says
	if !r.useLegacyReusedTools() {
		r.migrateReusedTools() // move any legacy tools/<id>/machine-<name> links into machine-tools/<id>/<name>
	}
	r.mu.Lock()
	r.dropStalePreviews()
	clear(r.dormant)
	clear(r.refSchemes)
	persisted := make(map[string]bool, len(rows))
	for _, row := range rows {
		persisted[row.ID] = true
		persisted[row.StorageKey()] = true
		for _, name := range row.Aliases {
			persisted[name] = true
		}
		cur := r.extensions[row.ID]
		if cur != nil && cur.bootstrapFailed {
			continue
		}
		if r.holdsDormant(row, cur) {
			r.dormant[row.ID] = row
			continue
		}
		switch {
		case row.Source == SourceBuiltin && cur != nil && cur.Record.Source == SourceBuiltin:
			mutation := r.settingsWriteLocked(row.ID)
			r.loadBuiltinRow(cur, row)
			mutation.finishLocked()
		case row.Source == SourceInstalled && cur != nil && cur.Record.Source == SourceBuiltin && r.handoffs[row.ID]:
			r.loadHandoff(ctx, cur, row)
		case row.Source == SourceInstalled && cur == nil:
			mutation := r.settingsWriteLocked(row.ID)
			r.extensions[row.ID] = r.loadInstalledRow(ctx, row)
			mutation.finishLocked()
		case row.Source == SourceInstalled && r.yielding(cur):
			mutation := r.settingsWriteLocked(row.ID)
			r.yielded[row.ID] = cur
			r.extensions[row.ID] = r.loadInstalledRow(ctx, row)
			mutation.finishLocked()
		}
	}
	for id, p := range r.extensions {
		// A standard built-in with no row under its id, storage key or any alias owns its slot only in memory.
		if p.Record.Source == SourceBuiltin && p.Record.standardBuiltin && p.Record.InstalledAt.IsZero() &&
			!persisted[id] && !persisted[p.Record.StorageKey()] {
			r.markMemoryOnlyLocked(p)
		}
	}
	r.mu.Unlock()
	err = r.prepareStandardBuiltins(ctx, rows)
	r.refreshAllReferences(ctx)
	return err
}

// Older hubs preferred a slot registered on this boot, then the lowest ID.
// A past handoff alone does not give an installed package that priority.
// Turning off the incumbent and restarting releases the other enabled row.
func (r *Registry) isolateConflicts() {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := sortedKeys(r.extensions)
	admitted := make(map[string]*Extension)
	for _, compiled := range []bool{true, false} {
		for _, id := range ids {
			p := r.extensions[id]
			inSlot := p.Record.Source == SourceBuiltin || r.yielded[id] != nil
			if !p.Record.Enabled || p.Problem != "" || inSlot != compiled {
				continue
			}
			if err := exclusiveConflict(admitted, p.Manifest); err != nil {
				p.Problem, p.problemErr = err.Error(), err
			} else {
				admitted[id] = p
			}
		}
	}
}

// markMemoryOnlyLocked gives a rowless compiled standard built-in its stable runtime generation. Called with
// r.mu held; the marker itself never leaves the process.
func (r *Registry) markMemoryOnlyLocked(p *Extension) {
	if p == nil || p.Record.Source != SourceBuiltin || !p.Record.standardBuiltin || !p.Record.InstalledAt.IsZero() {
		return
	}
	p.Record.memoryOnlyBuiltin = true
	p.Record.InstalledAt = r.now().UTC().Truncate(time.Microsecond)
	p.Record.UpdatedAt = p.Record.InstalledAt
	if len(p.Record.Config) == 0 {
		// A persisted fresh row always carried an empty configuration object; keep the same snapshot and
		// no-op config comparison without writing that row.
		p.Record.Config = json.RawMessage(`{}`)
	}
}

func (r *Registry) prepareStandardBuiltins(ctx context.Context, rows []Record) error {
	var failures []error
	for _, provider := range r.List() {
		row := provider.Record
		if row.Source != SourceBuiltin || !row.standardBuiltin || !row.Enabled || provider.Problem != "" || provider.PendingBuiltin != nil {
			continue
		}
		// A memory-only built-in runs on its compiled identity and generation; admission still applies, but there
		// is no default row to write. Only an existing row whose compiled grants or version moved is refreshed.
		if row.memoryOnlyBuiltin {
			if err := r.canEnable(ctx, row, provider.Manifest); err != nil {
				r.mu.Lock()
				provider.Problem, provider.problemErr = err.Error(), err
				r.mu.Unlock()
				failures = append(failures, fmt.Errorf("plugin %s: %w", row.ID, err))
			}
			continue
		}
		index := slices.IndexFunc(rows, func(saved Record) bool { return saved.ID == row.ID })
		if index < 0 {
			// A row under another public id or alias holds this name: this is an identity conflict, not an empty
			// slot. Bootstrap usually isolated it already; built-ins without a migration marker are checked here.
			if slices.ContainsFunc(rows, func(saved Record) bool {
				return saved.StorageKey() == row.StorageKey() || slices.Contains(saved.Aliases, row.ID)
			}) {
				err := ErrIdentity
				r.mu.Lock()
				provider.Problem, provider.problemErr = err.Error(), err
				r.mu.Unlock()
				failures = append(failures, fmt.Errorf("plugin %s: %w", row.ID, err))
			}
			continue
		}
		saved := rows[index]
		if !row.SupersedesPackage() && (saved.Source != SourceBuiltin || saved.StorageKey() != row.StorageKey()) {
			err := ErrIdentity
			r.mu.Lock()
			provider.Problem, provider.problemErr = err.Error(), err
			r.mu.Unlock()
			failures = append(failures, fmt.Errorf("plugin %s: %w", row.ID, err))
			continue
		}
		if saved.GrantedDigest == row.GrantedDigest && saved.Version == row.Version {
			continue
		}
		row.ExpectedID, row.ExpectedVersion, row.ExpectedUpdatedAt = row.ID, saved.Version, saved.UpdatedAt
		err := r.canEnable(ctx, row, provider.Manifest)
		if err == nil && row.SupersedesPackage() {
			continue // Only owner edits should write the retained package.
		}
		var revision time.Time
		if err == nil {
			revision, err = r.write(ctx, row)
		}
		r.mu.Lock()
		if err != nil {
			provider.Problem, provider.problemErr = err.Error(), err
			failures = append(failures, fmt.Errorf("plugin %s: %w", row.ID, err))
		} else {
			provider.Record.UpdatedAt = revision
			if row.memoryOnlyBuiltin {
				provider.Record.memoryOnlyBuiltin = false
			}
		}
		r.mu.Unlock()
	}
	return errors.Join(failures...)
}

// loadBuiltinRow restores the saved preferences onto the compiled manifest with r.mu held.
func (r *Registry) loadBuiltinRow(p *Extension, row Record) {
	if p.Record.standardBuiltin {
		var approved Manifest
		if err := strict(row.Manifest, &approved); err != nil || approved.ID != row.ID || row.Granted.FullHub() {
			p.Record.Enabled = false
			p.Problem, p.problemErr = ErrIdentity.Error(), ErrIdentity
			return
		}
		approved.Permissions = row.Granted
		if MorePermissions(&Extension{Record: row, Full: &approved}, p.Full) {
			schema, err := ParseSchema(approved.Configuration)
			if err != nil {
				p.Record.Enabled = false
				p.Problem, p.problemErr = err.Error(), err
				return
			}
			approved.Runtime = p.Full.Runtime
			p.PendingBuiltin, p.Full, p.Schema = p.Full, &approved, schema
		}
		if !row.Enabled || p.PendingBuiltin != nil {
			p.Record.Version, p.Record.Manifest = row.Version, row.Manifest
			p.Record.Granted, p.Record.GrantedDigest = row.Granted, row.GrantedDigest
		}
	}
	r.loadBuiltinSettings(p, row)
}

// Keep the compiled program and its grants separate from the owner's choices.
func (r *Registry) loadBuiltinSettings(p *Extension, row Record) {
	p.Record.Enabled, p.Record.Config = row.Enabled, row.Config
	p.Record.LegacyDataOwner = row.LegacyDataOwner
	p.Record.PredatesOwnerProof = row.PredatesOwnerProof
	if held := r.keptOff[row.ID]; held != nil {
		held.row, p.Record.Enabled = row.Enabled, false
	}
	p.Record.PackOff = row.PackOff
	p.Record.DisabledContributions = row.DisabledContributions
	p.Manifest = p.Full.Without(row.DisabledContributions)
	p.Record.InstalledAt, p.Record.UpdatedAt = row.InstalledAt, row.UpdatedAt
}

func (r *Registry) loadInstalledRow(ctx context.Context, row Record) *Extension {
	p := r.fromRow(row)
	if p.Problem == "" && len(p.Full.WebBundleItems()) > 0 {
		sealed, err := verifyWebPackageFor(ctx, p.Full, p.Dir, r.platform, restorePackage)
		if err != nil {
			p.Warnings = append(p.Warnings, err.Error())
		} else {
			p.webBundles = sealed
		}
	}
	return p
}

// fromRow is an installed plugin as its row says.
func (r *Registry) fromRow(row Record) *Extension {
	row.clearBaseline()
	row.NewInstallation = false
	row.Reconnect = nil
	row.ExpectedRetention = time.Time{}
	row.ExpectedConfig, row.DeleteSecrets = nil, nil
	p := &Extension{Record: row}
	// An attached program is not the signed package (Attach refuses one that holds a reserved host).
	official := row.Remote == nil && row.hasOfficialMarketKey()
	source, _ := ProvenanceOf(p)
	m, err := ParseStored(row.Manifest)
	if err == nil && m.ID != row.ID && len(m.MCPTools()) != 0 {
		// Admission uses the manifest id, while dispatch uses the installed id.
		err = ErrIdentity
	}
	if err == nil {
		err = errors.Join(checkReservedRepositoryHosts(m, official), r.checkReservedChannels(m, source, official),
			errors.Join(r.mcpToolFamilyClashes(m, source, official)...))
	}
	if err != nil {
		var loose Manifest
		_ = json.Unmarshal(row.Manifest, &loose)
		loose.ID = row.ID
		dropReservedRepositoryItems(&loose, official)
		r.dropReservedChannels(&loose, source, official)
		p.Manifest, p.Full = &loose, &loose
		p.problemErr = i18n.Err("extension-status.manifest_unreadable", i18n.Args{"err": err.Error()})
		p.Problem = p.problemErr.Error()
		return p
	}
	p.Full, p.Manifest = m, m.Without(row.DisabledContributions)
	p.Schema, _ = ParseSchema(m.Configuration)
	if err := checkEntrySecretNamespace(m, p.Schema, row.Config); err != nil {
		p.problemErr = err
		p.Problem = err.Error()
	}
	if row.Remote == nil || row.AttachedPackage() {
		p.Dir = r.installedDir(row.StorageKey(), row.Version)
		if !hasManifest(p.Dir) {
			p.problemErr = i18n.Err("extension-status.package_missing", i18n.Args{"path": p.Dir})
			p.Problem = p.problemErr.Error()
		} else {
			var warnings []string
			p.L10n, warnings = ReadTranslations(p.Dir)
			p.Warnings = append(p.Warnings, warnings...)
		}
	}
	if w, err := CheckEngines(m, r.build); err != nil {
		p.Problem = err.Error()
		p.problemErr = err
	} else if w != "" {
		p.Warnings = append(p.Warnings, w)
	}
	p.Warnings = append(p.Warnings, m.Lint()...)
	return p
}

// List is every plugin, by id.
func (r *Registry) List() []*Extension {
	r.mu.Lock()
	defer r.mu.readUnlock()
	out := make([]*Extension, 0, len(r.extensions))
	for _, p := range r.extensions {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Record.ID < out[j].Record.ID })
	return out
}

// Snapshots is every plugin, by id, as stable snapshots. Manifests (raw and parsed) and schemas are immutable and
// shared; mutable records and their other slices are copied under the registry lock.
func (r *Registry) Snapshots() []*Extension {
	r.mu.Lock()
	defer r.mu.readUnlock()
	return r.snapshotsLocked()
}

// CatalogSnapshots includes the installed packages whose module switch currently holds their settings dormant.
// Capture the settings epochs under the same lock so a catalog read cannot
// pair an installation with its replacement's settings.
func (r *Registry) CatalogSnapshots() ([]*Extension, []Record, map[string]uint64) {
	r.mu.Lock()
	defer r.mu.readUnlock()
	var dormant []Record
	for _, row := range r.dormant {
		if row.Source == SourceInstalled && r.extensions[row.ID] == nil {
			dormant = append(dormant, snapshotExtension(&Extension{Record: row}).Record)
		}
	}
	return r.snapshotsLocked(), dormant, maps.Clone(r.settingsEpoch)
}

func (r *Registry) snapshotsLocked() []*Extension {
	out := make([]*Extension, 0, len(r.extensions))
	for _, p := range r.extensions {
		out = append(out, snapshotExtension(p))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Record.ID < out[j].Record.ID })
	return out
}

// Get is the plugin with id, nil when there is none.
func (r *Registry) Get(id string) *Extension {
	r.mu.Lock()
	defer r.mu.readUnlock()
	return r.extensions[r.canonicalID(id)]
}

// Snapshot is an extension's stable state for one process specification. Parsed manifests, schemas and legacy
// configuration are immutable and shared; the mutable record and its slices are copied under the registry lock.
func (r *Registry) Snapshot(id string) *Extension {
	r.mu.Lock()
	defer r.mu.readUnlock()
	return snapshotExtension(r.extensions[r.canonicalID(id)])
}

func snapshotExtension(p *Extension) *Extension {
	if p == nil {
		return nil
	}
	out := *p
	// The raw manifest is shared, not copied: the registry only ever replaces Record.Manifest with new bytes (load,
	// upgrade, rollback) and never writes into them, so a snapshot cannot see a later manifest change (#40134).
	out.Record.Config = slices.Clone(p.Record.Config)
	out.Record.ExpectedConfig = slices.Clone(p.Record.ExpectedConfig)
	if p.Record.ExpectedOrigin != nil {
		origin := *p.Record.ExpectedOrigin
		out.Record.ExpectedOrigin = &origin
	}
	out.Record.DeleteSecrets = slices.Clone(p.Record.DeleteSecrets)
	out.Record.PutSecrets = maps.Clone(p.Record.PutSecrets)
	out.Record.Aliases = slices.Clone(p.Record.Aliases)
	out.Record.Granted.Network = slices.Clone(p.Record.Granted.Network)
	out.Record.Granted.Hub = slices.Clone(p.Record.Granted.Hub)
	if p.Record.Granted.Browser != nil {
		browser := *p.Record.Granted.Browser
		browser.Sites = slices.Clone(browser.Sites)
		out.Record.Granted.Browser = &browser
	}
	if p.Record.Granted.Storage != nil {
		storage := *p.Record.Granted.Storage
		storage.Keys = slices.Clone(storage.Keys)
		storage.Patterns = slices.Clone(storage.Patterns)
		out.Record.Granted.Storage = &storage
	}
	if grant := p.Record.Granted.Secrets; grant != nil {
		out.Record.Granted.Secrets = &SecretsPermission{Keys: slices.Clone(grant.Keys)}
	}
	out.Record.DisabledContributions = slices.Clone(p.Record.DisabledContributions)
	out.Record.PackOff = slices.Clone(p.Record.PackOff)
	if p.Record.Remote != nil {
		remote := *p.Record.Remote
		out.Record.Remote = &remote
	}
	out.Warnings = slices.Clone(p.Warnings)
	return &out
}

// HubScopeAllowed checks the live permission record while holding the registry lock. Callers must not read the
// pointer returned by Get to authorize a request: SetEnabled can change its record concurrently. The legacy full-hub
// grant covers every scope but the ones only granted by name (InEveryScope).
func (r *Registry) HubScopeAllowed(id, scope string) bool {
	r.mu.Lock()
	defer r.mu.readUnlock()
	p := r.extensions[id]
	return p != nil && p.Record.Enabled && p.Problem == "" &&
		((p.Record.Granted.FullHub() && InEveryScope(scope)) || slices.Contains(p.Record.Granted.Hub, scope))
}

// HubScopeGranted is HubScopeAllowed without the legacy full-hub grant: the user granted scope itself. For what
// did not exist under that grant (models: a purpose of its own in Settings › Models).
func (r *Registry) HubScopeGranted(id, scope string) bool {
	r.mu.Lock()
	defer r.mu.readUnlock()
	p := r.extensions[id]
	return p != nil && p.Record.Enabled && p.Problem == "" && slices.Contains(p.Record.Granted.Hub, scope)
}

// GrantedSettingStrings are the strings in the top-level list setting key (the schema's default where the user saved
// none) of every enabled, compatible extension the user granted scope by name (HubScopeGranted), sorted, each once. A
// value that is not a list of strings counts as none.
func (r *Registry) GrantedSettingStrings(scope, key string) []string {
	type held struct {
		schema *Schema
		raw    json.RawMessage
	}
	var granted []held
	r.mu.Lock()
	for _, p := range r.extensions {
		if p.Record.Enabled && p.Problem == "" && slices.Contains(p.Record.Granted.Hub, scope) {
			granted = append(granted, held{p.Schema, slices.Clone(p.Record.Config)})
		}
	}
	r.mu.readUnlock()
	var out []string
	for _, g := range granted {
		var settings map[string]json.RawMessage
		var list []string
		if json.Unmarshal(g.schema.Effective(g.raw), &settings) == nil && json.Unmarshal(settings[key], &list) == nil {
			out = append(out, list...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// SendsAsUser says whether extension id, enabled and compatible, has a connector contribution with this id that
// declares sends_as_user (ConnectorItem.SendsAsUser). It reads the live record under the registry lock, like
// HubScopeAllowed, and the manifest as installed (Full: what the user agreed to), not the one without the contributions
// switched off: a connector's switch is the connector's own (SwitchedElsewhere, Settings › Connectors), which neither
// takes it out of the manifest nor stops a send that already happened from being recorded.
func (r *Registry) SendsAsUser(id, contribution string) bool {
	r.mu.Lock()
	defer r.mu.readUnlock()
	p := r.extensions[id]
	if p == nil || !p.Record.Enabled || p.Problem != "" || p.Full == nil {
		return false
	}
	return slices.ContainsFunc(p.Full.SendsAsUser(), func(c ConnectorItem) bool { return c.ID == contribution })
}

// EventSubscribers snapshots the enabled, compatible extensions subscribed to topic. A nonempty anyOf (EventScopes)
// additionally requires an actual grant of one of those scopes (or the legacy full-hub grant, where InEveryScope);
// an empty one preserves the other event topics' rules. What a pre-#19435 install was granted by implication is the
// extension manager's to add (extmgr/event_scope_grants.go).
func (r *Registry) EventSubscribers(topic string, anyOf []string) []string {
	r.mu.Lock()
	defer r.mu.readUnlock()
	ids := []string{}
	for id, p := range r.extensions {
		if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil {
			continue
		}
		if !p.Record.Granted.HasAnyScope(anyOf) {
			continue
		}
		if slices.Contains(p.Manifest.Topics(), topic) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// ErrorReportTaker is an extension given error reports: its error_reports contributions that take source.
type ErrorReportTaker struct {
	Extension     string
	Contributions []string
}

// ErrorReportTakers snapshots the enabled, compatible extensions granted error_reports whose contributions (the ones
// switched on) take reports from source; source "" asks whether any takes some.
func (r *Registry) ErrorReportTakers(source string) []ErrorReportTaker {
	r.mu.Lock()
	defer r.mu.readUnlock()
	var out []ErrorReportTaker
	for id, p := range r.extensions {
		if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil || !p.Record.Granted.ErrorReports {
			continue
		}
		t := ErrorReportTaker{Extension: id}
		for _, it := range p.Manifest.ErrorReports() {
			if source == "" || len(it.Sources) == 0 || slices.Contains(it.Sources, source) {
				t.Contributions = append(t.Contributions, it.ID)
			}
		}
		if len(t.Contributions) > 0 {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Extension < out[j].Extension })
	return out
}

func (r *Registry) logf(format string, args ...any) {
	if r.Logf != nil {
		r.Logf(format, args...)
	}
}

// put keeps p's row (a built-in one gets its first row here) and says its revision, as write does. A built-in held
// off (KeepOff) is written with its row's own switch, not the hold.
func (r *Registry) put(ctx context.Context, row Record) (time.Time, error) {
	r.mu.Lock()
	if k := r.keptOff[row.ID]; k != nil {
		row.Enabled = k.row
	}
	r.mu.Unlock()
	return r.write(ctx, row)
}

// prepareFirstInsert turns a memory-only built-in edit into an insert: no old row may be compared or updated,
// and no expected configuration guards a row that does not exist. The runtime generation stays fixed while the
// revision advances once. Called with the operation lock held, on the write copy only.
func prepareFirstInsert(row *Record) {
	if !row.memoryOnlyBuiltin {
		return
	}
	row.clearBaseline()
	row.ExpectedConfig = nil
	row.NewInstallation = true
}

func (row Record) freshBuiltinShell() bool {
	return row.Source == SourceBuiltin && !row.InstalledAt.IsZero() && row.UpdatedAt.IsZero()
}

// pinBaseline makes the store write conditional on the slot still holding the row this plan was validated against.
// Origin is pinned even when empty, so a concurrent provenance change cannot be overwritten by a stale preview.
func (r *Record) pinBaseline(saved Record) {
	// Updates leave the migration-only column untouched, including a rollback to the compiled program.
	r.PredatesOwnerProof = saved.PredatesOwnerProof
	r.ExpectedID, r.ExpectedVersion = saved.ID, saved.Version
	r.ExpectedSource = saved.Source
	r.ExpectedUpdatedAt = saved.UpdatedAt
	origin := saved.Origin
	r.ExpectedOrigin = &origin
}

// clearBaseline drops the transaction-only compare-and-swap guards after a successful commit or for a path that
// intentionally inserts rather than updates an existing identity.
func (r *Record) clearBaseline() {
	r.ExpectedID, r.ExpectedVersion, r.ExpectedSource = "", "", ""
	r.ExpectedUpdatedAt = time.Time{}
	r.ExpectedOrigin = nil
}

// settingsRow pairs current owner choices with the original package identity.
// Keep the signed installation and its grants intact for an older manager.
func (row Record) settingsRow() Record {
	if row.superseded == nil {
		return row
	}
	saved := *row.superseded
	saved.Enabled, saved.Config = row.Enabled, row.Config
	saved.DisabledContributions, saved.PackOff = row.DisabledContributions, row.PackOff
	saved.UpdatedAt, saved.ExpectedUpdatedAt = row.UpdatedAt, row.UpdatedAt
	return saved
}

// write keeps row as it is, at the revision after its own (revisionAfter), and says that revision: the caller puts
// it in the record with the change, since storage binds an installation by it (#16920).
func (r *Registry) write(ctx context.Context, row Record) (time.Time, error) {
	if r.store == nil {
		return r.revisionAfter(row.UpdatedAt), nil // the revision and settings live until restart
	}
	row = row.settingsRow()
	prepareFirstInsert(&row)
	firstInsert := row.InstalledAt.IsZero()
	if row.InstalledAt.IsZero() {
		row.InstalledAt = r.now().UTC().Truncate(time.Microsecond)
	} else if row.freshBuiltinShell() {
		row.NewInstallation, row.ExpectedID, row.ExpectedVersion = true, "", ""
	}
	revision := row.UpdatedAt
	if firstInsert || row.freshBuiltinShell() {
		revision = row.InstalledAt
	}
	row.UpdatedAt = r.revisionAfter(revision)
	if row.Source == SourceInstalled {
		row.ExpectedID, row.ExpectedVersion = row.ID, row.Version
	}
	row.ExpectedSource = row.Source
	var err error
	if len(row.DeleteSecrets) > 0 || len(row.PutSecrets) > 0 {
		store, ok := r.store.(PlanStore)
		if !ok {
			return time.Time{}, fmt.Errorf("the store cannot delete secrets with the configuration")
		}
		err = store.PutExtensionPlan(ctx, []Record{row})
	} else {
		err = r.store.PutExtension(ctx, row)
	}
	var unknown *CommitUnknownError
	if errors.As(err, &unknown) {
		r.planProblem = err
	}
	if err == nil && row.Source == SourceBuiltin {
		r.mu.Lock()
		if current := r.extensions[row.ID]; current != nil && current.Record.Source == SourceBuiltin {
			if current.Record.InstalledAt.IsZero() {
				current.Record.InstalledAt = row.InstalledAt
			}
			if row.memoryOnlyBuiltin {
				current.Record.memoryOnlyBuiltin = false
				current.Record.UpdatedAt = row.UpdatedAt
			}
		}
		r.mu.Unlock()
	}
	if err != nil {
		return time.Time{}, err
	}
	return row.UpdatedAt, nil
}

// revisionAfter is the revision a write stores over a row at revision current. The database keeps the later of the
// one it is given and one microsecond past its own (#16754), at microsecond precision. Given the later of now and
// one microsecond past current, at that precision, it keeps exactly this one, so the record still matches its row.
func (r *Registry) revisionAfter(current time.Time) time.Time {
	next := r.now().Truncate(time.Microsecond)
	if floor := current.Truncate(time.Microsecond).Add(time.Microsecond); next.Before(floor) {
		return floor
	}
	return next
}

// Audit records what the hub changed about extension id outside the registry (its sandbox).
func (r *Registry) Audit(ctx context.Context, id, action, actor string, detail any) {
	r.audit(ctx, id, action, actor, detail)
}

func (r *Registry) audit(ctx context.Context, id, action, actor string, detail any) {
	if r.store == nil {
		return
	}
	b, _ := json.Marshal(detail)
	if detail == nil {
		b = []byte(`{}`)
	}
	_ = r.store.AddExtensionAudit(ctx, id, action, actor, b)
}

// settingsMutation fences one visible registry mutation. Its completion closes the seqlock before OnChange runs.
type settingsMutation struct {
	registry *Registry
	id       string
	once     sync.Once
}

func (r *Registry) settingsWrite(id string) *settingsMutation {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settingsWriteLocked(id)
}

// settingsWriteLocked starts before the first store write or in-memory change. Overlapping operations after their
// operation lock is released stay in one odd epoch until the last one finishes.
func (r *Registry) settingsWriteLocked(id string) *settingsMutation {
	if r.settingsEpoch == nil {
		r.settingsEpoch = map[string]uint64{}
	}
	if r.settingsActive == nil {
		r.settingsActive = map[string]int{}
	}
	if r.settingsActive[id] == 0 {
		r.settingsEpoch[id]++
	}
	r.settingsActive[id]++
	return &settingsMutation{registry: r, id: id}
}

func (m *settingsMutation) finishLocked() {
	if m == nil {
		return
	}
	m.once.Do(func() {
		r := m.registry
		r.settingsActive[m.id]--
		if r.settingsActive[m.id] == 0 {
			r.settingsEpoch[m.id]++
		}
	})
}

func (m *settingsMutation) finish() {
	if m == nil {
		return
	}
	m.registry.mu.Lock()
	m.finishLocked()
	m.registry.mu.Unlock()
}

func (m *settingsMutation) changed(c Change) {
	m.finish()
	if m.registry.OnChange != nil {
		m.registry.OnChange(c)
	}
}

// loadHandoff restores the signed successor and keeps the compiled rollback target. The caller holds r.mu.
func (r *Registry) loadHandoff(ctx context.Context, cur *Extension, row Record) {
	// A pre-existing, unrelated install keeps its own slot. It has no
	// authority to restore or expose a built-in under its identity.
	next := r.loadInstalledRow(ctx, row)
	if _, module := r.moduleHolds[row.ID]; module && cur.Record.standardBuiltin && !row.BuiltinPredecessor {
		var supersede bool
		var err error
		if r.CheckPreexisting != nil {
			r.mu.Unlock()
			supersede, err = r.CheckPreexisting(next)
			r.mu.Lock()
		}
		if err == nil {
			if supersede {
				cur.Record.superseded = &row
				r.loadBuiltinSettings(cur, row)
				r.extensions[row.ID] = cur
			} else {
				delete(r.handoffs, row.ID)
				r.extensions[row.ID] = next
			}
			return
		}
		// A refusal follows the normal identity conflict and recovery path.
	}
	r.yielded[row.ID] = cur
	if !row.VerifiedBuiltinPredecessor() || r.keptOff[row.ID] != nil {
		next.Problem = ErrIdentity.Error()
		next.problemErr = ErrIdentity
		next.Record.Enabled = false
		if r.Logf != nil {
			// Stored provenance is diagnostic only. It cannot authorize a handoff.
			source := "unofficial_or_unsigned"
			if row.hasOfficialMarketKey() {
				source = "official_market"
				if !row.BuiltinPredecessor {
					source = "legacy_official_market"
				}
			}
			r.Logf("extension identity_conflict id=%q source=%s disabled=true recovery=%q", row.ID, source, "personad extension uninstall "+row.ID+" --purge")
		}
	}
	r.extensions[row.ID] = next
}
