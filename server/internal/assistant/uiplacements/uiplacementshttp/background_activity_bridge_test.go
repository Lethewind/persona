package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestBackgroundActivityMappingPolarity(t *testing.T) {
	cases := []struct {
		name       string
		visibility assistantwire.UIPlacementVisibility
		folded     bool
		supported  bool
	}{
		{name: "hidden means folded", visibility: hidden, folded: true, supported: true},
		{name: "pinned means expanded", visibility: pinned, folded: false, supported: true},
		{name: "more is not a toggle value", visibility: more, supported: false},
		{name: "empty is not a toggle value", visibility: "", supported: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			folded, ok := BackgroundActivityFolded(tc.visibility)
			if ok != tc.supported {
				t.Fatalf("supported = %v, want %v", ok, tc.supported)
			}
			if ok && folded != tc.folded {
				t.Fatalf("folded = %v, want %v", folded, tc.folded)
			}
			if ok {
				if got := BackgroundActivityVisibility(folded); got != tc.visibility {
					t.Fatalf("round trip visibility = %q, want %q", got, tc.visibility)
				}
			}
		})
	}
}

func TestBackgroundActivityChoiceIsClosedTwoState(t *testing.T) {
	choice := backgroundActivityChoice()
	if choice.ID != messageBackgroundActivity || choice.RegionID != messageProcessBlocks {
		t.Fatalf("unexpected choice target: %+v", choice)
	}
	if choice.Scope != "global" {
		t.Fatalf("choice scope = %q, want global", choice.Scope)
	}
	if len(choice.Visibilities) != 2 || choice.Visibilities[0] != hidden || choice.Visibilities[1] != pinned {
		t.Fatalf("visibilities = %v, want [hidden pinned] sorted", choice.Visibilities)
	}
}

func TestBackgroundFoldedFromProfileJSONBackwardCompatibility(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "empty blob defaults folded", raw: "", want: true},
		{name: "missing key defaults folded", raw: `{"other":1}`, want: true},
		{name: "null defaults folded", raw: `{"main_background_folded":null}`, want: true},
		{name: "explicit true folds", raw: `{"main_background_folded":true}`, want: true},
		{name: "explicit false expands", raw: `{"main_background_folded":false}`, want: false},
		{name: "unknown siblings tolerated", raw: `{"main_background_folded":false,"future_field":{"x":1},"n":null}`, want: false},
		{name: "malformed blob fails closed to folded", raw: `{not json`, want: true},
		{name: "legacy string is not bool but decode error folds", raw: `{"main_background_folded":"true"}`, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := BackgroundFoldedFromProfileJSON(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("BackgroundFoldedFromProfileJSON = %v, want %v", got, tc.want)
			}
		})
	}
	// Keep the pointer fixture explicit so the nil-pointer branch is covered.
	var p struct {
		MainBackgroundFolded *bool `json:"main_background_folded"`
	}
	if err := json.Unmarshal([]byte(`{}`), &p); err != nil || p.MainBackgroundFolded != nil {
		t.Fatalf("nil fixture unexpected: %+v %v", p, err)
	}
}

func TestReconcileBackgroundActivityStateAllScopes(t *testing.T) {
	// Historical layout with the leaf overridden in both a form-factor sheet and global, plus an effective bucket.
	state := &assistantwire.UIPlacementState{
		Layout: assistantwire.UIPlacementLayout{
			Overrides: []assistantwire.UIPlacementBucket{
				{Scope: "web:regular", RegionID: messageProcessBlocks, Entries: []assistantwire.UIPlacementEntry{
					{ID: messageBackgroundActivity, Visibility: pinned},
					{ID: "core/message.thinking-block", Visibility: pinned},
				}},
				{Scope: "global", RegionID: messageProcessBlocks, Entries: []assistantwire.UIPlacementEntry{
					{ID: messageBackgroundActivity, Visibility: pinned},
				}},
				{Scope: "global", RegionID: "core/message.footer", Entries: []assistantwire.UIPlacementEntry{
					{ID: messageCopy, Visibility: hidden},
				}},
			},
		},
		Effective: []assistantwire.UIPlacementBucket{
			{Scope: "web:regular", RegionID: messageProcessBlocks, Entries: []assistantwire.UIPlacementEntry{
				{ID: messageBackgroundActivity, Visibility: pinned},
			}},
		},
	}

	// Canonical says folded=true -> every layer must read hidden.
	ReconcileBackgroundActivityState(state, true)
	for _, bucket := range state.Layout.Overrides {
		if bucket.RegionID != messageProcessBlocks {
			continue
		}
		for _, entry := range bucket.Entries {
			if entry.ID == messageBackgroundActivity && entry.Visibility != hidden {
				t.Fatalf("override %s leaf = %q, want hidden", bucket.Scope, entry.Visibility)
			}
		}
	}
	if got := state.Effective[0].Entries[0].Visibility; got != hidden {
		t.Fatalf("effective leaf = %q, want hidden", got)
	}
	// Unrelated region untouched.
	footer := state.Layout.Overrides[2]
	if footer.Entries[0].Visibility != hidden {
		t.Fatalf("unrelated footer entry mutated: %+v", footer.Entries[0])
	}

	// Canonical says expanded=false -> pinned everywhere, including a missing effective entry appended.
	ReconcileBackgroundActivityState(state, false)
	for _, bucket := range state.Layout.Overrides {
		if bucket.RegionID != messageProcessBlocks {
			continue
		}
		for _, entry := range bucket.Entries {
			if entry.ID == messageBackgroundActivity && entry.Visibility != pinned {
				t.Fatalf("override %s leaf = %q, want pinned", bucket.Scope, entry.Visibility)
			}
		}
	}
	if got := state.Effective[0].Entries[0].Visibility; got != pinned {
		t.Fatalf("effective leaf = %q, want pinned", got)
	}
}

