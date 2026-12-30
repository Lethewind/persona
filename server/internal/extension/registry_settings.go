package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Keep the localized message intact while preserving errors.Is(err, ErrIdentity).
type identityConflictError struct{ error }

func (e identityConflictError) Unwrap() []error { return []error{e.error, ErrIdentity} }

// ReadOnlyError returns the conflict code and localized reason for refusing edits.
func (p *Extension) ReadOnlyError() (string, error) {
	code := p.readOnlyCode()
	switch code {
	case "identity_conflict":
		return code, identityConflictError{i18n.Err("extension-status.identity_conflict", i18n.Args{"id": p.Record.ID})}
	case "bootstrap_failed":
		return code, i18n.Err("extension-status.bootstrap_failed", i18n.Args{"id": p.Record.ID})
	case "read_only":
		return code, i18n.Err("extension-status.read_only", i18n.Args{"id": p.Record.ID})
	}
	return "", nil
}

func (r *Registry) editable(id string) (*Extension, error) {
	return checkEditable(id, r.Get(id))
}

// editableSnapshot checks a stable snapshot for preparation outside the operation lock.
func (r *Registry) editableSnapshot(id string) (*Extension, error) {
	return checkEditable(id, r.Snapshot(id))
}

func checkEditable(id string, p *Extension) (*Extension, error) {
	if p == nil {
		return nil, i18n.Err("extension-status.extension_missing", i18n.Args{"id": id})
	}
	if _, err := p.ReadOnlyError(); err != nil {
		return nil, err
	}
	if p.Record.Source == SourceDev {
		return nil, i18n.Err("extension-status.dev_read_only", i18n.Args{"id": id})
	}
	return p, nil
}

// CheckEnable reports whether extension id may be switched to on now, without modifying state.
func (r *Registry) CheckEnable(ctx context.Context, id string, on bool) error {
	p, err := r.editableSnapshot(id)
	if err != nil {
		return err
	}
	if !on {
		return nil
	}
	r.mu.Lock()
	held := r.keptOff[p.Record.ID]
	r.mu.Unlock()
	if held != nil {
		return held.why
	}
	if !p.Record.Enabled {
		_, err := r.prepareEnable(ctx, p)
		return err
	}
	return nil
}

func (r *Registry) prepareEnable(ctx context.Context, p *Extension) (webBundleSnapshots, error) {
	r.mu.Lock()
	rec := snapshotExtension(p).Record
	err := exclusiveConflict(r.extensions, p.Manifest)
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := r.canEnable(ctx, rec, p.Manifest); err != nil {
		return nil, err
	}
	if rec.Source == SourceInstalled && p.Dir != "" {
		return verifyWebPackageFor(ctx, p.Full, p.Dir, r.platform, restorePackage)
	}
	return p.webBundles, nil
}

// SetEnabled switches a plugin on or off; on only when CanEnable lets it.
func (r *Registry) SetEnabled(ctx context.Context, id string, on bool, actor string) error {
	return r.setEnabled(ctx, id, on, nil, actor, nil)
}

func (registry *Registry) SetBuiltinEnabled(ctx context.Context, expected Record, on bool, actor string) error {
	return registry.setEnabled(ctx, expected.ID, on, nil, actor, &expected)
}

func (row *Record) adoptBuiltinManifest(manifest *Manifest) {
	row.Manifest, _ = json.Marshal(manifest)
	row.Version, row.Granted, row.GrantedDigest = manifest.Version, manifest.Permissions, Digest(manifest)
}

func (r *Registry) ApproveBuiltinUpgrade(ctx context.Context, id, digest, actor string) error {
	unlock, err := r.beginOperation()
	if err != nil {
		return err
	}
	defer unlock()
	old, err := r.editableSnapshot(id)
	if err != nil {
		return err
	}
	next := old.PendingBuiltin
	if next == nil || next.ID != id || digest != Digest(next) {
		return errPlanDigest
	}
	updated := snapshotExtension(old)
	updated.Full, updated.PendingBuiltin = next, nil
	updated.Schema, err = ParseSchema(next.Configuration)
	if err != nil {
		return err
	}
	row := &updated.Record
	if err := updated.Schema.CheckSaved(row.Config); err != nil {
		return err
	}
	if err := checkEntrySecretNamespace(next, updated.Schema, row.Config); err != nil {
		return err
	}
	row.DisabledContributions = next.StartsOff(old.Full, row.DisabledContributions)
	updated.Manifest = next.Without(row.DisabledContributions)
	row.adoptBuiltinManifest(next)
	if row.Enabled {
		if err := r.canEnable(ctx, *row, updated.Manifest); err != nil {
			return err
		}
	}
	r.mu.Lock()
	err = r.conflicts(next)
	if err == nil && row.Enabled {
		err = exclusiveConflict(r.extensions, updated.Manifest)
	}
	if err == nil {
		err = r.checkDependencyGraph(next)
	}
	r.mu.Unlock()
	if err != nil {
		return err
	}
	mutation := r.settingsWrite(id)
	defer mutation.finish()
	write := *row
	if row.MemoryOnlyBuiltin() {
		prepareFirstInsert(&write)
	} else {
		write.ExpectedID, write.ExpectedVersion, write.ExpectedUpdatedAt = id, old.Record.Version, old.Record.UpdatedAt
	}
	row.UpdatedAt, err = r.write(ctx, write)
	if err != nil {
		return err
	}
	row.memoryOnlyBuiltin = false
	r.mu.Lock()
	r.extensions[id] = updated
	r.mu.Unlock()
	unlock()
	r.audit(ctx, id, "upgrade", actor, map[string]any{"from": old.Record.Version, "to": next.Version, "permissions": next.Permissions})
	mutation.changed(Change{ID: id, Kind: "upgraded", Old: old})
	return nil
}

