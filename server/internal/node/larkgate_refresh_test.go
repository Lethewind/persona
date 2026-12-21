//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func gateRefreshConfig(path, action string) proto.AssistantLark {
	gate := proxiedGate("http://api.example.test")
	gate.Rules = []proto.LarkRule{{Method: "POST", Path: path, Action: action}, {Method: "*", Path: "**", Action: "confirm"}}
	return proto.AssistantLark{Gates: []proto.CommandGate{gate}}
}

func setScriptLark(h *scriptHub, cfg proto.AssistantLark, hook func(context.Context, proto.AssistantLark) (proto.AssistantLark, error)) {
	h.mu.Lock()
	h.lark, h.larkHook = cfg, hook
	h.mu.Unlock()
}

func scriptLarkCalls(h *scriptHub) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.larkCalls
}

func TestAssistantLarkInvalidateDropsOldAllowAndRefreshes(t *testing.T) {
	h := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true)}, nil
	}, notifyOK)
	setScriptLark(h, gateRefreshConfig("/old", "allow"), nil)
	if got := h.n.assistantLark(context.Background()); got.Gates[0].Rules[0].Path != "/old" {
		t.Fatalf("initial config = %+v", got)
	}
	setScriptLark(h, gateRefreshConfig("/new", "deny"), nil)
	if err := h.peer.Call(context.Background(), "assistant.lark.invalidate", struct{}{}, nil); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	at := h.n.policy.Snapshot().FetchedAt()
	cached := h.n.policyConfig()
	if !at.IsZero() {
		t.Fatalf("invalidated cache time = %v, want zero", at)
	}
	if len(cached.Gates) != 1 || cached.Gates[0].Rules[0].Action != "deny" {
		t.Fatalf("invalidated cache retained an old allow: %+v", cached)
	}
	got := h.n.assistantLark(context.Background())
	if got.Gates[0].Rules[0].Path != "/new" || got.Gates[0].Rules[0].Action != "deny" {
		t.Fatalf("refreshed config = %+v, want new deny", got)
	}
	if got := scriptLarkCalls(h); got != 2 {
		t.Fatalf("assistant.lark calls = %d, want initial + refresh", got)
	}
}

func TestAssistantLarkInvalidatedRefreshFailureFailsClosed(t *testing.T) {
	h := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(false)}, nil
	}, notifyOK)
	setScriptLark(h, gateRefreshConfig("/old", "allow"), nil)
	_ = h.n.assistantLark(context.Background())
	setScriptLark(h, gateRefreshConfig("/new", "allow"), func(context.Context, proto.AssistantLark) (proto.AssistantLark, error) {
		return proto.AssistantLark{}, errors.New("refresh unavailable")
	})
	if err := h.peer.Call(context.Background(), "assistant.lark.invalidate", struct{}{}, nil); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	decision, _, err := h.n.larkCheck(context.Background(), "", "", `ex POST /old '{}'`, proto.Interaction{ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil || decision != "deny" {
		t.Fatalf("gate after failed explicit refresh = %q, %v; want deny", decision, err)
	}
	if got := h.n.assistantLark(context.Background()); got.Gates[0].Rules[0].Action != "deny" {
		t.Fatalf("failed explicit refresh retained an allow: %+v", got)
	}
}

func TestAssistantLarkOrdinaryTTLFailureKeepsLastGood(t *testing.T) {
	h := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true)}, nil
	}, notifyOK)
	setScriptLark(h, gateRefreshConfig("/old", "allow"), nil)
	_ = h.n.assistantLark(context.Background())
	h.n.setPolicy(h.n.policyConfig(), time.Now().Add(-2*time.Minute))
	setScriptLark(h, proto.AssistantLark{}, func(context.Context, proto.AssistantLark) (proto.AssistantLark, error) {
		return proto.AssistantLark{}, errors.New("ordinary refresh unavailable")
	})
	got := h.n.assistantLark(context.Background())
	if got.Gates[0].Rules[0].Path != "/old" || got.Gates[0].Rules[0].Action != "allow" {
		t.Fatalf("ordinary TTL outage did not retain the last good config: %+v", got)
	}
}

