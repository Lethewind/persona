package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type v07PR4AppMockModel struct {
	mu      sync.Mutex
	handler func(req model.Request) (model.Response, error)
}

func (m *v07PR4AppMockModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.mu.Lock()
	h := m.handler
	m.mu.Unlock()
	if h != nil {
		return h(r)
	}
	return model.Response{Text: `{"observations":[]}`}, nil
}

func makeV07PR4AppFixture(t *testing.T, id, name, day string, lines ...string) *kbsrc.Fixture {
	t.Helper()
	dir := t.TempDir()
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "owner.json"), `{"name":"Psi Synthex","aliases":["Psi"]}`)
	meta, _ := json.Marshal(map[string]any{
		"source": "persona",
		"kind":   "assistant",
		"name":   name,
		"id":     id,
		"people": []string{"Psi Synthex", "Assistant"},
	})
	write(filepath.Join(dir, "chats", id, "meta.json"), string(meta))
	var sb strings.Builder
	sb.WriteString("# " + day + "\n\n")
	for _, l := range lines {
		sb.WriteString(l + "\n")
	}
	write(filepath.Join(dir, "chats", id, "messages", day+".md"), sb.String())
	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatalf("LoadFixture: %v", err)
	}
	return fx
}

// TestV07App_MarkWrongDuringDailySuppressesAllLocalExitsUnder1sAndZeroResurrection verifies end-to-end:
// while Daily holds runMu + St.Lock(), calling enkeep_mark_wrong suppresses the entry and its linked
// ledger/portrait lineage across memory.entries, exitTraces (CompileResident), Curator.Read, and recall
// in < 1s; and once Daily completes (even after attempting to re-observe the same text), 0 resurrection occurs.
func TestV07App_MarkWrongDuringDailySuppressesAllLocalExitsUnder1sAndZeroResurrection(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	day := "2026-12-02"
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ruleText := "Always store seed potatoes in paper sacks in the shed"
	entryID := curate.EntryID(entry.Interaction, entry.Action, ruleText, "")

	st.S.ActiveDays = []string{"2026-12-01", day}
	st.S.Entries[entryID] = &entry.Entry{
		ID:        entryID,
		Facet:     entry.Interaction,
		Grain:     entry.Action,
		Type:      "rule",
		Text:      ruleText,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		LedgerRef: "lr-app-wrong",
		Count:     2,
		First:     "2026-12-01",
		Last:      "2026-12-01",
	}
	if err := st.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}

	dailyEntered := make(chan struct{})
	releaseDaily := make(chan struct{})
	var once sync.Once

	src := makeV07PR4AppFixture(t, "persona-app", "Synthetic Assistant", day,
		"- 08:00 "+norm.Me+": Please store seed potatoes in paper sacks in the shed",
	)
	mock := &v07PR4AppMockModel{
		handler: func(r model.Request) (model.Response, error) {
			if r.Step == "daily" {
				once.Do(func() { close(dailyEntered) })
				<-releaseDaily
				out := map[string]any{
					"observations": []map[string]any{{
						"facet":      "interaction",
						"type":       "rule",
						"text":       ruleText,
						"situation":  "When storing seed potatoes",
						"choice":     ruleText,
						"domain":     "work",
						"confidence": "high",
						"impact":     map[string]any{"moment": "every_turn", "action": "keep each batch of seed potatoes in a dry paper sack"},
						"evidence":   []map[string]any{{"n": 3, "quote": "Please store seed potatoes in paper sacks in the shed"}},
					}},
				}
				b, _ := json.Marshal(out)
				return model.Response{Text: string(b)}, nil
			}
			return model.Response{Text: `{"decisions":[]}`}, nil
		},
	}

	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.AdmitAllBelowTokens = 100000
	cfg.BackfillDays = 0
	a := newApp()
	a.pubDebounce = -1
	t.Cleanup(func() { a.Close() })
	a.c = &curate.Curator{
		Src:   src,
		Model: mock,
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  &curate.Live{},
	}
	a.openLedger(dir)
	a.openPortrait(dir)
	a.ensureLiveDeltaHooks()

	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		// This exercises ordinary lineage suppression. Confirmed-hard isolation from a single
		// mark-wrong event is covered by the dedicated hard-rule tombstone isolation tests.
		ls.Rules["lr-app-wrong"] = &ledger.LedgerRule{
			ID:             "lr-app-wrong",
			Kind:           ledger.KindRule,
			Scope:          "global",
			Text:           ruleText,
			Status:         ledger.StatusActive,
			EvidenceIDs:    []string{entryID},
			FirstSeen:      "2026-12-01",
			LastEvidenceAt: "2026-12-01",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("seed ledger: %v", err)
	}
	pt := portrait.New("en")
	pt.DataThrough = "2026-12-01"
	if sec, ok := pt.Section(entry.PortraitDimGuardrails); ok {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID:          "pt-app-wrong",
			Dimension:   entry.PortraitDimGuardrails,
			Text:        ruleText,
			Status:      entry.PortraitStatusConfirmed,
			LedgerRef:   "lr-app-wrong",
			EvidenceIDs: []string{"lr-app-wrong", entryID},
		})
	}
	if err := portrait.Save(dir, pt); err != nil {
		t.Fatalf("save portrait: %v", err)
	}
	a.setPortrait(pt)

	st.Lock()
	a.c.Publish()
	st.Unlock()

	// Confirm the rule is initially present in memory.entries before mark_wrong.
	pageBefore, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage before: %v", err)
	}
	seenBefore := false
	for _, item := range pageBefore.Entries {
		if strings.Contains(item.Text, ruleText) || item.ID == entryID || item.ID == "lr-app-wrong" {
			seenBefore = true
		}
	}
	if !seenBefore {
		t.Fatalf("expected rule to be present in memory.entries before mark_wrong")
	}

	// Start Daily holding runMu + St.Lock().
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseDaily) }) }
	a.mu.Lock()
	a.running = "daily " + day
	a.mu.Unlock()
	dailyDone := make(chan error, 1)
	go func() {
		_, rerr := a.c.RunDaily(context.Background(), day, false)
		a.mu.Lock()
		a.running = ""
		a.mu.Unlock()
		dailyDone <- rerr
	}()
	dailyJoined := false
	t.Cleanup(func() {
		release()
		if !dailyJoined {
			<-dailyDone
		}
	})
	select {
	case <-dailyEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("Daily did not reach model call")
	}

	// Call enkeep_mark_wrong while Daily holds runMu!
	t0 := time.Now()
	rawArgs, _ := json.Marshal(map[string]any{
		"ids":    []string{"memory-extension:" + entryID},
		"reason": "synthetic prompt artifact",
	})
	resp, err := a.markWrongTool(context.Background(), rawArgs)
	if err != nil || !strings.Contains(resp, "Queued") {
		t.Fatalf("markWrongTool while busy: resp=%q err=%v", resp, err)
	}

	// Verify immediate (< 1s) suppression on memory.entries, exitTraces, Curator.Read, and recall!
	pageDuring, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage during: %v", err)
	}
	for _, item := range pageDuring.Entries {
		if item.ID == entryID || item.ID == "lr-app-wrong" || item.ID == "pt-app-wrong" || strings.Contains(item.Text, ruleText) {
			t.Fatalf("memory.entries did not suppress marked-wrong item during Daily: %+v", item)
		}
	}
	candsDuring, _ := a.exitTraces(a.c.Live.Snapshot().State)
	for _, c := range candsDuring {
		if c.ID == entryID || c.ID == "lr-app-wrong" || strings.Contains(c.Text, ruleText) {
			t.Fatalf("exitTraces did not suppress marked-wrong item during Daily: %+v", c)
		}
	}
	readSt, _, doneRead := a.c.Read()
	resDuring := recall.Search(readSt, recall.Query{Text: "seed potatoes", Today: day, Limit: 10})
	doneRead()
	for _, h := range resDuring.Hits {
		if h.ID == entryID {
			t.Fatalf("recall.Search still returned marked-wrong entry during Daily: %+v", h)
		}
	}
	if elapsed := time.Since(t0); elapsed >= time.Second {
		t.Fatalf("local exit suppression took %v, want < 1s", elapsed)
	}

	// Release Daily and verify 0 resurrection across L0, ledger, portrait, and memory.entries!
	release()
	dailyJoined = true
	if rerr := <-dailyDone; rerr != nil {
		t.Fatalf("RunDaily: %v", rerr)
	}

	st.Lock()
	eFinal := st.S.Entries[entryID]
	st.Unlock()
	if eFinal == nil || eFinal.Live() {
		t.Fatalf("L0 entry resurrected after Daily finished: %+v", eFinal)
	}
	// The commit writes the pass's ledger (with the drained mark) before it publishes; the publish refresh reads it
	// again (this app is not wired through init, so the test reads it the way that refresh does).
	if disk, err := ledger.LoadState(dir); err != nil || disk.Rules["lr-app-wrong"] == nil ||
		disk.Rules["lr-app-wrong"].Status != ledger.StatusRetired {
		t.Fatalf("ledger-state.json rule was not retired after Daily LiveDelta drain (err %v)", err)
	}
	a.reloadLedger()
	if a.ledgerSnapshot().Rules["lr-app-wrong"].Status != ledger.StatusRetired {
		t.Fatalf("ledger rule was not retired after Daily LiveDelta drain: %+v", a.ledgerSnapshot().Rules["lr-app-wrong"])
	}
	if ptLoaded := a.portraitLoadedSnapshot(); ptLoaded != nil {
		if cl, ok := ptLoaded.FindClaim("pt-app-wrong"); ok && cl.Status != entry.PortraitStatusRejected {
			t.Fatalf("portrait claim was not rejected after Daily LiveDelta drain: %+v", cl)
		}
	}
	pageAfter, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage after: %v", err)
	}
	for _, item := range pageAfter.Entries {
		if item.ID == entryID || item.ID == "lr-app-wrong" || strings.Contains(item.Text, ruleText) {
			t.Fatalf("marked-wrong item resurrected in memory.entries after Daily: %+v", item)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, store.LiveDeltaFile)); err == nil && len(raw) != 0 {
		t.Fatalf("live-delta.jsonl not truncated after Daily: %d bytes", len(raw))
	}
}