// SetPackEnabled switches extension pack id on or off and records, in the same write, the members switching it off
// switched off (Record.PackOff; nil when it goes on). The members themselves are switched by the caller.
func (r *Registry) SetPackEnabled(ctx context.Context, id string, on bool, packOff []string, actor string) error {
	if packOff == nil {
		packOff = []string{}
	}
	return r.setEnabled(ctx, id, on, packOff, actor, nil)
}

// setEnabled is SetEnabled; a non-nil packOff replaces the record's PackOff.
func (r *Registry) setEnabled(ctx context.Context, id string, on bool, packOff []string, actor string, expected *Record) error {
	unlock, err := r.beginOperation()
	if err != nil {
		return err
	}
	defer unlock()
	if expected != nil && !r.ContributionProvider(ctx, r.SnapshotExact(id)) {
		return ErrSettingsMoved
	}
	change, err := r.prepareSwitch(ctx, id, on, packOff, expected)
	if err != nil {
		return err
	}
	mutation := r.settingsWrite(change.row.ID)
	defer mutation.finish()
	revision, err := r.write(ctx, change.row)
	if err != nil {
		return err
	}
	r.mu.Lock()
	change.applyLocked(revision)
	r.mu.Unlock()
	unlock()
	event := change.event()
	r.audit(ctx, event.ID, event.Kind, actor, nil)
	mutation.changed(event)
	return nil
}

// Both individual switches and approved batches use the same admission checks,
// manifest adoption and sealed web bundles. Preparation has no visible effects.
type enabledChange struct {
	provider *Extension
	row      Record
	sealed   webBundleSnapshots
	held     *keptOff
	adopt    bool
}

func (r *Registry) prepareSwitch(ctx context.Context, id string, on bool, packOff []string, expected *Record) (enabledChange, error) {
	p, err := r.editable(id)
	if err != nil {
		return enabledChange{}, err
	}
	if expected != nil && (p.Record.ID != expected.ID || p.Record.Source != expected.Source ||
		p.Record.BuiltinPredecessor != expected.BuiltinPredecessor ||
		!p.Record.InstalledAt.Equal(expected.InstalledAt) || !p.Record.UpdatedAt.Equal(expected.UpdatedAt)) {
		return enabledChange{}, ErrSettingsMoved
	}
	id = p.Record.ID
	r.mu.Lock()
	held := r.keptOff[id]
	r.mu.Unlock()
	if on && held != nil {
		return enabledChange{}, held.why
	}
	sealed := p.webBundles
	if on && !p.Record.Enabled {
		if sealed, err = r.prepareEnable(ctx, p); err != nil {
			return enabledChange{}, err
		}
	}
	r.mu.Lock()
	row := p.Record
	if expected != nil {
		if row.memoryOnlyBuiltin {
			// The approval captured the same memory-only generation; there is no stored revision to pin.
			row.clearBaseline()
		} else {
			row.ExpectedID, row.ExpectedVersion, row.ExpectedUpdatedAt = expected.ID, expected.Version, expected.UpdatedAt
		}
	}
	prepareFirstInsert(&row)
	row.Enabled = on
	adopt := on && !p.Record.Enabled && row.Source == SourceBuiltin && row.standardBuiltin && p.PendingBuiltin == nil
	if adopt {
		row.adoptBuiltinManifest(p.Full)
	}
	if on && !p.Record.Enabled {
		row.WebBundleLineage = nextWebBundleLineage(p, row.MarketKey, sealed)
	}
	if packOff != nil {
		row.PackOff = slices.Clone(packOff)
		if len(row.PackOff) == 0 {
			row.PackOff = nil
		}
	}
	r.mu.Unlock()
	return enabledChange{p, row, sealed, held, adopt}, nil
}

func (change enabledChange) applyLocked(revision time.Time) {
	p, row := change.provider, change.row
	p.Record.Enabled = row.Enabled
	p.Record.memoryOnlyBuiltin = false
	if change.adopt {
		p.Record.Version, p.Record.Manifest = row.Version, row.Manifest
		p.Record.Granted, p.Record.GrantedDigest = row.Granted, row.GrantedDigest
	}
	p.Record.WebBundleLineage = row.WebBundleLineage
	p.webBundles = change.sealed
	p.Record.PackOff = row.PackOff
	p.Record.UpdatedAt = revision
	if held := change.held; held != nil {
		held.row = row.Enabled
	}
}

