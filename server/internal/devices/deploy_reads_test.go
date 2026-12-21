package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Every stage of an update, with the node's connection up and down: refused at once, tried with the budget, or
// left alone (#35788).
func TestUpdatingReadGate(t *testing.T) {
	const at, tried, asBefore = "refused at once", "tried with the budget", "as before"
	for _, tc := range []struct {
		updating  bool
		phase     string
		connected bool
		want      string
	}{
		{false, "", true, asBefore},
		{false, "", false, asBefore}, // an offline computer that is not being updated says offline, as it did
		{false, "restarting", true, asBefore},
		{false, "transferring", false, asBefore}, // an update that ended (deploying false) leaves no stage behind
		{true, "restarting", true, at},
		{true, "restarting", false, at},
		{true, "transferring", true, tried},
		{true, "draining", true, tried},
		{true, "switching", true, tried}, // the new program may already answer
		{true, "confirming", true, tried},
		{true, "transferring", false, at},
		{true, "draining", false, at},
		{true, "switching", false, at},
		{true, "confirming", false, at},
		{true, "waiting_idle", true, asBefore}, // the computer works as usual until it is idle, for hours maybe
		{true, "waiting_idle", false, asBefore},
		{true, "", true, asBefore}, // a deployment between stages
		{true, "", false, asBefore},
		{true, "a_later_stage", true, asBefore}, // a stage a later build adds
	} {
		t.Run(fmt.Sprintf("%v/%s/%v", tc.updating, tc.phase, tc.connected), func(t *testing.T) {
			refuse, budget := updatingReadGate(tc.updating, tc.phase, tc.connected)
			got := asBefore
			switch {
			case refuse && budget == 0:
				got = at
			case !refuse && budget == updatingReadBudget:
				got = tried
			case refuse || budget != 0:
				t.Fatalf("refuse %v with budget %v", refuse, budget)
			}
			if got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

// What a read tried with the budget returns, for each way it can end.
func TestUpdatingReadOutcome(t *testing.T) {
	notFound := &rpc.Error{Code: proto.CodeNotFound, Message: "no such session"}
	for _, tc := range []struct {
		name      string
		err       error
		budgetHit bool
		want      error // nil: no error; errUpdating: node_updating; otherwise the read's own error
	}{
		{"answered", nil, false, nil},
		{"answered as the budget ran out", nil, true, nil},
		{"budget ran out", rpc.NotSent(context.DeadlineExceeded), true, errUpdating},
		{"budget ran out waiting for a reconnect", reconnectingNotSent(context.DeadlineExceeded), true, errUpdating},
		{"the caller's deadline ran out first", context.DeadlineExceeded, false, context.DeadlineExceeded},
		{"the caller left", context.Canceled, false, context.Canceled},
		{"the connection went for the update", rpc.NotSent(errOffline), false, errUpdating},
		{"the connection dropped under it", rpc.ErrDropped, false, errUpdating},
		{"the node restarts", &rpc.Error{Code: nodeproto.CodeRestarting, Message: nodeproto.CodeRestarting}, false, errUpdating},
		{"the node's own refusal", notFound, false, notFound},
		{"the node's own refusal as the budget ran out", notFound, true, notFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := updatingReadOutcome(tc.err, tc.budgetHit)
			switch {
			case tc.want == nil:
				if got != nil {
					t.Fatalf("got %v, want no error", got)
				}
			case tc.want == errUpdating:
				assertNodeUpdating(t, got)
			case !errors.Is(got, tc.want):
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

var errUpdating = errors.New("node_updating")

func assertNodeUpdating(t *testing.T, err error) {
	t.Helper()
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != proto.CodeNodeUpdating {
		t.Fatalf("err = %v, want %s", err, proto.CodeNodeUpdating)
	}
	var data struct {
		Delivered string `json:"delivered"`
		Retryable bool   `json:"retryable"`
	}
	if json.Unmarshal(coded.Data, &data) != nil || data.Delivered != "none" || !data.Retryable {
		t.Fatalf("data = %s, want delivered none, retryable", coded.Data)
	}
}

// Through devices.call, as the hub relays the apps' reads: a computer restarting for its update refuses a read of it
// without asking its node; one still transferring gets the short try and then says it is updating; a read the node
// answers in time comes back; a send goes on as it did; and nothing changes while no update runs.
func TestUpdatingReadsThroughCall(t *testing.T) {
	prev := updatingReadBudget
	updatingReadBudget = 80 * time.Millisecond
	t.Cleanup(func() { updatingReadBudget = prev })

	fixture := func(t *testing.T, answerAfter time.Duration) (*Devices, *Machine, *atomic.Int32) {
		t.Helper()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		var asked atomic.Int32
		orig := n.peer.OnRequest
		n.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "session.items", "session.send":
				asked.Add(1)
				select {
				case <-time.After(answerAfter):
					return map[string]any{"items": []any{}, "ok": true}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return orig(ctx, method, params)
		}
		return h, m, &asked
	}
	updating := func(m *Machine, phase string) {
		m.mu.Lock()
		m.deploying, m.deployPhase = true, phase
		m.mu.Unlock()
	}
	read := func(ctx context.Context, h *Devices, m *Machine, method string) (json.RawMessage, time.Duration, error) {
		start := time.Now()
		out, err := h.Call(ctx, devicewire.NodeCall{MachineID: m.cfg.ID, Method: method, Params: json.RawMessage(`{"session_id":"s1","text":"hi"}`)})
		return out, time.Since(start), err
	}

	t.Run("restarting refuses at once", func(t *testing.T) {
		h, m, asked := fixture(t, 0)
		updating(m, "restarting")
		_, took, err := read(t.Context(), h, m, "session.items")
		assertNodeUpdating(t, err)
		if asked.Load() != 0 || took >= updatingReadBudget {
			t.Fatalf("asked the node %d times, took %v: want a refusal before any try", asked.Load(), took)
		}
	})

	t.Run("connection down for the update refuses at once", func(t *testing.T) {
		h, m, asked := fixture(t, 0)
		updating(m, "transferring")
		m.mu.Lock()
		m.peer.Close(errors.New("restarting for the update"))
		m.mu.Unlock()
		_, _, err := read(t.Context(), h, m, "session.items")
		assertNodeUpdating(t, err)
		if asked.Load() != 0 {
			t.Fatalf("asked the node %d times", asked.Load())
		}
	})

	t.Run("transferring tries, then says updating", func(t *testing.T) {
		h, m, asked := fixture(t, time.Minute)
		updating(m, "transferring")
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		_, took, err := read(ctx, h, m, "session.items")
		assertNodeUpdating(t, err)
		if asked.Load() != 1 || took < updatingReadBudget || took > 5*time.Second {
			t.Fatalf("asked the node %d times, took %v: want one try cut at the budget %v", asked.Load(), took, updatingReadBudget)
		}
	})

	t.Run("transferring returns an answer in time", func(t *testing.T) {
		h, m, _ := fixture(t, 0)
		updating(m, "transferring")
		out, _, err := read(t.Context(), h, m, "session.items")
		if err != nil || len(out) == 0 {
			t.Fatalf("out %s, err %v: want the node's answer", out, err)
		}
	})

	t.Run("switching returns the new program's answer", func(t *testing.T) {
		h, m, asked := fixture(t, 0)
		updating(m, "switching")
		out, _, err := read(t.Context(), h, m, "session.items")
		if err != nil || len(out) == 0 || asked.Load() != 1 {
			t.Fatalf("out %s, err %v, asked %d: want the node's answer", out, err, asked.Load())
		}
	})

	t.Run("waiting for idle: a slow read is not cut", func(t *testing.T) {
		h, m, _ := fixture(t, 3*updatingReadBudget)
		updating(m, "waiting_idle")
		out, _, err := read(t.Context(), h, m, "session.items")
		if err != nil || len(out) == 0 {
			t.Fatalf("out %s, err %v: want the node's late answer", out, err)
		}
	})

	// The update ends, succeeded or failed, with the computer still not connected: its reads say offline again.
	for _, outcome := range []error{nil, errors.New("the new build did not come back")} {
		t.Run(fmt.Sprintf("offline after the update ended (err %v)", outcome), func(t *testing.T) {
			h, m, asked := fixture(t, 0)
			updating(m, "transferring")
			m.mu.Lock()
			m.peer.Close(errors.New("restarting for the update"))
			m.mu.Unlock()
			_, _, err := read(t.Context(), h, m, "session.items")
			assertNodeUpdating(t, err)

			m.mu.Lock()
			m.endDeployLocked(outcome)
			if outcome != nil {
				m.deployErr = outcome.Error()
			}
			m.online = false
			m.mu.Unlock()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, _, err = read(ctx, h, m, "session.items")
			var coded *rpc.Error
			if !errors.As(err, &coded) || coded.Code != devicewire.CodeMachineOffline {
				t.Fatalf("err = %v, want %s as before the update", err, devicewire.CodeMachineOffline)
			}
			if asked.Load() != 0 {
				t.Fatalf("asked the node %d times", asked.Load())
			}
		})
	}

	t.Run("a send keeps its own rules", func(t *testing.T) {
		h, m, asked := fixture(t, 0)
		updating(m, "restarting")
		if _, _, err := read(t.Context(), h, m, "session.send"); err != nil {
			var coded *rpc.Error
			if errors.As(err, &coded) && coded.Code == proto.CodeNodeUpdating {
				t.Fatalf("a send was refused as a read: %v", err)
			}
		}
		if asked.Load() != 1 {
			t.Fatalf("the send reached the node %d times, want 1", asked.Load())
		}
	})

	t.Run("no update: a slow read is not cut", func(t *testing.T) {
		h, m, _ := fixture(t, 3*updatingReadBudget)
		out, _, err := read(t.Context(), h, m, "session.items")
		if err != nil || len(out) == 0 {
			t.Fatalf("out %s, err %v: want the node's late answer", out, err)
		}
	})

	t.Run("no update: offline stays offline", func(t *testing.T) {
		h, m, _ := fixture(t, 0)
		m.mu.Lock()
		m.peer, m.online = nil, false
		m.mu.Unlock()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, _, err := read(ctx, h, m, "session.items")
		var coded *rpc.Error
		if !errors.As(err, &coded) || coded.Code != devicewire.CodeMachineOffline {
			t.Fatalf("err = %v, want the usual offline answer (%s)", err, devicewire.CodeMachineOffline)
		}
	})
}
