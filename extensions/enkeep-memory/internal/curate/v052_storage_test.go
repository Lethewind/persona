package curate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
)

// TestReplayEventsV1V2Hybrid verifies that a mixed event log starting with legacy v1 snapshots (base64 Data)
// and continuing with v2 incremental patches replays identically via ReplayEntries and ReplayEventsFrom,
// and that v2 delta events never write Data or embed full Evidence lines on status/file/merge/counter/invalid.
func TestReplayEventsV1V2Hybrid(t *testing.T) {
	c := lockedCurator(t)
	s := c.St.S

	// Seed two entries via legacy v1 events directly in events.jsonl.
	v1Class := &entry.Entry{
		ID:       EntryID(entry.Judgement, entry.Class, "legacy class alpha", ""),
		Facet:    entry.Judgement,
		Grain:    entry.Class,
		Text:     "legacy class alpha",
		Origin:   entry.Behavior,
		Status:   entry.Candidate,
		StatusAt: "2026-10-01T00:00:00Z",
		Updated:  "2026-10-01T00:00:00Z",
	}
	v1Action := &entry.Entry{
		ID:         EntryID(entry.Judgement, entry.Action, "legacy action one", ""),
		Facet:      entry.Judgement,
		Grain:      entry.Action,
		Text:       "legacy action one",
		Domain:     entry.Work,
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence:   []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/team-a", Day: "2026-10-01", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "unique-legacy-quote-secret"}},
		First:      "2026-10-01",
		Last:       "2026-10-01",
		Count:      1,
		Chances:    1,
		Sessions:   1,
		ActiveDays: []string{"2026-10-01"},
		Kinds:      []string{entry.SrcChat},
		Origin:     entry.Behavior,
		Status:     entry.Candidate,
		StatusAt:   "2026-10-01T00:00:00Z",
		Updated:    "2026-10-01T00:00:00Z",
	}
	bClass, _ := json.Marshal(v1Class)
	bAction, _ := json.Marshal(v1Action)
	s.Entries[v1Class.ID] = v1Class
	s.Entries[v1Action.ID] = v1Action
	if err := c.St.AppendEvents(
		entry.Event{At: "2026-10-01T00:00:00Z", Run: "daily-2026-10-01", Kind: entry.EvCreate, Entry: v1Class.ID, Data: bClass},
		entry.Event{At: "2026-10-01T00:00:01Z", Run: "daily-2026-10-01", Kind: entry.EvObserve, Entry: v1Action.ID, Data: bAction},
	); err != nil {
		t.Fatal(err)
	}

	// Continue with v2 incremental mutations across all event kinds.
	c.Observe(act(entry.Judgement, "legacy action one", "chats/team-b", "2026-11-02", "second-sighting-quote"), "r2")
	k2 := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "v2 class beta"}, "r2")
	a2 := c.Observe(act(entry.Judgement, "v2 action two", "chats/team-c", "2026-11-03", "v2-quote-two"), "r2")
	cnt := c.Observe(act(entry.Judgement, "v2 counter one", "chats/team-d", "2026-11-04", "v2-counter-quote"), "r2")
	if err := c.File(v1Action.ID, v1Class.ID, "r2"); err != nil {
		t.Fatal(err)
	}
	if err := c.File(a2, k2.ID, "r2"); err != nil {
		t.Fatal(err)
	}
	if err := c.Counter(cnt, v1Class.ID, "r2"); err != nil {
		t.Fatal(err)
	}
	if err := c.Merge(k2.ID, v1Class.ID, "duplicate class", "r2"); err != nil {
		t.Fatal(err)
	}
	if err := c.Unmerge(k2.ID, "r2"); err != nil {
		t.Fatal(err)
	}
	rel1 := c.Observe(&entry.Entry{
		Facet: entry.World, Grain: entry.Class, Text: "synthpol leads project-alpha",
		Subject: "person:synthpol", Predicate: "leads", Target: "project:alpha",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/team-e", Day: "2026-11-01", Quote: "rel-quote-1"}},
	}, "r2")
	rel2 := c.Observe(act(entry.World, "synthpol leads project-beta", "chats/team-f", "2026-11-05", "rel-quote-2"), "r2")
	if err := c.Invalidate(rel1, rel2, "2026-11-05", "r2"); err != nil {
		t.Fatal(err)
	}
	c.settleAll("2026-11-05", newRunT())

	evs, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	v1Count, v2Count := 0, 0
	for _, ev := range evs {
		if ev.V < entry.EventVersionV2 {
			v1Count++
			continue
		}
		v2Count++
		if len(ev.Data) != 0 {
			t.Fatalf("v2 event %s %s wrote legacy Data field", ev.Kind, ev.Entry)
		}
		switch ev.Kind {
		case entry.EvStatus, entry.EvFile, entry.EvMerge, entry.EvCounter, entry.EvInvalid:
			if bytes.Contains(ev.Patch, []byte("unique-legacy-quote-secret")) || bytes.Contains(ev.Patch, []byte("v2-quote-two")) {
				t.Fatalf("v2 %s event embedded full evidence snapshot: %s", ev.Kind, ev.Patch)
			}
		}
	}
	if v1Count != 2 || v2Count == 0 {
		t.Fatalf("unexpected v1=%d v2=%d counts", v1Count, v2Count)
	}

	gotSlice, err := ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	gotStream, err := ReplayEventsFrom(c.St.StreamEvents)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]map[string]*entry.Entry{"ReplayEntries": gotSlice, "ReplayEventsFrom": gotStream} {
		if !reflect.DeepEqual(got, s.Entries) {
			for id, want := range s.Entries {
				if !reflect.DeepEqual(got[id], want) {
					gx, _ := json.Marshal(got[id])
					wx, _ := json.Marshal(want)
					t.Errorf("%s mismatch on %s:\ngot:  %s\nwant: %s", name, id, gx, wx)
				}
			}
		}
	}
}

