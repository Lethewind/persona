package db

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func navigationFixtureItems() []proto.Item {
	return []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Hello world", TS: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)},
		{ID: "u1#1", Seq: 1, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Reply one", TS: time.Date(2026, 12, 1, 8, 0, 1, 0, time.UTC), SourceFingerprint: "fp-a1"},
		{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "> Comment 1\n> Selected text:\n> > quoted\n\nQuestion body"},
		{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Working on it", Narration: true},
		{ID: "a2#1", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Second reply"},
		{ID: "sched", Seq: 6, Role: "user", Kind: proto.KindText, Text: "Scheduled", Source: &proto.MessageSource{Kind: proto.SourceScheduledTask}},
		{ID: "loop", Seq: 7, Role: "user", Kind: proto.KindText, Text: "/loop something"},
		{ID: "sup", Seq: 8, Role: "user", Kind: proto.KindText, Text: "Supervised", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{ID: "ask", Seq: 9, Role: "assistant", Kind: proto.KindToolUse, ToolName: "AskUserQuestion", ToolUseID: "call1", ToolInput: json.RawMessage(`{"question":"Pick"}`)},
		{ID: "answer", Seq: 10, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call1", Text: "Accepted"},
		{ID: "pending", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "pending1", ToolInput: json.RawMessage(`{"path":"/tmp/x"}`)},
		{ID: "pending-out", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "pending1", Text: "ok"},
		{ID: "wake", Seq: 13, Kind: proto.KindNotice, Wake: true, Text: "wake notice"},
		{ID: "u6#0", Seq: 14, Role: "user", Kind: proto.KindText, Text: "> Comment 2\n> File: a.go\n> > code\n\nFinal question"},
		{ID: "compact", Seq: 15, Role: "user", Kind: proto.KindText, Text: "compacted", Compact: &proto.Compact{}},
		{ID: "a3#0", Seq: 16, Role: "assistant", Kind: proto.KindText, Text: "Last answer"},
	}
}

func navigationIndexExpected(t *testing.T, items []proto.Item, history string, metaOnly, highlights bool, pending, starred []string) proto.UserInputIndex {
	t.Helper()
	switch {
	case highlights:
		positions := transcript.UserInputPositionsWithHighlights(items, metaOnly, pending, starred)
		if positions == nil {
			positions = []proto.UserInputPosition{}
		}
		return proto.UserInputIndex{Total: len(positions), Inputs: positions, History: history}
	case metaOnly:
		var compact transcript.CompactInputIndex
		compact.Add(items)
		return compact.Index(history)
	default:
		positions := transcript.UserInputPositions(items)
		if positions == nil {
			positions = []proto.UserInputPosition{}
		}
		return proto.UserInputIndex{Total: len(positions), Inputs: positions, History: history}
	}
}

func assertNavigationIndexParity(t *testing.T, d *DB, machine, session, history string, through int, items []proto.Item, pending, starred []string) {
	t.Helper()
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		metaOnly   bool
		highlights bool
	}{
		{"plain", false, false},
		{"meta", true, false},
		{"highlights-meta", true, true},
		{"highlights-full", false, true},
	} {
		res, err := d.ConversationNavigationIndex(ctx, machine, session, history, through, tc.metaOnly, tc.highlights, pending, starred)
		if err != nil {
			t.Fatalf("%s: navigation index: %v", tc.name, err)
		}
		if !res.Covered {
			t.Fatalf("%s: projection not covered: %+v", tc.name, res)
		}
		want := navigationIndexExpected(t, items, history, tc.metaOnly, tc.highlights, pending, starred)
		if res.Index.Total != want.Total || !slices.EqualFunc(res.Index.Inputs, want.Inputs, proto.UserInputPosition.Equal) {
			t.Fatalf("%s: index mismatch:\n got: %+v\nwant: %+v", tc.name, res.Index, want)
		}
	}
}

func assertNavigationPreviewParity(t *testing.T, d *DB, machine, session, history string, items []proto.Item, req proto.InputPreviewRequest) {
	t.Helper()
	ctx := context.Background()
	want, err := transcript.ReadInputPreviews(ctx, req, history, func(from, through int) ([]proto.Item, error) {
		var out []proto.Item
		for _, it := range items {
			if it.Seq >= from && it.Seq <= through {
				out = append(out, it)
			}
		}
		return out, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.ConversationNavigationPreviews(ctx, machine, session, history, req)
	if err != nil {
		t.Fatalf("navigation previews: %v", err)
	}
	if !res.Covered {
		t.Fatalf("preview projection not covered: %+v", res)
	}
	if res.Previews.History != want.History || !slices.EqualFunc(res.Previews.Inputs, want.Inputs, proto.UserInputPosition.Equal) {
		t.Fatalf("preview mismatch for %+v:\n got: %+v\nwant: %+v", req, res.Previews, want)
	}
}

func TestConversationNavigationProjectionIncrementalFullAndDelta(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	items := navigationFixtureItems()
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", Revision: 1,
		FromSeq: 0, ThroughSeq: 16, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}
	var projected int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM conversation_navigation_items
		WHERE machine_id='box' AND session_id='chat' AND history='h1'`).Scan(&projected); err != nil || projected != len(items) {
		t.Fatalf("projection rows = %d, want %d (%v)", projected, len(items), err)
	}
	var preview, replyExcerpt, marker string
	var userInput, compact bool
	if err := d.pool.QueryRow(ctx, `SELECT preview,reply_excerpt,turn_marker,user_input,compact
		FROM conversation_navigation_items WHERE machine_id='box' AND session_id='chat' AND history='h1' AND item_id='u1#0'`).
		Scan(&preview, &replyExcerpt, &marker, &userInput, &compact); err != nil {
		t.Fatal(err)
	}
	if preview != "Hello world" || marker != "input" || !userInput || compact {
		t.Fatalf("u1 row preview=%q reply=%q marker=%q user_input=%v compact=%v", preview, replyExcerpt, marker, userInput, compact)
	}
	if err := d.pool.QueryRow(ctx, `SELECT reply_excerpt,turn_marker FROM conversation_navigation_items
		WHERE machine_id='box' AND session_id='chat' AND history='h1' AND item_id='a1#0'`).Scan(&replyExcerpt, &marker); err != nil {
		t.Fatal(err)
	}
	if replyExcerpt != "Reply one" || marker != "reply" {
		t.Fatalf("a1 row reply=%q marker=%q", replyExcerpt, marker)
	}
	if err := d.pool.QueryRow(ctx, `SELECT preview FROM conversation_navigation_items
		WHERE machine_id='box' AND session_id='chat' AND history='h1' AND item_id='u2#0'`).Scan(&preview); err != nil || preview == "" {
		t.Fatalf("comment excerpt preview=%q err=%v", preview, err)
	}
	pending := []string{"pending1"}
	starred := []string{"a1#0", "wake"}
	assertNavigationIndexParity(t, d, "box", "chat", "h1", 16, items, pending, starred)
	previewReq := proto.InputPreviewRequest{SessionID: "chat", Highlights: true,
		Positions: []proto.UserInputRef{{ID: "u1#0", Seq: 1}, {ID: "u2#0", Seq: 3}, {ID: "sched", Seq: 6}}}
	assertNavigationPreviewParity(t, d, "box", "chat", "h1", items, previewReq)

	// Delta write: only the new rows are added; existing projection rows stay intact.
	delta := []proto.Item{
		{ID: "u7#0", Seq: 17, Role: "user", Kind: proto.KindText, Text: "Delta question"},
		{ID: "a4#0", Seq: 18, Role: "assistant", Kind: proto.KindText, Text: "Delta answer"},
	}
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", ExpectedHistory: "h1", Revision: 2,
		FromSeq: 16, ThroughSeq: 18, Tail: true, Items: delta,
	}); err != nil {
		t.Fatal(err)
	}
	items = append(items, delta...)
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM conversation_navigation_items
		WHERE machine_id='box' AND session_id='chat' AND history='h1'`).Scan(&projected); err != nil || projected != len(items) {
		t.Fatalf("after delta projection rows = %d, want %d (%v)", projected, len(items), err)
	}
	assertNavigationIndexParity(t, d, "box", "chat", "h1", 18, items, pending, starred)
	// Metadata reads are served from the projection with the same seq/timestamp/fingerprint.
	copied := append([]proto.Item(nil), items...)
	deleteAt := slices.IndexFunc(copied, func(it proto.Item) bool { return it.ID == "a1#0" })
	meta, err := d.ConversationItemMeta(ctx, "box", "chat", "h1", []string{copied[deleteAt].ID, "u7#0"})
	if err != nil || len(meta) != 2 || meta["a1#0"].Seq != 2 || !meta["a1#0"].TS.Equal(copied[deleteAt].TS) ||
		meta["a1#0"].SourceFingerprint != "fp-a1" || meta["u7#0"].Seq != 17 {
		t.Fatalf("projection item meta = %+v, %v", meta, err)
	}
}

func TestConversationNavigationProjectionPrunesAtomically(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	// Generation change deletes the prior generation's projection rows.
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "gen", History: "h1", ThroughSeq: 2, Tail: true,
		Items: []proto.Item{historyItem("old1", 1, "old one"), historyItem("old2", 2, "old two")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "gen", History: "h2", ExpectedHistory: "h1", Revision: 2, ThroughSeq: 1, Tail: true,
		Items: []proto.Item{historyItem("new1", 1, "new one")},
	}); err != nil {
		t.Fatal(err)
	}
	var count int
	var oldCount int
	if err := d.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE history='h1' OR item_id LIKE 'old%')
		FROM conversation_navigation_items WHERE machine_id='box' AND session_id='gen'`).Scan(&count, &oldCount); err != nil || count != 1 || oldCount != 0 {
		t.Fatalf("generation change left stale projection rows: count=%d old=%d err=%v", count, oldCount, err)
	}
	res, err := d.ConversationNavigationIndex(ctx, "box", "gen", "h2", 1, true, false, nil, nil)
	if err != nil || !res.Covered || len(res.Index.Inputs) != 1 || res.Index.Inputs[0].ID != "new1" {
		t.Fatalf("post-generation index = %+v, %v", res, err)
	}

	// Clear floor atomically prunes cleared rows from the projection and navigation.
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "gen", History: "h2", ExpectedHistory: "h2", Revision: 3,
		FromSeq: 1, ThroughSeq: 4, Tail: true,
		Items: []proto.Item{historyItem("u2", 2, "two"), historyItem("u3", 3, "three"), historyItem("u4", 4, "four")},
	}); err != nil {
		t.Fatal(err)
	}
	floor := 4
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "gen", History: "h2", ExpectedHistory: "h2", Revision: 4,
		FromSeq: 4, ThroughSeq: 5, Tail: true, ClearFloorSeq: &floor,
		Items: []proto.Item{historyItem("u5", 5, "after clear")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM conversation_navigation_items
		WHERE machine_id='box' AND session_id='gen' AND seq <= 4`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cleared projection rows remain: %d %v", count, err)
	}
	res, err = d.ConversationNavigationIndex(ctx, "box", "gen", "h2", 5, false, false, nil, nil)
	if err != nil || !res.Covered || len(res.Index.Inputs) != 1 || res.Index.Inputs[0].ID != "u5" || res.Index.Inputs[0].Seq != 5 ||
		res.Index.ClearFloorSeq == nil || *res.Index.ClearFloorSeq != 4 {
		t.Fatalf("post-clear navigation index = %+v, %v", res, err)
	}

	// Full tail rewrite truncates rows past the new end and retracts removed items inside the range.
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "trunc", History: "h1", Revision: 1, ThroughSeq: 5, Tail: false,
		Items: []proto.Item{historyItem("t1", 1, "1"), historyItem("t2", 2, "2"), historyItem("t3", 3, "3"),
			historyItem("t4", 4, "4"), historyItem("t5", 5, "5")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "trunc", History: "h1", ExpectedHistory: "h1", Revision: 2,
		FromSeq: 0, ThroughSeq: 3, Tail: true,
		Items: []proto.Item{historyItem("t1", 1, "1"), historyItem("t2", 2, "2"), historyItem("t3", 3, "3")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM conversation_navigation_items
		WHERE machine_id='box' AND session_id='trunc'`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("truncation projection rows = %d, want 3 (%v)", count, err)
	}
	res, err = d.ConversationNavigationIndex(ctx, "box", "trunc", "h1", 3, true, false, nil, nil)
	if err != nil || !res.Covered || len(res.Index.Inputs) != 3 || res.Index.Inputs[2].ID != "t3" {
		t.Fatalf("truncated index = %+v, %v", res, err)
	}
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "retract", History: "h1", ThroughSeq: 5, Tail: true,
		Items: []proto.Item{historyItem("r1", 1, "1"), historyItem("r2", 2, "2"), historyItem("r3", 3, "3"),
			historyItem("r4", 4, "4"), historyItem("r5", 5, "5")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "retract", History: "h1", ExpectedHistory: "h1", Revision: 2,
		FromSeq: 0, ThroughSeq: 5, Tail: true,
		Items: []proto.Item{historyItem("r1", 1, "1"), historyItem("r2", 2, "2")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM conversation_navigation_items
		WHERE machine_id='box' AND session_id='retract'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("retraction projection rows = %d, want 2 (%v)", count, err)
	}
	res, err = d.ConversationNavigationIndex(ctx, "box", "retract", "h1", 5, false, false, nil, nil)
	if err != nil || !res.Covered || len(res.Index.Inputs) != 2 || res.Index.Inputs[1].ID != "r2" {
		t.Fatalf("retracted index = %+v, %v", res, err)
	}

	// Conversation deletion cascades to projection rows.
	if err := d.PutConversationDeletion(ctx, "box", "retract", json.RawMessage(`{"session_id":"retract"}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM conversation_navigation_items
		WHERE machine_id='box' AND session_id='retract'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("deleted conversation projection rows = %d, %v", count, err)
	}
}

func TestConversationNavigationSameGenerationFullTailRewriteConsistency(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	ids := func(items []proto.Item) []string {
		out := make([]string, len(items))
		for i, it := range items {
			out[i] = it.ID
		}
		return out
	}
	storedIDs := func(session string) []string {
		t.Helper()
		rows, err := d.pool.Query(ctx, `SELECT item_id FROM conversation_items
			WHERE machine_id='box' AND session_id=$1 ORDER BY seq,position,item_id`, session)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	projectedIDs := func(session string) []string {
		t.Helper()
		rows, err := d.pool.Query(ctx, `SELECT item_id FROM conversation_navigation_items
			WHERE machine_id='box' AND session_id=$1 AND history='h1' ORDER BY seq,position,item_id`, session)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	fullReadIDs := func(session string, through int) []string {
		t.Helper()
		rows, err := d.ConversationItems(ctx, "box", session, "h1", 0, through, 100, false)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(rows))
		for i, row := range rows {
			out[i] = row.Item.ID
		}
		return out
	}
	navIndexIDs := func(session string, through int) []string {
		t.Helper()
		res, err := d.ConversationNavigationIndex(ctx, "box", session, "h1", through, true, false, nil, nil)
		if err != nil || !res.Covered {
			t.Fatalf("navigation index %s = %+v, %v", session, res, err)
		}
		out := make([]string, len(res.Index.Inputs))
		for i, pos := range res.Index.Inputs {
			out[i] = pos.ID
		}
		return out
	}
	backfillAll := func(session string) {
		t.Helper()
		// Simulate a legacy history whose projection needs rebuilding from conversation_items.
		if _, err := d.pool.Exec(ctx, `DELETE FROM conversation_navigation_items WHERE machine_id='box' AND session_id=$1`, session); err != nil {
			t.Fatal(err)
		}
		if _, err := d.pool.Exec(ctx, `UPDATE conversation_histories SET nav_history='',nav_coverage='[]',nav_clear_floor=NULL,
			nav_backfill_seq=0,nav_backfill_position=0,nav_backfill_item='',nav_backfill_done=false
			WHERE machine_id='box' AND session_id=$1`, session); err != nil {
			t.Fatal(err)
		}
		for step := 0; step < 20; step++ {
			more, err := d.BackfillConversationNavigation(ctx, "box", session, "h1", 2)
			if err != nil {
				t.Fatalf("backfill %s step %d: %v", session, step, err)
			}
			if !more {
				return
			}
		}
		t.Fatalf("backfill %s did not finish", session)
	}

	t.Run("partial page preserves omitted older items", func(t *testing.T) {
		initial := []proto.Item{
			historyItem("a", 1, "one"), historyItem("b", 2, "two"), historyItem("c", 3, "three"),
		}
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: "tail-partial", History: "h1", Revision: 1, ThroughSeq: 3, Tail: true, Items: initial,
		}); err != nil {
			t.Fatal(err)
		}
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: "tail-partial", History: "h1", ExpectedHistory: "h1", Revision: 2,
			FromSeq: 0, ThroughSeq: 4, Tail: true,
			Items: []proto.Item{historyItem("c", 3, "three, edited"), historyItem("d", 4, "four")},
		}); err != nil {
			t.Fatal(err)
		}
		want := []string{"a", "b", "c", "d"}
		if got := storedIDs("tail-partial"); !slices.Equal(got, want) {
			t.Fatalf("stored items after partial page = %v, want %v", got, want)
		}
		if got := projectedIDs("tail-partial"); !slices.Equal(got, want) {
			t.Fatalf("projection after partial page = %v, want %v", got, want)
		}
		if got := fullReadIDs("tail-partial", 4); !slices.Equal(got, want) {
			t.Fatalf("full read after partial page = %v, want %v", got, want)
		}
		if got := navIndexIDs("tail-partial", 4); !slices.Equal(got, want) {
			t.Fatalf("navigation index after partial page = %v, want %v", got, want)
		}
	})

	t.Run("truncation past new end", func(t *testing.T) {
		items := []proto.Item{
			historyItem("t1", 1, "one"), historyItem("t2", 2, "two"), historyItem("t3", 3, "three"),
			historyItem("t4", 4, "four"), historyItem("t5", 5, "five"),
		}
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: "tail-trunc", History: "h1", Revision: 1, ThroughSeq: 5, Tail: false, Items: items,
		}); err != nil {
			t.Fatal(err)
		}
		if err := d.PutConversationSummary(ctx, "box", "tail-trunc", "h1", 1, "old compaction summary"); err != nil {
			t.Fatal(err)
		}
		kept := items[:3]
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: "tail-trunc", History: "h1", ExpectedHistory: "h1", Revision: 2,
			FromSeq: 0, ThroughSeq: 3, Tail: true, Items: kept,
		}); err != nil {
			t.Fatal(err)
		}
		h, err := d.ConversationHistory(ctx, "box", "tail-trunc")
		if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 3 || !logread.Covers(h.Coverage, 0, 3) ||
			logread.Covers(h.Coverage, 0, 5) || !logread.Covers(h.NavigationCoverage, 0, 3) || h.SummaryKnown || h.Summary != "" {
			t.Fatalf("history after truncation = %+v, %v", h, err)
		}
		want := ids(kept)
		if got := storedIDs("tail-trunc"); !slices.Equal(got, want) {
			t.Fatalf("stored items after truncation = %v, want %v", got, want)
		}
		if got := projectedIDs("tail-trunc"); !slices.Equal(got, want) {
			t.Fatalf("projection after truncation = %v, want %v", got, want)
		}
		if got := fullReadIDs("tail-trunc", 3); !slices.Equal(got, want) {
			t.Fatalf("full read after truncation = %v, want %v", got, want)
		}
		if got := navIndexIDs("tail-trunc", 3); !slices.Equal(got, want) {
			t.Fatalf("navigation index after truncation = %v, want %v", got, want)
		}
		backfillAll("tail-trunc")
		if got := storedIDs("tail-trunc"); !slices.Equal(got, want) {
			t.Fatalf("stored items changed by backfill = %v, want %v", got, want)
		}
		if got := projectedIDs("tail-trunc"); !slices.Equal(got, want) {
			t.Fatalf("backfill resurrected truncated items: projection = %v, want %v", got, want)
		}
		if got := navIndexIDs("tail-trunc", 3); !slices.Equal(got, want) {
			t.Fatalf("navigation index after backfill = %v, want %v", got, want)
		}
	})

	t.Run("partial suffix replay at same stored tail preserves omitted older items", func(t *testing.T) {
		initial := []proto.Item{
			historyItem("a", 1, "one"), historyItem("b", 2, "two"),
			historyItem("c", 3, "three"), historyItem("d", 4, "four"),
		}
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: "tail-replay", History: "h1", Revision: 1, ThroughSeq: 4, Tail: true, Items: initial,
		}); err != nil {
			t.Fatal(err)
		}
		// A runtime can answer every probe with only its last items while still reporting
		// from_seq 0 and the stored tail end; that replay must not retract omitted rows.
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: "tail-replay", History: "h1", ExpectedHistory: "h1", Revision: 2,
			FromSeq: 0, ThroughSeq: 4, Tail: true,
			Items: []proto.Item{historyItem("c", 3, "three"), historyItem("d", 4, "four")},
		}); err != nil {
			t.Fatal(err)
		}
		want := []string{"a", "b", "c", "d"}
		if got := storedIDs("tail-replay"); !slices.Equal(got, want) {
			t.Fatalf("stored items after same-tail replay = %v, want %v", got, want)
		}
		if got := projectedIDs("tail-replay"); !slices.Equal(got, want) {
			t.Fatalf("projection after same-tail replay = %v, want %v", got, want)
		}
		if got := fullReadIDs("tail-replay", 4); !slices.Equal(got, want) {
			t.Fatalf("full read after same-tail replay = %v, want %v", got, want)
		}
		if got := navIndexIDs("tail-replay", 4); !slices.Equal(got, want) {
			t.Fatalf("navigation index after same-tail replay = %v, want %v", got, want)
		}
	})

	t.Run("generation change retracts prior rows including earliest item", func(t *testing.T) {
		prior := []proto.Item{
			historyItem("e1", 1, "one"), historyItem("e2", 2, "two"), historyItem("e3", 3, "three"),
			historyItem("e4", 4, "four"), historyItem("e5", 5, "five"),
		}
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: "tail-first", History: "h0", Revision: 1, ThroughSeq: 5, Tail: true, Items: prior,
		}); err != nil {
			t.Fatal(err)
		}
		kept := prior[1:3]
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: "tail-first", History: "h1", ExpectedHistory: "h0", Revision: 2,
			FromSeq: 0, ThroughSeq: 5, Tail: true, Items: kept,
		}); err != nil {
			t.Fatal(err)
		}
		want := ids(kept)
		if got := storedIDs("tail-first"); !slices.Equal(got, want) {
			t.Fatalf("stored items after generation change = %v, want %v", got, want)
		}
		if got := projectedIDs("tail-first"); !slices.Equal(got, want) {
			t.Fatalf("projection after generation change = %v, want %v", got, want)
		}
		if got := fullReadIDs("tail-first", 5); !slices.Equal(got, want) {
			t.Fatalf("full read after generation change = %v, want %v", got, want)
		}
		if got := navIndexIDs("tail-first", 5); !slices.Equal(got, want) {
			t.Fatalf("navigation index after generation change = %v, want %v", got, want)
		}
		backfillAll("tail-first")
		if got := storedIDs("tail-first"); !slices.Equal(got, want) {
			t.Fatalf("stored items changed by backfill = %v, want %v", got, want)
		}
		if got := projectedIDs("tail-first"); !slices.Equal(got, want) {
			t.Fatalf("backfill resurrected prior-generation rows: projection = %v, want %v", got, want)
		}
		if got := navIndexIDs("tail-first", 5); !slices.Equal(got, want) {
			t.Fatalf("navigation index after backfill = %v, want %v", got, want)
		}
	})

	t.Run("in-range retraction", func(t *testing.T) {
		items := []proto.Item{
			historyItem("r1", 1, "one"), historyItem("r2", 2, "two"), historyItem("r3", 3, "three"),
			historyItem("r4", 4, "four"), historyItem("r5", 5, "five"),
		}
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: "tail-retract", History: "h1", Revision: 1, ThroughSeq: 5, Tail: true, Items: items,
		}); err != nil {
			t.Fatal(err)
		}
		if err := d.PutConversationSummary(ctx, "box", "tail-retract", "h1", 1, "old compaction summary"); err != nil {
			t.Fatal(err)
		}
		kept := items[:2]
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: "tail-retract", History: "h1", ExpectedHistory: "h1", Revision: 2,
			FromSeq: 0, ThroughSeq: 5, Tail: true, Items: kept,
		}); err != nil {
			t.Fatal(err)
		}
		h, err := d.ConversationHistory(ctx, "box", "tail-retract")
		if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 5 || !logread.Covers(h.Coverage, 0, 5) ||
			!logread.Covers(h.NavigationCoverage, 0, 5) || h.SummaryKnown || h.Summary != "" {
			t.Fatalf("history after retraction = %+v, %v", h, err)
		}
		want := ids(kept)
		if got := storedIDs("tail-retract"); !slices.Equal(got, want) {
			t.Fatalf("stored items after retraction = %v, want %v", got, want)
		}
		if got := projectedIDs("tail-retract"); !slices.Equal(got, want) {
			t.Fatalf("projection after retraction = %v, want %v", got, want)
		}
		if got := fullReadIDs("tail-retract", 5); !slices.Equal(got, want) {
			t.Fatalf("full read after retraction = %v, want %v", got, want)
		}
		if got := navIndexIDs("tail-retract", 5); !slices.Equal(got, want) {
			t.Fatalf("navigation index after retraction = %v, want %v", got, want)
		}
		backfillAll("tail-retract")
		if got := storedIDs("tail-retract"); !slices.Equal(got, want) {
			t.Fatalf("stored items changed by backfill = %v, want %v", got, want)
		}
		if got := projectedIDs("tail-retract"); !slices.Equal(got, want) {
			t.Fatalf("backfill resurrected retracted items: projection = %v, want %v", got, want)
		}
		if got := navIndexIDs("tail-retract", 5); !slices.Equal(got, want) {
			t.Fatalf("navigation index after backfill = %v, want %v", got, want)
		}
	})
}

