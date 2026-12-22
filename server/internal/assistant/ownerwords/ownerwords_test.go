package ownerwords_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/ownerwordstest"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func queue(t *testing.T) (ownerwords.Words, *ownerwordstest.Store) {
	t.Helper()
	st := &ownerwordstest.Store{}
	return ownerwords.New(ownerwordstest.Host{Database: st, Log: t.Logf}), st
}

// indexRows is what the chat search index keeps of a page (aisearch.IndexRows: searchtext.IndexText).
func indexRows(items []proto.Item) []db.SearchItemRow {
	var rows []db.SearchItemRow
	for _, it := range items {
		if text, ok := searchtext.IndexText(it); ok {
			rows = append(rows, db.SearchItemRow{Seq: it.Seq, ItemID: it.ID, Role: it.Role, TS: it.TS, Body: text})
		}
	}
	return rows
}

func evidence(t *testing.T, r db.OwnerUtteranceRow) map[string]any {
	t.Helper()
	var e map[string]any
	if err := json.Unmarshal(r.Evidence, &e); err != nil {
		t.Fatalf("evidence %s: %v", r.Evidence, err)
	}
	return e
}

// A page's lines join the queue by the index's own rule and the weekly review's: never a relay, a notice, a message
// Persona injected, a command, a reply, a line from before the retention or without a time; once each, however often
// the page is read; the conversation named once, and only when a line is kept.
// The same message read first as a runtime's live projection and then as its exported line (one client message id,
// two item ids) stays one line of the owner's, at its exported place.
func TestConversationLinesKeepOneLinePerClientMessage(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	read := func(id string) []proto.Item {
		return []proto.Item{{ID: id, Seq: 9, Role: "user", Kind: proto.KindText, Text: "Plan the trip.", TS: at, ClientMsgID: "c-9"}}
	}
	w, st := queue(t)
	c := proto.Session{MachineID: "server", SessionID: "main"}
	for _, id := range []string{"9@live#0", "9@exported#0", "9@exported#0"} {
		w.ConversationLines(context.Background(), c, func() string { return "Main" }, indexRows(read(id)), read(id), at.Add(-time.Hour))
	}
	if rows := st.Rows(); len(rows) != 1 || rows[0].ItemID != "9@exported#0" {
		t.Fatalf("want one line at the exported place, got %+v", rows)
	}
}