// TestForgetActiveAndArchivedEvents verifies streaming Forget erases forbidden sources across BOTH active
// events.jsonl AND rotated events-archive/*.jsonl.gz segments (plus tiered cold archives), preserves untouched
// archive bytes & mtime, and maintains full replay parity.
func TestForgetActiveAndArchivedEvents(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	// Segment 1 (untouched month 2026-09, wechat only).
	c.Now = func() time.Time { return time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC) }
	keptSep := c.Observe(act(entry.Judgement, "choice-sep-kept", "chats/wechat-sep", "2026-09-10", "sep-kept-quote"), "r1")
	if err := c.St.RotateEvents(); err != nil {
		t.Fatal(err)
	}

	// Segment 2 (hit month 2026-10, lark-only + mixed + wechat).
	c.Now = func() time.Time { return time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC) }
	goneOct := c.Observe(act(entry.Judgement, "choice-oct-lark", "chats/lark-oct", "2026-10-10", "oct-forgotten-quote"), "r2")
	mixed := act(entry.Judgement, "choice-oct-mixed", "chats/wechat-oct", "2026-10-10", "oct-kept-quote")
	mixed.Evidence = append(mixed.Evidence, entry.Evidence{Source: entry.SrcChat, Ref: "chats/lark-oct2", Day: "2026-10-11", Quote: "oct-mixed-forgotten-quote"})
	mixedID := c.Observe(mixed, "r2")
	cls := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "class-shared"}, "r2")
	_ = c.File(goneOct, cls.ID, "r2")
	_ = c.File(mixedID, cls.ID, "r2")
	_ = c.File(keptSep, cls.ID, "r2")
	if err := c.St.RotateEvents(); err != nil {
		t.Fatal(err)
	}

	// Active events.jsonl (hit month 2026-11).
	c.Now = func() time.Time { return time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC) }
	goneNov := c.Observe(act(entry.Judgement, "choice-nov-lark", "chats/lark-nov", "2026-11-10", "nov-forgotten-quote"), "r3")
	_ = c.File(goneNov, cls.ID, "r3")

	// Also tier state so Done/Digests/Rejections live in done-index.jsonl & archive/*.
	c.St.S.ActiveDays = []string{"2026-09-10", "2026-10-10", "2026-11-10"}
	c.St.S.Done["d-lark"] = &store.Done{Key: "d-lark", Step: "daily", Chat: "chats/lark-oct", Day: "2026-10-10"}
	c.St.S.Done["d-wechat"] = &store.Done{Key: "d-wechat", Step: "daily", Chat: "chats/wechat-oct", Day: "2026-10-10"}
	c.St.S.Digests["dg-lark"] = &store.Digest{Key: "dg-lark", Chat: "chats/lark-oct", Day: "2026-09-10"}
	c.St.S.Rejections = append(c.St.S.Rejections, store.Rejection{Key: "d-lark", Day: "2026-09-10", Claim: "old-lark-claim"})
	if _, err := c.St.CompactState("2026-11-10", false); err != nil {
		t.Fatal(err)
	}

	segs, err := c.St.EventArchiveSegments()
	if err != nil || len(segs) != 2 {
		t.Fatalf("expected 2 archive segments, got %v err=%v", segs, err)
	}
	untouchedSeg := segs[0]
	untouchedBytes, err := os.ReadFile(untouchedSeg)
	if err != nil {
		t.Fatal(err)
	}
	fixedMtime := time.Unix(1700000000, 0)
	_ = os.Chtimes(untouchedSeg, fixedMtime, fixedMtime)
	c.St.Unlock()

	if _, err := c.Forget("lark"); err != nil {
		t.Fatal(err)
	}

	// Untouched archive segment must have identical bytes & mtime.
	afterBytes, err := os.ReadFile(untouchedSeg)
	if err != nil || !bytes.Equal(untouchedBytes, afterBytes) {
		t.Fatalf("untouched archive segment modified (err=%v)", err)
	}
	if fi, err := os.Stat(untouchedSeg); err != nil || !fi.ModTime().Equal(fixedMtime) {
		t.Fatalf("untouched archive segment mtime changed: %v", fi.ModTime())
	}

	// Verify zero forgotten quotes survive anywhere in active or archived event streams.
	evs, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		blob := string(ev.Data) + string(ev.Patch)
		for _, bad := range []string{"oct-forgotten-quote", "oct-mixed-forgotten-quote", "nov-forgotten-quote"} {
			if strings.Contains(blob, bad) {
				t.Fatalf("event log retained forgotten quote %q in %+v", bad, ev)
			}
		}
	}
	// Verify zero forgotten quotes survive in quotes-v3.jsonl either.
	if qRaw, err := os.ReadFile(filepath.Join(c.St.Dir, store.QuotesSidecarFile)); err != nil {
		t.Fatalf("read quotes sidecar: %v", err)
	} else {
		for _, bad := range []string{"oct-forgotten-quote", "oct-mixed-forgotten-quote", "nov-forgotten-quote"} {
			if strings.Contains(string(qRaw), bad) {
				t.Fatalf("quotes-v3.jsonl retained forgotten quote %q", bad)
			}
		}
	}
	// Verify full replay matches live state after Forget across archives + active (hydrating externalized quotes on both).
	replayed, err := ReplayEventsFrom(c.St.StreamEvents)
	if err != nil {
		t.Fatal(err)
	}
	hydrateEntries := func(src map[string]*entry.Entry) map[string]*entry.Entry {
		out := make(map[string]*entry.Entry, len(src))
		for id, e := range src {
			cp := *e
			if len(e.Evidence) > 0 {
				cp.Evidence = slices.Clone(e.Evidence)
				for i := range cp.Evidence {
					if cp.Evidence[i].Quote == "" && cp.Evidence[i].QuoteRef != "" {
						cp.Evidence[i].Quote = c.St.S.QuoteOf(cp.Evidence[i])
						cp.Evidence[i].QuoteRef = ""
					}
				}
			}
			out[id] = &cp
		}
		return out
	}
	hydratedReplayed := hydrateEntries(replayed)
	hydratedState := hydrateEntries(c.St.S.Entries)
	if hydratedState[keptSep].Evidence[0].Quote != "sep-kept-quote" || hydratedState[mixedID].Evidence[0].Quote != "oct-kept-quote" {
		t.Fatalf("expected kept quotes to resolve via QuoteOf, got sep=%q mixed=%q",
			hydratedState[keptSep].Evidence[0].Quote, hydratedState[mixedID].Evidence[0].Quote)
	}
	if !reflect.DeepEqual(hydratedReplayed, hydratedState) {
		for id, want := range hydratedState {
			if !reflect.DeepEqual(hydratedReplayed[id], want) {
				gx, _ := json.Marshal(hydratedReplayed[id])
				wx, _ := json.Marshal(want)
				t.Errorf("replay mismatch on %s:\ngot:  %s\nwant: %s", id, gx, wx)
			}
		}
		t.Fatalf("replay after archived+active Forget diverged from hydrated state")
	}
	// Verify tiered Done kept wechat and erased lark via the byte-offset index.
	c.St.Lock()
	rel, err := c.St.AcquireDone()
	if err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	larkDone, larkOK, larkErr := c.St.DoneGet("d-lark")
	wechatDone, wechatOK, wechatErr := c.St.DoneGet("d-wechat")
	if larkErr != nil || wechatErr != nil || larkOK || !wechatOK || wechatDone == nil {
		rel()
		c.St.Unlock()
		t.Fatalf("tiered Done scrub mismatch: lark=(%v,%v,%v) wechat=(%v,%v,%v)",
			larkDone, larkOK, larkErr, wechatDone, wechatOK, wechatErr)
	}
	rel()
	c.St.Unlock()
}