func TestAssistantLarkInvalidationDiscardsInFlightResponse(t *testing.T) {
	h := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true)}, nil
	}, notifyOK)
	setScriptLark(h, gateRefreshConfig("/old", "allow"), nil)
	_ = h.n.assistantLark(context.Background())
	h.n.setPolicy(h.n.policyConfig(), time.Now().Add(-2*time.Minute))
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	setScriptLark(h, gateRefreshConfig("/old", "allow"), func(ctx context.Context, cfg proto.AssistantLark) (proto.AssistantLark, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
			return cfg, nil
		case <-ctx.Done():
			return proto.AssistantLark{}, ctx.Err()
		}
	})
	type answer struct {
		cfg proto.AssistantLark
	}
	answered := make(chan answer, 1)
	go func() { answered <- answer{cfg: h.n.assistantLark(context.Background())} }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the first assistant.lark call did not start")
	}
	if err := h.peer.Call(context.Background(), "assistant.lark.invalidate", struct{}{}, nil); err != nil {
		close(release)
		t.Fatalf("invalidate during pull: %v", err)
	}
	setScriptLark(h, gateRefreshConfig("/new", "deny"), nil)
	close(release)
	select {
	case got := <-answered:
		if got.cfg.Gates[0].Rules[0].Path != "/new" || got.cfg.Gates[0].Rules[0].Action != "deny" {
			t.Fatalf("stale in-flight response won: %+v", got.cfg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the invalidated pull did not finish")
	}
	if got := scriptLarkCalls(h); got != 3 {
		t.Fatalf("assistant.lark calls = %d, want initial + stale + one controlled retry", got)
	}
}

func TestAssistantLarkResponseAcrossResumeCannotRestoreOldAllow(t *testing.T) {
	stale, fresh := gateRefreshConfig("/old", "allow"), gateRefreshConfig("/new", "deny")
	nodeConn, hubConn := net.Pipe()
	nodePeer, hubPeer := rpc.New("n", nodeConn), rpc.New("h", hubConn)
	for _, peer := range []*rpc.Peer{nodePeer, hubPeer} {
		peer.EnableLanes([]string{"ping"}, []string{"bulk", "bulk.event"})
		peer.EnableResume(5 * time.Second)
	}
	nodeLost, hubLost := make(chan error, 4), make(chan error, 4)
	nodePeer.OnLost = func(err error) { nodeLost <- err }
	hubPeer.OnLost = func(err error) { hubLost <- err }
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	hubPeer.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "assistant.lark" {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
				return stale, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return fresh, nil
	}
	serveCtx, cancelServe := context.WithCancel(context.Background())
	go func() { _ = nodePeer.Serve(serveCtx, nodeConn) }()
	go func() { _ = hubPeer.Serve(serveCtx, hubConn) }()
	t.Cleanup(func() {
		cancelServe()
		nodePeer.Close(rpc.ErrClosed)
		hubPeer.Close(rpc.ErrClosed)
		_ = nodeConn.Close()
		_ = hubConn.Close()
	})
	upgradeCtx, cancelUpgrade := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelUpgrade()
	if err := hubPeer.UpgradeLanes(upgradeCtx); err != nil {
		t.Fatalf("upgrade lanes: %v", err)
	}
	waitFor(t, "both gate peers framed", func() bool { return nodePeer.Framed() && hubPeer.Framed() })

	n := &Node{peer: nodePeer, logger: log.New(io.Discard, "", 0)}
	n.setPolicy(stale, time.Now().Add(-2*time.Minute))
	answered := make(chan proto.AssistantLark, 1)
	go func() { answered <- n.assistantLark(context.Background()) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the first assistant.lark call did not start")
	}
	_ = nodeConn.Close()
	_ = hubConn.Close()
	for _, lost := range []chan error{nodeLost, hubLost} {
		select {
		case <-lost:
		case <-time.After(5 * time.Second):
			t.Fatal("a gate peer did not observe transport loss")
		}
	}
	nodeConn, hubConn = net.Pipe()
	accepted := make(chan error, 1)
	go func() {
		line, rest, err := rpc.ReadFirstLine(hubConn, 64<<10)
		if err != nil {
			accepted <- err
			return
		}
		req, ok := rpc.ParseResume(line)
		if !ok {
			accepted <- fmt.Errorf("not an rpc.resume: %q", line)
			return
		}
		accepted <- nodePeer.AcceptResume(req, rest, hubConn)
	}()
	resumeCtx, cancelResume := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelResume()
	if err := hubPeer.Resume(resumeCtx, nodeConn, nodeConn); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if err := <-accepted; err != nil {
		t.Fatalf("accept resume: %v", err)
	}
	close(release)
	select {
	case got := <-answered:
		if len(got.Gates) != 1 || got.Gates[0].Rules[0].Path != "/new" || got.Gates[0].Rules[0].Action != "deny" {
			t.Fatalf("a pre-resume response restored the old allow: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the resumed assistant.lark pull did not finish")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("assistant.lark calls = %d, want stale response + one controlled retry", got)
	}
}

func TestAssistantLarkReconnectFailsClosedUntilRefresh(t *testing.T) {
	first := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true)}, nil
	}, notifyOK)
	keeper := newAssistantKeeper()
	first.n.keeperState = keeper
	setScriptLark(first, gateRefreshConfig("/old", "allow"), nil)
	_ = first.n.assistantLark(context.Background())
	first.n.handOverAssistants()

	next := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true)}, nil
	}, notifyOK)
	next.n.keeperState = keeper
	keeper.adopt(next.n)
	setScriptLark(next, gateRefreshConfig("/new", "allow"), func(context.Context, proto.AssistantLark) (proto.AssistantLark, error) {
		return proto.AssistantLark{}, errors.New("reconnect refresh unavailable")
	})
	decision, _, err := next.n.larkCheck(context.Background(), "", "", `ex POST /old '{}'`, proto.Interaction{ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil || decision != "deny" {
		t.Fatalf("gate after reconnect refresh failure = %q, %v; want deny", decision, err)
	}
	setScriptLark(next, gateRefreshConfig("/new", "allow"), nil)
	cfg := next.n.assistantLark(context.Background())
	if next.n.assistantLarkInvalid() || cfg.Gates[0].Rules[0].Path != "/new" || cfg.Gates[0].Rules[0].Action != "allow" {
		t.Fatalf("successful reconnect refresh did not recover: invalid = %t, config = %+v", next.n.assistantLarkInvalid(), cfg)
	}
}

func TestAssistantLarkTransportChangesDiscardOldAllow(t *testing.T) {
	n := &Node{}
	n.setPolicy(gateRefreshConfig("/old", "allow"), time.Time{})
	n.observeAssistantLarkTransportState(0, true)
	n.observeAssistantLarkTransportState(0, true)
	if n.assistantLarkInvalid() {
		t.Fatal("the first stable transport observation invalidated a cache")
	}
	n.observeAssistantLarkTransportState(0, false)
	if !n.assistantLarkInvalid() || n.policyConfig().Gates[0].Rules[0].Action != "deny" {
		t.Fatalf("transport loss retained an allow: %+v", n.policyConfig())
	}
	for _, state := range []struct {
		epoch uint64
		live  bool
	}{{epoch: 1, live: true}, {epoch: 2, live: true}} {
		n.mu.Lock()
		n.setPolicy(gateRefreshConfig("/old", "allow"), n.policy.Snapshot().FetchedAt())

		n.mu.Unlock()
		n.observeAssistantLarkTransportState(state.epoch, state.live)
		if !n.assistantLarkInvalid() || n.policyConfig().Gates[0].Rules[0].Action != "deny" {
			t.Fatalf("transport change to %+v retained an allow: %+v", state, n.policyConfig())
		}
	}
}

func TestGateProxyInvalidatedFailureRefusesAndSuccessfulRefreshRecovers(t *testing.T) {
	called := make(chan struct{}, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer api.Close()
	h := newScriptHub(t, func(context.Context, proto.Interaction) (any, error) {
		return proto.Resolution{Allow: boolp(true)}, nil
	}, notifyOK)
	cfg := gateRefreshConfig("/old", "allow")
	cfg.Gates[0].Env[cfg.Gates[0].BaseEnv] = api.URL
	setScriptLark(h, cfg, nil)
	_ = h.n.assistantLark(context.Background())
	proxy := h.n.gates()
	t.Cleanup(func() { proxy.close() })
	base, release, err := proxy.open("ex", "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	setScriptLark(h, cfg, func(context.Context, proto.AssistantLark) (proto.AssistantLark, error) {
		return proto.AssistantLark{}, errors.New("proxy refresh unavailable")
	})
	if err := h.peer.Call(context.Background(), "assistant.lark.invalidate", struct{}{}, nil); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	request := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, base+"/old", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		proxy.ServeHTTP(response, req)
		return response
	}
	if response := request(); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("proxy response after failed explicit refresh = %d %s, want 503", response.Code, response.Body.String())
	}
	select {
	case <-called:
		t.Fatal("the invalidated proxy forwarded a request")
	default:
	}
	setScriptLark(h, cfg, nil)
	if response := request(); response.Code != http.StatusOK {
		t.Fatalf("proxy response after successful refresh = %d %s, want 200", response.Code, response.Body.String())
	}
	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("the recovered proxy did not forward the allowed request")
	}
}

