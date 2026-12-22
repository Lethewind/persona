package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// drainWirePlaces waits for any pending or in-flight async wire-place refresh
// to finish (test helper; never call while holding locks).
func (a *app) drainWirePlaces() {
	if a == nil {
		return
	}
	for {
		a.wirePlaces.mu.Lock()
		if a.wirePlaces.closed || (!a.wirePlaces.running && !a.wirePlaces.dirty) {
			a.wirePlaces.mu.Unlock()
			return
		}
		ch := a.wirePlaces.doneCh
		if ch == nil {
			ch = make(chan struct{})
			a.wirePlaces.doneCh = ch
		}
		a.wirePlaces.mu.Unlock()
		<-ch
	}
}

func TestWirePlacesSidecarRoundTripCorruptAndExpiry(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

	// Missing sidecar loads cleanly as empty without error.
	empty, err := loadWirePlacesSidecarAt(dir, now)
	if err != nil {
		t.Fatalf("missing sidecar err = %v, want nil", err)
	}
	if empty.hasEntries() {
		t.Fatalf("missing sidecar should have no entries: %+v", empty)
	}

	// Valid sidecar round-trips verbatim (preserving case and punctuation).
	orig := &wirePlacesSidecar{
		Version:   wirePlacesCacheVersion,
		UpdatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
		Conversations: map[string]memsrc.WireConversationPlace{
			"conv-leader-1": {Space: "", Project: "Orchard-Alpha"},
			"conv-space-1":  {Space: "Botanical", Project: ""},
		},
		Sessions: map[string]memsrc.WireSessionPlace{
			"sess-1": {Found: true, LogicalID: "conv-root-9", Main: false, Space: "Botanical", Project: "Orchard-Alpha"},
		},
	}
	if err := saveWirePlacesSidecar(dir, orig); err != nil {
		t.Fatalf("saveWirePlacesSidecar: %v", err)
	}
	got, err := loadWirePlacesSidecarAt(dir, now)
	if err != nil {
		t.Fatalf("loadWirePlacesSidecarAt valid: %v", err)
	}
	if got.Conversations["conv-leader-1"].Project != "Orchard-Alpha" || got.Conversations["conv-leader-1"].Space != "" {
		t.Fatalf("conv-leader-1 = %+v", got.Conversations["conv-leader-1"])
	}
	if got.Conversations["conv-space-1"].Space != "Botanical" || got.Sessions["sess-1"].LogicalID != "conv-root-9" || got.Sessions["sess-1"].Project != "Orchard-Alpha" {
		t.Fatalf("round-trip mismatch: %+v", got)
	}

	// Corrupt, truncated, trailing-data, wrong-version, missing updated_at, and
	// expired (>7d) sidecars must be discarded wholesale (never partially loaded).
	badFiles := []struct {
		name    string
		content string
		checkAt time.Time
	}{
		{
			name:    "truncated_json",
			content: `{"version":1,"updated_at":"2026-08-15T10:00:00Z","conversations":{"c1":{"project":"orchard-alpha"`,
			checkAt: now,
		},
		{
			name:    "trailing_garbage",
			content: `{"version":1,"updated_at":"2026-08-15T10:00:00Z","conversations":{"c1":{"project":"orchard-alpha"}}} trailing`,
			checkAt: now,
		},
		{
			name:    "unsupported_version",
			content: `{"version":99,"updated_at":"2026-08-15T10:00:00Z","conversations":{"c1":{"project":"orchard-alpha"}}}`,
			checkAt: now,
		},
		{
			name:    "missing_updated_at",
			content: `{"version":1,"conversations":{"c1":{"project":"orchard-alpha"}}}`,
			checkAt: now,
		},
		{
			name:    "expired_over_max_age",
			content: `{"version":1,"updated_at":"2026-08-01T00:00:00Z","conversations":{"c1":{"project":"orchard-alpha"}}}`,
			checkAt: now,
		},
	}
	for _, tc := range badFiles {
		t.Run(tc.name, func(t *testing.T) {
			sub := t.TempDir()
			if err := os.WriteFile(filepath.Join(sub, wirePlacesCacheFile), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			sc, err := loadWirePlacesSidecarAt(sub, tc.checkAt)
			if err == nil {
				t.Fatalf("%s: expected error, got nil (sc=%+v)", tc.name, sc)
			}
			if sc.hasEntries() {
				t.Fatalf("%s: bad sidecar must be discarded wholesale, got %+v", tc.name, sc)
			}
		})
	}
}

// Verifies the default unavailableWireSessionPlacesFetcher read-only extension
// point: before the hub exposes a batch session-places RPC, any entry whose
// user-grade exclusion/reinclusion or unmapped agent-backed project exclusion
// relies on agent session coordinates flows through resolveWireWhereIssue to
// NoSend (counted with entry ID recorded), while pure limited positive places
// degrade to unstated per the single grade-aware disposal function.
func TestDefaultUnavailableSessionPlacesFetcherConservativePath(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	if _, err := (unavailableWireSessionPlacesFetcher{}).FetchSessionPlaces(context.Background(), []string{
		"sess-1",
	}); !errors.Is(err, ErrWireSessionPlacesUnavailable) {
		t.Fatalf("default fetcher err = %v, want ErrWireSessionPlacesUnavailable", err)
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	byID := map[string][]settle.ClaimsCorrection{
		"e-sess-user-excl": {{
			Event: settle.ApplicabilityCorrection{
				ID:         "corr-sess-excl-1",
				At:         "2026-08-12",
				Type:       settle.ApplicabilityNotHere,
				Dimension:  settle.CorrectionDimensionPlace,
				DirectUser: true,
				Place:      &settle.Place{System: settle.SystemPersona, Task: "agents/node-north/sess-1"},
			},
		}},
		"e-sess-user-reinc": {
			{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-sess-reinc-parent",
					At:         "2026-08-11",
					Type:       settle.ApplicabilityNotHere,
					Dimension:  settle.CorrectionDimensionPlace,
					DirectUser: true,
					Place:      &settle.Place{System: settle.SystemPersona, Project: "orchard-alpha"},
				},
			},
			{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-sess-reinc-child",
					At:         "2026-08-12",
					Type:       settle.ApplicabilityHereToo,
					Dimension:  settle.CorrectionDimensionPlace,
					DirectUser: true,
					Place:      &settle.Place{System: settle.SystemPersona, Project: "orchard-alpha", Task: "agents/node-north/sess-2"},
				},
			},
		},
		"e-sess-proj-excl": {{
			Event: settle.ApplicabilityCorrection{
				ID:         "corr-sess-proj-1",
				At:         "2026-08-12",
				Type:       settle.ApplicabilityNotHere,
				Dimension:  settle.CorrectionDimensionPlace,
				DirectUser: true,
				Place:      &settle.Place{System: settle.SystemPersona, Project: "unlisted-worktree"},
			},
		}},
	}
	a := newApp()
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	a.wireReader = testAppPerEntryWireReader(byID)
	a.wireReaderKey = "test-unavailable-session-places"
	t.Cleanup(a.Close)

	cfg := curate.Defaults()
	cfg.WireApplicability = true
	a.c = &curate.Curator{
		St:   st,
		Cfg:  cfg,
		Loc:  time.UTC,
		Live: &curate.Live{},
		Lang: "zh-Hans",
	}

	st.Lock()
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}}
	st.S.Entries["e-sess-user-excl"] = &entry.Entry{
		ID: "e-sess-user-excl", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
		Text:  "Inspect nursery mist nozzle pressure before noon",
		First: "2026-08-01", Last: "2026-08-10",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAgent, Ref: "agents/node-north/sess-1", Day: "2026-08-10", Workspace: "orchard-alpha",
		}},
	}
	st.S.Entries["e-sess-user-reinc"] = &entry.Entry{
		ID: "e-sess-user-reinc", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
		Text:  "Log soil moisture chart in greenhouse notebook",
		First: "2026-08-01", Last: "2026-08-10",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAgent, Ref: "agents/node-north/sess-2", Day: "2026-08-10", Workspace: "orchard-alpha",
		}},
	}
	st.S.Entries["e-sess-proj-excl"] = &entry.Entry{
		ID: "e-sess-proj-excl", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
		Text:  "Check cider press seal ring before pressing",
		First: "2026-08-01", Last: "2026-08-10",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAgent, Ref: "agents/node-north/sess-3", Day: "2026-08-10", Workspace: "unlisted-worktree",
		}},
	}
	st.S.Entries["e-sess-limited-pos"] = &entry.Entry{
		ID: "e-sess-limited-pos", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
		Text:  "Wash orchard harvest baskets after picking",
		First: "2026-08-01", Last: "2026-08-10",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "unlisted-worktree"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAgent, Ref: "agents/node-north/sess-4", Day: "2026-08-10", Workspace: "unlisted-worktree",
		}},
	}
	a.openWirePlaces(st.Dir, st.S)
	a.c.Publish()
	st.Unlock()

	res, counts, err := a.memoryPage(memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         50,
		ResidentBytes: 8192,
		AsOfDay:       "2026-08-15",
	})
	if err != nil {
		t.Fatalf("memoryPage: %v", err)
	}
	if counts.WireAudit == nil {
		t.Fatal("expected WireAudit")
	}

	gotByID := map[string]memsrc.Entry{}
	for _, ent := range res.Entries {
		gotByID[ent.ID] = ent
	}
	for _, omitted := range []string{"e-sess-user-excl", "e-sess-user-reinc", "e-sess-proj-excl"} {
		if _, present := gotByID[omitted]; present {
			t.Errorf("entry %s depending on unavailable session_places must be omitted (NoSend)", omitted)
		}
		if !slices.Contains(counts.WireAudit.NoSendIDs, omitted) {
			t.Errorf("NoSendIDs = %v, want %s recorded", counts.WireAudit.NoSendIDs, omitted)
		}
		if !slices.Contains(counts.WireAudit.AlignedNoSendIDs, omitted) {
			t.Errorf("AlignedNoSendIDs = %v, want %s recorded", counts.WireAudit.AlignedNoSendIDs, omitted)
		}
	}
	if counts.WireAudit.NoSend != 3 || counts.WireAudit.AlignedNoSend != 3 {
		t.Fatalf("NoSend=%d AlignedNoSend=%d, want 3/3 (audit=%+v)", counts.WireAudit.NoSend, counts.WireAudit.AlignedNoSend, counts.WireAudit)
	}
	if counts.WireAudit.NoSendReasons[memsrc.WireNoSendUnalignedUserExclusion] != 2 ||
		counts.WireAudit.NoSendReasons[memsrc.WireNoSendUnalignedUserReincluded] != 1 {
		t.Fatalf("NoSendReasons = %+v, want unaligned_user_exclusion=2 unaligned_user_reincluded=1", counts.WireAudit.NoSendReasons)
	}
	// Pure limited positive entry with no user exclusions degrades to unstated via resolveWireWhereIssue.
	pos, ok := gotByID["e-sess-limited-pos"]
	if !ok {
		t.Fatalf("expected e-sess-limited-pos to emit degraded, got entries=%+v", res.Entries)
	}
	if pos.Where == nil || pos.Where.Mode != settle.WireModeUnstated || len(pos.Where.Places) != 0 {
		t.Fatalf("e-sess-limited-pos where = %+v, want bare unstated", pos.Where)
	}
}

