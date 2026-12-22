//go:build !node_shard || node_codex

package node

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type goalRPCFixture struct {
	mu      sync.Mutex
	status  string
	failSet bool
	gets    int
	sets    []map[string]any
}

func (f *goalRPCFixture) respond(method string, p map[string]any) (any, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "thread/goal/get":
		f.gets++
		status := f.status
		if status == "" {
			return map[string]any{"goal": nil}, true
		}
		return map[string]any{"goal": map[string]any{"status": status}}, true
	case "thread/goal/set":
		params := map[string]any{}
		for k, v := range p {
			params[k] = v
		}
		f.sets = append(f.sets, params)
		if f.failSet {
			return &codexError{Code: -32600, Message: "no goal exists"}, true
		}
		if status, _ := p["status"].(string); status != "" {
			f.status = status
		}
		return map[string]any{}, true
	}
	return nil, false
}

func (f *goalRPCFixture) setCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sets)
}

func newGoalSyncNode(t *testing.T, status string, fail bool) (*Node, *goalRPCFixture, string) {
	t.Helper()
	n := remoteTestNode(t)
	home := t.TempDir()
	thread := remoteRaw
	rpc := &goalRPCFixture{status: status, failSet: fail}
	f := &remoteFixture{home: home, threads: []string{thread}, response: rpc.respond}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	connectFixtureEndpoint(t, n, home, "goal-sync", "ws"+strings.TrimPrefix(server.URL, "http"))
	id := n.registerCodex(home, thread, "")
	return n, rpc, id
}

func TestCodexGoalSyncPausesResumesAndDoesNotRetryFailure(t *testing.T) {
	n, rpc, id := newGoalSyncNode(t, proto.GoalActive, false)
	ctx := context.Background()
	pause := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(id), Waiting: true, Generation: "park-1"}
	reply, err := n.codexGoalSync(ctx, pause)
	if err != nil || reply.Action != assistantwire.GoalSyncPaused {
		t.Fatalf("pause = %+v, %v", reply, err)
	}
	if _, err := n.codexGoalSync(ctx, pause); err != nil {
		t.Fatal(err)
	}
	if got := rpc.setCount(); got != 1 {
		t.Fatalf("duplicate park sent %d goal/set calls, want 1", got)
	}
	wake := pause
	wake.Waiting, wake.Generation = false, "clear"
	reply, err = n.codexGoalSync(ctx, wake)
	if err != nil || reply.Action != assistantwire.GoalSyncResumed {
		t.Fatalf("resume = %+v, %v", reply, err)
	}
	if got := rpc.setCount(); got != 2 {
		t.Fatalf("resume sent %d total goal/set calls, want 2", got)
	}
	for _, p := range rpc.sets {
		if len(p) != 2 || p["threadId"] != remoteRaw {
			t.Fatalf("status-only set carried unexpected fields: %v", p)
		}
	}

	failing, failedRPC, failedID := newGoalSyncNode(t, proto.GoalActive, true)
	failedParams := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(failedID), Waiting: true, Generation: "park-fail"}
	for i := 0; i < 3; i++ {
		reply, err = failing.codexGoalSync(ctx, failedParams)
		if err != nil || reply.Action != assistantwire.GoalSyncFailed {
			t.Fatalf("failed attempt %d = %+v, %v", i, reply, err)
		}
	}
	if got := failedRPC.setCount(); got != 1 {
		t.Fatalf("failed generation was retried %d times, want exactly 1", got)
	}
}

func TestCodexGoalWakeCheckRefusesTerminalDialogsWithoutTyping(t *testing.T) {
	for _, tc := range []struct {
		name   string
		screen string
	}{
		{"permission", screenFixture(t, "codex-0.163.0-exec-approval-120.txt")},
		{"hooks review", codexHooksReviewScreen},
		{"folder trust", codexTrustDialogs(t)["0.167"]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.172.0", "gpt-a", "medium")
			n.mu.Lock()
			n.panes[cxPane] = cxID
			n.mu.Unlock()
			f.setScreen(cxPane, tc.screen)
			reply, err := n.codexGoalSync(context.Background(), assistantwire.GoalSyncParams{
				SessionID: wireids.SessionID(cxID), Waiting: false, Generation: "wake-dialog", WakeCheck: true,
			})
			if err != nil || reply.Action != assistantwire.GoalSyncFailed || reply.Error == "" {
				t.Fatalf("dialog wake reply = %+v, err=%v", reply, err)
			}
			if typed := cxTyped(f); len(typed) != 0 {
				t.Fatalf("wake typed into dialog: %q", typed)
			}
		})
	}
}