// TestUnmergeRestoresColdEntry verifies that Unmerge transparently restores a retired merged entry
// that was archived out of state.json into archive/entries-cold.jsonl.
func TestUnmergeRestoresColdEntry(t *testing.T) {
	c := lockedCurator(t)
	c.Now = func() time.Time { return time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC) }
	kKeep := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "class-keep"}, "r1")
	kMerged := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "class-merged"}, "r1")
	a1 := c.Observe(act(entry.Judgement, "act-1", "chats/team-1", "2026-09-01", "q1"), "r1")
	a2 := c.Observe(act(entry.Judgement, "act-2", "chats/team-2", "2026-09-01", "q2"), "r1")
	_ = c.File(a1, kKeep.ID, "r1")
	_ = c.File(a2, kMerged.ID, "r1")
	if err := c.Merge(kMerged.ID, kKeep.ID, "merged old", "r1"); err != nil {
		t.Fatal(err)
	}

	c.St.S.ActiveDays = []string{"2026-09-01", "2026-11-30"}
	if _, err := c.St.CompactState("2026-11-30", false); err != nil {
		t.Fatal(err)
	}
	if c.St.S.Entries[kMerged.ID] != nil {
		t.Fatalf("expected %s to be archived to entries-cold.jsonl", kMerged.ID)
	}

	c.Now = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }
	if err := c.Unmerge(kMerged.ID, "r2"); err != nil {
		t.Fatalf("Unmerge cold entry failed: %v", err)
	}
	got := c.St.S.Entries[kMerged.ID]
	if got == nil || !got.Live() || got.MergedInto != "" || !slices.Contains(got.Members, a2) {
		t.Fatalf("unexpected unmerged entry state: %+v", got)
	}
}