func (change enabledChange) event() Change {
	kind := map[bool]string{true: "enabled", false: "disabled"}[change.row.Enabled]
	return Change{ID: change.row.ID, Kind: kind}
}

// ForgetPackOff drops member from the PackOff of every pack that switched it off: the user switched it on or off
// themselves, so switching the pack back on leaves it as they chose.
func (r *Registry) ForgetPackOff(ctx context.Context, member string) error {
	unlock, err := r.beginOperation()
	if err != nil {
		return err
	}
	defer unlock()
	r.mu.Lock()
	member = r.canonicalID(member)
	var rows []Record
	var packs []*Extension
	same := func(id string) bool { return r.canonicalID(id) == member } // a member renamed since keeps its old id as an alias
	for _, p := range r.extensions {
		if slices.ContainsFunc(p.Record.PackOff, same) {
			row := snapshotExtension(p).Record
			row.PackOff = slices.DeleteFunc(row.PackOff, same)
			if len(row.PackOff) == 0 {
				row.PackOff = nil
			}
			rows, packs = append(rows, row), append(packs, p)
		}
	}
	r.mu.Unlock()
	var changed []*settingsMutation
	defer func() { // after the operation, as every write tells it
		unlock()
		for _, mutation := range changed {
			mutation.changed(Change{ID: mutation.id, Kind: "pack_off"})
		}
	}()
	for i, row := range rows {
		mutation := r.settingsWrite(row.ID)
		revision, err := r.put(ctx, row)
		if err != nil {
			mutation.finish()
			return err
		}
		r.mu.Lock()
		packs[i].Record.PackOff = row.PackOff
		packs[i].Record.UpdatedAt = revision
		r.mu.Unlock()
		changed = append(changed, mutation)
	}
	return nil
}

// SetConfig replaces a plugin's configuration defined by the host. An edit based on a prior read uses SaveConfig.
func (r *Registry) SetConfig(ctx context.Context, id string, raw json.RawMessage, actor string) error {
	_, err := r.SetConfigClearing(ctx, id, raw, actor)
	return err
}

// ErrSecretNotCleared: a secret the new configuration unbinds (BoundSecrets) could not be deleted, so the
// configuration was not saved.
var ErrSecretNotCleared = i18n.Err("extension-status.secret_not_cleared")

// SetConfigClearing is SetConfig saying which secrets the change deleted. Entry-list removals and address changes
// commit their secret deletions with the configuration. BoundSecrets retains its legacy fail-closed cleanup.
func (r *Registry) SetConfigClearing(ctx context.Context, id string, raw json.RawMessage, actor string) (cleared []string, err error) {
	return r.saveConfig(ctx, id, raw, actor, nil, nil, nil, false)
}

// SaveConfig commits a draft at its expected revision and checks it under the operation lock. An empty revision
// never matches a saved configuration.
func (r *Registry) SaveConfig(ctx context.Context, id string, raw json.RawMessage, actor string, preserveLists bool, expected string) ([]string, error) {
	return r.saveDraft(ctx, id, raw, actor, listSelector(preserveLists, preserveLists), expected)
}

func listSelector(entries, objects bool) func(*Schema) map[string]bool {
	return func(s *Schema) map[string]bool { return s.preservedLists(entries, objects) }
}

// SaveConfigPreservingFields restores the named lists from the revision being edited.
func (r *Registry) SaveConfigPreservingFields(ctx context.Context, id string, raw json.RawMessage, actor string, preserved map[string]bool, expected string) ([]string, error) {
	return r.saveDraft(ctx, id, raw, actor, func(*Schema) map[string]bool { return preserved }, expected)
}

func (r *Registry) saveDraft(ctx context.Context, id string, raw json.RawMessage, actor string, selectLists func(*Schema) map[string]bool, expected string) ([]string, error) {
	if program := r.Snapshot(id); program != nil && program.Schema.HasMeetingSwitch() {
		var err error
		raw, _, err = meetingDraft(raw)
		if err != nil {
			return nil, err
		}
	}
	return r.saveConfig(ctx, id, raw, actor, selectLists, &expected, nil, false)
}