// Verifies kb.changed(projects) triggers singleflight async WirePlaceIndex
// refresh (max concurrency == 1), persists wire-places-cache.json atomically,
// invalidates memory pool caches so memory.entries immediately aligns new Dirs
// and direction-leader coordinates, does not revert on an unrelated Publish()
// carrying stale state.Exits.Projects, and hands back cleanly when a daily
// Publish() updates state.Exits.Projects.
func TestWirePlacesKBChangedSingleflightRefreshAndRaceSafety(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	a := newApp()
	a.pubDebounce = -1
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	a.wireReader = testAppPerEntryWireReader(nil)
	a.wireReaderKey = "test-kb-changed-refresh"
	t.Cleanup(a.Close)

	cfg := curate.Defaults()
	cfg.WireApplicability = true
	a.c = &curate.Curator{
		St:   st,
		Cfg:  cfg,
		Loc:  time.UTC,
		Live: &curate.Live{},
		Lang: "zh-Hans",
	}
	a.c.OnPublish = a.onPublish

	var activeFetches atomic.Int32
	var maxConcurrent atomic.Int32
	var kbFetchCount atomic.Int32
	var convFetchCount atomic.Int32
	kbEntered := make(chan struct{})
	kbRelease := make(chan struct{})
	var kbOnce sync.Once
	a.wirePlaces.fetchProjects = func(ctx context.Context) ([]entry.KBProject, error) {
		cur := activeFetches.Add(1)
		defer activeFetches.Add(-1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		if kbFetchCount.Add(1) == 1 {
			kbOnce.Do(func() { close(kbEntered) })
			select {
			case <-kbRelease:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return []entry.KBProject{
			{ID: "orchard-alpha", Name: "Orchard Alpha", Dirs: []string{"node-north:/work/orchard-wt"}},
		}, nil
	}
	a.wirePlaces.fetchConvs = func(context.Context) ([]convsrc.ConversationPlace, error) {
		convFetchCount.Add(1)
		return []convsrc.ConversationPlace{
			{ID: "conv-leader-9", Space: "", Project: "orchard-alpha"},
		}, nil
	}

	st.Lock()
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}}
	st.S.Entries["e-dir-01"] = &entry.Entry{
		ID: "e-dir-01", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
		Text:  "Check wooden crates in orchard shed before packing",
		First: "2026-08-01", Last: "2026-08-10",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-wt"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/persona-conv-leader-9", Day: "2026-08-10", Workspace: "orchard-wt",
		}},
	}
	a.openWirePlaces(st.Dir, st.S)
	// Mark startup refresh recent so only kb.changed(projects) triggers the
	// background refresh tested below (zero race with res1).
	a.wirePlaces.mu.Lock()
	a.wirePlaces.lastRefresh = time.Now().UTC()
	a.wirePlaces.mu.Unlock()
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()

	findEntry := func(entries []memsrc.Entry, id string) (memsrc.Entry, bool) {
		for _, ent := range entries {
			if ent.ID == id {
				return ent, true
			}
		}
		return memsrc.Entry{}, false
	}

	// Before kb.changed, orchard-wt is not yet in Dirs or Conversations -> degrades.
	res1, _, err := a.memoryPage(memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         20,
		ResidentBytes: 8192,
		AsOfDay:       "2026-08-15",
	})
	if err != nil {
		t.Fatalf("memoryPage before refresh: %v", err)
	}
	e1, ok := findEntry(res1.Entries, "e-dir-01")
	if !ok || e1.Where == nil || e1.Where.Mode != settle.WireModeUnstated {
		t.Fatalf("before refresh expected e-dir-01 degraded unstated, got ok=%v ent=%+v all=%+v", ok, e1, res1.Entries)
	}

	// Burst kb.changed(projects) while fetch #1 is blocked inside the gate,
	// forcing subsequent schedules to collide with the in-flight refresh (-race).
	payload, _ := json.Marshal(wire.KBChangedEvent{Kind: "projects", ID: "orchard-alpha", What: "dirs"})
	if _, err := a.event(context.Background(), "kb.changed", payload); err != nil {
		t.Fatalf("first kb.changed: %v", err)
	}
	select {
	case <-kbEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("first kb.changed refresh did not enter fetchProjects gate")
	}

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = a.event(context.Background(), "kb.changed", payload)
		}()
	}
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _ = a.memoryPage(memsrc.Params{
				Contribution:  memorySourceID,
				Limit:         20,
				ResidentBytes: 8192,
				AsOfDay:       "2026-08-15",
			})
		}()
	}
	wg.Wait()
	if got := activeFetches.Load(); got != 1 {
		close(kbRelease)
		t.Fatalf("activeFetches while gated = %d, want 1 (singleflight violated)", got)
	}
	close(kbRelease)
	a.drainWirePlaces()

	if maxConcurrent.Load() != 1 {
		t.Fatalf("wire places singleflight ran concurrently: maxConcurrent=%d, want 1", maxConcurrent.Load())
	}
	if got := kbFetchCount.Load(); got < 1 || got > 2 {
		t.Fatalf("kbFetchCount = %d, want coalesced in [1, 2]", got)
	}
	// kb.changed(projects) must refresh KB projects only without re-paging
	// assistant.conversations on every KB edit.
	if got := convFetchCount.Load(); got != 0 {
		t.Fatalf("kb.changed(projects) should not re-page conversations: convFetchCount=%d, want 0", got)
	}

	// Scheduled conversation refresh persists wire-places-cache.json atomically.
	a.scheduleWirePlacesRefresh("test-convs", false)
	a.drainWirePlaces()
	if got := convFetchCount.Load(); got != 1 {
		t.Fatalf("scheduled conversation refresh convFetchCount = %d, want 1", got)
	}
	sc, err := loadWirePlacesSidecar(dir)
	if err != nil {
		t.Fatalf("loadWirePlacesSidecar after refresh: %v", err)
	}
	if sc.Conversations["conv-leader-9"].Project != "orchard-alpha" || sc.Conversations["conv-leader-9"].Space != "" {
		t.Fatalf("persisted sidecar conv-leader-9 = %+v, want project=orchard-alpha space=\"\"", sc.Conversations["conv-leader-9"])
	}

	// Subsequent memory.entries immediately aligns orchard-wt -> orchard-alpha.
	res2, _, err := a.memoryPage(memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         20,
		ResidentBytes: 8192,
		AsOfDay:       "2026-08-15",
	})
	if err != nil {
		t.Fatalf("memoryPage after refresh: %v", err)
	}
	e2, ok := findEntry(res2.Entries, "e-dir-01")
	if !ok || e2.Where == nil || e2.Where.Mode != settle.WireModeLimited ||
		len(e2.Where.Places) != 1 || e2.Where.Places[0].ID != "orchard-alpha" {
		t.Fatalf("after kb.changed refresh expected e-dir-01 limited [orchard-alpha], got ok=%v ent=%+v", ok, e2)
	}

	// An unrelated Publish() with unchanged st.Exits.Projects must NOT revert liveProjects.
	st.Lock()
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()
	if gotSlug, ok := a.wirePlaceIndexSnapshot().LookupKBProject("orchard-wt"); !ok || gotSlug != "orchard-alpha" {
		t.Fatalf("unrelated Publish reverted kb.changed dirs: got (%q, %v)", gotSlug, ok)
	}

	// A daily Publish() updating st.Exits.Projects replaces liveProjects cleanly.
	st.Lock()
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{
		{ID: "bakery-north", Name: "Bakery North", Dirs: []string{"node-north:/work/bakery-wt"}},
	}}
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()
	if gotSlug, ok := a.wirePlaceIndexSnapshot().LookupKBProject("bakery-wt"); !ok || gotSlug != "bakery-north" {
		t.Fatalf("daily Publish did not update WirePlaceIndex: got (%q, %v)", gotSlug, ok)
	}
}

