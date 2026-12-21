package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestBoundedSocketWritesOversizedItemSnapshotAsPageRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &client{out: make(chan []byte, 2), urlFeatures: map[string]bool{"ws_snapshot_pages_v1": true}}
	socket := &heartbeatSocket{writes: make(chan []byte, 2)}
	done := make(chan error, 1)
	go func() { done <- client.writeWS(ctx, socket, func(heartbeatConfig) {}) }()
	makeFrame := func(size int) []byte {
		payload, err := json.Marshal(map[string]any{"type": "items", "machine_id": "m", "session_id": "s",
			"items": []map[string]any{{"id": "item", "text": strings.Repeat("a", size)}}, "event_seq": 51})
		if err != nil {
			t.Fatal(err)
		}
		return payload
	}
	small := makeFrame(512 << 10)
	client.out <- small
	if written := <-socket.writes; !bytes.Equal(written, small) {
		t.Fatal("an ordinary snapshot changed")
	}
	client.out <- makeFrame(4 << 20)
	written := <-socket.writes
	cancel()
	<-done
	if len(written) > 1024 {
		t.Fatalf("expected a small page invalidation, wrote %d bytes", len(written))
	}
	var hint map[string]any
	if err := json.Unmarshal(written, &hint); err != nil || hint["type"] != "error" ||
		hint["code"] != "ws_items_page_required" || hint["session_id"] != "s" || hint["machine_id"] != "m" || hint["event_seq"] != 51.0 {
		t.Fatalf("invalid page hint: %s", written)
	}
}

func TestSocketRecoveryHintWireFields(t *testing.T) {
	paged := &client{urlFeatures: map[string]bool{featureSnapshotPages: true}}
	padding := bytes.Repeat([]byte(" "), socketFrameBytes)
	for _, tc := range []struct {
		name, frame, code string
		fields            map[string]any
	}{
		{"items", `{"type":"items","machine_id":"m","session_id":"s","event_seq":51}`, "ws_items_page_required", map[string]any{"machine_id": "m", "session_id": "s", "event_seq": 51.0}},
		{"sessions", `{"type":"sessions_list","machine_id":"m","session_id":"` + strings.Repeat("s", 4097) + `"}`, "ws_sessions_page_required", map[string]any{"machine_id": "m"}},
		{"hello", `{"type":"hello","event_seq":-1}`, "ws_hello_too_large", nil},
		{"unknown", `{"type":"future","machine_id":"` + strings.Repeat("m", 1025) + `","session_id":"s"}`, "ws_frame_unavailable", nil},
		{"no machine", `{"type":"delta","session_id":"s"}`, "ws_items_page_required", nil},
		{"malformed", `{"type":"items","machine_id":"m","event_seq":"invalid"}`, "ws_frame_unavailable", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := append(padding, tc.frame...)
			want := map[string]any{"type": "error", "code": tc.code, "retryable": false}
			maps.Copy(want, tc.fields)
			var got map[string]any
			if err := json.Unmarshal(paged.boundedSocketFrame(frame), &got); err != nil || !maps.Equal(got, want) {
				t.Fatalf("got %v (%v), want %v", got, err, want)
			}
			if !bytes.Equal((&client{}).boundedSocketFrame(frame), frame) {
				t.Fatal("legacy socket changed the original frame")
			}
		})
	}
}

type decodedItemsFrame struct {
	Type           string       `json:"type"`
	MachineID      string       `json:"machine_id"`
	SessionID      string       `json:"session_id"`
	Items          []proto.Item `json:"items"`
	Backlog        bool         `json:"backlog"`
	Partial        bool         `json:"partial"`
	Fallback       bool         `json:"fallback"`
	HasMore        *bool        `json:"has_more"`
	MoreAfter      bool         `json:"more_after"`
	BatchMore      bool         `json:"batch_more"`
	History        string       `json:"history"`
	FromSeq        *int         `json:"from_seq"`
	ToSeq          *int         `json:"to_seq"`
	CommittedToSeq *int         `json:"committed_to_seq"`
}