func TestConversationNavigationBoundedBackfill(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	items := navigationFixtureItems()
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "legacy", History: "h1", Revision: 1, ThroughSeq: 16, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}
	// Simulate a durable history persisted before the projection existed.
	if _, err := d.pool.Exec(ctx, `DELETE FROM conversation_navigation_items WHERE machine_id='box' AND session_id='legacy'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE conversation_histories SET nav_history='',nav_coverage='[]',nav_clear_floor=NULL,
		nav_backfill_seq=0,nav_backfill_position=0,nav_backfill_item='',nav_backfill_done=false
		WHERE machine_id='box' AND session_id='legacy'`); err != nil {
		t.Fatal(err)
	}
	res, err := d.ConversationNavigationIndex(ctx, "box", "legacy", "h1", 16, false, false, nil, nil)
	if err != nil || res.Covered || !res.Backfill {
		t.Fatalf("unprojected history = %+v, %v", res, err)
	}
	steps := 0
	for {
		more, err := d.BackfillConversationNavigation(ctx, "box", "legacy", "h1", 3)
		if err != nil {
			t.Fatalf("backfill step %d: %v", steps, err)
		}
		steps++
		var count int
		if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM conversation_navigation_items
			WHERE machine_id='box' AND session_id='legacy' AND history='h1'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > steps*3 {
			t.Fatalf("backfill step %d projected %d rows, exceeding bounded limit 3", steps, count)
		}
		if !more {
			if count != len(items) {
				t.Fatalf("backfill finished with %d rows, want %d", count, len(items))
			}
			break
		}
		if steps > 10 {
			t.Fatal("bounded backfill did not finish")
		}
	}
	assertNavigationIndexParity(t, d, "box", "legacy", "h1", 16, items, []string{"pending1"}, []string{"a1#0"})
	again, err := d.BackfillConversationNavigation(ctx, "box", "legacy", "h1", 3)
	if err != nil || again {
		t.Fatalf("completed backfill still reports more=%v err=%v", again, err)
	}
}

