package conversationhistory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

func testRow(id string, at time.Time, mutate func(*historywire.Row)) historywire.Row {
	var r historywire.Row
	r.Session.SessionID = id
	r.Session.UpdatedAt = at
	if mutate != nil {
		mutate(&r)
	}
	return r
}

func TestNeedsScan(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-2 * 24 * time.Hour)
	old := now.Add(-30 * 24 * time.Hour)
	if NeedsScan(recent, false, now) {
		t.Fatal("a recent non-archived request must stay on the live list path")
	}
	if !NeedsScan(old, false, now) {
		t.Fatal("a since older than the 7-day live window must scan history")
	}
	if !NeedsScan(recent, true, now) {
		t.Fatal("include_archived must scan history even for a recent window (Codex archived_sessions)")
	}
}

func pageOptions(since, until time.Time, limit, offset int) Options {
	return Options{since: since, until: until, limit: limit, offset: offset}
}

func TestPageMapsFiltersSortsAndPages(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	started := now.Add(-40 * 24 * time.Hour)
	list := []proto.Session{
		{SessionID: "new", Title: "New chat", Cwd: "/w/app", UpdatedAt: now.Add(-1 * time.Hour), Origin: "task"},
		{SessionID: "old", Title: "Old chat", Cwd: "/w/assistant", UpdatedAt: now.Add(-30 * 24 * time.Hour)},
		{SessionID: "before-since", Title: "Before", UpdatedAt: now.Add(-60 * 24 * time.Hour)},
		{SessionID: "no-title", Cwd: "/w/assistant", UpdatedAt: now.Add(-2 * time.Hour)},
	}
	opts := pageOptions(now.Add(-45*24*time.Hour), now, 2, 0)
	opts.main = "new"
	opts.origins = func(id string) (string, bool) {
		if id == "old" {
			return "spawned", true
		}
		return "", false
	}
	opts.startedAt = func(id string) (time.Time, bool) {
		if id == "old" {
			return started, true
		}
		return time.Time{}, false
	}

	first := Page(opts, list)
	if first.Total != 3 { // new, no-title, old; before-since filtered
		t.Fatalf("total = %d, want 3", first.Total)
	}
	if len(first.Items) != 2 {
		t.Fatalf("page size = %d, want 2", len(first.Items))
	}
	if first.Items[0].ID != "new" || first.Items[1].ID != "no-title" {
		t.Fatalf("newest-first order = %+v", first.Items)
	}
	if !first.Items[0].Main {
		t.Error("the main conversation is flagged")
	}
	if first.NextOffset == nil || *first.NextOffset != 2 {
		t.Fatalf("first page next offset = %v, want 2", first.NextOffset)
	}

	fullOpts := opts
	fullOpts.limit, fullOpts.offset = 50, 0
	full := Page(fullOpts, list)
	var oldArchived *bool
	for _, it := range full.Items {
		if it.ID == "old" {
			if it.Origin != "spawned" {
				t.Errorf("origin overlay = %q, want spawned", it.Origin)
			}
			if it.Started == nil || !it.Started.Equal(started) {
				t.Errorf("started = %v, want %v", it.Started, started)
			}
			if it.Title != "Old chat" {
				t.Errorf("title = %q", it.Title)
			}
			a := it.Archived
			oldArchived = &a
		}
		if it.ID == "no-title" && it.Title != "" {
			t.Errorf("a title equal to the directory base is hidden: %q", it.Title)
		}
		if it.Origin == "" {
			t.Errorf("origin must default to %q for %s", DefaultOrigin, it.ID)
		}
	}
	if oldArchived == nil {
		t.Fatal("old conversation missing from the full page")
	}
	if full.NextOffset != nil {
		t.Fatalf("a full page must not report next offset: %d", *full.NextOffset)
	}

	page2 := Page(pageOptions(now.Add(-45*24*time.Hour), now, 2, 2), list)
	if len(page2.Items) != 1 || page2.Items[0].ID != "old" {
		t.Fatalf("offset page = %+v, want [old]", page2.Items)
	}
	if page2.NextOffset != nil {
		t.Fatal("last offset page has no next offset")
	}
}

