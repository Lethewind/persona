package logicalhistory

import (
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"slices"
	"strings"
	"testing"
	"time"
)

type readStore struct {
	*platformtest.MemStore
	durablehistory.PageStore
	inputStore
	rows  map[string][]logwire.Item
	floor *int
	reads []string
}

func (s *readStore) ConversationHistory(_ context.Context, machine, session string) (*db.ConversationHistory, error) {
	s.reads = append(s.reads, session)
	if _, ok := s.rows[session]; !ok {
		return nil, errors.New("unexpected source")
	}
	return &db.ConversationHistory{MachineID: machine, SessionID: session, History: "generation", ClearFloorSeq: s.floor}, nil
}

func (s *readStore) ConversationItems(_ context.Context, machine, session, generation string, after, through, limit int, newest bool) ([]logwire.Item, error) {
	if machine != "source" || generation != "generation" || !newest || limit <= 0 {
		return nil, errors.New("wrong durable window")
	}
	var rows []logwire.Item
	for _, row := range s.rows[session] {
		if row.Item.Seq > after && row.Item.Seq <= through {
			rows = append(rows, row)
		}
	}
	return rows[max(0, len(rows)-limit):], nil
}

func message(seq int, role, text string) logwire.Item {
	return logwire.Item{Complete: true, Item: proto.Item{
		Seq: seq, ID: fmt.Sprint(seq), Kind: proto.KindText, Role: role, Text: text, TS: time.Unix(1, 0).UTC(),
	}}
}

type aliasServices struct{ DeviceServices }

func (aliasServices) PhysicalSameMachine(a, b string) bool {
	return a == b || a == "former-origin" && b == "origin"
}

