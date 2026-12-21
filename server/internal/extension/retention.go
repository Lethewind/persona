package extension

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type installConsentKey struct{}

func WithInstallConsent(ctx context.Context, consent PreviewRef) context.Context {
	return context.WithValue(ctx, installConsentKey{}, consent)
}

type retentionPurger interface {
	PurgeExtensionRetention(context.Context, string, []Record, func(string) error) (bool, error)
}

func (r *Registry) PurgeRetained(ctx context.Context, id, actor string) error {
	unlock, err := r.beginOperation()
	if err != nil {
		return err
	}
	defer unlock()
	if r.Get(id) != nil {
		return ErrIdentity
	}
	if err := r.discardRetained(ctx, id, nil); err != nil {
		return err
	}
	unlock()
	r.audit(ctx, id, "purge_retained", actor, nil)
	return nil
}

type retainedSpaceStore interface {
	PurgeRetainedSpace(context.Context, StorageScope, string, func(string) error) (bool, error)
	HasRetainedSettings(context.Context, string, time.Time) (bool, error)
}

// PurgeRetainedSpace removes one retirement, independently of the current
// installation. Only the authenticated manager can supply the owner scope.
func (r *Registry) PurgeRetainedSpace(ctx context.Context, scope StorageScope, source, actor string) (bool, error) {
	store, ok := r.store.(retainedSpaceStore)
	if !ok || !scope.Owner || scope.InstalledAt.IsZero() || !ValidID(scope.PublicID) {
		return false, ErrStorageDenied
	}
	unlock, err := r.beginOperation()
	if err != nil {
		return false, err
	}
	defer unlock()
	found, err := r.withRetainedFiles(scope.PublicID, scope.InstalledAt, false, func(move func(string) error) (bool, error) {
		return store.PurgeRetainedSpace(ctx, scope, source, move)
	})
	unlock()
	if found {
		r.audit(ctx, scope.PublicID, "purge_retained", actor, map[string]any{"generation": scope.InstalledAt})
	}
	return found, err
}

func (r *Registry) discardRetained(ctx context.Context, id string, install []Record) error {
	if !ValidID(id) {
		return ErrIdentity
	}
	found, err := r.withRetainedFiles(id, time.Time{}, len(install) != 0, func(move func(string) error) (bool, error) {
		if store, ok := r.store.(retentionPurger); ok {
			return store.PurgeExtensionRetention(ctx, id, install, move)
		}
		if _, persistent := r.store.(StorageRetentionStore); !persistent && len(install) == 0 {
			return false, move(id)
		}
		return false, ErrIdentity
	})
	if err == nil && !found && len(install) == 0 {
		return os.ErrNotExist
	}
	return err
}

func (r *Registry) withRetainedFiles(id string, generation time.Time, installing bool, purge func(func(string) error) (bool, error)) (bool, error) {
	var aside string
	found, err := purge(func(slot string) error {
		if !ValidID(slot) {
			return ErrIdentity
		}
		if !generation.IsZero() {
			if p := r.Snapshot(slot); p != nil && (p.Record.ID != id || p.Record.Source != SourceBuiltin || p.Record.Enabled) {
				return ErrStorageScope
			}
		}
		var err error
		aside, err = r.moveAside(Record{ID: slot, ExpectedRetention: generation}, []string{filepath.Join("data", slot), filepath.Join("backups", slot)})
		return err
	})
	if err != nil {
		var unknown *CommitUnknownError
		if errors.As(err, &unknown) {
			r.planProblem = err
		} else if undo := r.moveBack(aside); undo != nil {
			return false, putBackFailed(err, aside, undo)
		}
		return false, err
	}
	if aside != "" {
		_ = os.WriteFile(filepath.Join(aside, uninstallCommitted), nil, 0600)
		if err := os.RemoveAll(aside); err != nil {
			if !installing {
				return true, &LeftoverError{ID: id, Path: aside, Err: err}
			}
			r.logf("extensions: removing discarded data for %s: %v", id, err)
		}
	}
	return found || aside != "", nil
}

// checkRetainedSlotCollision refuses an automatic in-place handoff when an
// uninstalled generation left retained settings in the same slot. Explicit
// reinstall keeps PrepareExtensionReinstall's adopt semantics; the unattended
// path only continues the live installation.
func (r *Registry) checkRetainedSlotCollision(ctx context.Context, row *Record) error {
	inspector, ok := r.store.(RetainedSlotInspector)
	if !ok {
		return nil // a store without a retention table has no retained slot to collide with
	}
	exists, err := inspector.RetainedSlotExists(ctx, row.StorageKey())
	if err != nil {
		return err
	}
	if exists {
		return ErrIdentity
	}
	return nil
}

func (r *Registry) prepareReinstall(ctx context.Context, row *Record) error {
	store, ok := r.store.(StorageRetentionStore)
	if !ok {
		return nil
	}
	if err := store.PrepareExtensionReinstall(ctx, row); err != nil {
		return err
	}
	if !row.NewInstallation || !row.ExpectedRetention.IsZero() || row.BuiltinPredecessor {
		return nil
	}
	for _, parent := range []string{"data", "backups"} {
		entries, err := os.ReadDir(filepath.Join(r.dir, parent, row.ID))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if len(entries) != 0 {
			return ErrIdentity
		}
	}
	return nil
}

func (record Record) DataProvider() string {
	if record.Origin == "" {
		return ""
	}
	digest := ""
	if record.MarketKey == "" && !strings.HasPrefix(record.Origin, "remote:") {
		digest = record.PackageDigest
		if digest == "" {
			return ""
		}
	}
	identity, _ := json.Marshal([3]string{record.Origin, record.MarketKey, digest})
	sum := sha256.Sum256(identity)
	return hex.EncodeToString(sum[:])
}

func (record Record) AcceptsData(provider, version string) bool {
	if provider == "" || provider != record.DataProvider() {
		return false
	}
	before, oldErr := ParseVersion(version)
	after, newErr := ParseVersion(record.Version)
	return oldErr == nil && newErr == nil && before.rawCore[0] == after.rawCore[0] &&
		(before.rawCore[0] != "0" || before.rawCore[1] == after.rawCore[1]) && after.Compare(before) >= 0
}

func (field Field) retainable() bool {
	if field.Confirm != "" || field.Secret != nil || field.ClearsSecret || field.Section == SectionConnection || field.Format != "" {
		return false
	}
	if field.Items != nil && !field.Items.retainable() {
		return false
	}
	for _, child := range field.Fields {
		if !child.retainable() {
			return false
		}
	}
	return true
}

func (schema *Schema) preferences(raw json.RawMessage) json.RawMessage {
	var values map[string]json.RawMessage
	if schema == nil || json.Unmarshal(raw, &values) != nil {
		return json.RawMessage(`{}`)
	}
	kept := make(map[string]json.RawMessage)
	for _, field := range schema.Fields {
		if value, ok := values[field.Name]; ok && field.retainable() {
			kept[field.Name] = value
		}
	}
	config, _ := json.Marshal(kept)
	return config
}