type failingPartialKBSource struct {
	kbsrc.Source
}

func (failingPartialKBSource) List(context.Context, string) ([]wire.KBEntry, error) {
	return []wire.KBEntry{
		{Kind: "projects", ID: "orchard-alpha", Name: "Orchard Alpha"},
		{Kind: "projects", ID: "bakery-north", Name: "Bakery North"},
	}, nil
}

func (failingPartialKBSource) Get(_ context.Context, _, id string) (wire.KBDetail, error) {
	if id == "orchard-alpha" {
		return wire.KBDetail{
			Kind: "projects",
			ID:   "orchard-alpha",
			Meta: json.RawMessage(`{"id":"orchard-alpha","dirs":["node-north:/work/orchard-wt"]}`),
		}, nil
	}
	return wire.KBDetail{}, errors.New("simulated hub offline mid-list")
}

func TestFetchKBProjectsFromSourceRejectsPartialRead(t *testing.T) {
	ps, err := fetchKBProjectsFromSource(context.Background(), failingPartialKBSource{})
	if err == nil {
		t.Fatalf("expected error on mid-list kb.get failure, got projects=%+v", ps)
	}
}

// Verifies concurrent atomic online sidecar saves and offline read-only
// exit-audit loads never observe a half-written payload, and runExitAudit reads
// a valid sidecar without writing to dir while treating a corrupt/expired
// sidecar as unloaded.
func TestWirePlacesSidecarConcurrentOfflineReadAndExitAudit(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

	seed := &wirePlacesSidecar{
		Version:   wirePlacesCacheVersion,
		UpdatedAt: now.Format(time.RFC3339),
		Conversations: map[string]memsrc.WireConversationPlace{
			"conv-leader-1": {Space: "", Project: "orchard-alpha"},
		},
	}
	if err := saveWirePlacesSidecar(dir, seed); err != nil {
		t.Fatalf("initial saveWirePlacesSidecar: %v", err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			proj := "orchard-alpha"
			if i%2 == 1 {
				proj = "bakery-north"
			}
			sc := &wirePlacesSidecar{
				Version:   wirePlacesCacheVersion,
				UpdatedAt: now.Format(time.RFC3339),
				Conversations: map[string]memsrc.WireConversationPlace{
					"conv-leader-1": {Space: "", Project: proj},
				},
			}
			if err := saveWirePlacesSidecar(dir, sc); err != nil {
				errCh <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			sc, err := loadWirePlacesSidecarAt(dir, now)
			if err != nil {
				errCh <- err
				return
			}
			p := sc.Conversations["conv-leader-1"].Project
			if p != "orchard-alpha" && p != "bakery-north" {
				errCh <- errors.New("observed unexpected project " + p)
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent atomic save/read failed: %v", err)
	}

	// Offline exit-audit uses a valid sidecar read-only to resolve leader-backed
	// project alignment, and treats an expired sidecar as unloaded without failing.
	auditDir := t.TempDir()
	st, err := store.Open(auditDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-08-15"}
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}}
	st.S.Entries["e-audit-leader"] = &entry.Entry{
		ID: "e-audit-leader", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
		Text:  "Inspect orchard cellar doors before evening",
		First: "2026-08-01", Last: "2026-08-15",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "leader-local-wt"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/persona-conv-leader-1", Day: "2026-08-15", Workspace: "leader-local-wt",
		}},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("st.Save: %v", err)
	}
	st.Unlock()
	_ = st.Close()

	// Missing sidecar is reported explicitly as places_cache_status="missing".
	repMissing, err := runExitAudit(exitAuditOpts{
		State:         auditDir,
		Today:         "2026-08-15",
		Lang:          "en",
		ResidentBytes: 8192,
		List:          memsrc.StandingProfileLegacy,
		WireHubCaps:   exitAuditDefaultWireHubCaps,
	})
	if err != nil {
		t.Fatalf("runExitAudit missing sidecar: %v", err)
	}
	if repMissing.WireAssumptions == nil || repMissing.WireAssumptions.PlacesCacheStatus != exitaudit.WirePlacesCacheMissing || repMissing.WireAssumptions.PlacesCacheReason != "" {
		t.Fatalf("missing sidecar PlacesCache = %+v, want status=missing reason=\"\"", repMissing.WireAssumptions)
	}

	sidecarPath := filepath.Join(auditDir, wirePlacesCacheFile)
	if err := saveWirePlacesSidecar(auditDir, &wirePlacesSidecar{
		Version:   wirePlacesCacheVersion,
		UpdatedAt: "2026-08-15T08:00:00Z",
		Conversations: map[string]memsrc.WireConversationPlace{
			"conv-leader-1": {Space: "", Project: "orchard-alpha"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(sidecarPath)
	if err != nil {
		t.Fatal(err)
	}

	repValid, err := runExitAudit(exitAuditOpts{
		State:         auditDir,
		Today:         "2026-08-15",
		Lang:          "en",
		ResidentBytes: 8192,
		List:          memsrc.StandingProfileLegacy,
		WireHubCaps:   exitAuditDefaultWireHubCaps,
	})
	if err != nil {
		t.Fatalf("runExitAudit valid sidecar: %v", err)
	}
	if repValid.WireAssumptions == nil || repValid.WireAssumptions.Status != exitaudit.WireStatusEvaluated || repValid.WireAudit == nil {
		t.Fatalf("unexpected wire status: %+v", repValid.WireAssumptions)
	}
	if repValid.WireAssumptions.PlacesCacheStatus != exitaudit.WirePlacesCacheLoaded || repValid.WireAssumptions.PlacesCacheReason != "" {
		t.Fatalf("valid sidecar PlacesCache = %+v, want status=loaded reason=\"\"", repValid.WireAssumptions)
	}
	if repValid.WireAudit.AlignedCoarsened != 1 || repValid.WireAudit.AlignedDegraded != 0 {
		t.Fatalf("valid sidecar should align leader-local-wt -> orchard-alpha (coarsened=1), got %+v", repValid.WireAudit)
	}
	afterInfo, err := os.Stat(sidecarPath)
	if err != nil || !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("exit-audit must not modify sidecar: before=%v after=%v err=%v", beforeInfo.ModTime(), afterInfo.ModTime(), err)
	}

	// Replace with an expired sidecar (>7d before 2026-08-15): exit-audit discards
	// it as unloaded, reports places_cache_status="discarded" with reason, and
	// falls back to conservative unaligned degradation.
	if err := saveWirePlacesSidecar(auditDir, &wirePlacesSidecar{
		Version:   wirePlacesCacheVersion,
		UpdatedAt: "2026-08-01T00:00:00Z",
		Conversations: map[string]memsrc.WireConversationPlace{
			"conv-leader-1": {Space: "", Project: "orchard-alpha"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	repExpired, err := runExitAudit(exitAuditOpts{
		State:         auditDir,
		Today:         "2026-08-15",
		Lang:          "en",
		ResidentBytes: 8192,
		List:          memsrc.StandingProfileLegacy,
		WireHubCaps:   exitAuditDefaultWireHubCaps,
	})
	if err != nil {
		t.Fatalf("runExitAudit expired sidecar: %v", err)
	}
	if repExpired.WireAssumptions == nil || repExpired.WireAssumptions.PlacesCacheStatus != exitaudit.WirePlacesCacheDiscarded || !strings.Contains(repExpired.WireAssumptions.PlacesCacheReason, "expired") {
		t.Fatalf("expired sidecar PlacesCache = %+v, want status=discarded with expired reason", repExpired.WireAssumptions)
	}
	if repExpired.WireAudit == nil || repExpired.WireAudit.AlignedDegraded != 1 || repExpired.WireAudit.DegradedReasons[memsrc.WireDegradeUnalignedProject] != 1 {
		t.Fatalf("expired sidecar must be treated as unloaded (unaligned_project=1), got %+v", repExpired.WireAudit)
	}

	// Replace with a corrupt truncated sidecar: exit-audit reports discarded + decode reason.
	if err := os.WriteFile(sidecarPath, []byte(`{"version":1,"conversations":{"conv-leader-1":{"project":"orchard"`), 0o600); err != nil {
		t.Fatal(err)
	}
	repCorrupt, err := runExitAudit(exitAuditOpts{
		State:         auditDir,
		Today:         "2026-08-15",
		Lang:          "en",
		ResidentBytes: 8192,
		List:          memsrc.StandingProfileLegacy,
		WireHubCaps:   exitAuditDefaultWireHubCaps,
	})
	if err != nil {
		t.Fatalf("runExitAudit corrupt sidecar: %v", err)
	}
	if repCorrupt.WireAssumptions == nil || repCorrupt.WireAssumptions.PlacesCacheStatus != exitaudit.WirePlacesCacheDiscarded || !strings.Contains(repCorrupt.WireAssumptions.PlacesCacheReason, "decode") {
		t.Fatalf("corrupt sidecar PlacesCache = %+v, want status=discarded with decode reason", repCorrupt.WireAssumptions)
	}
	if repCorrupt.WireAudit == nil || repCorrupt.WireAudit.AlignedDegraded != 1 || repCorrupt.WireAudit.DegradedReasons[memsrc.WireDegradeUnalignedProject] != 1 {
		t.Fatalf("corrupt sidecar must be treated as unloaded (unaligned_project=1), got %+v", repCorrupt.WireAudit)
	}

	// Unreadable sidecar path (directory at sidecar filename): exit-audit reports
	// places_cache_status="discarded" with filename-only reason (never leaking
	// the state directory's absolute path), and -wire-hub-caps none omits
	// places_cache_* altogether without reading the sidecar.
	if err := os.Remove(sidecarPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sidecarPath, 0o700); err != nil {
		t.Fatal(err)
	}
	repUnreadable, err := runExitAudit(exitAuditOpts{
		State:         auditDir,
		Today:         "2026-08-15",
		Lang:          "en",
		ResidentBytes: 8192,
		List:          memsrc.StandingProfileLegacy,
		WireHubCaps:   exitAuditDefaultWireHubCaps,
	})
	if err != nil {
		t.Fatalf("runExitAudit unreadable sidecar: %v", err)
	}
	if repUnreadable.WireAssumptions == nil || repUnreadable.WireAssumptions.PlacesCacheStatus != exitaudit.WirePlacesCacheDiscarded {
		t.Fatalf("unreadable sidecar PlacesCache = %+v, want status=discarded", repUnreadable.WireAssumptions)
	}
	if !strings.Contains(repUnreadable.WireAssumptions.PlacesCacheReason, wirePlacesCacheFile) {
		t.Fatalf("unreadable sidecar reason %q must mention %q", repUnreadable.WireAssumptions.PlacesCacheReason, wirePlacesCacheFile)
	}
	if strings.Contains(repUnreadable.WireAssumptions.PlacesCacheReason, auditDir) {
		t.Fatalf("unreadable sidecar reason %q must not leak state dir path %q", repUnreadable.WireAssumptions.PlacesCacheReason, auditDir)
	}
	repNoneUnreadable, err := runExitAudit(exitAuditOpts{
		State:         auditDir,
		Today:         "2026-08-15",
		Lang:          "en",
		ResidentBytes: 8192,
		List:          memsrc.StandingProfileLegacy,
		WireHubCaps:   "none",
	})
	if err != nil {
		t.Fatalf("runExitAudit none with unreadable sidecar: %v", err)
	}
	if repNoneUnreadable.WireAssumptions == nil || repNoneUnreadable.WireAssumptions.PlacesCacheStatus != "" || repNoneUnreadable.WireAssumptions.PlacesCacheReason != "" {
		t.Fatalf("none WireHubCaps must not read sidecar or set places_cache fields, got %+v", repNoneUnreadable.WireAssumptions)
	}
	rawNoneUnreadable, err := json.Marshal(repNoneUnreadable)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawNoneUnreadable), `"places_cache`) {
		t.Fatalf("none WireHubCaps JSON must omit places_cache fields: %s", string(rawNoneUnreadable))
	}
}

type gatedWireSessionFetcher struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	calls   atomic.Int32
}

func (g *gatedWireSessionFetcher) FetchSessionPlaces(ctx context.Context, _ []string) (map[string]memsrc.WireSessionPlace, error) {
	g.calls.Add(1)
	if g.entered != nil {
		g.once.Do(func() { close(g.entered) })
	}
	if g.release != nil {
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, ErrWireSessionPlacesUnavailable
}

// End-to-end corrupt sidecar test: a truncated wire-places-cache.json is
// discarded wholesale and a user-grade exclusion targeting an offline 8-hex
// truncated conversation ID must be omitted (NoSend) with its ID recorded.
func TestWirePlacesCorruptSidecarBlocksUserTruncatedConvIDEndToEnd(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, wirePlacesCacheFile), []byte(`{"version":1,"updated_at":"2026-08-15T10:00:00Z","conversations":{"1a2b3c4d":{"project":"orchard"`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	byID := map[string][]settle.ClaimsCorrection{
		"e-corrupt-trunc-user": {{
			Event: settle.ApplicabilityCorrection{
				ID:         "corr-trunc-user-1",
				At:         "2026-08-12",
				Type:       settle.ApplicabilityNotHere,
				Dimension:  settle.CorrectionDimensionPlace,
				DirectUser: true,
				Place:      &settle.Place{System: settle.SystemPersona, Task: "chats/persona-1a2b3c4d"},
			},
			Reading: false,
		}},
	}
	a := newApp()
	a.pubDebounce = -1
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	a.wireReader = testAppPerEntryWireReader(byID)
	a.wireReaderKey = "test-corrupt-trunc-user"
	t.Cleanup(a.Close)

	cfg := curate.Defaults()
	cfg.WireApplicability = true
	a.c = &curate.Curator{
		St:   st,
		Cfg:  cfg,
		Loc:  time.UTC,
		Live: &curate.Live{},
		Lang: "zh-Hans",
	}
	st.Lock()
	st.S.Entries["e-corrupt-trunc-user"] = &entry.Entry{
		ID: "e-corrupt-trunc-user", Facet: entry.Interaction, Status: entry.Stable, Count: 2,
		Text:  "Keep orchard crate tallies on paper cards",
		First: "2026-08-01", Last: "2026-08-10",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
	}
	a.openWirePlaces(st.Dir, st.S)
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()

	res, counts, err := a.memoryPage(memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         20,
		ResidentBytes: 8192,
		AsOfDay:       "2026-08-15",
	})
	if err != nil {
		t.Fatalf("memoryPage: %v", err)
	}
	for _, ent := range res.Entries {
		if ent.ID == "e-corrupt-trunc-user" {
			t.Fatalf("corrupt sidecar allowed user-grade truncated conv exclusion entry to emit: %+v", ent)
		}
	}
	if counts.WireAudit == nil || counts.WireAudit.NoSend != 1 || counts.WireAudit.AlignedNoSend != 1 {
		t.Fatalf("WireAudit = %+v, want NoSend=1 AlignedNoSend=1", counts.WireAudit)
	}
	if counts.WireAudit.NoSendReasons[memsrc.WireNoSendUnalignedUserExclusion] != 1 {
		t.Fatalf("NoSendReasons = %+v, want %s=1", counts.WireAudit.NoSendReasons, memsrc.WireNoSendUnalignedUserExclusion)
	}
	if !slices.Contains(counts.WireAudit.NoSendIDs, "e-corrupt-trunc-user") || !slices.Contains(counts.WireAudit.AlignedNoSendIDs, "e-corrupt-trunc-user") {
		t.Fatalf("NoSendIDs=%v AlignedNoSendIDs=%v, want e-corrupt-trunc-user", counts.WireAudit.NoSendIDs, counts.WireAudit.AlignedNoSendIDs)
	}
}

// Regression test for stale-snapshot rollback between background refresh and
// Publish(): pauses executeWirePlacesRefresh after reading Live.Snapshot() (P0)
// and before taking wirePlaces.mu, publishes P1 on the main goroutine, then
// releases refresh and verifies the published index retains P1.
func TestWirePlacesRefreshDoesNotRevertNewerPublishProjects(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	a := newApp()
	a.pubDebounce = -1
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	t.Cleanup(a.Close)

	cfg := curate.Defaults()
	cfg.WireApplicability = true
	a.c = &curate.Curator{
		St:   st,
		Cfg:  cfg,
		Loc:  time.UTC,
		Live: &curate.Live{},
		Lang: "zh-Hans",
	}
	a.c.OnPublish = a.onPublish

	gate := &gatedWireSessionFetcher{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	a.wirePlaces.sessionFetcher = gate
	a.wirePlaces.fetchConvs = func(context.Context) ([]convsrc.ConversationPlace, error) {
		return []convsrc.ConversationPlace{
			{ID: "conv-race-1", Space: "botanical", Project: ""},
		}, nil
	}

	st.Lock()
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{
		{ID: "orchard-alpha", Name: "Orchard Alpha", Dirs: []string{"node-north:/work/orchard-wt"}},
	}}
	// One live agent-evidence entry ensures executeWirePlacesRefresh invokes
	// sessionFetcher strictly after Live.Snapshot() and before wirePlaces.mu.Lock().
	st.S.Entries["e-agent-gate"] = &entry.Entry{
		ID: "e-agent-gate", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
		Text:  "Check orchard ladders before autumn harvest",
		First: "2026-08-01", Last: "2026-08-10",
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/node-north/sess-gate", Day: "2026-08-10"}},
	}
	a.openWirePlaces(st.Dir, st.S)
	a.wirePlaces.mu.Lock()
	a.wirePlaces.lastRefresh = time.Now().UTC()
	a.wirePlaces.mu.Unlock()
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()

	a.scheduleWirePlacesRefresh("test-stale-race", false)
	select {
	case <-gate.entered:
	case <-time.After(2 * time.Second):
		close(gate.release)
		t.Fatal("background refresh did not reach sessionFetcher gate")
	}

	// Publish newer project table P1 while background refresh holds stale P0.
	st.Lock()
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{
		{ID: "bakery-north", Name: "Bakery North", Dirs: []string{"node-north:/work/bakery-wt"}},
	}}
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()

	if slug, ok := a.wirePlaceIndexSnapshot().LookupKBProject("bakery-wt"); !ok || slug != "bakery-north" {
		close(gate.release)
		t.Fatalf("after Publish(P1) expected bakery-wt -> bakery-north, got (%q, %v)", slug, ok)
	}

	// Release background refresh and verify it does NOT roll the index back to P0.
	close(gate.release)
	a.drainWirePlaces()

	idx := a.wirePlaceIndexSnapshot()
	if slug, ok := idx.LookupKBProject("bakery-wt"); !ok || slug != "bakery-north" {
		t.Fatalf("stale refresh reverted newer Publish(P1): bakery-wt -> (%q, %v), want (bakery-north, true)", slug, ok)
	}
	if slug, ok := idx.LookupKBProject("orchard-wt"); ok {
		t.Fatalf("stale P0 project reappeared after refresh: orchard-wt -> %q", slug)
	}
	if cp, ok := idx.Conversations["conv-race-1"]; !ok || cp.Space != "botanical" {
		t.Fatalf("refreshed conversation coordinate lost: %+v", idx.Conversations)
	}
}

func TestWirePlacesRefreshVsConfigHotReload(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")

	t.Run("off_to_on_schedules_refresh_and_aligns_next_read", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := newApp()
		a.pubDebounce = -1
		a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
		a.wireReader = testAppPerEntryWireReader(nil)
		a.wireReaderKey = "test-hot-reload-off-to-on"
		t.Cleanup(a.Close)

		cfg := curate.Defaults()
		cfg.WireApplicability = false
		a.c = &curate.Curator{
			St:   st,
			Cfg:  cfg,
			Loc:  time.UTC,
			Live: &curate.Live{},
			Lang: "zh-Hans",
		}
		a.c.OnPublish = a.onPublish

		var convCalls atomic.Int32
		a.wirePlaces.fetchConvs = func(context.Context) ([]convsrc.ConversationPlace, error) {
			convCalls.Add(1)
			return []convsrc.ConversationPlace{
				{ID: "conv-hot-1", Space: "", Project: "orchard-alpha"},
			}, nil
		}

		st.Lock()
		st.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}}
		st.S.Entries["e-hot-align"] = &entry.Entry{
			ID: "e-hot-align", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
			Text:  "Check orchard shed latches before storm",
			First: "2026-08-01", Last: "2026-08-10",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "hot-local-wt"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-conv-hot-1", Day: "2026-08-10", Workspace: "hot-local-wt"}},
		}
		a.openWirePlaces(st.Dir, st.S)
		versionWhileOff := a.wirePlaceIndexSnapshot().Version
		// Publishing updated projects while wire_applicability is off must skip
		// unnecessary index rebuilds; turning the switch on syncs them immediately.
		st.S.Exits = &entry.Exits{Projects: []entry.KBProject{
			{ID: "orchard-alpha", Name: "Orchard Alpha"},
			{ID: "bakery-north", Name: "Bakery North", Dirs: []string{"node-north:/work/bakery-hot"}},
		}}
		a.c.Publish()
		st.Unlock()
		a.DrainPublish()
		a.drainWirePlaces()

		if convCalls.Load() != 0 {
			t.Fatalf("switch off should issue 0 conv fetches, got %d", convCalls.Load())
		}
		if got := a.wirePlaceIndexSnapshot().Version; got != versionWhileOff {
			t.Fatalf("Publish while wire_applicability off rebuilt WirePlaceIndex: got %q, want %q", got, versionWhileOff)
		}

		if err := a.UpdateConfig(json.RawMessage(`{"wire_applicability":true}`)); err != nil {
			t.Fatalf("UpdateConfig(true): %v", err)
		}
		a.drainWirePlaces()

		if slug, ok := a.wirePlaceIndexSnapshot().LookupKBProject("bakery-hot"); !ok || slug != "bakery-north" {
			t.Fatalf("off->on UpdateConfig did not sync projects published while off: got (%q, %v)", slug, ok)
		}
		if convCalls.Load() != 1 {
			t.Fatalf("off->on UpdateConfig should schedule refresh once, got %d", convCalls.Load())
		}
		res, _, err := a.memoryPage(memsrc.Params{
			Contribution:  memorySourceID,
			Limit:         20,
			ResidentBytes: 8192,
			AsOfDay:       "2026-08-15",
		})
		if err != nil {
			t.Fatalf("memoryPage after on: %v", err)
		}
		var gotHot memsrc.Entry
		foundHot := false
		for _, ent := range res.Entries {
			if ent.ID == "e-hot-align" {
				gotHot = ent
				foundHot = true
				break
			}
		}
		if !foundHot || gotHot.Where == nil || len(gotHot.Where.Places) != 1 || gotHot.Where.Places[0].ID != "orchard-alpha" {
			t.Fatalf("after off->on expected e-hot-align project:orchard-alpha, got found=%v ent=%+v all=%+v", foundHot, gotHot, res.Entries)
		}
	})

	t.Run("on_to_off_mid_flight_cancels_refresh_and_skips_sidecar", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := newApp()
		a.pubDebounce = -1
		a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
		a.wireReader = testAppPerEntryWireReader(nil)
		a.wireReaderKey = "test-hot-reload-on-to-off"
		t.Cleanup(a.Close)

		cfg := curate.Defaults()
		cfg.WireApplicability = true
		a.c = &curate.Curator{
			St:   st,
			Cfg:  cfg,
			Loc:  time.UTC,
			Live: &curate.Live{},
			Lang: "zh-Hans",
		}
		a.c.OnPublish = a.onPublish

		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()
		var ctxCancelled atomic.Bool
		var enterOnce sync.Once
		a.wirePlaces.fetchConvs = func(ctx context.Context) ([]convsrc.ConversationPlace, error) {
			enterOnce.Do(func() { close(entered) })
			select {
			case <-ctx.Done():
				ctxCancelled.Store(true)
				return nil, ctx.Err()
			case <-release:
				return []convsrc.ConversationPlace{
					{ID: "conv-should-not-write", Space: "botanical"},
				}, nil
			}
		}

		st.Lock()
		st.S.Entries["e-hot-off"] = &entry.Entry{
			ID: "e-hot-off", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
			Text:  "Sort greenhouse stakes by length",
			First: "2026-08-01", Last: "2026-08-10",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		}
		a.openWirePlaces(st.Dir, st.S)
		a.wirePlaces.mu.Lock()
		a.wirePlaces.lastRefresh = time.Now().UTC()
		a.wirePlaces.mu.Unlock()
		a.c.Publish()
		st.Unlock()
		a.DrainPublish()

		a.scheduleWirePlacesRefresh("test-on-to-off", false)
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("refresh did not enter fetchConvs")
		}

		if err := a.UpdateConfig(json.RawMessage(`{"wire_applicability":false}`)); err != nil {
			t.Fatalf("UpdateConfig(false): %v", err)
		}

		doneCh := make(chan struct{})
		go func() {
			a.drainWirePlaces()
			close(doneCh)
		}()
		select {
		case <-doneCh:
		case <-time.After(500 * time.Millisecond):
			unblock()
			<-doneCh
		}

		if !ctxCancelled.Load() {
			t.Errorf("UpdateConfig(false) did not cancel in-flight wire places refresh")
		}
		if _, err := os.Stat(filepath.Join(dir, wirePlacesCacheFile)); !os.IsNotExist(err) {
			t.Errorf("wire-places-cache.json should not be written after UpdateConfig(false), stat err=%v", err)
		}
		res, _, err := a.memoryPage(memsrc.Params{
			Contribution:  memorySourceID,
			Limit:         20,
			ResidentBytes: 8192,
			AsOfDay:       "2026-08-15",
		})
		if err != nil {
			t.Fatalf("memoryPage after off: %v", err)
		}
		for _, ent := range res.Entries {
			if ent.Where != nil || ent.Who != nil || ent.When != nil {
				t.Fatalf("after UpdateConfig(false) expected wire blocks omitted, got %+v", ent)
			}
		}
	})
}