func decodeItemsFrame(t *testing.T, raw []byte) decodedItemsFrame {
	t.Helper()
	var f decodedItemsFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("unmarshal items frame: %v", err)
	}
	return f
}

func TestMarshalItemsFramesSplitsOverBudget(t *testing.T) {
	items := make([]proto.Item, 20)
	for i := range items {
		items[i] = proto.Item{
			ID:   fmt.Sprintf("m#%d", i+1),
			Seq:  100 + i + 1,
			Role: "assistant",
			Kind: proto.KindText,
			Text: strings.Repeat("a", 500),
		}
	}
	hasMore := true
	toSeq := 125 // trailing non-item lines after seq 120
	const budget = 2048

	frames, err := marshalItemsFramesWithBudget(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     items,
		span:      itemSpan{History: "h1", ToSeq: &toSeq},
		backlog:   true,
		partial:   true,
		fallback:  true,
		moreAfter: true,
		hasMore:   &hasMore,
	}, budget)
	if err != nil {
		t.Fatalf("marshalItemsFramesWithBudget: %v", err)
	}
	if len(frames) < 4 {
		t.Fatalf("expected >=4 split frames, got %d", len(frames))
	}

	var got []proto.Item
	var prevTo int
	for i, raw := range frames {
		if len(raw) > budget {
			t.Fatalf("frame %d size %d exceeds budget %d", i, len(raw), budget)
		}
		f := decodeItemsFrame(t, raw)
		if f.Type != "items" || f.MachineID != "m1" || f.SessionID != "s1" || !f.Backlog || !f.Partial || !f.Fallback || f.History != "h1" {
			t.Fatalf("frame %d metadata mismatch: %+v", i, f)
		}
		if i == 0 {
			if f.HasMore == nil || !*f.HasMore {
				t.Fatalf("first frame must carry has_more=true, got %v", f.HasMore)
			}
			if f.FromSeq != nil {
				t.Fatalf("first frame of initial backlog must omit from_seq, got %v", *f.FromSeq)
			}
		} else {
			if f.HasMore != nil {
				t.Fatalf("continuation frame %d must omit has_more, got %v", i, *f.HasMore)
			}
			if f.FromSeq == nil || *f.FromSeq != prevTo {
				t.Fatalf("continuation frame %d from_seq=%v, want %d", i, f.FromSeq, prevTo)
			}
		}
		if i == len(frames)-1 {
			if !f.MoreAfter {
				t.Fatalf("last frame must carry more_after=true")
			}
			if f.ToSeq == nil || *f.ToSeq != toSeq {
				t.Fatalf("last frame to_seq=%v, want %d", f.ToSeq, toSeq)
			}
		} else {
			if f.MoreAfter {
				t.Fatalf("non-last frame %d must not set more_after", i)
			}
			if f.ToSeq == nil {
				t.Fatalf("frame %d missing to_seq", i)
			}
			prevTo = *f.ToSeq
		}
		got = append(got, f.Items...)
	}
	if len(got) != len(items) {
		t.Fatalf("got %d items across frames, want %d", len(got), len(items))
	}
	for i := range items {
		if got[i].ID != items[i].ID || got[i].Seq != items[i].Seq {
			t.Fatalf("item %d mismatch: got (%s,%d) want (%s,%d)", i, got[i].ID, got[i].Seq, items[i].ID, items[i].Seq)
		}
	}
}