// SaveConfigPreserving commits a draft like SaveConfig while preserving secret entry lists and plain object lists
// independently according to the caller's opt-in capabilities.
func (r *Registry) SaveConfigPreserving(ctx context.Context, id string, raw json.RawMessage, actor string, preserveEntryLists, preserveObjectLists bool, expected string) ([]string, error) {
	program := r.Snapshot(id)
	var want *bool
	if program != nil && program.Schema.HasMeetingSwitch() {
		var err error
		raw, want, err = meetingDraft(raw)
		if err != nil {
			return nil, err
		}
		if want != nil && (r.MeetingTranscription == nil || !program.SpeechAllowed()) {
			if program.PendingSpeechPermission() {
				return nil, ErrPendingPermissions
			}
			return nil, ErrSettingsMoved
		}
	}
	cleared, err := r.saveConfig(ctx, id, raw, actor, listSelector(preserveEntryLists, preserveObjectLists), &expected, nil, false)
	if err == nil && want != nil {
		_, err = r.MeetingTranscription(ctx, program, want)
	}
	return cleared, err
}

// SaveRuntimeConfig returns the exact commit revision while the operation lock is held.
func (r *Registry) SaveRuntimeConfig(ctx context.Context, id string, raw json.RawMessage, expected string) (string, error) {
	var committed string
	_, err := r.saveConfig(ctx, id, raw, "assistant", listSelector(true, true), &expected, &committed, false)
	return committed, err
}

// SaveConfigAndEnable commits the configuration and the enabled switch in one record write at the expected
// revision. A caller moving a legacy choice can therefore never leave the configuration saved while the extension
// is still off (or the reverse): either both become visible or neither does. Enabling goes through the same
// admission checks as SetEnabled. An empty revision never matches a saved configuration.
func (r *Registry) SaveConfigAndEnable(ctx context.Context, id string, raw json.RawMessage, actor, expected string) ([]string, error) {
	return r.saveConfig(ctx, id, raw, actor, listSelector(false, false), &expected, nil, true)
}

func (r *Registry) saveConfig(ctx context.Context, id string, raw json.RawMessage, actor string, selectLists func(*Schema) map[string]bool, expected *string, committed *string, enable bool) (cleared []string, err error) {
	p, err := r.editableSnapshot(id)
	if err != nil {
		return nil, err
	}
	if expected != nil && *expected != configRevision(p) {
		return nil, ErrSettingsMoved
	}
	var preserved map[string]bool
	if selectLists != nil {
		preserved = selectLists(p.Schema)
	}
	prepared, err := prepareEntryConfig(p, raw, preserved)
	if err != nil {
		return nil, err
	}
	// The secrets of an address that moves go in the same write, and settings_check never sees them with the new one.
	move := repositoryAddressMoveOf(p, prepared.raw)
	prepared.deleted = append(prepared.deleted, move.secrets...)
	checked, err := r.checkConfigSettings(ctx, p, prepared)
	if err != nil {
		return nil, err
	}
	unlock, err := r.beginOperation()
	if err != nil {
		return nil, err
	}
	defer unlock()
	p, err = r.editable(id)
	if err != nil {
		return nil, err
	}
	id = p.Record.ID
	current, currentRevision := r.savedSnapshot(p)
	if (expected != nil && *expected != currentRevision) || !bytes.Equal(compactConfig(current), prepared.base) {
		return nil, ErrSettingsMoved
	}
	if err := r.stillChecked(p, checked); err != nil {
		return nil, err
	}
	r.mu.Lock()
	err = r.checkRepositoryAddresses(p, prepared.raw)
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	enableChanged := false
	var switchChange enabledChange
	if enable && !p.Record.Enabled {
		// Prepare the switch under the same operation lock as the configuration write. Its admission and manifest
		// adoption checks are the ones SetEnabled performs; the resulting row is committed together with Config.
		switchChange, err = r.prepareSwitch(ctx, id, true, nil, nil)
		if err != nil {
			return nil, err
		}
		p = switchChange.provider
		enableChanged = true
	}
	if committed != nil && (p.Schema.HasMeetingSwitch() || len(prepared.deleted) > 0 || move.replaced || (r.BoundSecrets != nil && len(r.BoundSecrets(p, r.Config(p), p.Schema.Effective(prepared.raw))) > 0)) {
		return nil, ErrSettingsMoved
	}
	if expected != nil && bytes.Equal(compactConfig(prepared.raw), prepared.base) && !enableChanged {
		return nil, nil
	}
	var had map[string]string
	var readErr error
	memoryOnly := p.Record.MemoryOnlyBuiltin()
	if len(prepared.deleted) > 0 && r.store != nil && !memoryOnly {
		had, readErr = r.store.ExtensionSecrets(ctx, p.Record.StorageKey())
		if _, ok := r.store.(PlanStore); !ok {
			return nil, fmt.Errorf("%w: the store cannot delete entry secrets with the configuration", ErrSecretNotCleared)
		}
	}
	// Another repository address switches the extension off with the same write: turning it on again, beside the
	// permissions that name the new address, is agreeing to it. A first address does too when it cost a saved secret.
	switchOff := move.replaced || slices.ContainsFunc(move.secrets, func(name string) bool { _, ok := had[name]; return ok || readErr != nil })
	mutation := r.settingsWrite(id)
	defer mutation.finish()
	finish := func(err error) ([]string, error) {
		unlock()
		for _, name := range cleared {
			r.audit(ctx, id, "secret_delete", actor, map[string]any{"name": name, "why": "config"})
		}
		if err != nil {
			if len(cleared) > 0 { // the program runs again without them, on the configuration it had
				mutation.changed(Change{ID: id, Kind: "secret"})
			}
			return cleared, err
		}
		r.audit(ctx, id, "config", actor, nil) // not the values: they may be personal
		if enableChanged {
			r.audit(ctx, id, "enabled", actor, nil)
		}
		mutation.changed(Change{ID: id, Kind: "config"})
		if switchOff {
			r.audit(ctx, id, "disabled", actor, map[string]any{"why": "repository address"})
			mutation.changed(Change{ID: id, Kind: "disabled"})
		}
		return cleared, nil
	}
	boundCleared, clearErr := r.clearBound(ctx, p, prepared.raw)
	cleared = slices.Clone(boundCleared)
	if clearErr != nil {
		return finish(clearErr)
	}
	r.mu.Lock()
	row := p.Record
	if enableChanged {
		row = switchChange.row
	}
	switchOff = switchOff && row.Enabled
	row.Enabled = row.Enabled && !switchOff
	row.Config = prepared.raw
	row.DeleteSecrets = slices.Clone(prepared.deleted)
	if row.MemoryOnlyBuiltin() {
		// Nothing is persisted under this name yet: do not read or delete another installation's secrets, and
		// the insert below must not be compared against a configuration that does not exist.
		row.DeleteSecrets = nil
		prepared.deleted = nil
	} else if row.Source == SourceInstalled {
		row.ExpectedConfig = slices.Clone(prepared.base)
	}
	r.mu.Unlock()
	revision, err := r.put(ctx, row)
	if err != nil {
		var unknown *CommitUnknownError
		if errors.As(err, &unknown) {
			r.planProblem = err
		}
		return finish(err)
	}
	for _, name := range prepared.deleted {
		if _, ok := had[name]; ok || readErr != nil {
			cleared = append(cleared, name)
		}
	}
	r.mu.Lock()
	if enableChanged {
		switchChange.applyLocked(revision)
	}
	p.Record.Config = prepared.raw
	p.Record.Enabled = p.Record.Enabled && !switchOff
	p.Record.UpdatedAt = revision
	if committed != nil {
		*committed = configRevision(p)
	}
	r.mu.Unlock()
	if len(prepared.deleted) > 0 {
		r.refreshReferences(ctx, id)
	}
	return finish(nil)
}