func TestReconcileBackgroundActivityStateCreatesGlobalOverride(t *testing.T) {
	state := &assistantwire.UIPlacementState{Layout: assistantwire.UIPlacementLayout{Overrides: []assistantwire.UIPlacementBucket{}}}
	ReconcileBackgroundActivityState(state, false)
	if len(state.Layout.Overrides) != 1 {
		t.Fatalf("overrides = %d buckets, want one global bucket", len(state.Layout.Overrides))
	}
	bucket := state.Layout.Overrides[0]
	if bucket.Scope != "global" || bucket.RegionID != messageProcessBlocks || len(bucket.Entries) != 1 {
		t.Fatalf("unexpected synthetic override: %+v", bucket)
	}
	if bucket.Entries[0].Visibility != pinned {
		t.Fatalf("synthetic visibility = %q, want pinned", bucket.Entries[0].Visibility)
	}
}

func TestReconcileDefaultHiddenLeavesLayoutUntouched(t *testing.T) {
	state := &assistantwire.UIPlacementState{Layout: assistantwire.UIPlacementLayout{Overrides: []assistantwire.UIPlacementBucket{}}}
	ReconcileBackgroundActivityState(state, true)
	if len(state.Layout.Overrides) != 0 {
		t.Fatalf("default folded read must not synthesize overrides, got %+v", state.Layout.Overrides)
	}
}

// A legacy row can carry the leaf only in a narrower scope (e.g. ios:compact=pinned) with no global override. When
// the canonical fold is expanded, the narrower leaf must be rewritten to pinned AND a global pinned override must be
// synthesized; treating the narrow bucket as the global carrier left the global sheet at baseline hidden and broke the
// single global product switch.
func TestReconcileNarrowOnlyOverrideSynthesizesGlobal(t *testing.T) {
	narrow := func() *assistantwire.UIPlacementState {
		return &assistantwire.UIPlacementState{
			Layout: assistantwire.UIPlacementLayout{Overrides: []assistantwire.UIPlacementBucket{
				{Scope: "ios:compact", RegionID: messageProcessBlocks, Entries: []assistantwire.UIPlacementEntry{
					{ID: messageBackgroundActivity, Visibility: pinned},
				}},
			}},
		}
	}

	t.Run("expanded rewrites narrow and synthesizes global pinned", func(t *testing.T) {
		state := narrow()
		ReconcileBackgroundActivityState(state, false)

		var narrowVis, globalVis string
		var globalBuckets int
		for _, bucket := range state.Layout.Overrides {
			if bucket.RegionID != messageProcessBlocks {
				continue
			}
			if bucket.Scope == "global" {
				globalBuckets++
				globalVis = string(composerEntry(bucket, messageBackgroundActivity).Visibility)
			}
			if bucket.Scope == "ios:compact" {
				narrowVis = string(composerEntry(bucket, messageBackgroundActivity).Visibility)
			}
		}
		if globalBuckets != 1 {
			t.Fatalf("global buckets = %d, want exactly one synthesized global", globalBuckets)
		}
		if globalVis != string(pinned) {
			t.Fatalf("synthesized global visibility = %q, want pinned", globalVis)
		}
		if narrowVis != string(pinned) {
			t.Fatalf("narrow override visibility = %q, want pinned", narrowVis)
		}
	})

	t.Run("folded rewrites narrow to hidden but synthesizes nothing", func(t *testing.T) {
		state := narrow()
		ReconcileBackgroundActivityState(state, true)
		if len(state.Layout.Overrides) != 1 {
			t.Fatalf("folded narrow-only read must keep only the narrow bucket, got %+v", state.Layout.Overrides)
		}
		bucket := state.Layout.Overrides[0]
		if bucket.Scope != "ios:compact" || composerEntry(bucket, messageBackgroundActivity).Visibility != hidden {
			t.Fatalf("narrow bucket = %+v, want ios:compact hidden", bucket)
		}
	})
}

