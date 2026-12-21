package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func historyDB(t *testing.T) (*DB, string) {
	t.Helper()
	// A copy of the manager template this binary migrated once, the same schema as a fresh migration: migrating each
	// database from nothing made TestManualConversationInputResolutionCASAuditAndIdempotency take 11 s under load.
	url := migratedDatabase(t, ManagerSet)
	d, err := Open(context.Background(), url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d, url
}

func historyItem(id string, seq int, text string) proto.Item {
	return proto.Item{ID: id, Seq: seq, Role: "user", Kind: proto.KindText, Text: text}
}

func TestConversationHistoryDurabilityReplayOrderAndGeneration(t *testing.T) {
	d, url := historyDB(t)
	ctx := context.Background()
	p := ConversationPage{MachineID: "box", SessionID: "chat", History: "h1", Revision: 10,
		ThroughSeq: 10, Tail: true, Items: []proto.Item{
			historyItem("z", 2, "same words"), historyItem("a", 2, "second block"), historyItem("b", 8, "same words"),
		}}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.ExpectedHistory = "h1"
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	// A new connection/process sees the actual committed data, not an in-memory cache.
	restarted, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	h, err := restarted.ConversationHistory(ctx, "box", "chat")
	if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 10 || !logread.Covers(h.Coverage, 0, 10) {
		t.Fatalf("durable coverage %+v, %v", h, err)
	}
	rows, err := restarted.ConversationItems(ctx, "box", "chat", "h1", 0, 10, 1, false)
	if err != nil || len(rows) != 2 || rows[0].Item.ID != "z" || rows[1].Item.ID != "a" {
		t.Fatalf("source line split or reordered: %+v %v", rows, err)
	}
	rows, err = restarted.ConversationItems(ctx, "box", "chat", "h1", 0, 10, 100, true)
	if err != nil || len(rows) != 3 {
		t.Fatalf("replay duplicated rows or identical text lost: %d %v", len(rows), err)
	}
	// Replacement deletes the old generation and fences an earlier in-flight fetch.
	newPage := ConversationPage{MachineID: "box", SessionID: "chat", History: "h2", ExpectedHistory: "h1", ThroughSeq: 1, Tail: true,
		Items: []proto.Item{historyItem("new", 1, "replacement")}}
	if err := d.PutConversationPage(ctx, newPage); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationPage(ctx, p); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("late generation accepted: %v", err)
	}
	if _, err := d.ConversationItems(ctx, "box", "chat", "h1", 0, 10, 100, false); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("old reader accepted: %v", err)
	}
	rows, err = d.ConversationItems(ctx, "box", "chat", "h2", 0, 10, 100, false)
	if err != nil || len(rows) != 1 || rows[0].Item.ID != "new" {
		t.Fatalf("mixed generations: %+v %v", rows, err)
	}
}

func TestConversationHistoryPartialEmptyAndBoundedUpgrade(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	p := ConversationPage{MachineID: "box", SessionID: "chat", History: "h1", ThroughSeq: 20, Tail: true,
		Items: []proto.Item{historyItem("big", 18, strings.Repeat("x", 100000))}}
	p.FromSeq = 10
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	h, err := d.ConversationHistory(ctx, "box", "chat")
	if err != nil || logread.Covers(h.Coverage, 0, 20) {
		t.Fatalf("tail called complete: %+v %v", h, err)
	}
	rows, err := d.ConversationItems(ctx, "box", "chat", "h1", 0, 20, 100, false)
	if err != nil || len(rows) != 1 || rows[0].Complete {
		t.Fatalf("overflow not referenced: %+v %v", rows, err)
	}
	raw, _ := json.Marshal(rows[0].Item)
	if len(raw) > logwire.MaxItemBytes || rows[0].SourceBytes < 100000 {
		t.Fatal("unbounded stored payload or lost source size")
	}
	p.FromSeq, p.ThroughSeq, p.Tail = 0, 10, false
	p.ExpectedHistory = "h1"
	p.Items = []proto.Item{historyItem("small", 3, "full")}
	p.Items[0].FullSize = 100
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	h, err = d.ConversationHistory(ctx, "box", "chat")
	if err != nil || !logread.Covers(h.Coverage, 0, 20) {
		t.Fatalf("prefix did not reconcile: %+v %v", h, err)
	}
	// A complete item upgrades a truncated page, and replay cannot downgrade it.
	rows, err = d.ConversationItems(ctx, "box", "chat", "h1", 0, 10, 100, false)
	if err != nil || len(rows) != 1 || rows[0].Complete {
		t.Fatalf("truncated row called complete: %+v %v", rows, err)
	}
	p.Items[0].FullSize = 0
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.FromSeq, p.ThroughSeq = 0, 10
	p.Items[0].FullSize = 100
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	rows, _ = d.ConversationItems(ctx, "box", "chat", "h1", 0, 10, 100, false)
	if len(rows) != 1 || !rows[0].Complete || rows[0].Item.FullSize != 0 {
		t.Fatal("degraded a complete item")
	}
	p.SessionID, p.Items, p.ThroughSeq, p.Tail = "empty", nil, 0, true
	p.History, p.ExpectedHistory = "", ""
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	h, err = d.ConversationHistory(ctx, "box", "empty")
	if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 0 {
		t.Fatalf("empty versus missing lost: %+v %v", h, err)
	}
	stats, err := d.ConversationHistoryStats(ctx)
	if err != nil || stats.Conversations != 2 || stats.Items != 2 || stats.Incomplete != 1 || stats.PayloadBytes <= 0 {
		t.Fatalf("aggregate growth evidence %+v %v", stats, err)
	}
}

