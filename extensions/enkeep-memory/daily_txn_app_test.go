package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestDailyTxnAppWritersAndReaders: while a daily pass's transaction is open (its store lock released for a call),
// a recording mark goes to the durable busy-time file and the pending set rather than only into memory the pass may
// drop, a non-blocking reader sees the published snapshot and not the pass's uncommitted state, and a person-card
// undo is refused before any write to the hub. After the pass stops and the store is read again the mark is written.
func TestDailyTxnAppWritersAndReaders(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	st.Lock()
	a.c.Publish()
	st.BeginTxn()
	st.S.Cursors["uncommitted-placeholder"] = "x"
	st.Unlock()

	a.markRecordingDirty("rec-placeholder", "changed")
	a.mu.Lock()
	_, pending := a.pendingDirtyRecordings["rec-placeholder"]
	a.mu.Unlock()
	if !pending {
		t.Fatal("the recording mark made during the pass is not pending")
	}

	seen := "unread"
	if !a.withStateNonBlocking(func(s *store.State) { seen = s.Cursors["uncommitted-placeholder"] }) {
		t.Fatal("no state was read")
	}
	if seen != "" {
		t.Fatalf("a non-blocking reader saw the pass's uncommitted state (%q)", seen)
	}

	if _, err := call(t, a, "enkeep_people_manage", map[string]any{"action": "undo", "applied_id": "A-placeholder"}); err == nil {
		t.Fatal("an undo went through while a daily pass was in flight")
	}

	// The pass stops before its commit: the store is read again, and the pending mark is written then.
	st.Lock()
	st.AbortTxn()
	if err := st.ReloadFromDiskLocked(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	a.mu.Lock()
	dirty := a.takePendingDirtyLocked()
	a.mu.Unlock()
	if !a.persistDirtyRecordings(dirty) {
		t.Fatal("the pending marks were not written after the reload")
	}
	st.Lock()
	reason := st.S.DirtyRecordings["rec-placeholder"]
	st.Unlock()
	if reason == "" {
		t.Fatal("the recording mark was lost with the stopped pass")
	}
}

// TestDailyStatusSurfaces reads a stopped day's checkpoint through the three read-only surfaces (the daily-status
// CLI, enkeep_rerun_status and extension.drain), then lets passes start again with {"resume":true}.
func TestDailyStatusSurfaces(t *testing.T) {
	a, st := toolApp(t)
	const day = "2026-11-08"
	dir := curate.DailyCheckpointDir(st.Dir, day)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := map[string]any{"version": curate.DailyCheckpointVersion, "day": day, "stage": curate.DailyStageS2,
		"completed_stages": []string{curate.DailyStageS1}, "done": 3, "total": 10, "running": false,
		"graceful_stop": true, "stop_reason": "context canceled", "resumes": 1}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := dailyStatusCmd([]string{"-state", st.Dir, "-json"}, &out); err != nil {
		t.Fatal(err)
	}
	var probe curate.DailyProbe
	if err := json.Unmarshal(out.Bytes(), &probe); err != nil {
		t.Fatalf("daily-status -json: %v\n%s", err, out.String())
	}
	if !probe.SafeToCutover || len(probe.Days) != 1 || probe.Days[0].Day != day || !probe.Days[0].Pending ||
		!probe.Days[0].GracefulStop || probe.Days[0].Done != 3 {
		t.Fatalf("daily-status -json = %+v", probe)
	}
	out.Reset()
	if err := dailyStatusCmd([]string{"-state", st.Dir}, &out); err != nil || !strings.Contains(out.String(), "safe_to_cutover=true") {
		t.Fatalf("daily-status text: %v\n%s", err, out.String())
	}
	if err := dailyStatusCmd(nil, &out); err == nil {
		t.Fatal("daily-status without -state did not fail")
	}

	status, err := call(t, a, "enkeep_rerun_status", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "Daily checkpoint: "+day) || !strings.Contains(status, "graceful_stop=true") ||
		!strings.Contains(status, "safe_to_cutover=true") {
		t.Fatalf("enkeep_rerun_status:\n%s", status)
	}

	res, err := a.event(context.Background(), "extension.drain", json.RawMessage(`{"timeout_ms":500}`))
	if err != nil {
		t.Fatal(err)
	}
	m, _ := res.(map[string]any)
	if m["drained"] != true || m["safe_to_cutover"] != true {
		t.Fatalf("extension.drain = %v", res)
	}
	res, err = a.event(context.Background(), "extension.drain", json.RawMessage(`{"resume":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := res.(map[string]any); m["resumed"] != true {
		t.Fatalf("extension.drain resume = %v", res)
	}
	a.mu.Lock()
	draining := a.draining
	a.mu.Unlock()
	if draining {
		t.Fatal("passes are still held after the resume")
	}
}

// TestDailyTxnMarkWrongBeforeTheCommitKeepsTheRetirement: a rule is marked wrong after the daily pass staged its
// ledger (Stage 2 observed the rule) and before its commit (here at the end of Stage 4c). The commit drains the event
// through the app's LiveDelta hooks, writes its staged ledger and truncates the LiveDelta log: the ledger-state.json
// it leaves holds the rule retired and its tombstone, not the copy staged before the mark.
func TestDailyTxnMarkWrongBeforeTheCommitKeepsTheRetirement(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-02"
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ruleText := "Always store seed potatoes in paper sacks in the shed"
	entryID := curate.EntryID(entry.Interaction, entry.Action, ruleText, "")
	st.S.ActiveDays = []string{"2026-12-01", day}
	st.S.Entries[entryID] = &entry.Entry{ID: entryID, Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
		Text: ruleText, Status: entry.Stable, Origin: entry.Behavior, LedgerRef: "lr-app-wrong", Count: 2,
		First: "2026-12-01", Last: "2026-12-01"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	src := makeV07PR4AppFixture(t, "persona-app", "Synthetic Assistant", day,
		"- 08:00 "+norm.Me+": Please store seed potatoes in paper sacks in the shed")
	mock := &v07PR4AppMockModel{handler: func(r model.Request) (model.Response, error) {
		if r.Step != "daily" {
			return model.Response{Text: `{"decisions":[]}`}, nil
		}
		b, _ := json.Marshal(map[string]any{"observations": []map[string]any{{
			"facet": "interaction", "type": "rule", "text": ruleText, "situation": "When storing seed potatoes",
			"choice": ruleText, "domain": "work", "confidence": "high",
			"impact":   map[string]any{"moment": "every_turn", "action": "keep each batch of seed potatoes in a dry paper sack"},
			"evidence": []map[string]any{{"n": 3, "quote": "Please store seed potatoes in paper sacks in the shed"}},
		}}})
		return model.Response{Text: string(b)}, nil
	}}
	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.AdmitAllBelowTokens = 100000
	cfg.BackfillDays = 0
	a := newApp()
	a.pubDebounce = -1
	t.Cleanup(func() { a.Close() })
	a.c = &curate.Curator{Src: src, Model: mock, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now },
		Live: &curate.Live{}}
	a.openLedger(dir)
	a.openPortrait(dir)
	a.ensureLiveDeltaHooks()
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-app-wrong"] = &ledger.LedgerRule{ID: "lr-app-wrong", Kind: ledger.KindRule, Scope: "global",
			Text: ruleText, Status: ledger.StatusActive, EvidenceIDs: []string{entryID}, FirstSeen: "2026-12-01",
			LastEvidenceAt: "2026-12-01"}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	st.Lock()
	a.c.Publish()
	st.Unlock()

	appended := 0
	a.c.DailyStageHook = func(stage string) {
		if stage != curate.DailyStageS4c {
			return
		}
		// What enkeep_mark_wrong and a hub mark do first while a pass holds the store: the event goes to the log.
		evs, _ := a.buildLiveDeltaTombstoneEvents(store.LiveDeltaMarkWrong, []string{"memory-extension:" + entryID},
			"user", "synthetic prompt artifact", "")
		got, _, err := st.LiveDelta().AppendBatch(evs)
		if err != nil {
			t.Errorf("live-delta append: %v", err)
		}
		appended = len(got)
	}
	if _, err := a.c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	if appended == 0 {
		t.Fatal("no mark-wrong event was appended before the commit")
	}
	if raw, err := os.ReadFile(filepath.Join(dir, store.LiveDeltaFile)); err == nil && len(raw) != 0 {
		t.Fatalf("live-delta.jsonl not truncated by the commit: %d bytes", len(raw))
	}
	ls, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r := ls.Rules["lr-app-wrong"]; r == nil || r.Status != ledger.StatusRetired {
		t.Fatalf("ledger-state.json after the commit: rule = %+v, want retired", r)
	}
	if !ls.IsLineageTombstoned("lr-app-wrong", nil, "") {
		t.Fatal("ledger-state.json after the commit lost the rule's tombstone")
	}

	// A text-only hub mark (no id) still becomes one event, so the pass's commit carries it too.
	evs, _ := a.buildLiveDeltaTombstoneEvents(store.LiveDeltaMarkWrong, nil, "hub_mark_wrong", "placeholder reason",
		"Placeholder text marked wrong on the hub")
	if len(evs) != 1 || evs[0].TextFingerprint == "" {
		t.Fatalf("text-only mark events = %+v, want one carrying the text", evs)
	}
}
