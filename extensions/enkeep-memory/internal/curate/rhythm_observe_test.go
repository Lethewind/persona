package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

type rhythmCountingHub struct {
	hubapi.None
	mu                sync.Mutex
	sessionsCalls     int
	itemsCalls        int
	interactionsCalls int
	todosCalls        int
	todoDecCalls      int
	aboutCalls        int
	memoriesCalls     int
	ledgerCalls       int
}

func (h *rhythmCountingHub) Sessions(context.Context, time.Time) ([]hubapi.Session, error) {
	h.mu.Lock()
	h.sessionsCalls++
	h.mu.Unlock()
	return nil, nil
}

func (h *rhythmCountingHub) Items(context.Context, string, string, hubapi.ItemsQuery) ([]hubapi.Item, error) {
	h.mu.Lock()
	h.itemsCalls++
	h.mu.Unlock()
	return nil, nil
}

func (h *rhythmCountingHub) Interactions(context.Context, hubapi.InteractionsQuery) ([]hubapi.Interaction, error) {
	h.mu.Lock()
	h.interactionsCalls++
	h.mu.Unlock()
	return nil, nil
}

func (h *rhythmCountingHub) Todos(context.Context, time.Time) ([]hubapi.Todo, error) {
	h.mu.Lock()
	h.todosCalls++
	h.mu.Unlock()
	return nil, nil
}

func (h *rhythmCountingHub) TodoDecisions(context.Context, string) ([]hubapi.Decision, error) {
	h.mu.Lock()
	h.todoDecCalls++
	h.mu.Unlock()
	return nil, nil
}

func (h *rhythmCountingHub) AboutMe(context.Context) (string, error) {
	h.mu.Lock()
	h.aboutCalls++
	h.mu.Unlock()
	return "", nil
}

func (h *rhythmCountingHub) Memories(context.Context, bool) ([]hubapi.MemoryFile, error) {
	h.mu.Lock()
	h.memoriesCalls++
	h.mu.Unlock()
	return nil, nil
}

func (h *rhythmCountingHub) Ledger(context.Context, hubapi.LedgerQuery) ([]hubapi.LedgerEntry, error) {
	h.mu.Lock()
	h.ledgerCalls++
	h.mu.Unlock()
	return nil, nil
}

func (h *rhythmCountingHub) totalCalls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessionsCalls + h.itemsCalls + h.interactionsCalls + h.todosCalls +
		h.todoDecCalls + h.aboutCalls + h.memoriesCalls + h.ledgerCalls
}

type rhythmCountingConvReader struct {
	mu        sync.Mutex
	convs     []convsrc.Conversation
	convCalls int
	msgCalls  int
}

func (r *rhythmCountingConvReader) Conversations(context.Context, time.Time, time.Time) ([]convsrc.Conversation, error) {
	r.mu.Lock()
	r.convCalls++
	out := slices.Clone(r.convs)
	r.mu.Unlock()
	return out, nil
}

func (r *rhythmCountingConvReader) Messages(context.Context, string, time.Time, time.Time) ([]convsrc.Turn, error) {
	r.mu.Lock()
	r.msgCalls++
	r.mu.Unlock()
	return nil, nil
}

type rhythmCountingKB struct {
	mu      sync.Mutex
	owner   wire.KBOwner
	entries []wire.KBEntry
	details map[string]wire.KBDetail               // "<kind>/<id>" -> detail
	getErr  map[string]error                       // "<kind>/<id>" -> injected error
	days    map[string]map[string]wire.KBDayResult // chatID -> day -> result

	onDay func(ctx context.Context, chat, day string) error

	recentCalls         int
	recentForKindsCalls int
	recentKindsArgs     [][]string
	listCalls           map[string]int
	getCalls            map[string]int // "<kind>/<id>" -> count
	getByKind           map[string]int // kind -> count
	dayCallsByChat      map[string]int
	dayCallsByDay       map[string]int
}

