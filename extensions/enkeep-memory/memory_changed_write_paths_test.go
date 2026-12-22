package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func setupMemoryChangedWritePathApp(t *testing.T) (*app, *store.Store, func() []memoryChangedParams, func() int) {
	t.Helper()
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	a.c.OnPublish = a.onPublish
	a.ensureLiveDeltaHooks()

	var mu sync.Mutex
	var events []memoryChangedParams
	publishCount := 0
	a.c.OnPublish = func(pubSt *store.State) {
		mu.Lock()
		publishCount++
		mu.Unlock()
		a.onPublish(pubSt)
	}
	a.memoryNotify.debounce = time.Hour
	a.memoryNotify.maxWait = time.Hour
	a.memoryNotify.setSender(func(p memoryChangedParams) error {
		mu.Lock()
		events = append(events, p)
		mu.Unlock()
		return nil
	})
	t.Cleanup(a.memoryNotify.close)

	flushAndTake := func() []memoryChangedParams {
		ctx := memoryNotifyTestContext(t)
		if !a.memoryNotify.flush(ctx) {
			t.Fatal("memory.changed flush timed out")
		}
		mu.Lock()
		out := append([]memoryChangedParams(nil), events...)
		events = nil
		mu.Unlock()
		return out
	}
	takePublishes := func() int {
		mu.Lock()
		n := publishCount
		publishCount = 0
		mu.Unlock()
		return n
	}
	return a, st, flushAndTake, takePublishes
}

func assertNotifiedMonotonic(t *testing.T, label string, events []memoryChangedParams, lastGen *uint64) {
	t.Helper()
	if len(events) == 0 {
		t.Fatalf("%s did not emit memory.changed", label)
	}
	for _, ev := range events {
		if ev.Contribution != memorySourceID {
			t.Fatalf("%s contribution = %q, want %q", label, ev.Contribution, memorySourceID)
		}
		if ev.DataGeneration <= *lastGen {
			t.Fatalf("%s data_generation = %d, want > %d", label, ev.DataGeneration, *lastGen)
		}
		*lastGen = ev.DataGeneration
	}
}