func TestMarshalItemsFramesSingleOversizedItem(t *testing.T) {
	items := []proto.Item{
		{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("x", 200)},
		{ID: "i2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("y", 4096)},
		{ID: "i3", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("z", 200)},
	}
	from, to := 0, 3
	const budget = 1024

	frames, err := marshalItemsFramesWithBudget(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     items,
		span:      itemSpan{History: "h1", FromSeq: &from, ToSeq: &to},
	}, budget)
	if err != nil {
		t.Fatalf("marshalItemsFramesWithBudget: %v", err)
	}
	if len(frames) != 3 {
		t.Fatalf("expected 3 frames (normal, oversized single, normal), got %d", len(frames))
	}
	if len(frames[0]) > budget || len(frames[2]) > budget {
		t.Fatalf("normal frames exceeded budget: f0=%d f2=%d budget=%d", len(frames[0]), len(frames[2]), budget)
	}
	f0, f1, f2 := decodeItemsFrame(t, frames[0]), decodeItemsFrame(t, frames[1]), decodeItemsFrame(t, frames[2])
	if len(f0.Items) != 1 || f0.Items[0].ID != "i1" || len(f1.Items) != 1 || f1.Items[0].ID != "i2" || len(f2.Items) != 1 || f2.Items[0].ID != "i3" {
		t.Fatalf("unexpected split items: %v / %v / %v", f0.Items, f1.Items, f2.Items)
	}
	if f0.FromSeq == nil || *f0.FromSeq != 0 || f0.ToSeq == nil || *f0.ToSeq != 1 ||
		f1.FromSeq == nil || *f1.FromSeq != 1 || f1.ToSeq == nil || *f1.ToSeq != 2 ||
		f2.FromSeq == nil || *f2.FromSeq != 2 || f2.ToSeq == nil || *f2.ToSeq != 3 {
		t.Fatalf("non-contiguous spans: f0=(%v,%v) f1=(%v,%v) f2=(%v,%v)", f0.FromSeq, f0.ToSeq, f1.FromSeq, f1.ToSeq, f2.FromSeq, f2.ToSeq)
	}
}

func TestMarshalItemsFramesEmptyAndSmallFastPath(t *testing.T) {
	from, to := 8, 10
	frames, err := marshalItemsFrames(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     nil,
		span:      itemSpan{History: "h1", FromSeq: &from, ToSeq: &to},
	})
	if err != nil {
		t.Fatalf("marshalItemsFrames: %v", err)
	}
	if len(frames) != 1 {
		t.Fatalf("expected 1 frame for empty items, got %d", len(frames))
	}
	f := decodeItemsFrame(t, frames[0])
	if len(f.Items) != 0 || f.FromSeq == nil || *f.FromSeq != 8 || f.ToSeq == nil || *f.ToSeq != 10 {
		t.Fatalf("unexpected empty advance frame: %+v", f)
	}
}

func TestSendBacklogAndItemsToSubscribersSplitLargeFrames(t *testing.T) {
	// 80 items * ~16 KiB each ~= 1.28 MiB > 512 KiB budget -> must split into >=3 frames.
	largeItems := make([]proto.Item, 80)
	payload := strings.Repeat("w", 16<<10)
	for i := range largeItems {
		largeItems[i] = proto.Item{
			ID:   fmt.Sprintf("big#%d", i+1),
			Seq:  i + 1,
			Role: "assistant",
			Kind: proto.KindText,
			Text: payload,
		}
	}

	// 1. itemsToSubscribers
	cSub := &client{out: make(chan []byte, 32), subs: map[[2]string]bool{{"m1", "s1"}: true}}
	h := &Hub{clients: map[*client]struct{}{cSub: {}}}
	from, to := 0, len(largeItems)
	h.itemsToSubscribers("m1", "s1", largeItems, itemSpan{History: "h1", FromSeq: &from, ToSeq: &to}, true, false)
	if len(cSub.out) < 3 {
		t.Fatalf("itemsToSubscribers queued %d frames, want >=3", len(cSub.out))
	}
	seen := 0
	var lastFrame decodedItemsFrame
	for len(cSub.out) > 0 {
		raw := <-cSub.out
		if len(raw) > wsItemsFrameBudgetBytes {
			t.Fatalf("itemsToSubscribers frame size %d exceeds budget %d", len(raw), wsItemsFrameBudgetBytes)
		}
		lastFrame = decodeItemsFrame(t, raw)
		if len(cSub.out) > 0 && lastFrame.MoreAfter {
			t.Fatal("intermediate itemsToSubscribers frame set more_after")
		}
		seen += len(lastFrame.Items)
	}
	if seen != len(largeItems) || !lastFrame.MoreAfter {
		t.Fatalf("itemsToSubscribers delivered %d items (more_after=%v), want %d (true)", seen, lastFrame.MoreAfter, len(largeItems))
	}

	// 2. sendBacklog (since == 0)
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide := rpc.New("h", h2nW)
	nodeSide := rpc.New("n", n2hW)
	nodeSide.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "session.items" {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		return map[string]any{
			"items":    largeItems,
			"has_more": true,
			"history":  "h1",
			"to_seq":   len(largeItems),
		}, nil
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })

	m := newMachine(&Hub{}, MachineConfig{ID: "m1", Name: "m1"})
	m.peer = hubSide
	cBacklog := &client{out: make(chan []byte, 32), subs: map[[2]string]bool{}}
	(&Hub{}).sendBacklog(context.Background(), cBacklog, m, "s1", 0)
	if len(cBacklog.out) < 3 {
		t.Fatalf("sendBacklog queued %d frames, want >=3", len(cBacklog.out))
	}
	seen = 0
	idx := 0
	for len(cBacklog.out) > 0 {
		raw := <-cBacklog.out
		if len(raw) > wsItemsFrameBudgetBytes {
			t.Fatalf("sendBacklog frame %d size %d exceeds budget %d", idx, len(raw), wsItemsFrameBudgetBytes)
		}
		f := decodeItemsFrame(t, raw)
		if idx == 0 && (f.HasMore == nil || !*f.HasMore) {
			t.Fatal("first sendBacklog frame missing has_more=true")
		}
		if idx > 0 && f.HasMore != nil {
			t.Fatalf("continuation sendBacklog frame %d unexpectedly set has_more", idx)
		}
		seen += len(f.Items)
		idx++
	}
	if seen != len(largeItems) {
		t.Fatalf("sendBacklog delivered %d items, want %d", seen, len(largeItems))
	}
}