func TestPageUntilFiltersByStarted(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	list := []proto.Session{
		{SessionID: "started-before", UpdatedAt: now.Add(-1 * time.Hour)},
		{SessionID: "started-after", UpdatedAt: now.Add(-1 * time.Hour)},
		{SessionID: "started-unknown", UpdatedAt: now.Add(-1 * time.Hour)},
	}
	res := Page(Options{
		since: now.Add(-30 * 24 * time.Hour), until: now.Add(-10 * 24 * time.Hour), limit: 50,
		startedAt: func(id string) (time.Time, bool) {
			switch id {
			case "started-before":
				return now.Add(-20 * 24 * time.Hour), true
			case "started-after":
				return now.Add(-2 * 24 * time.Hour), true
			default:
				return time.Time{}, false
			}
		},
	}, list)
	var ids []string
	for _, it := range res.Items {
		ids = append(ids, it.ID)
	}
	// Equal UpdatedAt keeps the input stable order: started-before (started before `until`, kept),
	// started-after (started after `until`, dropped), started-unknown (kept).
	if len(ids) != 2 || ids[0] != "started-before" || ids[1] != "started-unknown" {
		t.Fatalf("until filter ids = %v", ids)
	}
}

func TestRunMergesHistoryDedupAndVisibility(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	since := now.Add(-30 * 24 * time.Hour)
	live := []proto.Session{
		{SessionID: "live-only", MachineID: "m1", Title: "Live", UpdatedAt: now.Add(-2 * time.Hour)},
		{SessionID: "dup", MachineID: "m1", Title: "Live decorated title", Archived: false, UpdatedAt: now.Add(-3 * time.Hour)},
	}
	historyRows := []historywire.Row{
		testRow("dup", now.Add(-4*time.Hour), func(r *historywire.Row) {
			r.Session.MachineID = "m1"
			r.Session.Title = "Disk title"
			r.Session.Archived = true
		}),
		testRow("old-archived", now.Add(-20*24*time.Hour), func(r *historywire.Row) {
			r.Session.MachineID = "m1"
			r.Session.Title = "Old archived"
			r.Session.Archived = true
		}),
		testRow("guest", now.Add(-20*24*time.Hour), func(r *historywire.Row) { r.Session.MachineID = "m1"; r.Session.Title = "Guest" }),
		testRow("hidden", now.Add(-20*24*time.Hour), func(r *historywire.Row) { r.Session.MachineID = "m1"; r.Session.Title = "Hidden" }),
	}
	call := func(ctx context.Context, machine, method string, params, out any) error {
		if method != "sessions.history" || machine != "m1" {
			t.Fatalf("unexpected call %s/%s", machine, method)
		}
		ans := out.(*historywire.Answer)
		ans.Rows = historyRows
		ans.Complete = true
		return nil
	}
	res := Run(context.Background(), Options{
		since: since, limit: 50, machines: []string{"m1"}, canonical: func(m string) string { return m },
		includeArchived: true,
		call:            call, now: func() time.Time { return now },
		isGuest: func(ctx context.Context, machine, id string) bool { return id == "guest" },
		hidden:  func(ctx context.Context, c proto.Session) bool { return c.SessionID == "hidden" },
	}, live)
	var got []string
	var dupTitle string
	var dupArchived bool
	for _, it := range res.Items {
		got = append(got, it.ID)
		if it.ID == "dup" {
			dupTitle = it.Title
			dupArchived = it.Archived
		}
	}
	for _, id := range got {
		if id == "guest" || id == "hidden" {
			t.Errorf("visibility filter leaked %s", id)
		}
	}
	if dupTitle != "Live decorated title" {
		t.Errorf("live row must win dedup, title = %q", dupTitle)
	}
	if dupArchived {
		t.Error("the live dup row's archive mark (false) must win over the history row's true")
	}
	if !containsID(got, "old-archived") {
		t.Errorf("old archived history conversation missing: %v", got)
	}
	if !containsID(got, "live-only") {
		t.Errorf("live-only conversation missing: %v", got)
	}
}

func TestRunSkipsHistoryForRecentNonArchived(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	called := false
	res := Run(context.Background(), Options{
		since: now.Add(-1 * 24 * time.Hour), limit: 50, machines: []string{"m1"},
		call: func(ctx context.Context, machine, method string, params, out any) error {
			called = true
			return nil
		},
		now: func() time.Time { return now },
	}, []proto.Session{{SessionID: "live", UpdatedAt: now.Add(-time.Hour)}})
	if called {
		t.Fatal("recent window without archived must not call the node history")
	}
	if len(res.Items) != 1 || res.Items[0].ID != "live" {
		t.Fatalf("live result = %+v", res.Items)
	}
}

