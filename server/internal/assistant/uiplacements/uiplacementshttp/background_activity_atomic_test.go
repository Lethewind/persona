package uiplacementshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// atomicFixture wires Routes to the same settings-row bridge as the composition root and counts the two post-commit
// notifications separately.
type atomicFixture struct {
	mux             *http.ServeMux
	store           Store
	checked         checkedSettingsStore
	owner           assistantwire.UIPlacementOwnerRef
	layoutEvents    int
	profileChanges  int
	onLayoutEvent   func()
	onProfileChange func()
}

func newAtomicFixture(t *testing.T, st Store, checked checkedSettingsStore) *atomicFixture {
	t.Helper()
	f := &atomicFixture{
		mux: http.NewServeMux(), store: st, checked: checked,
		owner: assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "example-hub", ManagerID: "carrier"},
	}
	bridge := NewStoreBackgroundActivityBridge(func() Store { return st }, func(context.Context) {
		f.profileChanges++
		if f.onProfileChange != nil {
			f.onProfileChange()
		}
	})
	Routes(muxBinder(f.mux), "carrier", func() Store { return st },
		func(context.Context, assistantwire.UIPlacementInvalidation) {
			f.layoutEvents++
			if f.onLayoutEvent != nil {
				f.onLayoutEvent()
			}
		}, nil, WithBackgroundActivityBridge(bridge))
	return f
}

func newMemAtomicFixture(t *testing.T, st *platformtest.MemStore) *atomicFixture {
	t.Helper()
	return newAtomicFixture(t, st, st)
}

func (f *atomicFixture) get(t *testing.T) assistantwire.UIPlacementState {
	t.Helper()
	return response[assistantwire.UIPlacementState](t,
		uiPlacementRequest(f.mux, http.MethodGet, legacyPath, f.owner.HubScope, "full", nil), http.StatusOK)
}

func (f *atomicFixture) patchRecorder(t *testing.T, revision assistantwire.UIPlacementRevision, ops ...assistantwire.UIPlacementOp) *httptest.ResponseRecorder {
	t.Helper()
	body := encode(t, assistantwire.UIPlacementPatch{Owner: f.owner, Revision: revision, Operations: ops})
	return uiPlacementRequest(f.mux, http.MethodPatch, legacyPath, f.owner.HubScope, "full", body)
}

func (f *atomicFixture) patchOK(t *testing.T, revision assistantwire.UIPlacementRevision, ops ...assistantwire.UIPlacementOp) assistantwire.UIPlacementReceipt {
	t.Helper()
	return response[assistantwire.UIPlacementReceipt](t, f.patchRecorder(t, revision, ops...), http.StatusOK)
}

func (f *atomicFixture) raw(t *testing.T, key string) json.RawMessage {
	t.Helper()
	var raw json.RawMessage
	found, err := f.store.Setting(t.Context(), key, &raw)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		return nil
	}
	return raw
}

func (f *atomicFixture) revisions(t *testing.T) map[string]int64 {
	t.Helper()
	var layout, profile json.RawMessage
	revisions, err := f.checked.SettingsWithRevisions(t.Context(), map[string]any{
		settingKey(f.owner): &layout, backgroundActivityProfileKey: &profile,
	})
	if err != nil {
		t.Fatal(err)
	}
	return revisions
}

func seedProfile(t *testing.T, st *platformtest.MemStore, raw string) {
	t.Helper()
	if err := st.PutSetting(t.Context(), backgroundActivityProfileKey, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
}

func profileMembers(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	members := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &members); err != nil {
		t.Fatal(err)
	}
	return members
}

// failingFoldCommitStore rejects the profile write both at the legacy single-row seam and at the checked multi-row
// commit. The atomic route must surface the error before anything is committed; disabling the failure restores writes.
type failingFoldCommitStore struct {
	*platformtest.MemStore
	failProfile bool
}

var errInjectedProfileCommit = errors.New("injected profile commit failure")

func (s *failingFoldCommitStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if key == backgroundActivityProfileKey && s.failProfile {
		return nil, errInjectedProfileCommit
	}
	return s.MemStore.UpdateSetting(ctx, key, edit)
}