type stubWSWriter struct {
	mu      sync.Mutex
	written [][]byte
	onWrite func()
}

func (s *stubWSWriter) Write(_ context.Context, _ websocket.MessageType, b []byte) error {
	s.mu.Lock()
	s.written = append(s.written, append([]byte(nil), b...))
	fn := s.onWrite
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}

func (s *stubWSWriter) Ping(_ context.Context) error { return nil }

func TestWriteWSWarnsOversizedFrameWithoutLeakingBody(t *testing.T) {
	var buf bytes.Buffer
	var bufMu sync.Mutex
	logger := log.New(writerFunc(func(p []byte) (int, error) {
		bufMu.Lock()
		defer bufMu.Unlock()
		return buf.Write(p)
	}), "", 0)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := &Hub{logger: logger}
	c := &client{
		hub:  h,
		out:  make(chan []byte, 4),
		meta: clientMeta{updates: make(chan heartbeatConfig), done: ctx.Done()},
	}

	const secretBody = "SENSITIVE_PRIVATE_TRANSCRIPT_PAYLOAD_DO_NOT_LOG"
	smallFrame, _ := json.Marshal(map[string]any{
		"type":       "items",
		"machine_id": "m-small",
		"session_id": "s-small",
		"items":      []map[string]any{{"text": secretBody}},
	})
	largeFrame, _ := json.Marshal(map[string]any{
		"type":       "items",
		"machine_id": "m-big",
		"session_id": "s-big",
		"items":      []map[string]any{{"text": secretBody + strings.Repeat("x", wsLargeFrameWarnBytes)}},
	})

	c.out <- smallFrame
	c.out <- largeFrame

	writes := 0
	doneWriting := make(chan struct{})
	w := &stubWSWriter{onWrite: func() {
		writes++
		if writes == 2 {
			close(doneWriting)
		}
	}}

	errCh := make(chan error, 1)
	go func() {
		errCh <- c.writeWS(ctx, w, func(heartbeatConfig) {})
	}()

	<-doneWriting
	cancel()
	<-errCh

	bufMu.Lock()
	logged := buf.String()
	bufMu.Unlock()

	if strings.Contains(logged, "m-small") {
		t.Fatalf("small frame should not trigger oversized warning, got logs: %s", logged)
	}
	if !strings.Contains(logged, "m-big") || !strings.Contains(logged, "s-big") {
		t.Fatalf("expected an oversized frame warning naming its session, got logs: %q", logged)
	}
	if strings.Contains(logged, secretBody) {
		t.Fatalf("oversized frame warning leaked message body: %q", logged)
	}
}