func TestConversationHistoryTailInvalidationAndStaleRevision(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	p := ConversationPage{MachineID: "box", SessionID: "chat", History: "h1", Revision: 100, ThroughSeq: 1, Tail: true,
		Items: []proto.Item{historyItem("first", 1, "first")}}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.ExpectedHistory, p.Revision, p.FromSeq, p.ThroughSeq, p.Tail = "h1", 200, 1, 2, false
	p.Items = []proto.Item{historyItem("next", 2, "next")}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	h, err := d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h.TailSeq != nil {
		t.Fatalf("old tail survived new revision: %+v %v", h, err)
	}
	p.Revision, p.Tail = 100, true
	if err := d.PutConversationPage(ctx, p); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("stale revision accepted: %v", err)
	}
	p.Revision, p.History = 200, "h2"
	if err := d.PutConversationPage(ctx, p); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("partial replacement accepted: %v", err)
	}
}

func TestConversationHistoryNonTailOlderRevisionMergesWithoutLosingTail(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	tailPage := ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", Revision: 200,
		FromSeq: 5, ThroughSeq: 10, Tail: true,
		Items: []proto.Item{historyItem("tail", 8, "latest")},
	}
	if err := d.PutConversationPage(ctx, tailPage); err != nil {
		t.Fatal(err)
	}
	// Backfilling an older non-tail range in the same generation while newer turns already
	// bumped revision must succeed, keep the newer revision, and preserve tail_seq.
	older := ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", ExpectedHistory: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 5, Tail: false,
		Items: []proto.Item{historyItem("old", 2, "earlier")},
	}
	if err := d.PutConversationPage(ctx, older); err != nil {
		t.Fatalf("older non-tail backfill rejected: %v", err)
	}
	h, err := d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h == nil || h.Revision != 200 || h.TailSeq == nil || *h.TailSeq != 10 || !logread.Covers(h.Coverage, 0, 10) {
		t.Fatalf("unexpected history after non-tail backfill: %+v %v", h, err)
	}
	// A zero-revision non-tail write must never downgrade the stored revision or drop tail_seq.
	older.Revision = 0
	if err := d.PutConversationPage(ctx, older); err != nil {
		t.Fatalf("zero-revision non-tail write rejected: %v", err)
	}
	h, err = d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h == nil || h.Revision != 200 || h.TailSeq == nil || *h.TailSeq != 10 {
		t.Fatalf("zero-revision write downgraded history: %+v %v", h, err)
	}
	// A stale tail write in the same generation is still rejected.
	staleTail := tailPage
	staleTail.ExpectedHistory, staleTail.Revision, staleTail.ThroughSeq = "h1", 100, 9
	staleTail.Items = []proto.Item{historyItem("stale", 7, "stale")}
	if err := d.PutConversationPage(ctx, staleTail); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("stale tail write accepted: %v", err)
	}
}