func newRhythmFixtureKB() *rhythmCountingKB {
	at := func(day string, hh, mm int) time.Time {
		t, _ := time.ParseInLocation("2006-01-02 15:04", fmt.Sprintf("%s %02d:%02d", day, hh, mm), time.UTC)
		return t
	}
	mustMeta := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}

	k := &rhythmCountingKB{
		owner: wire.KBOwner{Name: "Owner Example"},
		details: map[string]wire.KBDetail{
			"people/p-alice": {
				Kind: "people", ID: "p-alice",
				Meta: mustMeta(map[string]any{"id": "p-alice", "name": "Alice Sample"}),
			},
			"people/p-bob": {
				Kind: "people", ID: "p-bob",
				Meta: mustMeta(map[string]any{"id": "p-bob", "name": "Bob Sample"}),
			},
			"people/p-group-only": {
				Kind: "people", ID: "p-group-only",
				Meta: mustMeta(map[string]any{"id": "p-group-only", "name": "Charlie Teammate"}),
			},
			"chats/dm-alice": {
				Kind: "chats", ID: "dm-alice",
				Meta: mustMeta(map[string]any{
					"id": "dm-alice", "source": "lark", "kind": "dm", "name": "Alice Sample",
					"people": []string{"p-alice"},
				}),
			},
			"chats/dm-bob": {
				Kind: "chats", ID: "dm-bob",
				Meta: mustMeta(map[string]any{
					"id": "dm-bob", "source": "wechat", "kind": "dm", "name": "Bob Sample",
					"people": []string{"p-bob"},
				}),
			},
			"chats/group-quiet": {
				Kind: "chats", ID: "group-quiet",
				Meta: mustMeta(map[string]any{
					"id": "group-quiet", "source": "lark", "kind": "group", "name": "Ops Quiet Group",
					"people": []string{"p-group-only"},
				}),
			},
			"chats/group-active": {
				Kind: "chats", ID: "group-active",
				Meta: mustMeta(map[string]any{
					"id": "group-active", "source": "lark", "kind": "group", "name": "Project Active Group",
					"people": []string{"p-alice", "p-group-only"},
				}),
			},
			"chats/" + convsrc.Prefix + "assistant-direct": {
				Kind: "chats", ID: convsrc.Prefix + "assistant-direct",
				Meta: mustMeta(map[string]any{
					"id": convsrc.Prefix + "assistant-direct", "source": "persona", "kind": "assistant", "name": "Assistant Direct",
				}),
			},
			"docs/doc-1": {
				Kind: "docs", ID: "doc-1", Summary: "Weekly design doc",
				Meta: mustMeta(map[string]any{"id": "doc-1", "name": "Design Doc"}),
			},
			"recordings/rec-1": {
				Kind: "recordings", ID: "rec-1", Summary: "Standup summary",
				Meta: mustMeta(map[string]any{"id": "rec-1", "name": "Standup"}),
			},
		},
		getErr: map[string]error{
			"chats/dm-refused": kbsrc.ErrReadRefused,
		},
		days: map[string]map[string]wire.KBDayResult{
			"dm-alice": {
				"2026-11-01": {
					Day: "2026-11-01",
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "09:00 Alice Sample: ready to review the rollout checklist?"},
						{N: 2, Text: "09:15 " + norm.Me + ": yes, reviewing it now"},
						{N: 3, Text: "09:20 " + norm.Me + ": retracted draft", RecalledAt: at("2026-11-01", 9, 21)},
						{N: 4, Text: "09:25 " + norm.Me + ": auto-sent reminder", SentBy: "assistant"},
						{N: 5, Text: "09:35 Alice Sample: sounds good"},
					},
				},
				"2026-11-03": {
					Day: "2026-11-03",
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "10:00 " + norm.Me + ": can we ship patch two today?"},
						{N: 2, Text: "10:12 Alice Sample: yes, tests are green"},
					},
				},
				"2026-11-05": {
					Day: "2026-11-05",
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "14:00 Alice Sample: weekly sync notes uploaded"},
						{N: 2, Text: "14:25 " + norm.Me + ": thanks, reading now"},
					},
				},
				"2026-11-07": {
					Day: "2026-11-07",
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "16:00 " + norm.Me + ": wrapping up the sprint"},
						{N: 2, Text: "16:08 Alice Sample: great, have a good weekend"},
					},
				},
			},
			"dm-bob": {
				"2026-11-01": {
					Day: "2026-11-01",
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "11:00 Bob Sample: quick check on staging"},
						{N: 2, Text: "11:05 " + norm.Me + ": staging looks healthy"},
					},
				},
				"2026-11-03": {
					Day: "2026-11-03",
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "10:30 " + norm.Me + ": thanks for the benchmark"},
						{N: 2, Text: "10:45 Bob Sample: happy to help"},
					},
				},
			},
			"group-quiet":  {},
			"group-active": {},
		},
		entries: []wire.KBEntry{
			{Kind: "chats", ID: "dm-alice", Name: "Alice Sample", Source: "lark", Updated: at("2026-11-07", 16, 10)},
			{Kind: "chats", ID: "dm-bob", Name: "Bob Sample", Source: "wechat", Updated: at("2026-11-03", 11, 0)},
			{Kind: "chats", ID: "dm-refused", Name: "Private DM", Source: "lark", Updated: at("2026-11-07", 12, 0)},
			{Kind: "chats", ID: "group-quiet", Name: "Ops Quiet Group", Source: "lark", Updated: at("2026-11-07", 18, 0)},
			{Kind: "chats", ID: "group-active", Name: "Project Active Group", Source: "lark", Updated: at("2026-11-07", 17, 0)},
			{Kind: "chats", ID: convsrc.Prefix + "assistant-direct", Name: "Assistant Direct", Source: "persona", Updated: at("2026-11-07", 19, 0)},
			{Kind: "docs", ID: "doc-1", Name: "Design Doc", Updated: at("2026-11-05", 10, 0)},
			{Kind: "recordings", ID: "rec-1", Name: "Standup", Updated: at("2026-11-06", 10, 0)},
		},
		listCalls:      map[string]int{},
		getCalls:       map[string]int{},
		getByKind:      map[string]int{},
		dayCallsByChat: map[string]int{},
		dayCallsByDay:  map[string]int{},
	}

	// Build a 30-day Prev chain for group-quiet where the owner never speaks,
	// reproducing the recursive ownerLast RPC storm of the legacy full-scan path.
	prev := ""
	for d := "2026-10-08"; d <= "2026-11-07"; d = addDays(d, 1) {
		k.days["group-quiet"][d] = wire.KBDayResult{
			Day:  d,
			Prev: prev,
			Messages: []wire.KBDayMessage{
				{N: 1, Text: "09:30 Charlie Teammate: status ping " + d},
			},
		}
		prev = d
	}
	for d := "2026-11-01"; d <= "2026-11-07"; d = addDays(d, 1) {
		k.days["group-active"][d] = wire.KBDayResult{
			Day: d,
			Messages: []wire.KBDayMessage{
				{N: 1, Text: "15:00 Alice Sample: daily update " + d},
				{N: 2, Text: "15:10 " + norm.Me + ": acknowledged"},
			},
		}
	}
	return k
}