// TestV07App_ConcurrentFastPathDuringDailyImmediatelyVisibleInMemoryPage verifies that app.fast(ctx)
// runs concurrently even while a.running == "daily ..." and Daily holds runMu + St.Lock(), surfacing the
// new direct self-correction in memory.entries Band 0 immediately, then draining cleanly with 0 duplicate counts.
func TestV07App_ConcurrentFastPathDuringDailyImmediatelyVisibleInMemoryPage(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	day := "2026-12-02"
	now := time.Date(2026, 12, 2, 15, 30, 0, 0, time.UTC)
	corrText := "Always verify checksums before finalizing deployments"
	wantID := curate.EntryID(entry.Interaction, entry.Action, corrText, "")

	src := makeV07PR4AppFixture(t, "persona-fast-app", "Fast Synthetic Chat", day,
		"- 15:00 "+norm.Me+": Skipped again? Always verify checksums before finalizing deployments.",
	)

	var mu sync.Mutex
	dailyEntered := make(chan struct{})
	releaseDaily := make(chan struct{})
	blockedFirst := false
	mock := &v07PR4AppMockModel{
		handler: func(r model.Request) (model.Response, error) {
			if r.Step == "daily" {
				mu.Lock()
				blockMe := !blockedFirst
				if blockMe {
					blockedFirst = true
					close(dailyEntered)
				}
				mu.Unlock()
				if blockMe {
					<-releaseDaily
				}
				out := map[string]any{
					"observations": []map[string]any{{
						"facet":      "interaction",
						"type":       "correction",
						"text":       corrText,
						"situation":  "Before finalizing deployments",
						"choice":     corrText,
						"domain":     "work",
						"durable":    true,
						"authority":  "direct_self_correction",
						"confidence": "high",
						"impact":     map[string]any{"moment": "every_turn", "action": "compare artifact sha256 digests prior to completing rollout steps"},
						"evidence":   []map[string]any{{"n": 3, "quote": "always verify checksums before finalizing deployments"}},
					}},
				}
				b, _ := json.Marshal(out)
				return model.Response{Text: string(b)}, nil
			}
			return model.Response{Text: `{"decisions":[]}`}, nil
		},
	}

	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.AdmitAllBelowTokens = 100000
	cfg.BackfillDays = 0
	a := newApp()
	a.pubDebounce = -1
	t.Cleanup(func() { a.Close() })
	a.c = &curate.Curator{
		Src:   src,
		Model: mock,
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  &curate.Live{},
	}
	a.ensureLiveDeltaHooks()

	st.Lock()
	a.c.Publish()
	st.Unlock()

	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseDaily) }) }
	a.mu.Lock()
	a.running = "daily " + day
	a.mu.Unlock()
	dailyDone := make(chan error, 1)
	go func() {
		_, rerr := a.c.RunDaily(context.Background(), day, false)
		a.mu.Lock()
		a.running = ""
		a.mu.Unlock()
		dailyDone <- rerr
	}()
	dailyJoined := false
	t.Cleanup(func() {
		release()
		if !dailyJoined {
			<-dailyDone
		}
	})
	select {
	case <-dailyEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("Daily did not reach model call")
	}

	// Run app.fast(ctx) concurrently while a.running == "daily ..." and Daily holds runMu!
	t0 := time.Now()
	a.fast(context.Background())
	if elapsed := time.Since(t0); elapsed >= time.Second {
		t.Fatalf("app.fast blocked for %v while Daily ran", elapsed)
	}

	// Immediately visible in memory.entries as Standing (Band 0 [热]) BEFORE Daily finishes!
	pageDuring, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage during: %v", err)
	}
	foundStanding := false
	for _, item := range pageDuring.Entries {
		if item.ID == wantID && item.Standing {
			foundStanding = true
		}
	}
	if !foundStanding {
		t.Fatalf("Fast correction not immediately visible as Standing in memory.entries: %+v", pageDuring.Entries)
	}

	release()
	dailyJoined = true
	if rerr := <-dailyDone; rerr != nil {
		t.Fatalf("RunDaily: %v", rerr)
	}

	st.Lock()
	eFinal := st.S.Entries[wantID]
	st.Unlock()
	if eFinal == nil || eFinal.Count != 1 || len(eFinal.Evidence) != 1 {
		t.Fatalf("expected Count==1 and 1 evidence line after Daily drain, got %+v", eFinal)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, store.LiveDeltaFile)); err == nil && len(raw) != 0 {
		t.Fatalf("live-delta.jsonl not truncated after Daily: %d bytes", len(raw))
	}
}