func TestCodexGoalSyncLeavesMissingAndUserPausedGoalsAlone(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		waiting      bool
		goal         assistantwire.GoalSyncStatus
	}{
		{"missing", "", true, ""},
		{"user paused", proto.GoalPaused, false, assistantwire.GoalSyncStatusPaused},
		{"blocked", proto.GoalBlocked, true, assistantwire.GoalSyncStatusBlocked},
		{"limited, in the app-server's words", "usageLimited", true, assistantwire.GoalSyncStatusUsageLimited},
		{"a status a newer Codex added", "archived", true, assistantwire.GoalSyncStatusUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, rpc, id := newGoalSyncNode(t, tc.status, false)
			reply, err := n.codexGoalSync(context.Background(), assistantwire.GoalSyncParams{
				SessionID: wireids.SessionID(id), Waiting: tc.waiting, Generation: "g1",
			})
			if err != nil || reply.Action != assistantwire.GoalSyncUnchanged || reply.Goal != tc.goal || rpc.setCount() != 0 {
				t.Fatalf("sync = %+v, %v after %d mutations; want unchanged with goal %q", reply, err, rpc.setCount(), tc.goal)
			}
		})
	}
}

// A hub wake reads the live goal whatever was tried for its generation. A pause nobody recorded (the guard's marker
// was lost) is set active and read back; a pause made after the guard let go of the goal is the owner's and stays,
// in the durable ledger too (#33849). The rules themselves are goalpause's.
func TestCodexGoalLiveWakeResumesUnrecordedPauseNotTheOwners(t *testing.T) {
	n, rpc, id := newGoalSyncNode(t, proto.GoalPaused, false)
	owner := func(status string) { rpc.mu.Lock(); rpc.status = status; rpc.mu.Unlock() }
	sync := func(p assistantwire.GoalSyncParams) assistantwire.GoalSyncReply {
		t.Helper()
		p.SessionID = wireids.SessionID(id)
		reply, err := n.codexGoalSync(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	wake := assistantwire.GoalSyncParams{Generation: "wake:manual", Live: true}
	if reply := sync(wake); reply.Action != assistantwire.GoalSyncResumed || reply.Goal != proto.GoalActive || rpc.setCount() != 1 {
		t.Fatalf("live wake of an unrecorded pause = %+v after %d sets, want one confirmed resume", reply, rpc.setCount())
	}
	owner(proto.GoalPaused)
	for range 2 { // the same generation again: a live wake is never answered from the last attempt
		if reply := sync(wake); reply.Action != assistantwire.GoalSyncUnchanged || reply.Goal != proto.GoalPaused || rpc.setCount() != 1 {
			t.Fatalf("live wake of the owner's pause = %+v after %d sets, want it left paused", reply, rpc.setCount())
		}
	}
	if saved, _ := n.state.get(id); saved.CodexGoalPause == nil || !saved.CodexGoalPause.Released || saved.CodexGoalPause.Generation != "" {
		t.Fatalf("the durable ledger does not record the pause as the owner's: %+v", saved.CodexGoalPause)
	}
	owner(proto.GoalActive) // the owner resumes; the guard's own pause for the next wait is the wake's to resume
	if reply := sync(assistantwire.GoalSyncParams{Waiting: true, Generation: "park-2"}); reply.Action != assistantwire.GoalSyncPaused {
		t.Fatalf("pause for a new wait = %+v", reply)
	}
	if reply := sync(wake); reply.Action != assistantwire.GoalSyncResumed || reply.Goal != proto.GoalActive {
		t.Fatalf("live wake of the guard's own pause = %+v", reply)
	}
}

func TestCodexGoalErrorCodeClassifiesTerminalFailures(t *testing.T) {
	terminalRefusal := refusal(notDelivered, "terminal finished", map[string]any{"reason": "terminal_finished"})
	for _, tc := range []struct {
		name string
		err  error
		want assistantwire.GoalSyncErrorCode
	}{
		{"sentinel", errTerminalFinished, assistantwire.GoalSyncErrorTerminalFinished},
		{"rpc refusal data", terminalRefusal, assistantwire.GoalSyncErrorTerminalFinished},
		{"codex thread missing", &codexError{Code: -32600, Message: "thread 01a24183 not found"}, assistantwire.GoalSyncErrorThreadMissing},
		{"codex no goal", &codexError{Code: -32600, Message: "cannot update goal: no goal exists"}, assistantwire.GoalSyncErrorNoGoal},
		{"busy writer stays transient", errors.New("another message is being typed"), ""},
		{"deadline stays transient", context.DeadlineExceeded, ""},
		{"nil", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexGoalErrorCode(tc.err); got != tc.want {
				t.Fatalf("codexGoalErrorCode(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

func TestCodexGoalSyncReplyCarriesTerminalCode(t *testing.T) {
	n, _, id := newGoalSyncNode(t, proto.GoalActive, true)
	// The fixture fails thread/goal/set with "no goal exists".
	reply, err := n.codexGoalSync(context.Background(), assistantwire.GoalSyncParams{
		SessionID: wireids.SessionID(id), Waiting: true, Generation: "park-no-goal",
	})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Action != assistantwire.GoalSyncFailed {
		t.Fatalf("action = %q, want failed", reply.Action)
	}
	if reply.Code != assistantwire.GoalSyncErrorNoGoal {
		t.Fatalf("code = %q, want no_goal (error=%q)", reply.Code, reply.Error)
	}
}
