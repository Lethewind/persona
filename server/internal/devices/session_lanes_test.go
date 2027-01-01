package devices

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type laneTestHarness struct {
	d        *Devices
	m        *Machine
	nodePeer *rpc.Peer
	mu       sync.Mutex
	handlers map[string]func(ctx context.Context, params json.RawMessage) (any, error)
}

func (l *sessionLanes) acquire(ctx context.Context, t laneTarget) error {
	l.mu.Lock()
	return l.acquireLocked(ctx, t)
}

func startLaneTestHarness(t *testing.T) *laneTestHarness {
	t.Helper()
	d := New(Options{Hub: &fakeHost{}, Store: newMemStore()})
	caps := append(slices.Clone(nodeproto.Required), nodeproto.SessionRoutes, nodeproto.SessionRouteLeases, nodeproto.SessionRouteFencing)
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	mgrPeer, nodePeer := rpc.New("m", c2sW), rpc.New("n", s2cW)
	h := &laneTestHarness{d: d, nodePeer: nodePeer, handlers: map[string]func(context.Context, json.RawMessage) (any, error){}}
	nodePeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		h.mu.Lock()
		fn := h.handlers[method]
		h.mu.Unlock()
		if fn != nil {
			return fn(ctx, params)
		}
		return map[string]any{"ok": true}, nil
	}
	m := newMachine(d, MachineConfig{ID: "box", Name: "Box", Kind: "local"})
	m.mu.Lock()
	m.peer, m.online, m.info = mgrPeer, true, proto.NodeInfo{Hostname: "box", Version: "dev", Protocol: nodeproto.Version, Capabilities: caps}
	m.mu.Unlock()
	mgrPeer.OnEvent = m.onEvent
	d.mu.Lock()
	d.byID["box"], d.entries = m, []*Machine{m}
	d.mu.Unlock()
	h.m = m
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = mgrPeer.Serve(ctx, s2cR) }()
	go func() { _ = nodePeer.Serve(ctx, c2sR) }()
	t.Cleanup(func() {
		cancel()
		_ = c2sW.Close()
		_ = s2cW.Close()
		_ = c2sR.Close()
		_ = s2cR.Close()
		mgrPeer.Close(nil)
		nodePeer.Close(nil)
	})
	return h
}

func (h *laneTestHarness) on(method string, fn func(ctx context.Context, params json.RawMessage) (any, error)) {
	h.mu.Lock()
	h.handlers[method] = fn
	h.mu.Unlock()
}

func (h *laneTestHarness) call(ctx context.Context, method, params string) error {
	_, err := h.d.Call(ctx, devicewire.NodeCall{MachineID: "box", Method: method, Params: json.RawMessage(params)})
	return err
}

func (h *laneTestHarness) callAsync(ctx context.Context, method, params string) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- h.call(ctx, method, params) }()
	return ch
}

// Exported test-only adapters so external devices_test can exercise agentdelivery without an import cycle.
func StartLaneTestHarness(t *testing.T) *laneTestHarness { return startLaneTestHarness(t) }
func (h *laneTestHarness) Devices() *Devices             { return h.d }
func (h *laneTestHarness) PushSessions(t *testing.T, ss ...proto.Session) {
	pushSessions(t, h.m, ss...)
}
func (h *laneTestHarness) On(method string, fn func(context.Context, json.RawMessage) (any, error)) {
	h.on(method, fn)
}
func (h *laneTestHarness) CallAsync(ctx context.Context, method, params string) <-chan error {
	return h.callAsync(ctx, method, params)
}
func (h *laneTestHarness) WaitLifecycleQueue(t *testing.T, sid string, want int) {
	h.waitQueue(t, sid, sessionLaneLifecycle, want)
}
func NewPreflightTestDevices() *Devices { return New(Options{Hub: &fakeHost{}, Store: newMemStore()}) }

func (h *laneTestHarness) waitQueue(t *testing.T, sid string, lane uint8, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.m.lanes.mu.Lock()
		e := h.m.lanes.sessions[sid]
		n := 0
		if e != nil {
			n = len(e.queue[lane])
		}
		h.m.lanes.mu.Unlock()
		if n >= want {
			return
		}
		<-time.After(100 * time.Microsecond) // a timer, so that a bubble's clock moves too
	}
	t.Fatalf("timed out waiting for %s lane %d queue >= %d", sid, lane, want)
}

func assertRPCErrorCode(t *testing.T, err error, want string) *rpc.Error {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != want {
		t.Fatalf("err = %v, want rpc.Error(%s)", err, want)
	}
	return re
}

