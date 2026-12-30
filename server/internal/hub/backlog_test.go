package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// pipedNodePeer connects the caller to an in-memory node using the RPC codec.
func pipedNodePeer(t testing.TB, handle func(context.Context, string, json.RawMessage) (any, error)) *rpc.Peer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	hubIn, nodeOut := io.Pipe()
	nodeIn, hubOut := io.Pipe()
	hub, node := rpc.New("h", hubOut), rpc.New("n", nodeOut)
	node.OnRequest = handle
	go func() { _ = hub.Serve(ctx, hubIn) }()
	go func() { _ = node.Serve(ctx, nodeIn) }()
	t.Cleanup(func() { cancel(); _ = hubOut.Close(); _ = nodeOut.Close() })
	return hub
}

// newPipedMachine wires an in-memory node RPC pair to a hub Machine and centralizes pipe/Serve/cleanup setup.
func newPipedMachine(t *testing.T, onRequest func(context.Context, string, json.RawMessage) (any, error)) *Machine {
	t.Helper()
	m := newMachine(&Hub{}, MachineConfig{ID: "m1", Name: "m1"})
	m.peer = pipedNodePeer(t, onRequest)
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

func drain(t *testing.T, c *client) []decodedItemsFrame {
	t.Helper()
	var out []decodedItemsFrame
	for _, raw := range ringSent(c) {
		out = append(out, decodeItemsFrame(t, raw))
	}
	return out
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
	requireNoError(t, err)
	var cs []struct {
		SID     string          `json:"sid"`
		Event   json.RawMessage `json:"event"`
		More    bool            `json:"want_forward_more"`
		Queries []struct {
			Query string `json:"query"`
			Want  bool   `json:"want"`
		} `json:"queries"`
	}
	requireNoError(t, json.Unmarshal(raw, &cs))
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
	checkCommitted := func(t *testing.T, raw []byte, want *int) {
		t.Helper()
		got := meshDecode[map[string]any](t, raw)
		v, has := got["committed_to_seq"]
		if want == nil {
			requireThat(t, !has, "expected committed_to_seq to be omitted, got %v", got)
		} else if !has || v != float64(*want) {
			t.Fatalf("expected committed_to_seq=%d, got %v (present=%v)", *want, v, has)
		}
	}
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
			requireNoError(t, err)
			m.onEvent("session.items", rawEvent)
			checkCommitted(t, <-cl.out, tc.committed)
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
			checkCommitted(t, <-c.out, tc.committed)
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

func TestSendBacklogReconcileHotCacheRetryStaleAndErrorFrame(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	t.Run("hot_cache_hit_skips_node_rpc", func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		var calls atomic.Int32
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = pipedNodePeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			calls.Add(1)
			return nil, errors.New("unexpected rpc")
		})
		m.setSessionList([]proto.Session{{SessionID: "s1", Status: "done", State: "idle", Rev: 7}})
		k, sess := m.cacheSession("s1")
		h.sessionCache.ApplyPush(k, sess, sessioncache.NewSpan("hist-1", intPtr(0), intPtr(5), nil), false, []proto.Item{
			{ID: "i1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "prompt"},
			{ID: "i5", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "final reply"},
		})
		c := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{}, lazy: true}
		h.sendBacklog(context.Background(), c, m, "s1", 3)
		frames := ringDecoded(t, ringSent(c))
		if calls.Load() != 0 || len(frames) != 1 || frames[0]["type"] != "items" || frames[0]["backlog"] != true || frames[0]["stale"] == true {
			t.Fatalf("hot-cache hit: calls=%d frames=%+v", calls.Load(), frames)
		}
	})

	t.Run("transient_retry_recovers_with_bounded_attempt_timeout", func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		var attempts atomic.Int32
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = newNeverDoneCaller(func(callCtx context.Context, method string, _ any, out any) error {
			if method != "session.items" {
				return errors.New("unexpected method")
			}
			deadline, ok := callCtx.Deadline()
			if !ok || time.Until(deadline) > sessioncache.DefaultBacklogAttemptTimeout+time.Second {
				return errors.New("attempt timeout not bounded")
			}
			if attempts.Add(1) == 1 {
				return errors.New("temporary connection reset")
			}
			raw, _ := json.Marshal(map[string]any{
				"items":   []proto.Item{{ID: "i11", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "recovered"}},
				"history": "hist-2", "from_seq": 10, "to_seq": 11,
			})
			return json.Unmarshal(raw, out)
		})
		c := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{}}
		h.sendBacklog(context.Background(), c, m, "s1", 10)
		frames := ringDecoded(t, ringSent(c))
		if attempts.Load() != 2 || len(frames) != 1 || frames[0]["type"] != "items" || frames[0]["backlog"] != true {
			t.Fatalf("retry recovery: attempts=%d frames=%+v", attempts.Load(), frames)
		}
	})

	t.Run("stale_fallback_sets_more_after_and_zero_progress_emits_error_frame", func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = pipedNodePeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: "runtime_away", Message: "node timeout"}
		})
		m.setSessionList([]proto.Session{{SessionID: "s1", Status: "done", State: "idle", Rev: 4}})
		k, oldSess := m.cacheSession("s1")
		h.sessionCache.ApplyPush(k, oldSess, sessioncache.NewSpan("hist-3", intPtr(10), intPtr(13), nil), false, []proto.Item{
			{ID: "i11", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "step"},
			{ID: "i13", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "tail"},
		})
		m.setSessionList([]proto.Session{{SessionID: "s1", Status: "done", State: "idle", Rev: 5}})
		m.mu.Lock()
		m.lastSeq["s1"], m.lastHistory["s1"] = 20, "hist-3"
		m.mu.Unlock()

		// Forward progress (after=10 < coveredTo=13): serves stale items with more_after=true.
		c1 := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{}, lazy: true}
		h.sendBacklog(context.Background(), c1, m, "s1", 10)
		f1 := ringDecoded(t, ringSent(c1))
		if len(f1) != 1 || f1[0]["type"] != "items" || f1[0]["stale"] != true || f1[0]["fallback"] != true || f1[0]["partial"] != true || f1[0]["more_after"] != true {
			t.Fatalf("stale forward fallback = %+v", f1)
		}

		// Zero progress (after=13 == coveredTo=13, rev lagged): emits structured BacklogErrorFrame.
		c2 := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{}, lazy: true}
		h.sendBacklog(context.Background(), c2, m, "s1", 13)
		f2 := ringDecoded(t, ringSent(c2))
		if len(f2) != 1 || f2[0]["type"] != "error" || f2[0]["backlog"] != true || f2[0]["incomplete"] != true || f2[0]["retryable"] != true ||
			f2[0]["since_seq"] != float64(13) || f2[0]["after_seq"] != float64(13) || f2[0]["latest_seq"] != float64(20) ||
			f2[0]["history"] != "hist-3" || f2[0]["session_status"] != "done" || f2[0]["session_rev"] != float64(5) {
			t.Fatalf("zero-progress error frame = %+v", f2)
		}
	})

	t.Run("protocol_refusal_emits_non_retryable_error_without_retries", func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		var calls atomic.Int32
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = pipedNodePeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			calls.Add(1)
			return nil, &rpc.Error{Code: "not_found", Message: "missing"}
		})
		c := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{}}
		h.sendBacklog(context.Background(), c, m, "s1", 10)
		frames := ringDecoded(t, ringSent(c))
		if calls.Load() != 1 || len(frames) != 1 || frames[0]["type"] != "error" || frames[0]["backlog"] != true || frames[0]["incomplete"] != true || frames[0]["retryable"] != false {
			t.Fatalf("protocol refusal: calls=%d frames=%+v", calls.Load(), frames)
		}
	})
}

