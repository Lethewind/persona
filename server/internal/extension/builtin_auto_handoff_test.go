package extension

import (
	"context"
	"errors"
	"testing"
	"time"
)

// autoHandoffFixture builds an enabled, persisted standard built-in whose
// automatic handoff is explicitly opted in, plus a signed official-market
// preview of its successor.
func autoHandoffFixture(t *testing.T) (*Registry, *identityStore, func() (*Preview, error)) {
	t.Helper()
	r, store, _, preview := builtinHandoffFixture(t, true)
	const id = "old-example"
	r.AllowAutoBuiltinHandoff(id)
	if err := r.SetEnabled(t.Context(), id, true, "test"); err != nil {
		t.Fatal(err)
	}
	return r, store, preview
}

// The automatic path commits the same identity and owner state as the manual
// path, but only after the digest is bound and the live row still qualifies.
func TestAutoHandoffPlanBindsDigestAndQualification(t *testing.T) {
	ctx := t.Context()
	r, _, preview := autoHandoffFixture(t)
	id := "old-example"

	pv, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	// Empty digest is rejected by checkHandoffPreview (errPlanDigest).
	if _, err := r.AutoUpgradePlan(ctx, id, pv.ID, "", nil, "test"); !errors.Is(err, errPlanDigest) {
		t.Fatalf("empty digest: %v", err)
	}
	// A wrong digest is rejected.
	if _, err := r.AutoUpgradePlan(ctx, id, pv.ID, pv.Digest+"x", nil, "test"); !errors.Is(err, errPlanDigest) {
		t.Fatalf("wrong digest: %v", err)
	}
	if cur := r.Snapshot(id); cur.Record.Source != SourceBuiltin {
		t.Fatal("rejected plan changed the row")
	}

	// Disable after preview: the automatic path must refuse (manual may continue).
	if err := r.SetEnabled(ctx, id, false, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AutoUpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test"); err == nil {
		t.Fatal("automatic handoff accepted a disabled row")
	}
	if cur := r.Snapshot(id); cur.Record.Source != SourceBuiltin || cur.Record.Enabled {
		t.Fatalf("disabled-row refusal changed state: %+v", cur.Record)
	}
	// Re-enable and commit: identity, slot and installed_at stay.
	if err := r.SetEnabled(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	// The preview's expiry/state still valid; rebuild a fresh preview because
	// the rejected plans discard nothing but the digest validation consumed.
	pv2, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.AutoUpgradePlan(ctx, id, pv2.ID, pv2.Digest, nil, "test")
	if err != nil {
		t.Fatalf("valid automatic handoff: %v", err)
	}
	if !p.Record.BuiltinPredecessor || p.Record.Source != SourceInstalled || p.Record.StorageKey() != id {
		t.Fatalf("handoff lost slot identity: %+v", p.Record)
	}
	if !p.Record.Enabled {
		t.Fatal("the enabled installation must stay enabled across the handoff")
	}
}

// A grant change after the preview is rejected at commit even with the right
// digest, because the automatic path re-reads the persisted grants.
func TestAutoHandoffPlanRejectsGrantDrift(t *testing.T) {
	ctx := t.Context()
	r, store, preview := autoHandoffFixture(t)
	id := "old-example"
	pv, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	row := store.rows[id]
	row.GrantedDigest = "changed-after-preview"
	row.Granted.Network = append(append([]string(nil), row.Granted.Network...), "evil.example")
	store.rows[id] = row
	if _, err := r.AutoUpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test"); !errors.Is(err, ErrSettingsMoved) && !errors.Is(err, ErrIdentity) {
		t.Fatalf("grant drift: %v", err)
	}
	if cur := r.Snapshot(id); cur.Record.Source != SourceBuiltin {
		t.Fatal("grant-drift refusal changed the source")
	}
}

// The auto path fails closed on a retained slot collision instead of adopting
// the uninstalled generation's storage key or configuration.
func TestAutoHandoffPlanRejectsRetainedSlotCollision(t *testing.T) {
	ctx := t.Context()
	r, store, preview := autoHandoffFixture(t)
	id := "old-example"
	inspector := &retainedInspectorStore{identityStore: store, retained: map[string]bool{id: true}}
	r.store = inspector
	pv, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.AutoUpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("retained collision: %v", err)
	}
	if cur := r.Snapshot(id); cur.Record.Source != SourceBuiltin {
		t.Fatal("collision refusal changed the row")
	}
	// Without a retained row the same plan proceeds (the store lacks the
	// inspector interface in other fixtures; here it implements it and says no).
	inspector.retained[id] = false
	pv2, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.AutoUpgradePlan(ctx, id, pv2.ID, pv2.Digest, nil, "test"); err != nil {
		t.Fatalf("no collision should allow the handoff: %v", err)
	}
}

// An uninstalled shell (InstalledAt set, UpdatedAt zero) is never auto-eligible
// at commit, even if the host registered the policy.
func TestAutoHandoffPlanRejectsUninstalledShell(t *testing.T) {
	ctx := t.Context()
	r, store, preview := autoHandoffFixture(t)
	id := "old-example"
	// An uninstalled shell has InstalledAt set but UpdatedAt zero in both the
	// persisted row and the live registration.
	row := store.rows[id]
	row.UpdatedAt = time.Time{}
	store.rows[id] = row
	r.mu.Lock()
	r.extensions[id].Record.UpdatedAt = time.Time{}
	r.mu.Unlock()
	pv, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.AutoUpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("shell: %v", err)
	}
}

type retainedInspectorStore struct {
	*identityStore
	retained map[string]bool
}

func (s *retainedInspectorStore) RetainedSlotExists(_ context.Context, key string) (bool, error) {
	return s.retained[key], nil
}
