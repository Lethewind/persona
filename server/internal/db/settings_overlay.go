package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

type settingsOverlayEntry struct {
	raw     []byte
	deleted bool
	rev     int64
	writes  int64
}

type settingsOverlay struct {
	active  atomic.Bool
	mu      sync.RWMutex
	sealing bool
	allowed map[string]struct{}
	entries map[string]settingsOverlayEntry
}

// EnableProbationOverlay activates an in-memory settings overlay for Stage-A probation startup.
// Writes to whitelisted allowedKeys buffer in memory with zero DB writes and overlay subsequent reads;
// writes to any non-whitelisted key bypass the overlay and hit Postgres -> ErrWriterLeaseProbation.
func (d *DB) EnableProbationOverlay(allowedKeys ...string) {
	if d == nil || d.sets == HubSet {
		return
	}
	allowed := make(map[string]struct{}, len(allowedKeys))
	for _, k := range allowedKeys {
		if k != "" && k != ManagerWriterLeaseKey && !isHubKey(k) {
			allowed[k] = struct{}{}
		}
	}
	d.probationOverlay.mu.Lock()
	d.probationOverlay.sealing = false
	d.probationOverlay.allowed = allowed
	d.probationOverlay.entries = make(map[string]settingsOverlayEntry)
	d.probationOverlay.active.Store(true)
	d.probationOverlay.mu.Unlock()
}

// DisableProbationOverlay deactivates the probation overlay and discards all buffered writes without touching Postgres.
func (d *DB) DisableProbationOverlay() {
	if d == nil {
		return
	}
	d.probationOverlay.mu.Lock()
	d.probationOverlay.sealing = false
	d.probationOverlay.active.Store(false)
	d.probationOverlay.allowed = nil
	d.probationOverlay.entries = nil
	d.probationOverlay.mu.Unlock()
}

// ProbationOverlayEnabled reports whether the Stage-A probation settings overlay is active on d.
func (d *DB) ProbationOverlayEnabled() bool { return d != nil && d.probationOverlay.active.Load() }

// SnapshotProbationOverlay returns a sorted copy of buffered overlay operations without clearing the overlay.
func (d *DB) SnapshotProbationOverlay() []SettingOverlayOp {
	if d == nil || !d.probationOverlay.active.Load() {
		return nil
	}
	d.probationOverlay.mu.RLock()
	defer d.probationOverlay.mu.RUnlock()
	return copyOverlayOpsLocked(d.probationOverlay.entries)
}

// DrainProbationOverlay returns all buffered overlay operations sorted by key, clears the buffer, and disables the overlay.
func (d *DB) DrainProbationOverlay() []SettingOverlayOp {
	if d == nil || !d.probationOverlay.active.Load() {
		return nil
	}
	d.probationOverlay.mu.Lock()
	ops := copyOverlayOpsLocked(d.probationOverlay.entries)
	d.probationOverlay.sealing = false
	d.probationOverlay.active.Store(false)
	d.probationOverlay.allowed = nil
	d.probationOverlay.entries = nil
	d.probationOverlay.mu.Unlock()
	return ops
}

var errProbationOverlaySealing = errors.New("probation overlay confirm already in progress")

func (o *settingsOverlay) beginSeal() ([]SettingOverlayOp, bool, error) {
	if !o.active.Load() {
		return nil, false, nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.active.Load() {
		return nil, false, nil
	}
	if o.sealing {
		return nil, false, errProbationOverlaySealing
	}
	o.sealing = true
	return copyOverlayOpsLocked(o.entries), true, nil
}

func (o *settingsOverlay) abortSeal() {
	o.mu.Lock()
	o.sealing = false
	o.mu.Unlock()
}

func (o *settingsOverlay) finishSeal() {
	o.mu.Lock()
	o.sealing = false
	o.active.Store(false)
	o.allowed = nil
	o.entries = nil
	o.mu.Unlock()
}

func copyOverlayOpsLocked(entries map[string]settingsOverlayEntry) []SettingOverlayOp {
	if len(entries) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(entries))
	ops := make([]SettingOverlayOp, 0, len(keys))
	for _, k := range keys {
		e := entries[k]
		var extra int64
		if !e.deleted && e.rev == 0 && e.writes > 1 {
			extra = e.writes - 1
		}
		ops = append(ops, SettingOverlayOp{Key: k, Value: bytes.Clone(e.raw), Delete: e.deleted, MinRevision: e.rev, ExtraBumps: extra})
	}
	return ops
}

