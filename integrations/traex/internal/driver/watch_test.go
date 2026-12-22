package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/fakenode"
	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

func TestSyncDiskEmitsCompleteItemsBeforePartialTrailingLine(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-watch-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	node := fakenode.Start(t, fakenode.Options{Dir: sockDir})

	id := "11111111-2222-4333-8444-555555555555"
	day := filepath.Join(home, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+id+".jsonl")
	seed := metaLine(id) + "\n" +
		`{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":"seed-1","role":"assistant","content":[{"type":"output_text","text":"initial reply"}]}}` + "\n"
	if err := os.WriteFile(rolloutPath, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	d, err := New(Config{
		Home:         home,
		SocketPath:   node.SocketPath,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = d.Close()
	})
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if _, err := d.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	st := d.stateFor(id)
	d.mu.Lock()
	st.AppThread = id
	d.mu.Unlock()

	// First syncDisk seeds baseline cursor at end of seed (seq 1).
	d.syncDisk(st, id, id)
	d.mu.Lock()
	seededCursor := st.cursor
	d.mu.Unlock()
	if seededCursor != int64(len(seed)) {
		t.Fatalf("seeded cursor = %d, want %d", seededCursor, len(seed))
	}

	// Append one complete user line plus an unterminated partial assistant line.
	completeUser := `{"timestamp":"2026-12-21T10:00:02Z","type":"response_item","payload":{"type":"message","id":"user-2","role":"user","content":[{"type":"input_text","text":"next prompt"}]}}` + "\n"
	partialHead := `{"timestamp":"2026-12-21T10:00:03Z","type":"response_item","payload":{"type":"message","id":"asst-4","role":"assistant","content":[{"type":"output_text","text":"partial `
	partialTail := `now complete"}]}}` + "\n"

	f, err := os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(completeUser + partialHead); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Emitting a live item calls syncDisk first so the durable user prompt
	// receives seq 2 before the live assistant item takes seq 3.
	d.emitLiveItem(id, runtimesdk.SessionItem{
		ID:   "live-3",
		Kind: "text",
		Role: "assistant",
		Text: "live assistant item",
	})

	wantCursorAfterComplete := int64(len(seed) + len(completeUser))
	d.mu.Lock()
	gotCursor := st.cursor
	d.mu.Unlock()
	if gotCursor != wantCursorAfterComplete {
		t.Fatalf("cursor after complete+partial = %d, want %d (end of complete line before partial fragment)", gotCursor, wantCursorAfterComplete)
	}

	// Flush the remainder of the partial line and sync again.
	f, err = os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(partialTail); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	d.syncDisk(st, id, id)

	wantFinalCursor := wantCursorAfterComplete + int64(len(partialHead)+len(partialTail))
	d.mu.Lock()
	gotFinalCursor := st.cursor
	d.mu.Unlock()
	if gotFinalCursor != wantFinalCursor {
		t.Fatalf("final cursor = %d, want %d", gotFinalCursor, wantFinalCursor)
	}

	// Round-trip one RPC over the single ordered runtime.sock stream so every
	// preceding session.items notification has been recorded by the fake node.
	waitCtx, waitCancel := context.WithTimeout(ctx, 5*time.Second)
	defer waitCancel()
	if err := node.Call(waitCtx, "session.list", map[string]any{}, nil); err != nil {
		t.Fatalf("flush RPC: %v", err)
	}

	var pushed []runtimesdk.SessionItem
	for _, ev := range node.EventsNamed("session.items") {
		var batch runtimesdk.SessionItemsEvent
		if json.Unmarshal(ev.Params, &batch) != nil || batch.SessionID != id {
			continue
		}
		pushed = append(pushed, batch.Items...)
	}
	wantOrder := []struct {
		id  string
		seq int64
	}{
		{"user-2", 2},
		{"live-3", 3},
		{"asst-4", 4},
	}
	if len(pushed) != len(wantOrder) {
		t.Fatalf("pushed %d items, want %d: %+v", len(pushed), len(wantOrder), pushed)
	}
	for i, want := range wantOrder {
		if pushed[i].ID != want.id || pushed[i].Seq != want.seq {
			t.Fatalf("pushed[%d] = (%q, seq %d), want (%q, seq %d); all=%+v",
				i, pushed[i].ID, pushed[i].Seq, want.id, want.seq, pushed)
		}
	}
}

func TestSyncDiskResetsCursorAfterRolloutTruncationOrRewrite(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-watch-trunc-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	node := fakenode.Start(t, fakenode.Options{Dir: sockDir})

	id := "22222222-3333-4444-8555-666666666666"
	day := filepath.Join(home, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+id+".jsonl")
	seedLine1 := `{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":"seed-1","role":"user","content":[{"type":"input_text","text":"initial prompt"}]}}` + "\n"
	seedLine2 := `{"timestamp":"2026-12-21T10:00:02Z","type":"response_item","payload":{"type":"message","id":"seed-2","role":"assistant","content":[{"type":"output_text","text":"a long historical reply that makes the original rollout substantially larger than the compacted rewrite that replaces it later"}]}}` + "\n"
	initial := metaLine(id) + "\n" + seedLine1 + seedLine2
	if err := os.WriteFile(rolloutPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	d, err := New(Config{
		Home:         home,
		SocketPath:   node.SocketPath,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = d.Close()
	})
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if _, err := d.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	st := d.stateFor(id)
	d.mu.Lock()
	st.AppThread = id
	d.mu.Unlock()

	// Seed baseline cursor at end of initial rollout.
	d.syncDisk(st, id, id)
	d.mu.Lock()
	initialCursor := st.cursor
	d.mu.Unlock()
	if initialCursor != int64(len(initial)) {
		t.Fatalf("seeded cursor = %d, want %d", initialCursor, len(initial))
	}
	_, initialHistory, err := d.store.ReadPage(id, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("initial ReadPage: %v", err)
	}
	if initialHistory == "" {
		t.Fatal("initial history token is empty")
	}

	// Simulate compaction/rewrite: the rollout is rewritten shorter than the
	// old cursor, retaining seed-1 and adding a new item rewritten-3.
	rewrittenLine := `{"timestamp":"2026-12-21T10:05:00Z","type":"response_item","payload":{"type":"message","id":"rewritten-3","role":"assistant","content":[{"type":"output_text","text":"post-compaction reply"}]}}` + "\n"
	compacted := metaLine(id) + "\n" + seedLine1 + rewrittenLine
	if int64(len(compacted)) >= initialCursor {
		t.Fatalf("test setup error: compacted len %d must be < initialCursor %d", len(compacted), initialCursor)
	}
	if err := os.WriteFile(rolloutPath, []byte(compacted), 0o644); err != nil {
		t.Fatal(err)
	}

	d.syncDisk(st, id, id)
	d.mu.Lock()
	cursorAfterRewrite := st.cursor
	d.mu.Unlock()
	if cursorAfterRewrite != int64(len(compacted)) {
		t.Fatalf("cursor stuck at %d after rollout shrank to %d", cursorAfterRewrite, len(compacted))
	}

	rewrittenPage, rewrittenHistory, err := d.store.ReadPage(id, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("rewritten ReadPage: %v", err)
	}
	if rewrittenHistory == "" || rewrittenHistory == initialHistory {
		t.Fatalf("rewritten history = %q, want distinct from initial %q", rewrittenHistory, initialHistory)
	}
	if len(rewrittenPage.Items) != 2 || rewrittenPage.Items[0].ID != "seed-1" || rewrittenPage.Items[0].Seq != 1 ||
		rewrittenPage.Items[1].ID != "rewritten-3" || rewrittenPage.Items[1].Seq != 2 {
		t.Fatalf("unexpected ReadPage after rewrite: %+v", rewrittenPage.Items)
	}

	// Append a follow-up item after rewrite and verify tailing resumes aligned
	// with Store.ReadPage and after_seq.
	followupLine := `{"timestamp":"2026-12-21T10:06:00Z","type":"response_item","payload":{"type":"message","id":"followup-4","role":"user","content":[{"type":"input_text","text":"follow-up"}]}}` + "\n"
	f, err := os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(followupLine); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	d.syncDisk(st, id, id)

	after := int64(2)
	afterPage, afterHistory, err := d.store.ReadPage(id, traexstore.PageParams{AfterSeq: &after})
	if err != nil {
		t.Fatalf("after_seq ReadPage: %v", err)
	}
	if afterHistory != rewrittenHistory {
		t.Fatalf("append history = %q, want %q", afterHistory, rewrittenHistory)
	}
	if len(afterPage.Items) != 1 || afterPage.Items[0].ID != "followup-4" || afterPage.Items[0].Seq != 3 {
		t.Fatalf("ReadPage(after_seq=2) = %+v, want [followup-4 seq 3]", afterPage.Items)
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, 5*time.Second)
	defer waitCancel()
	if err := node.Call(waitCtx, "session.list", map[string]any{}, nil); err != nil {
		t.Fatalf("flush RPC: %v", err)
	}

	var batches []runtimesdk.SessionItemsEvent
	for _, ev := range node.EventsNamed("session.items") {
		var batch runtimesdk.SessionItemsEvent
		if json.Unmarshal(ev.Params, &batch) != nil || batch.SessionID != id {
			continue
		}
		batches = append(batches, batch)
	}
	if len(batches) != 2 {
		t.Fatalf("pushed %d session.items batches, want 2 (reset + append): %+v", len(batches), batches)
	}

	// Batch 0: full reset for the new generation matching ReadPage (seq 1..2).
	reset := batches[0]
	if reset.History != rewrittenHistory {
		t.Fatalf("reset batch history = %q, want %q", reset.History, rewrittenHistory)
	}
	if reset.FromSeq == nil || *reset.FromSeq != 0 {
		t.Fatalf("reset batch from_seq = %v, want 0", reset.FromSeq)
	}
	if reset.ToSeq != 2 {
		t.Fatalf("reset batch to_seq = %d, want 2", reset.ToSeq)
	}
	if len(reset.Items) != 2 ||
		reset.Items[0].ID != "seed-1" || reset.Items[0].Seq != 1 ||
		reset.Items[1].ID != "rewritten-3" || reset.Items[1].Seq != 2 {
		t.Fatalf("reset batch items = %+v, want [(seed-1,1), (rewritten-3,2)]", reset.Items)
	}

	// Batch 1: incremental append after rewrite aligned with ReadPage (seq 3).
	inc := batches[1]
	if inc.History != rewrittenHistory {
		t.Fatalf("incremental batch history = %q, want %q", inc.History, rewrittenHistory)
	}
	if inc.FromSeq != nil {
		t.Fatalf("incremental batch from_seq = %v, want nil", *inc.FromSeq)
	}
	if inc.ToSeq != 3 {
		t.Fatalf("incremental batch to_seq = %d, want 3", inc.ToSeq)
	}
	if len(inc.Items) != 1 || inc.Items[0].ID != "followup-4" || inc.Items[0].Seq != 3 {
		t.Fatalf("incremental batch items = %+v, want [(followup-4,3)]", inc.Items)
	}
}

func TestSyncDiskSeedAndRewriteLargeRolloutOver500Items(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-watch-large-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	node := fakenode.Start(t, fakenode.Options{Dir: sockDir})

	id := "33333333-4444-4555-8666-777777777777"
	day := filepath.Join(home, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+id+".jsonl")

	msgRecord := func(itemID, text string) string {
		return fmt.Sprintf(`{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":%q,"role":"assistant","content":[{"type":"output_text","text":%q}]}}`, itemID, text)
	}

	// Build an initial rollout with 520 items (> MaxBackwardLimit = 500).
	var initBuf strings.Builder
	initBuf.WriteString(metaLine(id) + "\n")
	for i := 1; i <= 520; i++ {
		initBuf.WriteString(msgRecord(fmt.Sprintf("item-%03d", i), fmt.Sprintf("body %03d", i)) + "\n")
	}
	if err := os.WriteFile(rolloutPath, []byte(initBuf.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	d, err := New(Config{
		Home:         home,
		SocketPath:   node.SocketPath,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = d.Close()
	})
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if _, err := d.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	st := d.stateFor(id)
	d.mu.Lock()
	st.AppThread = id
	d.mu.Unlock()

	// Seed must register all 520 items (not just the last 500), so item-001
	// is already known at seq 1 and cannot be re-assigned a fresh seq.
	d.syncDisk(st, id, id)
	if seq, dup := st.book.assignItem(runtimesdk.SessionItem{ID: "item-001", Kind: "text", Role: "assistant", Text: "body 001"}); !dup || seq != 1 {
		t.Fatalf("seeded book assignItem(item-001) = (seq=%d, dup=%v), want (1, true)", seq, dup)
	}

	// Compact/rewrite the rollout down to 510 items (509 surviving + 1 new).
	var rewriteBuf strings.Builder
	rewriteBuf.WriteString(metaLine(id) + "\n")
	for i := 1; i <= 509; i++ {
		rewriteBuf.WriteString(msgRecord(fmt.Sprintf("item-%03d", i), fmt.Sprintf("body %03d", i)) + "\n")
	}
	rewriteBuf.WriteString(msgRecord("rewritten-510", "compacted tail") + "\n")
	if err := os.WriteFile(rolloutPath, []byte(rewriteBuf.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	d.syncDisk(st, id, id)
	_, rewrittenHistory, err := d.store.ReadPage(id, traexstore.PageParams{})
	if err != nil {
		t.Fatalf("ReadPage after large rewrite: %v", err)
	}

	// Append item 511 after the rewrite and sync again.
	f, err := os.OpenFile(rolloutPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(msgRecord("followup-511", "after rewrite") + "\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	d.syncDisk(st, id, id)

	// Re-running syncDisk with no further file changes must not push duplicates.
	d.syncDisk(st, id, id)

	waitCtx, waitCancel := context.WithTimeout(ctx, 5*time.Second)
	defer waitCancel()
	if err := node.Call(waitCtx, "session.list", map[string]any{}, nil); err != nil {
		t.Fatalf("flush RPC: %v", err)
	}

	var batches []runtimesdk.SessionItemsEvent
	for _, ev := range node.EventsNamed("session.items") {
		var batch runtimesdk.SessionItemsEvent
		if json.Unmarshal(ev.Params, &batch) != nil || batch.SessionID != id {
			continue
		}
		batches = append(batches, batch)
	}
	// Expect 2 reset chunks (1..500 with from_seq=0, 501..510 with from_seq=500)
	// plus 1 incremental batch (511).
	if len(batches) != 3 {
		t.Fatalf("pushed %d batches, want 3 (2 reset chunks + 1 append)", len(batches))
	}
	if batches[0].History != rewrittenHistory || batches[0].FromSeq == nil || *batches[0].FromSeq != 0 ||
		batches[0].ToSeq != 500 || !batches[0].MoreAfter || len(batches[0].Items) != 500 {
		t.Fatalf("chunk 0 mismatch: history=%q from=%v to=%d more_after=%v len=%d",
			batches[0].History, batches[0].FromSeq, batches[0].ToSeq, batches[0].MoreAfter, len(batches[0].Items))
	}
	if batches[1].History != rewrittenHistory || batches[1].FromSeq == nil || *batches[1].FromSeq != 500 ||
		batches[1].ToSeq != 510 || batches[1].MoreAfter || len(batches[1].Items) != 10 {
		t.Fatalf("chunk 1 mismatch: history=%q from=%v to=%d more_after=%v len=%d",
			batches[1].History, batches[1].FromSeq, batches[1].ToSeq, batches[1].MoreAfter, len(batches[1].Items))
	}
	if batches[2].History != rewrittenHistory || batches[2].FromSeq != nil ||
		batches[2].ToSeq != 511 || len(batches[2].Items) != 1 ||
		batches[2].Items[0].ID != "followup-511" || batches[2].Items[0].Seq != 511 {
		t.Fatalf("incremental batch mismatch: %+v", batches[2])
	}

	// Verify full pushed sequence 1..511 has zero duplicates and aligns with ReadPage(after_seq=509).
	seen := make(map[string]int64, 511)
	var expectedSeq int64 = 1
	for _, b := range batches {
		for _, it := range b.Items {
			if it.Seq != expectedSeq {
				t.Fatalf("item %q seq = %d, want %d", it.ID, it.Seq, expectedSeq)
			}
			if prev, dup := seen[it.ID]; dup {
				t.Fatalf("duplicate push of item %q (prev seq %d, new seq %d)", it.ID, prev, it.Seq)
			}
			seen[it.ID] = it.Seq
			expectedSeq++
		}
	}
	after := int64(509)
	tailPage, _, err := d.store.ReadPage(id, traexstore.PageParams{AfterSeq: &after})
	if err != nil {
		t.Fatalf("ReadPage(after_seq=509): %v", err)
	}
	if len(tailPage.Items) != 2 || tailPage.Items[0].ID != "rewritten-510" || tailPage.Items[0].Seq != 510 ||
		tailPage.Items[1].ID != "followup-511" || tailPage.Items[1].Seq != 511 {
		t.Fatalf("ReadPage(after_seq=509) = %+v, want [(rewritten-510,510), (followup-511,511)]", tailPage.Items)
	}
}

func TestSyncDiskDetectsAtomicGrowingRewriteAfterIncrementalStart(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-watch-inc-hist-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	node := fakenode.Start(t, fakenode.Options{Dir: sockDir})

	id := "44444444-5555-4666-8777-888888888888"
	day := filepath.Join(home, "sessions", "2026", "12", "21")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(day, "rollout-2026-12-21T10-00-00-"+id+".jsonl")

	d, err := New(Config{
		Home:         home,
		SocketPath:   node.SocketPath,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = d.Close()
	})
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if _, err := d.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	// Fresh session state starts with cursorSeeded=true at offset 0 before the
	// rollout exists on disk, so st.book.historyToken() starts empty.
	st := d.stateFor(id)
	d.mu.Lock()
	st.AppThread = id
	st.cursor = 0
	st.cursorSeeded = true
	d.mu.Unlock()

	initialLine := `{"timestamp":"2026-12-21T10:00:01Z","type":"response_item","payload":{"type":"message","id":"orig-1","role":"user","content":[{"type":"input_text","text":"hi"}]}}` + "\n"
	initialBody := metaLine(id) + "\n" + initialLine
	if err := os.WriteFile(rolloutPath, []byte(initialBody), 0o644); err != nil {
		t.Fatal(err)
	}

	// First incremental syncDisk pushes orig-1 and must record the rollout's
	// initial history token on st.book.
	d.syncDisk(st, id, id)

	// Atomically replace the rollout with a LARGER rewritten transcript (new
	// inode, size > previous cursor so fi.Size() < offset is false).
	rewritten1 := `{"timestamp":"2026-12-21T10:05:00Z","type":"response_item","payload":{"type":"message","id":"rewritten-1","role":"user","content":[{"type":"input_text","text":"rewritten prompt that is substantially longer than the original rollout"}]}}` + "\n"
	rewritten2 := `{"timestamp":"2026-12-21T10:05:01Z","type":"response_item","payload":{"type":"message","id":"rewritten-2","role":"assistant","content":[{"type":"output_text","text":"rewritten assistant reply"}]}}` + "\n"
	rewrittenBody := metaLine(id) + "\n" + rewritten1 + rewritten2
	if len(rewrittenBody) <= len(initialBody) {
		t.Fatalf("test setup error: rewritten len %d must exceed initial len %d", len(rewrittenBody), len(initialBody))
	}
	tmpPath := rolloutPath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(rewrittenBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpPath, rolloutPath); err != nil {
		t.Fatal(err)
	}

	d.syncDisk(st, id, id)

	waitCtx, waitCancel := context.WithTimeout(ctx, 5*time.Second)
	defer waitCancel()
	if err := node.Call(waitCtx, "session.list", map[string]any{}, nil); err != nil {
		t.Fatalf("flush RPC: %v", err)
	}

	var batches []runtimesdk.SessionItemsEvent
	for _, ev := range node.EventsNamed("session.items") {
		var batch runtimesdk.SessionItemsEvent
		if json.Unmarshal(ev.Params, &batch) != nil || batch.SessionID != id {
			continue
		}
		batches = append(batches, batch)
	}
	if len(batches) != 2 {
		t.Fatalf("pushed %d batches, want 2 (initial incremental + rewrite reset): %+v", len(batches), batches)
	}
	reset := batches[1]
	if reset.FromSeq == nil || *reset.FromSeq != 0 {
		t.Fatalf("rewrite batch from_seq = %v, want 0 (rewrite was missed)", reset.FromSeq)
	}
	if reset.History == "" || reset.History == batches[0].History {
		t.Fatalf("rewrite batch history = %q, want distinct from initial %q", reset.History, batches[0].History)
	}
	if reset.ToSeq != 2 || len(reset.Items) != 2 ||
		reset.Items[0].ID != "rewritten-1" || reset.Items[0].Seq != 1 ||
		reset.Items[1].ID != "rewritten-2" || reset.Items[1].Seq != 2 {
		t.Fatalf("rewrite batch items = %+v, want [(rewritten-1,1), (rewritten-2,2)]", reset.Items)
	}
}