// TestRunFastPureFastSeenKeepsCachesHotSkipsStateSaveAndPersistsAcrossRestart verifies that pure FastSeen updates keep caches hot and persist without rewriting state.json:
// when RunFast only advances FastSeen cursors (0 LiveDeltaFastObserve substantive changes),
// memCache.gen stays unchanged, pagePoolCache stays hit, state.json write count is 0,
// and cursors persist to fast-seen.json and survive restart (store.Open union).
func TestRunFastPureFastSeenKeepsCachesHotSkipsStateSaveAndPersistsAcrossRestart(t *testing.T) {
	memsrc.ClearPagePoolCache()
	t.Cleanup(memsrc.ClearPagePoolCache)

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	day := "2026-12-04"
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	st.S.ActiveDays = []string{"2026-12-03", day}
	for i := 0; i < 80; i++ {
		id := fmt.Sprintf("i-p2b-seed-%03d", i)
		st.S.Entries[id] = &entry.Entry{
			ID:      id,
			Facet:   entry.World,
			Grain:   entry.Action,
			Text:    fmt.Sprintf("synthetic cached entry #%03d for project-alpha", i),
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Count:   2,
			First:   "2026-12-01",
			Last:    "2026-12-03",
			Tagged:  i%2 == 0,
			Updated: "2026-12-03T00:00:00Z",
		}
	}
	// Seed one older state.json FastSeen cursor to verify restart takes the union.
	st.S.FastSeen = map[string]int{"chats/persona-other@" + day: 7}
	if err := st.Save(); err != nil {
		t.Fatalf("initial save: %v", err)
	}

	statePath := filepath.Join(dir, "state.json")
	past := time.Date(2026, 12, 3, 20, 0, 0, 0, time.UTC)
	if err := os.Chtimes(statePath, past, past); err != nil {
		t.Fatalf("chtimes state.json: %v", err)
	}

	src := makeV07PR4AppFixture(t, "persona-fast-cursor", "Synthetic Routine Chat", day,
		"- 09:00 "+norm.Me+": Checked the dashboard status this morning.",
		"- 09:01 Assistant: All metrics look steady.",
	)
	mock := &v07PR4AppMockModel{}
	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.BackfillDays = 0

	a := newApp()
	a.pubDebounce = -1
	t.Cleanup(func() { a.Close() })
	a.c = &curate.Curator{
		Src:   src,
		Model: mock,
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  &curate.Live{},
	}
	a.ensureLiveDeltaHooks()

	st.Lock()
	a.c.Publish()
	st.Unlock()

	// Warm memCache and pagePoolCache with an initial read.
	res1, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 40})
	if err != nil || len(res1.Entries) != 40 {
		t.Fatalf("warm memoryPage: len=%d err=%v", len(res1.Entries), err)
	}
	a.memCacheMu.RLock()
	genBefore := a.memCache.gen
	a.memCacheMu.RUnlock()
	fastHitsBefore, hashBefore, buildsBefore := memsrc.PagePoolCacheStats()

	// RunFast sees new lines with NO correction cue -> pure FastSeen cursor advancement.
	a.fast(context.Background())

	a.memCacheMu.RLock()
	genAfter := a.memCache.gen
	a.memCacheMu.RUnlock()
	if genAfter != genBefore {
		t.Fatalf("memCache.gen incremented on pure LiveDeltaFastSeen: %d -> %d", genBefore, genAfter)
	}
	if fi, err := os.Stat(statePath); err != nil || !fi.ModTime().Equal(past) {
		t.Fatalf("state.json was unexpectedly written on pure LiveDeltaFastSeen: err=%v mtime=%v want=%v", err, fi.ModTime(), past)
	}
	if _, err := os.Stat(filepath.Join(dir, store.FastSeenFile)); err != nil {
		t.Fatalf("expected lightweight %s to be written: %v", store.FastSeenFile, err)
	}

	// Subsequent memoryPage MUST stay a hot pagePoolCache fast-path hit (0 rebuilds, 0 FNV re-hashes).
	res2, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 40, After: res1.After})
	if err != nil || len(res2.Entries) == 0 {
		t.Fatalf("post-fast memoryPage: len=%d err=%v", len(res2.Entries), err)
	}
	fastHitsAfter, hashAfter, buildsAfter := memsrc.PagePoolCacheStats()
	if buildsAfter != buildsBefore || hashAfter != hashBefore {
		t.Fatalf("pagePoolCache invalidated after pure LiveDeltaFastSeen: builds %d->%d hashes %d->%d", buildsBefore, buildsAfter, hashBefore, hashAfter)
	}
	if fastHitsAfter <= fastHitsBefore {
		t.Fatalf("expected pagePoolCache fast-path hit after pure LiveDeltaFastSeen: %d -> %d", fastHitsBefore, fastHitsAfter)
	}

	// Simulate restart: store.Open unions fast-seen.json with state.json without losing either cursor.
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("restart store.Open: %v", err)
	}
	if got := st2.S.FastSeen["chats/persona-fast-cursor@"+day]; got < 4 {
		t.Fatalf("fast-seen.json cursor lost on restart: got %d, want >= 4 (map=%v)", got, st2.S.FastSeen)
	}
	if got := st2.S.FastSeen["chats/persona-other@"+day]; got != 7 {
		t.Fatalf("state.json cursor lost during restart union: got %d, want 7 (map=%v)", got, st2.S.FastSeen)
	}
}