// clearBound deletes the secrets of p that configuration next unbinds (BoundSecrets), whether or not they are
// known to have a value (a failed read must not keep one), and says which went. Called in an operation.
func (r *Registry) clearBound(ctx context.Context, p *Extension, next json.RawMessage) ([]string, error) {
	if r.BoundSecrets == nil || r.store == nil || p.Record.MemoryOnlyBuiltin() {
		return nil, nil
	}
	names := r.BoundSecrets(p, r.Config(p), p.Schema.Effective(next))
	if len(names) == 0 {
		return nil, nil
	}
	had, readErr := r.store.ExtensionSecrets(ctx, p.Record.StorageKey()) // only to say which went
	var cleared []string
	for _, name := range names {
		if err := r.store.DeleteExtensionSecret(ctx, p.Record.StorageKey(), name); err != nil {
			return cleared, fmt.Errorf("%w（%s：%v）", ErrSecretNotCleared, name, err)
		}
		if _, ok := had[name]; ok || readErr != nil {
			cleared = append(cleared, name)
		}
	}
	return cleared, nil
}

// Config is what the plugin gets: its configuration with the schema's defaults.
func (r *Registry) Config(p *Extension) json.RawMessage {
	r.mu.Lock()
	raw := p.Record.Config
	r.mu.Unlock()
	return p.Schema.Effective(raw)
}

// SavedConfig is the configuration as the user saved it, without the schema's defaults ({} when none).
func (r *Registry) SavedConfig(p *Extension) json.RawMessage {
	r.mu.Lock()
	raw := slices.Clone(p.Record.Config)
	r.mu.Unlock()
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}

// ConfigSnapshot returns the saved configuration and its opaque settings revision from the same registry record.
func (r *Registry) ConfigSnapshot(p *Extension) (json.RawMessage, string) {
	raw, revision := r.savedSnapshot(p)
	return r.meetingConfig(p, raw), revision
}

func (r *Registry) savedSnapshot(p *Extension) (json.RawMessage, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw := slices.Clone(p.Record.Config)
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	return raw, configRevision(p)
}

func configRevision(p *Extension) string {
	return p.Record.UpdatedAt.UTC().Format(time.RFC3339Nano)
}

func (r *Registry) secretSpec(p *Extension, name string) error {
	fixed := slices.ContainsFunc(p.Manifest.Secrets, func(s SecretSpec) bool { return s.Name == name })
	_, entry := activeEntrySecrets(p)[name]
	if !fixed && !entry {
		return i18n.Err("extension-status.secret_missing", i18n.Args{"id": p.Record.ID, "name": name})
	}
	return nil
}