func TestMemoryChangedAllWritePathsEmitNotifications(t *testing.T) {
	ctx := context.Background()
	a, st, flush, takePublishes := setupMemoryChangedWritePathApp(t)
	var lastGen uint64

	const (
		entryID1 = "i-synth-notify-1"
		entryID2 = "i-synth-notify-2"
		entryID3 = "i-synth-notify-3"
		ruleID   = "lr-synth-notify-1"
	)
	seedEntry := func(id, text string) *entry.Entry {
		return &entry.Entry{
			ID:     id,
			Facet:  entry.Interaction,
			Kind:   entry.KindRule,
			Type:   "rule",
			Text:   text,
			Status: entry.Stable,
			Origin: entry.SelfReport,
			First:  "2026-12-01",
			Last:   "2026-12-14",
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat, Ref: "chats/" + id, Day: "2026-12-14",
				Who: entry.WhoSelf, Role: "user", Quote: text,
			}},
		}
	}
	st.S.Entries[entryID1] = seedEntry(entryID1, "Verify synthetic kiln damper before starting")
	st.S.Entries[entryID2] = seedEntry(entryID2, "Record synthetic glaze batch weight before firing")
	st.S.Entries[entryID3] = seedEntry(entryID3, "Inspect synthetic cedar trays before drying")
	if err := st.Save(); err != nil {
		t.Fatalf("seed Save: %v", err)
	}
	st.Lock()
	a.c.Publish()
	st.Unlock()
	_ = flush() // drain initial seed publish

	// 1. enkeep_mark_wrong (idle primary commit path).
	rawArgs, err := json.Marshal(map[string]any{"ids": []string{entryID1}, "reason": "synthetic mismatch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.markWrongTool(ctx, rawArgs); err != nil {
		t.Fatalf("markWrongTool idle: %v", err)
	}
	assertNotifiedMonotonic(t, "markWrongTool(idle)", flush(), &lastGen)

	// 2. enkeep_mark_wrong (busy LiveDelta path while primary lock is held).
	unlockPrimary := a.c.LockPrimary()
	rawArgsBusy, _ := json.Marshal(map[string]any{"ids": []string{entryID2}, "reason": "synthetic busy mark"})
	if _, err := a.markWrongTool(ctx, rawArgsBusy); err != nil {
		unlockPrimary()
		t.Fatalf("markWrongTool busy: %v", err)
	}
	assertNotifiedMonotonic(t, "markWrongTool(busy LiveDelta)", flush(), &lastGen)
	unlockPrimary()
	// The busy mark scheduled a background drain; its save releases the store lock while writing, so let it finish
	// before the later steps count their own publishes.
	a.deltaDrainWG.Wait()

	// 3. Direct LiveDelta append hook (Fast-Path / MarkWrongLiveDelta channel).
	if _, err := a.c.MarkWrongLiveDelta([]string{entryID3}, "assistant", "synthetic delta"); err != nil {
		t.Fatalf("MarkWrongLiveDelta: %v", err)
	}
	assertNotifiedMonotonic(t, "MarkWrongLiveDelta", flush(), &lastGen)

	// 4. v4Action act:restore (LiveDelta + primary restore).
	if _, handled, err := a.v4Action(ctx, &page{}, "act:restore:"+entryID1, map[string]string{}, tr{}); !handled || err != nil {
		t.Fatalf("v4Action act:restore: handled=%t err=%v", handled, err)
	}
	assertNotifiedMonotonic(t, "v4Action(act:restore)", flush(), &lastGen)

	// 5. v4Action write() helper via act:edit.
	if _, handled, err := a.v4Action(ctx, &page{}, "act:edit:"+entryID1, map[string]string{
		"text": "Verify synthetic kiln damper and log reading before starting",
	}, tr{}); !handled || err != nil {
		t.Fatalf("v4Action act:edit: handled=%t err=%v", handled, err)
	}
	assertNotifiedMonotonic(t, "v4Action(act:edit)", flush(), &lastGen)

	// 6. v4Action mark (idle branch with verdict + corrections.jsonl).
	if _, handled, err := a.v4Action(ctx, &page{}, "mark", map[string]string{
		"m:" + entryID1: curate.ActWrong,
	}, tr{}); !handled || err != nil {
		t.Fatalf("v4Action mark(idle): handled=%t err=%v", handled, err)
	}
	assertNotifiedMonotonic(t, "v4Action(mark idle)", flush(), &lastGen)

	// 7. v4Action profile:refresh.
	if _, handled, err := a.v4Action(ctx, &page{}, "profile:refresh", map[string]string{}, tr{}); !handled || err != nil {
		t.Fatalf("v4Action profile:refresh: handled=%t err=%v", handled, err)
	}
	assertNotifiedMonotonic(t, "v4Action(profile:refresh)", flush(), &lastGen)

	// 8. Ledger rule confirm and retire via v4Action.
	h := a.ensureLedger()
	if h == nil {
		t.Fatal("ledger holder unavailable")
	}
	if err := h.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules[ruleID] = &ledger.LedgerRule{
			ID:                 ruleID,
			Kind:               ledger.KindRule,
			Scope:              "global",
			Polarity:           ledger.PolarityCheck,
			Text:               "Verify synthetic copper loom belt tension before starting",
			Status:             ledger.StatusProposed,
			Origin:             ledger.OriginExtracted,
			PermissionPolarity: entry.PermissionRestrictOrVerify,
		}
		return true, nil
	}); err != nil {
		t.Fatalf("seed ledger rule: %v", err)
	}
	if _, handled, err := a.v4Action(ctx, &page{}, "ledger:confirm:"+ruleID, map[string]string{}, tr{}); !handled || err != nil {
		t.Fatalf("v4Action ledger:confirm: handled=%t err=%v", handled, err)
	}
	assertNotifiedMonotonic(t, "v4Action(ledger:confirm)", flush(), &lastGen)

	if _, handled, err := a.v4Action(ctx, &page{}, "ledger:retire:"+ruleID, map[string]string{}, tr{}); !handled || err != nil {
		t.Fatalf("v4Action ledger:retire: handled=%t err=%v", handled, err)
	}
	assertNotifiedMonotonic(t, "v4Action(ledger:retire)", flush(), &lastGen)

	// 9. UI page action mem:confirm (must Publish exactly once, not twice).
	a.deltaDrainWG.Wait() // no background drain may publish inside the counted window
	_ = takePublishes()
	req := &ext.UIRequest{
		UIParams: wire.UIParams{
			Action: "mem:confirm",
			State:  ext.EncodeState(page{Tab: tabFacets, Open: "e:" + entryID1}),
		},
	}
	if _, err := a.homeAction(ctx, req); err != nil {
		t.Fatalf("ui homeAction mem:confirm: %v", err)
	}
	if pubs := takePublishes(); pubs != 1 {
		t.Fatalf("ui.homeAction(mem:confirm) published %d times, want 1", pubs)
	}
	assertNotifiedMonotonic(t, "ui.homeAction(mem:confirm)", flush(), &lastGen)

	// 10. Hub mark-wrong busy fallback without delta targets (text-only ledger tombstone).
	unlockPrimary = a.c.LockPrimary()
	a.handleHubMarkWrong(ctx, "", "", "Synthetic fallback rule text for busy hub mark wrong", "synthetic_hub")
	unlockPrimary()
	assertNotifiedMonotonic(t, "handleHubMarkWrong(busy fallback)", flush(), &lastGen)
}
