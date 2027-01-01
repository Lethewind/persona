package devices_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDecisionResumeLaneTimeoutAcrossOldNodeReconnect(t *testing.T) {
	for _, route := range []string{"direct", "relay"} {
		for _, cut := range []string{"queued", "dispatched"} {
			t.Run(route+"/"+cut, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					checkDecisionResumeLaneTimeout(t, route == "relay", cut == "queued")
				})
			})
		}
	}
}

func checkDecisionResumeLaneTimeout(t *testing.T, relay, queued bool) {
	h := devices.StartLaneTestHarness(t)
	h.PushSessions(t, proto.Session{SessionID: "worker", Status: proto.StatusDone})
	var writes, legacy, answers atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	if queued {
		h.On("session.send", func(context.Context, json.RawMessage) (any, error) {
			close(entered)
			<-release
			return proto.SessionSendReceipt{OK: true}, nil
		})
	}
	h.On(devicewire.MethodResumeSessionOnce, func(context.Context, json.RawMessage) (any, error) {
		writes.Add(1)
		if !queued {
			close(entered)
			<-release
		}
		return nil, errors.New("late reply")
	})
	var prior <-chan error
	if queued {
		prior = h.CallAsync(t.Context(), "session.send", `{"session_id":"worker","text":"previous"}`)
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("session writer did not start")
		}
	}
	var durable []byte
	persist := func(_, next *agentdelivery.DecisionAnswerReceipt) (err error) {
		durable, err = json.Marshal(next)
		return err
	}
	r := agentdelivery.DecisionAnswerReceipt{Delivery: "pending"}
	ctx := r.WithProbe(t.Context(), persist)
	if err := agentdelivery.PrepareDecisionResume(ctx, "box", "worker", "worker", "answer-key"); err != nil {
		t.Fatal(err)
	}
	call := func(ctx context.Context, machine, method string, params, out any) error {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		var reply json.RawMessage
		if relay {
			reply, err = h.Devices().Call(ctx, devicewire.NodeCall{MachineID: machine, Method: method, Params: raw})
			if buswire.NotDispatched(err) {
				err = rpc.NotSent(err)
			}
		} else {
			reply, err = h.Devices().CallNode(ctx, machine, method, raw)
		}
		if err != nil {
			return err
		}
		return json.Unmarshal(reply, out)
	}
	after := func(_ string, err error) error { return err }
	wake := func(ctx context.Context) error {
		return agentdelivery.StartDecisionSession(ctx, "box", assistantwire.DeviceSessionStart, map[string]any{"resume_session_id": "worker", "resume_automatic": true}, false, call, func(error) bool { return false }, after)
	}
	wait, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- wake(wait) }()
	if queued {
		h.WaitLifecycleQueue(t, "worker", 1)
	} else {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("resume did not reach the node")
		}
	}
	err := <-done
	close(release)
	if prior != nil {
		if err := <-prior; err != nil {
			t.Fatal(err)
		}
	}
	if err == nil || errors.Is(err, rpc.ErrNotSent) != queued || (writes.Load() == 0) != queued {
		t.Fatalf("timeout at wrong stage: %v, writes=%d", err, writes.Load())
	}
	var saved agentdelivery.DecisionAnswerReceipt
	if err := json.Unmarshal(durable, &saved); err != nil || saved.Resume.Submitted == queued || saved.Resume.Key == "" {
		t.Fatalf("bad durable wake: %+v (%v)", saved.Resume, err)
	}
	// Reconnect to a node which has no keyed resume method. Only a proven
	// unwritten first attempt can now use the ordinary resume RPC.
	h = devices.StartLaneTestHarness(t)
	var handshakes atomic.Int32
	original := saved.Resume.Key
	h.On(devicewire.MethodResumeSessionOnce, func(_ context.Context, raw json.RawMessage) (any, error) {
		handshakes.Add(1)
		var p struct {
			Key proto.ResumeIdempotencyKey `json:"resume_key"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.Key != original {
			t.Errorf("changed key %s", raw)
		}
		return nil, &rpc.Error{Message: "unknown method " + devicewire.MethodResumeSessionOnce}
	})
	h.On(assistantwire.DeviceSessionStart, func(_ context.Context, raw json.RawMessage) (any, error) {
		legacy.Add(1)
		var p map[string]any
		if json.Unmarshal(raw, &p) != nil || p["resume_session_id"] != "worker" || p["resume_key"] != nil || p["prompt"] != nil {
			t.Errorf("legacy wake %s", raw)
		}
		return map[string]any{"session": proto.Session{SessionID: "worker"}}, nil
	})
	h.On(assistantwire.DeviceSessionSend, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		if json.Unmarshal(raw, &p) != nil || p["client_msg_id"] != "answer-key" || p["session_id"] != "worker" {
			t.Errorf("answer identity %s", raw)
		}
		answers.Add(1)
		return proto.SessionSendReceipt{OK: true}, nil
	})
	ctx = saved.WithProbe(t.Context(), persist)
	err = wake(ctx)
	if handshakes.Load() != 1 {
		t.Fatalf("negotiations=%d, err=%v", handshakes.Load(), err)
	}
	if !queued {
		if err == nil || writes.Load() != 1 || legacy.Load() != 0 || answers.Load() != 0 || !saved.Resume.Submitted || saved.Resume.Ready {
			t.Fatalf("unconfirmed wake downgraded: %+v %v", saved.Resume, err)
		}
		return
	}
	if err != nil || !saved.Resume.Ready || legacy.Load() != 1 || writes.Load() != 0 {
		t.Fatalf("first wake: %+v, legacy=%d err=%v", saved.Resume, legacy.Load(), err)
	}
	params := map[string]any{"session_id": "worker", "client_msg_id": "answer-key", "text": "continue"}
	if err := agentdelivery.SendTaskMessage(ctx, "box", assistantwire.DeviceSessionSend, params, call, after); err != nil || answers.Load() != 1 {
		t.Fatalf("answer: count=%d, err=%v", answers.Load(), err)
	}
}
