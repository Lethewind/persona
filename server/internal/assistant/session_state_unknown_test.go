//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Reproduces the incident where the hub's cached session list lags behind the node:
// the target session is absent from the cached list while running on the node.
// agent_read must probe sessions.exists and report unknown state (warning not to
// restart or close) instead of returning "no agent".
func TestAgentReadStaleHubCacheLiveOnNodeReturnsUnknownNotNoAgent(t *testing.T) {
	const liveID = "agy-22222222-2222-4222-8222-222222222222"
	e := newThreadEnv(t, nil)
	e.sessions("box", proto.Session{
		SessionID: "claude-old-11111111",
		Status:    proto.StatusIdle,
		Cwd:       "/code/app",
	})
	var existsCalls atomic.Int32
	e.f.answerNode(devicewire.MethodSessionsExists, func(_ string, raw json.RawMessage) (any, error) {
		existsCalls.Add(1)
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{"exists": p.SessionID == liveID}, nil
	})

	_, err := e.s.toolAgentRead(context.Background(), "box", liveID, 5, "")
	if err == nil {
		t.Fatal("expected error when session is absent from hub cache while live on node, got nil")
	}
	if existsCalls.Load() == 0 {
		t.Fatalf("expected sessions.exists probe on node when absent from cache; got err=%q", err)
	}
	if !errors.Is(err, errAgentStateUnknown) {
		t.Fatalf("expected errAgentStateUnknown, got %T: %v", err, err)
	}
	low := strings.ToLower(err.Error())
	if strings.Contains(low, "no agent") {
		t.Fatalf("stale cache must not report 'no agent' for a live node session; got: %v", err)
	}
	if !strings.Contains(low, "unknown") || !strings.Contains(low, "do not restart") {
		t.Fatalf("expected unknown-state guidance; got: %v", err)
	}
	// Verify all three supported locales render non-empty distinct guidance.
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, "do not restart"},
		{i18n.ZhHans, "不要据此重开"},
		{i18n.Ja, "再起動"},
	} {
		got := i18n.Localize(err, tc.lang)
		if !strings.Contains(got, tc.want) {
			t.Fatalf("locale %s = %q, want substring %q", tc.lang, got, tc.want)
		}
	}
}