func TestItemsToSubscribersDowngradesOversizedRewriteBroadcast(t *testing.T) {
	// 200 items * 16 KiB ~= 3.2 MiB > wsRewriteBroadcastMaxBytes (2 MiB).
	// A non-backlog from_seq=0 rewrite broadcast with a history token must be downgraded to
	// a single lightweight history-reset frame so subsequent sessions updates are not blocked.
	const secretBody = "SENSITIVE_REWRITE_TRANSCRIPT_DO_NOT_LOG"
	payload := secretBody + strings.Repeat("x", 16<<10)
	oversized := make([]proto.Item, 200)
	for i := range oversized {
		oversized[i] = proto.Item{
			ID:   fmt.Sprintf("rw#%d", i+1),
			Seq:  i + 1,
			Role: "assistant",
			Kind: proto.KindText,
			Text: payload,
		}
	}

	var logBuf bytes.Buffer
	logger := log.New(&logBuf, "", 0)
	cSub := &client{out: make(chan []byte, 32), subs: map[[2]string]bool{{"m1", "s1"}: true}}
	h := &Hub{logger: logger, clients: map[*client]struct{}{cSub: {}}}

	from, to := 0, len(oversized)
	h.itemsToSubscribers("m1", "s1", oversized, itemSpan{History: "h-new", FromSeq: &from, ToSeq: &to}, true, false)
	sessionsFrame := []byte(`{"type":"sessions","machine_id":"m1","sessions":[{"session_id":"s1","status":"done"}]}`)
	if !cSub.queue(sessionsFrame) {
		t.Fatal("failed to queue sessions status frame behind downgraded rewrite")
	}

	if got := len(cSub.out); got != 2 {
		t.Fatalf("expected 2 queued frames (1 lightweight reset + 1 sessions), got %d", got)
	}
	resetRaw := <-cSub.out
	if len(resetRaw) > 512 {
		t.Fatalf("downgraded history-reset frame unexpectedly large: %d bytes", len(resetRaw))
	}
	reset := decodeItemsFrame(t, resetRaw)
	if reset.Type != "items" || reset.MachineID != "m1" || reset.SessionID != "s1" ||
		len(reset.Items) != 0 || reset.History != "h-new" ||
		reset.FromSeq == nil || *reset.FromSeq != to ||
		reset.ToSeq == nil || *reset.ToSeq != to ||
		reset.MoreAfter || reset.Backlog || reset.HasMore != nil {
		t.Fatalf("unexpected downgraded reset frame: %+v", reset)
	}
	nextRaw := <-cSub.out
	if !bytes.Equal(nextRaw, sessionsFrame) {
		t.Fatalf("expected sessions frame immediately behind reset, got %s", string(nextRaw))
	}

	logged := logBuf.String()
	if logged == "" {
		t.Fatal("the downgrade was not logged")
	}
	if strings.Contains(logged, secretBody) {
		t.Fatalf("downgrade warning leaked transcript body: %q", logged)
	}
}