func (s *failingFoldCommitStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if _, writingProfile := values[backgroundActivityProfileKey]; writingProfile && s.failProfile {
		return nil, false, errInjectedProfileCommit
	}
	return s.MemStore.CompareSettingsRevisions(ctx, expected, values)
}

// profileRaceStore simulates another settings surface committing an independent profile field after the route read its
// snapshot and before the compare-and-set. The first candidate loses; the route must retry and merge into the winner.
type profileRaceStore struct {
	*platformtest.MemStore
	raceProfile bool
	races       int
}

func (s *profileRaceStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if _, writingProfile := values[backgroundActivityProfileKey]; writingProfile && s.raceProfile {
		s.raceProfile = false
		s.races++
		_, err := s.MemStore.UpdateSetting(ctx, backgroundActivityProfileKey, func(current json.RawMessage) (json.RawMessage, error) {
			members := profileMembersNoFail(current)
			members["independent_profile_edit"] = json.RawMessage(`{"writer":"another-settings-surface"}`)
			return json.Marshal(members)
		})
		if err != nil {
			return nil, false, err
		}
		return nil, false, nil
	}
	return s.MemStore.CompareSettingsRevisions(ctx, expected, values)
}

func profileMembersNoFail(raw json.RawMessage) map[string]json.RawMessage {
	members := map[string]json.RawMessage{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &members)
	}
	if members == nil {
		members = map[string]json.RawMessage{}
	}
	return members
}

func TestBackgroundActivityAtomicCommitPublishesAfterCommit(t *testing.T) {
	st := &platformtest.MemStore{}
	seedProfile(t, st, `{"pinned_conversations":["c1"],"main_background_folded":true,"future_member":{"keep":[1,2]}}`)
	f := newMemAtomicFixture(t, st)
	before := f.get(t)
	beforeLayout := f.raw(t, settingKey(f.owner))
	beforeRevisions := f.revisions(t)

	var order []string
	f.onProfileChange = func() {
		order = append(order, "profile")
		if bytes.Equal(f.raw(t, settingKey(f.owner)), beforeLayout) {
			t.Error("profile notification ran before the layout commit was visible")
		}
	}
	f.onLayoutEvent = func() {
		order = append(order, "layout")
		if !bytes.Contains(f.raw(t, backgroundActivityProfileKey), []byte(`"main_background_folded":false`)) {
			t.Error("layout invalidation ran before the profile commit was visible")
		}
	}

	receipt := f.patchOK(t, before.Layout.Revision, backgroundOp(pinned))
	afterRevisions := f.revisions(t)
	if afterRevisions[settingKey(f.owner)] != beforeRevisions[settingKey(f.owner)]+1 {
		t.Fatalf("layout revision did not advance exactly once: before=%d after=%d",
			beforeRevisions[settingKey(f.owner)], afterRevisions[settingKey(f.owner)])
	}
	if afterRevisions[backgroundActivityProfileKey] != beforeRevisions[backgroundActivityProfileKey]+1 {
		t.Fatalf("profile revision did not advance exactly once: before=%d after=%d",
			beforeRevisions[backgroundActivityProfileKey], afterRevisions[backgroundActivityProfileKey])
	}
	profile := profileMembers(t, f.raw(t, backgroundActivityProfileKey))
	var folded bool
	if err := json.Unmarshal(profile["main_background_folded"], &folded); err != nil || folded {
		t.Fatalf("fold = %s, want false", profile["main_background_folded"])
	}
	if string(profile["future_member"]) != `{"keep":[1,2]}` {
		t.Fatalf("unknown future member lost: %s", profile["future_member"])
	}
	var pins []string
	if err := json.Unmarshal(profile["pinned_conversations"], &pins); err != nil || len(pins) != 1 || pins[0] != "c1" {
		t.Fatalf("sibling profile field lost: %s", profile["pinned_conversations"])
	}
	if f.profileChanges != 1 || f.layoutEvents != 1 {
		t.Fatalf("notifications profile=%d layout=%d, want 1/1", f.profileChanges, f.layoutEvents)
	}
	if len(order) != 2 || order[0] != "profile" || order[1] != "layout" {
		t.Fatalf("post-commit notification order = %v, want [profile layout]", order)
	}
	if receipt.Layout.Revision == before.Layout.Revision {
		t.Fatal("successful PATCH kept the old public layout revision")
	}
}

