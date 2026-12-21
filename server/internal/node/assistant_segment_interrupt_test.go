//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestClearSegmentInterrupt(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"expired", "segment_confirmation_expired"},
		{"changed", "segment_turn_changed"},
		{"manager question", "segment_interaction_pending"},
		{"local permission", "segment_interaction_pending"},
		{"native approval", "segment_interaction_pending"},
		{"background work", "segment_background_work"},
		{"unverified background", "segment_background_work"},
		{"concurrent send", assistantwire.CodeConversationBusy},
		{"confirmed turn", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, c, f := clearSegmentCodex(t)
			data, err := nodeCall(t, n, "assistant.segment.turn", map[string]any{"session_id": testThread})
			var turn struct {
				Status    string    `json:"status"`
				TurnID    string    `json:"turn_id"`
				ExpiresAt time.Time `json:"expires_at"`
			}
			if err != nil || json.Unmarshal(data, &turn) != nil || turn.Status != proto.StatusWorking || turn.TurnID != "turn-1" || !turn.ExpiresAt.After(time.Now()) {
				t.Fatalf("read current turn: %s, %v", data, err)
			}
			req := map[string]any{"session_id": testThread, "expected_turn_id": turn.TurnID, "expires_at": turn.ExpiresAt}
			switch tc.name {
			case "expired":
				req["expires_at"] = time.Now().Add(-time.Second)
			case "changed":
				codexEvent(t, c, "turn/started", map[string]any{"threadId": testThread, "turn": map[string]string{"id": "turn-2"}})
			case "manager question":
				n.setPendingInteractionSessions([]string{testThread})
			case "local permission":
				_, leave := n.activeAsks.Enter(t.Context(), proto.Interaction{SessionID: testThread, Kind: proto.IxPermission})
				defer leave()
			case "native approval":
				c.mu.Lock()
				c.asks["1"] = func() {}
				c.mu.Unlock()
			case "background work":
				f.mu.Lock()
				f.results["thread/backgroundTerminals/list"] = map[string]any{"data": []map[string]string{{"command": "watch a build"}}}
				f.mu.Unlock()
			case "unverified background":
				f.mu.Lock()
				delete(f.results, "thread/backgroundTerminals/list")
				f.mu.Unlock()
			case "concurrent send":
				defer n.execution().Writes().Take(testThread)()
			}
			if tc.code == "" {
				go func() {
					tick := time.NewTicker(time.Millisecond)
					defer tick.Stop()
					for {
						select {
						case <-t.Context().Done():
							return
						case <-tick.C:
							if len(f.sent("turn/interrupt")) != 0 {
								_ = f.push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": testThread, "turn": map[string]string{"id": "turn-1", "status": "interrupted"}}})
								return
							}
						}
					}
				}()
				data, err = nodeCall(t, n, "assistant.segment.interrupt", req)
				var result struct{ Settled bool }
				if err != nil || json.Unmarshal(data, &result) != nil || !result.Settled {
					t.Fatalf("interrupt: %s, %v", data, err)
				}
				calls := f.sent("turn/interrupt")
				if len(calls) != 1 || string(calls[0].Params) != `{"threadId":"`+testThread+`","turnId":"turn-1"}` {
					t.Fatalf("interrupt calls: %v", calls)
				}
				if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": testThread}); err != nil {
					t.Fatalf("retire after interrupt: %v", err)
				}
			} else {
				_, err = nodeCall(t, n, "assistant.segment.interrupt", req)
				var failure *rpc.Error
				var current struct {
					Status, Delivered string
					TurnID            string `json:"turn_id"`
				}
				if !errors.As(err, &failure) || failure.Code != tc.code || json.Unmarshal(failure.Data, &current) != nil || current.Status == "" || current.Delivered != "none" {
					t.Fatalf("want %s with current state, got %v %+v", tc.code, err, failure)
				}
				if len(f.sent("turn/interrupt")) != 0 || current.TurnID != c.turn() {
					t.Fatal("a refusal interrupted a turn or returned stale state")
				}
			}
			if len(f.sent("thread/backgroundTerminals/clean")) != 0 {
				t.Fatal("clear called the broad Stop cleanup")
			}
			if st, _ := n.state.get(testThread); st.StopCause != "" {
				t.Fatalf("clear recorded a user Stop: %v", st.StopCause)
			}
		})
	}
}

