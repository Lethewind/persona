//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTaskPlanTodoIDReleasesConfirmedMissingAgentOnly(t *testing.T) {
	const missingID = "agy-99999999-8888-4777-8666-555555555555"

	notFound := func(data string) error { return &rpc.Error{Code: codeSessionNotFound, Data: json.RawMessage(data)} }
	for _, tc := range []struct {
		name    string
		infoRes any
		infoErr error
		release bool
	}{
		{"releases/runtime confirmed_missing", nil, notFound(`{"confirmed_missing":true}`), true},
		{"releases/node unknown_session", nil, notFound(`{"reason":"unknown_session"}`), true},
		{"stays_blocked/aged-out session still exists on node", map[string]any{"session_id": missingID, "agent": "agy"}, nil, false},
		{"stays_blocked/stopped history still exists", map[string]any{"session_id": missingID, "confirmed_stopped": true}, nil, false},
		{"stays_blocked/known session without transcript", nil, notFound(`{"reason":"no_transcript"}`), false},
		{"stays_blocked/disconnected runtime plain not_found", nil, notFound(""), false},
		{"stays_blocked/runtime away", nil, &rpc.Error{Code: "runtime_away", Message: "runtime offline"}, false},
		{"stays_blocked/legacy uncoded error", nil, errors.New("transcript not found"), false},
		{"stays_blocked/timeout", nil, context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newThreadEnv(t, nil)
			e.sessions("box")
			e.f.answerNode("session.info", func(_ string, raw json.RawMessage) (any, error) {
				if !strings.Contains(string(raw), missingID) || strings.Contains(string(raw), "check_stopped") {
					t.Errorf("unexpected missing-session probe: %s", raw)
				}
				return tc.infoRes, tc.infoErr
			})
			putTodo(e.s, Todo{ID: "todo_missing", Title: "Follow up", Origin: "m1", Agents: []TodoAgent{{MachineID: "box", SessionID: missingID}}})
			_, err := e.s.toolTaskPlan(t.Context(), "m1", reuseArgs(true, "todo_missing"))
			if !tc.release {
				if err == nil || !strings.Contains(err.Error(), "an agent is already working on it") || !todoNow(e.s, "todo_missing").Agents[0].active() || len(e.f.starts) != 0 {
					t.Fatalf("expected occupation refusal with no replacement, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, "replacement agent linked and missing agent released", func() bool {
				var releasedOld, hasNew bool
				for _, a := range todoNow(e.s, "todo_missing").Agents {
					if a.SessionID == missingID && a.ReleasedAt != nil {
						releasedOld = true
					}
					if a.SessionID != missingID && a.active() {
						hasNew = true
					}
				}
				return releasedOld && hasNew
			})
		})
	}

	t.Run("live_alias_never_probes_or_releases", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		live := proto.Session{SessionID: "agy-w1-p1", Status: proto.StatusWorking}
		live.SetAliases([]string{missingID})
		e.sessions("box", live)
		var infoCalls atomic.Int32
		e.f.answerNode("session.info", func(string, json.RawMessage) (any, error) {
			infoCalls.Add(1)
			return nil, &rpc.Error{Code: codeSessionNotFound, Data: json.RawMessage(`{"confirmed_missing":true}`)}
		})
		putTodo(e.s, Todo{
			ID:     "todo_alias",
			Title:  "Follow up",
			Origin: "m1",
			Agents: []TodoAgent{{MachineID: "box", SessionID: missingID}},
		})

		_, err := e.s.toolTaskPlan(context.Background(), "m1", reuseArgs(true, "todo_alias"))
		if err == nil || !strings.Contains(err.Error(), "an agent is already working on it") {
			t.Fatalf("live aliased session must block reuse, got: %v", err)
		}
		if infoCalls.Load() != 0 {
			t.Fatalf("session.info calls = %d, want 0 when alias is live", infoCalls.Load())
		}
	})
}

func TestStopContinuedTaskAgentsReleasesConfirmedMissingAndNotFound(t *testing.T) {
	const missingID = "agy-88888888-7777-4666-8555-444444444444"

	gone := &rpc.Error{Code: codeSessionNotFound, Message: "no such session"}
	for _, tc := range []struct {
		name            string
		live, confirmed bool
		stopErr         error
		released        int
	}{
		{"confirmed_missing_via_session_info_skips_stop", false, true, errors.New("unexpected stop"), 1},
		{"typed_not_found_on_stop_releases_when_unlisted", false, false, gone, 1},
		{"live_listed_not_found_on_stop_stays_hard_error", true, false, gone, 0},
		{"uncertain_stop_error_stays_hard_error", false, false, &rpc.Error{Code: "not_retirable", Message: "still starting"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTodoEnv(t, nil)
			e.sessions("server")
			if tc.live {
				e.sessions("server", proto.Session{SessionID: missingID, Status: proto.StatusWorking})
			}
			if tc.confirmed {
				e.f.answerNode("session.info", func(string, json.RawMessage) (any, error) {
					return nil, &rpc.Error{Code: codeSessionNotFound, Data: json.RawMessage(`{"confirmed_missing":true}`)}
				})
			}
			armStopAnswer(e, tc.stopErr)
			todo := Todo{ID: "todo_cont", Agents: []TodoAgent{{MachineID: "server", SessionID: missingID}}}
			stopped, err := e.s.stopContinuedTaskAgents(t.Context(), todo)
			if len(stopped) != tc.released || (err == nil) != (tc.released == 1) || (len(stopCallIDs(e)) == 0) != tc.confirmed {
				t.Fatalf("stopped=%d calls=%v err=%v", len(stopped), stopCallIDs(e), err)
			}
		})
	}
}
