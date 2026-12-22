package main

// Marks-path tests (package main): enkeep_mark_wrong writes the
// double-key corrections.jsonl tombstone even with settle_v2=off; the page
// mark-right action writes the matching untombstone; and replaying the old
// slot value after the tombstone is dropped by the pure settler.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// wp14MarkedLevelEntry is a synthetic core-slot entry shaped like a career
// level fact with one self evidence coordinate.
func wp14MarkedLevelEntry(id, value string) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Persona, Grain: entry.Action, Type: "career.level",
		Text: "合成职级条目 " + id, Subject: "self", Predicate: "career.level", Target: value,
		Status: entry.Stable, Origin: entry.Behavior, First: "2026-11-01", Last: "2026-11-01",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/synth-suite-a-mark", Day: "2026-11-01", N: 3,
			Who: entry.WhoSelf, Role: "user", Quote: "合成原话：职级是 " + value,
		}},
	}
}

func TestMarkWrongWritesDoubleKeyTombstoneAndReplayDies(t *testing.T) {
	a, st := toolApp(t)
	const id = "i-suite-a-mark-level"
	st.S.Entries[id] = wp14MarkedLevelEntry(id, "synth-level-m")

	text, err := call(t, a, "enkeep_mark_wrong", map[string]any{
		"ids":    []string{id},
		"reason": "合成标错原因",
	})
	if err != nil {
		t.Fatalf("mark_wrong: %v", err)
	}
	if !strings.Contains(text, "Marked wrong: 1") {
		t.Fatalf("mark_wrong result text unexpected: %q", text)
	}
	if e := st.S.Entries[id]; e.Live() {
		t.Fatal("marked entry must leave every exit (Live()==false)")
	}

	events, issues, err := store.LoadCorrections(st.Dir)
	if err != nil {
		t.Fatalf("LoadCorrections: %v", err)
	}
	if issues != 0 {
		t.Fatalf("corrections issues = %d", issues)
	}
	if len(events) != 1 {
		t.Fatalf("want exactly 1 correction event, got %d: %+v", len(events), events)
	}
	ev := events[0]
	if ev.Type != settle.CorrectionTombstone || ev.By != settle.CorrectionByTool {
		t.Fatalf("event type/by wrong: %+v", ev)
	}
	if ev.Slot != "self|career.level" {
		t.Fatalf("slot wrong: %q", ev.Slot)
	}
	wantFP := settle.Fingerprint("self|career.level", "synth-level-m")
	if ev.ValueFP != wantFP {
		t.Fatalf("ValueFP = %s want %s", ev.ValueFP, wantFP)
	}
	if ev.Ref.Ref != "chats/synth-suite-a-mark" || ev.Ref.Day != "2026-11-01" || ev.Ref.N != 3 {
		t.Fatalf("primary coord wrong: %+v", ev.Ref)
	}
	if reason := settle.ValidateCorrection(ev); reason != "" {
		t.Fatalf("persisted event invalid: %s", reason)
	}

	// Replay 1: same slot+value under a reworded/new coordinate hits the
	// value fingerprint and is dropped at settlement entry.
	replayValue := settle.Record{
		ID: "replay-reworded", Slot: "self|career.level", Value: "synth-level-m", Kind: entry.KindState,
		Evs: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-replay-new", Day: "2026-12-05", N: 1, Who: entry.WhoSelf, Role: "user"}},
	}
	// Replay 2: a different value on the SAME bad evidence coordinate hits
	// the coordinate double-key.
	replayCoord := settle.Record{
		ID: "replay-coord-key", Slot: "self|career.level", Value: "synth-level-p", Kind: entry.KindState,
		Evs: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-suite-a-mark", Day: "2026-11-01", N: 3, Who: entry.WhoSelf, Role: "user"}},
	}
	d := settle.Settle(settle.Input{
		Slot:        "self|career.level",
		Records:     []settle.Record{replayValue, replayCoord},
		Corrections: events,
		AsOf:        "2026-12-05",
	})
	dropped := map[string]settle.DropReason{}
	for _, dr := range d.Dropped {
		dropped[dr.ID] = dr.Reason
	}
	if dropped[replayValue.ID] != settle.DropTombstone {
		t.Fatalf("reworded old value must be tombstone-dropped: %+v", d.Dropped)
	}
	if dropped[replayCoord.ID] != settle.DropTombstone {
		t.Fatalf("same-coordinate bad line must be tombstone-dropped: %+v", d.Dropped)
	}
}

