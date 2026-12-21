package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// newPipedMachine wires an in-memory node RPC pair to a hub Machine and centralizes pipe/Serve/cleanup setup.
func newPipedMachine(t *testing.T, onRequest func(context.Context, string, json.RawMessage) (any, error)) *Machine {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide := rpc.New("h", h2nW)
	nodeSide := rpc.New("n", n2hW)
	if onRequest != nil {
		nodeSide.OnRequest = onRequest
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	m := newMachine(&Hub{}, MachineConfig{ID: "m1", Name: "m1"})
	m.peer = hubSide
	return m
}

// fakeNode models n one-item turns. The initial page takes the latest turns, and a catch-up takes up to 500 items.
func fakeNode(t *testing.T, n int) *Machine {
	t.Helper()
	return newPipedMachine(t, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var p struct {
			AfterSeq *int `json:"after_seq"`
			Turns    int  `json:"turns"`
		}
		_ = json.Unmarshal(params, &p)
		if method != "session.items" || p.AfterSeq == nil && p.Turns <= 0 {
			return nil, fmt.Errorf("unexpected %s %s", method, params)
		}
		initial := p.AfterSeq == nil
		var after int
		if initial {
			after = max(0, n-p.Turns)
		} else {
			after = *p.AfterSeq
		}
		var items []proto.Item
		for s := after + 1; s <= n && len(items) < 500; s++ {
			items = append(items, proto.Item{ID: fmt.Sprintf("i%d", s), Seq: s, Role: "assistant", Kind: proto.KindText})
		}
		more := len(items) > 0 && items[len(items)-1].Seq < n
		to := n
		if more {
			to = items[len(items)-1].Seq
		}
		return map[string]any{"items": items, "has_more": initial && after > 0, "more_after": more, "history": "h1", "from_seq": after, "to_seq": to}, nil
	})
}

type batch struct {
	Items          []proto.Item `json:"items"`
	MoreAfter      bool         `json:"more_after"`
	BatchMore      bool         `json:"batch_more"`
	HasMore        *bool        `json:"has_more"`
	History        string       `json:"history"`
	FromSeq        *int         `json:"from_seq"`
	ToSeq          *int         `json:"to_seq"`
	CommittedToSeq *int         `json:"committed_to_seq"`
}

func drain(t *testing.T, c *client) []batch {
	t.Helper()
	var out []batch
	for {
		select {
		case b := <-c.out:
			var x batch
			if err := json.Unmarshal(b, &x); err != nil {
				t.Fatal(err)
			}
			out = append(out, x)
		default:
			return out
		}
	}
}

func TestBacklogCatchUpSendsEverything(t *testing.T) {
	m := fakeNode(t, 1300)
	c := &client{out: make(chan []byte, 64), subs: map[[2]string]bool{}}
	(&Hub{}).sendBacklog(context.Background(), c, m, "s1", 10)
	batches := drain(t, c)
	next, covered := 11, 10
	for _, b := range batches {
		if b.MoreAfter || b.HasMore != nil {
			t.Fatalf("a complete catch-up says more_after %v / has_more %v", b.MoreAfter, b.HasMore)
		}
		// Every batch carries its span, and continues exactly where the previous one ended.
		if b.History != "h1" || b.FromSeq == nil || b.ToSeq == nil || *b.FromSeq != covered {
			t.Fatalf("batch span history %q from %v to %v, want from %d", b.History, b.FromSeq, b.ToSeq, covered)
		}
		covered = *b.ToSeq
		for _, it := range b.Items {
			if it.Seq != next {
				t.Fatalf("got seq %d, want %d", it.Seq, next)
			}
			next++
		}
	}
	if next != 1301 {
		t.Fatalf("catch-up ended at seq %d, want everything through 1300 (used to stop after 500)", next-1)
	}
}

func TestBacklogCatchUpCapsAndSaysSo(t *testing.T) {
	m := fakeNode(t, 10000)
	c := &client{out: make(chan []byte, 64), subs: map[[2]string]bool{}}
	(&Hub{}).sendBacklog(context.Background(), c, m, "s1", 1)
	batches := drain(t, c)
	if len(batches) != backlogPages {
		t.Fatalf("%d batches, want %d", len(batches), backlogPages)
	}
	if !batches[len(batches)-1].MoreAfter {
		t.Fatal("the last batch of a capped catch-up must say more_after")
	}
	if batches[len(batches)-1].BatchMore {
		t.Fatal("the last capped batch must not set batch_more")
	}
	for _, b := range batches[:len(batches)-1] {
		if b.MoreAfter {
			t.Fatal("only the last batch says more_after")
		}
		if !b.BatchMore {
			t.Fatal("intermediate catch-up batches must set batch_more")
		}
	}
}