func TestWirePlacesRefreshVsCloseShutdown(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := newApp()
	a.pubDebounce = -1
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})

	cfg := curate.Defaults()
	cfg.WireApplicability = true
	a.c = &curate.Curator{
		St:   st,
		Cfg:  cfg,
		Loc:  time.UTC,
		Live: &curate.Live{},
		Lang: "zh-Hans",
	}

	entered := make(chan struct{})
	var ctxCancelled atomic.Bool
	var convCalls atomic.Int32
	a.wirePlaces.fetchConvs = func(ctx context.Context) ([]convsrc.ConversationPlace, error) {
		if convCalls.Add(1) == 1 {
			close(entered)
		}
		<-ctx.Done()
		ctxCancelled.Store(true)
		return nil, ctx.Err()
	}

	st.Lock()
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{
		{ID: "orchard-alpha", Name: "Orchard Alpha", Dirs: []string{"node-north:/work/orchard-wt"}},
	}}
	a.openWirePlaces(st.Dir, st.S)
	st.Unlock()
	initialVersion := a.wirePlaceIndexSnapshot().Version

	a.scheduleWirePlacesRefresh("test-close", false)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		a.Close()
		t.Fatal("refresh did not enter fetchConvs")
	}

	closed := make(chan struct{})
	go func() {
		a.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close() timed out waiting for in-flight wire places refresh")
	}

	if !ctxCancelled.Load() {
		t.Fatal("Close() did not cancel in-flight wire places refresh context")
	}
	if _, err := os.Stat(filepath.Join(dir, wirePlacesCacheFile)); !os.IsNotExist(err) {
		t.Fatalf("wire-places-cache.json must not be written after Close(), stat err=%v", err)
	}
	if got := a.wirePlaceIndexSnapshot().Version; got != initialVersion {
		t.Fatalf("WirePlaceIndex changed during Close(): got %q, want %q", got, initialVersion)
	}

	// Scheduling after Close() must be a no-op with zero additional fetches.
	a.scheduleWirePlacesRefresh("after-close", true)
	a.waitWirePlaces()
	if got := convCalls.Load(); got != 1 {
		t.Fatalf("post-Close schedule triggered fetchConvs: calls=%d, want 1", got)
	}
}