func TestPageMarkRightAppendsUntombstoneAndRevivesKey(t *testing.T) {
	a, st := toolApp(t)
	const id = "i-suite-a-page-verdict"
	st.S.Entries[id] = wp14MarkedLevelEntry(id, "synth-level-m")
	ctx := context.Background()

	// Page check action: mark wrong (idle commit path).
	toast, handled, err := a.v4Action(ctx, &page{}, "mark",
		map[string]string{"m:" + id: curate.ActWrong}, tr{en: true})
	if err != nil || !handled {
		t.Fatalf("page mark wrong: handled=%v err=%v toast=%q", handled, err, toast)
	}
	events, _, err := store.LoadCorrections(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Type != settle.CorrectionTombstone {
		t.Fatalf("after page wrong want 1 tombstone, got %+v", events)
	}
	tomb := events[0]

	// User cancels the wrong mark / marks right on the page.
	toast, handled, err = a.v4Action(ctx, &page{}, "mark",
		map[string]string{"m:" + id: curate.ActRight}, tr{en: true})
	if err != nil || !handled {
		t.Fatalf("page mark right: handled=%v err=%v toast=%q", handled, err, toast)
	}
	last := st.S.Entries[id].Verdicts
	if n := len(last); n == 0 || last[n-1].Mark != curate.ActRight || last[n-1].By != "user" {
		t.Fatalf("last verdict must be user right: %+v", last)
	}
	events, issues, err := store.LoadCorrections(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if issues != 0 || len(events) != 2 {
		t.Fatalf("after page right want 2 events / 0 issues, got %d events issues=%d", len(events), issues)
	}
	un := events[1]
	if un.Type != settle.CorrectionUntombstone || un.By != settle.CorrectionByTool {
		t.Fatalf("untombstone header wrong: %+v", un)
	}
	if un.ValueFP != tomb.ValueFP || un.Ref != tomb.Ref {
		t.Fatalf("untombstone keys must revoke the tombstone keys: un=%+v tomb=%+v", un, tomb)
	}

	// With the untombstone replayed in append order, the old value is no longer
	// tombstone-dropped (the user reversed the mark).
	replay := settle.Record{
		ID: "replay-after-un", Slot: "self|career.level", Value: "synth-level-m", Kind: entry.KindState,
		Evs: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-replay-after", Day: "2026-12-05", N: 1, Who: entry.WhoSelf, Role: "user"}},
	}
	d := settle.Settle(settle.Input{
		Slot: "self|career.level", Records: []settle.Record{replay}, Corrections: events, AsOf: "2026-12-05",
	})
	for _, dr := range d.Dropped {
		if dr.Reason == settle.DropTombstone {
			t.Fatalf("untombstone must revoke the value key; replay still dropped: %+v", d.Dropped)
		}
	}
}

func TestMarkWrongNonSlotEntryWritesNoCorrection(t *testing.T) {
	a, st := toolApp(t)
	const id = "i-suite-a-plain-rule"
	st.S.Entries[id] = &entry.Entry{
		ID: id, Facet: entry.Interaction, Grain: entry.Class, Text: "合成普通协作规矩",
		Status: entry.Stable, Origin: entry.Behavior, Last: "2026-11-08",
	}
	if _, err := call(t, a, "enkeep_mark_wrong", map[string]any{"ids": []string{id}, "reason": "合成标错"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, store.CorrectionsFile)); !os.IsNotExist(err) {
		t.Fatalf("non-slot mark must not create corrections.jsonl, stat err=%v", err)
	}
	events, issues, err := store.LoadCorrections(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 || issues != 0 {
		t.Fatalf("non-slot mark: events=%d issues=%d", len(events), issues)
	}
}

// An imported Seed core-slot entry whose evidence carries no
// Ref/Day coordinate must still produce a tombstone when enkeep_mark_wrong
// marks it wrong, and the page mark-right action must append the matching
// untombstone with the same deterministic fallback coordinate and value FP.
func TestMarkWrongSeedWithoutCoordWritesTombstoneAndUntombstone(t *testing.T) {
	a, st := toolApp(t)
	const id = "i-suite-a-suite-b-seed-nocoord"
	seed := &entry.Entry{
		ID: id, Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable,
		Origin: entry.Seed, TrustLevel: entry.SeedTrustUserConfirmed,
		MemoryClass: entry.ClassCoreProfile, Type: "fact",
		Text:    "合成过渡种子职级条目（无聊天证据坐标）",
		Subject: "self", Predicate: "career.level", Target: "synth-level-n",
		First: "2026-12-01", Last: "2026-12-01",
		Flags: []string{"seed:enkeep/suite-b-nocoord", "portrait_dim:identity_stage"},
		Seed:  &entry.SeedInfo{Source: "enkeep", ID: "suite-b-nocoord", Kind: "fact", Confirmed: "2026-12-01"},
		// Evidence row exists but carries no coordinate.
		Evidence: []entry.Evidence{{Source: "seed", Who: entry.WhoSelf, Role: "user",
			Authority: entry.AuthUserConfirmedSeed, Quote: "合成 seed 原话"}},
	}
	st.S.Entries[id] = seed

	if _, err := call(t, a, "enkeep_mark_wrong", map[string]any{
		"ids":    []string{id},
		"reason": "合成标错无坐标 seed",
	}); err != nil {
		t.Fatalf("mark_wrong seed: %v", err)
	}
	events, issues, err := store.LoadCorrections(st.Dir)
	if err != nil || issues != 0 {
		t.Fatalf("load corrections: err=%v issues=%d", err, issues)
	}
	if len(events) != 1 || events[0].Type != settle.CorrectionTombstone || events[0].By != settle.CorrectionByTool {
		t.Fatalf("want 1 tool tombstone, got %+v", events)
	}
	tomb := events[0]
	if tomb.Slot != "self|career.level" || tomb.ValueFP != settle.Fingerprint("self|career.level", "synth-level-n") {
		t.Fatalf("tombstone slot/fp wrong: %+v", tomb)
	}
	if tomb.Ref.Ref != "seed/"+id || tomb.Ref.Day != "2026-12-01" || tomb.Ref.Source != "seed" {
		t.Fatalf("fallback seed coordinate wrong: %+v", tomb.Ref)
	}
	if reason := settle.ValidateCorrection(tomb); reason != "" {
		t.Fatalf("fallback tombstone invalid: %s", reason)
	}

	// Page cancel / mark right -> matching untombstone.
	if _, handled, err := a.v4Action(context.Background(), &page{}, "mark",
		map[string]string{"m:" + id: curate.ActRight}, tr{en: true}); err != nil || !handled {
		t.Fatalf("page mark right: handled=%v err=%v", handled, err)
	}
	events, issues, err = store.LoadCorrections(st.Dir)
	if err != nil || issues != 0 || len(events) != 2 {
		t.Fatalf("after untombstone want 2 events/0 issues, got %d events issues=%d err=%v", len(events), issues, err)
	}
	un := events[1]
	if un.Type != settle.CorrectionUntombstone {
		t.Fatalf("second event must be untombstone, got %s", un.Type)
	}
	if un.ValueFP != tomb.ValueFP || un.Ref.Ref != tomb.Ref.Ref || un.Ref.Day != tomb.Ref.Day {
		t.Fatalf("untombstone keys must match tombstone: un=%+v tomb=%+v", un, tomb)
	}
}