func TestFindAgentThreeStateMatrix(t *testing.T) {
	const targetID = "claude-target-123456"

	t.Run("probe_error_returns_unknown", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		e.sessions("box")
		e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
			return nil, errors.New("sessions.exists: fresh session inventory unavailable")
		})
		_, _, err := e.s.findAgent(context.Background(), "box", targetID)
		if !errors.Is(err, errAgentStateUnknown) {
			t.Fatalf("expected errAgentStateUnknown on probe error, got: %v", err)
		}
	})

	t.Run("sessions_list_error_is_surfaced_not_swallowed", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		e.sessions("box")
		e.f.mu.Lock()
		e.f.sessionsFail = map[string]int{"box": 1}
		e.f.mu.Unlock()
		_, _, err := e.s.findAgent(context.Background(), "box", targetID)
		if !errors.Is(err, errAgentStateUnknown) || !errors.Is(err, apierr.ErrOffline) {
			t.Fatalf("expected list error wrapped in errAgentStateUnknown, got: %v", err)
		}
		for _, tc := range []struct {
			lang i18n.Lang
			want string
		}{
			{i18n.En, "Could not read the session list"},
			{i18n.ZhHans, "无法读取"},
			{i18n.Ja, "取得できませんでした"},
		} {
			if got := i18n.Localize(err, tc.lang); !strings.Contains(got, tc.want) {
				t.Fatalf("locale %s = %q, want %q", tc.lang, got, tc.want)
			}
		}
	})

	t.Run("confirmed_missing_only_when_current_connection_listed_and_node_says_false", func(t *testing.T) {
		ft := newFleetTest(t)
		ft.f.mu.Lock()
		ft.f.sessions["mac"] = nil
		ft.f.mu.Unlock()
		probe := &sessionProbeDevices{fleetDevs: ft.d, supported: true}
		probe.answer = func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"exists":false}`), nil
		}
		ft.s.devs = probe.devs()
		ft.d.setSessions("mac", nil)

		// Listed connection + node says exists:false -> "no agent".
		_, _, err := ft.s.findAgent(context.Background(), "mac", targetID)
		if err == nil || !strings.HasPrefix(err.Error(), "no agent ") || errors.Is(err, errAgentStateUnknown) {
			t.Fatalf("expected 'no agent' for confirmed missing session on listed connection, got: %v", err)
		}
		if probe.calls != 1 {
			t.Fatalf("sessions.exists calls = %d, want 1", probe.calls)
		}

		// Current connection not listed -> unknown, without trusting exists:false.
		ft.d.mu.Lock()
		ft.d.machines["mac"].unlisted = true
		ft.d.mu.Unlock()
		probe.calls = 0
		_, _, err = ft.s.findAgent(context.Background(), "mac", targetID)
		if !errors.Is(err, errAgentStateUnknown) {
			t.Fatalf("expected errAgentStateUnknown when current connection is unlisted, got: %v", err)
		}
		if probe.calls != 0 {
			t.Fatalf("expected 0 sessions.exists calls when connection is unlisted, got %d", probe.calls)
		}
	})

	t.Run("privacy_space_filter_stays_no_agent_without_probing_node", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		e.sessions("box", proto.Session{
			SessionID: targetID,
			Cwd:       "/home/u/health/project",
			Space:     "health",
			Status:    proto.StatusWorking,
		})
		var existsCalls atomic.Int32
		e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
			existsCalls.Add(1)
			return map[string]any{"exists": true}, nil
		})
		_, _, err := e.s.findAgentFor(context.Background(), "server", "conv1", "box", targetID, custody.ActionRead())
		if err == nil || !strings.HasPrefix(err.Error(), "no agent ") || errors.Is(err, errAgentStateUnknown) {
			t.Fatalf("cross-space lookup must return 'no agent', got: %v", err)
		}
		if existsCalls.Load() != 0 {
			t.Fatalf("cross-space lookup must not probe node; got %d calls", existsCalls.Load())
		}
	})
}

func TestSessionStateAndAbsenceSensitiveCallers(t *testing.T) {
	const liveID = "claude-live-55555555"

	t.Run("sessionState_three_states", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		e.sessions("box")

		// Unknown when node says exists:true despite cache miss.
		e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
			return map[string]any{"exists": true}, nil
		})
		if _, p, err := e.s.sessionState(context.Background(), "box", liveID); err != nil || p != sessionPresenceUnknown {
			t.Fatalf("got presence=%v err=%v, want sessionPresenceUnknown", p, err)
		}

		// Confirmed missing when node says exists:false.
		e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
			return map[string]any{"exists": false}, nil
		})
		if _, p, err := e.s.sessionState(context.Background(), "box", liveID); err != nil || p != sessionPresenceMissing {
			t.Fatalf("got presence=%v err=%v, want sessionPresenceMissing", p, err)
		}

		// Present when cached.
		e.sessions("box", proto.Session{SessionID: liveID, Status: proto.StatusWorking})
		if c, p, err := e.s.sessionState(context.Background(), "box", liveID); err != nil || p != sessionPresencePresent || c.SessionID != liveID {
			t.Fatalf("got sess=%+v presence=%v err=%v, want sessionPresencePresent", c, p, err)
		}
	})

	t.Run("interruptLanded_does_not_treat_unknown_as_stopped", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		e.sessions("box") // stale cache misses liveID
		e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
			return map[string]any{"exists": true}, nil
		})
		oldWait, oldEvery := interruptSettleWait, interruptSettleEvery
		interruptSettleWait, interruptSettleEvery = 60*time.Millisecond, 15*time.Millisecond
		t.Cleanup(func() { interruptSettleWait, interruptSettleEvery = oldWait, oldEvery })

		if e.s.interruptLanded(context.Background(), "box", proto.Session{SessionID: liveID}) {
			t.Fatal("interruptLanded returned true when session state was unknown")
		}
	})

	t.Run("resolveBotTarget_reports_unknown_not_not_found", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		e.sessions("box")
		e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
			return map[string]any{"exists": true}, nil
		})
		_, err := e.s.resolveBotTarget(context.Background(), botTarget{Kind: targetAgent, MachineID: "box", SessionID: liveID})
		if err == nil {
			t.Fatal("expected error from resolveBotTarget")
		}
		if strings.Contains(err.Error(), i18n.T(e.s.botLang(context.Background()), "assistant-feishu.agent_not_found", i18n.Args{"id": short(liveID)})) {
			t.Fatalf("resolveBotTarget collapsed unknown state into agent_not_found: %v", err)
		}
	})

	t.Run("todoHasActiveAgent_and_overlap_fail_closed_on_unknown", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		e.sessions("box")
		e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
			return map[string]any{"exists": true}, nil
		})
		todo := Todo{
			ID:     "todo_unknown_active",
			Agents: []TodoAgent{{MachineID: "box", SessionID: liveID}},
		}
		if !e.s.todoHasActiveAgent(context.Background(), todo) {
			t.Fatal("todoHasActiveAgent returned false when linked agent state is unknown")
		}
		if got := e.s.todoOverlapState(context.Background(), todo); got != assistantwire.PlanOverlapTodoStateWorking {
			t.Fatalf("todoOverlapState = %q, want %q", got, assistantwire.PlanOverlapTodoStateWorking)
		}
	})

	t.Run("taskAgentsReached_stays_unreached_on_unknown_unlisted_agent", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		e.sessions("box")
		e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
			return map[string]any{"exists": true}, nil
		})
		todo := Todo{
			ID:     "todo_reach_unknown",
			Agents: []TodoAgent{{MachineID: "box", SessionID: liveID}},
		}
		_, reached := e.s.taskAgentsReached(context.Background(), todo)
		if reached {
			t.Fatal("taskAgentsReached returned reached=true while unlisted active agent exists on node")
		}
	})

	t.Run("assignAgentUnder_returns_unknown_not_not_found", func(t *testing.T) {
		e := newThreadEnv(t, nil)
		e.sessions("box")
		e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
			return map[string]any{"exists": true}, nil
		})
		_, _, err := e.s.assignAgentUnder(context.Background(), "box", liveID, "m1", "Task", true, "")
		if !errors.Is(err, errAgentStateUnknown) || errors.Is(err, errAgentNotFound) {
			t.Fatalf("expected errAgentStateUnknown (not errAgentNotFound), got: %v", err)
		}
	})
}

// Reproduces the continuation incident: a predecessor session is absent from the
// hub's stale cache while still running on its node. stopContinuedTaskAgents must
// refuse with an unknown-state hint and must never call session.stop or session.close.
func TestStopContinuedTaskAgentsRefusesUnknownUnlistedSession(t *testing.T) {
	const liveID = "claude-live-33333333"

	cases := []struct {
		name  string
		setup func(e *todoEnv)
	}{
		{
			name: "sessions_exists_true",
			setup: func(e *todoEnv) {
				e.sessions("server")
				e.f.answerNode(devicewire.MethodSessionsExists, func(_ string, raw json.RawMessage) (any, error) {
					var p struct {
						SessionID string `json:"session_id"`
					}
					_ = json.Unmarshal(raw, &p)
					return map[string]any{"exists": p.SessionID == liveID}, nil
				})
			},
		},
		{
			name: "sessions_exists_error",
			setup: func(e *todoEnv) {
				e.sessions("server")
				e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
					return nil, errors.New("sessions.exists: fresh session inventory unavailable")
				})
			},
		},
		{
			name: "sessions_list_error",
			setup: func(e *todoEnv) {
				e.sessions("server")
				e.f.mu.Lock()
				e.f.sessionsFail = map[string]int{"server": 1}
				e.f.mu.Unlock()
			},
		},
		{
			name: "sessions_exists_timeout",
			setup: func(e *todoEnv) {
				e.sessions("server")
				e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
					return nil, context.DeadlineExceeded
				})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newTodoEnv(t, nil)
			tc.setup(e)
			var stopCalls, closeCalls atomic.Int32
			e.f.answerNode(deviceSessionStop, func(string, json.RawMessage) (any, error) {
				stopCalls.Add(1)
				return map[string]any{"stopped": true}, nil
			})
			e.f.answerNode("session.close", func(string, json.RawMessage) (any, error) {
				closeCalls.Add(1)
				return map[string]any{"ok": true}, nil
			})

			todo := Todo{
				ID:     "todo_live_unknown",
				Agents: []TodoAgent{{MachineID: "server", SessionID: liveID}},
			}
			stopped, err := e.s.stopContinuedTaskAgents(context.Background(), todo)
			if err == nil {
				t.Fatalf("expected unknown-state refusal, got stopped=%+v err=nil", stopped)
			}
			if !errors.Is(err, errAgentStateUnknown) {
				t.Fatalf("expected errAgentStateUnknown, got: %v", err)
			}
			var blocker handoffBlockerError
			if !errors.As(err, &blocker) || blocker.code != "agent_state_unknown" {
				t.Fatalf("expected handoffBlockerError code=agent_state_unknown, got: %T (%v)", err, err)
			}
			if len(stopped) != 0 {
				t.Fatalf("stopped agents = %d, want 0 when predecessor state is unknown", len(stopped))
			}
			if stopCalls.Load() != 0 || closeCalls.Load() != 0 {
				t.Fatalf("expected 0 stop/close calls for unknown-state session, got stop=%d close=%d", stopCalls.Load(), closeCalls.Load())
			}
			for _, loc := range []struct {
				lang i18n.Lang
				want string
			}{
				{i18n.En, "refusing to stop or close"},
				{i18n.ZhHans, "未关闭旧会话"},
				{i18n.Ja, "終了しませんでした"},
			} {
				if got := i18n.Localize(err, loc.lang); !strings.Contains(got, loc.want) {
					t.Fatalf("locale %s = %q, want %q", loc.lang, got, loc.want)
				}
			}
		})
	}
}

func TestTaskPlanContinuesAndManualRetryRefuseWhenAgentStateUnknown(t *testing.T) {
	t.Run("task_plan_continues_refuses_unknown_predecessor", func(t *testing.T) {
		const liveID = "claude-live-77777777"
		e := newThreadEnv(t, nil)
		e.sessions("box") // stale cache missing liveID
		e.f.answerNode(devicewire.MethodSessionsExists, func(string, json.RawMessage) (any, error) {
			return map[string]any{"exists": true}, nil
		})
		var stopCalls, closeCalls atomic.Int32
		e.f.answerNode(deviceSessionStop, func(string, json.RawMessage) (any, error) {
			stopCalls.Add(1)
			return map[string]any{"stopped": true}, nil
		})
		e.f.answerNode("session.close", func(string, json.RawMessage) (any, error) {
			closeCalls.Add(1)
			return map[string]any{"ok": true}, nil
		})
		putTodo(e.s, Todo{
			ID:     "todo_cont_unknown",
			Title:  "Investigate issue",
			Origin: "m1",
			Agents: []TodoAgent{{MachineID: "box", SessionID: liveID}},
		})

		args, _ := json.Marshal(map[string]any{
			"plan_id": "plan_cont_unknown",
			"tasks": []map[string]any{{
				"title":         "Continue task",
				"goal":          "Finish work",
				"machine":       "box",
				"cwd":           "/code/app",
				"prompt":        "Continue from the previous run.",
				"continues":     "todo_cont_unknown",
				"continues_why": "stale cache thought agent disappeared",
			}},
		})
		_, err := e.s.toolTaskPlan(context.Background(), "m1", args)
		if err == nil || !errors.Is(err, errAgentStateUnknown) {
			t.Fatalf("expected task_plan(continues) unknown-state refusal, got: %v", err)
		}
		if stopCalls.Load() != 0 || closeCalls.Load() != 0 || len(e.f.starts) != 0 {
			t.Fatalf("must not stop/close/start on unknown predecessor: stop=%d close=%d starts=%d",
				stopCalls.Load(), closeCalls.Load(), len(e.f.starts))
		}
	})

	t.Run("manual_retry_refuses_unlisted_connection_dedicated_workspace", func(t *testing.T) {
		ft := newFleetTest(t)
		ft.d.mu.Lock()
		ft.d.machines["mac"].unlisted = true
		ft.d.mu.Unlock()
		ft.d.setSessions("mac", nil)

		doneAt := time.Now().UTC().Add(-time.Minute)
		cur := Todo{
			ID:     "todo_retry_unlisted",
			Title:  "Retry worktree task",
			DoneAt: &doneAt,
		}
		task := PlanTask{
			TodoID:    cur.ID,
			Title:     cur.Title,
			Machine:   "mac",
			Cwd:       "/wt/dedicated-branch",
			Workspace: &TaskWorkspace{Mode: workspaceNew},
		}
		_, reconciled, err := ft.s.reconcileBeforeManualRetry(
			context.Background(),
			"plan_retry",
			0,
			cur,
			task,
			Device{ID: "mac", Name: "Mac", Online: true, Reachable: true},
			retryWith{},
		)
		if reconciled {
			t.Fatal("expected reconciled=false when machine list is unlisted")
		}
		var refused retryRefused
		if !errors.As(err, &refused) || !errors.Is(err, errAgentStateUnknown) || strings.Contains(err.Error(), "continues") {
			t.Fatalf("expected retryRefused wrapping errAgentStateUnknown, worded without the tasks tool's field: %T (%v)", err, err)
		}
	})

	t.Run("stopContinuedTaskAgents_refuses_unlisted_current_connection", func(t *testing.T) {
		ft := newFleetTest(t)
		ft.f.mu.Lock()
		ft.f.sessions["mac"] = nil
		ft.f.mu.Unlock()
		probe := &sessionProbeDevices{fleetDevs: ft.d, supported: true}
		probe.answer = func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"exists":false}`), nil
		}
		ft.s.devs = probe.devs()
		ft.d.mu.Lock()
		ft.d.machines["mac"].unlisted = true
		ft.d.mu.Unlock()
		ft.d.setSessions("mac", nil)

		todo := Todo{
			ID:     "todo_unlisted_conn",
			Agents: []TodoAgent{{MachineID: "mac", SessionID: "claude-unlisted-9999"}},
		}
		stopped, err := ft.s.stopContinuedTaskAgents(context.Background(), todo)
		if !errors.Is(err, errAgentStateUnknown) || len(stopped) != 0 {
			t.Fatalf("expected unknown refusal on unlisted connection, got stopped=%v err=%v", stopped, err)
		}
		if got := len(ft.d.callsTo("mac", deviceSessionStop)); got != 0 {
			t.Fatalf("session.stop calls = %d, want 0", got)
		}
		if got := len(ft.d.callsTo("mac", "session.close")); got != 0 {
			t.Fatalf("session.close calls = %d, want 0", got)
		}
		if !probe.NodeAnnounced("mac", nodeproto.SessionExists) {
			t.Fatal("probe should announce SessionExists")
		}
	})
}