func TestWirePlacesZeroHubCallsWhenInactive(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")

	for _, tc := range []struct {
		name    string
		enabled bool
		caps    []string
	}{
		{
			name:    "switch_off_hub_capable",
			enabled: false,
			caps:    []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded},
		},
		{
			name:    "switch_on_hub_unsupported",
			enabled: true,
			caps:    nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			a := newApp()
			a.pubDebounce = -1
			a.setHubCapabilities(tc.caps)
			t.Cleanup(a.Close)

			cfg := curate.Defaults()
			cfg.WireApplicability = tc.enabled
			a.c = &curate.Curator{
				St:   st,
				Cfg:  cfg,
				Loc:  time.UTC,
				Live: &curate.Live{},
				Lang: "zh-Hans",
			}
			a.c.OnPublish = a.onPublish

			var convCalls, kbCalls atomic.Int32
			sessGate := &gatedWireSessionFetcher{}
			a.wirePlaces.fetchConvs = func(context.Context) ([]convsrc.ConversationPlace, error) {
				convCalls.Add(1)
				return nil, nil
			}
			a.wirePlaces.fetchProjects = func(context.Context) ([]entry.KBProject, error) {
				kbCalls.Add(1)
				return nil, nil
			}
			a.wirePlaces.sessionFetcher = sessGate

			st.Lock()
			st.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}}
			st.S.Entries["e-inactive-agent"] = &entry.Entry{
				ID: "e-inactive-agent", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
				Text:  "Sweep orchard barn floor after harvest",
				First: "2026-08-01", Last: "2026-08-10",
				Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/node-north/sess-inactive", Day: "2026-08-10"}},
			}
			a.openWirePlaces(st.Dir, st.S)
			a.c.Publish()
			st.Unlock()
			a.DrainPublish()

			a.scheduleWirePlacesRefresh("startup", false)
			payload, _ := json.Marshal(wire.KBChangedEvent{Kind: "projects", ID: "orchard-alpha", What: "dirs"})
			if _, err := a.event(context.Background(), "kb.changed", payload); err != nil {
				t.Fatalf("kb.changed: %v", err)
			}
			a.drainWirePlaces()

			if convCalls.Load() != 0 || kbCalls.Load() != 0 || sessGate.calls.Load() != 0 {
				t.Fatalf("inactive wire_applicability must make 0 hub coordinate calls, got convs=%d kb=%d sessions=%d",
					convCalls.Load(), kbCalls.Load(), sessGate.calls.Load())
			}
		})
	}
}