// entrySecretAddressError refuses a credential before extension code can see it when a configured egress binding has
// no valid target. The operation-locked write repeats this check against the then-current snapshot.
func entrySecretAddressError(p *Extension, name string) error {
	binding, ok := activeEntrySecrets(p)[name]
	if !ok {
		return nil
	}
	for _, network := range p.Manifest.Permissions.ConfiguredNetworks() {
		if network.List != binding.List.Name {
			continue
		}
		var address string
		_ = json.Unmarshal(binding.Entry.Values[network.Field], &address)
		if target, _ := configuredTargetValue(network, address); target.Host == "" {
			return i18n.ErrEnglish("extension-status.entry_address_required")
		}
	}
	return nil
}

// SetSecret keeps one of a plugin's declared secrets, sealed. The value never goes to a log or back to anyone.
func (r *Registry) SetSecret(ctx context.Context, id, name, value, actor string) error {
	return r.setPlainSecret(ctx, id, name, value, actor, nil)
}

func (r *Registry) setPlainSecret(ctx context.Context, id, name, value, actor string, expected *Extension) error {
	if strings.HasPrefix(value, refMarker) {
		return i18n.Err("extension-status.secret_size", i18n.Args{"max": SecretMost >> 10}) // never typed: refused like an empty one
	}
	return r.setSecret(ctx, id, name, value, actor, map[string]any{"name": name}, expected, nil)
}

// setSecret keeps value (or a SealedReference) as secret name, checked first, audited with detail.
func (r *Registry) setSecret(ctx context.Context, id, name, value, actor string, detail map[string]any, expected *Extension, validateLocked func(p *Extension) error) error {
	checked, err := r.checkSettings(ctx, id, expected, name, value)
	if err != nil {
		return err
	}
	unlock, err := r.beginOperation()
	if err != nil {
		return err
	}
	defer unlock()
	p, err := r.editable(id)
	if err != nil {
		return err
	}
	id = p.Record.ID
	stable := r.Snapshot(id)
	if stable == nil {
		return i18n.Err("extension-status.extension_missing", i18n.Args{"id": id})
	}
	if err := r.secretSpec(stable, name); err != nil {
		return err
	}
	if err := entrySecretAddressError(stable, name); err != nil {
		return err
	}
	if err := r.stillChecked(p, checked); err != nil {
		return err
	}
	if validateLocked != nil {
		if err := validateLocked(p); err != nil {
			return err
		}
	}
	if r.SecretNeeds != nil {
		if err := r.SecretNeeds(p, name, r.Config(p)); err != nil {
			return err
		}
	}
	if value == "" || len(value) > SecretMost {
		return i18n.Err("extension-status.secret_size", i18n.Args{"max": SecretMost >> 10})
	}
	if r.store == nil || r.seal == nil {
		return i18n.Err("extension-status.secret_no_database")
	}
	mutation := r.settingsWrite(id)
	defer mutation.finish()
	sealed, err := r.seal.Seal(value)
	if err != nil {
		return err
	}
	rowlessBuiltin := func(row Record) bool {
		return row.MemoryOnlyBuiltin() || row.Source == SourceBuiltin && (row.InstalledAt.IsZero() || row.freshBuiltinShell())
	}
	if rowlessBuiltin(p.Record) {
		// Revalidate under the lock, then insert the row and the sealed secret together. prepareFirstInsert
		// clears any baseline; the write keeps the runtime generation and advances the revision.
		r.mu.Lock()
		if current := r.extensions[id]; current != p || !rowlessBuiltin(current.Record) || current.Record.UpdatedAt != p.Record.UpdatedAt {
			r.mu.Unlock()
			return ErrSettingsMoved
		}
		row := p.Record
		r.mu.Unlock()
		if !row.MemoryOnlyBuiltin() {
			// Non-standard translated built-ins have no memory-only generation, but they are equally rowless.
			// Keep the marker limited to standard slots and make this one write explicitly insert-only.
			row.clearBaseline()
			row.ExpectedConfig = nil
			row.NewInstallation = true
		}
		row.PutSecrets = map[string]string{name: sealed}
		revision, err := r.put(ctx, row)
		if err != nil {
			var unknown *CommitUnknownError
			if errors.As(err, &unknown) {
				r.planProblem = err
			}
			return err
		}
		r.mu.Lock()
		p.Record.UpdatedAt = revision
		p.Record.memoryOnlyBuiltin = false
		r.mu.Unlock()
		r.noteReferences(id, map[string]string{name: value})
	} else {
		if err := r.store.PutExtensionSecret(ctx, p.Record.StorageKey(), name, sealed); err != nil {
			return err
		}
		r.refreshReferences(ctx, id)
	}
	unlock()
	r.audit(ctx, id, "secret_set", actor, detail)
	mutation.changed(Change{ID: id, Kind: "secret"})
	return nil
}