func TestOversizedRewriteDowngradePreservesIncrementalSmallInitialAndBacklog(t *testing.T) {
	payload := strings.Repeat("y", 16<<10)
	oversized := make([]proto.Item, 200)
	for i := range oversized {
		oversized[i] = proto.Item{
			ID:   fmt.Sprintf("it#%d", i+1),
			Seq:  100 + i + 1,
			Role: "assistant",
			Kind: proto.KindText,
			Text: payload,
		}
	}

	// 1. Oversized incremental push (from_seq > 0) must still split and deliver every item.
	fromInc, toInc := 100, 300
	frames, downgraded, err := marshalItemsFramesWithLimits(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     oversized,
		span:      itemSpan{History: "h1", FromSeq: &fromInc, ToSeq: &toInc},
	}, wsItemsFrameBudgetBytes, wsRewriteBroadcastMaxBytes, wsRewriteBroadcastMaxFrames)
	if err != nil {
		t.Fatalf("incremental marshal failed: %v", err)
	}
	if downgraded || len(frames) < 5 {
		t.Fatalf("incremental push must split without downgrading: downgraded=%v frames=%d", downgraded, len(frames))
	}
	count := 0
	for _, raw := range frames {
		count += len(decodeItemsFrame(t, raw).Items)
	}
	if count != len(oversized) {
		t.Fatalf("incremental push delivered %d items, want %d", count, len(oversized))
	}

	// 2. Small from_seq=0 initial push stays inline in a single frame.
	small := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Hello"},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Hi there"},
	}
	fromZero, toSmall := 0, 2
	frames, downgraded, err = marshalItemsFramesWithLimits(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     small,
		span:      itemSpan{History: "h1", FromSeq: &fromZero, ToSeq: &toSmall},
	}, wsItemsFrameBudgetBytes, wsRewriteBroadcastMaxBytes, wsRewriteBroadcastMaxFrames)
	if err != nil || downgraded || len(frames) != 1 {
		t.Fatalf("small initial push: err=%v downgraded=%v frames=%d", err, downgraded, len(frames))
	}
	if got := decodeItemsFrame(t, frames[0]); len(got.Items) != 2 || got.FromSeq == nil || *got.FromSeq != 0 {
		t.Fatalf("small initial push altered: %+v", got)
	}

	// 3. Oversized backlog response (backlog=true) must never downgrade even with from_seq=0.
	hasMore := true
	frames, downgraded, err = marshalItemsFramesWithLimits(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     oversized,
		span:      itemSpan{History: "h1", FromSeq: &fromZero, ToSeq: &toInc},
		backlog:   true,
		hasMore:   &hasMore,
	}, wsItemsFrameBudgetBytes, wsRewriteBroadcastMaxBytes, wsRewriteBroadcastMaxFrames)
	if err != nil || downgraded || len(frames) < 5 {
		t.Fatalf("backlog must split without downgrading: err=%v downgraded=%v frames=%d", err, downgraded, len(frames))
	}

	// 4. Oversized from_seq=0 push without a history token cannot trigger history-changed reload, so it must split normally.
	frames, downgraded, err = marshalItemsFramesWithLimits(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     oversized,
		span:      itemSpan{FromSeq: &fromZero, ToSeq: &toInc},
	}, wsItemsFrameBudgetBytes, wsRewriteBroadcastMaxBytes, wsRewriteBroadcastMaxFrames)
	if err != nil || downgraded || len(frames) < 5 {
		t.Fatalf("history-less push must not downgrade: err=%v downgraded=%v frames=%d", err, downgraded, len(frames))
	}

	// 5. Frame-count cap alone downgrades a from_seq=0 rewrite broadcast that splits into > maxRewriteFrames.
	manySmall := make([]proto.Item, 10)
	for i := range manySmall {
		manySmall[i] = proto.Item{ID: fmt.Sprintf("f#%d", i+1), Seq: i + 1, Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("z", 600)}
	}
	toMany := 10
	frames, downgraded, err = marshalItemsFramesWithLimits(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     manySmall,
		span:      itemSpan{History: "h-cap", FromSeq: &fromZero, ToSeq: &toMany},
	}, 1024, 1<<20, 4)
	if err != nil || !downgraded || len(frames) != 1 {
		t.Fatalf("frame-count cap should downgrade to 1 reset frame: err=%v downgraded=%v frames=%d", err, downgraded, len(frames))
	}
	f := decodeItemsFrame(t, frames[0])
	if len(f.Items) != 0 || f.History != "h-cap" || f.FromSeq == nil || *f.FromSeq != 10 || f.ToSeq == nil || *f.ToSeq != 10 {
		t.Fatalf("unexpected frame-cap reset frame: %+v", f)
	}
}