func TestWirePlacesCancelWaitsForInFlightSaveBarrier(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")

	runBarrierCase := func(t *testing.T, triggerCancel func(a *app) error) {
		t.Helper()
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := newApp()
		a.pubDebounce = -1
		a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
		t.Cleanup(a.Close)

		cfg := curate.Defaults()
		cfg.WireApplicability = true
		a.c = &curate.Curator{
			St:   st,
			Cfg:  cfg,
			Loc:  time.UTC,
			Live: &curate.Live{},
			Lang: "zh-Hans",
		}
		a.c.OnPublish = a.onPublish

		a.wirePlaces.fetchConvs = func(context.Context) ([]convsrc.ConversationPlace, error) {
			return []convsrc.ConversationPlace{
				{ID: "conv-save-barrier-1", Space: "botanical"},
			}, nil
		}

		saveEntered := make(chan struct{})
		saveRelease := make(chan struct{})
		var enterOnce, releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(saveRelease) }) }
		t.Cleanup(unblock)

		var cancelReturned atomic.Bool
		var saveFinished atomic.Bool
		var wroteAfterCancel atomic.Bool
		a.wirePlaces.saveSidecar = func(d string, sc *wirePlacesSidecar) error {
			enterOnce.Do(func() { close(saveEntered) })
			<-saveRelease
			if cancelReturned.Load() {
				wroteAfterCancel.Store(true)
			}
			err := saveWirePlacesSidecar(d, sc)
			if cancelReturned.Load() {
				wroteAfterCancel.Store(true)
			}
			saveFinished.Store(true)
			return err
		}

		st.Lock()
		a.openWirePlaces(st.Dir, st.S)
		a.wirePlaces.mu.Lock()
		a.wirePlaces.lastRefresh = time.Now().UTC()
		a.wirePlaces.mu.Unlock()
		a.c.Publish()
		st.Unlock()
		a.DrainPublish()

		a.scheduleWirePlacesRefresh("test-save-barrier", false)
		select {
		case <-saveEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("refresh did not reach saveSidecar")
		}

		a.wirePlaces.mu.Lock()
		prevCancelGen := a.wirePlaces.cancelGen
		a.wirePlaces.mu.Unlock()

		cancelDone := make(chan error, 1)
		go func() {
			err := triggerCancel(a)
			cancelReturned.Store(true)
			cancelDone <- err
		}()

		// Wait structurally until cancel/close has advanced cancelGen under mu.
		deadline := time.Now().Add(2 * time.Second)
		for {
			a.wirePlaces.mu.Lock()
			gen := a.wirePlaces.cancelGen
			a.wirePlaces.mu.Unlock()
			if gen > prevCancelGen {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("cancel did not advance cancelGen")
			}
			runtime.Gosched()
		}

		// Yield without sleeping: while saveSidecar is paused inside the save
		// section, cancel/close must remain blocked at the saveMu barrier.
		cancelReturnedEarly := false
		for i := 0; i < 5000; i++ {
			select {
			case err := <-cancelDone:
				if err != nil {
					t.Fatalf("triggerCancel error: %v", err)
				}
				cancelReturnedEarly = true
			default:
				runtime.Gosched()
			}
			if cancelReturnedEarly {
				break
			}
		}
		if cancelReturnedEarly {
			unblock()
			a.waitWirePlaces()
			t.Fatal("cancel returned while saveSidecar was still in flight; post-cancel disk write still possible")
		}

		unblock()
		select {
		case err := <-cancelDone:
			if err != nil {
				t.Fatalf("triggerCancel error: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("cancel did not return after saveSidecar was released")
		}
		if !saveFinished.Load() {
			t.Fatal("cancel returned before in-flight saveSidecar completed")
		}
		if wroteAfterCancel.Load() {
			t.Fatal("saveSidecar executed after cancel returned")
		}

		// After cancel returns, removing the sidecar and letting the worker exit
		// must never observe another disk write or published conversation entry.
		sidecarPath := filepath.Join(dir, wirePlacesCacheFile)
		if err := os.Remove(sidecarPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("remove sidecar after cancel: %v", err)
		}
		a.waitWirePlaces()
		if _, err := os.Stat(sidecarPath); !os.IsNotExist(err) {
			t.Fatalf("wire-places-cache.json reappeared after cancel returned, stat err=%v", err)
		}
		if _, exists := a.wirePlaceIndexSnapshot().Conversations["conv-save-barrier-1"]; exists {
			t.Fatal("canceled refresh published conversation entry after cancel")
		}
	}

	t.Run("update_config_off_waits_for_in_flight_save", func(t *testing.T) {
		runBarrierCase(t, func(a *app) error {
			return a.UpdateConfig(json.RawMessage(`{"wire_applicability":false}`))
		})
	})

	t.Run("cancel_refresh_waits_for_in_flight_save", func(t *testing.T) {
		runBarrierCase(t, func(a *app) error {
			a.cancelWirePlacesRefresh()
			return nil
		})
	})

	t.Run("close_waits_for_in_flight_save", func(t *testing.T) {
		runBarrierCase(t, func(a *app) error {
			a.closeWirePlaces()
			return nil
		})
	})
}

