package extension

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"time"
)

// AllowBuiltinHandoff registers this built-in's public ID for a same-ID package
// verified against the host's pinned official catalog. Register before Load.
func (r *Registry) AllowBuiltinHandoff(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handoffs[id] = true
}

// AllowAutoBuiltinHandoff additionally opts this built-in into the hub's
// unattended first handoff to the official market. It is independent of
// AllowBuiltinHandoff, which only permits the explicit owner-initiated handoff.
// Register before Load.
func (r *Registry) AllowAutoBuiltinHandoff(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.autoHandoffs[id] = true
}

// PersistedBuiltinRow returns the persisted SourceBuiltin row for id, or nil
// when no such row exists in the store. The unattended auto-handoff uses it to
// distinguish a real database installation from a memory-only registration.
func (r *Registry) PersistedBuiltinRow(ctx context.Context, id string) *Record {
	if r.store == nil {
		return nil
	}
	rows, err := r.store.Extensions(ctx)
	if err != nil {
		return nil
	}
	for i := range rows {
		if rows[i].ID == id && rows[i].Source == SourceBuiltin {
			return &rows[i]
		}
	}
	return nil
}

// AutoBuiltinHandoffOptedIn reports the host's explicit automatic-handoff
// policy for id.
func (r *Registry) AutoBuiltinHandoffOptedIn(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.autoHandoffs[id]
}

// CanHandoffBuiltin is the host's declaration for the current built-in. A held
// provider (for example, one disabled by legacy configuration) cannot switch.
func (r *Registry) CanHandoffBuiltin(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.extensions[id]
	return r.handoffs[id] && p != nil && !p.bootstrapFailed && p.Record.Source == SourceBuiltin && r.keptOff[id] == nil
}

func builtinOrigin(id string) string { return "builtin:" + id }

// VerifiedBuiltinPredecessor identifies an installed package that may retain the
// compiled provider's stored references across the handoff.
func (row Record) VerifiedBuiltinPredecessor() bool {
	return row.BuiltinPredecessor && row.hasOfficialMarketKey()
}

// Stored provenance alone cannot authorize a new handoff. The host also
// checks the identity and signature of the market before superseding a package.
func (row Record) hasOfficialMarketKey() bool {
	market := FromMarket(row.Origin)
	return row.Source == SourceInstalled && market != "" && row.Origin == MarketOrigin(market, row.ID) &&
		row.MarketKey != "" && (row.MarketKey == Official.SigningKey || slices.Contains(Official.PreviousSigningKeys, row.MarketKey))
}

// Only the installed program can serve a fresh alias. An attached process
// cannot prove that it is the binary from the signed package.
func (row Record) freshPackage() bool {
	return row.Source == SourceInstalled && !row.BuiltinPredecessor && row.Remote == nil &&
		row.ID == row.StorageKey() && !row.InstalledAt.IsZero()
}

// Check the private verification result at commit too. A raw package cannot
// target a stateful installation by borrowing its public ID or catalog URL.
func (r *Registry) checkHandoffPreview(old *Extension, pv *Preview, requested string) error {
	if old.Record.ID != pv.Manifest.ID || pv.RenameFrom != "" || pv.source.Kind != "market" ||
		!IsOfficialMarket(pv.marketSpec) || pv.verifiedMarketKey == "" || pv.verifiedMarketKey != Official.SigningKey {
		return ErrIdentity
	}
	if pv.builtinHandoff {
		if old.Record.Source != SourceBuiltin || old.bootstrapFailed || !r.handoffs[old.Record.ID] || r.keptOff[old.Record.ID] != nil {
			return ErrIdentity
		}
		if requested == "" || requested != pv.Digest {
			return errPlanDigest
		}
	}
	return nil
}

// checkAutoHandoffPreview applies the unattended path's stricter policy at plan
// validation, inside the commit lock. Manual handoff may replace a disabled
// built-in row and keep it disabled; automatic handoff may only continue a
// real, enabled, finalized installation that the host explicitly opted in.
func (r *Registry) checkAutoHandoffPreview(ctx context.Context, old *Extension, pv *Preview, requested string) error {
	if err := r.checkHandoffPreview(old, pv, requested); err != nil {
		return err
	}
	id := old.Record.ID
	if !r.autoHandoffs[id] || !old.Record.Enabled || old.bootstrapFailed || old.PendingBuiltin != nil ||
		old.Record.SupersedesPackage() || old.Record.InstalledAt.IsZero() || old.Record.UpdatedAt.IsZero() {
		return ErrIdentity
	}
	if r.keptOff[id] != nil {
		return ErrIdentity
	}
	if hold, ok := r.moduleHolds[id]; ok && hold.off {
		return ErrIdentity
	}
	return r.guardAutoHandoffGrants(ctx, old)
}

// guardAutoHandoffGrants re-reads the persisted row and confirms the grants the
// preview and compatibility decision were made against are still the ones in
// the database. The ordinary guardHandoff pins identity, revision, enabled and
// configuration; this adds the grant binding the unattended path requires.
func (r *Registry) guardAutoHandoffGrants(ctx context.Context, old *Extension) error {
	if r.store == nil {
		return ErrIdentity
	}
	rows, err := r.store.Extensions(ctx)
	if err != nil {
		return err
	}
	want := old.Record.settingsRow()
	for _, saved := range rows {
		if saved.StorageKey() != want.StorageKey() {
			continue
		}
		if saved.Source != SourceBuiltin || saved.ID != want.ID || !saved.Enabled {
			return ErrIdentity
		}
		if saved.GrantedDigest != want.GrantedDigest || !reflect.DeepEqual(saved.Granted, want.Granted) {
			return ErrSettingsMoved
		}
		return nil
	}
	return ErrIdentity
}