func TestAssistantRulesKeepPermissionAndMixedCommandBoundaries(t *testing.T) {
	needsLarkGate(t)
	for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
		for _, action := range []string{"allow", "confirm", "deny"} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				n := codexTestNode(t)
				fh := withFakeHub(t, n)
				const sid = "22222222-2222-4222-8222-222222222222"
				n.setPolicy(olCfg(proto.LarkRule{Method: "POST", Path: "/conversations/allowed/messages", Action: action}), time.Now().Add(time.Hour))
				n.processes.Register(sid, "", &assistantProc{id: sid, agent: "claude", exited: make(chan struct{})})
				n.persistModes(sid, mode, "")
				fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: boolp(false)} }
				decision, _, err := n.larkCheck(context.Background(), sid, t.TempDir(), `ex POST /conversations/allowed/messages '{"text":"hi"}'`,
					proto.Interaction{SessionID: sid, ExpiresAt: time.Now().Add(time.Minute)})
				want := "deny"
				cards := 0
				if action == "allow" {
					want = "allow" // a precise allow rule authorizes the single send even in Full access
				} else if action == "confirm" {
					// A confirm rule is an explicit ask; Full access must not downgrade an owner send to silent
					// approval (#28424), so the fake hub's decline yields deny with one card in both modes.
					cards = 1
				}
				if err != nil || decision != want || len(fh.interactions()) != cards {
					t.Fatalf("decision = %q, cards = %d, err = %v; want %q/%d", decision, len(fh.interactions()), err, want, cards)
				}
			})
		}
	}
	for _, boundary := range []string{"space", "remote", "mixed"} {
		t.Run("allow/"+boundary, func(t *testing.T) {
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			const sid = "33333333-3333-4333-8333-333333333333"
			n.setPolicy(olCfg(proto.LarkRule{Method: "POST", Path: "/conversations/allowed/messages", Action: "allow"}), time.Now().Add(time.Hour))
			n.processes.Register(sid, "", &assistantProc{id: sid, agent: "claude", exited: make(chan struct{})})
			n.persistModes(sid, proto.ModeBypass, "")
			if boundary == "space" {
				n.gates().markSpace(sid)
			} else if boundary == "remote" {
				n.gates().markRemote(sid)
			}
			fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: boolp(false)} }
			command := `ex POST /conversations/allowed/messages '{"text":"hi"}'`
			if boundary == "mixed" {
				command = `pwd; ` + command
			}
			decision, reason, err := n.larkCheck(context.Background(), sid, t.TempDir(), command,
				proto.Interaction{SessionID: sid, ExpiresAt: time.Now().Add(time.Minute)})
			if boundary == "mixed" {
				// A compound command carrying an owner send is confirmed as a whole even when the send has a
				// precise allow rule: the Full-access sweep never hides a send inside a mixed command (#28424).
				if err != nil || decision != "deny" || len(fh.interactions()) != 1 {
					t.Fatalf("mixed decision = %q (%s), cards = %d, err = %v; want one confirmation then decline", decision, reason, len(fh.interactions()), err)
				}
				if !strings.Contains(reason, "没有同意") {
					t.Fatalf("mixed-command refusal = %q, want the whole-command confirmation path", reason)
				}
				return
			}
			if err != nil || decision != "deny" || len(fh.interactions()) != 1 {
				t.Fatalf("boundary decision = %q (%s), cards = %d, err = %v; want one refused confirmation", decision, reason, len(fh.interactions()), err)
			}
			if boundary == "mixed" && !strings.Contains(reason, "没有同意") {
				t.Fatalf("mixed-command refusal = %q, want the whole-command confirmation path", reason)
			}
		})
	}
}