func TestConversationNavigationCoveredReadsDoNotTouchFullBodies(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	items := navigationFixtureItems()
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "fast", History: "h1", Revision: 1, ThroughSeq: 16, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}
	pending, starred := []string{"pending1"}, []string{"a1#0"}
	assertNavigationIndexParity(t, d, "box", "fast", "h1", 16, items, pending, starred)
	// Remove every full body row: covered projection reads must still answer exactly.
	if _, err := d.pool.Exec(ctx, `DELETE FROM conversation_items WHERE machine_id='box' AND session_id='fast'`); err != nil {
		t.Fatal(err)
	}
	assertNavigationIndexParity(t, d, "box", "fast", "h1", 16, items, pending, starred)
	previewReq := proto.InputPreviewRequest{SessionID: "fast", Highlights: true,
		Positions: []proto.UserInputRef{{ID: "u1#0", Seq: 1}, {ID: "u2#0", Seq: 3}}}
	assertNavigationPreviewParity(t, d, "box", "fast", "h1", items, previewReq)
	meta, err := d.ConversationItemMeta(ctx, "box", "fast", "h1", []string{"a1#0"})
	if err != nil || len(meta) != 1 || meta["a1#0"].Seq != 2 || meta["a1#0"].SourceFingerprint != "fp-a1" {
		t.Fatalf("projection metadata after body deletion = %+v, %v", meta, err)
	}
	// A missing id still falls back cleanly and returns an empty map.
	missing, err := d.ConversationItemMeta(ctx, "box", "fast", "h1", []string{"does-not-exist"})
	if err != nil || len(missing) != 0 {
		t.Fatalf("missing metadata = %+v, %v", missing, err)
	}
}