// TestRuntimeItemsForwardMoreAfter drives the five testdata/session_push_flags.json cases through real onEvent, with per-query Lookup hits and the forwarded more_after flag.
func TestRuntimeItemsForwardMoreAfter(t *testing.T) {
	raw, err := os.ReadFile("testdata/session_push_flags.json")
	if err != nil {
		t.Fatal(err)
	}
	var cs []struct {
		SID     string          `json:"sid"`
		Event   json.RawMessage `json:"event"`
		More    bool            `json:"want_forward_more"`
		Queries []struct {
			Query string `json:"query"`
			Want  bool   `json:"want"`
		} `json:"queries"`
	}
	if err := json.Unmarshal(raw, &cs); err != nil {
		t.Fatal(err)
	}
	sess := sessioncache.NewSession(false, false, false, 0)
	m := newMachine(&Hub{}, MachineConfig{ID: "m1", Name: "m1"})
	subs := map[[2]string]bool{}
	for _, c := range cs {
		subs[[2]string{m.cfg.ID, c.SID}] = true
	}
	cl := &client{out: make(chan []byte, len(cs)), subs: subs}
	m.hub = &Hub{clients: map[*client]struct{}{cl: {}}}
	for _, c := range cs {
		m.onEvent("session.items", c.Event)
		key := sessioncache.NewKey(m.cfg.ID, c.SID)
		for _, q := range c.Queries {
			v, _ := url.ParseQuery(q.Query)
			if _, ok := m.hub.sessionCache.Lookup(key, sess, sessioncache.QueryFrom(v)); ok != q.Want {
				t.Errorf("%s query %q: hit=%v want %v", c.SID, q.Query, ok, q.Want)
			}
		}
		if fs := drain(t, cl); len(fs) != 1 || fs[0].MoreAfter != c.More {
			t.Errorf("%s: forwarded %d frames, want more_after=%v", c.SID, len(fs), c.More)
		} else {
			var want struct {
				BatchMore bool `json:"batch_more"`
			}
			_ = json.Unmarshal(c.Event, &want)
			if fs[0].BatchMore != want.BatchMore {
				t.Errorf("%s: forwarded batch_more=%v, want %v", c.SID, fs[0].BatchMore, want.BatchMore)
			}
		}
	}
}

// TestBacklogRequestParams pins fold_work (initial fold subscriptions only); catch-up omits turns/fold_work and carries after_seq, while the initial page asks turns=2.
func TestBacklogRequestParams(t *testing.T) {
	asked := make(chan json.RawMessage, 16)
	m := newPipedMachine(t, func(_ context.Context, _ string, params json.RawMessage) (any, error) {
		asked <- params
		return map[string]any{"items": []proto.Item{}, "history": "h1", "to_seq": 5}, nil
	})
	send := func(since int, fold, lazy bool) json.RawMessage {
		c := &client{out: make(chan []byte, 8), subs: map[[2]string]bool{}, fold: fold, lazy: lazy}
		(&Hub{}).sendBacklog(context.Background(), c, m, "s1", since)
		return <-asked
	}
	for _, tc := range []struct {
		fold  bool
		since int
		want  bool
	}{{true, 0, true}, {true, 5, false}, {false, 0, false}} {
		var p struct {
			FoldWork bool `json:"fold_work"`
		}
		_ = json.Unmarshal(send(tc.since, tc.fold, false), &p)
		if p.FoldWork != tc.want {
			t.Fatalf("fold_work=%v since=%d: got %v", tc.fold, tc.since, p.FoldWork)
		}
	}
	var catchUp map[string]any
	_ = json.Unmarshal(send(5, true, true), &catchUp)
	if catchUp["after_seq"] != float64(5) {
		t.Fatalf("catch-up after_seq = %v, want 5", catchUp["after_seq"])
	}
	if _, ok := catchUp["turns"]; ok {
		t.Fatalf("catch-up must omit turns, got %+v", catchUp)
	}
	if _, ok := catchUp["fold_work"]; ok {
		t.Fatalf("catch-up must omit fold_work, got %+v", catchUp)
	}
	var initial map[string]any
	_ = json.Unmarshal(send(0, true, true), &initial)
	if initial["turns"] != float64(2) || initial["fold_work"] != true {
		t.Fatalf("initial params = %+v, want turns=2 fold_work=true", initial)
	}
	if _, ok := initial["after_seq"]; ok {
		t.Fatalf("initial backlog must omit after_seq, got %+v", initial)
	}
}