func TestBackgroundActivityAtomicProfileFailureRollsBackEverything(t *testing.T) {
	st := &failingFoldCommitStore{MemStore: &platformtest.MemStore{}, failProfile: true}
	seedProfile(t, st.MemStore, `{"main_background_folded":true,"future_member":{"keep":true}}`)
	f := newAtomicFixture(t, st, st)
	before := f.get(t)
	layoutBefore := f.raw(t, settingKey(f.owner))
	profileBefore := f.raw(t, backgroundActivityProfileKey)
	revisionsBefore := f.revisions(t)
	putsBefore := st.Puts()

	w := f.patchRecorder(t, before.Layout.Revision, backgroundOp(pinned))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", w.Code, w.Body)
	}
	if got := f.raw(t, settingKey(f.owner)); !bytes.Equal(got, layoutBefore) {
		t.Fatalf("layout changed after failed profile commit:\nbefore=%s\nafter=%s", layoutBefore, got)
	}
	if got := f.raw(t, backgroundActivityProfileKey); !bytes.Equal(got, profileBefore) {
		t.Fatalf("profile changed after failed commit:\nbefore=%s\nafter=%s", profileBefore, got)
	}
	if got := f.revisions(t); got[settingKey(f.owner)] != revisionsBefore[settingKey(f.owner)] ||
		got[backgroundActivityProfileKey] != revisionsBefore[backgroundActivityProfileKey] {
		t.Fatalf("revisions changed after failed commit: before=%v after=%v", revisionsBefore, got)
	}
	if st.Puts() != putsBefore {
		t.Fatalf("settings writes = %d, want 0", st.Puts()-putsBefore)
	}
	if f.layoutEvents != 0 || f.profileChanges != 0 {
		t.Fatalf("notifications after rollback: layout=%d profile=%d", f.layoutEvents, f.profileChanges)
	}

	// The failed transaction fenced nothing: once the profile write recovers, the same client revision still commits.
	st.failProfile = false
	receipt := f.patchOK(t, before.Layout.Revision, backgroundOp(pinned))
	if receipt.Layout.Revision == before.Layout.Revision {
		t.Fatal("retry did not advance the layout revision")
	}
}

func TestBackgroundActivityAtomicRejectsInvalidProfileBeforeLayoutWrite(t *testing.T) {
	st := &platformtest.MemStore{}
	seedProfile(t, st, `["not","an","object"]`)
	f := newMemAtomicFixture(t, st)
	before := f.get(t)
	layoutBefore := f.raw(t, settingKey(f.owner))
	revisionsBefore := f.revisions(t)

	if w := f.patchRecorder(t, before.Layout.Revision, backgroundOp(pinned)); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", w.Code, w.Body)
	}
	if got := f.raw(t, settingKey(f.owner)); !bytes.Equal(got, layoutBefore) {
		t.Fatalf("layout changed despite invalid profile merge: %s", got)
	}
	if got := f.revisions(t); got[settingKey(f.owner)] != revisionsBefore[settingKey(f.owner)] {
		t.Fatalf("layout revision changed: before=%d after=%d", revisionsBefore[settingKey(f.owner)], got[settingKey(f.owner)])
	}
	if f.layoutEvents != 0 || f.profileChanges != 0 {
		t.Fatalf("notifications after validation failure: layout=%d profile=%d", f.layoutEvents, f.profileChanges)
	}
}

