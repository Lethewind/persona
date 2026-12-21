package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestConversationProjectionReleasesBetweenBatches(t *testing.T) {
	d, url := historyDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	p := ConversationPage{MachineID: "box", SessionID: "history", History: "first", ThroughSeq: 1030, Tail: true}
	for i := 1; i <= p.ThroughSeq; i++ {
		p.Items = append(p.Items, historyItem(fmt.Sprint(i), i, "Message"))
	}
	p.Items[255] = proto.Item{ID: "call", Seq: 256, Kind: proto.KindToolUse, ToolName: "ask_user", ToolUseID: "question"}
	p.Items[256] = proto.Item{ID: "answer", Seq: 257, Kind: proto.KindToolResult, ToolUseID: "question", Text: "Yes"}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	reader, err := Open(ctx, url, ManagerSet, WithMaxConns(1), WithRolePool(PoolBackground, 1))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	read := func(ctx context.Context) (proto.UserInputIndex, error) {
		return reader.ConversationHighlights(ctx, p.MachineID, p.SessionID, p.History, p.ThroughSeq, nil, nil)
	}
	fg, bg := reader.pool.primary, reader.pool.pick(Background(ctx))
	var checkpoint string
	page := func() error {
		_, err := reader.readConversationPage(ctx, "box", "history", "first", &checkpoint, conversationItemsQuery(false), "box", "history", "first", 0, 1, 1)
		return err
	}
	if err := page(); err != nil {
		t.Fatal(err)
	}
	correction := p
	correction.ExpectedHistory = p.History
	correction.ThroughSeq, correction.Tail = 1, false
	correction.Items = []proto.Item{historyItem("1", 1, "Correction")}
	if err := d.PutConversationPage(ctx, correction); err != nil {
		t.Fatal(err)
	}
	if err := page(); !errors.Is(err, ErrConversationHistoryChanged) {
		t.Fatalf("accepted mixed checkpoints: %v", err)
	}
	before := fg.p.Stat().AcquireCount()
	projected, err := read(ctx)
	if err != nil || projected.Total == 0 || fg.p.Stat().AcquireCount()-before < 2 {
		t.Fatalf("projection did not page: %v", err)
	}
	for _, newest := range []bool{false, true} {
		before = fg.p.Stat().AcquireCount()
		rows, err := reader.ConversationItems(ctx, "box", "history", "first", 0, p.ThroughSeq, 520, newest)
		if err != nil || len(rows) != 520 || fg.p.Stat().AcquireCount()-before < 3 {
			t.Fatalf("paged items: %d %v", len(rows), err)
		}
		first := 1
		if newest {
			first = p.ThroughSeq - len(rows) + 1
		}
		for i, row := range rows {
			if row.Item.Seq != first+i {
				t.Fatalf("order at %d: %d", i, row.Item.Seq)
			}
		}
	}
	if _, err := d.pool.Exec(ctx, `UPDATE conversation_histories SET nav_history=''`); err != nil {
		t.Fatal(err)
	}
	before = bg.p.Stat().AcquireCount()
	fallback, err := read(ctx)
	if err != nil || bg.p.Stat().AcquireCount()-before < 4 || fallback.Total != projected.Total {
		t.Fatalf("fallback: %d projected: %d err=%v", fallback.Total, projected.Total, err)
	}
	for i, pos := range projected.Inputs {
		if !pos.Equal(fallback.Inputs[i]) {
			t.Fatalf("mismatch at %d: %+v %+v", i, pos, fallback.Inputs[i])
		}
	}
	for _, role := range []PoolRole{PoolPrimary, PoolBackground} {
		held, err := reader.pool.Acquire(WithRole(ctx, role))
		if err != nil {
			t.Fatal(err)
		}
		wait, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			if role == PoolPrimary {
				_, err := reader.ConversationItems(wait, "box", "history", "first", 0, 1030, 10, true)
				done <- err
			} else {
				_, err := read(wait)
				done <- err
			}
		}()
		pool := reader.pool.pick(WithRole(ctx, role))
		for pool.waiting.Load() == 0 && ctx.Err() == nil {
			<-time.After(time.Millisecond)
		}
		stop()
		err = <-done
		held.Release()
		if !errors.Is(err, context.Canceled) || pool.waiting.Load() != 0 || pool.p.Stat().AcquiredConns() != 0 {
			t.Fatalf("wait cancellation: %v", err)
		}
	}
}