func TestConversationNavigationUnsafeRowFallsBackUntilComplete(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	partial := []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText,
		Text: strings.Repeat("x", 100000), FullSize: 100000}}
	page := ConversationPage{MachineID: "box", SessionID: "unsafe", History: "h1", Revision: 1,
		FromSeq: 0, ThroughSeq: 1, Tail: true, Items: partial}
	if err := d.PutConversationPage(ctx, page); err != nil {
		t.Fatal(err)
	}
	page.ExpectedHistory = "h1"
	res, err := d.ConversationNavigationIndex(ctx, "box", "unsafe", "h1", 1, false, false, nil, nil)
	if err != nil || res.Covered || res.Backfill {
		t.Fatalf("truncated user row must not be covered: %+v %v", res, err)
	}
	res, err = d.ConversationNavigationIndex(WithTruncatedNavigation(ctx), "box", "unsafe", "h1", 1, true, false, nil, nil)
	if err != nil || !res.Covered || len(res.Index.Inputs) != 1 || res.Index.Inputs[0].Seq != 1 {
		t.Fatalf("a source that is gone must answer from its truncated row: %+v %v", res, err)
	}
	full := []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Full question"}}
	page.Revision, page.Items = 2, full
	if err := d.PutConversationPage(ctx, page); err != nil {
		t.Fatal(err)
	}
	assertNavigationIndexParity(t, d, "box", "unsafe", "h1", 1, full, nil, nil)
	// Replaying the degraded page cannot downgrade a complete stored item's projection.
	page.Revision, page.Items = 3, partial
	if err := d.PutConversationPage(ctx, page); err != nil {
		t.Fatal(err)
	}
	assertNavigationIndexParity(t, d, "box", "unsafe", "h1", 1, full, nil, nil)
}