// Pure in-memory helpers safe for shared Hub/Manager settings paths (zero SQL references for storeguard).

func (o *settingsOverlay) lookup(key string) (settingsOverlayEntry, bool) {
	if !o.active.Load() {
		return settingsOverlayEntry{}, false
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.active.Load() {
		return settingsOverlayEntry{}, false
	}
	e, ok := o.entries[key]
	if ok {
		e.raw = bytes.Clone(e.raw)
	}
	return e, ok
}

func (o *settingsOverlay) isWritable(key string) bool {
	if !o.active.Load() {
		return false
	}
	o.mu.RLock()
	_, ok := o.allowed[key]
	writable := o.active.Load() && !o.sealing && ok
	o.mu.RUnlock()
	return writable
}

func (o *settingsOverlay) writableLocked(key string) bool {
	if !o.active.Load() || o.sealing {
		return false
	}
	_, ok := o.allowed[key]
	return ok
}

func nextOverlayEntry(prev settingsOverlayEntry, hasPrev bool, raw []byte, deleted bool, explicitRev int64) settingsOverlayEntry {
	writes := prev.writes + 1
	if !hasPrev {
		writes = 1
	}
	rev := explicitRev
	if rev == 0 && hasPrev && prev.rev > 0 {
		rev = prev.rev + 1
	}
	if deleted {
		return settingsOverlayEntry{deleted: true, rev: rev, writes: writes}
	}
	return settingsOverlayEntry{raw: bytes.Clone(raw), rev: rev, writes: writes}
}

func (o *settingsOverlay) tryPut(key string, raw []byte) bool {
	if !o.active.Load() {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.writableLocked(key) {
		return false
	}
	prev, had := o.entries[key]
	o.entries[key] = nextOverlayEntry(prev, had, raw, false, 0)
	return true
}

func (o *settingsOverlay) tryDelete(key string) bool {
	if !o.active.Load() {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.writableLocked(key) {
		return false
	}
	prev, had := o.entries[key]
	o.entries[key] = nextOverlayEntry(prev, had, nil, true, 0)
	return true
}

func (o *settingsOverlay) tryPutMany(keys []string, raws [][]byte) bool {
	if !o.active.Load() {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.active.Load() || o.sealing {
		return false
	}
	for _, k := range keys {
		if _, ok := o.allowed[k]; !ok {
			return false
		}
	}
	for i, k := range keys {
		prev, had := o.entries[k]
		o.entries[k] = nextOverlayEntry(prev, had, raws[i], false, 0)
	}
	return true
}

func (o *settingsOverlay) applyToMap(out map[string]json.RawMessage, keys []string, prefix string) {
	if !o.active.Load() {
		return
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.active.Load() {
		return
	}
	apply := func(k string, e settingsOverlayEntry) {
		if e.deleted {
			delete(out, k)
		} else {
			out[k] = json.RawMessage(bytes.Clone(e.raw))
		}
	}
	if keys != nil {
		for _, k := range keys {
			if e, ok := o.entries[k]; ok {
				apply(k, e)
			}
		}
		return
	}
	for k, e := range o.entries {
		if strings.HasPrefix(k, prefix) {
			apply(k, e)
		}
	}
}

// Manager-only DB helpers for revision-aware and atomic RMW/CAS overlay operations (never called on HubSet).

type overlayBaseline struct {
	raw   []byte
	rev   int64
	found bool
}

func (d *DB) readSettingRawAndRev(ctx context.Context, key string) ([]byte, int64, bool, error) {
	var raw []byte
	var rev int64
	err := d.pool.QueryRow(ctx, `SELECT `+settingmap.Value(d.settingsTable(), key)+`, revision FROM `+d.settingsTable()+` WHERE key = $1`, key).Scan(&raw, &rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	return raw, rev, true, nil
}

func resolveOverlayEffective(e settingsOverlayEntry, hasEntry bool, base overlayBaseline) (raw []byte, rev int64, found bool) {
	if !hasEntry {
		return base.raw, base.rev, base.found
	}
	if e.deleted {
		return nil, 0, false
	}
	if e.rev > 0 {
		return e.raw, e.rev, true
	}
	writes := max(e.writes, 1)
	return e.raw, base.rev + writes, true
}

func (d *DB) loadOverlayBaselineIfNeeded(ctx context.Context, key string) (overlayBaseline, error) {
	if e, ok := d.probationOverlay.lookup(key); ok && e.rev > 0 {
		return overlayBaseline{}, nil
	}
	raw, rev, found, err := d.readSettingRawAndRev(ctx, key)
	if err != nil {
		return overlayBaseline{}, err
	}
	return overlayBaseline{raw: raw, rev: rev, found: found}, nil
}

func (d *DB) overlayCurrentRawAndRev(ctx context.Context, key string) ([]byte, int64, bool, error) {
	if e, ok := d.probationOverlay.lookup(key); ok {
		if e.deleted {
			return nil, 0, false, nil
		}
		if e.rev > 0 {
			return e.raw, e.rev, true, nil
		}
		_, baseRev, _, err := d.readSettingRawAndRev(ctx, key)
		if err != nil {
			return nil, 0, false, err
		}
		return e.raw, baseRev + max(e.writes, 1), true, nil
	}
	return d.readSettingRawAndRev(ctx, key)
}

func (d *DB) overlayTakeSetting(ctx context.Context, key string, out any) (found bool, handled bool, err error) {
	if d.sets == HubSet || isHubKey(key) || !d.probationOverlay.isWritable(key) {
		return false, false, nil
	}
	base, err := d.loadOverlayBaselineIfNeeded(ctx, key)
	if err != nil {
		return false, true, err
	}
	var raw []byte
	o := &d.probationOverlay
	o.mu.Lock()
	if !o.writableLocked(key) {
		o.mu.Unlock()
		return false, false, nil
	}
	prev, had := o.entries[key]
	curRaw, curRev, exists := resolveOverlayEffective(prev, had, base)
	if !exists {
		o.mu.Unlock()
		return false, true, nil
	}
	raw = bytes.Clone(curRaw)
	o.entries[key] = nextOverlayEntry(prev, had, nil, true, curRev+1)
	o.mu.Unlock()
	return true, true, json.Unmarshal(raw, out)
}

func (d *DB) overlayPutSettingIfUnset(ctx context.Context, key string, raw []byte) (handled bool, err error) {
	if d.sets == HubSet || isHubKey(key) || !d.probationOverlay.isWritable(key) {
		return false, nil
	}
	base, err := d.loadOverlayBaselineIfNeeded(ctx, key)
	if err != nil {
		return true, err
	}
	o := &d.probationOverlay
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.writableLocked(key) {
		return false, nil
	}
	prev, had := o.entries[key]
	_, _, exists := resolveOverlayEffective(prev, had, base)
	if exists {
		return true, nil
	}
	o.entries[key] = nextOverlayEntry(prev, had, raw, false, 1)
	return true, nil
}

func (d *DB) overlayUpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, bool, error) {
	if d.sets == HubSet || !d.probationOverlay.isWritable(key) {
		return nil, false, nil
	}
	base, err := d.loadOverlayBaselineIfNeeded(ctx, key)
	if err != nil {
		return nil, true, err
	}
	o := &d.probationOverlay
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.writableLocked(key) {
		return nil, false, nil
	}
	prev, had := o.entries[key]
	curRaw, curRev, found := resolveOverlayEffective(prev, had, base)
	var curJSON json.RawMessage
	if found {
		curJSON = json.RawMessage(bytes.Clone(curRaw))
	}
	next, err := edit(curJSON)
	if err != nil {
		return nil, true, err
	}
	if next == nil {
		return curJSON, true, nil
	}
	clean, err := sanitizeSettingJSONB(key, next)
	if err != nil {
		return nil, true, err
	}
	o.entries[key] = nextOverlayEntry(prev, had, clean, false, curRev+1)
	return json.RawMessage(bytes.Clone(clean)), true, nil
}

func (d *DB) overlayCompareSetting(ctx context.Context, key string, revision int64, raw []byte) (bool, bool, error) {
	if d.sets == HubSet || !d.probationOverlay.isWritable(key) {
		return false, false, nil
	}
	if settingmap.Split(d.settingsTable(), key) {
		return false, true, fmt.Errorf("compare setting %s: member maps require CompareSettingRevision", key)
	}
	base, err := d.loadOverlayBaselineIfNeeded(ctx, key)
	if err != nil {
		return false, true, err
	}
	o := &d.probationOverlay
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.writableLocked(key) {
		return false, false, nil
	}
	prev, had := o.entries[key]
	curRaw, curRev, found := resolveOverlayEffective(prev, had, base)
	var curObj struct {
		Revision int64 `json:"revision"`
	}
	if found {
		_ = json.Unmarshal(curRaw, &curObj)
	}
	if curObj.Revision != revision {
		return false, true, nil
	}
	o.entries[key] = nextOverlayEntry(prev, had, raw, false, curRev+1)
	return true, true, nil
}

func (d *DB) overlayCompareSettingRevision(ctx context.Context, key string, expectedRev int64, raw []byte) (int64, bool, bool, error) {
	if d.sets == HubSet || !d.probationOverlay.isWritable(key) {
		return 0, false, false, nil
	}
	base, err := d.loadOverlayBaselineIfNeeded(ctx, key)
	if err != nil {
		return 0, false, true, err
	}
	o := &d.probationOverlay
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.writableLocked(key) {
		return 0, false, false, nil
	}
	prev, had := o.entries[key]
	_, curRev, found := resolveOverlayEffective(prev, had, base)
	if !found {
		curRev = 0
	}
	if curRev != expectedRev {
		return 0, false, true, nil
	}
	nextRev := curRev + 1
	o.entries[key] = nextOverlayEntry(prev, had, raw, false, nextRev)
	return nextRev, true, true, nil
}

func (d *DB) overlayCompareSettingsRevisions(ctx context.Context, expected map[string]int64, keys []string, raws [][]byte) (map[string]int64, bool, bool, error) {
	if d.sets == HubSet || !d.probationOverlay.active.Load() {
		return nil, false, false, nil
	}
	for i, key := range keys {
		if raws[i] != nil && !d.probationOverlay.isWritable(key) {
			return nil, false, false, nil
		}
	}
	bases := make(map[string]overlayBaseline, len(keys))
	for _, key := range keys {
		base, err := d.loadOverlayBaselineIfNeeded(ctx, key)
		if err != nil {
			return nil, false, true, err
		}
		bases[key] = base
	}
	o := &d.probationOverlay
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.active.Load() || o.sealing {
		return nil, false, false, nil
	}
	for i, key := range keys {
		if raws[i] != nil {
			if _, ok := o.allowed[key]; !ok {
				return nil, false, false, nil
			}
		}
	}
	// Pass 1: validate every expected revision atomically before mutating any entry.
	curRevs := make(map[string]int64, len(keys))
	for _, key := range keys {
		prev, had := o.entries[key]
		_, rev, found := resolveOverlayEffective(prev, had, bases[key])
		if !found {
			rev = 0
		}
		if want, check := expected[key]; check && want >= 0 && rev != want {
			return nil, false, true, nil
		}
		curRevs[key] = rev
	}
	// Pass 2: apply all writes atomically.
	revs := make(map[string]int64, len(keys))
	for i, key := range keys {
		if raws[i] == nil {
			revs[key] = curRevs[key]
			continue
		}
		prev, had := o.entries[key]
		nextRev := curRevs[key] + 1
		o.entries[key] = nextOverlayEntry(prev, had, raws[i], false, nextRev)
		revs[key] = nextRev
	}
	return revs, true, true, nil
}

// DeleteSetting removes key from the manager's settings table under the writer lease fence,
// or buffers the deletion in the Stage-A probation overlay when key is whitelisted.
func (d *DB) DeleteSetting(ctx context.Context, key string) error {
	if d.sets == HubSet {
		return errors.New("delete setting requires a manager database")
	}
	if isHubKey(key) {
		return fmt.Errorf("delete setting: %s is a hub key", key)
	}
	if key == ManagerWriterLeaseKey {
		return ErrWriterLeaseLost
	}
	if d.probationOverlay.tryDelete(key) {
		return nil
	}
	if l := d.writerLease.Load(); l != nil {
		return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
			if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `DELETE FROM `+d.settingsTable()+` WHERE key = $1`, key)
			return err
		})
	}
	_, err := d.pool.Exec(ctx, `DELETE FROM `+d.settingsTable()+` WHERE key = $1`, key)
	return err
}