func TestBackgroundActivityVisibilityBatch(t *testing.T) {
	op := func(vis assistantwire.UIPlacementVisibility) assistantwire.UIPlacementOp {
		return assistantwire.UIPlacementOp{
			Op:         assistantwire.UIPlacementOpSetVisibility,
			Target:     &assistantwire.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
			Visibility: vis,
		}
	}
	t.Run("single hidden", func(t *testing.T) {
		vis, ok := backgroundActivityVisibility([]assistantwire.UIPlacementOp{op(hidden)})
		if !ok || vis != hidden {
			t.Fatalf("got %q %v", vis, ok)
		}
	})
	t.Run("last leaf op wins", func(t *testing.T) {
		vis, ok := backgroundActivityVisibility([]assistantwire.UIPlacementOp{op(hidden), op(pinned)})
		if !ok || vis != pinned {
			t.Fatalf("got %q %v, want pinned", vis, ok)
		}
	})
	t.Run("unrelated ops absent", func(t *testing.T) {
		other := assistantwire.UIPlacementOp{Op: assistantwire.UIPlacementOpSetVisibility, Target: &assistantwire.UIPlacementTarget{ID: "core/message.copy"}, Visibility: hidden}
		if _, ok := backgroundActivityVisibility([]assistantwire.UIPlacementOp{other}); ok {
			t.Fatal("unrelated leaf reported")
		}
	})
	t.Run("unsupported visibility rejected", func(t *testing.T) {
		if _, ok := backgroundActivityVisibility([]assistantwire.UIPlacementOp{op(more)}); ok {
			t.Fatal("more must not map to a canonical bool")
		}
	})
}

// fakeFoldStore is a mutex-guarded canonical bool store for bridge concurrency tests.
type fakeFoldStore struct {
	mu     sync.Mutex
	folded bool
	reads  int
	writes int
	fail   bool
}

func (f *fakeFoldStore) read(_ context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.fail {
		return false, errors.New("read unavailable")
	}
	return f.folded, nil
}

func (f *fakeFoldStore) write(_ context.Context, folded bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	if f.fail {
		return errors.New("write unavailable")
	}
	f.folded = folded
	return nil
}

func TestBackgroundActivityBridgeSetVisibilityConverges(t *testing.T) {
	store := &fakeFoldStore{folded: true}
	b := NewBackgroundActivityBridge(store.read, store.write)
	if err := b.SetVisibility(context.Background(), pinned); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Folded(context.Background()); got {
		t.Fatalf("canonical folded = %v, want false after pinned", got)
	}
	if err := b.SetVisibility(context.Background(), hidden); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Folded(context.Background()); !got {
		t.Fatalf("canonical folded = %v, want true after hidden", got)
	}
	if err := b.SetVisibility(context.Background(), more); err == nil {
		t.Fatal("expected error for more visibility")
	}
}

func TestBackgroundActivityBridgeReconcilePropagatesReadError(t *testing.T) {
	store := &fakeFoldStore{fail: true}
	b := NewBackgroundActivityBridge(store.read, store.write)
	if err := b.Reconcile(context.Background(), &assistantwire.UIPlacementState{}); err == nil {
		t.Fatal("expected read error to surface")
	}
}

// TestBackgroundActivityBridgeConcurrentToggles runs many parallel toggles under -race; the canonical store must
// never corrupt and every completed visibility write must leave the store in a valid bool state.
func TestBackgroundActivityBridgeConcurrentToggles(t *testing.T) {
	store := &fakeFoldStore{folded: true}
	b := NewBackgroundActivityBridge(store.read, store.write)
	const goroutines = 16
	const iterations = 64
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				vis := hidden
				if (g+i)%2 == 0 {
					vis = pinned
				}
				if err := b.SetVisibility(context.Background(), vis); err != nil {
					t.Errorf("SetVisibility: %v", err)
					return
				}
				if _, err := b.Folded(context.Background()); err != nil {
					t.Errorf("Folded: %v", err)
					return
				}
				state := &assistantwire.UIPlacementState{}
				if err := b.Reconcile(context.Background(), state); err != nil {
					t.Errorf("Reconcile: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.writes != goroutines*iterations {
		t.Fatalf("writes = %d, want %d", store.writes, goroutines*iterations)
	}
}

func TestBackgroundActivityBridgeNilSafe(t *testing.T) {
	var b *BackgroundActivityBridge
	if got, err := b.Folded(context.Background()); err != nil || !got {
		t.Fatalf("nil bridge Folded = %v %v, want true nil", got, err)
	}
	if err := b.SetVisibility(context.Background(), pinned); err != nil {
		t.Fatalf("nil bridge SetVisibility: %v", err)
	}
	if err := b.Reconcile(context.Background(), &assistantwire.UIPlacementState{}); err != nil {
		t.Fatalf("nil bridge Reconcile: %v", err)
	}
}