// guardHandoff pins the database state to the owner choices being transferred.
// A pristine built-in has no database row. Otherwise id, source, version and
// the database's own revision are compared again by the write transaction.
func (r *Registry) guardHandoff(ctx context.Context, old *Extension, row *Record) error {
	rows, err := r.store.Extensions(ctx)
	if err != nil {
		return err
	}
	// A first signed successor can also replace a built-in serving a
	// retained package. Pin the actual row and its revision in that case.
	want := old.Record.settingsRow()
	for _, saved := range rows {
		if saved.StorageKey() != want.StorageKey() {
			continue
		}
		if saved.Source != want.Source || saved.ID != want.ID {
			return ErrIdentity
		}
		if want.Source == SourceInstalled {
			if saved.Version != want.Version || saved.MarketKey != want.MarketKey || saved.Origin != want.Origin {
				return ErrIdentity
			}
			if old.Record.SupersedesPackage() {
				if saved.BuiltinPredecessor || !saved.hasOfficialMarketKey() || !saved.UpdatedAt.Equal(want.UpdatedAt) {
					return ErrSettingsMoved
				}
			} else if !saved.VerifiedBuiltinPredecessor() {
				return ErrIdentity
			}
			if saved.GrantedDigest != want.GrantedDigest || !reflect.DeepEqual(saved.Granted, want.Granted) {
				return ErrSettingsMoved
			}
		}
		if !sameJSON(compactConfig(saved.Config), compactConfig(want.Config)) || saved.Enabled != want.Enabled ||
			!slices.Equal(saved.DisabledContributions, want.DisabledContributions) || !slices.Equal(saved.PackOff, want.PackOff) {
			return ErrSettingsMoved
		}
		row.ExpectedID, row.ExpectedVersion = saved.ID, saved.Version
		row.ExpectedSource, row.ExpectedUpdatedAt = saved.Source, saved.UpdatedAt
		row.InstalledAt = saved.InstalledAt
		return nil
	}
	if want.Source != SourceBuiltin || !want.InstalledAt.IsZero() {
		return ErrIdentity
	}
	row.ExpectedID, row.ExpectedVersion = "", ""
	row.NewInstallation = true
	row.InstalledAt = r.now()
	return nil
}

// Keep the identity error contract for older callers while explaining why
// a recorded handoff has no rollback target on this build.
var ErrNoBuiltinRollback = messageOfKind(ErrIdentity, "extension-identity.no_builtin_rollback")

// rollbackBuiltin restores the compiled code, schema, default grants and
// translations. It writes the current owner settings into the same slot without
// deleting the sealed credentials, installation storage or files.
func (r *Registry) rollbackBuiltin(ctx context.Context, old *Extension, actor string, unlock func()) (*Extension, error) {
	id := old.Record.ID
	if !old.Record.VerifiedBuiltinPredecessor() {
		return nil, ErrIdentity
	}
	back := r.yieldedSnapshot(id)
	if back == nil {
		return nil, ErrNoBuiltinRollback
	}
	if old.Record.Enabled {
		if err := r.canEnable(ctx, back.Record, back.Full); err != nil {
			return nil, err
		}
	}
	row := back.Record
	row.Enabled, row.DisabledContributions, row.PackOff = old.Record.Enabled, old.Record.DisabledContributions, old.Record.PackOff
	var err error
	row.Config, err = rollbackFixedSlots(old.Full, back.Full, compactConfig(old.Record.Config))
	if err != nil {
		return nil, err
	}
	if err := back.Schema.CheckSaved(row.Config); err != nil {
		return nil, err
	}
	if err := checkEntrySecretNamespace(back.Full, back.Schema, row.Config); err != nil {
		return nil, err
	}
	mutation, err := r.commitBuiltinRollback(ctx, old, back, row)
	if err != nil {
		return nil, err
	}
	unlock()
	r.audit(ctx, id, "rollback", actor, map[string]any{"from": old.Record.Version, "to": back.Record.Version})
	mutation.changed(Change{ID: id, Kind: "rolled_back", Old: old})
	return back, nil
}

func (r *Registry) commitBuiltinRollback(ctx context.Context, old, back *Extension, row Record) (*settingsMutation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := old.Record.ID
	if current := r.extensions[id]; current == nil || !current.Record.BuiltinPredecessor || current.Record.Version != old.Record.Version {
		return nil, ErrIdentity
	}
	if err := r.conflicts(back.Full); err != nil {
		return nil, err
	}
	if err := r.checkDependencyGraph(back.Full); err != nil {
		return nil, err
	}
	if err := r.guardHandoff(ctx, old, &row); err != nil {
		return nil, err
	}
	row.UpdatedAt = r.now()
	mutation := r.settingsWriteLocked(id)
	if err := r.store.PutExtension(ctx, row); err != nil {
		mutation.finishLocked()
		var unknown *CommitUnknownError
		if errors.As(err, &unknown) {
			r.planProblem = err
		}
		return nil, err
	}
	row.ExpectedID, row.ExpectedVersion, row.ExpectedSource = "", "", ""
	row.ExpectedUpdatedAt = time.Time{}
	back.Record, back.Manifest = row, back.Full.Without(row.DisabledContributions)
	r.extensions[id] = back
	delete(r.yielded, id)
	r.prune(row.StorageKey())
	return mutation, nil
}