func TestSubscribeBacklogLifecycle(t *testing.T) {
	for _, action := range []string{"unsubscribe", "disconnect"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newTestHub(t)
				m := newMachine(h, MachineConfig{ID: "m1"})
				var fetch context.Context
				release := make(chan struct{}, 1)
				defer close(release)
				m.peer = newNeverDoneCaller(func(ctx context.Context, method string, _, _ any) error {
					if method == "session.items" {
						fetch = ctx
						<-release // The node may return after cancellation.
					}
					return nil
				})
				registerMachine(h, m)
				ended := make(chan struct{})
				transport := relayPipeTransport{handler: http.HandlerFunc(h.serveWS), ended: ended}
				conn, _, err := websocket.Dial(t.Context(), "ws://hub.example.com/api/v1/ws", &websocket.DialOptions{
					HTTPClient: &http.Client{Transport: transport},
				})
				requireNoError(t, err)
				defer conn.CloseNow()
				a := &app{conn: conn}
				a.send(t, map[string]any{"type": "subscribe", "machine_id": "m1", "session_id": "s1", "since_seq": 1})
				synctest.Wait()
				requireThat(t, fetch != nil && fetch.Err() == nil, "expected an in-flight session.items")
				if action == "unsubscribe" {
					a.send(t, map[string]any{"type": "unsubscribe", "machine_id": "m1", "session_id": "s1"})
					synctest.Wait()
					requireThat(t, fetch.Err() == context.Canceled, "unsubscribe left session.items active")
				}
				requireNoError(t, conn.CloseNow())
				synctest.Wait()
				requireErrorIs(t, fetch.Err(), context.Canceled)
				select {
				case <-ended:
					t.Fatal("serveWS returned with session.items still blocked")
				default:
				}
				release <- struct{}{}
				waitDone(t, ended, "serveWS after session.items exited")
			})
		})
	}
}