// A whole session list over the threshold says how many rows it has and which row is biggest, without the rows'
// content: whether many rows or a few big ones made it big.
func TestOversizedSessionsFrameNamesRowsAndLargestRow(t *testing.T) {
	var buf bytes.Buffer
	c := &client{hub: &Hub{logger: log.New(&buf, "", 0)}}
	const secret = "PRIVATE_LAST_TEXT_DO_NOT_LOG"
	rows := []map[string]any{}
	for i := range 300 {
		rows = append(rows, map[string]any{"session_id": fmt.Sprintf("s-%d", i), "last_text": secret + strings.Repeat("x", 100)})
	}
	rows = append(rows, map[string]any{"session_id": "s-big", "last_text": strings.Repeat("y", 4000)})
	frame, _ := json.Marshal(map[string]any{"type": "sessions", "machine_id": "m-list", "sessions": rows})
	c.warnOversizedFrameAt(frame, len(frame)/2)
	logged := buf.String()
	for _, want := range []string{`type="sessions"`, `machine_id="m-list"`, "rows=301", `largest_row_session_id="s-big"`, "largest_row_bytes=40"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("warning lacks %s: %q", want, logged)
		}
	}
	if strings.Contains(logged, secret) {
		t.Fatalf("warning leaked a row's content: %q", logged)
	}
	buf.Reset()
	c.warnOversizedFrameAt(frame, len(frame)+1)
	if buf.Len() != 0 {
		t.Fatalf("a frame under the threshold warned: %q", buf.String())
	}
}

func TestMarshalItemsFramesPreservesCommittedToSeqAcrossSplit(t *testing.T) {
	items := make([]proto.Item, 6)
	for i := range items {
		items[i] = proto.Item{
			ID:   fmt.Sprintf("live#%d", i+1),
			Seq:  i + 1,
			Role: "assistant",
			Kind: proto.KindText,
			Text: strings.Repeat("x", 600),
		}
	}
	to := 6
	for _, want := range []int{0, 2} {
		committed := want
		frames, err := marshalItemsFramesWithBudget(itemsFrameOpts{
			machineID: "m1",
			sessionID: "s1",
			items:     items,
			backlog:   true,
			span:      itemSpan{History: "h1", ToSeq: &to, CommittedToSeq: &committed},
		}, 1600)
		if err != nil {
			t.Fatalf("marshalItemsFramesWithBudget(committed=%d): %v", want, err)
		}
		if len(frames) < 2 {
			t.Fatalf("expected split into >=2 frames, got %d", len(frames))
		}
		for i, raw := range frames {
			f := decodeItemsFrame(t, raw)
			if f.CommittedToSeq == nil || *f.CommittedToSeq != want {
				t.Fatalf("chunk %d committed_to_seq = %v, want %d", i, f.CommittedToSeq, want)
			}
			wantBatchMore := i < len(frames)-1
			if f.BatchMore != wantBatchMore {
				t.Fatalf("chunk %d batch_more = %v, want %v", i, f.BatchMore, wantBatchMore)
			}
			if f.MoreAfter {
				t.Fatalf("chunk %d unexpectedly set more_after", i)
			}
		}
	}

	// Splitting an intermediate batch (opts.batchMore == true) keeps batch_more=true on every chunk including the last,
	// while never setting more_after.
	from, toSplit := 40, 44
	committed := 40
	splitBatch, err := marshalItemsFramesWithBudget(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     items[:4],
		batchMore: true,
		span:      itemSpan{History: "h1", FromSeq: &from, ToSeq: &toSplit, CommittedToSeq: &committed},
	}, 1600)
	if err != nil {
		t.Fatalf("marshalItemsFramesWithBudget(batchMore=true): %v", err)
	}
	if len(splitBatch) < 2 {
		t.Fatalf("expected >=2 chunks, got %d", len(splitBatch))
	}
	for i, raw := range splitBatch {
		f := decodeItemsFrame(t, raw)
		if !f.BatchMore || f.MoreAfter {
			t.Fatalf("chunk %d flags: batch_more=%v more_after=%v, want true/false", i, f.BatchMore, f.MoreAfter)
		}
		if f.CommittedToSeq == nil || *f.CommittedToSeq != committed {
			t.Fatalf("chunk %d committed_to_seq = %v, want %d", i, f.CommittedToSeq, committed)
		}
	}
}