// A side chat copies its parent's earlier items without changing their ids. Only those copies are duplicates: a new
// question in each side and the same words in an unrelated conversation are messages in their own right.
func TestConversationLinesDropOnlyForkCopies(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	copied := proto.Item{ID: "old-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "go on", TS: at}
	fresh := func(id string) proto.Item {
		return proto.Item{ID: id, Seq: 2, Role: "user", Kind: proto.KindText, Text: "ok", TS: at.Add(time.Minute)}
	}
	w, st := queue(t)
	st.Lines = []db.SearchHitRow{{MachineID: "server", SessionID: "main", ItemID: "old-1"}}
	st.Origins = map[string]db.ConversationOrigin{
		"main": {Origin: "user"}, "side-a": {Origin: "aside", Ref: "main"},
		"side-b": {Origin: "aside", Ref: "main"}, "other": {Origin: "user"},
	}
	write := func(session, origin, parent string, items ...proto.Item) {
		t.Helper()
		c := proto.Session{MachineID: "server", SessionID: session, Origin: origin, OriginRef: parent}
		w.ConversationLines(context.Background(), c, func() string { return session }, indexRows(items), items, at.Add(-time.Hour))
	}
	write("main", "user", "", copied)
	write("side-a", "aside", "main", copied, fresh("new-a"))
	write("side-b", "aside", "main", copied, fresh("new-b"))
	write("other", "user", "", proto.Item{ID: "other-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "go on", TS: at})
	write("main", "user", "", copied)
	write("side-a", "aside", "main", copied, fresh("new-a"))
	rows := st.Rows()
	if len(rows) != 4 {
		t.Fatalf("fork history produced %d rows, want the original, two new questions and an independent line: %+v", len(rows), rows)
	}
	for session, item := range map[string]string{"main": "old-1", "side-a": "new-a", "side-b": "new-b", "other": "other-1"} {
		if !slices.ContainsFunc(rows, func(r db.OwnerUtteranceRow) bool { return r.SessionID == session && r.ItemID == item }) {
			t.Errorf("missing %s/%s: %+v", session, item, rows)
		}
	}
}

// Copy identity is the item's place in an ancestor, never a comparison of clocks. A record-only side's first question
// predates its origin on the hub but has a new item id; a copied item may carry exactly the origin's time.
func TestConversationLinesMatchForkCopiesByItem(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	w, st := queue(t)
	st.Lines = []db.SearchHitRow{{MachineID: "server", SessionID: "main", ItemID: "old-1"}}
	st.Origins = map[string]db.ConversationOrigin{
		"main": {Origin: "user"}, "fork": {Origin: "aside", Ref: "main", At: at},
		"record": {Origin: "aside", Ref: "main", At: at.Add(time.Hour)},
	}
	write := func(session string, item proto.Item) {
		t.Helper()
		c := proto.Session{MachineID: "server", SessionID: session, Origin: "aside", OriginRef: "main"}
		w.ConversationLines(context.Background(), c, func() string { return session }, indexRows([]proto.Item{item}), []proto.Item{item}, at.Add(-24*time.Hour))
	}
	write("fork", proto.Item{ID: "old-1", Role: "user", Kind: proto.KindText, Text: "go on", TS: at})
	write("record", proto.Item{ID: "record-1", Role: "user", Kind: proto.KindText, Text: "ok", TS: at.Add(-time.Minute)})
	if rows := st.Rows(); len(rows) != 1 || rows[0].SessionID != "record" || rows[0].ItemID != "record-1" {
		t.Fatalf("want only the record-only side's first question, got %+v", rows)
	}
}

// Positional ids are local to a transcript. A record-only side can independently get the same id as its parent for
// different words, while a real copy has both the same id and the same indexed body. Native ids need no text match.
func TestConversationLinesComparePositionalCopyText(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	if !proto.PositionalItemID("line1#0") || proto.PositionalItemID("native-1") {
		t.Fatal("the fixture does not exercise the intended id forms")
	}
	w, st := queue(t)
	st.Lines = []db.SearchHitRow{
		{MachineID: "server", SessionID: "root", ItemID: "line1#0", Body: "Parent question"},
		{MachineID: "server", SessionID: "root", ItemID: "native-1", Body: "Inherited native item"},
	}
	st.Origins = map[string]db.ConversationOrigin{
		"root": {Origin: "user"}, "record": {Origin: "aside", Ref: "root"}, "fork": {Origin: "aside", Ref: "root"},
	}
	write := func(session, item, text string) {
		t.Helper()
		it := proto.Item{ID: item, Role: "user", Kind: proto.KindText, Text: text, TS: at}
		c := proto.Session{MachineID: "server", SessionID: session, Origin: "aside", OriginRef: "root"}
		w.ConversationLines(context.Background(), c, func() string { return session }, indexRows([]proto.Item{it}), []proto.Item{it}, at.Add(-time.Hour))
	}
	write("record", "line1#0", "A different first question")
	write("fork", "line1#0", "Parent question")
	write("fork", "native-1", "Inherited native item")
	if rows := st.Rows(); len(rows) != 1 || rows[0].SessionID != "record" || rows[0].Text != "A different first question" {
		t.Fatalf("want only the record-only side's different question, got %+v", rows)
	}
}

func TestBackfillComparesPositionalCopyText(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	line := func(session, item, text string) db.SearchHitRow {
		return db.SearchHitRow{MachineID: "hub", SessionID: session, ItemID: item, Role: "user", TS: at, Body: text}
	}
	st := &ownerwordstest.Store{
		Lines: []db.SearchHitRow{
			line("root", "line1#0", "Parent question"), line("root", "native-1", "Inherited native item"),
			line("record", "line1#0", "A different first question"),
			line("fork", "line1#0", "Parent question"), line("fork", "native-1", "Inherited native item"),
		},
		Origins: map[string]db.ConversationOrigin{
			"root": {Origin: "user"}, "record": {Origin: "aside", Ref: "root"}, "fork": {Origin: "aside", Ref: "root"},
		},
	}
	if err := ownerwords.Backfill(context.Background(), st, at.Add(-time.Hour), at.Add(time.Hour), false, 0, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	rows := st.Rows()
	if len(rows) != 3 {
		t.Fatalf("want two roots and the record-only side's different question, got %+v", rows)
	}
	for _, r := range rows {
		if r.SessionID == "fork" {
			t.Fatalf("a copied item survived backfill: %+v", r)
		}
	}
	if !slices.ContainsFunc(rows, func(r db.OwnerUtteranceRow) bool {
		return r.SessionID == "record" && r.Text == "A different first question"
	}) {
		t.Fatalf("the record-only side's question was dropped: %+v", rows)
	}
}

// Multiple historical rows can share one positional item id. A differing body makes the match ambiguous in either row
// order, so both live indexing and backfill keep the side's own words.
func TestConversationLinesKeepAmbiguousPositionalCopies(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	origins := func() map[string]db.ConversationOrigin {
		return map[string]db.ConversationOrigin{"root": {Origin: "user"}, "side": {Origin: "aside", Ref: "root"}}
	}
	for _, reverse := range []bool{false, true} {
		name := "matching row first"
		if reverse {
			name = "matching row last"
		}
		t.Run(name, func(t *testing.T) {
			root := []db.SearchHitRow{
				{MachineID: "server", SessionID: "root", ItemID: "line1#0", Seq: 1, Role: "user", TS: at, Body: "Child question"},
				{MachineID: "server", SessionID: "root", ItemID: "line1#0", Seq: 2, Role: "user", TS: at, Body: "Different parent text"},
			}
			if reverse {
				root[0], root[1] = root[1], root[0]
			}
			w, live := queue(t)
			live.Lines, live.Origins = slices.Clone(root), origins()
			it := proto.Item{ID: "line1#0", Role: "user", Kind: proto.KindText, Text: "Child question", TS: at}
			c := proto.Session{MachineID: "server", SessionID: "side", Origin: "aside", OriginRef: "root"}
			w.ConversationLines(context.Background(), c, func() string { return "side" }, indexRows([]proto.Item{it}), []proto.Item{it}, at.Add(-time.Hour))
			if rows := live.Rows(); len(rows) != 1 || rows[0].SessionID != "side" {
				t.Fatalf("an ambiguous live match dropped the side's words: %+v", rows)
			}

			lines := append(slices.Clone(root), db.SearchHitRow{MachineID: "server", SessionID: "side", ItemID: "line1#0", Seq: 3, Role: "user", TS: at, Body: "Child question"})
			backfill := &ownerwordstest.Store{Lines: lines, Origins: origins()}
			if err := ownerwords.Backfill(context.Background(), backfill, at.Add(-time.Hour), at.Add(time.Hour), false, 0, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			rows := backfill.Rows()
			if len(rows) != 2 || !slices.ContainsFunc(rows, func(r db.OwnerUtteranceRow) bool { return r.SessionID == "side" && r.Text == "Child question" }) {
				t.Fatalf("an ambiguous backfill match dropped the side's words: %+v", rows)
			}
		})
	}
}

// A grandchild can prove a copy from its root even when the intermediate side has not been indexed.
func TestConversationLinesFollowForkAncestors(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	w, st := queue(t)
	st.Lines = []db.SearchHitRow{{MachineID: "server", SessionID: "root", ItemID: "old-1"}}
	st.Origins = map[string]db.ConversationOrigin{
		"root": {Origin: "user"}, "side-b": {Origin: "aside", Ref: "root"}, "side-c": {Origin: "aside", Ref: "side-b"},
	}
	write := func(item proto.Item) {
		t.Helper()
		c := proto.Session{MachineID: "server", SessionID: "side-c", Origin: "aside", OriginRef: "side-b"}
		w.ConversationLines(context.Background(), c, func() string { return "side-c" }, indexRows([]proto.Item{item}), []proto.Item{item}, at.Add(-time.Hour))
	}
	write(proto.Item{ID: "old-1", Role: "user", Kind: proto.KindText, Text: "go on", TS: at})
	write(proto.Item{ID: "new-c", Role: "user", Kind: proto.KindText, Text: "ok", TS: at})
	if rows := st.Rows(); len(rows) != 1 || rows[0].ItemID != "new-c" {
		t.Fatalf("want only the grandchild's new question, got %+v", rows)
	}
}

// No origin, no indexed parent, a read error or a broken lineage is not proof that a line is a copy.
func TestConversationLinesKeepLinesWithoutCopyProof(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	side := db.ConversationOrigin{Origin: "aside", Ref: "main"}
	for _, tc := range []struct {
		name    string
		origins map[string]db.ConversationOrigin
		lines   []db.SearchHitRow
		readErr error
	}{
		{name: "missing origin"},
		{name: "parent not indexed", origins: map[string]db.ConversationOrigin{"side": side}},
		{name: "item read fails", origins: map[string]db.ConversationOrigin{"side": side}, readErr: errors.New("read failed"),
			lines: []db.SearchHitRow{{MachineID: "server", SessionID: "main", ItemID: "old-1"}}},
		{name: "lineage cycle", origins: map[string]db.ConversationOrigin{
			"side": {Origin: "aside", Ref: "other"}, "other": {Origin: "aside", Ref: "side"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, st := queue(t)
			st.Origins, st.Lines, st.ItemsError = tc.origins, tc.lines, tc.readErr
			item := proto.Item{ID: "old-1", Role: "user", Kind: proto.KindText, Text: "go on", TS: at}
			c := proto.Session{MachineID: "server", SessionID: "side", Origin: "aside", OriginRef: "main"}
			w.ConversationLines(context.Background(), c, func() string { return "side" }, indexRows([]proto.Item{item}), []proto.Item{item}, at.Add(-time.Hour))
			if rows := st.Rows(); len(rows) != 1 || rows[0].ItemID != "old-1" {
				t.Fatalf("a line without copy proof was dropped: %+v", rows)
			}
		})
	}
}

// Backfill applies the same fork rule when the parent and both of its copies are read in one window, and on a replay.
func TestBackfillDropsOnlyForkCopies(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	line := func(session, item, text string, offset time.Duration) db.SearchHitRow {
		return db.SearchHitRow{MachineID: "hub", SessionID: session, ItemID: item, Role: "user", TS: at.Add(offset), Body: text}
	}
	st := &ownerwordstest.Store{
		Lines: []db.SearchHitRow{
			line("main", "old-1", "go on", 0), line("side-a", "old-1", "go on", 0), line("side-b", "old-1", "go on", 0),
			line("side-c", "old-1", "go on", 0), line("side-a", "new-a", "ok", time.Minute),
			line("side-b", "new-b", "ok", time.Minute), line("other", "other-1", "go on", 0),
			line("record", "record-1", "first question", -time.Minute),
		},
		Origins: map[string]db.ConversationOrigin{
			"main": {Origin: "user"}, "side-a": {Origin: "aside", Ref: "main", At: at},
			"side-b": {Origin: "aside", Ref: "main", At: at}, "side-c": {Origin: "aside", Ref: "side-a", At: at},
			"other": {Origin: "user"}, "record": {Origin: "aside", Ref: "main", At: at},
		},
	}
	for range 2 {
		if err := ownerwords.Backfill(context.Background(), st, at.Add(-time.Hour), at.Add(time.Hour), false, 0, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}
	rows := st.Rows()
	if len(rows) != 5 {
		t.Fatalf("backfill stored %d rows, want the original, three new questions and an independent line: %+v", len(rows), rows)
	}
	for session, item := range map[string]string{"main": "old-1", "side-a": "new-a", "side-b": "new-b", "other": "other-1", "record": "record-1"} {
		if !slices.ContainsFunc(rows, func(r db.OwnerUtteranceRow) bool { return r.SessionID == session && r.ItemID == item }) {
			t.Errorf("missing %s/%s: %+v", session, item, rows)
		}
	}
}

func TestBackfillKeepsLinesWithoutCopyProof(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	st := &ownerwordstest.Store{
		Lines: []db.SearchHitRow{
			{MachineID: "hub", SessionID: "side", ItemID: "old-1", Role: "user", TS: at, Body: "go on"},
			{MachineID: "hub", SessionID: "unknown", ItemID: "old-2", Role: "user", TS: at, Body: "ok"},
		},
		Origins: map[string]db.ConversationOrigin{"side": {Origin: "aside", Ref: "absent"}},
	}
	if err := ownerwords.Backfill(context.Background(), st, at.Add(-time.Hour), at.Add(time.Hour), false, 0, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if rows := st.Rows(); len(rows) != 2 {
		t.Fatalf("lines without copy proof were dropped: %+v", rows)
	}
}

func TestConversationLinesKeepOnlyTheOwnersWords(t *testing.T) {
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	line := func(seq int, role, text string, extra ...func(*proto.Item)) proto.Item {
		it := proto.Item{ID: fmt.Sprintf("i%d", seq), Seq: seq, Role: role, Kind: proto.KindText, Text: text,
			TS: now.Add(time.Duration(seq-20) * time.Minute)}
		for _, e := range extra {
			e(&it)
		}
		return it
	}
	notice := prompts.MessageSourceText("The task is done.", &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"})
	relay := prompts.RenderRelay(prompts.Relay{FromID: "c1", FromTitle: "Research", Tool: "conversation_send", Hop: 1, MaxHops: 4, Text: "Read the result."})
	items := []proto.Item{
		line(1, "user", "Book the dentist for Friday.", func(it *proto.Item) { it.ClientMsgID = "c-1" }),
		line(2, "assistant", "Booked for Friday at nine."),
		line(3, "user", notice),
		line(4, "user", relay),
		line(5, "user", "Supervise it", func(it *proto.Item) {
			it.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise", Line: "check"}
		}),
		line(6, "user", "/compact"),
		line(7, "user", "Old words.", func(it *proto.Item) { it.TS = now.Add(-40 * 24 * time.Hour) }),
		line(8, "user", "No time.", func(it *proto.Item) { it.TS = time.Time{} }),
		line(9, "user", "The deploy key is token=abcd1234efgh5678, use it."),
	}
	w, st := queue(t)
	asked := 0
	title := func() string { asked++; return "Main" }
	c := proto.Session{MachineID: "server", SessionID: "main"}
	since := now.Add(-30 * 24 * time.Hour)
	w.ConversationLines(context.Background(), c, title, indexRows(items), items, since)
	w.ConversationLines(context.Background(), c, title, indexRows(items), items, since) // read again: a reindex
	rows := st.Rows()
	if len(rows) != 2 || asked != 2 {
		t.Fatalf("the queue holds %d lines (title asked %d times), want the owner's two: %+v", len(rows), asked, rows)
	}
	book, key := rows[0], rows[1]
	if book.ItemID != "i1" || book.MachineID != "server" || book.SessionID != "main" || book.Text != "Book the dentist for Friday." ||
		book.Channel != db.UtteranceChannelPersona || book.Source != db.UtteranceSourceOwnerApp || !book.At.Equal(now.Add(-19*time.Minute)) ||
		book.ConversationTitle != "Main" {
		t.Fatalf("the owner's line: %+v", book)
	}
	if e := evidence(t, book); e["rule"] != "chat_search_index" || e["client_msg_id"] != "c-1" || e["backfill"] != nil {
		t.Fatalf("its evidence: %v", e)
	}
	if key.ItemID != "i9" || strings.Contains(key.Text, "abcd1234efgh5678") || !strings.Contains(key.Text, "[REDACTED]") {
		t.Fatalf("a line with a secret was kept as %q", key.Text)
	}

	// A page with no line of the owner's asks for no title.
	asked = 0
	w.ConversationLines(context.Background(), c, title, indexRows(items[1:2]), items[1:2], since)
	if asked != 0 {
		t.Fatal("a page without the owner's words looked up the conversation's name")
	}

	// A conversation an extension opened holds the extension's words (#24949): its opening prompt, Lark /agent's
	// relayed messages. Nothing of it joins the queue, whichever way it says so.
	duty := []proto.Item{line(30, "user", "Example duty has an event: 2 accounts need to sign in again.")}
	st.Origins = map[string]db.ConversationOrigin{"booked": {Origin: "extension", Ext: "example-duty"}} // the index's list has no origin
	for _, opened := range []proto.Session{
		{MachineID: "server", SessionID: "booked"},
		{MachineID: "server", SessionID: "duty", Origin: "extension", OriginRef: "example-duty"},
		{MachineID: "server", SessionID: "lark", Origin: "lark_agent", OriginRef: "example-lark"},
		{MachineID: "server", SessionID: "opened", OpenedBy: "example-notes"},
	} {
		w.ConversationLines(context.Background(), opened, title, indexRows(duty), duty, since)
	}
	if got := len(st.Rows()); got != 2 {
		t.Fatalf("the queue holds %d lines after conversations extensions opened, want the owner's two", got)
	}

	// A guest that answers someone else holds that person's words or its opener's script (#25203): an extension's live
	// check a full device's token opened with guest tools has origin user and no opener, and still adds nothing. A
	// meeting's room is the owner's to ask in.
	st.Origins["check"], st.Origins["room"] = db.ConversationOrigin{Origin: "user"}, db.ConversationOrigin{Origin: "meeting"}
	st.Guests = map[string]string{"check": "", "teammate": "bot_group", "proxy": "bot_handoff", "room": "meeting"}
	ask := []proto.Item{line(31, "user", "Run one search with the example tool and reply only Done.")}
	for _, guest := range []string{"check", "teammate", "proxy"} {
		w.ConversationLines(context.Background(), proto.Session{MachineID: "server", SessionID: guest}, title, indexRows(ask), ask, since)
	}
	if got := len(st.Rows()); got != 2 {
		t.Fatalf("the queue holds %d lines after guests that answer someone else, want the owner's two", got)
	}
	w.ConversationLines(context.Background(), proto.Session{MachineID: "server", SessionID: "room", Origin: "meeting"}, title, indexRows(ask), ask, since)
	if got := st.Rows(); len(got) != 3 || got[2].SessionID != "room" {
		t.Fatalf("the owner's question in a meeting's room was not kept: %+v", got)
	}
}

// An app send joins the queue named by its client message id, else the hub's time, with the route and principal that
// prove it the owner's; what looks like a secret is masked, plain words are kept exactly as written, a long message is
// clipped; the same send twice is one line.
func TestAgentSendsAreNamedAndMasked(t *testing.T) {
	w, st := queue(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	send := func(text, id string, at time.Time) {
		w.AgentSend(ctx, utteranceadapt.Record{At: at, Machine: "mbp", Session: "a-1", Text: text, TabTitle: " fix-login ",
			Directory: "/work/app", ConversationTitle: "Fix the login"}, id)
	}
	plain := "订一下周五的牙医（上午），好吗？"
	send(plain, "c-1", at)
	send(plain, "c-1", at) // the hub reported it twice
	send("Use sk-abcdefghijklmnopqrstuvwxyz123456 for the call", "", at.Add(time.Minute))
	send(strings.Repeat("字", 8050), "c-3", at.Add(2*time.Minute))
	send("   ", "c-4", at)
	rows := st.Rows()
	if len(rows) != 3 {
		t.Fatalf("the queue holds %d lines, want 3: %+v", len(rows), rows)
	}
	first, secret, long := rows[0], rows[1], rows[2]
	if first.ItemID != "c-1" || first.Text != plain || first.TabTitle != "fix-login" || first.Directory != "/work/app" ||
		first.ConversationTitle != "Fix the login" || !first.At.Equal(at) {
		t.Fatalf("the app send: %+v", first)
	}
	if e := evidence(t, first); e["rule"] != "owner_input" || e["route"] != "app" || e["principal"] != "full_device" || e["client_msg_id"] != "c-1" {
		t.Fatalf("its evidence: %v", e)
	}
	if secret.ItemID != "at:"+at.Add(time.Minute).Format(time.RFC3339Nano) || strings.Contains(secret.Text, "sk-abcdefghij") ||
		!strings.Contains(secret.Text, "REDACTED") || evidence(t, secret)["client_msg_id"] != nil {
		t.Fatalf("a send without a client message id, with a secret: %+v", secret)
	}
	if n := len([]rune(long.Text)); n != 8000 {
		t.Fatalf("a long send kept %d characters", n)
	}
}

// Without a database the queue keeps nothing and says so to a reader.
func TestNoDatabaseKeepsNothing(t *testing.T) {
	w := ownerwords.New(ownerwordstest.Host{})
	w.AgentSend(context.Background(), utteranceadapt.Record{At: time.Now(), Machine: "mbp", Session: "a", Text: "x"}, "c")
	if err := w.DropConversation(context.Background(), "mbp", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Port().OwnerUtterances(context.Background(), modapi.OwnerUtteranceQuery{}); err == nil {
		t.Fatal("a queue without a database answered a reader")
	}
}

// The port reads a fixed window page by page, filters it, and records a triage, refusing one over the owner's
// correction and one for a line it does not have; a deleted conversation and the retention take lines out.
func TestPortPagesSortsAndForgets(t *testing.T) {
	w, st := queue(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for i, src := range []string{db.UtteranceSourceOwnerApp, db.UtteranceSourceOwnerApp, db.UtteranceSourceOwnerTyped} {
		if _, err := st.PutOwnerUtterance(ctx, db.OwnerUtteranceRow{At: at.Add(time.Duration(i) * time.Minute),
			Channel: db.UtteranceChannelPersona, MachineID: "hub", SessionID: "main", ItemID: string(rune('a' + i)), Text: "words",
			Source: src, Evidence: json.RawMessage(`{"rule":"chat_search_index"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	port := w.Port()
	window := modapi.OwnerUtteranceQuery{Since: at, Until: at.Add(time.Hour), Limit: 2}
	first, err := port.OwnerUtterances(ctx, window)
	if err != nil || len(first.Utterances) != 2 || first.Next == "" || first.Utterances[0].Item != "a" ||
		first.Utterances[0].Evidence.Rule != modapi.OwnerUtteranceRuleChatSearch {
		t.Fatalf("the first page: %+v, %v", first, err)
	}
	window.After = first.Next
	second, err := port.OwnerUtterances(ctx, window)
	if err != nil || len(second.Utterances) != 1 || second.Next != "" || second.Utterances[0].Item != "c" {
		t.Fatalf("the second page: %+v, %v", second, err)
	}
	typed, err := port.OwnerUtterances(ctx, modapi.OwnerUtteranceQuery{Since: at, Until: at.Add(time.Hour),
		Sources: []modapi.OwnerUtteranceSource{modapi.OwnerUtteranceSourceOwnerTyped}})
	if err != nil || len(typed.Utterances) != 1 || typed.Utterances[0].Item != "c" {
		t.Fatalf("the typed lines: %+v, %v", typed, err)
	}
	for name, q := range map[string]modapi.OwnerUtteranceQuery{
		"no window":   {},
		"a bad page":  {Since: at, Until: at.Add(time.Hour), After: "nonsense"},
		"a big limit": {Since: at, Until: at.Add(time.Hour), Limit: 1000},
	} {
		if _, err := port.OwnerUtterances(ctx, q); !errors.Is(err, modapi.ErrOwnerUtteranceInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}

	id := first.Utterances[0].ID
	if err := port.SortOwnerUtterance(ctx, modapi.OwnerUtteranceSort{ID: id, Verdict: modapi.OwnerUtteranceVerdictTask, Task: "t1",
		Reason: "the dentist task", Model: "triage-model", PromptVersion: 1}); err != nil {
		t.Fatal(err)
	}
	sorted, err := port.OwnerUtterances(ctx, modapi.OwnerUtteranceQuery{Since: at, Until: at.Add(time.Hour),
		States: []modapi.OwnerUtteranceState{modapi.OwnerUtteranceStateSorted}})
	if err != nil || len(sorted.Utterances) != 1 || sorted.Utterances[0].Verdict != modapi.OwnerUtteranceVerdictTask ||
		sorted.Utterances[0].Task != "t1" || sorted.Utterances[0].TriagedAt.IsZero() {
		t.Fatalf("the sorted line: %+v, %v", sorted, err)
	}
	if err := port.SortOwnerUtterance(ctx, modapi.OwnerUtteranceSort{ID: "999", Verdict: modapi.OwnerUtteranceVerdictUnsure,
		Reason: "x", Model: "m", PromptVersion: 1}); !errors.Is(err, modapi.ErrOwnerUtteranceMissing) {
		t.Fatalf("sorting an unknown line: %v", err)
	}
	st.Correct(st.Rows()[0].ID, "not_task")
	if err := port.SortOwnerUtterance(ctx, modapi.OwnerUtteranceSort{ID: id, Verdict: modapi.OwnerUtteranceVerdictUnsure,
		Reason: "x", Model: "m", PromptVersion: 1}); !errors.Is(err, modapi.ErrOwnerUtteranceCorrected) {
		t.Fatalf("sorting over the owner's correction: %v", err)
	}

	w.Prune(ctx, at.Add(90*time.Second))
	if rows := st.Rows(); len(rows) != 1 || rows[0].ItemID != "c" {
		t.Fatalf("after pruning: %+v", rows)
	}
	if err := w.DropConversation(ctx, "hub", "main"); err != nil || len(st.Rows()) != 0 {
		t.Fatalf("after the conversation was deleted: %+v, %v", st.Rows(), err)
	}
}

// The owner-input record (source.OwnerInput) keeps the send's client message id beside the words when it has one, and
// reads it back; an event without one still reads.
func TestOwnerInputClientMsgID(t *testing.T) {
	d, ok := source.OwnerInput("Ship it.", assistantwire.OwnerInputApp)
	if d = ownerwords.WithClientMsgID(d, "c-1"); !ok || source.OwnerInputText(d) != "Ship it." || ownerwords.OwnerInputClientMsgID(d) != "c-1" {
		t.Fatalf("read back %v", d)
	}
	if d := ownerwords.WithClientMsgID(map[string]any{"text": "Ship it."}, ""); len(d) != 1 || ownerwords.OwnerInputClientMsgID(d) != "" {
		t.Fatalf("a send without an id: %v", d)
	}
}

// reportRow is the counts of the backfill report's row for rule (or "total").
func reportRow(report, rule string) []string {
	for _, line := range strings.Split(report, "\n") {
		f := strings.Fields(line)
		if len(f) >= 7 && f[0] == "total" && rule == "total" {
			return f[1:]
		}
		if len(f) >= 9 && f[2] == rule {
			return f[3:]
		}
	}
	return nil
}

// The backfill keeps a window's lines as the writers at arrival would, from the search index and the owner-input
// record; a dry run writes nothing and only counts, and a second run finds every line already there.
func TestBackfill(t *testing.T) {
	since := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	in := since.Add(48 * time.Hour)
	st := &ownerwordstest.Store{
		Lines: []db.SearchHitRow{
			{MachineID: "hub", SessionID: "main", ItemID: "i1", Role: "user", TS: in, Body: "Book the dentist."},
			{MachineID: "hub", SessionID: "main", ItemID: "i2", Role: "user", TS: in.Add(time.Minute), Body: "/compact"},
			{MachineID: "hub", SessionID: "main", ItemID: "i3", Role: "user", Body: "No time: outside every window."},
			{MachineID: "hub", SessionID: "main", ItemID: "i4", Role: "user", TS: until, Body: "After the window."},
			// an extension's opening prompt in the conversation it opened (#24949): not the owner's
			{MachineID: "hub", SessionID: "duty", ItemID: "d1", Role: "user", TS: in, Body: "Example duty has an event to handle."},
			// a live check a full token opened as a guest (#25203): not the owner's either
			{MachineID: "hub", SessionID: "check", ItemID: "g1", Role: "user", TS: in, Body: "Run one search and reply only Done."},
		},
		Origins: map[string]db.ConversationOrigin{"duty": {Origin: "extension", Ext: "example-duty"}, "main": {Origin: "user"}, "check": {Origin: "user"}},
		Guests:  map[string]string{"check": ""},
		Events: []db.WorkEvent{
			{At: in, MachineID: "mbp", SessionID: "a-1", Kind: source.OwnerInputEvent, Detail: ownerwords.WithClientMsgID(map[string]any{"text": "Ship it."}, "c-1")},
			{At: in.Add(time.Hour), MachineID: "mbp", SessionID: "a-1", Kind: source.OwnerInputEvent, Detail: map[string]any{"text": "Before the queue."}},
			{At: in, MachineID: "mbp", SessionID: "a-1", Kind: "triaged", Detail: map[string]any{"line": "done"}},
		},
	}
	ctx := context.Background()
	var out bytes.Buffer
	if err := ownerwords.Backfill(ctx, st, since, until, true, 2, &out); err != nil {
		t.Fatal(err)
	}
	if len(st.Rows()) != 0 {
		t.Fatal("a dry run wrote lines")
	}
	text := out.String()
	// read, kept, left out, same place, stored, already there
	if got := reportRow(text, "chat_search_index"); !slices.Equal(got, []string{"4", "1", "3", "0", "-", "-"}) {
		t.Fatalf("the index's row %q:\n%s", got, text)
	}
	if got := reportRow(text, "owner_input"); !slices.Equal(got, []string{"2", "2", "0", "0", "-", "-"}) {
		t.Fatalf("the record's row %q:\n%s", got, text)
	}
	for _, want := range []string{"dry run", "sample: 2 of 3", "Book the dentist.", "item c-1"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the dry run's report lacks %q:\n%s", want, text)
		}
	}

	out.Reset()
	if err := ownerwords.Backfill(ctx, st, since, until, false, 0, &out); err != nil {
		t.Fatal(err)
	}
	rows := st.Rows()
	if len(rows) != 3 {
		t.Fatalf("the backfill stored %d lines, want 3:\n%s", len(rows), out.String())
	}
	for _, r := range rows {
		if evidence(t, r)["backfill"] != true {
			t.Fatalf("a backfilled line's evidence: %s", r.Evidence)
		}
	}
	if !slices.ContainsFunc(rows, func(r db.OwnerUtteranceRow) bool { return r.ItemID == "c-1" }) ||
		!slices.ContainsFunc(rows, func(r db.OwnerUtteranceRow) bool { return r.ItemID == "at:"+in.Add(time.Hour).Format(time.RFC3339Nano) }) {
		t.Fatalf("the sends were not named as the writer at arrival names them: %+v", rows)
	}
	out.Reset()
	if err := ownerwords.Backfill(ctx, st, since, until, false, 0, &out); err != nil {
		t.Fatal(err)
	}
	if got := reportRow(out.String(), "total"); len(st.Rows()) != 3 || !slices.Equal(got, []string{"6", "3", "3", "0", "0", "3"}) {
		t.Fatalf("a second run (%q):\n%s", got, out.String())
	}
}

// The command reads its window from its flags and opens the database read-only for a dry run.
func TestCommandFlags(t *testing.T) {
	st := &ownerwordstest.Store{}
	var opened []bool
	open := func(_ context.Context, dryRun bool) (ownerwords.BackfillStore, func(), error) {
		opened = append(opened, dryRun)
		return st, func() {}, nil
	}
	var out, errs bytes.Buffer
	ctx := context.Background()
	for name, args := range map[string][]string{
		"no subcommand":  {},
		"another one":    {"fill"},
		"no window":      {"backfill"},
		"a window back":  {"backfill", "--since", "2026-12-04T00:00:00Z", "--until", "2026-11-20T00:00:00Z"},
		"a stray word":   {"backfill", "--since", "2026-11-20T00:00:00Z", "--until", "2026-12-04T00:00:00Z", "now"},
		"a minus sample": {"backfill", "--since", "2026-11-20T00:00:00Z", "--until", "2026-12-04T00:00:00Z", "--sample", "-1"},
	} {
		if err := ownerwords.Command(ctx, args, &out, &errs, open, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(opened) != 0 {
		t.Fatalf("a refused command opened the database: %v", opened)
	}
	if err := ownerwords.Command(ctx, []string{"backfill", "--since", "2026-11-20T00:00:00Z", "--until", "2026-12-04T00:00:00Z",
		"--dry-run"}, &out, &errs, open, nil); err != nil || !slices.Equal(opened, []bool{true}) || !strings.Contains(out.String(), "dry run") {
		t.Fatalf("a dry run: %v, opened %v:\n%s", err, opened, out.String())
	}
	// Writing needs the queue's table; a dry run does not.
	st.NoTable = true
	args := []string{"backfill", "--since", "2026-11-20T00:00:00Z", "--until", "2026-12-04T00:00:00Z"}
	if err := ownerwords.Command(ctx, args, &out, &errs, open, nil); err == nil || !strings.Contains(err.Error(), "no owner_utterances") {
		t.Fatalf("a write into a database without the table: %v", err)
	}
	if err := ownerwords.Command(ctx, append(args, "--dry-run"), &out, &errs, open, nil); err != nil {
		t.Fatalf("a dry run without the table: %v", err)
	}
}

// The queue stores the port's own names, which the table's CHECKs allow (db.TestStorageChecksMatchTheCode pins the
// database's names to the migration).
func TestStoredNamesAreTheTables(t *testing.T) {
	for _, c := range [][2]string{
		{string(modapi.OwnerUtteranceChannelPersona), db.UtteranceChannelPersona},
		{string(modapi.OwnerUtteranceChannelTerminal), db.UtteranceChannelTerminal},
		{string(modapi.OwnerUtteranceSourceOwnerApp), db.UtteranceSourceOwnerApp},
		{string(modapi.OwnerUtteranceSourceOwnerTyped), db.UtteranceSourceOwnerTyped},
		{string(modapi.OwnerUtteranceStatePending), db.UtteranceStatePending},
		{string(modapi.OwnerUtteranceStateSorted), db.UtteranceStateSorted},
		{string(modapi.OwnerUtteranceStateNotOwner), db.UtteranceStateNotOwner},
	} {
		if c[0] != c[1] {
			t.Errorf("the port names %q where the table stores %q", c[0], c[1])
		}
	}
}

// The source may be deleted between reading the window and writing the line.
type backfillWriteFailure struct {
	*ownerwordstest.Store
	err error
}

func (s backfillWriteFailure) PutOwnerUtterance(ctx context.Context, r db.OwnerUtteranceRow) (bool, error) {
	if r.SessionID == "gone" {
		return false, s.err
	}
	return s.Store.PutOwnerUtterance(ctx, r)
}

func TestBackfillDeletionDuringWrite(t *testing.T) {
	at := time.Now().UTC()
	st := backfillWriteFailure{Store: &ownerwordstest.Store{Lines: []db.SearchHitRow{
		{MachineID: "hub", SessionID: "gone", ItemID: "first", Role: "user", TS: at, Body: "Private reminder."},
		{MachineID: "hub", SessionID: "kept", ItemID: "second", Role: "user", TS: at, Body: "Plan the trip."},
	}}}
	var out bytes.Buffer
	run := func() error {
		out.Reset()
		return ownerwords.Backfill(t.Context(), st, at, at.Add(time.Minute), false, 2, &out)
	}
	st.err = errors.New("store unavailable")
	if err := run(); !errors.Is(err, st.err) {
		t.Fatalf("unexpected store error: %v", err)
	}
	st.err = db.ErrConversationDeleted
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if got := reportRow(out.String(), "total"); !slices.Equal(got, []string{"2", "1", "1", "0", "1", "0"}) ||
		strings.Contains(out.String(), "Private reminder") || !strings.Contains(out.String(), "Plan the trip.") {
		t.Fatalf("unexpected report after deletion: %s", out.String())
	}
}
