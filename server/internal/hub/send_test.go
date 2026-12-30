package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type sentStore struct {
	*memStore
	clientoptest.SentMessages
}

func newSentStore() *sentStore { return &sentStore{memStore: newMemStore()} }

// pipeNode connects machine id to an in-process node answering session.send with send; it returns the hub's side of
// the connection, which the test may close like a dropped ssh link.
func pipeNode(t *testing.T, h *Hub, id string, send func(ctx context.Context) error) *rpc.Peer {
	t.Helper()
	return pipeNodeRPC(t, h, id, clientoptest.ReplyToSend(send))
}

func pipeNodeRPC(t *testing.T, h *Hub, id string, reply func(context.Context, string, json.RawMessage) (any, error)) *rpc.Peer {
	t.Helper()
	h.fleet.mu.Lock()
	m := h.byID[id]
	if m == nil {
		m = newMachine(h, MachineConfig{ID: id, Name: id})
		h.byID[id] = m
		h.machines = append(h.machines, m)
	}
	h.fleet.mu.Unlock()
	hubPeer := pipedNodePeer(t, reply)
	m.mu.Lock()
	m.peer, m.online = hubPeer, true
	m.mu.Unlock()
	return hubPeer
}

const sendPath = "/api/v1/sessions/box/s1/messages"

// An exact approval reply ends at the manager: it has no node or model delivery receipt.
func TestOwnerApprovalReplyDoesNotReachNode(t *testing.T) {
	var typed atomic.Int32
	h, m, manager := undeliveredHub(t, func(context.Context) error {
		typed.Add(1)
		return nil
	})
	manager.approvalTarget = "ix_owner_batch_exact"
	w := sendAs(h, m, `{"text":"发","client_msg_id":"approval-1","approval_reply_to":"ix_owner_batch_exact"}`)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || out["ok"] != true || out["approval_reply"] != true || out["interaction_id"] != manager.approvalTarget || out["delivered"] != nil {
		t.Fatalf("approval response: %d %+v", w.Code, out)
	}
	if typed.Load() != 0 {
		t.Fatalf("exact approval reached the node %d time(s)", typed.Load())
	}
	if kept := manager.keeps(); len(kept) != 0 {
		t.Fatalf("exact approval was kept as an undelivered model message: %+v", kept)
	}
}

// A retry with the same client_msg_id — the app resends what got no answer — is not typed again, also when it comes
// while the first is still being typed.
func TestSendRetryIsNotTypedTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		h.store = newSentStore()
		var typed atomic.Int32
		typing := make(chan struct{})
		release := make(chan struct{})
		pipeNode(t, h, "box", func(context.Context) error {
			if typed.Add(1) == 1 {
				close(typing)
				<-release
			}
			return nil
		})
		mux := h.routes()
		body := `{"text":"你好","client_msg_id":"m1"}`
		var wg sync.WaitGroup
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if code, out := call(t, mux, "POST", sendPath, h.cfg.Token, body); code != 200 {
					t.Errorf("%d %v", code, out)
				}
			}()
		}
		<-typing
		synctest.Wait()
		close(release)
		wg.Wait()
		if code, _ := call(t, mux, "POST", sendPath, h.cfg.Token, body); code != 200 || typed.Load() != 1 {
			t.Fatalf("typed %d times (last %d)", typed.Load(), code)
		}
		call(t, mux, "POST", sendPath, h.cfg.Token, `{"text":"你好","client_msg_id":"m2"}`)
		if typed.Load() != 2 {
			t.Fatal("a new id is a new message")
		}
	})
}

// The connection to the node broke while the message was being typed (2026-10-31: a reconnect during a send — the
// message arrived, the app was told "rpc: connection closed" and offered a resend). The answer says it may have
// arrived; the app's retry is not typed by the new node, nor after a hub restart.
func TestSendCutOffIsUnknownAndNotRetyped(t *testing.T) {
	store := newSentStore()
	h := newTestHub(t)
	h.store = store
	var typed atomic.Int32
	started := make(chan struct{})
	hubSide := pipeNode(t, h, "box", func(context.Context) error {
		typed.Add(1)
		close(started)
		time.Sleep(time.Second)
		return nil
	})
	go func() {
		<-started
		hubSide.Close(io.ErrUnexpectedEOF)
	}()
	mux := h.routes()
	body := `{"text":"部署一下","client_msg_id":"m1"}`
	code, out := call(t, mux, "POST", sendPath, h.cfg.Token, body)
	if code != 502 || out["delivered"] != "unknown" {
		t.Fatalf("cut off: %d %v", code, out)
	}
	pipeNode(t, h, "box", func(context.Context) error { typed.Add(1); return nil }) // the node reconnected
	if code, out := call(t, mux, "POST", sendPath, h.cfg.Token, body); out["delivered"] != "unknown" || typed.Load() != 1 {
		t.Fatalf("retry after reconnect: %d %v, typed %d", code, out, typed.Load())
	}
	h2 := newTestHub(t) // the hub restarted
	h2.store = store
	pipeNode(t, h2, "box", func(context.Context) error { typed.Add(1); return nil })
	if code, out := call(t, h2.routes(), "POST", sendPath, h2.cfg.Token, body); out["delivered"] != "unknown" || typed.Load() != 1 {
		t.Fatalf("retry after hub restart: %d %v, typed %d", code, out, typed.Load())
	}
}