// DeleteSecret forgets one of a plugin's secrets.
func (r *Registry) DeleteSecret(ctx context.Context, id, name, actor string) error {
	unlock, err := r.beginOperation()
	if err != nil {
		return err
	}
	defer unlock()
	p, err := r.editable(id)
	if err != nil {
		return err
	}
	id = p.Record.ID
	if err := r.secretSpec(p, name); err != nil {
		return err
	}
	if r.store == nil {
		return nil
	}
	mutation := r.settingsWrite(id)
	defer mutation.finish()
	if p.Record.MemoryOnlyBuiltin() {
		// There is no persisted owner under this name; deleting by it could clear another installation's secret.
		unlock()
		r.audit(ctx, id, "secret_delete", actor, map[string]any{"name": name})
		mutation.changed(Change{ID: id, Kind: "secret"})
		return nil
	}
	if err := r.store.DeleteExtensionSecret(ctx, p.Record.StorageKey(), name); err != nil {
		return err
	}
	r.refreshReferences(ctx, id)
	unlock()
	r.audit(ctx, id, "secret_delete", actor, map[string]any{"name": name})
	mutation.changed(Change{ID: id, Kind: "secret"})
	return nil
}

// Secrets are a plugin's declared fixed and currently live entry secrets in plain text, for handing to it only.
func (r *Registry) Secrets(ctx context.Context, id string) (map[string]string, error) {
	r.mu.Lock()
	id = r.canonicalID(id)
	p, epoch := snapshotExtension(r.extensions[id]), r.settingsEpoch[id]
	r.mu.Unlock()
	if p == nil {
		return nil, nil
	}
	if p.PendingSpeechPermission() {
		return nil, ErrPendingPermissions
	}
	if !p.SpeechAllowed() || p.SpeechProvider() != nil && epoch%2 != 0 {
		return nil, ErrSettingsMoved
	}
	allowed := activeSecretNames(p, p.Record.Config)
	r.mu.Lock()
	dev, isDev := r.devSecrets[id]
	r.mu.Unlock()
	if isDev {
		out := map[string]string{}
		for name, value := range dev {
			if allowed[name] {
				out[name] = value
			}
		}
		r.noteReferences(id, out)
		return out, nil
	}
	if r.store == nil || r.seal == nil {
		return nil, nil
	}
	if p.Record.MemoryOnlyBuiltin() {
		// No row owns this name yet: a read by it could return another installation's sealed secrets.
		return map[string]string{}, nil
	}
	sealed, err := r.store.ExtensionSecrets(ctx, p.Record.StorageKey())
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(sealed))
	for name, s := range sealed {
		if !allowed[name] {
			continue
		}
		plain, err := r.seal.Open(s)
		if err != nil {
			return nil, i18n.Err("extension-status.secret_decrypt", i18n.Args{"id": id, "name": name})
		}
		out[name] = plain
	}
	if p.SpeechProvider() != nil {
		live, latest := r.SnapshotExactWithSettingsEpoch(id)
		if live.PendingSpeechPermission() {
			return nil, ErrPendingPermissions
		}
		if epoch != latest || live == nil || !live.SpeechAllowed() || !p.sameProvider(live) {
			return nil, ErrSettingsMoved
		}
	}
	r.noteReferences(id, out)
	return out, nil
}

// SecretsSet says which declared fixed and live entry secrets have a value.
// A nil result means the store could not be read.
func (r *Registry) SecretsSet(ctx context.Context, p *Extension) map[string]bool {
	out := map[string]bool{}
	if p == nil {
		return out
	}
	// Callers often hold Get's live pointer. Derive entry identities from one stable record/configuration snapshot.
	r.mu.Lock()
	p = snapshotExtension(p)
	r.mu.Unlock()
	names := activeSecretNames(p, p.Record.Config)
	if p.Record.Source == SourceDev {
		r.mu.Lock()
		for name := range names {
			_, out[name] = r.devSecrets[p.Record.ID][name]
		}
		r.mu.Unlock()
		return out
	}
	if r.store == nil || p.ReadOnly() || p.Record.MemoryOnlyBuiltin() {
		return out
	}
	sealed, err := r.store.ExtensionSecrets(ctx, p.Record.StorageKey())
	if err != nil {
		return nil
	}
	for name := range names {
		_, out[name] = sealed[name]
	}
	return out
}

// Missing are what a plugin needs before it can run: required secrets without a value, a configuration its schema
// does not take (after an upgrade changed it). Empty: ready.
func (r *Registry) Missing(ctx context.Context, p *Extension) []string {
	missing, _ := r.MissingWithReadError(ctx, p)
	return missing
}