func TestBackgroundActivityAtomicConflictAndStaleRevision(t *testing.T) {
	t.Run("stale public revision is 409 and touches neither profile nor notifications", func(t *testing.T) {
		st := &platformtest.MemStore{}
		seedProfile(t, st, `{"main_background_folded":true,"future_member":1}`)
		f := newMemAtomicFixture(t, st)
		first := f.get(t)
		f.patchOK(t, first.Layout.Revision, backgroundOp(pinned))
		profileBefore := f.raw(t, backgroundActivityProfileKey)
		revisionsBefore := f.revisions(t)
		f.layoutEvents, f.profileChanges = 0, 0

		w := f.patchRecorder(t, first.Layout.Revision, backgroundOp(hidden))
		if rejection := response[assistantwire.UIPlacementRejection](t, w, http.StatusConflict); !rejection.Reread ||
			rejection.Code != assistantwire.UIPlacementRejectCodeRevisionConflict {
			t.Fatalf("rejection = %+v, want revision conflict with reread", rejection)
		}
		if got := f.raw(t, backgroundActivityProfileKey); !bytes.Equal(got, profileBefore) {
			t.Fatalf("profile changed on stale revision: %s", got)
		}
		if got := f.revisions(t); got[backgroundActivityProfileKey] != revisionsBefore[backgroundActivityProfileKey] {
			t.Fatal("profile revision changed on stale layout revision")
		}
		if f.layoutEvents != 0 || f.profileChanges != 0 {
			t.Fatalf("notifications on conflict: layout=%d profile=%d", f.layoutEvents, f.profileChanges)
		}
	})

	t.Run("layout CAS conflict replays into the adapter's 409", func(t *testing.T) {
		st := &layoutRaceStore{MemStore: &platformtest.MemStore{}}
		seedProfile(t, st.MemStore, `{"main_background_folded":true}`)
		f := newAtomicFixture(t, st, st)
		before := f.get(t)
		profileBefore := f.raw(t, backgroundActivityProfileKey)
		st.arm(t, settingKey(f.owner), before.Layout.Revision)

		w := f.patchRecorder(t, before.Layout.Revision, backgroundOp(pinned))
		if rejection := response[assistantwire.UIPlacementRejection](t, w, http.StatusConflict); rejection.Code != assistantwire.UIPlacementRejectCodeRevisionConflict {
			t.Fatalf("rejection = %+v, want revision conflict", rejection)
		}
		if !st.raced {
			t.Fatal("test did not interleave a layout CAS conflict")
		}
		if got := f.raw(t, backgroundActivityProfileKey); !bytes.Equal(got, profileBefore) {
			t.Fatalf("profile changed after losing the layout CAS: %s", got)
		}
		if f.layoutEvents != 0 || f.profileChanges != 0 {
			t.Fatalf("notifications after layout conflict: layout=%d profile=%d", f.layoutEvents, f.profileChanges)
		}
	})
}

// layoutRaceStore commits a competitor's new public layout revision before the first compare, then reports a definite
// conflict without applying the route's candidate.
type layoutRaceStore struct {
	*platformtest.MemStore
	race       bool
	raced      bool
	layoutKey  string
	competitor assistantwire.UIPlacementRevision
}

func (s *layoutRaceStore) arm(t *testing.T, key string, _ assistantwire.UIPlacementRevision) {
	t.Helper()
	s.race, s.layoutKey, s.competitor = true, key, newRevision()
}

func (s *layoutRaceStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if s.race {
		s.race, s.raced = false, true
		_, err := s.MemStore.UpdateSetting(ctx, s.layoutKey, func(current json.RawMessage) (json.RawMessage, error) {
			members := profileMembersNoFail(current)
			revision, _ := json.Marshal(s.competitor)
			members["revision"] = revision
			return json.Marshal(members)
		})
		if err != nil {
			return nil, false, err
		}
		return nil, false, nil
	}
	return s.MemStore.CompareSettingsRevisions(ctx, expected, values)
}