func clearSegmentCodex(t *testing.T) (*Node, *codexConn, *fakeAppServer) {
	t.Helper()
	n := codexTestNode(t)
	withFakeHub(t, n)
	p, c, f := newFakeCodex(t, n, t.TempDir())
	p.id, c.threadID = testThread, testThread
	n.processes.Register(testThread, "", p)
	n.state.put(testThread, sessionState{Launcher: "codex", Cwd: p.cwd})
	f.mu.Lock()
	f.results["thread/backgroundTerminals/list"] = map[string]any{"data": []any{}}
	f.results["thread/read"] = map[string]any{"thread": map[string]any{"id": testThread, "status": map[string]string{"type": "active"}}}
	f.mu.Unlock()
	codexEvent(t, c, "turn/started", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1"}})
	return n, c, f
}

func TestClearSegmentWithoutOwnedTurnRefuses(t *testing.T) {
	n := codexTestNode(t)
	n.state.put(testThread, sessionState{Launcher: "claude"})
	_, err := nodeCall(t, n, "assistant.segment.interrupt", map[string]any{"session_id": testThread, "expected_turn_id": "unproven", "expires_at": time.Now().Add(time.Second)})
	if got := rpcCode(err); got != "segment_turn_unverified" {
		t.Fatalf("unverified turn: %v", err)
	}
}

func TestClearSegmentAlternateProfileUsesRawThreadID(t *testing.T) {
	const rawThread = "019a0000-2000-7000-8000-333333333312"
	customHome := sessionScopePath(t.TempDir())
	n := codexTestNode(t)
	withFakeHub(t, n)
	p, c, f := newFakeCodex(t, n, t.TempDir())
	public := codexSourceID(customHome, rawThread, n.codexHome())
	c.resumeSource = codexSource{home: customHome, thread: rawThread}
	n.state.put(public, sessionState{Launcher: "codex", Cwd: p.cwd})
	f.mu.Lock()
	f.results["initialize"] = map[string]string{"codexHome": customHome}
	f.results["thread/resume"] = map[string]any{"thread": map[string]string{"id": rawThread}}
	f.results["thread/backgroundTerminals/list"] = map[string]any{"data": []any{}}
	f.results["thread/read"] = map[string]any{"thread": map[string]any{"id": rawThread, "status": map[string]string{"type": "active"}}}
	f.mu.Unlock()
	if err := c.start(t.Context(), public, p.cwd, true); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.processes.Register(public, "", p)
	n.mu.Unlock()
	codexEvent(t, c, "turn/started", map[string]any{"threadId": rawThread, "turn": map[string]any{"id": "turn-1"}})

	data, err := nodeCall(t, n, "assistant.segment.turn", map[string]any{"session_id": public})
	if err != nil {
		t.Fatalf("assistant.segment.turn(%s): %v", public, err)
	}
	var turn struct {
		Status    string    `json:"status"`
		TurnID    string    `json:"turn_id"`
		Reason    string    `json:"reason"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if json.Unmarshal(data, &turn) != nil {
		t.Fatalf("unmarshal turn state: %s", data)
	}
	if turn.Status != proto.StatusWorking || turn.TurnID != "turn-1" || turn.Reason != "" {
		t.Fatalf("got %+v, want working + turn-1 + no reason", turn)
	}

	req := map[string]any{"session_id": public, "expected_turn_id": turn.TurnID, "expires_at": turn.ExpiresAt}
	go func() {
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-t.Context().Done():
				return
			case <-tick.C:
				if len(f.sent("turn/interrupt")) != 0 {
					_ = f.push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": rawThread, "turn": map[string]string{"id": "turn-1", "status": "interrupted"}}})
					return
				}
			}
		}
	}()
	data, err = nodeCall(t, n, "assistant.segment.interrupt", req)
	var result struct{ Settled bool }
	if err != nil || json.Unmarshal(data, &result) != nil || !result.Settled {
		t.Fatalf("interrupt: %s, %v", data, err)
	}
	reads := f.sent("thread/read")
	interrupts := f.sent("turn/interrupt")
	if len(reads) != 1 || string(reads[0].Params) != `{"includeTurns":false,"threadId":"`+rawThread+`"}` {
		t.Fatalf("thread/read calls: %v", reads)
	}
	if len(interrupts) != 1 || string(interrupts[0].Params) != `{"threadId":"`+rawThread+`","turnId":"turn-1"}` {
		t.Fatalf("turn/interrupt calls: %v", interrupts)
	}
}

func TestClearSegmentRetireRefusesQueuedInputAndPendingCard(t *testing.T) {
	for _, kind := range []string{"queued input", "pending card"} {
		t.Run(kind, func(t *testing.T) {
			n, c, _ := clearSegmentCodex(t)
			codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]string{"id": "turn-1", "status": "completed"}})
			switch kind {
			case "queued input":
				c.p.mu.Lock()
				c.p.written = append(c.p.written, assistantInput{queued: true})
				c.p.mu.Unlock()
			case "pending card":
				n.setPendingInteractionSessions([]string{testThread})
			}
			call := func() error {
				_, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": testThread, "segment_epoch": 1})
				return err
			}
			if err := call(); rpcCode(err) != assistantwire.CodeConversationBusy {
				t.Fatalf("retired with %s: %v", kind, err)
			}
			if st, _ := n.state.get(testThread); st.SegmentRetired {
				t.Fatal("refusal retired the segment")
			}
			n.setPendingInteractionSessions(nil)
			c.p.mu.Lock()
			c.p.written = nil
			c.p.mu.Unlock()
			if err := call(); err != nil {
				t.Fatalf("retirement retry: %v", err)
			}
		})
	}
}

func TestClearSegmentRechecksTurnAndApprovalAfterInventory(t *testing.T) {
	for _, kind := range []string{"new turn", "new approval"} {
		t.Run(kind, func(t *testing.T) {
			n, c, f := clearSegmentCodex(t)
			want := "segment_turn_changed"
			if kind == "new approval" {
				want = "segment_interaction_pending"
			}
			c.writeMessage = func(raw []byte) error {
				var call codexMessage
				if json.Unmarshal(raw, &call) == nil && call.Method == "thread/read" {
					if kind == "new turn" {
						codexEvent(t, c, "turn/started", map[string]any{"threadId": testThread, "turn": map[string]string{"id": "turn-2"}})
					} else {
						n.setPendingInteractionSessions([]string{testThread})
					}
				}
				return c.p.write(raw)
			}
			_, err := nodeCall(t, n, "assistant.segment.interrupt", map[string]any{
				"session_id": testThread, "expected_turn_id": "turn-1", "expires_at": time.Now().Add(time.Minute),
			})
			if rpcCode(err) != want || len(f.sent("turn/interrupt")) != 0 {
				t.Fatalf("changed during validation: %v, interrupt calls %v", err, f.sent("turn/interrupt"))
			}
		})
	}
}

func TestClearSegmentRetireRechecksCardAfterRefreshingTasks(t *testing.T) {
	n, c, _ := clearSegmentCodex(t)
	codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]string{"id": "turn-1", "status": "completed"}})
	// Wait for the completion notification's inventory sync before making the cached list stale.
	waitFor(t, "completion inventory", func() bool {
		c.p.mu.Lock()
		defer c.p.mu.Unlock()
		return c.p.tasksObserved
	})
	c.p.mu.Lock()
	c.p.tasks = []string{"finished background task"}
	c.p.mu.Unlock()
	c.writeMessage = func(raw []byte) error {
		var call codexMessage
		if json.Unmarshal(raw, &call) == nil && call.Method == "thread/backgroundTerminals/list" {
			n.setPendingInteractionSessions([]string{testThread})
		}
		return c.p.write(raw)
	}
	req := map[string]any{"session_id": testThread, "segment_epoch": 1}
	if _, err := nodeCall(t, n, "assistant.segment.retire", req); rpcCode(err) != assistantwire.CodeConversationBusy {
		t.Fatalf("retirement after card arrived: %v", err)
	}
	if st, _ := n.state.get(testThread); st.SegmentRetired {
		t.Fatal("retirement sealed while a card was pending")
	}
	n.setPendingInteractionSessions(nil)
	if _, err := nodeCall(t, n, "assistant.segment.retire", req); err != nil {
		t.Fatalf("retirement retry: %v", err)
	}
}

func TestClearSegmentTurnAgyAndLocalIdleVsActive(t *testing.T) {
	const agySession = "agy-" + agyTestID

	setupAgy := func(t *testing.T, row proto.Session, lock agyLockState, runtimeID string) (*Node, *runtimeConn) {
		t.Helper()
		n, _, home := herdrNode(t)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", home)
		prevProbe := agyPresenceLockProbe
		agyPresenceLockProbe = func(string) agyLockState { return lock }
		t.Cleanup(func() { agyPresenceLockProbe = prevProbe })

		n.runtimes = newRuntimeRegistry()
		h := n.runtimes.add(nil)
		h.ready, h.hello.Runtime = true, runtimeID
		row.SessionID = agySession
		if runtimeID == agyRuntimeID {
			row.Agent = agyAgent
		} else {
			row.Agent = "custom-runtime"
		}
		n.runtimes.setSessionList(h, []proto.Session{row}, agyRowExtras{}, nil)
		return n, h
	}

	readTurn := func(t *testing.T, n *Node, id string) struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	} {
		t.Helper()
		data, err := nodeCall(t, n, "assistant.segment.turn", map[string]any{"session_id": id})
		if err != nil {
			t.Fatalf("assistant.segment.turn(%s): %v", id, err)
		}
		var out struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatalf("unmarshal %s: %v", data, err)
		}
		return out
	}

	t.Run("idle agy session with unknown list status and no external lock reports idle", func(t *testing.T) {
		n, _ := setupAgy(t, proto.Session{Status: proto.StatusUnknown, Assistant: true}, agyLockFree, agyRuntimeID)
		got := readTurn(t, n, agySession)
		if got.Status != proto.StatusIdle || got.Reason != "" {
			t.Fatalf("got %+v, want idle with empty reason", got)
		}
	})

	t.Run("idle agy session with done list status clears unverified reason", func(t *testing.T) {
		n, _ := setupAgy(t, proto.Session{Status: proto.StatusDone, Assistant: true}, agyLockMissing, agyRuntimeID)
		got := readTurn(t, n, agySession)
		if got.Status != proto.StatusDone || got.Reason != "" {
			t.Fatalf("got %+v, want done with empty reason", got)
		}
	})

	t.Run("working agy session stays working and unverified", func(t *testing.T) {
		n, _ := setupAgy(t, proto.Session{Status: proto.StatusWorking, Assistant: true}, agyLockFree, agyRuntimeID)
		got := readTurn(t, n, agySession)
		if got.Status != proto.StatusWorking || got.Reason != "segment_turn_unverified" {
			t.Fatalf("got %+v, want working + segment_turn_unverified", got)
		}
	})

	t.Run("in-flight agy companion turn stays working even while list status is unknown", func(t *testing.T) {
		n, h := setupAgy(t, proto.Session{Status: proto.StatusUnknown, Assistant: true}, agyLockFree, agyRuntimeID)
		done := n.runtimes.agyWorkBegin(h, "session.send", agySession)
		defer done(nil, false)
		got := readTurn(t, n, agySession)
		if got.Status != proto.StatusWorking || got.Reason != "segment_turn_unverified" {
			t.Fatalf("got %+v, want working + segment_turn_unverified", got)
		}
	})

	t.Run("external agy presence lock keeps unknown and unverified", func(t *testing.T) {
		for _, status := range []string{proto.StatusUnknown, proto.StatusDone} {
			t.Run(status, func(t *testing.T) {
				n, _ := setupAgy(t, proto.Session{Status: status, Assistant: true}, agyLockHeld, agyRuntimeID)
				got := readTurn(t, n, agySession)
				if got.Status != proto.StatusUnknown || got.Reason != "segment_turn_unverified" {
					t.Fatalf("got %+v, want unknown + segment_turn_unverified when presence lock held", got)
				}
			})
		}
	})

	t.Run("agy queued, starting, and background work report busy or background refusal", func(t *testing.T) {
		n, _ := setupAgy(t, proto.Session{Status: proto.StatusDone, Queued: []string{"pending"}}, agyLockFree, agyRuntimeID)
		if got := readTurn(t, n, agySession); got.Reason != assistantwire.CodeConversationBusy {
			t.Fatalf("queued got %+v, want busy", got)
		}
		n, _ = setupAgy(t, proto.Session{Status: proto.StatusDone, Starting: true}, agyLockFree, agyRuntimeID)
		if got := readTurn(t, n, agySession); got.Reason != assistantwire.CodeConversationBusy {
			t.Fatalf("starting got %+v, want busy", got)
		}
		n, _ = setupAgy(t, proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{{ID: "bg-1"}}}, agyLockFree, agyRuntimeID)
		if got := readTurn(t, n, agySession); got.Reason != "segment_background_work" {
			t.Fatalf("background got %+v, want segment_background_work", got)
		}
	})

	t.Run("non-agy runtime unknown status stays fail-closed", func(t *testing.T) {
		n, _ := setupAgy(t, proto.Session{Status: proto.StatusUnknown, Assistant: true}, agyLockFree, "other-runtime")
		got := readTurn(t, n, agySession)
		if got.Status != proto.StatusUnknown || got.Reason != "segment_turn_unverified" {
			t.Fatalf("got %+v, want fail-closed unknown + segment_turn_unverified", got)
		}
	})

	t.Run("known exited local native session reports idle while unknown session stays fail-closed", func(t *testing.T) {
		n := codexTestNode(t)
		n.state.put(testThread, sessionState{Launcher: "claude"})
		if got := readTurn(t, n, testThread); got.Status != proto.StatusIdle || got.Reason != "" {
			t.Fatalf("exited local session got %+v, want idle with empty reason", got)
		}
		if got := readTurn(t, n, "never-seen-session"); got.Status != proto.StatusUnknown || got.Reason != "segment_turn_unverified" {
			t.Fatalf("unknown session got %+v, want unknown + segment_turn_unverified", got)
		}
	})

	t.Run("disconnected runtime session and non-attributable local process stay fail-closed", func(t *testing.T) {
		n := codexTestNode(t)
		n.state.put(agySession, sessionState{Launcher: agyAgent})
		if got := readTurn(t, n, agySession); got.Status != proto.StatusUnknown || got.Reason != "segment_turn_unverified" {
			t.Fatalf("disconnected runtime session got %+v, want unknown + segment_turn_unverified", got)
		}
		n.state.put(testThread, sessionState{Launcher: "claude"})
		proc := &assistantProc{id: testThread, agent: "claude"}
		proc.reaped.Store(true)
		n.mu.Lock()
		n.processes.Register(testThread, "", proc)
		n.mu.Unlock()
		if got := readTurn(t, n, testThread); got.Status != proto.StatusUnknown || got.Reason != "segment_turn_unverified" {
			t.Fatalf("non-attributable local process got %+v, want unknown + segment_turn_unverified", got)
		}
	})
}