func TestReadConversationPersisted(t *testing.T) {
	base := platformtest.NewBase(t)
	s := New(conversationReadHost{fakeHost{base}}, WithDeviceServices(aliasServices{}))
	c := proto.Session{MachineID: "origin", SessionID: "logical"}
	conv := &db.LogicalConversation{MachineID: c.MachineID, SessionID: c.SessionID, Epoch: 3, Segments: []logwire.Segment{
		{Ordinal: 1, ID: "one", State: "retired", MachineID: "source", SessionID: "first", FrozenEnd: new(1)},
		{Ordinal: 2, ID: "two", State: "retired", MachineID: "source", SessionID: "old", Offset: 1, FrozenEnd: new(4)},
		{Ordinal: 3, ID: "three", State: "active", MachineID: "source", SessionID: "current", Offset: 5},
	}}
	store := &readStore{MemStore: base.MemStore(), inputStore: inputStore{conv: conv}, rows: map[string][]logwire.Item{
		"first": {message(1, "user", "Needle first")},
		"old": {
			message(1, "user", "earlier"), message(2, "assistant", "earlier reply"),
			message(3, "user", "question"), message(4, "assistant", strings.Repeat("x", 500)+" NeEdLe old"),
			message(5, "assistant", "Needle past freeze"),
		},
		"current": {message(1, "user", "needle current"), message(2, "assistant", "answer")},
		"foreign": {message(1, "user", "needle private")},
	}}
	base.SetStore(store)
	read := func(segment, query string, turns int) []proto.Item {
		t.Helper()
		items, notice, extra, err := s.ReadConversation(t.Context(), c, turns, false, segment, query)
		if err != nil || extra != "" || notice != "" {
			t.Fatalf("segment=%q query=%q notice=%q: %q %v", segment, query, notice, extra, err)
		}
		return items
	}
	for _, selector := range []string{"2", "old"} {
		items := read(selector, "", 1)
		if len(items) != 2 || items[0].Text != "question" || items[1].Seq != 5 || items[1].ID != "segment:two:4" || !strings.HasSuffix(items[1].Text, "NeEdLe old") {
			t.Fatalf("%s: %+v", selector, items)
		}
	}
	if got := read("3", "", 0); len(got) != 2 || got[0].Seq != 6 || got[1].Text != "answer" {
		t.Fatalf("active: %+v", got)
	}
	store.reads = nil
	for _, selector := range []string{"foreign", "missing", "4"} {
		if items, _, _, err := s.ReadConversation(t.Context(), c, 0, false, selector, "needle"); err == nil || !strings.Contains(err.Error(), "segment") || len(items) > 0 {
			t.Fatalf("%q: %+v %v", selector, items, err)
		}
	}
	conv.SessionID = "different-root"
	if _, _, _, err := s.ReadConversation(t.Context(), c, 0, false, "", "needle"); err == nil || err.Error() != "private_segment" {
		t.Fatalf("physical alias used as public root: %v", err)
	}
	conv.SessionID, conv.MachineID = c.SessionID, "elsewhere"
	if _, _, _, err := s.ReadConversation(t.Context(), c, 0, false, "", "needle"); err == nil || err.Error() != "private_segment" {
		t.Fatalf("another computer's root read: %v", err)
	}
	conv.MachineID = c.MachineID
	if len(store.reads) != 0 {
		t.Fatalf("read invalid sources: %v", store.reads)
	}
	conv.MachineID = "former-origin"
	if got := read("", "NEEDLE", 0); len(got) != 3 {
		t.Fatalf("registered under the computer's other id: %+v", got)
	}
	conv.MachineID = c.MachineID
	got := read("", "NEEDLE", 0)
	if len(got) != 3 || got[0].Seq != 1 || got[2].Seq != 6 || !strings.Contains(got[1].Text, "seq=5 ordinal=2 assistant 1970-01-01T00:00:01Z") || !strings.Contains(got[1].Text, "NeEdLe old") {
		t.Fatalf("cross-segment matches: %+v", got)
	}
	link := s.ReadLink(t.Context(), c.SessionID, "needle")
	render := func(items []proto.Item, limit, offset int, mode string) string {
		return textfmt.FormatTranscriptRead("chat", items, false, limit, offset, mode, func(id string) string { return deeplink.At(link, id) }, nil)
	}
	if text := render(got, 9000, -1, ""); !strings.Contains(text, "/persona/logical?at=segment%3Atwo%3A4") {
		t.Fatalf("link: %s", text)
	}
	if text := render(got, 256, -1, ""); len(text) > 256 {
		t.Fatalf("search size %d", len(text))
	}
	if scoped := read("old", "needle", 0); len(scoped) != 1 || scoped[0].Seq != 5 {
		t.Fatalf("scoped: %+v", scoped)
	}
	old := read("2", "", 0)
	if text := render(old, 9000, -1, "final_only"); strings.Contains(text, "earlier reply") || !strings.Contains(text, "NeEdLe old") {
		t.Fatalf("final: %s", text)
	}
	if start, tail := render(old, 256, 0, ""), render(old, 256, -1, ""); len(start) > 256 || len(tail) > 256 || start == tail || !strings.Contains(tail, "NeEdLe old") {
		t.Fatalf("pages: %s / %s", start, tail)
	}

	conv.ClearFloorOrdinal, conv.ClearFloorSeq = 3, new(5)
	store.reads = nil
	if _, _, _, err := s.ReadConversation(t.Context(), c, 0, false, "old", ""); err == nil {
		t.Fatal("read cleared segment")
	}
	if got := read("", "needle", 0); len(got) != 1 || got[0].Seq != 6 || !slices.Equal(store.reads, []string{"current"}) {
		t.Fatalf("clear: %+v %v", got, store.reads)
	}
	conv.ClearFloorSeq = new(6)
	if got := read("current", "needle", 0); len(got) != 0 {
		t.Fatalf("logical sequence floor: %+v", got)
	}
	conv.ClearFloorSeq = new(5)
	store.floor = new(1)
	if got := read("current", "", 0); len(got) != 1 || got[0].Seq != 7 {
		t.Fatalf("source floor: %+v", got)
	}
	if got := read("", "needle", 0); len(got) != 0 {
		t.Fatalf("cleared match: %+v", got)
	}
}