func TestMarshalItemsFramesKeepsSameSeqBlocksTogetherWhenPossible(t *testing.T) {
	// Budget fits ~2 items of 600 bytes (~1550 bytes), so greedy byte splitting would cut between 41#0 and 41#1.
	// Seq-boundary backoff must emit [40#0], [41#0, 41#1], [42#0] instead of splitting seq 41 across frames.
	from, to, committed := 39, 42, 40
	items := []proto.Item{
		{ID: "40#0", Seq: 40, Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("a", 600)},
		{ID: "41#0", Seq: 41, Role: "assistant", Kind: proto.KindThinking, Text: strings.Repeat("b", 600)},
		{ID: "41#1", Seq: 41, Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("c", 600)},
		{ID: "42#0", Seq: 42, Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("d", 600)},
	}
	frames, err := marshalItemsFramesWithBudget(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     items,
		span:      itemSpan{History: "h1", FromSeq: &from, ToSeq: &to, CommittedToSeq: &committed},
	}, 1850)
	if err != nil {
		t.Fatalf("marshalItemsFramesWithBudget: %v", err)
	}
	if len(frames) != 3 {
		t.Fatalf("got %d frames, want 3 ([40#0], [41#0,41#1], [42#0])", len(frames))
	}
	f0 := decodeItemsFrame(t, frames[0])
	f1 := decodeItemsFrame(t, frames[1])
	f2 := decodeItemsFrame(t, frames[2])
	if len(f0.Items) != 1 || f0.Items[0].ID != "40#0" || !f0.BatchMore || f0.ToSeq == nil || *f0.ToSeq != 40 {
		t.Fatalf("frame 0 = %+v, want [40#0] to=40 batch_more=true", f0)
	}
	if len(f1.Items) != 2 || f1.Items[0].ID != "41#0" || f1.Items[1].ID != "41#1" || !f1.BatchMore || f1.FromSeq == nil || *f1.FromSeq != 40 || f1.ToSeq == nil || *f1.ToSeq != 41 {
		t.Fatalf("frame 1 = %+v, want [41#0,41#1] 40..41 batch_more=true", f1)
	}
	if len(f2.Items) != 1 || f2.Items[0].ID != "42#0" || f2.BatchMore || f2.FromSeq == nil || *f2.FromSeq != 41 || f2.ToSeq == nil || *f2.ToSeq != 42 {
		t.Fatalf("frame 2 = %+v, want [42#0] 41..42 batch_more=false", f2)
	}

	// When a single seq alone exceeds the frame budget, splitting inside that seq still makes progress with batch_more.
	singleSeq := []proto.Item{
		{ID: "41#0", Seq: 41, Role: "assistant", Kind: proto.KindThinking, Text: strings.Repeat("b", 1200)},
		{ID: "41#1", Seq: 41, Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("c", 1200)},
	}
	from40, to41 := 40, 41
	splitSingle, err := marshalItemsFramesWithBudget(itemsFrameOpts{
		machineID: "m1",
		sessionID: "s1",
		items:     singleSeq,
		span:      itemSpan{History: "h1", FromSeq: &from40, ToSeq: &to41, CommittedToSeq: &committed},
	}, 1850)
	if err != nil {
		t.Fatalf("marshalItemsFramesWithBudget(oversized single seq): %v", err)
	}
	if len(splitSingle) != 2 {
		t.Fatalf("got %d frames for oversized single seq, want 2", len(splitSingle))
	}
	s0, s1 := decodeItemsFrame(t, splitSingle[0]), decodeItemsFrame(t, splitSingle[1])
	if len(s0.Items) != 1 || s0.Items[0].ID != "41#0" || !s0.BatchMore {
		t.Fatalf("single-seq chunk 0 = %+v, want [41#0] batch_more=true", s0)
	}
	if len(s1.Items) != 1 || s1.Items[0].ID != "41#1" || s1.BatchMore {
		t.Fatalf("single-seq chunk 1 = %+v, want [41#1] batch_more=false", s1)
	}
}