// TestAppCloseBoundedByShutdownBudgetWhenSidecarWriteHangs verifies that when
// a sidecar write blocks longer than the app's shutdown budget:
//   - a.Close() returns within the configured shutdownWait budget;
//   - the pre-existing valid wire-places-cache.json remains intact (atomic temp-file + rename);
//   - store close is skipped on timeout per the bounded shutdown contract.
func TestAppCloseBoundedByShutdownBudgetWhenSidecarWriteHangs(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")
	dir := t.TempDir()
	prior := &wirePlacesSidecar{
		Version:   wirePlacesCacheVersion,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Conversations: map[string]memsrc.WireConversationPlace{
			"conv-prior": {Space: "botanical"},
		},
	}
	if err := saveWirePlacesSidecar(dir, prior); err != nil {
		t.Fatalf("seed prior sidecar: %v", err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	saveEntered := make(chan struct{})
	saveRelease := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(saveRelease) }) }
	t.Cleanup(func() {
		unblock()
		_ = st.Close()
	})

	a := newApp()
	a.dataDir = dir
	a.shutdownWait = 120 * time.Millisecond
	a.shutdownRunWait = 60 * time.Millisecond
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability})
	cfg := curate.Defaults()
	cfg.WireApplicability = true
	a.c = &curate.Curator{
		St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "zh-Hans",
	}
	a.wirePlaces.fetchConvs = func(context.Context) ([]convsrc.ConversationPlace, error) {
		return []convsrc.ConversationPlace{{ID: "conv-hang", Space: "botanical"}}, nil
	}
	a.wirePlaces.saveSidecar = func(d string, sc *wirePlacesSidecar) error {
		close(saveEntered)
		<-saveRelease
		return saveWirePlacesSidecar(d, sc)
	}

	st.Lock()
	a.openWirePlaces(st.Dir, st.S)
	a.wirePlaces.mu.Lock()
	a.wirePlaces.lastRefresh = time.Now().UTC()
	a.wirePlaces.mu.Unlock()
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()

	a.scheduleWirePlacesRefresh("test-hang", false)
	select {
	case <-saveEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not reach saveSidecar")
	}

	start := time.Now()
	a.Close()
	elapsed := time.Since(start)
	if elapsed > 700*time.Millisecond {
		t.Fatalf("Close() took %s, want return within bounded shutdownWait (%s)", elapsed, a.shutdownWait)
	}

	// Prior valid sidecar must remain completely readable (no partial write).
	got, err := loadWirePlacesSidecar(dir)
	if err != nil {
		t.Fatalf("prior sidecar corrupted after timed-out Close: %v", err)
	}
	if got.Conversations["conv-prior"].Space != "botanical" {
		t.Fatalf("prior sidecar content changed unexpectedly: %+v", got)
	}

	// Unblock hung writer so the worker goroutine exits cleanly before TempDir cleanup.
	unblock()
	a.waitWirePlaces()
}

