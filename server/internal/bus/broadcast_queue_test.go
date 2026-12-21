package bus

import (
	"fmt"
	"sync"
	"testing"
)

func TestBroadcastQueueCoalesceAndOrder(t *testing.T) {
	q := NewBroadcastQueue(4, 1024)
	if c, o := q.Enqueue("todos", "todos", []byte(`{"v":1}`), 0); c || o {
		t.Fatalf("first enqueue: coalesced=%t overflowed=%t", c, o)
	}
	if c, o := q.Enqueue("assistant_feed", "", []byte(`{"id":"f1"}`), 0); c || o {
		t.Fatalf("non-coalescable enqueue: coalesced=%t overflowed=%t", c, o)
	}
	if c, o := q.Enqueue("todos", "todos", []byte(`{"v":2}`), 0); !c || o {
		t.Fatalf("coalesce enqueue: coalesced=%t overflowed=%t, want true,false", c, o)
	}
	if c, o := q.Enqueue("assistant_settings", "assistant_settings:sidebar", []byte(`{"sidebar":1}`), 0); c || o {
		t.Fatalf("sidebar enqueue: coalesced=%t overflowed=%t", c, o)
	}
	if c, o := q.Enqueue("assistant_settings", "assistant_settings:general", []byte(`{"general":1}`), 0); c || o {
		t.Fatalf("general enqueue: coalesced=%t overflowed=%t", c, o)
	}
	queued, _, coalesced, dropped, gaps := q.Stats()
	if queued != 4 || coalesced != 1 || dropped != 0 || gaps != 0 {
		t.Fatalf("stats: queued=%d coalesced=%d dropped=%d gaps=%d", queued, coalesced, dropped, gaps)
	}
	q.Close()
	var got []string
	for {
		item, ok := q.Next()
		if !ok {
			break
		}
		if item.IsGap() {
			t.Fatalf("unexpected gap item: %+v", item)
		}
		got = append(got, item.Type()+":"+string(item.Data()))
	}
	want := []string{
		`todos:{"v":2}`,
		`assistant_feed:{"id":"f1"}`,
		`assistant_settings:{"sidebar":1}`,
		`assistant_settings:{"general":1}`,
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("item %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestBroadcastQueueOverflowGapCollapseAndSideEffects(t *testing.T) {
	q := NewBroadcastQueue(2, 1024)
	q.Enqueue("assistant_feed", "", []byte(`{"i":1}`), 0)
	q.Enqueue("assistant_feed", "", []byte(`{"i":2}`), 0)
	if _, o := q.Enqueue("inbox", "inbox", []byte(`{"i":3}`), 0); !o {
		t.Fatal("expected overflow on 3rd item")
	}
	if _, o := q.Enqueue("health_intake", "health_intake", []byte(`{"i":4}`), 0); !o {
		t.Fatal("expected overflow on 4th item")
	}
	if _, o := q.Enqueue("assistant_feed", "", []byte(`{"i":5}`), 0); !o {
		t.Fatal("expected overflow on 5th item")
	}
	queued, _, _, dropped, _ := q.Stats()
	if queued != 2 || dropped != 3 {
		t.Fatalf("stats: queued=%d dropped=%d, want 2,3", queued, dropped)
	}
	q.Close()
	first, ok := q.Next()
	if !ok || first.IsGap() || string(first.Data()) != `{"i":1}` {
		t.Fatalf("first = %+v ok=%t", first, ok)
	}
	second, ok := q.Next()
	if !ok || second.IsGap() || string(second.Data()) != `{"i":2}` {
		t.Fatalf("second = %+v ok=%t", second, ok)
	}
	gap, ok := q.Next()
	if !ok || !gap.IsGap() || gap.Dropped() != 3 || !gap.InboxInvalidated() || !gap.HealthInvalidated() {
		t.Fatalf("gap = %+v ok=%t, want dropped=3 inbox=true health=true", gap, ok)
	}
	if _, ok := q.Next(); ok {
		t.Fatal("expected drained queue after close")
	}
	_, _, _, _, gaps := q.Stats()
	if gaps != 1 {
		t.Fatalf("gaps = %d, want 1", gaps)
	}
}

func TestBroadcastQueueByteBudgetAndSingleOversizedFrame(t *testing.T) {
	q := NewBroadcastQueue(8, 32)
	// A single frame larger than maxBytes is admitted when the queue is empty.
	big := make([]byte, 64)
	if _, o := q.Enqueue("assistant_feed", "", big, 64); o {
		t.Fatal("empty queue should admit one oversized frame")
	}
	// A second frame overflows until the oversized frame drains.
	if _, o := q.Enqueue("assistant_feed", "", []byte("a"), 1); !o {
		t.Fatal("second frame should overflow while oversized frame occupies queue")
	}
	item, ok := q.Next()
	if !ok || item.IsGap() || len(item.Data()) != 64 {
		t.Fatalf("first item = %+v ok=%t", item, ok)
	}
	gap, ok := q.Next()
	if !ok || !gap.IsGap() || gap.Dropped() != 1 {
		t.Fatalf("gap = %+v ok=%t", gap, ok)
	}

	// Coalesce replacement that would exceed byte budget alongside another item evicts old node into gap.
	q.Enqueue("todos", "todos", []byte("1234567890"), 10)
	q.Enqueue("assistant_feed", "", []byte("1234567890123456"), 16)
	if c, o := q.Enqueue("todos", "todos", make([]byte, 24), 24); c || !o {
		t.Fatalf("oversized coalesce replacement: coalesced=%t overflowed=%t, want false,true", c, o)
	}
	q.Close()
	next, ok := q.Next()
	if !ok || next.IsGap() || next.Type() != "assistant_feed" {
		t.Fatalf("surviving item = %+v ok=%t", next, ok)
	}
	gap2, ok := q.Next()
	if !ok || !gap2.IsGap() || gap2.Dropped() != 2 {
		t.Fatalf("eviction gap = %+v ok=%t, want dropped=2", gap2, ok)
	}
}

func TestBroadcastQueueConcurrentRace(t *testing.T) {
	q := NewBroadcastQueue(16, 4096)
	var consumed int64
	var gapDrops int64
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			item, ok := q.Next()
			if !ok {
				return
			}
			if item.IsGap() {
				gapDrops += item.Dropped()
			} else {
				consumed++
			}
		}
	})
	for i := range 200 {
		if i%2 == 0 {
			q.Enqueue("todos", "todos", fmt.Appendf(nil, `{"i":%d}`, i), 0)
		} else {
			q.Enqueue("assistant_feed", "", fmt.Appendf(nil, `{"i":%d}`, i), 0)
		}
	}
	q.Close()
	wg.Wait()
	queued, queuedBytes, coalesced, dropped, _ := q.Stats()
	if queued != 0 || queuedBytes != 0 {
		t.Fatalf("post-drain residue: queued=%d bytes=%d", queued, queuedBytes)
	}
	if gapDrops != dropped {
		t.Fatalf("gapDrops=%d != dropped=%d", gapDrops, dropped)
	}
	if consumed+coalesced+dropped != 200 {
		t.Fatalf("accounting mismatch: consumed=%d coalesced=%d dropped=%d", consumed, coalesced, dropped)
	}
}