func TestConversationHistoryKeepsJSONToolBytesIncludingNUL(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	it := historyItem("tool-result", 1, "literal \\u0000 and NUL \x00 stay distinct")
	it.Kind = proto.KindToolResult
	it.ToolInput = json.RawMessage(`{"literal":"\\u0000","nul":"\u0000","number":9007199254740993}`)
	p := ConversationPage{MachineID: "box", SessionID: "chat", History: "h1", ThroughSeq: 1, Tail: true, Items: []proto.Item{it}}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	rows, err := d.ConversationItems(ctx, "box", "chat", "h1", 0, 1, 100, false)
	if err != nil || len(rows) != 1 || rows[0].Item.Text != it.Text || string(rows[0].Item.ToolInput) != string(it.ToolInput) {
		t.Fatalf("tool bytes changed or JSONB rejected an escaped NUL: %+v %v", rows, err)
	}
	const want = `{"id":"tool-result","seq":1,"role":"user","kind":"tool_result","text":"literal \\u0000 and NUL \u0000 stay distinct","tool_input":{"literal":"\\u0000","nul":"\u0000","number":9007199254740993}}`
	var stored []byte
	if err := d.pool.QueryRow(ctx, `SELECT payload FROM conversation_items WHERE item_id='tool-result'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if string(stored) != want || rows[0].SourceBytes != len(want) || !rows[0].Complete {
		t.Fatalf("stored %s, source bytes %d, complete %v", stored, rows[0].SourceBytes, rows[0].Complete)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE conversation_items SET payload=$1`, []byte(strings.Repeat("x", logwire.MaxItemBytes+1))); err == nil {
		t.Fatal("database did not enforce the payload ceiling")
	}
}

func TestConversationHighlightsFilterAndFence(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	const answer = "yes\x00"
	p := ConversationPage{MachineID: "box", SessionID: "chat", History: "h1", ThroughSeq: 10, Tail: true, Items: []proto.Item{
		historyItem("z", 1, "Question"), historyItem("a", 1, "Same line"),
		{ID: "ordinary", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Answer"},
		{ID: "call", Seq: 2, Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "read"},
		{ID: "output", Seq: 3, Kind: proto.KindToolResult, ToolUseID: "read", Text: strings.Repeat("x", 60000) + "\x00"},
		{ID: "decision", Seq: 4, Kind: proto.KindToolUse, ToolName: "mcp__persona__ask_user", ToolUseID: "ask"},
		{ID: "answer", Seq: 5, Kind: proto.KindToolResult, ToolUseID: "ask", Text: answer},
		{ID: "pending", Seq: 6, Kind: proto.KindToolUse, ToolName: "Write", ToolUseID: "write"},
		{ID: "star", Seq: 7, Kind: proto.KindToolResult, ToolUseID: "read"},
		{ID: "wake", Seq: 8, Kind: proto.KindNotice, Wake: true},
		{ID: "promotion", Seq: 9, Kind: proto.KindNotice, SupervisionUser: true},
		historyItem("later", 10, "Outside the window"),
	}}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	rows, err := d.pool.Query(ctx, conversationHighlightsQuery, "box", "chat", 9, []string{"%ask_user"}, []string{"write"}, []string{"star"}, 0, []string{})
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		row, err := logread.ScanItem(rows)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, row.Item.ID)
		if row.Item.ID == "answer" && row.Item.Text != answer {
			t.Fatalf("decision result changed: %q", row.Item.Text)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"z", "a", "decision", "answer", "pending", "star", "wake", "promotion"}
	if !slices.Equal(ids, want) {
		t.Fatalf("candidates = %v, want %v", ids, want)
	}
	if _, err := d.ConversationHighlights(ctx, "box", "chat", "stale", 9, nil, nil); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("wrong generation: %v", err)
	}
}

func TestConversationSummaryIsBoundedAndGenerationFenced(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	p := ConversationPage{MachineID: "box", SessionID: "chat", History: "h1", Revision: 10, ThroughSeq: 0, Tail: true}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationSummary(ctx, "box", "chat", "h1", 10, "source compaction"); err != nil {
		t.Fatal(err)
	}
	h, err := d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h.Summary != "source compaction" || !h.SummaryKnown {
		t.Fatalf("summary %+v %v", h, err)
	}
	if err := d.PutConversationSummary(ctx, "box", "chat", "h1", 9, "stale"); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("stale summary accepted: %v", err)
	}
	if err := d.PutConversationSummary(ctx, "box", "chat", "h1", 10, strings.Repeat("x", logwire.MaxItemBytes+1)); err == nil {
		t.Fatal("unbounded summary")
	}
	p.ExpectedHistory, p.History = "h1", "h2"
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	h, err = d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h.Summary != "" || h.SummaryKnown {
		t.Fatalf("old summary survived replacement %+v %v", h, err)
	}
	if err := d.PutConversationSummary(ctx, "box", "chat", "h1", 10, "late"); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("old generation summary accepted: %v", err)
	}
}