func TestWebSocketItemsAndBacklogSerializeCommittedToSeq(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	// 1. Live session.items push forwards explicit zero, positive, and omitted committed_to_seq.
	for _, tc := range []struct {
		name      string
		committed *int
	}{
		{"zero", intPtr(0)},
		{"positive", intPtr(40)},
		{"omitted", nil},
	} {
		t.Run("push_"+tc.name, func(t *testing.T) {
			m := newMachine(&Hub{}, MachineConfig{ID: "m1", Name: "m1"})
			cl := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{{"m1", "s1"}: true}}
			m.hub = &Hub{clients: map[*client]struct{}{cl: {}}}
			payload := map[string]any{
				"session_id": "s1",
				"items": []proto.Item{
					{ID: "41@live#0", Seq: 41, Role: "user", Kind: proto.KindText, Text: "hi"},
					{ID: "42@live#0", Seq: 42, Role: "assistant", Kind: proto.KindText, Text: "hello"},
				},
				"history":  "h1",
				"from_seq": 40,
				"to_seq":   42,
			}
			if tc.committed != nil {
				payload["committed_to_seq"] = *tc.committed
			}
			rawEvent, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			m.onEvent("session.items", rawEvent)
			raw := <-cl.out
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			v, has := got["committed_to_seq"]
			if tc.committed == nil {
				if has {
					t.Fatalf("expected committed_to_seq to be omitted, got %v", got)
				}
			} else if !has || v != float64(*tc.committed) {
				t.Fatalf("expected committed_to_seq=%d, got %v (present=%v)", *tc.committed, v, has)
			}
		})
	}

	// 2. Subscribe backlog (both since==0 latest page and since>0 catch-up) serializes committed_to_seq.
	for _, tc := range []struct {
		name      string
		since     int
		committed *int
	}{
		{"latest_zero", 0, intPtr(0)},
		{"latest_positive", 0, intPtr(40)},
		{"latest_omitted", 0, nil},
		{"catchup_zero", 1, intPtr(0)},
		{"catchup_positive", 40, intPtr(40)},
		{"catchup_omitted", 40, nil},
	} {
		t.Run("backlog_"+tc.name, func(t *testing.T) {
			m := newPipedMachine(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method != "session.items" {
					return nil, fmt.Errorf("unexpected %s", method)
				}
				resp := map[string]any{
					"items":    []proto.Item{{ID: "41@live#0", Seq: 41, Role: "user", Kind: proto.KindText, Text: "hi"}},
					"has_more": false,
					"history":  "h1",
					"to_seq":   42,
				}
				if tc.since > 0 {
					resp["from_seq"] = tc.since
				}
				if tc.committed != nil {
					resp["committed_to_seq"] = *tc.committed
				}
				return resp, nil
			})
			c := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{}}
			(&Hub{}).sendBacklog(context.Background(), c, m, "s1", tc.since)
			raw := <-c.out
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			v, has := got["committed_to_seq"]
			if tc.committed == nil {
				if has {
					t.Fatalf("expected committed_to_seq to be omitted, got %v", got)
				}
			} else if !has || v != float64(*tc.committed) {
				t.Fatalf("expected committed_to_seq=%d, got %v (present=%v)", *tc.committed, v, has)
			}
		})
	}

	// 3. Multi-page uncapped subscribe backlog sets batch_more on intermediate pages without setting more_after,
	// so clients replacing an uncommitted tail (40..50) do not reload prematurely after page 1 (40->44).
	for _, tc := range []struct {
		name  string
		endTo int
	}{
		{"full_replace_40_44_50", 50},
		{"shrunk_tail_40_44_47", 47},
	} {
		t.Run("multipage_backlog_"+tc.name, func(t *testing.T) {
			m := newPipedMachine(t, func(_ context.Context, method string, params json.RawMessage) (any, error) {
				if method != "session.items" {
					return nil, fmt.Errorf("unexpected %s", method)
				}
				var p struct {
					AfterSeq int `json:"after_seq"`
				}
				_ = json.Unmarshal(params, &p)
				if p.AfterSeq == 40 {
					return map[string]any{
						"items":      []proto.Item{{ID: "41@disk#0", Seq: 41, Role: "assistant", Kind: proto.KindText, Text: "p1"}},
						"history":    "h1",
						"from_seq":   40,
						"to_seq":     44,
						"more_after": true,
					}, nil
				}
				return map[string]any{
					"items":      []proto.Item{{ID: fmt.Sprintf("%d@disk#0", tc.endTo), Seq: tc.endTo, Role: "assistant", Kind: proto.KindText, Text: "p2"}},
					"history":    "h1",
					"from_seq":   44,
					"to_seq":     tc.endTo,
					"more_after": false,
				}, nil
			})
			c := &client{out: make(chan []byte, 8), subs: map[[2]string]bool{}}
			(&Hub{}).sendBacklog(context.Background(), c, m, "s1", 40)
			batches := drain(t, c)
			if len(batches) != 2 {
				t.Fatalf("got %d batches, want 2", len(batches))
			}
			if !batches[0].BatchMore || batches[0].MoreAfter {
				t.Fatalf("page 1 flags: batch_more=%v more_after=%v, want true/false", batches[0].BatchMore, batches[0].MoreAfter)
			}
			if batches[0].FromSeq == nil || *batches[0].FromSeq != 40 || batches[0].ToSeq == nil || *batches[0].ToSeq != 44 {
				t.Fatalf("page 1 span: from=%v to=%v, want 40..44", batches[0].FromSeq, batches[0].ToSeq)
			}
			if batches[1].BatchMore || batches[1].MoreAfter {
				t.Fatalf("page 2 flags: batch_more=%v more_after=%v, want false/false", batches[1].BatchMore, batches[1].MoreAfter)
			}
			if batches[1].FromSeq == nil || *batches[1].FromSeq != 44 || batches[1].ToSeq == nil || *batches[1].ToSeq != tc.endTo {
				t.Fatalf("page 2 span: from=%v to=%v, want 44..%d", batches[1].FromSeq, batches[1].ToSeq, tc.endTo)
			}
		})
	}
}