func TestBroadcastQueueGapNotStarvedUnderSustainedOverload(t *testing.T) {
	const maxItems = 3
	q := NewBroadcastQueue(maxItems, 4096)
	// Fill to capacity and trigger initial gap at tail: [e0, e1, e2, GAP(1)].
	for i := range maxItems {
		q.Enqueue("assistant_feed", "", fmt.Appendf(nil, `{"i":%d}`, i), 0)
	}
	if _, ov := q.Enqueue("assistant_feed", "", []byte(`{"i":3}`), 0); !ov {
		t.Fatal("expected initial overflow")
	}
	// Sustained alternating pop + refill + overflow: gap must still reach head within <= maxItems pops.
	sawGap := false
	for step := range maxItems + 1 {
		item, ok := q.Next()
		if !ok {
			t.Fatalf("unexpected close at step %d", step)
		}
		if item.IsGap() {
			sawGap = true
			if item.Dropped() < 2 || !item.InboxInvalidated() || !item.HealthInvalidated() {
				t.Fatalf("folded gap missing drops/side-effects: dropped=%d inbox=%t health=%t",
					item.Dropped(), item.InboxInvalidated(), item.HealthInvalidated())
			}
			break
		}
		// Refill one post-gap item (with side-effects) then overflow again to force folding.
		typ := "inbox"
		if step%2 == 1 {
			typ = "health_intake"
		}
		q.Enqueue(typ, typ, []byte(`{"after":true}`), 0)
		q.Enqueue("assistant_feed", "", []byte(`{"overflow":1}`), 0)
		q.Enqueue("assistant_feed", "", []byte(`{"overflow":2}`), 0)
	}
	if !sawGap {
		t.Fatalf("gap sentinel starved beyond %d pops under sustained overload", maxItems)
	}
}