func (k *rhythmCountingKB) List(_ context.Context, kind string) ([]wire.KBEntry, error) {
	k.mu.Lock()
	k.listCalls[kind]++
	var out []wire.KBEntry
	for _, e := range k.entries {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	k.mu.Unlock()
	return out, nil
}

func (k *rhythmCountingKB) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	if err := ctx.Err(); err != nil {
		return wire.KBDetail{}, err
	}
	key := kind + "/" + id
	k.mu.Lock()
	k.getCalls[key]++
	k.getByKind[kind]++
	err := k.getErr[key]
	d, ok := k.details[key]
	k.mu.Unlock()
	if err != nil {
		return wire.KBDetail{}, err
	}
	if !ok {
		return wire.KBDetail{}, kbsrc.ErrNotFound
	}
	return d, nil
}

func (k *rhythmCountingKB) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	if k.onDay != nil {
		if err := k.onDay(ctx, chat, day); err != nil {
			return wire.KBDayResult{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return wire.KBDayResult{}, err
	}
	k.mu.Lock()
	k.dayCallsByChat[chat]++
	k.dayCallsByDay[day]++
	r, ok := k.days[chat][day]
	k.mu.Unlock()
	if !ok {
		return wire.KBDayResult{}, kbsrc.ErrNotFound
	}
	return r, nil
}

func (k *rhythmCountingKB) Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	k.recentCalls++
	out := k.filterEntriesLocked(since, until, nil)
	k.mu.Unlock()
	return out, nil
}