func TestRunArchiveContractAndManagerMarks(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	since := now.Add(-30 * 24 * time.Hour)
	historyRows := []historywire.Row{
		// Node says archived (Codex archived_sessions).
		testRow("node-archived", now.Add(-20*24*time.Hour), func(r *historywire.Row) { r.Session.Archived = true }),
		// Node says not archived, but the manager ledger marks it (Persona archive of an old Claude/Agy chat).
		testRow("manager-archived", now.Add(-20*24*time.Hour), nil),
		// Ordinary old conversation.
		testRow("plain-old", now.Add(-20*24*time.Hour), nil),
	}
	call := func(ctx context.Context, machine, method string, params, out any) error {
		ans := out.(*historywire.Answer)
		ans.Rows = historyRows
		return nil
	}
	opts := Options{
		since: since, limit: 50, machines: []string{"m1"}, canonical: func(m string) string { return m },
		call: call, now: func() time.Time { return now },
		isArchived: func(id string) bool { return id == "manager-archived" },
	}

	// include_archived=false with an old since must not leak any archived history row.
	hidden := Run(context.Background(), opts, nil)
	var hiddenIDs []string
	for _, it := range hidden.Items {
		hiddenIDs = append(hiddenIDs, it.ID)
	}
	if containsID(hiddenIDs, "node-archived") || containsID(hiddenIDs, "manager-archived") {
		t.Fatalf("archived rows leaked with include_archived=false: %v", hiddenIDs)
	}
	if !containsID(hiddenIDs, "plain-old") {
		t.Fatalf("ordinary old row missing: %v", hiddenIDs)
	}

	// include_archived=true keeps both and inherits the manager archive mark on the wire.
	opts.includeArchived = true
	shown := Run(context.Background(), opts, nil)
	byID := map[string]bool{}
	for _, it := range shown.Items {
		byID[it.ID] = it.Archived
	}
	if !byID["node-archived"] {
		t.Error("node-archived must stay archived")
	}
	if !byID["manager-archived"] {
		t.Error("the manager IsArchived ledger mark must overlay the history row")
	}
}

func TestFindFromLiveAndHistoryWithVisibility(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	live := []proto.Session{{SessionID: "live-one", MachineID: "m1", Title: "Live", UpdatedAt: now.Add(-time.Hour)}}
	opts := Options{
		includeArchived: true, machines: []string{"m1"}, canonical: func(m string) string { return m },
		now: func() time.Time { return now },
	}
	// Live hit: no node call needed.
	opts.call = func(ctx context.Context, machine, method string, params, out any) error {
		t.Fatal("Find must not page history when the id is in the live list")
		return nil
	}
	c, err := Find(ctx, opts, live, "live-one")
	if err != nil || c == nil || c.MachineID != "m1" {
		t.Fatalf("live Find = %v, %v", c, err)
	}

	// History hit for an old archived Codex conversation.
	opts.call = func(ctx context.Context, machine, method string, params, out any) error {
		ans := out.(*historywire.Answer)
		ans.Rows = []historywire.Row{
			testRow("old-codex-arch", now.Add(-30*24*time.Hour), func(r *historywire.Row) {
				r.Session.MachineID = machine
				r.Session.Archived = true
			}),
			testRow("other", now.Add(-30*24*time.Hour), nil),
		}
		return nil
	}
	c, err = Find(ctx, opts, live, "old-codex-arch")
	if err != nil || c == nil {
		t.Fatalf("history Find = %v, %v", c, err)
	}
	if c.MachineID != "m1" || !c.Archived {
		t.Fatalf("found row wrong: %+v", c)
	}

	// Missing id → ErrNotFound.
	_, err = Find(ctx, opts, live, "does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing Find error = %v, want ErrNotFound", err)
	}

	// Guest row is refused even when history returns it.
	opts.isGuest = func(ctx context.Context, machine, id string) bool { return id == "guest-x" }
	opts.call = func(ctx context.Context, machine, method string, params, out any) error {
		ans := out.(*historywire.Answer)
		ans.Rows = []historywire.Row{testRow("guest-x", now.Add(-30*24*time.Hour), nil)}
		return nil
	}
	if _, err := Find(ctx, opts, nil, "guest-x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("guest Find error = %v, want ErrNotFound", err)
	}

	// Manager deletion ledger refuses the row.
	opts.isGuest = nil
	opts.isDeleted = func(ctx context.Context, machine, id string) bool { return id == "deleted-x" }
	opts.call = func(ctx context.Context, machine, method string, params, out any) error {
		ans := out.(*historywire.Answer)
		ans.Rows = []historywire.Row{testRow("deleted-x", now.Add(-30*24*time.Hour), nil)}
		return nil
	}
	if _, err := Find(ctx, opts, nil, "deleted-x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted Find error = %v, want ErrNotFound", err)
	}
}