// TestCoWSnapshotIsolation exercises concurrent ReadProjection snapshots while mutating entries under lock.
// Must pass cleanly under `go test -race` and guarantee published snapshots are never mutated in place.
func TestCoWSnapshotIsolation(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "review")
	c.Live = &Live{}

	c.St.Lock()
	k1 := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "cow-class-1"}, "init")
	k2 := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "cow-class-2"}, "init")
	a1 := c.Observe(act(entry.Judgement, "cow-action-1", "chats/team-1", "2026-11-01", "initial-quote"), "init")
	_ = c.File(a1, k1.ID, "init")
	c.Publish()
	c.St.Unlock()

	// Capture an early snapshot and assert it never mutates even after subsequent edits/merges/status flips.
	snap0 := c.Live.Snapshot()
	if snap0 == nil || snap0.State == nil || snap0.State.Entries[a1] == nil {
		t.Fatal("initial published snapshot missing")
	}
	origText := snap0.State.Entries[a1].Text
	origParent := snap0.State.Entries[a1].Parent
	origEvCount := len(snap0.State.Entries[a1].Evidence)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	// Spawn 4 concurrent readers walking the published snapshot continuously.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap := c.Live.Snapshot()
				if snap == nil || snap.State == nil {
					continue
				}
				for _, e := range snap.State.Entries {
					if e == nil {
						continue
					}
					_ = e.Text
					_ = e.Status
					_ = len(e.Evidence)
					_ = len(e.Members)
					_ = len(e.Flags)
					for _, ev := range e.Evidence {
						_ = ev.Quote
					}
				}
				for _, ct := range snap.State.Contacts {
					if ct != nil {
						_ = len(ct.Aliases)
					}
				}
			}
		}()
	}

	// Perform 40 rounds of concurrent entry mutations + Publish under Store lock.
	for i := 0; i < 40; i++ {
		c.St.Lock()
		day := fmt.Sprintf("2026-11-%02d", (i%28)+1)
		id := c.Observe(act(entry.Judgement, fmt.Sprintf("cow-act-%d", i), fmt.Sprintf("chats/s-%d", i), day, fmt.Sprintf("quote-%d", i)), "w")
		if i%2 == 0 {
			_ = c.File(id, k1.ID, "w")
		} else {
			_ = c.File(id, k2.ID, "w")
		}
		if i == 5 {
			_ = c.UserAct(a1, ActEdit, "mutated-by-user")
			_ = c.UserAct(a1, ActPin, "")
		}
		if i == 10 {
			_ = c.Merge(k2.ID, k1.ID, "merge-round", "w")
		}
		if i == 15 {
			_ = c.Unmerge(k2.ID, "w")
		}
		c.settleAll(day, newRunT())
		c.Publish()
		c.St.Unlock()
	}

	close(stop)
	wg.Wait()

	// Verify snap0 retained its exact pre-mutation fields despite 40 rounds of mutations on the live store.
	if snap0.State.Entries[a1].Shown() != origText || snap0.State.Entries[a1].Pinned || snap0.State.Entries[a1].Parent != origParent || len(snap0.State.Entries[a1].Evidence) != origEvCount {
		t.Fatalf("CoW violation: snap0 entry mutated from (%q,pinned=false,%q,%d) to (%q,pinned=%v,%q,%d)",
			origText, origParent, origEvCount,
			snap0.State.Entries[a1].Shown(), snap0.State.Entries[a1].Pinned, snap0.State.Entries[a1].Parent, len(snap0.State.Entries[a1].Evidence))
	}
	if c.St.S.Entries[a1].Shown() != "mutated-by-user" || !c.St.S.Entries[a1].Pinned {
		t.Fatalf("live store did not receive expected mutations: %+v", c.St.S.Entries[a1])
	}
}