func (k *rhythmCountingKB) RecentForKinds(ctx context.Context, since, until time.Time, kinds []string) ([]wire.KBEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	k.recentForKindsCalls++
	k.recentKindsArgs = append(k.recentKindsArgs, slices.Clone(kinds))
	out := k.filterEntriesLocked(since, until, kinds)
	k.mu.Unlock()
	return out, nil
}

func (k *rhythmCountingKB) filterEntriesLocked(since, until time.Time, kinds []string) []wire.KBEntry {
	var out []wire.KBEntry
	for _, e := range k.entries {
		if len(kinds) > 0 && !slices.Contains(kinds, e.Kind) {
			continue
		}
		if !since.IsZero() && e.Updated.Before(since) {
			continue
		}
		if !until.IsZero() && !e.Updated.Before(until) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (k *rhythmCountingKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return map[string]json.RawMessage{}, nil
}

func (k *rhythmCountingKB) Owner(ctx context.Context) (wire.KBOwner, error) {
	if err := ctx.Err(); err != nil {
		return wire.KBOwner{}, err
	}
	return k.owner, nil
}

func newRhythmTestCurator(t *testing.T, dir string, kb *rhythmCountingKB) (*Curator, *rhythmCountingHub, *rhythmCountingConvReader) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	conv := &rhythmCountingConvReader{
		convs: []convsrc.Conversation{
			{ID: "conv-session-1", Title: "Assistant Planning", Updated: time.Date(2026, 11, 7, 15, 0, 0, 0, time.UTC)},
		},
	}
	hub := &rhythmCountingHub{}
	wrapped := srcs.With(convsrc.With(kb, conv, time.UTC), hub, time.UTC)
	c := &Curator{
		Src: wrapped,
		St:  st,
		Cfg: Defaults(),
		Loc: time.UTC,
		Now: func() time.Time { return time.Date(2026, 11, 7, 22, 0, 0, 0, time.UTC) },
	}
	return c, hub, conv
}

func TestObserveRhythmUnlockedDMOnlyAndEquivalentToLegacy(t *testing.T) {
	// 1. Run the new DM-only path across a 7-day window (2026-11-01..2026-11-07).
	newDir := t.TempDir()
	newKB := newRhythmFixtureKB()
	cNew, newHub, newConv := newRhythmTestCurator(t, newDir, newKB)
	cNew.St.S.Cursors[rhythmCursor] = "2026-10-31"

	if err := cNew.observeRhythmUnlocked(context.Background(), "2026-11-07", nil); err != nil {
		t.Fatalf("observeRhythmUnlocked: %v", err)
	}

	// Non-chat sources must receive zero RPCs.
	if got := newHub.totalCalls(); got != 0 {
		t.Fatalf("non-chat hub source RPCs = %d (sessions=%d asks=%d todos=%d about=%d mem=%d ledger=%d), want 0",
			got, newHub.sessionsCalls, newHub.interactionsCalls, newHub.todosCalls,
			newHub.aboutCalls, newHub.memoriesCalls, newHub.ledgerCalls)
	}
	if newConv.convCalls != 0 || newConv.msgCalls != 0 {
		t.Fatalf("assistant conversation RPCs = (convs=%d, msgs=%d), want (0, 0)", newConv.convCalls, newConv.msgCalls)
	}
	if newKB.recentCalls != 0 {
		t.Fatalf("unfiltered KB.Recent calls = %d, want 0", newKB.recentCalls)
	}
	if newKB.recentForKindsCalls != 1 || !slices.Equal(newKB.recentKindsArgs[0], []string{"chats"}) {
		t.Fatalf("KB.RecentForKinds calls = %d args=%v, want 1 call with [chats]", newKB.recentForKindsCalls, newKB.recentKindsArgs)
	}
	if newKB.listCalls["recordings"] != 0 {
		t.Fatalf("KB.List(recordings) calls = %d, want 0", newKB.listCalls["recordings"])
	}
	for kind, n := range newKB.getByKind {
		if kind != "chats" && kind != "people" {
			t.Fatalf("unexpected KB.Get for non-chat kind %q: %d calls", kind, n)
		}
	}

	// Group chats must receive zero Day / ownerLast / attribute RPCs.
	if n := newKB.dayCallsByChat["group-quiet"]; n != 0 {
		t.Fatalf("group-quiet Day/ownerLast RPCs = %d, want 0", n)
	}
	if n := newKB.dayCallsByChat["group-active"]; n != 0 {
		t.Fatalf("group-active Day RPCs = %d, want 0", n)
	}
	if n := newKB.getCalls["people/p-group-only"]; n != 0 {
		t.Fatalf("group-only member attribute Get(people/p-group-only) = %d, want 0", n)
	}

	// Assistant chat entries must be excluded before Get and Day.
	if n := newKB.getCalls["chats/"+convsrc.Prefix+"assistant-direct"]; n != 0 {
		t.Fatalf("assistant chat Get calls = %d, want 0", n)
	}
	if n := newKB.dayCallsByChat[convsrc.Prefix+"assistant-direct"]; n != 0 {
		t.Fatalf("assistant chat Day calls = %d, want 0", n)
	}

	// Every chat must be fetched by Get("chats", id) at most once across all 7 days.
	for _, id := range []string{"dm-alice", "dm-bob", "dm-refused", "group-quiet", "group-active"} {
		if n := newKB.getCalls["chats/"+id]; n > 1 {
			t.Fatalf("Get(chats/%s) = %d across 7 days, want <= 1", id, n)
		}
	}
	// dm-bob stopped updating on 2026-11-03, so it must only be queried on days 1..3.
	if n := newKB.dayCallsByChat["dm-bob"]; n != 3 {
		t.Fatalf("dm-bob Day calls = %d, want 3 (only days <= Updated)", n)
	}

	// 2. Run the legacy full-scan path on an identical fixture and verify 100% equivalence.
	oldDir := t.TempDir()
	oldKB := newRhythmFixtureKB()
	cOld, oldHub, oldConv := newRhythmTestCurator(t, oldDir, oldKB)
	cOld.St.S.Cursors[rhythmCursor] = "2026-10-31"
	cOld.St.Lock()
	cOld.observeRhythm(context.Background(), "2026-11-07")
	cOld.St.Unlock()

	// Confirm the legacy path actually triggers the non-chat and group ownerLast RPC storm on this fixture.
	if oldHub.sessionsCalls == 0 || oldConv.convCalls == 0 || oldKB.dayCallsByChat["group-quiet"] <= 7 {
		t.Fatalf("fixture did not exercise legacy storm: hubSessions=%d convs=%d groupQuietDays=%d",
			oldHub.sessionsCalls, oldConv.convCalls, oldKB.dayCallsByChat["group-quiet"])
	}

	// Compare Rhythm output byte-for-byte with legacy path.
	if !reflect.DeepEqual(cNew.St.S.Rhythm, cOld.St.S.Rhythm) {
		gotJSON, _ := json.Marshal(cNew.St.S.Rhythm)
		wantJSON, _ := json.Marshal(cOld.St.S.Rhythm)
		t.Fatalf("rhythm mismatch:\n got: %s\nwant: %s", gotJSON, wantJSON)
	}
	if len(cNew.St.S.Rhythm) != 2 {
		t.Fatalf("expected rhythm for 2 DM contacts (alice, bob), got %d: %+v", len(cNew.St.S.Rhythm), cNew.St.S.Rhythm)
	}
	if got := cNew.St.S.Cursors[rhythmCursor]; got != "2026-11-07" {
		t.Fatalf("rhythm cursor = %q, want 2026-11-07", got)
	}

	// Confirm persisted state on disk matches after reopening.
	reopened, err := store.Open(newDir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if got := reopened.S.Cursors[rhythmCursor]; got != "2026-11-07" {
		t.Fatalf("persisted rhythm cursor = %q, want 2026-11-07", got)
	}
	if !reflect.DeepEqual(reopened.S.Rhythm, cOld.St.S.Rhythm) {
		gotJSON, _ := json.Marshal(reopened.S.Rhythm)
		wantJSON, _ := json.Marshal(cOld.St.S.Rhythm)
		t.Fatalf("persisted rhythm mismatch:\n got: %s\nwant: %s", gotJSON, wantJSON)
	}
}

func TestObserveRhythmUnlockedCancelPersistsCursorAndResumesZeroDup(t *testing.T) {
	// Baseline uninterrupted 7-day run for exact comparison.
	baseDir := t.TempDir()
	baseKB := newRhythmFixtureKB()
	cBase, _, _ := newRhythmTestCurator(t, baseDir, baseKB)
	cBase.St.S.Cursors[rhythmCursor] = "2026-10-31"
	if err := cBase.observeRhythmUnlocked(context.Background(), "2026-11-07", nil); err != nil {
		t.Fatalf("baseline observeRhythmUnlocked: %v", err)
	}

	// Interrupted run: cancel ctx when day 2026-11-04 is requested (after 2026-11-01..03 finished).
	dir := t.TempDir()
	kb1 := newRhythmFixtureKB()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	kb1.onDay = func(_ context.Context, _, day string) error {
		if day == "2026-11-04" {
			cancel()
			return context.Canceled
		}
		return nil
	}
	c1, hub1, conv1 := newRhythmTestCurator(t, dir, kb1)
	c1.St.S.Cursors[rhythmCursor] = "2026-10-31"
	if err := c1.St.Save(); err != nil {
		t.Fatalf("seed save: %v", err)
	}

	err := c1.observeRhythmUnlocked(ctx, "2026-11-07", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted observeRhythmUnlocked err = %v, want context.Canceled", err)
	}
	if hub1.totalCalls() != 0 || conv1.convCalls != 0 {
		t.Fatalf("interrupted pass queried non-chat sources: hub=%d convs=%d", hub1.totalCalls(), conv1.convCalls)
	}

	// Simulate process restart by reopening store from disk and verifying persisted cursor.
	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen after cancel: %v", err)
	}
	if got := reopened.S.Cursors[rhythmCursor]; got != "2026-11-03" {
		t.Fatalf("persisted cursor after cancel = %q, want 2026-11-03", got)
	}

	// Resume from persisted cursor on a fresh Curator and fresh counters.
	kb2 := newRhythmFixtureKB()
	c2, hub2, conv2 := newRhythmTestCurator(t, dir, kb2)
	if err := c2.observeRhythmUnlocked(context.Background(), "2026-11-07", nil); err != nil {
		t.Fatalf("resumed observeRhythmUnlocked: %v", err)
	}

	// Days 2026-11-01..2026-11-03 must NEVER be re-queried after restart.
	for _, doneDay := range []string{"2026-11-01", "2026-11-02", "2026-11-03"} {
		if n := kb2.dayCallsByDay[doneDay]; n != 0 {
			t.Fatalf("resumed pass re-queried already persisted day %s (%d calls), want 0", doneDay, n)
		}
	}
	if hub2.totalCalls() != 0 || conv2.convCalls != 0 || kb2.dayCallsByChat["group-quiet"] != 0 {
		t.Fatalf("resumed pass queried forbidden sources: hub=%d convs=%d groupQuiet=%d",
			hub2.totalCalls(), conv2.convCalls, kb2.dayCallsByChat["group-quiet"])
	}
	if got := c2.St.S.Cursors[rhythmCursor]; got != "2026-11-07" {
		t.Fatalf("final cursor after resume = %q, want 2026-11-07", got)
	}
	if !reflect.DeepEqual(c2.St.S.Rhythm, cBase.St.S.Rhythm) {
		gotJSON, _ := json.Marshal(c2.St.S.Rhythm)
		wantJSON, _ := json.Marshal(cBase.St.S.Rhythm)
		t.Fatalf("resumed rhythm mismatch vs uninterrupted baseline:\n got: %s\nwant: %s", gotJSON, wantJSON)
	}
}

func TestObserveRhythmUnlockedRunWeeklyCancelAndResume(t *testing.T) {
	// Baseline uninterrupted 7-day rhythm for 2026-W45 (2026-11-02..2026-11-08) starting after 2026-10-31.
	baseDir := t.TempDir()
	baseKB := newRhythmFixtureKB()
	cBase, _, _ := newRhythmTestCurator(t, baseDir, baseKB)
	cBase.St.S.Cursors[rhythmCursor] = "2026-10-31"
	if err := cBase.observeRhythmUnlocked(context.Background(), "2026-11-08", nil); err != nil {
		t.Fatalf("baseline observeRhythmUnlocked: %v", err)
	}

	dir := t.TempDir()
	kb1 := newRhythmFixtureKB()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	kb1.onDay = func(_ context.Context, _, day string) error {
		if day == "2026-11-04" {
			cancel()
			return context.Canceled
		}
		return nil
	}
	c1, hub1, conv1 := newRhythmTestCurator(t, dir, kb1)
	c1.St.S.Cursors[rhythmCursor] = "2026-10-31"
	if err := c1.St.Save(); err != nil {
		t.Fatalf("seed save: %v", err)
	}

	// Pre-mark S01..S09 completed so RunWeekly enters S10_weekly_people directly.
	seedCP := &WeeklyCheckpoint{
		Version: WeeklyCheckpointVersion,
		Week:    "2026-W45",
		RunID:   "weekly-2026-W45-seed",
		Stage:   StageS09HealthPropose,
		CompletedStages: []string{
			StageS01ItemsAge,
			StageS02Consolidate,
			StageS03MergeClasses,
			StageS04LiftAbstracts,
			StageS05ReviewImpact,
			StageS06ItemsConsolidate,
			StageS07GraphAge,
			StageS08Reconcile,
			StageS09HealthPropose,
		},
		Counts: map[string]int{},
	}
	if err := SaveWeeklyCheckpoint(dir, seedCP); err != nil {
		t.Fatalf("SaveWeeklyCheckpoint: %v", err)
	}

	if _, err := c1.RunWeekly(ctx, "2026-W45", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunWeekly cancel err = %v, want context.Canceled", err)
	}
	if hub1.totalCalls() != 0 || conv1.convCalls != 0 || kb1.dayCallsByChat["group-quiet"] != 0 {
		t.Fatalf("RunWeekly S10 queried forbidden sources: hub=%d convs=%d groupQuiet=%d",
			hub1.totalCalls(), conv1.convCalls, kb1.dayCallsByChat["group-quiet"])
	}

	// Verify both state.json cursor and weekly-checkpoint.json persisted cleanly.
	cp, err := LoadWeeklyCheckpoint(dir)
	if err != nil || cp == nil {
		t.Fatalf("LoadWeeklyCheckpoint after cancel: cp=%v err=%v", cp, err)
	}
	if cp.Stage != StageS10WeeklyPeople || cp.HasCompleted(StageS10WeeklyPeople) {
		t.Fatalf("unexpected checkpoint state after S10 cancel: stage=%q completed=%v", cp.Stage, cp.CompletedStages)
	}
	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen store after RunWeekly cancel: %v", err)
	}
	if got := reopened.S.Cursors[rhythmCursor]; got != "2026-11-03" {
		t.Fatalf("persisted cursor after RunWeekly cancel = %q, want 2026-11-03", got)
	}

	// Resume RunWeekly from disk on a fresh Curator.
	kb2 := newRhythmFixtureKB()
	c2, hub2, conv2 := newRhythmTestCurator(t, dir, kb2)
	if _, err := c2.RunWeekly(context.Background(), "2026-W45", false); err != nil {
		t.Fatalf("resumed RunWeekly: %v", err)
	}
	for _, doneDay := range []string{"2026-11-01", "2026-11-02", "2026-11-03"} {
		if n := kb2.dayCallsByDay[doneDay]; n != 0 {
			t.Fatalf("resumed RunWeekly re-queried already persisted day %s (%d calls), want 0", doneDay, n)
		}
	}
	if hub2.totalCalls() != 0 || conv2.convCalls != 0 || kb2.dayCallsByChat["group-quiet"] != 0 {
		t.Fatalf("resumed RunWeekly queried forbidden sources: hub=%d convs=%d groupQuiet=%d",
			hub2.totalCalls(), conv2.convCalls, kb2.dayCallsByChat["group-quiet"])
	}
	if got := c2.St.S.Cursors[rhythmCursor]; got != "2026-11-08" {
		t.Fatalf("final RunWeekly cursor = %q, want 2026-11-08", got)
	}
	if !reflect.DeepEqual(c2.St.S.Rhythm, cBase.St.S.Rhythm) {
		gotJSON, _ := json.Marshal(c2.St.S.Rhythm)
		wantJSON, _ := json.Marshal(cBase.St.S.Rhythm)
		t.Fatalf("resumed RunWeekly rhythm mismatch:\n got: %s\nwant: %s", gotJSON, wantJSON)
	}
}