func TestConversationDeletionCascadesAndFencesConcurrentHistory(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	p := ConversationPage{MachineID: "box", SessionID: "chat", History: "h1", ThroughSeq: 1, Tail: true,
		Items: []proto.Item{historyItem("i1", 1, "private content")}}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.ExpectedHistory = "h1"
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := d.PutConversationPage(ctx, p)
			if err != nil && !errors.Is(err, ErrConversationDeleted) {
				t.Errorf("concurrent ingestion: %v", err)
			}
		}()
	}
	if err := d.PutConversationDeletion(ctx, "box", "chat", json.RawMessage(`{"session_id":"chat"}`)); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if err := d.PutConversationPage(ctx, p); !errors.Is(err, ErrConversationDeleted) {
		t.Fatalf("recreated deleted content: %v", err)
	}
	var remaining int
	if err := d.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM conversation_histories)+(SELECT count(*) FROM conversation_items)`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("deleted rows/references remain: %d %v", remaining, err)
	}
}

func TestConversationItemMeta(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	ts1 := time.Date(2026, 11, 30, 8, 10, 0, 0, time.UTC)
	ts2 := time.Date(2026, 11, 30, 8, 12, 30, 0, time.UTC)
	p := ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", Revision: 1, ThroughSeq: 5, Tail: true,
		Items: []proto.Item{
			{ID: "u1#0", Seq: 1, TS: ts1, Role: "user", Kind: proto.KindText, Text: "First turn"},
			{ID: "line2#0", Seq: 2, TS: ts2, Role: "assistant", Kind: proto.KindText, Text: "Answer", SourceFingerprint: "0123456789abcdef0123456789abcdef"},
		},
	}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	meta, err := d.ConversationItemMeta(ctx, "box", "chat", "h1", []string{"u1#0", "line2#0", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if len(meta) != 2 {
		t.Fatalf("expected 2 metadata rows, got %+v", meta)
	}
	if got := meta["u1#0"]; got.Seq != 1 || !got.TS.Equal(ts1) || got.SourceFingerprint != "" {
		t.Fatalf("unexpected u1#0 meta: %+v", got)
	}
	if got := meta["line2#0"]; got.Seq != 2 || !got.TS.Equal(ts2) || got.SourceFingerprint != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("unexpected line2#0 meta: %+v", got)
	}
	// Wrong history generation returns empty map cleanly.
	stale, err := d.ConversationItemMeta(ctx, "box", "chat", "h-old", []string{"u1#0"})
	if err != nil || len(stale) != 0 {
		t.Fatalf("expected empty result for stale history, got %+v err=%v", stale, err)
	}
}

// A page the database already holds is not written again: its rows and checkpoint keep their tuple (no dead tuple,
// no WAL), while a changed row and a new end are still stored.
func TestConversationPageReplayLeavesUnchangedRowsAlone(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	p := ConversationPage{MachineID: "box", SessionID: "chat", History: "h1", Revision: 10, ThroughSeq: 3, Tail: true,
		Items: []proto.Item{historyItem("a", 1, "one"), historyItem("b", 2, "two"), historyItem("c", 3, "three")}}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	versions := func() (map[string]string, string) {
		t.Helper()
		rows, err := d.pool.Query(ctx, `SELECT item_id, xmin::text FROM conversation_items WHERE machine_id='box' AND session_id='chat'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, x string
			if err := rows.Scan(&id, &x); err != nil {
				t.Fatal(err)
			}
			out[id] = x
		}
		var checkpoint string
		if err := d.pool.QueryRow(ctx, `SELECT xmin::text FROM conversation_histories WHERE machine_id='box' AND session_id='chat'`).Scan(&checkpoint); err != nil {
			t.Fatal(err)
		}
		return out, checkpoint
	}
	rowsBefore, checkpointBefore := versions()
	p.ExpectedHistory = "h1"
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	rowsAfter, checkpointAfter := versions()
	if checkpointAfter != checkpointBefore {
		t.Fatal("replaying the same page rewrote the checkpoint")
	}
	for id, x := range rowsBefore {
		if rowsAfter[id] != x {
			t.Fatalf("replaying the same page rewrote row %s", id)
		}
	}

	p.Revision, p.ThroughSeq = 11, 4
	p.Items = []proto.Item{historyItem("c", 3, "three, edited"), historyItem("d", 4, "four")}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	rowsAfter, checkpointAfter = versions()
	if checkpointAfter == checkpointBefore || rowsAfter["c"] == rowsBefore["c"] || rowsAfter["d"] == "" || rowsAfter["a"] != rowsBefore["a"] {
		t.Fatalf("changed page: rows %v -> %v, checkpoint %s -> %s", rowsBefore, rowsAfter, checkpointBefore, checkpointAfter)
	}
	h, err := d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h.Revision != 11 || h.TailSeq == nil || *h.TailSeq != 4 {
		t.Fatalf("checkpoint: %+v %v", h, err)
	}
	row, err := d.ConversationItem(ctx, "box", "chat", "h1", "c")
	if err != nil || row == nil || row.Item.Text != "three, edited" {
		t.Fatalf("edited row: %+v %v", row, err)
	}
}