// TestSettleHistoricalRerunNoPingPong verifies that running settleAll or historical consolidation with a past date
// (today < latestActiveDay) uses monotonic effectiveToday = maxDay(today, latestActiveDay) and never flips
// dormant entries back to candidate/stable or emits status ping-pong events.
func TestSettleHistoricalRerunNoPingPong(t *testing.T) {
	c := lockedCurator(t)
	s := c.St.S

	// Build 105 active days spanning 2026-04 to 2026-11 so April entries exceed the 90 active-day dormant threshold.
	start := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 105; i++ {
		s.ActiveDays = append(s.ActiveDays, start.AddDate(0, 0, i*2).Format("2006-01-02"))
	}
	latestDay := s.ActiveDays[len(s.ActiveDays)-1]

	// Create 10 entries last seen in 2026-04 and settle them at latestDay -> dormant.
	var aprilIDs []string
	for i := 0; i < 10; i++ {
		id := c.Observe(act(entry.Judgement, fmt.Sprintf("april-entry-%d", i), fmt.Sprintf("chats/apr-%d", i), "2026-04-02", fmt.Sprintf("q-%d", i)), "r-apr")
		aprilIDs = append(aprilIDs, id)
	}
	c.settleAll(latestDay, newRunT())

	dormantCount := 0
	for _, id := range aprilIDs {
		if s.Entries[id].Status == entry.Dormant {
			dormantCount++
		}
	}
	if dormantCount != len(aprilIDs) {
		t.Fatalf("setup: expected all %d April entries dormant by %s, got %d", len(aprilIDs), latestDay, dormantCount)
	}
	evsBefore, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a historical rerun on 2026-04-05 (far earlier than latestDay).
	runHist := newRunT()
	c.settleAll("2026-04-05", runHist)
	if err := c.consolidateWithTouched(context.Background(), &stub.Model{}, "2026-04-05", runHist, nil); err != nil {
		t.Fatal(err)
	}

	for _, id := range aprilIDs {
		if s.Entries[id].Status != entry.Dormant {
			t.Fatalf("historical rerun flipped dormant entry %s back to %s", id, s.Entries[id].Status)
		}
	}
	evsAfter, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evsAfter[len(evsBefore):] {
		if ev.Kind == entry.EvStatus {
			t.Fatalf("historical rerun emitted status ping-pong event: %+v", ev)
		}
	}
}