// TestWirePlacesHubSessionPlacesCapabilityGateBatchingAndFallback tests the
// real ext.Hub -> assistant.session_places wiring through exttest.Start with
// full SDK wire-schema validation across four paths:
//  1. Capability advertised: collects both chats/persona- (entries + corrections)
//     and agents/ bare IDs, batches at <= 200, remaps logical_id (coarsened with
//     logical_root reason), counts unresolved external coding-agent sessions,
//     and makes zero RPCs on memory.entries reads.
//  2. Capability absent: zero assistant.session_places RPCs; fallback preserves
//     full conversation IDs and conservatively rejects 8-hex truncated IDs.
//  3. Hub returns unknown_method: silent fallback, existing cached sessions kept.
//  4. Hub returns transient error: fails refresh without wiping existing cache.
func TestWirePlacesHubSessionPlacesCapabilityGateBatchingAndFallback(t *testing.T) {
	t.Setenv(curate.WireApplicabilityEnv, "")

	startFakeHub := func(t *testing.T, answers map[string]func(json.RawMessage) (any, error)) *ext.Hub {
		t.Helper()
		var mu sync.Mutex
		var hub *ext.Hub
		prog := ext.Program{
			ID:       "enkeep-memory",
			Version:  "0.7.33",
			Manifest: manifest,
			Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
				mu.Lock()
				hub = h
				mu.Unlock()
				return nil, nil
			},
		}
		h := exttest.Start(t, manifest, exttest.Serve(t, prog))
		for m, fn := range answers {
			h.Answer(m, fn)
		}
		mu.Lock()
		defer mu.Unlock()
		return hub
	}

	t.Run("capability_on_batches_200_remaps_logical_root_and_zero_hotpath_rpcs", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var batchSizes []int
		var seenIDs []string
		var rpcCalls atomic.Int32

		hub := startFakeHub(t, map[string]func(json.RawMessage) (any, error){
			"assistant.conversations": func(json.RawMessage) (any, error) {
				return wire.AssistantConversationsResult{Items: []wire.AssistantConversation{}}, nil
			},
			"assistant.session_places": func(raw json.RawMessage) (any, error) {
				rpcCalls.Add(1)
				var p wire.AssistantSessionPlacesParams
				if err := json.Unmarshal(raw, &p); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				batchSizes = append(batchSizes, len(p.Ids))
				seenIDs = append(seenIDs, p.Ids...)
				mu.Unlock()
				items := make([]wire.AssistantSessionPlace, 0, len(p.Ids))
				for _, id := range p.Ids {
					switch id {
					case "seg-from-entry", "seg-from-corr":
						items = append(items, wire.AssistantSessionPlace{
							ID:        wire.AssistantSessionPlaceID(id),
							LogicalID: wire.AssistantSessionPlaceID("conv-root-" + id),
							Found:     true,
							Space:     "botanical",
						})
					case "task-agent-known":
						items = append(items, wire.AssistantSessionPlace{
							ID:        wire.AssistantSessionPlaceID(id),
							LogicalID: wire.AssistantSessionPlaceID("conv-task-root"),
							Found:     true,
							Project:   "orchard-alpha",
						})
					default:
						items = append(items, wire.AssistantSessionPlace{
							ID:        wire.AssistantSessionPlaceID(id),
							LogicalID: wire.AssistantSessionPlaceID(id),
							Found:     false,
						})
					}
				}
				return wire.AssistantSessionPlacesResult{Items: items}, nil
			},
		})

		// Seed 202 entries plus 1 correction target (205 distinct bare IDs total across both prefixes).
		st.Lock()
		st.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}}
		st.S.Entries["e-seg"] = &entry.Entry{
			ID: "e-seg", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
			Text: "Label cedar cuttings before misting", First: "2026-08-01", Last: "2026-08-10",
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "chats/persona-seg-from-entry", Day: "2026-08-10"},
				{Source: entry.SrcAgent, Ref: "agents/node-north/task-agent-known", Day: "2026-08-10"},
				{Source: entry.SrcAgent, Ref: "agents/node-north/coding-agent-ext", Day: "2026-08-10"},
			},
		}
		for i := 0; i < 201; i++ {
			id := fmt.Sprintf("e-bulk-%03d", i)
			st.S.Entries[id] = &entry.Entry{
				ID: id, Facet: entry.Workflow, Status: entry.Stable, Count: 1,
				Text: fmt.Sprintf("Bulk rule %d", i), First: "2026-08-01", Last: "2026-08-10",
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/persona-bulk-%03d", i), Day: "2026-08-10"}},
			}
		}
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()

		// Add an applicability correction whose Task target is only in the correction log.
		corrEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-08-12T10:00:00Z", Type: settle.ApplicabilityNotHere,
			Group: "e-seg", Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Task: "chats/persona-seg-from-corr"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/persona-seg-from-corr", Day: "2026-08-12", N: 1},
		})
		if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{corrEv}); err != nil {
			t.Fatal(err)
		}

		a := newApp()
		a.dataDir = dir
		a.hub = hub
		a.setHubCapabilities([]string{
			wire.HubCapabilityMemoryApplicability,
			wire.HubCapabilityMemoryApplicabilityReincluded,
			wire.HubCapabilityAssistantSessionPlaces,
		})
		byID := map[string][]settle.ClaimsCorrection{
			"e-seg": {{
				Event: settle.ApplicabilityCorrection{
					ID: "c-seg-corr", At: "2026-08-12", Type: settle.ApplicabilityNotHere,
					Dimension: settle.CorrectionDimensionPlace, DirectUser: true,
					Place: &settle.Place{System: settle.SystemPersona, Task: "chats/persona-seg-from-corr"},
				},
			}},
		}
		a.wireReader = testAppPerEntryWireReader(byID)
		a.wireReaderKey = "hub-session-places-cap-on"
		t.Cleanup(a.Close)

		cfg := curate.Defaults()
		cfg.WireApplicability = true
		a.c = &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "zh-Hans"}
		st.Lock()
		a.openWirePlaces(st.Dir, st.S)
		a.c.Publish()
		st.Unlock()
		a.scheduleWirePlacesRefresh("test-cap-on", false)
		a.drainWirePlaces()

		mu.Lock()
		gotBatches := slices.Clone(batchSizes)
		gotIDs := slices.Clone(seenIDs)
		mu.Unlock()
		if !slices.Equal(gotBatches, []int{200, 5}) {
			t.Fatalf("batchSizes = %v, want [200 5]", gotBatches)
		}
		for _, wantID := range []string{"seg-from-entry", "seg-from-corr", "task-agent-known", "coding-agent-ext"} {
			if !slices.Contains(gotIDs, wantID) {
				t.Fatalf("assistant.session_places missing %q", wantID)
			}
		}

		// Hot-path memory.entries read must issue ZERO RPCs and emit logical_id.
		beforeReads := rpcCalls.Load()
		res, counts, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 250, AsOfDay: "2026-08-15"})
		if err != nil {
			t.Fatalf("memoryPage: %v", err)
		}
		if rpcCalls.Load() != beforeReads {
			t.Fatalf("memoryPage issued %d RPCs, want 0", rpcCalls.Load()-beforeReads)
		}
		var ent memsrc.Entry
		ok := false
		for _, cand := range res.Entries {
			if cand.ID == "e-seg" {
				ent = cand
				ok = true
				break
			}
		}
		if !ok || ent.Where == nil || len(ent.Where.Excluded) != 1 || ent.Where.Excluded[0].ID != "conv-root-seg-from-corr" {
			t.Fatalf("e-seg = (%+v, ok=%v), want excluded=[conv-root-seg-from-corr]", ent, ok)
		}
		if counts.WireAudit == nil || counts.WireAudit.AlignedCoarsenedReasons[memsrc.WireCoarsenLogicalRoot] != 1 {
			t.Fatalf("WireAudit = %+v, want logical_root=1", counts.WireAudit)
		}
	})

	t.Run("capability_absent_issues_zero_session_places_rpcs", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		var sessionCalls atomic.Int32
		hub := startFakeHub(t, map[string]func(json.RawMessage) (any, error){
			"assistant.conversations": func(json.RawMessage) (any, error) {
				return wire.AssistantConversationsResult{Items: []wire.AssistantConversation{}}, nil
			},
			"assistant.session_places": func(json.RawMessage) (any, error) {
				sessionCalls.Add(1)
				return wire.AssistantSessionPlacesResult{}, nil
			},
		})
		st.Lock()
		st.S.Entries["e-cap-off"] = &entry.Entry{
			ID: "e-cap-off", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
			Text: "Inspect shed gutters", First: "2026-08-01", Last: "2026-08-10",
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-conv-legacy-1", Day: "2026-08-10"}},
		}
		st.Unlock()

		a := newApp()
		a.dataDir = dir
		a.hub = hub
		a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability}) // NO assistant_session_places
		t.Cleanup(a.Close)

		cfg := curate.Defaults()
		cfg.WireApplicability = true
		a.c = &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "zh-Hans"}
		st.Lock()
		a.openWirePlaces(st.Dir, st.S)
		a.c.Publish()
		st.Unlock()
		a.scheduleWirePlacesRefresh("test-no-cap", false)
		a.drainWirePlaces()

		if sessionCalls.Load() != 0 {
			t.Fatalf("sessionCalls = %d without assistant_session_places capability, want 0", sessionCalls.Load())
		}
	})

	t.Run("unknown_method_and_transient_error_preserve_existing_cache", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{name: "unknown_method_silent_fallback", err: &ext.Error{Code: wire.ErrorCodeUnknownMethod, Message: "unknown method"}},
			{name: "transient_error_keeps_cache", err: &ext.Error{Code: "internal_error", Message: "logical index unavailable"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				seed := &wirePlacesSidecar{
					Version:   wirePlacesCacheVersion,
					UpdatedAt: time.Now().UTC().Format(time.RFC3339),
					Sessions: map[string]memsrc.WireSessionPlace{
						"seg-cached": {Found: true, LogicalID: "conv-cached-root", Space: "botanical"},
					},
				}
				if err := saveWirePlacesSidecar(dir, seed); err != nil {
					t.Fatal(err)
				}
				st, err := store.Open(dir)
				if err != nil {
					t.Fatal(err)
				}
				hub := startFakeHub(t, map[string]func(json.RawMessage) (any, error){
					"assistant.conversations": func(json.RawMessage) (any, error) {
						return wire.AssistantConversationsResult{Items: []wire.AssistantConversation{}}, nil
					},
					"assistant.session_places": func(json.RawMessage) (any, error) {
						return nil, tc.err
					},
				})
				st.Lock()
				st.S.Entries["e-keep"] = &entry.Entry{
					ID: "e-keep", Facet: entry.Workflow, Status: entry.Stable, Count: 1,
					Text: "Check garden gate", First: "2026-08-01", Last: "2026-08-10",
					Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-seg-cached", Day: "2026-08-10"}},
				}
				st.Unlock()

				a := newApp()
				a.dataDir = dir
				a.hub = hub
				a.setHubCapabilities([]string{
					wire.HubCapabilityMemoryApplicability,
					wire.HubCapabilityAssistantSessionPlaces,
				})
				t.Cleanup(a.Close)

				cfg := curate.Defaults()
				cfg.WireApplicability = true
				a.c = &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "zh-Hans"}
				st.Lock()
				a.openWirePlaces(st.Dir, st.S)
				a.c.Publish()
				st.Unlock()
				a.scheduleWirePlacesRefresh("test-err-keep", false)
				a.drainWirePlaces()

				idx := a.wirePlaceIndexSnapshot()
				if idx == nil || idx.Sessions["seg-cached"].LogicalID != "conv-cached-root" {
					t.Fatalf("existing cached session lost on %s: idx=%+v", tc.name, idx)
				}
				onDisk, err := loadWirePlacesSidecar(dir)
				if err != nil || onDisk.Sessions["seg-cached"].LogicalID != "conv-cached-root" {
					t.Fatalf("on-disk cached session lost on %s: err=%v sc=%+v", tc.name, err, onDisk)
				}
			})
		}
	})
}