func TestBroadcastCoalesceKeyTaxonomy(t *testing.T) {
	cases := []struct {
		typ, body, want string
	}{
		{"todos", `{"type":"todos"}`, "todos"},
		{"inbox", `{"type":"inbox"}`, "inbox"},
		{"health_intake", `{"type":"health_intake"}`, "health_intake"},
		{"assistant_settings", `{"type":"assistant_settings","sidebar":{"unarchived":3}}`, "assistant_settings:sidebar"},
		{"assistant_settings", `{"type":"assistant_settings","sidebar":null}`, "assistant_settings:general"},
		{"assistant_settings", `{"type":"assistant_settings"}`, "assistant_settings:general"},
		{"assistant_tray", `{"type":"assistant_tray","conversation":"c1"}`, "assistant_tray\x00c1"},
		{"assistant_tray", `{"type":"assistant_tray"}`, ""},
		{"assistant_view", `{"type":"assistant_view","conversation":"c1","view":{"id":"v1"}}`, "assistant_view\x00c1\x00v1"},
		{"assistant_view_block", `{"type":"assistant_view_block","conversation":"c1","key":"k1"}`, "assistant_view_block\x00c1\x00k1"},
		{"assistant_view_action", `{"type":"assistant_view_action","conversation":"c1","action":{"key":"act-1"}}`, "assistant_view_action\x00c1\x00act-1"},
		{"task_plan", `{"type":"task_plan","plan":{"id":"p1"}}`, "task_plan\x00p1"},
		{"file_transfer", `{"type":"file_transfer","transfer":{"id":"t1"}}`, "file_transfer\x00t1"},
		{"held_start", `{"type":"held_start","held_start":{"op_id":"op-1"}}`, "held_start\x00op-1"},
		{"extension_operation", `{"type":"extension_operation","operation":{"id":"o1"}}`, "extension_operation\x00o1"},
		{"extension_auth", `{"type":"extension_auth","extension":"mail"}`, "extension_auth\x00mail"},
		{"extension_ui", `{"type":"extension_ui","extension":"mail","id":"inbox","invalidate":true}`, "extension_ui\x00mail\x00inbox\x00invalidate"},
		{"extension_ui", `{"type":"extension_ui","extension":"mail","invalidate":true}`, "extension_ui\x00mail\x00\x00invalidate"},
		{"extension_ui", `{"type":"extension_ui","extension":"mail","id":"inbox","invalidate":false,"badge":4}`, "extension_ui\x00mail\x00inbox\x00badge"},
		{"extension_ui", `{"type":"extension_ui","extension":"mail","id":"inbox","badge":4}`, "extension_ui\x00mail\x00inbox\x00badge"},
		{"plugin_ui", `{"type":"plugin_ui","plugin":"mail","id":"inbox","badge":4}`, "plugin_ui\x00mail\x00inbox\x00badge"},
		{"plugin_ui", `{"type":"plugin_ui","plugin":"mail","invalidate":true}`, "plugin_ui\x00mail\x00\x00invalidate"},
		{"subscription", `{"type":"subscription","id":"s1"}`, "subscription\x00s1"},
		{"urgent_call", `{"type":"urgent_call","id":"u1"}`, "urgent_call\x00u1"},
		{"launcher_health", `{"type":"launcher_health","record":{"machine":"m1","channel":"codex/openai","launcher":"codex"}}`, "launcher_health\x00m1\x00codex/openai"},
		{"launcher_health", `{"type":"launcher_health","record":{"machine":"m1","launcher":"codex"}}`, "launcher_health\x00m1\x00codex"},
		{"persona_session_filter", `{"type":"persona_session_filter","machine_id":"m1"}`, "persona_session_filter\x00m1"},
		{"persona_session_filter", `{"type":"persona_session_filter"}`, "persona_session_filter\x00"},
		// Strictly non-coalescable partial-patch / delta / append / extension events:
		{"navigation", `{"type":"navigation","start":"inbox"}`, ""},
		{"assistant_feed", `{"type":"assistant_feed","conversation":"c1"}`, ""},
		{"interaction_reanswered", `{"type":"interaction_reanswered","id":"ix1"}`, ""},
		{"spending_cap_exceeded", `{"type":"spending_cap_exceeded"}`, ""},
		{"extension_upgrade", `{"type":"extension_upgrade","extension":"mail"}`, ""},
		{"plugin_upgrade", `{"type":"plugin_upgrade","extension":"mail"}`, ""},
		{"agents", `{"type":"agents","session_ids":["s1"]}`, ""},
		{"messaging", `{"type":"messaging","conversations":["c1"]}`, ""},
		{"meeting_live", `{"type":"meeting_live","changed":["transcript"]}`, ""},
		{"live_calls", `{"type":"live_calls","end":["c1"]}`, ""},
		{"ui_placements_changed", `{"type":"ui_placements_changed"}`, ""},
		{"custom_ext_event", `{"type":"custom_ext_event","id":"1"}`, ""},
	}
	for _, tc := range cases {
		if got := BroadcastCoalesceKey(tc.typ, []byte(tc.body)); got != tc.want {
			t.Errorf("BroadcastCoalesceKey(%q, %s) = %q, want %q", tc.typ, tc.body, got, tc.want)
		}
	}
}