// TestResettleDryRunNoMutation verifies Resettle(today, false) computes exact status moves without calling State.Clone(),
// without mutating s.Entries, and without appending any events.
func TestResettleDryRunNoMutation(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "review")
	c.St.Lock()
	start := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 105; i++ {
		c.St.S.ActiveDays = append(c.St.S.ActiveDays, start.AddDate(0, 0, i*2).Format("2006-01-02"))
	}
	id := c.Observe(act(entry.Judgement, "stale-choice", "chats/s1", "2026-04-02", "q"), "r")
	c.St.Unlock()

	evsBefore, _ := c.St.Events()
	dryRep, err := c.Resettle("2026-11-30", false)
	if err != nil {
		t.Fatal(err)
	}
	if dryRep.Changed() == 0 {
		t.Fatalf("expected dry Resettle to detect move to dormant, got %+v", dryRep)
	}
	if c.St.S.Entries[id].Status != entry.Candidate {
		t.Fatalf("dry Resettle mutated entry status to %s", c.St.S.Entries[id].Status)
	}
	evsAfterDry, _ := c.St.Events()
	if len(evsAfterDry) != len(evsBefore) {
		t.Fatalf("dry Resettle wrote %d events", len(evsAfterDry)-len(evsBefore))
	}

	applyRep, err := c.Resettle("2026-11-30", true)
	if err != nil {
		t.Fatal(err)
	}
	if applyRep.Changed() != dryRep.Changed() || c.St.S.Entries[id].Status != entry.Dormant {
		t.Fatalf("apply Resettle mismatch: dry=%+v apply=%+v status=%s", dryRep, applyRep, c.St.S.Entries[id].Status)
	}
}