// planNode is the part of EXPLAIN (ANALYZE, FORMAT JSON) the plan-shape test reads.
type planNode struct {
	NodeType      string     `json:"Node Type"`
	RelationName  string     `json:"Relation Name"`
	ActualLoops   float64    `json:"Actual Loops"`
	RowsRemovedJF float64    `json:"Rows Removed by Join Filter"`
	Plans         []planNode `json:"Plans"`
}

// A page read must stay one bounded index range scan even when the planner knows nothing about the conversation:
// a session created after the last ANALYZE (a logical conversation's new segment after an engine switch) used to
// get a nested-loop semi join that re-ran the LIMIT subquery for every row of the range, and timed /items out at
// 29.5 s before the node was ever asked.
func TestConversationItemsPlanStaysBoundedWithoutStatistics(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	// The statistics know one small conversation only.
	if err := d.PutConversationPage(ctx, ConversationPage{MachineID: "box", SessionID: "old", History: "h1", ThroughSeq: 2, Tail: true,
		Items: []proto.Item{historyItem("a", 1, "one"), historyItem("b", 2, "two")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `ANALYZE conversation_histories, conversation_items`); err != nil {
		t.Fatal(err)
	}
	// Then a new conversation with 3,000 lines of three blocks each arrives before autovacuum analyzes it again.
	const lines = 3000
	if _, err := d.pool.Exec(ctx, `INSERT INTO conversation_histories(machine_id,session_id,history,tail_seq) VALUES('box','segment','h1',$1)`, lines); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO conversation_items(machine_id,session_id,item_id,seq,position,payload,complete,source_bytes)
		SELECT 'box','segment','i'||s||'-'||p,s,p,convert_to(json_build_object('id','i'||s||'-'||p,'seq',s,'kind','text','role','user','text','x')::text,'UTF8'),true,1
		FROM generate_series(1,$1::int) s, generate_series(0,2) p`, lines); err != nil {
		t.Fatal(err)
	}
	reads := []struct {
		name                  string
		after, through, limit int
		newest                bool
		first, last           int
	}{
		{"newest page", 0, lines, 80, true, lines - 26, lines},
		{"newest turns", 0, lines, 2000, true, lines - 666, lines},
		{"older page", 0, 2000, 80, true, 2000 - 26, 2000},
		{"after the reader's end", 1000, lines, 500, false, 1001, 1167},
		{"a frozen segment's range", 1000, 1400, 1000, false, 1001, 1334},
		{"a user-input index batch", 0, lines, 5000, false, 1, 1667},
	}
	for _, r := range reads {
		rows, err := d.ConversationItems(ctx, "box", "segment", "h1", r.after, r.through, r.limit, r.newest)
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		// Whole sequence groups, in order, exactly the run the limit picked.
		if want := (r.last - r.first + 1) * 3; len(rows) != want || rows[0].Item.Seq != r.first || rows[len(rows)-1].Item.Seq != r.last {
			t.Fatalf("%s: %d rows %d..%d, want %d rows %d..%d", r.name, len(rows), rows[0].Item.Seq, rows[len(rows)-1].Item.Seq, want, r.first, r.last)
		}
		for i := 1; i < len(rows); i++ {
			a, b := rows[i-1].Item, rows[i].Item
			if a.Seq > b.Seq || a.Seq == b.Seq && a.ID >= b.ID {
				t.Fatalf("%s: rows out of order at %d: %s then %s", r.name, i, a.ID, b.ID)
			}
		}
		var raw []byte
		if err := d.pool.QueryRow(ctx, `EXPLAIN (ANALYZE, FORMAT JSON) `+conversationItemsQuery(r.newest),
			"box", "segment", "h1", r.after, r.through, r.limit).Scan(&raw); err != nil {
			t.Fatalf("%s: explain: %v", r.name, err)
		}
		var plans []struct {
			Plan planNode `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("%s: explain output %s: %v", r.name, raw, err)
		}
		var walk func(n planNode)
		walk = func(n planNode) {
			if n.RelationName == "conversation_items" && n.ActualLoops > 1 {
				t.Errorf("%s: %s on conversation_items runs %v times (rows removed by join filter %v): the page is re-read per row\n%s",
					r.name, n.NodeType, n.ActualLoops, n.RowsRemovedJF, raw)
			}
			for _, c := range n.Plans {
				walk(c)
			}
		}
		walk(plans[0].Plan)
	}
}