func TestReadConversationMatchLimitAndBorrowedTurns(t *testing.T) {
	base := platformtest.NewBase(t)
	s := New(conversationReadHost{fakeHost{base}})
	c := proto.Session{MachineID: "origin", SessionID: "logical"}
	conv := &db.LogicalConversation{MachineID: c.MachineID, SessionID: c.SessionID, Epoch: 1, Segments: []logwire.Segment{
		{Ordinal: 1, State: "active", MachineID: "source", SessionID: "current"},
	}}
	rows := []logwire.Item{message(1, "user", "private"), message(2, "assistant", `<persona-ephemeral-borrow id="x">private</persona-ephemeral-borrow>`), message(3, "assistant", "private reply")}
	for i := 4; i <= 30; i++ {
		rows = append(rows, message(i, "user", "public"))
	}
	store := &readStore{MemStore: base.MemStore(), inputStore: inputStore{conv: conv}, rows: map[string][]logwire.Item{"current": rows}}
	base.SetStore(store)
	if got, _, _, err := s.ReadConversation(t.Context(), c, 0, false, "", "private"); err != nil || len(got) != 0 {
		t.Fatalf("borrow: %+v %v", got, err)
	}
	got, notice, _, err := s.ReadConversation(t.Context(), c, 0, false, "", "public")
	if err != nil || len(got) != maxSearchMatches || got[0].Seq != 11 || got[len(got)-1].Seq != 30 {
		t.Fatalf("cap: %+v %v", got, err)
	}
	for _, offset := range []int{-1, 0} {
		text := textfmt.FormatTranscriptRead(notice+strings.Repeat("title", 60), got, false, 256, offset, "", nil, nil)
		if !strings.Contains(text, "Partial search, 20 matches") || len(text) > 256 {
			t.Fatalf("match limit at offset %d: %s", offset, text)
		}
	}
	// A page can split a borrowed turn on either side of the envelope. Neither the owner's
	// question nor the assistant's reply may be searched before the whole turn is checked.
	for seq := 31; seq <= 2002; seq++ {
		rows = append(rows, message(seq, "user", "public"))
	}
	for _, end := range []int{2001, 2002} {
		store.rows["current"] = rows[:end]
		if got, _, _, err := s.ReadConversation(t.Context(), c, 0, false, "", "private"); err != nil || len(got) != 0 {
			t.Errorf("borrow split at %d: %v %v", end, got, err)
		}
	}
	// A segment read stops at one page. Never print a reply when the turn's
	// borrow marker could be just beyond that window.
	for i := 3; i < len(rows); i++ {
		rows[i].Item.Kind = proto.KindToolResult
	}
	if got, _, _, err := s.ReadConversation(t.Context(), c, 0, false, "1", ""); err != nil || len(got) != 0 {
		t.Fatalf("incomplete borrowed turn: %v %v", got, err)
	}
	// The only match is older than a full page of tool output containing the same word.
	rows = []logwire.Item{message(1, "user", "remember this")}
	for seq := 2; seq <= 2001; seq++ {
		row := message(seq, "assistant", "remember this")
		row.Item.Kind = proto.KindToolResult
		rows = append(rows, row)
	}
	store.rows["current"] = rows
	if got, _, _, err := s.ReadConversation(t.Context(), c, 0, false, "", "remember this"); err != nil || len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("older page: %+v %v", got, err)
	}
}

func TestReadConversationSearchWordsAndScanLimit(t *testing.T) {
	base := platformtest.NewBase(t)
	s := New(conversationReadHost{fakeHost{base}})
	c := proto.Session{MachineID: "origin", SessionID: "logical"}
	conv := &db.LogicalConversation{MachineID: c.MachineID, SessionID: c.SessionID, Segments: []logwire.Segment{
		{Ordinal: 1, State: "active", MachineID: "source", SessionID: "current"},
	}}
	store := &readStore{MemStore: base.MemStore(), inputStore: inputStore{conv: conv}, rows: map[string][]logwire.Item{
		"current": {
			message(1, "user", "Release candidate STATUS"),
			message(2, "user", "release only"),
			message(3, "assistant", "just the status"),
			message(4, "user", "eight seven six five four three two one"),
			message(5, "user", "one two three four five six seven nine"),
		},
	}}
	base.SetStore(store)
	for query, want := range map[string]int{
		"release status": 1,
		"one ONE two three four five six seven eight nine": 4,
	} {
		got, notice, _, err := s.ReadConversation(t.Context(), c, 0, false, "", query)
		if err != nil || notice != "" || len(got) != 1 || got[0].Seq != want {
			t.Errorf("query=%q got %v notice=%q err=%v", query, got, notice, err)
		}
	}

	rows := make([]logwire.Item, maxSearchRows+1)
	rows[0] = message(1, "user", "only match")
	for i := 1; i < len(rows); i++ {
		rows[i] = message(i+1, "user", "other")
	}
	store.rows["current"] = rows
	got, notice, segments, err := s.ReadConversation(t.Context(), c, 0, true, "1", "only match")
	if err != nil || len(got) != 0 || !strings.Contains(notice, "Partial search, 10000 rows") || !strings.Contains(segments, `"segments"`) {
		t.Fatalf("partial scan: %v notice=%q segments=%q err=%v", got, notice, segments, err)
	}
	// Hitting either cap exactly at the end of history leaves nothing unexamined.
	store.rows["current"] = rows[:maxSearchRows]
	got, notice, _, err = s.ReadConversation(t.Context(), c, 0, false, "", "missing")
	if err != nil || len(got) != 0 || notice != "" {
		t.Fatalf("complete scan: %v notice=%q err=%v", got, notice, err)
	}
	rows[0] = message(1, "user", "other")
	store.rows["current"] = rows[:maxSearchMatches]
	got, notice, _, err = s.ReadConversation(t.Context(), c, 0, false, "", "other")
	if err != nil || len(got) != maxSearchMatches || notice != "" {
		t.Fatalf("complete matches: %v notice=%q err=%v", got, notice, err)
	}
}