// MissingWithReadError is Missing together with the first infrastructure error encountered while reading the secrets
// the readiness answer depends on. A non-nil err means the returned problems are NOT a definitive ready/not-ready
// answer: the secret store or database failed, whereas a registry-owned "a secret does not open" diagnosis is an
// i18n.Message and stays a definitive missing answer (the dependency graph records only the former as its read
// error, the same distinction LeaseReadiness uses). Callers that gate scheduled runs must treat a non-nil err as
// readiness unknown: a transient store outage must neither pause a healthy job nor drop a durable occurrence's
// retry (#13402 round blocking finding 2).
func (r *Registry) MissingWithReadError(ctx context.Context, p *Extension) ([]string, error) {
	if p == nil {
		return nil, nil
	}
	g := r.dependencyGraph(ctx)
	if g.nodes[p.Record.ID] == nil {
		g.nodes[p.Record.ID] = snapshotExtension(p)
	}
	return slices.Clone(g.problems(p.Record.ID)), g.err
}

// ErrSettingsMoved: the settings changed while a change of them was being checked (settings_check); nothing saved.
var ErrSettingsMoved = i18n.Err("extension-status.settings_moved")

// ErrPendingPermissions: an updated built-in extension is waiting for the owner to approve expanded permissions.
var ErrPendingPermissions = i18n.Err("extension-status.pending_permissions")

// checkConfigSettings checks exactly the post-cleanup state: no removed entry secret and no credential whose bound
// address is changing is given to the extension together with the proposed configuration.
func (r *Registry) checkConfigSettings(ctx context.Context, p *Extension, prepared preparedConfig) (*settingsChecked, error) {
	checked := &settingsChecked{config: r.Config(p), manifest: slices.Clone(p.Record.Manifest), provider: p}
	if !p.Manifest.SettingsCheck || r.SettingsCheck == nil || p.Schema.HasMeetingSwitch() && bytes.Equal(compactConfig(prepared.raw), prepared.base) {
		return checked, nil
	}
	secrets, err := r.Secrets(ctx, p.Record.ID)
	if err != nil {
		return nil, err
	}
	if secrets == nil {
		secrets = map[string]string{}
	}
	for _, name := range prepared.deleted {
		delete(secrets, name)
	}
	if r.BoundSecrets != nil {
		for _, name := range r.BoundSecrets(p, r.Config(p), p.Schema.Effective(prepared.raw)) {
			delete(secrets, name)
		}
	}
	allowed := activeSecretNames(p, prepared.raw)
	for name := range secrets {
		if !allowed[name] {
			delete(secrets, name)
		}
	}
	if err := r.SettingsCheck(ctx, p, p.Schema.Effective(prepared.raw), secrets); err != nil {
		return nil, err
	}
	return checked, nil
}

// settingsChecked is what a change was checked against: the configuration and complete manifest the extension had
// then (nil: not checked). A replacement manifest invalidates preparation as well as the extension's own check.
type settingsChecked struct {
	config   json.RawMessage
	manifest json.RawMessage
	provider *Extension
}

func (r *Registry) checkSettings(ctx context.Context, id string, expected *Extension, name, value string) (*settingsChecked, error) {
	p := r.Snapshot(id)
	if p.PendingSpeechPermission() {
		return nil, ErrPendingPermissions
	}
	if expected != nil && (p == nil || !p.sameProvider(expected) || !p.SpeechAllowed()) {
		return nil, ErrSettingsMoved
	}
	if p == nil {
		return nil, nil
	}
	now := r.Config(p)
	checked := &settingsChecked{config: now, manifest: slices.Clone(p.Record.Manifest), provider: p}
	if !p.Manifest.SettingsCheck || r.SettingsCheck == nil {
		return checked, nil
	}
	if name != "" && (r.secretSpec(p, name) != nil || value == "" || len(value) > SecretMost) {
		return nil, nil
	}
	if name != "" {
		if err := entrySecretAddressError(p, name); err != nil {
			return nil, err
		}
	}
	secrets, err := r.Secrets(ctx, id)
	if err != nil {
		return nil, err
	}
	if secrets == nil {
		secrets = map[string]string{}
	}
	if name != "" {
		secrets[name] = value
	}
	if err := r.SettingsCheck(ctx, p, now, secrets); err != nil {
		return nil, err
	}
	return checked, nil
}

// stillChecked refuses a change whose check (checkSettings) saw other settings than p has now: one saved meanwhile
// was not checked with this one. Called in the operation.
func (r *Registry) stillChecked(p *Extension, c *settingsChecked) error {
	if c == nil {
		return nil
	}
	r.mu.Lock()
	if p.PendingSpeechPermission() {
		r.mu.Unlock()
		return ErrPendingPermissions
	}
	if c.provider != nil && c.provider.SpeechProvider() != nil && (!c.provider.sameProvider(p) || !p.SpeechAllowed()) {
		r.mu.Unlock()
		return ErrSettingsMoved
	}
	raw := slices.Clone(p.Record.Config)
	manifest := slices.Clone(p.Record.Manifest)
	r.mu.Unlock()
	if bytes.Equal(manifest, c.manifest) && string(p.Schema.Effective(raw)) == string(c.config) {
		return nil
	}
	return ErrSettingsMoved
}