func TestSessionLanesMessageFIFOAndOneInFlight(t *testing.T) {
	h := startLaneTestHarness(t)
	send1Started, releaseSend1 := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var order []string
	var inFlight, maxInFlight atomic.Int32

	h.on("session.send", func(_ context.Context, params json.RawMessage) (any, error) {
		cur := inFlight.Add(1)
		for {
			if prev := maxInFlight.Load(); cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		var p struct{ Text string }
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		order = append(order, p.Text)
		mu.Unlock()
		if p.Text == "first" {
			close(send1Started)
			<-releaseSend1
		}
		return map[string]any{"ok": true}, nil
	})

	err1 := h.callAsync(context.Background(), "session.send", `{"session_id":"s1","text":"first","client_msg_id":"op-1"}`)
	<-send1Started
	err2 := h.callAsync(context.Background(), "session.send", `{"session_id":"s1","text":"second","client_msg_id":"op-2"}`)

	re := assertRPCErrorCode(t, h.call(context.Background(), "session.send", `{"session_id":"s1","text":"first","client_msg_id":"op-1"}`), proto.CodeDuplicateOp)
	var dupData struct{ Delivered string }
	if json.Unmarshal(re.Data, &dupData) != nil || dupData.Delivered != "none" {
		t.Fatalf("duplicate op data = %s, want delivered:none", string(re.Data))
	}

	close(releaseSend1)
	if err := <-err1; err != nil {
		t.Fatalf("send 1 failed: %v", err)
	}
	if err := <-err2; err != nil {
		t.Fatalf("send 2 failed: %v", err)
	}
	if maxInFlight.Load() != 1 {
		t.Fatalf("max concurrent message-lane sends = %d, want 1", maxInFlight.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(order, []string{"first", "second"}) {
		t.Fatalf("message lane order = %v, want [first second]", order)
	}
}

func TestSessionLanesControlBypassesMessageAndChecksFreshness(t *testing.T) {
	h := startLaneTestHarness(t)
	sendStarted, releaseSend := make(chan struct{}), make(chan struct{})
	var interruptCalls, answerCalls atomic.Int32

	h.on("session.send", func(context.Context, json.RawMessage) (any, error) {
		close(sendStarted)
		<-releaseSend
		return map[string]any{"ok": true}, nil
	})
	h.on("session.interrupt", func(context.Context, json.RawMessage) (any, error) {
		interruptCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})
	h.on("codex.answer", func(context.Context, json.RawMessage) (any, error) {
		answerCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})

	pushSessions(t, h.m, proto.Session{SessionID: "s1", Status: proto.StatusWorking, PendingInteractions: 1})
	sendDone := h.callAsync(context.Background(), "session.send", `{"session_id":"s1","text":"long send"}`)
	<-sendStarted

	if err := h.call(context.Background(), "session.interrupt", `{"session_id":"s1"}`); err != nil {
		t.Fatalf("interrupt failed: %v", err)
	}
	if err := h.call(context.Background(), "codex.answer", `{"session_id":"s1","id":"ix-1"}`); err != nil {
		t.Fatalf("first codex.answer failed: %v", err)
	}
	if interruptCalls.Load() != 1 || answerCalls.Load() != 1 {
		t.Fatalf("control calls = (%d, %d), want (1, 1)", interruptCalls.Load(), answerCalls.Load())
	}
	assertRPCErrorCode(t, h.call(context.Background(), "codex.answer", `{"session_id":"s1","id":"ix-1"}`), proto.CodeStaleInteraction)
	if answerCalls.Load() != 1 {
		t.Fatalf("stale interaction reached node: %d", answerCalls.Load())
	}

	close(releaseSend)
	if err := <-sendDone; err != nil {
		t.Fatalf("send failed: %v", err)
	}

	pushSessions(t, h.m, proto.Session{SessionID: "s1", Status: proto.StatusDone}, proto.Session{SessionID: "s-fresh-done", Status: proto.StatusDone})
	for _, sid := range []string{"s1", "s-fresh-done"} {
		assertRPCErrorCode(t, h.call(context.Background(), "session.interrupt", `{"session_id":"`+sid+`","expected_turn_id":"turn-old"}`), proto.CodeTurnOverBackground)
	}
	if interruptCalls.Load() != 1 {
		t.Fatalf("stale turn interrupt reached node: %d", interruptCalls.Load())
	}
}

func TestSessionLanesConcurrentDuplicateAnswerAndCancelCleanup(t *testing.T) {
	h := startLaneTestHarness(t)
	ansStarted, releaseAns := make(chan struct{}), make(chan struct{})
	var ansCalls atomic.Int32
	h.on("codex.answer", func(context.Context, json.RawMessage) (any, error) {
		ansCalls.Add(1)
		close(ansStarted)
		<-releaseAns
		return map[string]any{"ok": true}, nil
	})

	ans1Done := h.callAsync(context.Background(), "codex.answer", `{"session_id":"s-ix","id":"ix-concurrent"}`)
	<-ansStarted
	assertRPCErrorCode(t, h.call(context.Background(), "codex.answer", `{"session_id":"s-ix","id":"ix-concurrent"}`), proto.CodeStaleInteraction)
	close(releaseAns)
	if err := <-ans1Done; err != nil || ansCalls.Load() != 1 {
		t.Fatalf("first answer err=%v calls=%d", err, ansCalls.Load())
	}

	send1Started, releaseSend1 := make(chan struct{}), make(chan struct{})
	h.on("session.send", func(_ context.Context, params json.RawMessage) (any, error) {
		if parseLaneTarget("session.send", params).opID == "op-hold" {
			close(send1Started)
			<-releaseSend1
		}
		return map[string]any{"ok": true}, nil
	})

	holdDone := h.callAsync(context.Background(), "session.send", `{"session_id":"s-cancel","text":"hold","client_msg_id":"op-hold"}`)
	<-send1Started
	ctx, cancel := context.WithCancel(context.Background())
	queuedDone := h.callAsync(ctx, "session.send", `{"session_id":"s-cancel","text":"queued","client_msg_id":"op-retry"}`)
	h.waitQueue(t, "s-cancel", sessionLaneMessage, 1)
	cancel()
	var re *rpc.Error
	if err := <-queuedDone; err == nil || !errors.As(err, &re) || re.Message != context.Canceled.Error() {
		t.Fatalf("canceled queued send err = %v, want rpc.Error(%q)", err, context.Canceled.Error())
	}
	close(releaseSend1)
	if err := <-holdDone; err != nil {
		t.Fatalf("hold send failed: %v", err)
	}
	if err := h.call(context.Background(), "session.send", `{"session_id":"s-cancel","text":"retried","client_msg_id":"op-retry"}`); err != nil {
		t.Fatalf("retry after canceled queued op failed: %v", err)
	}
}

func TestParseLaneTargetIgnoresNestedAndAlternateSpellings(t *testing.T) {
	for _, tc := range []struct {
		method, raw string
		want        laneTarget
	}{
		{"session.send", `{"text":"ignore \"session_id\":\"fake\" and \"client_msg_id\":\"bad\"","nested":{"session_id":"nested"},"session_id":"real-s","client_msg_id":"op-real"}`,
			laneTarget{lane: sessionLaneMessage, sessionID: "real-s", opID: "op-real"}},
		{"session.start", `{"resume_session_id":"r-1","prompt":"hi"}`, laneTarget{lane: sessionLaneLifecycle, sessionID: "r-1"}},
		{"session.start", `{"prompt":"hi"}`, laneTarget{}},
		{"session.send", `{"SESSION_ID":"s-up","CLIENT_MSG_ID":"op-up"}`, laneTarget{lane: sessionLaneMessage, sessionID: "s-up", opID: "op-up"}},
		{"session.send", `{"SESSION_ID":"wrong","session_id":"exact","OP_ID":"op-fold","op_id":"op-exact"}`, laneTarget{lane: sessionLaneMessage, sessionID: "exact", opID: "op-exact"}},
		{"session.send", `{"session_id":"s1","SESSION_ID":""}`, laneTarget{lane: sessionLaneMessage, sessionID: "s1"}},
		{"session.send", `{"session_id":"s1","client_msg_id":"m1","CLIENT_MSG_ID":""}`, laneTarget{lane: sessionLaneMessage, sessionID: "s1", opID: "m1"}},
		{"session.send", `{"session_id":"s1","op_id":"op1","OP_ID":""}`, laneTarget{lane: sessionLaneMessage, sessionID: "s1", opID: "op1"}},
		{"codex.answer", `{"session_id":"s1","id":"i1","ID":"","expected_turn_id":"t1","EXPECTED_TURN_ID":""}`, laneTarget{lane: sessionLaneControl, sessionID: "s1", interactionID: "i1", expectedTurnID: "t1"}},
		{"session.start", `{"resume_session_id":"s1","RESUME_SESSION_ID":""}`, laneTarget{lane: sessionLaneLifecycle, sessionID: "s1"}},
		{"session.send", `{"session_id":"s1","text":"` + "\xff" + `","client_msg_id":"op1"}`, laneTarget{lane: sessionLaneMessage, sessionID: "s1", opID: "op1"}},
		{"codex.answer", "{\"session\\u005fid\":\"s-esc\",\"\\u0069d\":\"ix-esc\"}", laneTarget{lane: sessionLaneControl, sessionID: "s-esc", interactionID: "ix-esc"}},
	} {
		if got := parseLaneTarget(tc.method, json.RawMessage(tc.raw)); got != tc.want {
			t.Fatalf("parseLaneTarget(%q, %s) = %+v, want %+v", tc.method, tc.raw, got, tc.want)
		}
	}
	routeRaw := json.RawMessage("{\"session_id\":\"s1\",\"ROUTE\":{\"kind\":\"terminal\",\"id\":\"p1\"},\"\\u0072oute_epoch\":\"fake:1\"}")
	if !hasRouteParamKeys(routeRaw) {
		t.Fatalf("hasRouteParamKeys(%s) = false", string(routeRaw))
	}
	var m map[string]any
	if err := json.Unmarshal(stripRouteFields(routeRaw), &m); err != nil || len(m) != 1 || m["session_id"] != "s1" {
		t.Fatalf("unexpected stripped map %v (err=%v)", m, err)
	}
}

func TestLaneDispatchPreservesUnrelatedJSON(t *testing.T) {
	const extra = `"extra":[9007199254740993,{"ID":"nested","ID":"second"}]`
	const raw = ` {"ID":"old","SESSION_ID":"other",` + extra + `,"session_id":"s1","id":"i1","\u0049D":"","EXPECTED_TURN_ID":"","expected_turn_id":"t1"} `
	var m Machine
	input := json.RawMessage(raw)
	wire, _, err := m.callWithSessionLane(t.Context(), "codex.answer", input, func(p json.RawMessage) error {
		var args struct {
			SessionID string `json:"session_id"`
			ID        string `json:"id"`
			Turn      string `json:"expected_turn_id"`
		}
		if err := json.Unmarshal(p, &args); err != nil {
			return err
		}
		if args.SessionID != "s1" || args.ID != "i1" || args.Turn != "t1" {
			t.Fatalf("node decoded %+v from %s", args, p)
		}
		return nil
	})
	if err != nil || !bytes.Contains(wire, []byte(extra)) || string(input) != raw {
		t.Fatalf("dispatched %s, original %s, err %v", wire, input, err)
	}
}

func TestSessionLanesLifecycleWaitsForMessageAndControl(t *testing.T) {
	h := startLaneTestHarness(t)
	msgStarted, releaseMsg := make(chan struct{}), make(chan struct{})
	ctrlStarted, releaseCtrl := make(chan struct{}), make(chan struct{})
	lifeStarted, releaseLife := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var events []string
	record := func(ev string) { mu.Lock(); events = append(events, ev); mu.Unlock() }

	h.on("session.send", func(_ context.Context, params json.RawMessage) (any, error) {
		var p struct{ Text string }
		_ = json.Unmarshal(params, &p)
		record("msg:" + p.Text + ":start")
		if p.Text == "before" {
			close(msgStarted)
			<-releaseMsg
		}
		record("msg:" + p.Text + ":end")
		return map[string]any{"ok": true}, nil
	})
	h.on("session.modes", func(context.Context, json.RawMessage) (any, error) {
		record("ctrl:start")
		close(ctrlStarted)
		<-releaseCtrl
		record("ctrl:end")
		return map[string]any{"ok": true}, nil
	})
	h.on("session.close", func(context.Context, json.RawMessage) (any, error) {
		record("life:start")
		close(lifeStarted)
		<-releaseLife
		record("life:end")
		return map[string]any{"ok": true}, nil
	})

	msg1Done := h.callAsync(context.Background(), "session.send", `{"session_id":"s1","text":"before"}`)
	<-msgStarted
	ctrlDone := h.callAsync(context.Background(), "session.modes", `{"session_id":"s1","effort":"high"}`)
	<-ctrlStarted
	lifeDone := h.callAsync(context.Background(), "session.close", `{"session_id":"s1"}`)
	h.waitQueue(t, "s1", sessionLaneLifecycle, 1)

	select {
	case <-lifeStarted:
		t.Fatal("lifecycle started while message and control were active")
	default:
	}
	msg2Done := h.callAsync(context.Background(), "session.send", `{"session_id":"s1","text":"after"}`)
	close(releaseMsg)
	if err := <-msg1Done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-lifeStarted:
		t.Fatal("lifecycle started while control was active")
	default:
	}
	close(releaseCtrl)
	if err := <-ctrlDone; err != nil {
		t.Fatal(err)
	}
	<-lifeStarted
	close(releaseLife)
	for _, ch := range []<-chan error{lifeDone, msg2Done} {
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	lifeIdx, lifeEndIdx := slices.Index(events, "life:start"), slices.Index(events, "life:end")
	if lifeIdx < slices.Index(events, "msg:before:end") || lifeIdx < slices.Index(events, "ctrl:end") || slices.Index(events, "msg:after:start") < lifeEndIdx {
		t.Fatalf("ordering violated: %v", events)
	}
}

func TestSessionLanesExternalTurnWaitSteerAndBlocked(t *testing.T) {
	h := startLaneTestHarness(t)
	sentCh := make(chan string, 4)
	var answerCalls atomic.Int32
	h.on("session.send", func(_ context.Context, params json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &p)
		sentCh <- p.SessionID
		return map[string]any{"ok": true}, nil
	})
	h.on("codex.answer", func(context.Context, json.RawMessage) (any, error) {
		answerCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})

	termRow := proto.Session{SessionID: "s-term", Host: "herdr", Status: proto.StatusWorking}
	termRow.SetExternalTurn(true)
	codexRow := proto.Session{SessionID: "s-codex", SourceKind: "codex_app_server", Status: proto.StatusWorking}
	codexRow.SetExternalTurn(true)
	blockedRow := proto.Session{SessionID: "s-blk", SourceKind: "codex_app_server", Status: proto.StatusBlocked}
	blockedRow.SetExternalTurn(true)
	pushSessions(t, h.m, termRow, codexRow, blockedRow)

	if err := h.call(context.Background(), "session.send", `{"session_id":"s-codex","text":"steer me"}`); err != nil || <-sentCh != "s-codex" {
		t.Fatalf("steerable external-turn send failed: %v", err)
	}
	termDone := h.callAsync(context.Background(), "session.send", `{"session_id":"s-term","text":"wait for ext"}`)
	blkDone := h.callAsync(context.Background(), "session.send", `{"session_id":"s-blk","text":"wait behind blocked ext"}`)
	h.waitQueue(t, "s-term", sessionLaneMessage, 1)
	h.waitQueue(t, "s-blk", sessionLaneMessage, 1)
	select {
	case sid := <-sentCh:
		t.Fatalf("non-steerable/blocked send %q dispatched early", sid)
	default:
	}

	if err := h.call(context.Background(), "codex.answer", `{"session_id":"s-blk","id":"ix-blk"}`); err != nil || answerCalls.Load() != 1 {
		t.Fatalf("codex.answer on blocked external turn: err=%v calls=%d", err, answerCalls.Load())
	}

	pushSessions(t, h.m,
		proto.Session{SessionID: "s-term", Host: "herdr", Status: proto.StatusDone},
		codexRow,
		proto.Session{SessionID: "s-blk", SourceKind: "codex_app_server", Status: proto.StatusDone},
	)
	for _, ch := range []<-chan error{termDone, blkDone} {
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	got := []string{<-sentCh, <-sentCh}
	slices.Sort(got)
	if !slices.Equal(got, []string{"s-blk", "s-term"}) {
		t.Fatalf("woken sends = %v, want [s-blk s-term]", got)
	}
}

func TestSessionLanesAliasCanonicalizationAndRouteLease(t *testing.T) {
	h := startLaneTestHarness(t)
	row := proto.Session{SessionID: "canon-1", Status: proto.StatusWorking}
	row.SetAliases([]string{"alias-1"})
	row.SetRoutes([]proto.SessionRoute{
		{Kind: proto.SessionRouteAppServer, ID: "inst-a", Live: true, Loaded: true},
		{Kind: proto.SessionRouteAppServer, ID: "inst-b", Live: true, Loaded: true},
	})
	pushSessions(t, h.m, row)

	send1Started, releaseSend1 := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var seenRoutes []proto.SessionRouteRef
	var seenEpochs []proto.SessionRouteEpoch
	h.on("session.send", func(_ context.Context, params json.RawMessage) (any, error) {
		var p struct {
			Text       string                  `json:"text"`
			Route      proto.SessionRouteRef   `json:"route"`
			RouteEpoch proto.SessionRouteEpoch `json:"route_epoch"`
		}
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		seenRoutes, seenEpochs = append(seenRoutes, p.Route), append(seenEpochs, p.RouteEpoch)
		mu.Unlock()
		if p.Text == "via-canon" {
			close(send1Started)
			<-releaseSend1
		}
		return map[string]any{"ok": true}, nil
	})

	err1 := h.callAsync(context.Background(), "session.send", `{"session_id":"canon-1","text":"via-canon","client_msg_id":"op-shared"}`)
	<-send1Started
	assertRPCErrorCode(t, h.call(context.Background(), "session.send", `{"session_id":"alias-1","text":"dup-via-alias","client_msg_id":"op-shared"}`), proto.CodeDuplicateOp)

	err2 := h.callAsync(context.Background(), "session.send", `{"session_id":"alias-1","text":"via-alias","client_msg_id":"op-2"}`)
	h.waitQueue(t, "canon-1", sessionLaneMessage, 1)
	h.m.lanes.mu.Lock()
	_, separateAlias := h.m.lanes.sessions["alias-1"]
	h.m.lanes.mu.Unlock()
	if separateAlias {
		t.Fatal("alias-1 created separate lane entry")
	}

	close(releaseSend1)
	for _, ch := range []<-chan error{err1, err2} {
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seenRoutes) != 2 || !seenRoutes[0].Valid() || seenRoutes[0] != seenRoutes[1] || seenEpochs[0] == "" || seenEpochs[0] != seenEpochs[1] {
		t.Fatalf("routes=%+v epochs=%+v", seenRoutes, seenEpochs)
	}
}

func TestSessionLaneUsesPublishedLeaseBeforeObservation(t *testing.T) {
	h := startLaneTestHarness(t)
	row := proto.Session{SessionID: "canonical"}
	row.SetAliases([]string{"alias"})
	row.SetRoutes([]proto.SessionRoute{
		{Kind: proto.SessionRouteAppServer, ID: "a", Live: true, Loaded: true},
		{Kind: proto.SessionRouteAppServer, ID: "b", Live: true, Loaded: true},
	})
	rows := []proto.Session{row}
	// Pause the publisher between installing the lease and observing the list.
	h.m.mu.Lock()
	h.m.reconcileRouteLeasesLocked(rows)
	h.m.sessions = rows
	lease := h.m.routeLeases.leases["canonical"]
	h.m.mu.Unlock()
	defer h.m.lanes.observeSessions(rows)
	var received struct {
		Route proto.SessionRouteRef   `json:"route"`
		Epoch proto.SessionRouteEpoch `json:"route_epoch"`
	}
	h.on("session.send", func(_ context.Context, wire json.RawMessage) (any, error) {
		return nil, json.Unmarshal(wire, &received)
	})
	_, meta, err := h.m.callWithSessionLane(t.Context(), "session.send", json.RawMessage(`{"session_id":"alias","text":"hello"}`), func(wire json.RawMessage) error {
		h.m.lanes.mu.Lock()
		e := h.m.lanes.sessions["canonical"]
		held := e != nil && e.active[sessionLaneMessage] == 1
		h.m.lanes.mu.Unlock()
		if !held {
			t.Error("alias dispatched outside the canonical lane")
		}
		return h.m.call(t.Context(), "session.send", wire, nil)
	})
	if err != nil || meta.sessionID != "canonical" || received.Epoch == "" || received.Epoch != lease.epoch || received.Route != lease.holder {
		t.Fatalf("dispatched %+v with meta %+v, lease %+v, err %v", received, meta, lease, err)
	}
}

func TestSessionLaneAliasPublishedDuringFastSend(t *testing.T) {
	var m Machine
	row := proto.Session{SessionID: "canonical"}
	row.SetAliases([]string{"alias"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // a blocked close returns immediately
	_, _, err := m.callWithSessionLane(t.Context(), "session.send", json.RawMessage(`{"session_id":"alias","text":"first"}`), func(json.RawMessage) error {
		m.mu.Lock()
		m.updateSessionAliasesLocked([]proto.Session{row})
		m.mu.Unlock()
		m.lanes.observeSessions([]proto.Session{row})
		for _, sid := range []string{"canonical", "alias"} {
			_, _, err := m.callWithSessionLane(ctx, "session.close", json.RawMessage(`{"session_id":"`+sid+`"}`), func(json.RawMessage) error {
				t.Errorf("close of %q overtook the fast send", sid)
				return nil
			})
			if !errors.Is(err, errLaneNotDispatched) {
				t.Errorf("close of %q returned %v", sid, err)
			}
		}
		// A later alias update must not change the entry released by the send.
		m.mu.Lock()
		m.updateSessionAliasesLocked(nil)
		m.mu.Unlock()
		return nil
	})
	if err != nil || len(m.lanes.sessions) != 0 {
		t.Fatalf("fast send returned %v with %d lanes still occupied", err, len(m.lanes.sessions))
	}
}

func TestModeChangeHistoryMatchesDispatchedSession(t *testing.T) {
	h := startLaneTestHarness(t)
	st := &modeChangesStore{memStore: newMemStore()}
	h.d.opts.Store = st
	row := proto.Session{SessionID: "second", PermissionMode: "plan"}
	row.SetRoutes([]proto.SessionRoute{{Kind: proto.SessionRouteAppServer, ID: "a", Live: true}, {Kind: proto.SessionRouteAppServer, ID: "b", Live: true}})
	h.m.setSessions([]proto.Session{row})
	var changed struct {
		SessionID string `json:"session_id"`
		Mode      string `json:"permission_mode"`
		Effort    string `json:"effort"`
	}
	h.on("session.modes", func(_ context.Context, p json.RawMessage) (any, error) { return nil, json.Unmarshal(p, &changed) })
	_, err := h.d.Call(t.Context(), devicewire.NodeCall{MachineID: "box", Method: "session.modes", Actor: &devicewire.Actor{Kind: "hub"},
		Params: json.RawMessage(`{"session_id":"first","SESSION_ID":"second","SESSION_ID":null,"permission_mode":"plan","PERMISSION_MODE":"acceptEdits","PERMISSION_MODE":null,"effort":"high"}`)})
	rows := st.recorded()
	if err != nil || changed.SessionID != "second" || changed.Mode != "acceptEdits" || changed.Effort != "high" || len(rows) != 1 || rows[0].SessionID != changed.SessionID || rows[0].From != "plan" || rows[0].To != changed.Mode {
		t.Fatalf("node changed %+v, recorded %+v, err %v", changed, rows, err)
	}
}

func TestSessionLaneRequestsShareTheNodeTarget(t *testing.T) {
	for _, tc := range []struct{ active, first, waiting, second string }{
		{"session.close", `{"session_id":"s"}`, "session.rename", `{"expected_turn_id":42,"session_id":"s","title":"name"}`},
		{"session.send", "{\"session_id\":\"s\xff\",\"text\":\"first\"}", "session.send", "{\"session_id\":\"s\xff\",\"client_msg_id\":\"next\"}"},
	} {
		var m Machine
		_, _, err := m.callWithSessionLane(t.Context(), tc.active, json.RawMessage(tc.first), func(json.RawMessage) error {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, _, err := m.callWithSessionLane(ctx, tc.waiting, json.RawMessage(tc.second), func(json.RawMessage) error {
				t.Errorf("%s bypassed active %s", tc.waiting, tc.active)
				return nil
			})
			if !errors.Is(err, errLaneNotDispatched) || !errors.Is(err, context.Canceled) {
				t.Errorf("waiting %s returned %v", tc.waiting, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestSessionLaneReleaseOnPanicAndRefusalOwnership(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, promote := range []bool{false, true} {
		var m Machine
		const raw = `{"session_id":"s","text":"hi"}`
		func() {
			defer func() {
				if recover() == nil {
					t.Error("invocation did not panic")
				}
			}()
			m.callWithSessionLane(t.Context(), "session.send", json.RawMessage(raw), func(p json.RawMessage) error {
				if promote {
					_, _, err := m.callWithSessionLane(ctx, "session.close", p, func(json.RawMessage) error { return nil })
					if !errors.Is(err, errLaneNotDispatched) {
						t.Errorf("close failed to queue: %v", err)
					}
					p[len(`{"session_id":"`)] = 'x'
				}
				panic("send")
			})
		}()
		if _, _, err := m.callWithSessionLane(ctx, "session.send", json.RawMessage(raw), func(json.RawMessage) error { return nil }); err != nil {
			t.Fatalf("promoted=%t: later send found an occupied slot: %v", promote, err)
		}
	}
	first := laneRefused("stale", "stale").(*rpc.Error)
	first.Data[0] = '['
	if got := laneRefused("duplicate", "duplicate").(*rpc.Error).Data; string(got) != `{"delivered":"none"}` {
		t.Fatalf("independent refusal data changed: %s", got)
	}
}

func TestSessionLaneLifecycleArrivalOrder(t *testing.T) {
	for _, messageFirst := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var l sessionLanes
			life := laneTarget{lane: sessionLaneLifecycle, sessionID: "s"}
			msg := laneTarget{lane: sessionLaneMessage, sessionID: "s"}
			if err := l.acquire(t.Context(), life); err != nil {
				t.Fatal(err)
			}
			grants := make(chan laneTarget, maxLifecycleBurst+2)
			queue := func(target laneTarget) {
				go func() {
					if err := l.acquire(t.Context(), target); err != nil {
						t.Error(err)
						return
					}
					grants <- target
				}()
				synctest.Wait()
			}
			if messageFirst {
				queue(msg)
			}
			for range maxLifecycleBurst + 1 {
				queue(life)
			}
			if !messageFirst {
				queue(msg)
			}
			l.release(life, false)
			for i := range maxLifecycleBurst + 2 {
				got := <-grants
				if got == msg && (messageFirst && i > maxLifecycleBurst || !messageFirst && i != maxLifecycleBurst+1) {
					t.Errorf("messageFirst=%t: message granted after %d lifecycle operations", messageFirst, i)
				}
				l.release(got, false)
			}
		})
	}
}

func TestSessionLanesHeldExternalTurnTimeoutIsNotSent(t *testing.T) {
	h := startLaneTestHarness(t)
	var nodeCalls atomic.Int32
	h.on("session.send", func(context.Context, json.RawMessage) (any, error) {
		nodeCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})
	row := proto.Session{SessionID: "s-held", Host: "herdr", Status: proto.StatusWorking}
	row.SetExternalTurn(true)
	pushSessions(t, h.m, row)

	call := devicewire.NodeCall{MachineID: "box", Method: "session.send", Params: json.RawMessage(`{"session_id":"s-held","text":"wait for ext","client_msg_id":"op-held-1"}`)}
	raw, _ := json.Marshal(call)
	try := &heldTry{}
	tctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := h.d.callNode(context.WithValue(tctx, heldDeliveryKey{}, try), call)
	if err == nil || try.called || !errors.Is(err, errLaneNotDispatched) || !heldNotWritten(err) {
		t.Fatalf("err=%v called=%v", err, try.called)
	}
	if outcome, _ := heldOutcomeOf(err); outcome != heldNotSent {
		t.Fatalf("heldOutcomeOf = %v, want heldNotSent", outcome)
	}
	if heldSettles(context.WithValue(context.Background(), heldDeliveryKey{}, try), err) || nodeCalls.Load() != 0 {
		t.Fatalf("heldSettles=true or nodeCalls=%d", nodeCalls.Load())
	}

	prevTimeout := heldSendTimeout
	heldSendTimeout = 20 * time.Millisecond
	t.Cleanup(func() { heldSendTimeout = prevTimeout })
	if outcome, reason := h.d.heldDeliver(context.Background(), raw, "en", false); outcome != heldNotSent {
		t.Fatalf("heldDeliver = %v (%q), want heldNotSent", outcome, reason)
	}
	heldSendTimeout = 5 * time.Second
	pushSessions(t, h.m, proto.Session{SessionID: "s-held", Host: "herdr", Status: proto.StatusDone})
	if outcome, reason := h.d.heldDeliver(context.Background(), raw, "en", false); outcome != heldDelivered || nodeCalls.Load() != 1 {
		t.Fatalf("heldDeliver = %v (%q) calls=%d", outcome, reason, nodeCalls.Load())
	}
}

func TestSessionLanesResumedStartAndA2AWakeFencedAndExclusive(t *testing.T) {
	h := startLaneTestHarness(t)
	row := proto.Session{SessionID: "s-res", Status: proto.StatusDone}
	row.SetRoutes([]proto.SessionRoute{
		{Kind: proto.SessionRouteAppServer, ID: "inst-a", Live: true, Loaded: true},
		{Kind: proto.SessionRouteAppServer, ID: "inst-b", Live: true, Loaded: true},
	})
	pushSessions(t, h.m, row)

	msgStarted, releaseMsg := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var events []string
	var startRoute, wakeRoute proto.SessionRouteRef
	var startEpoch, wakeEpoch proto.SessionRouteEpoch
	type fenced struct {
		Route      proto.SessionRouteRef   `json:"route"`
		RouteEpoch proto.SessionRouteEpoch `json:"route_epoch"`
	}
	h.on("session.send", func(context.Context, json.RawMessage) (any, error) {
		mu.Lock()
		events = append(events, "msg:start")
		mu.Unlock()
		close(msgStarted)
		<-releaseMsg
		mu.Lock()
		events = append(events, "msg:end")
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	h.on("session.start", func(_ context.Context, params json.RawMessage) (any, error) {
		var p fenced
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		events, startRoute, startEpoch = append(events, "start"), p.Route, p.RouteEpoch
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	h.on("session.a2a.wake", func(_ context.Context, params json.RawMessage) (any, error) {
		var p fenced
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		events, wakeRoute, wakeEpoch = append(events, "wake"), p.Route, p.RouteEpoch
		mu.Unlock()
		return map[string]any{"ok": true}, nil
	})

	msgDone := h.callAsync(context.Background(), "session.send", `{"session_id":"s-res","text":"in-flight"}`)
	<-msgStarted
	startDone := h.callAsync(context.Background(), "session.start", `{"resume_session_id":"s-res","prompt":"resume"}`)
	wakeDone := h.callAsync(context.Background(), "session.a2a.wake", `{"session_id":"s-res","text":"wake"}`)
	h.waitQueue(t, "s-res", sessionLaneLifecycle, 2)
	close(releaseMsg)
	for _, ch := range []<-chan error{msgDone, startDone, wakeDone} {
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Index(events, "start") < slices.Index(events, "msg:end") || slices.Index(events, "wake") < slices.Index(events, "msg:end") ||
		!startRoute.Valid() || startEpoch == "" || !wakeRoute.Valid() || wakeEpoch == "" {
		t.Fatalf("events=%v start=(%+v,%q) wake=(%+v,%q)", events, startRoute, startEpoch, wakeRoute, wakeEpoch)
	}
}

func TestSessionLanesSettledReclaimAndEndToEndWakeup(t *testing.T) {
	h := startLaneTestHarness(t)
	pushSessions(t, h.m, proto.Session{SessionID: "s-gone", Status: proto.StatusBlocked, PendingInteractions: 1})
	if err := h.call(context.Background(), "codex.answer", `{"session_id":"s-gone","id":"ix-1"}`); err != nil {
		t.Fatal(err)
	}
	h.m.lanes.mu.Lock()
	_, presentWhileListed := h.m.lanes.sessions["s-gone"]
	h.m.lanes.mu.Unlock()
	if !presentWhileListed {
		t.Fatal("expected settled interaction entry while listed")
	}
	pushSessions(t, h.m)
	h.m.lanes.mu.Lock()
	_, presentAfterGone := h.m.lanes.sessions["s-gone"]
	h.m.lanes.mu.Unlock()
	if presentAfterGone {
		t.Fatal("settled interaction leaked after session disappeared")
	}

	sentCh := make(chan string, 2)
	h.on("session.send", func(_ context.Context, params json.RawMessage) (any, error) {
		var p struct{ Text string }
		_ = json.Unmarshal(params, &p)
		sentCh <- p.Text
		return map[string]any{"ok": true}, nil
	})
	extRow := proto.Session{SessionID: "s-e2e", Host: "herdr", Status: proto.StatusWorking}
	extRow.SetExternalTurn(true)
	if err := h.nodePeer.Notify("sessions.changed", map[string]any{"sessions": []proto.Session{extRow}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "s-e2e externalWorking observed", func() bool {
		h.m.lanes.mu.Lock()
		defer h.m.lanes.mu.Unlock()
		return h.m.lanes.sessions["s-e2e"] != nil && h.m.lanes.sessions["s-e2e"].externalWorking
	})
	sendDone := h.callAsync(context.Background(), "session.send", `{"session_id":"s-e2e","text":"e2e-wakeup"}`)
	h.waitQueue(t, "s-e2e", sessionLaneMessage, 1)
	select {
	case got := <-sentCh:
		t.Fatalf("unexpected send %q before external_turn cleared", got)
	default:
	}
	if err := h.nodePeer.Notify("sessions.changed", map[string]any{"sessions": []proto.Session{{SessionID: "s-e2e", Host: "herdr", Status: proto.StatusDone}}}); err != nil {
		t.Fatal(err)
	}
	if err := <-sendDone; err != nil || <-sentCh != "e2e-wakeup" {
		t.Fatalf("e2e send err=%v", err)
	}
}

func TestSessionLanesCanceledControlWaiterPreservesInflightInteraction(t *testing.T) {
	h := startLaneTestHarness(t)
	ans1Started, releaseAns1 := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseAns1) }) }
	defer release()
	var ansCalls, lifeCalls atomic.Int32
	h.on("codex.answer", func(context.Context, json.RawMessage) (any, error) {
		if ansCalls.Add(1) == 1 {
			close(ans1Started)
			<-releaseAns1
		}
		return map[string]any{"ok": true}, nil
	})
	h.on("session.close", func(context.Context, json.RawMessage) (any, error) {
		lifeCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})

	ans1Done := h.callAsync(context.Background(), "codex.answer", `{"session_id":"s-ix-race","id":"ix-race"}`)
	<-ans1Started

	target := parseLaneTarget("codex.answer", json.RawMessage(`{"session_id":"s-ix-race","id":"ix-race"}`))
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	ready := make(chan struct{})
	close(ready)
	w := &laneWaiter{lane: sessionLaneControl, ready: ready}

	hitCancelPath := false
	for range 64 {
		h.m.lanes.mu.Lock()
		h.m.lanes.sessions["s-ix-race"].active[sessionLaneControl]++
		h.m.lanes.mu.Unlock()
		if err := h.m.lanes.waitGrant(canceledCtx, target, w); err != nil {
			hitCancelPath = true
			break
		}
		h.m.lanes.mu.Lock()
		h.m.lanes.sessions["s-ix-race"].active[sessionLaneControl]--
		h.m.lanes.mu.Unlock()
	}
	if !hitCancelPath {
		t.Fatal("failed to exercise waitGrant ctx.Done() path")
	}

	assertRPCErrorCode(t, h.call(context.Background(), "codex.answer", `{"session_id":"s-ix-race","id":"ix-race"}`), proto.CodeStaleInteraction)
	if ansCalls.Load() != 1 {
		t.Fatalf("codex.answer calls = %d, want 1", ansCalls.Load())
	}
	release()
	if err := <-ans1Done; err != nil {
		t.Fatal(err)
	}
	lifeCtx, lifeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer lifeCancel()
	if err := h.call(lifeCtx, "session.close", `{"session_id":"s-ix-race"}`); err != nil || lifeCalls.Load() != 1 {
		t.Fatalf("lifecycle after canceled control waiter: err=%v calls=%d", err, lifeCalls.Load())
	}
}

func BenchmarkSingleRouteSend(b *testing.B) {
	d := New(Options{Hub: &fakeHost{}})
	m := newMachine(d, MachineConfig{ID: "box", Name: "Box", Kind: "local"})
	m.mu.Lock()
	m.info = proto.NodeInfo{Hostname: "box", Version: "dev", Protocol: nodeproto.Version,
		Capabilities: append(slices.Clone(nodeproto.Required), nodeproto.SessionRoutes, nodeproto.SessionRouteLeases, nodeproto.SessionRouteFencing)}
	m.mu.Unlock()
	params := json.RawMessage(`{"session_id":"single-1","text":"hello world"}`)
	ctx := context.Background()
	noop := func(json.RawMessage) error { return nil }
	b.Run("direct_noop", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = noop(params)
		}
	})
	b.Run("laned_and_fenced_single_route", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := m.callWithSessionLane(ctx, "session.send", params, noop); err != nil {
				b.Fatal(err)
			}
		}
	})
	for _, tc := range []struct{ name, params string }{
		{"cli", `{"client_msg_id":"op-1","session_id":"single-1","text":"hello world"}`},
		{"localized", `{"client_msg_id":"op-1","prompt_language":"en","session_id":"single-1","text":"hello world"}`},
		{"owner", `{"client_msg_id":"op-1","owner_input":true,"prompt_language":"en","session_id":"single-1","text":"hello world"}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			params := json.RawMessage(tc.params)
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := m.callWithSessionLane(ctx, "session.send", params, noop); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