// Two positions at each boundary must survive both keyset scans and the
// whole-line widening of the item query in either direction.
func TestConversationProjectionTiesAndInvalidation(t *testing.T) {
	d, _ := historyDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	p := ConversationPage{MachineID: "box", SessionID: "ties", History: "first", ThroughSeq: 1030, Tail: true}
	for i := 1; i <= p.ThroughSeq; i++ {
		seq := i
		if i == 257 || i == 1025 {
			seq--
		}
		p.Items = append(p.Items, historyItem(fmt.Sprint(i), seq, "Message"))
	}
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, newest := range []bool{false, true} {
		rows, err := d.ConversationItems(ctx, "box", "ties", "first", 0, p.ThroughSeq, len(p.Items), newest)
		if err != nil || len(rows) != len(p.Items) {
			t.Fatalf("tie page: %d %v", len(rows), err)
		}
		for i, row := range rows {
			if row.Item.ID != p.Items[i].ID {
				t.Fatalf("position %d returned %s", i, row.Item.ID)
			}
		}
	}
	assertNavigationIndexParity(t, d, "box", "ties", "first", p.ThroughSeq, p.Items, nil, nil)
	for _, fallback := range []bool{false, true} {
		table := "conversation_navigation_items"
		if fallback {
			table = "conversation_items"
			if _, err := d.pool.Exec(ctx, `UPDATE conversation_histories SET nav_history=''`); err != nil {
				t.Fatal(err)
			}
		}
		// Stop the first page after its checkpoint SELECT. Publish a new
		// checkpoint before letting that snapshot finish scanning the page.
		blocker, err := d.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback(ctx)
		if _, err := blocker.Exec(ctx, `LOCK TABLE `+table+` IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			if fallback {
				_, err := d.ConversationHighlights(ctx, "box", "ties", "first", p.ThroughSeq, nil, nil)
				done <- err
			} else {
				_, err := d.ConversationNavigationIndex(ctx, "box", "ties", "first", p.ThroughSeq, true, true, nil, nil)
				done <- err
			}
		}()
		waitForPGBackendLock(t, d, ctx, "%FROM "+table+"%", done)
		if _, err := blocker.Exec(ctx, `UPDATE conversation_histories SET revision=revision+1`); err != nil {
			t.Fatal(err)
		}
		if err := blocker.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, ErrConversationHistoryChanged) {
			t.Fatalf("%s mixed snapshots: %v", table, err)
		}
	}
}

func TestConversationProjectionFiltersPriorToolResults(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	if d.pool.pick(Background(ctx)) != d.pool.primary {
		t.Fatal("expected a single pool")
	}
	p := ConversationPage{MachineID: "box", SessionID: "tools", History: "first", ThroughSeq: 9000, Tail: true}
	p.Items = append(p.Items, historyItem("question", 1, "Question"))
	for i := 2; i <= 255; i++ {
		p.Items = append(p.Items, proto.Item{ID: fmt.Sprint(i), Seq: i, Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: fmt.Sprint(i)})
	}
	p.Items = append(p.Items, proto.Item{ID: "call", Seq: 256, Kind: proto.KindToolUse, ToolName: "mcp__persona__ask_user", ToolUseID: "ask"})
	for i := 2; i <= 255; i++ {
		p.Items = append(p.Items, proto.Item{ID: fmt.Sprintf("result-%d", i), Seq: 255 + i, Kind: proto.KindToolResult, ToolUseID: fmt.Sprint(i), Text: strings.Repeat("x", 4096)})
	}
	p.Items = append(p.Items, proto.Item{ID: "answer", Seq: 510, Kind: proto.KindToolResult, ToolUseID: "ask", Text: "Yes"})
	if err := d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE conversation_histories SET nav_history=''`); err != nil {
		t.Fatal(err)
	}
	// Measure the actual SQL candidate set, not just the final classifier.
	rows, err := d.pool.Query(ctx, conversationHighlightsQuery, "box", "tools", 9000, []string{"%ask_user"}, []string{}, []string{}, 256, []string{"ask"})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := logread.Collect(rows)
	if err != nil || len(stored) != 1 {
		t.Fatalf("filtered payloads: %d %v", len(stored), err)
	}
	got, err := stored.Decode(ctx)
	if err != nil || got[0].Item.ID != "answer" {
		t.Fatalf("lost earlier call: %v", err)
	}
	before := d.pool.primary.p.Stat().AcquireCount()
	result, err := d.ConversationHighlights(ctx, "box", "tools", "first", 9000, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := d.pool.primary.p.Stat().AcquireCount() - before; n != 3 {
		t.Fatalf("expected one projection probe and two batches, got %d", n)
	}
	want := navigationIndexExpected(t, p.Items, "first", true, true, nil, nil)
	if !slices.EqualFunc(result.Inputs, want.Inputs, proto.UserInputPosition.Equal) {
		t.Fatalf("cross-page results: %+v want %+v", result, want)
	}
}