func TestConversationItemsContaining(t *testing.T) {
	d, _ := historyDB(t)
	ctx := context.Background()
	items := []proto.Item{
		historyItem("i1", 1, "first wake feed_turn_target"),
		historyItem("i2", 2, "unrelated turn"),
		historyItem("i3", 3, "second mention feed_turn_target"),
		historyItem("i4", 4, "later turn feed_turn_other"),
	}
	if err := d.PutConversationPage(ctx, ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", ThroughSeq: 4, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}

	got, err := d.ConversationItemsContaining(ctx, "box", "chat", "h1", 0, 4, []byte("feed_turn_target"), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Item.ID != "i3" || got[1].Item.ID != "i1" {
		t.Fatalf("got %+v, want [i3 i1] newest-first", got)
	}

	bounded, err := d.ConversationItemsContaining(ctx, "box", "chat", "h1", 0, 2, []byte("feed_turn_target"), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(bounded) != 1 || bounded[0].Item.ID != "i1" {
		t.Fatalf("bounded got %+v, want [i1]", bounded)
	}

	limited, err := d.ConversationItemsContaining(ctx, "box", "chat", "h1", 0, 4, []byte("feed_turn_target"), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited) != 1 || limited[0].Item.ID != "i3" {
		t.Fatalf("limited got %+v, want [i3]", limited)
	}

	if _, err := d.ConversationItemsContaining(ctx, "box", "chat", "h-stale", 0, 4, []byte("feed_turn_target"), 10); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("stale generation err = %v, want ErrConversationHistoryChanged", err)
	}
}

// PutConversationPage fences observed tail_seq and tail regressions in the row-locked transaction, so two managers
// writing the same generation/revision cannot hide a newer end behind a slower older delta.
func TestConversationHistoryTailFenceAtomicCAS(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	seed := ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 6, Tail: true,
	}
	if err := d.PutConversationPage(ctx, seed); err != nil {
		t.Fatal(err)
	}
	observed6 := 6
	next := ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", ExpectedHistory: "h1", Revision: 101,
		FromSeq: 6, ThroughSeq: 7, Tail: true, ObservedTailSeq: &observed6,
		Items: []proto.Item{historyItem("i7", 7, "seven")},
	}
	if err := d.PutConversationPage(ctx, next); err != nil {
		t.Fatalf("observed tail write rejected: %v", err)
	}
	// A slower delta based on the old observed tail is rejected inside the transaction even when its observed
	// tail advanced only to its own through seq.
	stale := next
	if err := d.PutConversationPage(ctx, stale); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("stale observed tail accepted: %v", err)
	}
	h, err := d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 7 || h.Revision != 101 {
		t.Fatalf("stale write changed history: %+v %v", h, err)
	}
	// No same-generation tail write may move tail_seq backwards, even with a newer revision and no observed fence.
	lower := ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", ExpectedHistory: "h1", Revision: 102,
		FromSeq: 0, ThroughSeq: 5, Tail: true,
	}
	if err := d.PutConversationPage(ctx, lower); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("tail regression accepted: %v", err)
	}
	h, err = d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 7 || h.Revision != 101 {
		t.Fatalf("tail regression changed history: %+v %v", h, err)
	}
	// A newer tail write advances normally, and older non-tail backfills still merge without touching the tail.
	newer := ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", ExpectedHistory: "h1", Revision: 102,
		FromSeq: 7, ThroughSeq: 9, Tail: true, Items: []proto.Item{historyItem("i9", 9, "nine")},
	}
	if err := d.PutConversationPage(ctx, newer); err != nil {
		t.Fatalf("advancing tail rejected: %v", err)
	}
	older := ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", ExpectedHistory: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 5, Tail: false, Items: []proto.Item{historyItem("i2", 2, "earlier")},
	}
	if err := d.PutConversationPage(ctx, older); err != nil {
		t.Fatalf("older non-tail backfill rejected: %v", err)
	}
	h, err = d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 9 || h.Revision != 102 || !logread.Covers(h.Coverage, 0, 9) {
		t.Fatalf("history after backfill = %+v %v", h, err)
	}
	// Two concurrent same-revision writers both observed tail 7; the transaction row lock lets exactly one advance
	// and rejects the other with ErrConversationHistoryChanged.
	for i := range 6 {
		sid := fmt.Sprintf("cas-%d", i)
		if err := d.PutConversationPage(ctx, ConversationPage{
			MachineID: "box", SessionID: sid, History: "h1", Revision: 100,
			FromSeq: 0, ThroughSeq: 7, Tail: true,
		}); err != nil {
			t.Fatal(err)
		}
		observed := 7
		start := make(chan struct{})
		type outcome struct {
			through int
			err     error
		}
		outcomes := make(chan outcome, 2)
		for _, through := range []int{8, 9} {
			go func(through int) {
				<-start
				err := d.PutConversationPage(ctx, ConversationPage{
					MachineID: "box", SessionID: sid, History: "h1", ExpectedHistory: "h1", Revision: 100,
					FromSeq: 7, ThroughSeq: through, Tail: true, ObservedTailSeq: &observed,
					Items: []proto.Item{historyItem(fmt.Sprintf("%s-i%d", sid, through), through, "concurrent")},
				})
				outcomes <- outcome{through: through, err: err}
			}(through)
		}
		close(start)
		successes, winner := 0, 0
		for range 2 {
			res := <-outcomes
			if res.err == nil {
				successes++
				winner = res.through
			} else if !errors.Is(res.err, ErrConversationHistoryChanged) {
				t.Fatalf("concurrent CAS error = %v", res.err)
			}
		}
		if successes != 1 {
			t.Fatalf("concurrent CAS successes = %d, want 1", successes)
		}
		h, err := d.ConversationHistory(ctx, "box", sid)
		if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != winner {
			t.Fatalf("concurrent CAS tail = %+v %v, want %d", h, err, winner)
		}
	}
}