func TestFetchMachinePagesWithCursorAndToleratesFailure(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var cursors []string
	call := func(ctx context.Context, machine, method string, params, out any) error {
		raw, _ := json.Marshal(params)
		var p struct {
			Cursor    string `json:"cursor"`
			Assistant bool   `json:"assistant"`
			Limit     int    `json:"limit"`
		}
		_ = json.Unmarshal(raw, &p)
		if !p.Assistant || p.Limit != historywire.MaxLimit {
			t.Errorf("history params wrong: %+v", p)
		}
		cursors = append(cursors, p.Cursor)
		ans := out.(*historywire.Answer)
		switch p.Cursor {
		case "":
			ans.Rows = []historywire.Row{testRow("a", now, nil)}
			ans.NextCursor = "page-2"
		case "page-2":
			ans.Rows = []historywire.Row{testRow("b", now, nil)}
			ans.NextCursor = ""
		default:
			t.Fatalf("unexpected cursor %q", p.Cursor)
		}
		return nil
	}
	rows, err := FetchMachine(ctx, call, "m1", now.Add(-30*24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Session.SessionID != "a" || rows[1].Session.SessionID != "b" {
		t.Fatalf("paged rows = %+v", rows)
	}
	if len(cursors) != 2 || cursors[0] != "" || cursors[1] != "page-2" {
		t.Fatalf("cursor sequence = %v", cursors)
	}

	wantErr := errors.New("node offline")
	if _, err := FetchMachine(ctx, func(context.Context, string, string, any, any) error {
		return wantErr
	}, "m1", now, now); !errors.Is(err, wantErr) {
		t.Fatalf("fetch error = %v, want %v", err, wantErr)
	}
}

func containsID(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func TestRunExcludesAssistantSubagents(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	call := func(_ context.Context, _ string, _ string, _ any, out any) error {
		ans := out.(*historywire.Answer)
		ans.Rows = []historywire.Row{
			testRow("agy2-legit", now.Add(-15*24*time.Hour), func(r *historywire.Row) {
				r.Session.Assistant = true
				r.Session.Title = "Legit old chat"
			}),
			testRow("agy2-sub-new", now.Add(-14*24*time.Hour), func(r *historywire.Row) {
				r.Session.Assistant = true
				r.Session.IsSubagent = true
				r.Session.ParentSessionID = "agy2-legit"
				r.Session.SetAgentIntroduced(true)
			}),
			testRow("agy2-sub-old", now.Add(-13*24*time.Hour), func(r *historywire.Row) {
				r.Session.Assistant = true
				r.Session.SetAgentIntroduced(true)
			}),
		}
		return nil
	}
	opts := NewOptions(false, []string{"m1"}, nil, call, func() time.Time { return now }).
		Read(now.Add(-30*24*time.Hour), now, 50, 0, "")
	res := Run(context.Background(), opts, nil)
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "agy2-legit" {
		t.Fatalf("Run leaked subagents from history scan: %+v", res.Items)
	}
}

// keeper is a durable copy of the conversations of book, holding those in stored (their latest message), and noting
// which it was asked for.
type keeper struct {
	book   []proto.Session
	stored map[string]time.Time
	asked  []string
}

func (k *keeper) Booked(context.Context) []proto.Session { return k.book }
func (k *keeper) Stored(_ context.Context, rows []proto.Session) []proto.Session {
	var out []proto.Session
	for _, c := range rows {
		k.asked = append(k.asked, c.SessionID)
		if at, ok := k.stored[c.SessionID]; ok {
			if c.UpdatedAt.IsZero() {
				c.UpdatedAt = at
			}
			out = append(out, c)
		}
	}
	return out
}

// A conversation whose transcript is gone from every computer answers from the durable copy (#28304).
func TestRunAndFindAnswerFromTheDurableCopy(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	days := func(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }
	k := &keeper{book: []proto.Session{
		{MachineID: "m1", SessionID: "gone-chat", Assistant: true, Title: "Gone"},
		{MachineID: "m1", SessionID: "on-disk", Assistant: true},
		{MachineID: "m1", SessionID: "never-copied", Assistant: true},
		{MachineID: "m1", SessionID: "deleted-chat", Assistant: true},
		{MachineID: "m1", SessionID: "too-old", Assistant: true, UpdatedAt: days(90)},
	}, stored: map[string]time.Time{"gone-chat": days(40), "on-disk": days(20), "deleted-chat": days(40), "too-old": days(90)}}
	call := func(_ context.Context, _, _ string, _, out any) error {
		out.(*historywire.Answer).Rows = []historywire.Row{testRow("on-disk", days(20), nil)}
		return nil
	}
	opts := NewOptions(false, []string{"m1"}, nil, call, func() time.Time { return now }).Ledgers(nil, nil, nil,
		func(_ context.Context, _, id string) bool { return id == "deleted-chat" }).Kept(k).Read(days(60), time.Time{}, 50, 0, "")
	var ids []string
	for _, it := range Run(ctx, opts, nil).Items {
		ids = append(ids, it.ID)
	}
	if len(ids) != 2 || ids[0] != "on-disk" || ids[1] != "gone-chat" {
		t.Fatalf("Run = %v, want the scan's on-disk and the copy's gone-chat", ids)
	}
	if containsID(k.asked, "on-disk") || containsID(k.asked, "too-old") {
		t.Fatalf("the copy was asked for %v: never for what the scan found or what was last active before the window", k.asked)
	}
	c, err := Find(ctx, opts, nil, "gone-chat")
	if err != nil || c.MachineID != "m1" || c.SessionID != "gone-chat" || !c.UpdatedAt.Equal(days(40)) {
		t.Fatalf("Find(gone-chat) = %+v, %v", c, err)
	}
	for _, id := range []string{"never-copied", "deleted-chat", "unknown"} {
		if _, err := Find(ctx, opts, nil, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Find(%s) = %v, want ErrNotFound", id, err)
		}
	}
	opts.kept = nil
	if _, err := Find(ctx, opts, nil, "gone-chat"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("without the copy Find(gone-chat) = %v, want ErrNotFound", err)
	}
}

func TestConversationReadRuntimePrefix(t *testing.T) {
	const id = "agy-abcdef12-1111-2222-3333-444444444444"
	chat := proto.Session{SessionID: id, Assistant: true}
	hidden := proto.Session{SessionID: "agy-abcdef12-private", Assistant: true, Space: "private"}
	lookup := func(prefix string, live []proto.Session, read bool) (proto.Session, error) {
		return Lookup([]string{"server"}, prefix, read, func(c proto.Session) bool { return c.Space == "" },
			func(string) ([]proto.Session, error) { return live, nil },
			func(p string) []proto.Session {
				if strings.HasPrefix(id, p) {
					return []proto.Session{chat}
				}
				return nil
			}, func(m string) string { return m }, func(rows []proto.Session) []proto.Session { return rows })
	}
	for _, prefix := range []string{"abcdef12", "agy-abcdef12", id} {
		for _, live := range [][]proto.Session{{chat, hidden}, nil} {
			if c, err := lookup(prefix, live, true); err != nil || c.SessionID != id {
				t.Fatalf("read %q: %q %v", prefix, c.SessionID, err)
			}
		}
	}
	if _, err := lookup("abcdef12", []proto.Session{chat, {SessionID: "abcdef12-another", Assistant: true}}, true); err == nil || !strings.Contains(err.Error(), "give more") {
		t.Fatalf("ambiguous prefix: %v", err)
	}
	if _, err := lookup("abcdef1", []proto.Session{chat}, true); err == nil {
		t.Fatal("accepted a short prefix")
	}
	if _, err := lookup("abcdef12", []proto.Session{chat}, false); err == nil {
		t.Fatal("accepted an alias for a write")
	}
}