func TestBackgroundActivityAtomicConcurrentProfileEditAndProtectedUndo(t *testing.T) {
	t.Run("independent profile field survives a CAS retry", func(t *testing.T) {
		st := &profileRaceStore{MemStore: &platformtest.MemStore{}}
		seedProfile(t, st.MemStore, `{"main_background_folded":true,"future_member":{"keep":[1,2]}}`)
		f := newAtomicFixture(t, st, st)
		before := f.get(t)
		st.raceProfile = true

		f.patchOK(t, before.Layout.Revision, backgroundOp(pinned))
		if st.races != 1 {
			t.Fatalf("profile CAS races = %d, want 1", st.races)
		}
		profile := profileMembers(t, f.raw(t, backgroundActivityProfileKey))
		if string(profile["independent_profile_edit"]) != `{"writer":"another-settings-surface"}` {
			t.Fatalf("concurrent independent profile edit lost: %s", profile["independent_profile_edit"])
		}
		if string(profile["future_member"]) != `{"keep":[1,2]}` {
			t.Fatalf("unknown profile member lost: %s", profile["future_member"])
		}
		if f.profileChanges != 1 || f.layoutEvents != 1 {
			t.Fatalf("notifications after retried commit: profile=%d layout=%d, want 1/1", f.profileChanges, f.layoutEvents)
		}
	})

	t.Run("protected undo survives an interleaved independent profile edit", func(t *testing.T) {
		st := &profileRaceStore{MemStore: &platformtest.MemStore{}}
		seedProfile(t, st.MemStore, `{"main_background_folded":true,"future_member":{"keep":true}}`)
		f := newAtomicFixture(t, st, st)
		state := f.get(t)
		f.patchOK(t, state.Layout.Revision, backgroundOp(pinned))
		state = f.get(t)

		adopted := f.patchOK(t, state.Layout.Revision, backgroundAdoptOp(state))
		if adopted.ProtectedUndo == nil {
			t.Fatalf("adoption did not create protected undo: %+v", adopted)
		}
		f.layoutEvents, f.profileChanges, st.races = 0, 0, 0
		st.raceProfile = true

		body := puUndoBody(t, f.owner, adopted.Layout.Revision)
		w := uiPlacementRequest(f.mux, http.MethodPatch, legacyPath, f.owner.HubScope, "full", body)
		undone := response[assistantwire.UIPlacementReceipt](t, w, http.StatusOK)
		if undone.Layout.Revision == adopted.Layout.Revision {
			t.Fatal("undo kept the consumed revision")
		}
		if st.races != 1 {
			t.Fatalf("undo CAS races = %d, want 1", st.races)
		}
		profile := profileMembers(t, f.raw(t, backgroundActivityProfileKey))
		if BackgroundFoldedFromProfileJSON(f.raw(t, backgroundActivityProfileKey)) {
			t.Fatalf("undo did not restore expanded canonical fold: %s", profile["main_background_folded"])
		}
		if string(profile["independent_profile_edit"]) != `{"writer":"another-settings-surface"}` {
			t.Fatalf("independent profile edit lost during undo: %s", profile["independent_profile_edit"])
		}
		if f.profileChanges != 1 || f.layoutEvents != 1 {
			t.Fatalf("undo notifications: profile=%d layout=%d, want 1/1", f.profileChanges, f.layoutEvents)
		}
		after := f.get(t)
		if got := effectiveBackgroundVisibility(after, "global"); got != pinned {
			t.Fatalf("post-undo global visibility = %q, want pinned", got)
		}
	})
}

func TestBackgroundActivityAtomicUnrelatedLayoutEditLeavesProfileAlone(t *testing.T) {
	st := &platformtest.MemStore{}
	seedProfile(t, st, `{"main_background_folded":true,"future_member":{"keep":true}}`)
	f := newMemAtomicFixture(t, st)
	before := f.get(t)

	// Another surface changes the canonical fold without touching the layout row.
	_, err := st.UpdateSetting(t.Context(), backgroundActivityProfileKey, func(current json.RawMessage) (json.RawMessage, error) {
		members := profileMembersNoFail(current)
		members["main_background_folded"] = json.RawMessage(`false`)
		members["out_of_band"] = json.RawMessage(`"kept"`)
		return json.Marshal(members)
	})
	if err != nil {
		t.Fatal(err)
	}
	profileBefore := f.raw(t, backgroundActivityProfileKey)
	profileRevisionBefore := f.revisions(t)[backgroundActivityProfileKey]

	thinking := assistantwire.UIPlacementOp{
		Op:         assistantwire.UIPlacementOpSetVisibility,
		Target:     &assistantwire.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: "core/message.thinking-block"},
		Visibility: hidden,
	}
	f.patchOK(t, before.Layout.Revision, thinking)
	if got := f.raw(t, backgroundActivityProfileKey); !bytes.Equal(got, profileBefore) {
		t.Fatalf("unrelated layout edit rewrote profile:\nbefore=%s\nafter=%s", profileBefore, got)
	}
	if got := f.revisions(t)[backgroundActivityProfileKey]; got != profileRevisionBefore {
		t.Fatalf("profile revision advanced from %d to %d", profileRevisionBefore, got)
	}
	if f.profileChanges != 0 || f.layoutEvents != 1 {
		t.Fatalf("notifications: profile=%d layout=%d, want 0/1", f.profileChanges, f.layoutEvents)
	}
}