// Delivered before the hub restarted: the retry is acknowledged. Refused (nothing typed): the retry sends.
func TestSendRetryAfterRestartAndRefusal(t *testing.T) {
	store := newSentStore()
	h := newTestHub(t)
	h.store = store
	var typed atomic.Int32
	pipeNode(t, h, "box", func(context.Context) error { typed.Add(1); return nil })
	body := `{"text":"好","client_msg_id":"m1"}`
	call(t, h.routes(), "POST", sendPath, h.cfg.Token, body)
	h2 := newTestHub(t)
	h2.store = store
	pipeNode(t, h2, "box", func(context.Context) error { typed.Add(1); return nil })
	if code, _ := call(t, h2.routes(), "POST", sendPath, h2.cfg.Token, body); code != 200 || typed.Load() != 1 {
		t.Fatalf("delivered then retried after a restart: %d, typed %d", code, typed.Load())
	}

	refuse := true
	pipeNode(t, h2, "box", func(context.Context) error {
		if refuse {
			refuse = false
			return &rpc.Error{Code: "input_draft", Message: "draft", Data: json.RawMessage(`{"delivered":"none","draft":"x"}`)}
		}
		typed.Add(1)
		return nil
	})
	body = `{"text":"再来","client_msg_id":"m2"}`
	if code, out := call(t, h2.routes(), "POST", sendPath, h2.cfg.Token, body); code != 409 || out["code"] != "input_draft" {
		t.Fatalf("refusal: %d %v", code, out)
	}
	if code, _ := call(t, h2.routes(), "POST", sendPath, h2.cfg.Token, body); code != 200 || typed.Load() != 2 {
		t.Fatalf("retry of a refused send: %d, typed %d", code, typed.Load())
	}
}

func TestSendMessageDeliveryRefusalReturns409AndFailedClientOp(t *testing.T) {
	clientoptest.CheckDeliveryRefusal(t, func(t *testing.T, reply rpc.Handler) (http.Handler, string, clientoptest.OpReader) {
		store := &clientOpsStore{sharedStore: newSentStore(), ops: map[string]db.ClientOp{}}
		h := newTestHub(t)
		h.store = store
		pipeNodeRPC(t, h, "box", reply)
		h.machineByID("box").setSessions([]proto.Session{{SessionID: "s1", Agent: "claude", PaneID: "w1:p1", Status: proto.StatusIdle}})
		return h.routes(), h.cfg.Token, store
	})
}

type sendReceiptStore struct {
	*sentStore
	ops *clientOpsStore
}

func (s *sendReceiptStore) BeginClientOp(ctx context.Context, op db.ClientOp) (*db.ClientOp, bool, error) {
	return s.ops.BeginClientOp(ctx, op)
}
func (s *sendReceiptStore) ClientOp(ctx context.Context, id string) (*db.ClientOp, error) {
	return s.ops.ClientOp(ctx, id)
}
func (s *sendReceiptStore) FinishClientOp(ctx context.Context, id, state string, result json.RawMessage) error {
	return s.ops.FinishClientOp(ctx, id, state, result)
}
func (s *sendReceiptStore) SettleClientOps(ctx context.Context, kinds []string, manager, ref, state string) ([]db.SettledOp, error) {
	return s.ops.SettleClientOps(ctx, kinds, manager, ref, state)
}
func (s *sendReceiptStore) ForgetClientOp(_ context.Context, id string) error {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	delete(s.ops.ops, id)
	return nil
}