func BenchmarkConversationNavigationLongConversation(b *testing.B) {
	d := open(b)
	ctx := context.Background()
	const lines = 12000
	items := make([]proto.Item, 0, lines)
	reply := strings.Repeat("answer prose ", 24)
	for seq := 1; seq <= lines; seq++ {
		if seq%2 == 1 {
			items = append(items, proto.Item{ID: "u" + itoaSimple(seq), Seq: seq, Role: "user", Kind: proto.KindText,
				Text: "Question " + itoaSimple(seq) + " with some words about the task"})
		} else {
			items = append(items, proto.Item{ID: "a" + itoaSimple(seq), Seq: seq, Role: "assistant", Kind: proto.KindText,
				Text: reply + itoaSimple(seq)})
		}
	}
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "bench", History: "h1", Revision: 1, ThroughSeq: lines, Tail: true, Items: items,
	}); err != nil {
		b.Fatal(err)
	}
	b.Run("projection-full-index", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			res, err := d.ConversationNavigationIndex(ctx, "box", "bench", "h1", lines, false, false, nil, nil)
			if err != nil || !res.Covered || res.Index.Total != lines/2 {
				b.Fatalf("projection read: %+v %v", res, err)
			}
		}
	})
	b.Run("projection-highlights-meta", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			res, err := d.ConversationNavigationIndex(ctx, "box", "bench", "h1", lines, true, true, nil, nil)
			if err != nil || !res.Covered || res.Index.Total == 0 {
				b.Fatalf("projection highlights: %+v %v", res, err)
			}
		}
	})
	b.Run("full-body-scan", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			var all []proto.Item
			after := 0
			for {
				rows, err := d.ConversationItems(ctx, "box", "bench", "h1", after, lines, 5000, false)
				if err != nil {
					b.Fatal(err)
				}
				if len(rows) == 0 {
					break
				}
				for _, row := range rows {
					all = append(all, row.Item)
				}
				after = rows[len(rows)-1].Item.Seq
				if len(rows) < 5000 {
					break
				}
			}
			if len(transcript.UserInputPositions(all)) != lines/2 {
				b.Fatal("full-body scan changed the expected input count")
			}
		}
	})
}

func itoaSimple(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

var _ = logwire.Range{}