// A summary checkpoint is fenced to the exact tail it was read at, so a stale handoff summary cannot verify for a
// newer same-generation compaction boundary.
func TestConversationSummaryTailFence(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	p := ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", Revision: 10,
		FromSeq: 0, ThroughSeq: 5, Tail: true,
	}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationSummaryAtTail(ctx, "box", "chat", "h1", 10, 5, "tail five"); err != nil {
		t.Fatalf("tail-matched summary rejected: %v", err)
	}
	compact := ConversationPage{
		MachineID: "box", SessionID: "chat", History: "h1", ExpectedHistory: "h1", Revision: 10,
		FromSeq: 5, ThroughSeq: 7, Tail: true,
		Items: []proto.Item{{ID: "c", Seq: 7, Role: "system", Kind: "compact_boundary", Compact: &proto.Compact{Trigger: "auto"}}},
	}
	if err := d.PutConversationPage(ctx, compact); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationSummaryAtTail(ctx, "box", "chat", "h1", 10, 5, "stale"); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("stale tail summary accepted: %v", err)
	}
	h, err := d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h == nil || h.SummaryKnown || h.TailSeq == nil || *h.TailSeq != 7 {
		t.Fatalf("stale summary changed history: %+v %v", h, err)
	}
	if err := d.PutConversationSummaryAtTail(ctx, "box", "chat", "h1", 10, 7, "fresh"); err != nil {
		t.Fatal(err)
	}
	h, err = d.ConversationHistory(ctx, "box", "chat")
	if err != nil || h == nil || !h.SummaryKnown || h.Summary != "fresh" {
		t.Fatalf("tail-matched summary not stored: %+v %v", h, err)
	}
}