func TestSendMessageAssistantOfflineReleasesClientOpAndRetriesWithSameID(t *testing.T) {
	clientoptest.CheckOfflineRetry(t, func(t *testing.T, assistant bool) (http.Handler, string, clientoptest.OpReader, func() int32, clientoptest.ConnectManager) {
		store := &sendReceiptStore{sentStore: newSentStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
		h := newTestHub(t)
		h.store = store
		var typed atomic.Int32
		pipeNode(t, h, "box", func(context.Context) error {
			typed.Add(1)
			return nil
		})
		m := h.byID["box"]
		editSessions(m, func([]proto.Session) []proto.Session {
			return []proto.Session{{SessionID: "s1", Assistant: assistant, Status: proto.StatusIdle}}
		})

		return h.routes(), h.cfg.Token, store, typed.Load, func(reply func(string, json.RawMessage) (any, error)) {
			h.bus.idents = &memIdents{}
			bmux := http.NewServeMux()
			h.busRoutes(bmux)
			srv := httptest.NewServer(bmux)
			t.Cleanup(srv.Close)
			tok, err := h.createBusToken(context.Background(), assistantwire.AssistantID, "Test manager")
			if err != nil {
				t.Fatal(err)
			}
			connectGuardManagerWith(t, srv.URL, assistantwire.AssistantID, tok, reply)
		}
	})
}

func TestSendToAssistantReturnsDialogTerminal(t *testing.T) {
	clientoptest.CheckSendRefusals(t, sendWithRefusal, "dialog_open")
}

func TestSteerRefusalLeavesMessageUnsent(t *testing.T) {
	clientoptest.CheckSendRefusals(t, sendWithRefusal, "steer_interrupt_failed", "steer_timeout")
}

func sendWithRefusal(t *testing.T, body string, reject func() error) (*httptest.ResponseRecorder, int) {
	t.Helper()
	h, m, manager := undeliveredHub(t, func(context.Context) error { return reject() })
	w := sendAs(h, m, body)
	return w, len(manager.keeps())
}

func TestSessionSendSteer(t *testing.T) {
	clientoptest.CheckSessionSendSteer(t, func(t *testing.T, row proto.Session, sends chan<- json.RawMessage) (http.Handler, string) {
		h := newTestHub(t)
		h.store = newSentStore()
		pipeNodeRPC(t, h, "box", func(_ context.Context, method string, params json.RawMessage) (any, error) {
			if method == "session.send" {
				sends <- params
			}
			return map[string]bool{"ok": true}, nil
		})
		// Model a pending card that only the hub has seen so far.
		m := h.machineByID("box")
		m.mu.Lock()
		m.sessions = []proto.Session{row}
		m.mu.Unlock()
		return h.routes(), h.cfg.Token
	})
}

func TestSendOwnerChangesDuringPreparation(t *testing.T) {
	h := newTestHub(t)
	addCfgMachines(h, MachineConfig{ID: "box"})
	m := h.newManagedMachine(MachineConfig{ID: "box"})
	registerMachine(h, m)
	m.sessions = []proto.Session{{SessionID: "s1", Assistant: true}}
	h.store = newSentStore()
	clientoptest.CheckSendOwnerChange(t, h.store, func(a, b *rpc.Peer) (func(string) *httptest.ResponseRecorder, func()) {
		const other = "m-0a0a0a"
		h.bus.current = map[string]*busConn{devicesOwner: {peer: a}, other: {peer: b}}
		h.devices.upOpen = map[string]bool{devicesOwner: true, other: true}
		return func(body string) *httptest.ResponseRecorder { return sendAs(h, m, body) }, func() {
			_ = h.devices.owners.Transfer(context.Background(), nil, "box", other, "")
		}
	})
}

func sendToTarget(h *Hub) clientoptest.SendToTarget {
	return func(mid, sid, body string) *httptest.ResponseRecorder {
		m := h.machineByID(mid)
		if m == nil {
			m = newMachine(h, MachineConfig{ID: mid})
		}
		r := httptest.NewRequest(http.MethodPost, sendPath, strings.NewReader(body))
		r.SetPathValue("sid", sid)
		w := httptest.NewRecorder()
		h.sendMessage(w, r, m)
		return w
	}
}

func TestSendFlightRejectsDifferentTarget(t *testing.T) {
	clientoptest.CheckFlightTarget(t, func(t *testing.T, reply rpc.Handler) clientoptest.SendToTarget {
		h := newTestHub(t)
		m := newMachine(h, MachineConfig{ID: "box"})
		registerMachine(h, m)
		m.peer, _ = testRPCPair(t, nil, reply, nil)
		return sendToTarget(h)
	})
}

func TestSendReceiptTargetAfterRestart(t *testing.T) {
	h := newTestHub(t)
	h.store = newSentStore()
	clientoptest.CheckReceiptTarget(t, h.store, randomHex(16), sendToTarget(h))
}

func TestManagerSendOnceRejectsOtherTarget(t *testing.T) {
	h := newTestHub(t)
	h.store = newSentStore()
	_, err := h.store.ClaimSend(t.Context(), "claimed", "other", "s1")
	requireNoError(t, err)
	requireNoError(t, h.store.SettleSend(t.Context(), "claimed", sendDelivered))
	_, err = h.sendOnce(t.Context(), newMachine(h, MachineConfig{ID: "box"}), "session.send",
		map[string]any{"session_id": "s1", "client_msg_id": "claimed"}, "")
	if rpcCodeOf(err) != "client_msg_id_reused" {
		t.Fatalf("another target's receipt was accepted: %v", err)
	}
}

func TestPostgresSendReceiptTargetAfterRestart(t *testing.T) {
	h := newTestHub(t)
	h.store = testDB(t)
	clientoptest.CheckReceiptTarget(t, h.store, randomHex(16), sendToTarget(h))
}

func TestSendReplaySkipsManagerSideEffects(t *testing.T) {
	store := newSentStore()
	clientoptest.CheckRestartReplay(t, func(peer *rpc.Peer, send func(context.Context) error, body string) *httptest.ResponseRecorder {
		h := newTestHub(t)
		h.store = store
		pipeNode(t, h, "box", send)
		m := h.machineByID("box")
		m.sessions = []proto.Session{{SessionID: "s1", Assistant: true}}
		h.bus.current = map[string]*busConn{devicesOwner: {peer: peer}}
		return sendAs(h, m, body)
	})
}

func TestSendOnceReleasesNodeRestartingAndKeepsWrittenEvidence(t *testing.T) {
	clientoptest.CheckSendOnceNodeRestarting(t, func(t *testing.T, handler rpc.Handler) func(map[string]any) error {
		h := newTestHub(t)
		h.store = newSentStore()
		m := newMachine(h, MachineConfig{ID: "box"})
		registerMachine(h, m)
		m.peer, _ = testRPCPair(t, nil, handler, nil)
		return func(params map[string]any) error {
			_, err := h.sendOnce(t.Context(), m, "session.send", params, "")
			return err
		}
	})
}

func TestSendOnceRPCLimitsEnforceInboundRejectVsOversizedReply(t *testing.T) {
	clientoptest.CheckSendOnceRPCLimitsEnforce(t, func(t *testing.T, limits rpc.Limits, handler rpc.Handler) (*rpc.Peer, func(map[string]any) error) {
		h := newTestHub(t)
		h.store = newSentStore()
		m := newMachine(h, MachineConfig{ID: "box"})
		registerMachine(h, m)
		client, _ := clientoptest.LimitedRPCPair(t, limits, handler)
		m.peer = client
		return client, func(params map[string]any) error {
			_, err := h.sendOnce(t.Context(), m, "session.send", params, "")
			return err
		}
	})
}

type hubManagerDeletionFaultStore struct {
	assistant.Store
	clientoptest.DeletionFault
	clientoptest.LogicalFault
}

type hubManagerCountingDevices struct {
	*mirrorDevices
	calls    atomic.Int32
	failOnce atomic.Bool
	logical  *clientoptest.LogicalFault
	onCall   func()
}

func (d *hubManagerCountingDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if out, ok := clientoptest.HandleManagerNodeCall(method); ok {
		return out, nil
	}
	return d.mirrorDevices.CallNode(ctx, id, method, params)
}
func (d *hubManagerCountingDevices) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method == devicewire.MethodCall {
		return clientoptest.HandleManagerDeviceCall(params, &d.calls, &d.failOnce, d.logical, d.onCall)
	}
	return d.mirrorDevices.Request(ctx, method, params)
}

func TestSendOnceRealManagerDeletionReadErrorRecoversSameKey(t *testing.T) {
	h := newTestHub(t)
	h.store, h.bus.idents = newSentStore(), &memIdents{}
	mux := http.NewServeMux()
	h.busRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	st := &hubManagerDeletionFaultStore{Store: newMemStore()}
	devs := &hubManagerCountingDevices{mirrorDevices: mirrorOf(h), logical: &st.LogicalFault, onCall: func() { st.Dispatched.Store(true) }}
	dialAssistantWithStore(t, h, srv.URL, false, st, func(o *assistant.BusOptions) { o.Devices = devs })
	setBusNodeReady(h)
	m := h.newManagedMachine(MachineConfig{ID: "box"})
	m.online = true
	registerMachine(h, m)
	clientoptest.CheckSendOnceManagerDeletionFault(t, func(params map[string]any) error {
		_, err := h.sendOnce(t.Context(), m, "session.send", params, "")
		return err
	}, &st.FailPre, &st.FailPost, &st.Dispatched, &st.LogicalFault, &devs.failOnce, &devs.calls)
}