// TestScheduleTickDoesNotBlockRunFastWhileStoreLocked verifies that scheduled ticks do not block RunFast while the store is locked:
// backfillNext(), ran(), and tick() never deadlock on a.c.St.Lock() while Daily holds the store lock,
// so RunFast still executes on cadence during a long daily pass.
func TestScheduleTickDoesNotBlockRunFastWhileStoreLocked(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	day := "2026-12-04"
	now := time.Date(2026, 12, 4, 4, 15, 0, 0, time.UTC)
	st.S.Backfill = &store.Backfill{From: "2026-12-01", To: "2026-12-03", Next: "", Finished: "2026-12-03T10:00:00Z"}
	st.S.Runs = append(st.S.Runs, &store.Run{
		ID:       "daily-prev",
		Kind:     "daily",
		Period:   "2026-12-03",
		Started:  "2026-12-04T03:30:00Z",
		Finished: "2026-12-04T03:45:00Z",
	})

	src := makeV07PR4AppFixture(t, "persona-sched-fast", "Routine Chat", day,
		"- 04:00 "+norm.Me+": Checking build queue status.",
	)
	cfg := curate.Defaults()
	cfg.BackfillDays = 0
	cfg.FastMinutes = 10
	cfg.DailyAt = ""
	cfg.WeeklyAt = ""
	a := newApp()
	a.pubDebounce = -1
	t.Cleanup(func() { a.Close() })
	a.c = &curate.Curator{
		Src:   src,
		Model: &v07PR4AppMockModel{},
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  &curate.Live{},
	}
	a.ensureLiveDeltaHooks()

	st.Lock()
	a.c.Publish()
	// Keep st.Lock() HELD and mark a.running (simulating an active RunDaily pass holding c.St.Lock()).
	defer st.Unlock()
	a.mu.Lock()
	a.running = "daily 2026-12-03"
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.running = ""
		a.mu.Unlock()
	}()

	t0 := time.Now()
	if got := a.backfillNext(); got != "" {
		t.Fatalf("backfillNext = %q, want empty", got)
	}
	if !a.ran("daily", "2026-12-03") {
		t.Fatalf("expected ran(daily, 2026-12-03) to read published snapshot while st is locked")
	}
	a.tick(context.Background())
	if elapsed := time.Since(t0); elapsed >= time.Second {
		t.Fatalf("schedule tick blocked for %v while Store lock was held", elapsed)
	}
	seen, _ := st.FastSeenOverlay()
	if seen["chats/persona-sched-fast@"+day] == 0 {
		// Scheduled fast runs are asynchronous so a slow hub cannot delay daily scheduling.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
			seen, _ = st.FastSeenOverlay()
			if seen["chats/persona-sched-fast@"+day] != 0 {
				break
			}
		}
	}
	if seen["chats/persona-sched-fast@"+day] == 0 {
		t.Fatalf("expected tick() to run RunFast while Store lock was held, seen=%v", seen)
	}
}