func TestObserveRhythmUnlockedPeriodicCommitAndNoLockAcrossRPC(t *testing.T) {
	dir := t.TempDir()
	kb := newRhythmFixtureKB()
	// Extend dm-alice Updated through 2026-11-10 so day 8 (2026-11-08) issues a Day RPC.
	for i := range kb.entries {
		if kb.entries[i].ID == "dm-alice" {
			kb.entries[i].Updated = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
		}
	}
	c, _, _ := newRhythmTestCurator(t, dir, kb)
	c.St.S.Cursors[rhythmCursor] = "2026-10-31"

	var (
		checkedDay8   bool
		day8DiskCur   string
		lockHeldOnRPC bool
	)
	kb.onDay = func(_ context.Context, _, day string) error {
		if !c.St.TryLock() {
			lockHeldOnRPC = true
		} else {
			c.St.Unlock()
		}
		if day == "2026-11-08" && !checkedDay8 {
			checkedDay8 = true
			if disk, err := store.Open(dir); err == nil {
				day8DiskCur = disk.S.Cursors[rhythmCursor]
			}
		}
		return nil
	}

	if err := c.observeRhythmUnlocked(context.Background(), "2026-11-10", nil); err != nil {
		t.Fatalf("observeRhythmUnlocked: %v", err)
	}
	if lockHeldOnRPC {
		t.Fatal("c.St.Lock() was held during KB Day RPC")
	}
	if !checkedDay8 {
		t.Fatal("expected Day RPC on 2026-11-08")
	}
	if day8DiskCur != "2026-11-07" {
		t.Fatalf("mid-run persisted cursor before day 8 = %q, want 2026-11-07 (after rhythmCommitEvery=7 days)", day8DiskCur)
	}
	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen final store: %v", err)
	}
	if got := reopened.S.Cursors[rhythmCursor]; got != "2026-11-10" {
		t.Fatalf("final persisted cursor = %q, want 2026-11-10", got)
	}
}