// TestBackgroundActivityAtomicPostgresRollback fails the deferred profile UPDATE at COMMIT after both row updates have
// executed in the same transaction. The layout update must roll back with it and the client revision must stay usable.
func TestBackgroundActivityAtomicPostgresRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("real Postgres test")
	}
	url := pooltest.Migrated(t, db.ManagerSet, true)
	database, observer, _ := pooltest.OpenObserved(t, url)
	st := Store(database)
	f := newAtomicFixture(t, st, database)
	ctx := t.Context()

	if err := database.PutSetting(ctx, backgroundActivityProfileKey, json.RawMessage(`{"main_background_folded":true,"future_member":{"keep":true}}`)); err != nil {
		t.Fatal(err)
	}
	before := f.get(t)
	layoutKey := settingKey(f.owner)

	rowState := func(key string) (string, int64) {
		t.Helper()
		var value string
		var revision int64
		if err := observer.QueryRow(ctx, `SELECT value::text, revision FROM settings WHERE key=$1`, key).Scan(&value, &revision); err != nil {
			t.Fatal(err)
		}
		return value, revision
	}
	layoutBefore, layoutRevisionBefore := rowState(layoutKey)
	profileBefore, profileRevisionBefore := rowState(backgroundActivityProfileKey)

	_, err := observer.Exec(ctx, `
		CREATE FUNCTION reject_background_profile() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected background profile rejection' USING ERRCODE='23514'; END $$;
		CREATE CONSTRAINT TRIGGER reject_background_profile AFTER UPDATE ON settings DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW WHEN (NEW.key = 'assistant') EXECUTE FUNCTION reject_background_profile()`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = observer.Exec(context.Background(), `DROP TRIGGER IF EXISTS reject_background_profile ON settings; DROP FUNCTION IF EXISTS reject_background_profile()`)
	})

	w := f.patchRecorder(t, before.Layout.Revision, backgroundOp(pinned))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", w.Code, w.Body)
	}
	if got, rev := rowState(layoutKey); got != layoutBefore || rev != layoutRevisionBefore {
		t.Fatalf("layout did not roll back: rev %d -> %d\n%s\n%s", layoutRevisionBefore, rev, layoutBefore, got)
	}
	if got, rev := rowState(backgroundActivityProfileKey); got != profileBefore || rev != profileRevisionBefore {
		t.Fatalf("profile did not roll back: rev %d -> %d\n%s\n%s", profileRevisionBefore, rev, profileBefore, got)
	}
	if f.layoutEvents != 0 || f.profileChanges != 0 {
		t.Fatalf("notifications after rollback: layout=%d profile=%d", f.layoutEvents, f.profileChanges)
	}

	if _, err := observer.Exec(ctx, `DROP TRIGGER reject_background_profile ON settings; DROP FUNCTION reject_background_profile()`); err != nil {
		t.Fatal(err)
	}
	receipt := f.patchOK(t, before.Layout.Revision, backgroundOp(pinned))
	if receipt.Layout.Revision == before.Layout.Revision {
		t.Fatal("committed retry kept the old public revision")
	}
	if f.layoutEvents != 1 || f.profileChanges != 1 {
		t.Fatalf("notifications after successful retry: layout=%d profile=%d", f.layoutEvents, f.profileChanges)
	}
}