// TestSingleflightExtrasAndPersonPortraitsAndContextCancel verifies singleflight deduplication and context cancellation for extras and person portraits:
//   - Concurrent cold misses on memoryExtras / cachedPersonPortraits coalesce via singleflight to 1 build;
//   - a.memory exits immediately when ctx is already canceled.
func TestSingleflightExtrasAndPersonPortraitsAndContextCancel(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	day := "2026-12-04"
	st.S.ActiveDays = []string{day}
	st.S.Contacts["person:kappa"] = &entry.Contact{Person: "person:kappa", Name: "Kappa Synthex"}
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("i-sf-%03d", i)
		st.S.Entries[id] = &entry.Entry{
			ID:      id,
			Facet:   entry.People,
			Grain:   entry.Action,
			Person:  "person:kappa",
			Text:    fmt.Sprintf("synthetic collaboration note #%03d", i),
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Count:   2,
			First:   "2026-12-01",
			Last:    day,
			Tagged:  true,
			Updated: "2026-12-04T00:00:00Z",
		}
	}

	a := newApp()
	a.pubDebounce = -1
	t.Cleanup(func() { a.Close() })
	a.c = &curate.Curator{
		St:   st,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
	}
	st.Lock()
	a.c.Publish()
	st.Unlock()

	eff := a.effectiveState(a.c.Live.Snapshot().State)
	const callers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_ = a.memoryExtras(eff, day)
		}()
	}
	close(start)
	wg.Wait()

	a.memCacheMu.RLock()
	memBuilds := a.memCache.memBuilds
	ppBuilds := a.memCache.ppBuilds
	a.memCacheMu.RUnlock()
	if memBuilds != 1 || ppBuilds != 1 {
		t.Fatalf("singleflight failed to coalesce concurrent cold misses: memBuilds=%d ppBuilds=%d (want 1, 1)", memBuilds, ppBuilds)
	}

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw, _ := json.Marshal(memsrc.Params{Contribution: memorySourceID, Limit: 20})
	if _, err := a.memory(cctx, "entries", raw); !errors.Is(err, context.Canceled) {
		t.Fatalf("a.memory with canceled ctx returned err=%v, want context.Canceled", err)
	}
}
