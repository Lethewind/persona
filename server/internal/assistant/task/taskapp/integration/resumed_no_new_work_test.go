package integration_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func setupBackdatedResumedTask(t *testing.T, createdAt time.Time) (*db.DB, string, string) {
	t.Helper()
	database, dsn := openIsolatedManagerDBWithURL(t)
	ctx := t.Context()
	if err := database.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "main0001", "done_delay_ms": 1}); err != nil {
		t.Fatal(err)
	}
	base := newSettleIntegrationHub(t, `{"verdict":"done","reason":"done"}`)
	hub := &reopenDeadlockHub{settleIntegrationHub: base}
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	s := assistant.New(assistant.Options{
		Hub: hub, Devices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: base},
		Store: func() assistant.Store { return database }, Logf: safeTestLogf(t),
	})
	todoID, sid := startPlannedReopenTask(t, s, "Fix supervision state machine", nil)
	s.Close()

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if tag, err := conn.Exec(ctx, `UPDATE todos SET created_at = $2 WHERE id = $1`, todoID, createdAt); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("backdate todo created_at: tag=%v err=%v", tag, err)
	}
	return database, todoID, sid
}

func closedAgyItems(at time.Time, turnKey, reply string) []proto.Item {
	return []proto.Item{
		{ID: "u-" + turnKey, Role: "user", Kind: proto.KindText, Text: "Upgrade session domain", TS: at.Add(-2 * time.Second)},
		{ID: "a-" + turnKey, Role: "assistant", Kind: proto.KindText, Text: reply, TS: at.Add(-time.Second)},
		{
			ID: turnKey + "#turn_duration", Role: "system", Kind: "turn_duration", TS: at,
			TurnDuration: &proto.TurnDuration{DurationMS: 1000, Source: "agy_turn_end", ParentUUID: "a-" + turnKey, UserItemID: "u-" + turnKey},
		},
	}
}

type stuckResumedSeedOpts struct {
	releaseWorker   bool
	ledgerMode      string // "matched", "none", "unnamed", "old_failed", "new_unjudged", "interrupted_resumed"
	seedRoundBase   bool
	aliased         bool
	followedAfter   bool
	trailingCompact bool
	noJudgeModel    bool
	judgeFails      bool
	secondAgent     bool
	secondWorking   bool
	secondNewRound  bool
	agentWorking    bool
	openTurn        bool
	interruptedTurn bool
	newClosedRound  bool
	clockSkewNewKey bool
	offlineMachine  bool
	missingSession  bool
	unreadableItems bool
	userCheck       bool
}

func seedStuckResumedDeployTask(t *testing.T, opts stuckResumedSeedOpts) (*assistant.Service, *reopenDeadlockHub, *db.DB, string, string, string) {
	t.Helper()
	ctx := t.Context()
	tDone := time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Second)
	tReview := tDone.Add(2*time.Minute + 17*time.Second)
	tResumed := tDone.Add(11*time.Minute + 57*time.Second).Add(305049 * time.Microsecond)
	tToday := time.Now().UTC().Truncate(time.Second)
	database, todoID, sid := setupBackdatedResumedTask(t, tDone.Add(-11*time.Minute))

	if _, err := database.LinkTodoAgent(ctx, todoID, "box", sid, "Upgrade Session Domain To 2.1.353", "/code/app", "agy", "", tDone.Add(-10*time.Minute)); err != nil {
		t.Fatalf("backdate primary agent link: %v", err)
	}
	if opts.releaseWorker {
		if err := database.ReleaseTodoAgent(ctx, todoID, "box", sid, tResumed.Add(4*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	secondSID := "wrk-peer-0002"
	if opts.secondAgent {
		if _, err := database.LinkTodoAgent(ctx, todoID, "box", secondSID, "Helper worker", "/code/app", "claude", "", tDone.Add(-10*time.Minute)); err != nil {
			t.Fatalf("link second agent: %v", err)
		}
	}

	reviewsRaw, _ := json.Marshal([]map[string]any{{
		"at":         tReview,
		"verdict":    "parked",
		"reason":     "Waiting for deployment",
		"waiting_on": "external_event",
		"checks":     acceptChecks(),
		"evidence": map[string]any{
			"kind": "external_event", "target": "local_hub", "wake": "deployed",
			"deploy_contains": map[string]any{
				"environment": "local_hub", "repository": "nwverse/persona",
				"commit": "a1d9380ceabb388827c52b11a217bb785a1bfafe",
			},
		},
		"deploy_observation": map[string]any{
			"checked_at": tToday, "build": "a1d9380ceabb388827c52b11a217bb785a1bfafe", "pending_since": tToday,
		},
	}})
	rows, err := database.ListTodoSupervision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TodoID == todoID {
			r.State = "pending_review"
			r.ResumedAt = &tResumed
			r.PendingSince = &tToday
			fAt := tReview
			if opts.followedAfter {
				fAt = tResumed.Add(200 * time.Millisecond)
			}
			r.FollowedUpAt = &fAt
			r.Reviews = reviewsRaw
			r.UpdatedAt = tToday
			if err := database.PutTodoSupervision(ctx, r); err != nil {
				t.Fatalf("seed supervision: %v", err)
			}
		}
	}

	if err := database.PutSetting(ctx, db.TodoStagesKey, map[string]any{
		todoID: map[string]any{
			"stage": "merge",
			"delivery": map[string]any{
				"state": "merged",
				"at":    tDone.Add(time.Minute),
			},
			"check": map[string]any{
				"verdict":    "",
				"at":         tToday,
				"work_since": time.Time{},
				"delivery_verification": assistantwire.DeliveryVerification{
					SchemaVersion: assistantwire.DeliveryVerificationSchemaVersion,
					CheckedAt:     tToday,
				},
			},
		},
	}); err != nil {
		t.Fatalf("seed todo_stages: %v", err)
	}

	turnKey := "turn-1131#turn_duration"
	roundsDoc := map[string]any{}
	if opts.seedRoundBase {
		roundsDoc[todoID] = map[string]any{
			"links": []map[string]any{{
				"machine": "box", "session": sid, "end": turnKey, "at": tReview.Add(time.Second),
			}},
		}
	}
	if err := database.PutSetting(ctx, "assistant.task_rounds", roundsDoc); err != nil {
		t.Fatalf("seed task_rounds: %v", err)
	}
	switch opts.ledgerMode {
	case "matched":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{
				todoID: map[string]any{
					"machine": "box", "session": sid, "key": turnKey, "rev": 20,
					"seen": tDone, "state": "done", "work": tDone.Add(-5 * time.Minute), "at": tDone,
					"judged": map[string]any{
						"check": map[string]any{"verdict": "done", "reason": "done"},
						"at":    tDone.Add(5 * time.Second),
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	case "unnamed":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{
				todoID: map[string]any{
					"machine": "box", "session": sid, "key": "", "open": "u-turn-1131", "rev": 20,
					"seen": tDone, "state": "done", "work": tDone.Add(-5 * time.Minute), "at": tDone,
					"judged": map[string]any{
						"check": map[string]any{"verdict": "done", "reason": "done"},
						"at":    tDone.Add(5 * time.Second),
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	case "old_failed":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{
				todoID: map[string]any{
					"machine": "box", "session": sid, "key": turnKey, "rev": 20,
					"seen": tDone, "state": "done", "work": tDone.Add(-5 * time.Minute), "at": tDone,
					"judge_failures": 1,
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	case "new_unjudged":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{
				todoID: map[string]any{
					"machine": "box", "session": sid, "key": "turn-new#turn_duration", "rev": 25,
					"seen": tResumed.Add(time.Minute), "state": "done", "work": tResumed, "at": tResumed.Add(time.Minute),
					"judge_failures": 1,
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	case "interrupted_resumed":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{
				todoID: map[string]any{
					"machine": "box", "session": sid, "key": "turn-abort#1", "rev": 25,
					"seen": tResumed.Add(time.Minute), "state": "interrupted", "work": tResumed, "at": tResumed.Add(time.Minute),
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	case "none":
		if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
			"since": tDone.Add(-time.Hour),
			"turns": map[string]any{},
		}); err != nil {
			t.Fatal(err)
		}
	}

	hub2 := &reopenDeadlockHub{
		settleIntegrationHub: newSettleIntegrationHub(t, `{"verdict":"done","reason":"done"}`),
		failItems:            opts.unreadableItems || opts.missingSession,
	}
	if opts.noJudgeModel {
		hub2.setNoJudgeModel()
	}
	if opts.judgeFails {
		hub2.setJudge("", true)
	}
	hub2.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})

	items := closedAgyItems(tDone, "turn-1131", "Upgrade Session Domain To 2.1.353 complete.")
	if opts.trailingCompact {
		items = append(items, proto.Item{
			ID: "compact-1", Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice, TS: tResumed,
		})
	}
	if opts.openTurn {
		items = append(items, proto.Item{
			ID: "u-open", Role: "user", Kind: proto.KindText, Text: "Please check one more file", TS: tResumed.Add(time.Second),
		})
	}
	if opts.interruptedTurn {
		items = []proto.Item{
			{ID: "u-int", Role: "user", Kind: proto.KindText, Text: "Follow up", TS: tResumed.Add(time.Second)},
			{ID: "a-int", Role: "assistant", Kind: proto.KindText, Text: "Starting...", TS: tResumed.Add(2 * time.Second)},
			{ID: "turn-abort#1", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: tResumed.Add(3 * time.Second)},
		}
	}
	if opts.newClosedRound {
		items = closedAgyItems(tResumed.Add(time.Minute), "turn-new", "Finished follow-up round.")
	}
	if opts.clockSkewNewKey {
		items = closedAgyItems(tResumed.Add(-500*time.Millisecond), "turn-new-skew", "Finished follow-up round on slower clock.")
	}

	listedSID := sid
	if opts.aliased {
		listedSID = "agy-canonical-conv-1"
	}
	hub2.setItems(sid, items...)
	hub2.setItems(listedSID, items...)

	status, state := proto.StatusDone, proto.StateUnread
	if opts.agentWorking {
		status, state = proto.StatusWorking, proto.StateWorking
	}
	row := proto.Session{
		SessionID: listedSID, MachineID: "box", Agent: "agy",
		Title:  "Upgrade Session Domain To 2.1.353",
		Status: status, State: state, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		UpdatedAt:    tDone, Rev: 20,
	}
	if opts.aliased {
		row.SetAliases([]string{sid})
	}

	var boxRows []proto.Session
	if !opts.missingSession {
		boxRows = append(boxRows, row)
	}
	if opts.secondAgent {
		peerItems := closedClaudeItems(tDone.Add(-time.Minute), "turn-peer-1", "Helper work finished.")
		peerStatus, peerState := proto.StatusIdle, proto.StateIdle
		if opts.secondWorking {
			peerStatus, peerState = proto.StatusWorking, proto.StateWorking
		}
		if opts.secondNewRound {
			peerItems = closedClaudeItems(tResumed.Add(time.Minute), "turn-peer-2", "Helper new round.")
		}
		hub2.setItems(secondSID, peerItems...)
		boxRows = append(boxRows, proto.Session{
			SessionID: secondSID, MachineID: "box", Agent: "claude",
			Title: "Helper worker", Status: peerStatus, State: peerState, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
			UpdatedAt:    tDone.Add(-time.Minute), Rev: 12,
		})
	}
	if opts.offlineMachine {
		hub2.setMachineErr("box", errors.New("machine offline"))
	} else {
		hub2.setSessions("box", boxRows...)
	}

	devs2 := &reopenDeadlockDevices{
		settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub2.settleIntegrationHub},
		hub2:                     hub2,
	}
	s2 := assistant.New(assistant.Options{
		Hub: hub2, Devices: devs2, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t),
	})
	t.Cleanup(s2.Close)
	return s2, hub2, database, todoID, sid, listedSID
}

// Verifies that pre-existing stuck tasks whose agents have all stopped and whose resumed round
// provably had no new work become unblocked in task_get and closable via task_review(accepted)
// after an upgrade without editing the database or running redundant judge calls.
func TestResumedNoNewWorkAcceptsAfterUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts stuckResumedSeedOpts
	}{
		{
			name: "matched_ledger_unread_finished",
			opts: stuckResumedSeedOpts{ledgerMode: "matched"},
		},
		{
			name: "aliased_session_unread_finished",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", aliased: true},
		},
		{
			name: "unnamed_ledger_zero_work_since",
			opts: stuckResumedSeedOpts{ledgerMode: "unnamed", judgeFails: true},
		},
		{
			name: "prior_review_after_old_failed_judge",
			opts: stuckResumedSeedOpts{ledgerMode: "old_failed", judgeFails: true},
		},
		{
			name: "trailing_compaction_notice_at_resumed_at",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", trailingCompact: true},
		},
		{
			name: "multi_agent_all_stopped_no_new_work",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", secondAgent: true},
		},
		{
			name: "user_check_acceptance_clears_resumed_at",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", aliased: true, userCheck: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, _, todoID, _, _ := seedStuckResumedDeployTask(t, tc.opts)

			view, err := runToolOn(t, s, "server", "main0001", "task_get", map[string]any{"id": todoID})
			if err != nil {
				t.Fatalf("task_get: %v", err)
			}
			if strings.Contains(view, "new_round_pending") {
				t.Fatalf("task_get must not report new_round_pending when stopped agents had no new work: %s", view)
			}
			if readReopenTodo(t, s, todoID).Supervision.ResumedAt == nil {
				t.Fatal("task_get must not mutate persisted resumed_at before explicit review")
			}

			beforeJudge := hub.judgeCalls.Load()
			res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "user_check": tc.opts.userCheck,
				"note": "Deployment observed and verified", "checks": acceptChecks(),
			})
			if err != nil {
				t.Fatalf("task_review(accepted) failed: %v (%s)", err, res)
			}
			if got := hub.judgeCalls.Load() - beforeJudge; got != 0 {
				t.Fatalf("expected 0 redundant judge calls for no-new-work accept, got %d", got)
			}
			final := readReopenTodo(t, s, todoID)
			if final.Supervision == nil || final.Supervision.ResumedAt != nil {
				t.Fatalf("resumed_at must be cleared on accept: %+v", final.Supervision)
			}
			if (final.DoneAt == nil) != tc.opts.userCheck {
				t.Fatalf("unexpected done_at=%v for user_check=%v (sup=%+v)", final.DoneAt, tc.opts.userCheck, final.Supervision)
			}
		})
	}
}

// Verifies that acceptance remains refused (and task_get stays blocked on new_round_pending) when
// an agent is working, a real new round is waiting to be judged or open, the latest round was
// interrupted, a follow-up send was delivered after resumed_at, or session evidence cannot be read.
func TestResumedNoNewWorkStillRefusesUnsafeCases(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts stuckResumedSeedOpts
	}{
		{
			name: "agent_working",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", agentWorking: true},
		},
		{
			name: "real_new_round_waiting_to_be_judged",
			opts: stuckResumedSeedOpts{ledgerMode: "new_unjudged", newClosedRound: true, judgeFails: true},
		},
		{
			name: "real_new_round_open_turn",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", openTurn: true},
		},
		{
			name: "real_new_round_clock_skew_different_key",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", clockSkewNewKey: true, judgeFails: true},
		},
		{
			name: "latest_round_interrupted_transcript",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", interruptedTurn: true},
		},
		{
			name: "latest_round_interrupted_ledger",
			opts: stuckResumedSeedOpts{ledgerMode: "interrupted_resumed", interruptedTurn: true},
		},
		{
			name: "computer_offline",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", offlineMachine: true},
		},
		{
			name: "session_missing",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", missingSession: true},
		},
		{
			name: "transcript_unreadable",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", unreadableItems: true},
		},
		{
			name: "multi_agent_second_working",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", secondAgent: true, secondWorking: true},
		},
		{
			name: "multi_agent_second_new_round_unjudged",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", secondAgent: true, secondNewRound: true, judgeFails: true},
		},
		{
			name: "no_ledger_with_round_base_judge_unavailable",
			opts: stuckResumedSeedOpts{ledgerMode: "none", seedRoundBase: true, aliased: true, judgeFails: true},
		},
		{
			name: "delivered_send_after_resumed_at",
			opts: stuckResumedSeedOpts{ledgerMode: "matched", followedAfter: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _, todoID, _, _ := seedStuckResumedDeployTask(t, tc.opts)

			view, err := runToolOn(t, s, "server", "main0001", "task_get", map[string]any{"id": todoID})
			if err != nil {
				t.Fatalf("task_get: %v", err)
			}
			if !strings.Contains(view, "new_round_pending") {
				t.Fatalf("task_get must keep new_round_pending for %s: %s", tc.name, view)
			}

			res, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "Should be refused", "checks": acceptChecks(),
			})
			if err == nil || !strings.Contains(err.Error(), "new round of work") {
				t.Fatalf("expected refusal for %s, got res=%q err=%v", tc.name, res, err)
			}
			cur := readReopenTodo(t, s, todoID)
			if cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
				t.Fatalf("refused accept for %s must keep task open and resumed_at set: done_at=%v sup=%+v", tc.name, cur.DoneAt, cur.Supervision)
			}
		})
	}
}

// Verifies that leader-supervised tasks also accept when stopped workers provably had no new work
// in a resumed round.
func TestResumedNoNewWorkLeaderReviewAccepts(t *testing.T) {
	ctx := t.Context()
	st := openIsolatedManagerDB(t)
	hub := &reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, `{"verdict":"done","reason":"worker done"}`)}
	now := time.Now().UTC()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "main0001",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	const leadSID = "lead-nw-01"
	hub.setSessions("box", proto.Session{
		SessionID: leadSID, MachineID: "box", Agent: "claude", Title: "Lead feature",
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", PaneID: "%1", UpdatedAt: now,
	})
	devs := &reopenDeadlockDevices{
		settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub},
		hub2:                     hub,
	}
	s := assistant.New(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
	t.Cleanup(s.Close)

	if res, err := runToolOn(t, s, "server", "main0001", "agent_supervise", map[string]any{
		"machine": "box", "session_id": leadSID, "role": "leader", "done_when": []string{"feature complete"},
	}); err != nil {
		t.Fatalf("agent_supervise leader: %v (%s)", err, res)
	}
	if res, err := runAgentToolOn(t, s, "box", leadSID, "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title": "Worker step", "role": "worker",
			"goal": "Implement helper", "prompt": "Implement helper", "done_when": []string{"tests pass"},
		}},
	}); err != nil {
		t.Fatalf("worker task_plan: %v (%s)", err, res)
	}
	var workerTodo staleTodoDetail
	waitUntil(t, "leader worker todo linked", func() bool {
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			return false
		}
		var list struct{ Todos []staleTodoDetail }
		if json.Unmarshal(body, &list) != nil {
			return false
		}
		for _, td := range list.Todos {
			if td.Title == "Worker step" && len(td.Agents) > 0 {
				workerTodo = td
				return true
			}
		}
		return false
	})
	workerSID := workerTodo.Agents[0].SessionID
	tDone := now.Add(-2 * time.Hour).Truncate(time.Second)
	tReview := tDone.Add(2 * time.Minute)
	tResumed := tDone.Add(10 * time.Minute)

	// Seed prior review, resumed_at, and closed pre-resumed turn, then restart cleanly.
	s.Close()
	if _, err := st.LinkTodoAgent(ctx, workerTodo.ID, "box", workerSID, "Worker step", "/code/app", "agy", "", tDone.Add(-10*time.Minute)); err != nil {
		t.Fatalf("backdate leader worker link: %v", err)
	}
	reviewsRaw, _ := json.Marshal([]map[string]any{{
		"at": tReview, "verdict": "parked", "reason": "Waiting for deploy", "waiting_on": "external_event", "checks": acceptChecks(),
	}})
	rows, err := st.ListTodoSupervision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TodoID == workerTodo.ID {
			r.State = "pending_review"
			r.ResumedAt = &tResumed
			r.FollowedUpAt = &tReview
			r.Reviews = reviewsRaw
			r.UpdatedAt = now
			if err := st.PutTodoSupervision(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := st.PutSetting(ctx, "assistant.task_turns", map[string]any{
		"since": tDone.Add(-time.Hour),
		"turns": map[string]any{
			workerTodo.ID: map[string]any{
				"machine": "box", "session": workerSID, "key": "turn-lead-w1#turn_duration", "rev": 15,
				"seen": tDone, "state": "done", "work": tDone.Add(-5 * time.Minute), "at": tDone,
				"judged": map[string]any{
					"check": map[string]any{"verdict": "done", "reason": "done"},
					"at":    tDone.Add(5 * time.Second),
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	hub.setItems(workerSID, closedAgyItems(tDone, "turn-lead-w1", "Worker done.")...)
	hub.setSessions("box",
		proto.Session{SessionID: leadSID, MachineID: "box", Agent: "claude", Title: "Lead feature",
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app", PaneID: "%1", UpdatedAt: now},
		proto.Session{SessionID: workerSID, MachineID: "box", Agent: "agy", Title: "Worker step",
			Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tDone, Rev: 15},
	)
	s2 := assistant.New(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
	t.Cleanup(s2.Close)

	beforeJudge := hub.judgeCalls.Load()
	if res, err := runAgentToolOn(t, s2, "box", leadSID, "task_review", map[string]any{
		"todo_id": workerTodo.ID, "verdict": "accepted", "note": "Verified", "checks": acceptChecks(),
	}); err != nil {
		t.Fatalf("leader task_review(accepted) failed: %v (%s)", err, res)
	}
	if got := hub.judgeCalls.Load() - beforeJudge; got != 0 {
		t.Fatalf("expected 0 redundant judge calls for leader accept, got %d", got)
	}
	if cur := readStaleTodo(t, s2, workerTodo.ID); cur.DoneAt == nil || cur.Supervision.ResumedAt != nil {
		t.Fatalf("leader accept did not close todo and clear resumed_at: done_at=%v sup=%+v", cur.DoneAt, cur.Supervision)
	}
}

// Verifies that machine-written and agent-written review records (closeout park, todo_wait,
// system timed_out, agent-recorded watch, wait_until, todo_handoff, outbound commitment
// escalation, and automatic code-review rework) never act as a prior judgment boundary over an
// unjudged work turn, while an explicit supervisor review still does.
func TestResumedNoNewWorkRejectsMachineWrittenReviews(t *testing.T) {
	base := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	tRework := base.Add(5 * time.Minute)
	tWorkStart := base.Add(6 * time.Minute)
	tWorkEnd := base.Add(30 * time.Minute)
	tAutoReview := base.Add(31 * time.Minute)
	tResumed := base.Add(60 * time.Minute)

	parkEv := func(recordedBy string) map[string]any {
		ev := map[string]any{"kind": "external_event", "target": "release", "wake": "released", "next_actor": "external"}
		if recordedBy != "" {
			ev["recorded_by"] = recordedBy
		}
		return ev
	}

	for _, tc := range []struct {
		name       string
		review     map[string]any
		withLedger bool
		wantAccept bool
	}{
		{
			name: "closeout_park_with_failed_judge",
			review: map[string]any{
				"at": tAutoReview, "verdict": "parked", "by": "closeout",
				"reason": "waiting", "waiting_on": "external_event", "parks": 1,
				"evidence": parkEv(""), "automatic": map[string]any{"dependency": "dep", "turn": "turn-2", "count": 1, "first_at": tAutoReview},
			},
			withLedger: true, wantAccept: false,
		},
		{
			name: "closeout_park_without_ledger",
			review: map[string]any{
				"at": tAutoReview, "verdict": "parked", "by": "closeout",
				"reason": "waiting", "waiting_on": "external_event", "parks": 1,
				"evidence": parkEv(""), "automatic": map[string]any{"dependency": "dep", "turn": "turn-2", "count": 1, "first_at": tAutoReview},
			},
			withLedger: false, wantAccept: false,
		},
		{
			name: "todo_wait_park",
			review: map[string]any{
				"at": tAutoReview, "verdict": "parked", "by": "todo_wait",
				"reason": "waiting", "waiting_on": "external_event", "parks": 1, "evidence": parkEv(""),
			},
			withLedger: true, wantAccept: false,
		},
		{
			name: "system_timed_out",
			review: map[string]any{
				"at": tAutoReview, "verdict": "timed_out", "by": "system",
			},
			withLedger: true, wantAccept: false,
		},
		{
			name: "agent_self_watch",
			review: map[string]any{
				"at": tAutoReview, "verdict": "parked",
				"reason": "waiting", "waiting_on": "external_event", "parks": 1, "evidence": parkEv("agent:wrk-1"),
			},
			withLedger: true, wantAccept: false,
		},
		{
			name: "agent_wait_until",
			review: map[string]any{
				"at": tAutoReview, "verdict": "parked",
				"reason": "waiting", "waiting_on": "external_event", "parks": 1, "evidence": parkEv(""),
				"agent_wait": map[string]any{"machine": "box", "session": "wrk-1"},
			},
			withLedger: true, wantAccept: false,
		},
		{
			name: "todo_handoff_park",
			review: map[string]any{
				"at": tAutoReview, "verdict": "parked", "reason": "handoff", "waiting_on": "todo_handoff", "parks": 1,
				"handoff": map[string]any{"id": "ho-1", "round": 1},
			},
			withLedger: true, wantAccept: false,
		},
		{
			name: "outbound_commitment_escalation",
			review: map[string]any{
				"at": tAutoReview, "verdict": "needs_user", "round": 1,
				"outward_previous_state": "rework", "note": "outward-promise:reply-1",
			},
			withLedger: true, wantAccept: false,
		},
		{
			name: "auto_review_rework",
			review: map[string]any{
				"at": tAutoReview, "verdict": "rework", "by": "reviewer", "round": 2, "note": "findings",
			},
			withLedger: true, wantAccept: false,
		},
		{
			name: "supervisor_park_positive_control",
			review: map[string]any{
				"at": tAutoReview, "verdict": "parked",
				"reason": "waiting", "waiting_on": "external_event", "parks": 1, "evidence": parkEv("main0001"),
			},
			withLedger: true, wantAccept: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database, todoID, sid := setupBackdatedResumedTask(t, base.Add(-11*time.Minute))

			if _, err := database.LinkTodoAgent(ctx, todoID, "box", sid, "Worker", "/code/app", "claude", "", base.Add(-10*time.Minute)); err != nil {
				t.Fatal(err)
			}
			reviewsRaw, _ := json.Marshal([]map[string]any{
				{"at": tRework, "verdict": "rework", "round": 1, "note": "fix migration"},
				tc.review,
			})
			rows, err := database.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.TodoID != todoID {
					continue
				}
				r.State = "rework"
				r.ResumedAt = &tResumed
				r.Reviews = reviewsRaw
				r.FollowedUpAt = nil
				r.UpdatedAt = tResumed
				if err := database.PutTodoSupervision(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			if err := database.PutSetting(ctx, "assistant.task_rounds", map[string]any{}); err != nil {
				t.Fatal(err)
			}
			turns := map[string]any{}
			if tc.withLedger {
				turns[todoID] = map[string]any{
					"machine": "box", "session": sid, "key": "turn-2", "rev": 20,
					"seen": tWorkEnd, "state": "done", "work": tWorkStart, "at": tWorkEnd, "judge_failures": 3,
				}
			}
			if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{"since": base.Add(-time.Hour), "turns": turns}); err != nil {
				t.Fatal(err)
			}

			hub2 := &reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}
			hub2.setJudge("", true)
			hub2.setSessions("server", proto.Session{
				SessionID: "main0001", MachineID: "server", Assistant: true,
				Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
			})
			hub2.setItems(sid, closedClaudeItems(tWorkEnd, "turn-2", "Migration updated; tests still failing.")...)
			hub2.setSessions("box", proto.Session{
				SessionID: sid, MachineID: "box", Agent: "claude", Title: "Worker",
				Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tWorkEnd, Rev: 20,
			})
			devs2 := &reopenDeadlockDevices{
				settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub2.settleIntegrationHub},
				hub2:                     hub2,
			}
			s2 := assistant.New(assistant.Options{Hub: hub2, Devices: devs2, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
			t.Cleanup(s2.Close)

			view, err := runToolOn(t, s2, "server", "main0001", "task_get", map[string]any{"id": todoID})
			if err != nil {
				t.Fatalf("task_get: %v", err)
			}
			blocked := strings.Contains(view, "new_round_pending")
			res, rerr := runToolOn(t, s2, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "verified", "checks": acceptChecks(),
			})
			accepted := rerr == nil && readReopenTodo(t, s2, todoID).DoneAt != nil
			if accepted != tc.wantAccept || blocked == accepted {
				t.Fatalf("%s: blocked=%v accepted=%v wantAccept=%v res=%q err=%v", tc.name, blocked, accepted, tc.wantAccept, res, rerr)
			}
		})
	}
}

// Verifies that when a computer's clock runs behind the hub clock, a new unjudged round whose
// transcript timestamps look earlier than the prior review is still refused (and falls back to the
// completion judge when neither ledger nor round base proves it), including when a peer session is
// listed under a canonical alias.
func TestResumedNoNewWorkRejectsSlowComputerClock(t *testing.T) {
	base := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	tReview := base.Add(59 * time.Minute)
	tResumed := base.Add(60 * time.Minute)
	tSkewedEnd := tResumed.Add(4*time.Minute - 10*time.Minute) // 10 minutes behind hub clock
	const peerSID = "wrk-skew-peer-01"

	for _, tc := range []struct {
		name       string
		withPeer   bool
		peerAlias  bool
		withBases  bool
		withLedger bool
		judgeOK    bool
		wantAccept bool
	}{
		{name: "single_10m_no_ledger_no_base_judge_fails", wantAccept: false},
		{name: "single_10m_no_ledger_no_base_judge_succeeds", judgeOK: true, wantAccept: true},
		{name: "peer_10m_no_base", withPeer: true, withLedger: true, wantAccept: false},
		{name: "peer_10m_with_base_listed_under_alias", withPeer: true, peerAlias: true, withBases: true, withLedger: true, wantAccept: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database, todoID, sid := setupBackdatedResumedTask(t, base.Add(-11*time.Minute))

			linked := base.Add(-10 * time.Minute)
			if _, err := database.LinkTodoAgent(ctx, todoID, "box", sid, "Primary", "/code/app", "claude", "", linked); err != nil {
				t.Fatal(err)
			}
			if tc.withPeer {
				if _, err := database.LinkTodoAgent(ctx, todoID, "box", peerSID, "Peer", "/code/app", "claude", "", linked); err != nil {
					t.Fatal(err)
				}
			}
			reviewsRaw, _ := json.Marshal([]map[string]any{
				{"at": tReview, "verdict": "rework", "round": 1, "note": "follow up"},
			})
			rows, err := database.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.TodoID != todoID {
					continue
				}
				r.State = "rework"
				r.ResumedAt = &tResumed
				r.Reviews = reviewsRaw
				r.FollowedUpAt = nil
				r.UpdatedAt = tResumed
				if err := database.PutTodoSupervision(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			roundsDoc := map[string]any{}
			if tc.withBases {
				roundsDoc[todoID] = map[string]any{
					"links": []map[string]any{
						{"machine": "box", "session": sid, "end": "turn-1", "at": tReview.Add(time.Second)},
						{"machine": "box", "session": peerSID, "end": "peer-1", "at": tReview.Add(time.Second)},
					},
				}
			}
			if err := database.PutSetting(ctx, "assistant.task_rounds", roundsDoc); err != nil {
				t.Fatal(err)
			}
			turns := map[string]any{}
			if tc.withLedger {
				turns[todoID] = map[string]any{
					"machine": "box", "session": sid, "key": "turn-1", "rev": 20,
					"seen": base, "state": "done", "work": base.Add(-time.Minute), "at": base,
					"judged": map[string]any{
						"check": map[string]any{"verdict": "not_done", "reason": "needs rework"},
						"at":    base.Add(time.Second),
					},
				}
			}
			if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{"since": base.Add(-time.Hour), "turns": turns}); err != nil {
				t.Fatal(err)
			}

			judgeReply := ""
			if tc.judgeOK {
				judgeReply = `{"verdict":"done","reason":"done"}`
			}
			hub2 := &reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, judgeReply)}
			if !tc.judgeOK {
				hub2.setJudge("", true)
			}
			hub2.setSessions("server", proto.Session{
				SessionID: "main0001", MachineID: "server", Assistant: true,
				Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
			})
			var boxRows []proto.Session
			if tc.withPeer {
				hub2.setItems(sid, closedClaudeItems(base, "turn-1", "Round one.")...)
				boxRows = append(boxRows, proto.Session{
					SessionID: sid, MachineID: "box", Agent: "claude", Title: "Primary",
					Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
					Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: base, Rev: 20,
				})
				peerRow := proto.Session{
					SessionID: peerSID, MachineID: "box", Agent: "claude", Title: "Peer",
					Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
					Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tSkewedEnd, Rev: 30,
				}
				if tc.peerAlias {
					peerRow.SessionID = "canon-skew-peer"
					peerRow.SetAliases([]string{peerSID})
				}
				peerItems := closedClaudeItems(tSkewedEnd, "peer-2", "New rework round done.")
				hub2.setItems(peerSID, peerItems...)
				hub2.setItems(peerRow.SessionID, peerItems...)
				boxRows = append(boxRows, peerRow)
			} else {
				hub2.setItems(sid, closedClaudeItems(tSkewedEnd, "turn-2", "New rework round done.")...)
				boxRows = append(boxRows, proto.Session{
					SessionID: sid, MachineID: "box", Agent: "claude", Title: "Primary",
					Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
					Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tSkewedEnd, Rev: 30,
				})
			}
			hub2.setSessions("box", boxRows...)
			devs2 := &reopenDeadlockDevices{
				settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub2.settleIntegrationHub},
				hub2:                     hub2,
			}
			s2 := assistant.New(assistant.Options{Hub: hub2, Devices: devs2, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
			t.Cleanup(s2.Close)

			view, err := runToolOn(t, s2, "server", "main0001", "task_get", map[string]any{"id": todoID})
			if err != nil {
				t.Fatalf("task_get: %v", err)
			}
			if !strings.Contains(view, "new_round_pending") {
				t.Fatalf("%s: task_get must keep new_round_pending without ledger/round-base proof: %s", tc.name, view)
			}
			res, rerr := runToolOn(t, s2, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "verified", "checks": acceptChecks(),
			})
			accepted := rerr == nil && readReopenTodo(t, s2, todoID).DoneAt != nil
			if accepted != tc.wantAccept {
				t.Fatalf("%s: accepted=%v want=%v res=%q err=%v", tc.name, accepted, tc.wantAccept, res, rerr)
			}
		})
	}
}

// Verifies that an assisting peer agent that never ran (empty readable transcript) or was
// interrupted before resumed_at does not block acceptance once the primary agent's turn is already
// judged, while a peer interrupted at/after resumed_at or carrying an unjudged new round still
// blocks both task_get and task_review(accepted).
func TestResumedNoNewWorkAllowsInactiveOrPriorInterruptedPeer(t *testing.T) {
	base := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	tRework := base.Add(5 * time.Minute)
	tPrimaryEnd := base.Add(30 * time.Minute)
	tPark := base.Add(31 * time.Minute)
	tResumed := base.Add(60 * time.Minute)
	const peerSID = "wrk-helper-peer-01"

	interruptedAt := func(at time.Time) []proto.Item {
		return []proto.Item{
			{ID: "u-p", Role: "user", Kind: proto.KindText, Text: "help", TS: at.Add(-time.Minute)},
			{ID: "a-p", Role: "assistant", Kind: proto.KindText, Text: "on it", TS: at.Add(-30 * time.Second)},
			{ID: "stop-p", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: at},
		}
	}

	for _, tc := range []struct {
		name             string
		peerItems        []proto.Item
		peerAt           time.Time
		releasePeerAfter bool
		wantAccept       bool
	}{
		{name: "peer_never_ran", peerItems: nil, peerAt: base, wantAccept: true},
		{name: "peer_interrupted_before_resumed", peerItems: interruptedAt(base), peerAt: base, wantAccept: true},
		{name: "peer_interrupted_after_resumed", peerItems: interruptedAt(tResumed.Add(time.Minute)), peerAt: tResumed.Add(time.Minute), wantAccept: false},
		{name: "peer_interrupted_and_released_after_resumed", peerItems: interruptedAt(tResumed.Add(time.Minute)), peerAt: tResumed.Add(time.Minute), releasePeerAfter: true, wantAccept: false},
		{name: "peer_unjudged_new_round", peerItems: closedClaudeItems(tResumed.Add(2*time.Minute), "peer-new", "New peer work."), peerAt: base, wantAccept: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, database, todoID, sid := setupReopenDeadlockEnv(t, "")
			ctx := t.Context()
			s.Close()

			linked := base.Add(-10 * time.Minute)
			if _, err := database.LinkTodoAgent(ctx, todoID, "box", sid, "Primary", "/code/app", "claude", "", linked); err != nil {
				t.Fatal(err)
			}
			if _, err := database.LinkTodoAgent(ctx, todoID, "box", peerSID, "Helper", "/code/app", "claude", "", linked); err != nil {
				t.Fatal(err)
			}
			if tc.releasePeerAfter {
				if err := database.ReleaseTodoAgent(ctx, todoID, "box", peerSID, tResumed.Add(2*time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			reviewsRaw, _ := json.Marshal([]map[string]any{
				{"at": tRework, "verdict": "rework", "round": 1},
				{"at": tPark, "verdict": "parked", "reason": "waiting", "waiting_on": "external_event", "parks": 1,
					"evidence": map[string]any{"kind": "external_event", "target": "deploy", "wake": "deployed", "next_actor": "external", "recorded_by": "main0001"}},
			})
			rows, err := database.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.TodoID != todoID {
					continue
				}
				r.State = "pending_review"
				r.ResumedAt = &tResumed
				r.Reviews = reviewsRaw
				r.FollowedUpAt = nil
				r.UpdatedAt = tResumed
				if err := database.PutTodoSupervision(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			if err := database.PutSetting(ctx, "assistant.task_rounds", map[string]any{}); err != nil {
				t.Fatal(err)
			}
			if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
				"since": base.Add(-time.Hour),
				"turns": map[string]any{
					todoID: map[string]any{
						"machine": "box", "session": sid, "key": "turn-2", "rev": 20,
						"seen": tPrimaryEnd, "state": "done", "work": tRework.Add(time.Minute), "at": tPrimaryEnd,
						"judged": map[string]any{
							"check": map[string]any{"verdict": "done", "reason": "done"},
							"at":    tPrimaryEnd.Add(time.Second),
						},
					},
				},
			}); err != nil {
				t.Fatal(err)
			}

			hub2 := &reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}
			hub2.setJudge("", true)
			hub2.setSessions("server", proto.Session{
				SessionID: "main0001", MachineID: "server", Assistant: true,
				Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
			})
			hub2.setItems(sid, closedClaudeItems(tPrimaryEnd, "turn-2", "Primary done.")...)
			hub2.setItems(peerSID, tc.peerItems...)
			hub2.setSessions("box",
				proto.Session{
					SessionID: sid, MachineID: "box", Agent: "claude", Title: "Primary",
					Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
					Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tPrimaryEnd, Rev: 20,
				},
				proto.Session{
					SessionID: peerSID, MachineID: "box", Agent: "claude", Title: "Helper",
					Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
					Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tc.peerAt, Rev: 8,
				},
			)
			devs2 := &reopenDeadlockDevices{
				settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub2.settleIntegrationHub},
				hub2:                     hub2,
			}
			s2 := assistant.New(assistant.Options{Hub: hub2, Devices: devs2, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
			t.Cleanup(s2.Close)

			view, err := runToolOn(t, s2, "server", "main0001", "task_get", map[string]any{"id": todoID})
			if err != nil {
				t.Fatalf("task_get: %v", err)
			}
			blocked := strings.Contains(view, "new_round_pending")
			beforeJudge := hub2.judgeCalls.Load()
			res, rerr := runToolOn(t, s2, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "verified", "checks": acceptChecks(),
			})
			accepted := rerr == nil && readReopenTodo(t, s2, todoID).DoneAt != nil
			if accepted != tc.wantAccept || blocked == accepted {
				t.Fatalf("%s: blocked=%v accepted=%v wantAccept=%v res=%q err=%v", tc.name, blocked, accepted, tc.wantAccept, res, rerr)
			}
			if tc.wantAccept && hub2.judgeCalls.Load() != beforeJudge {
				t.Fatalf("%s: expected 0 judge calls, got %d", tc.name, hub2.judgeCalls.Load()-beforeJudge)
			}
		})
	}
}

// Verifies that an equal round-start baseline (RoundStart.Earlier) read after unjudged work (for
// example after an automatic closeout park, system timeout, overdue outbound commitment, or a late
// baseline read) does not authorize acceptance on its own without a ledger match: both single-agent
// and multi-agent tasks stay refused when completion judgment fails, and fall back to normal
// judgment when the judge service is available.
func TestResumedNoNewWorkRejectsRoundStartReadAfterUnjudgedWork(t *testing.T) {
	base := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	tRework := base.Add(5 * time.Minute)
	tWorkEnd := base.Add(30 * time.Minute)
	tAutoReview := base.Add(31 * time.Minute)
	tResumed := base.Add(60 * time.Minute)
	const peerSID = "wrk-rs-peer-01"

	closeoutRev := map[string]any{
		"at": tAutoReview, "verdict": "parked", "by": "closeout",
		"reason": "waiting", "waiting_on": "external_event", "parks": 1,
		"evidence":  map[string]any{"kind": "external_event", "target": "release", "wake": "released", "next_actor": "external"},
		"automatic": map[string]any{"dependency": "dep", "turn": "turn-2", "count": 1, "first_at": tAutoReview},
	}
	timedOutRev := map[string]any{"at": tAutoReview, "verdict": "timed_out", "by": "system"}
	outboundRev := map[string]any{
		"at": tAutoReview, "verdict": "needs_user", "round": 1,
		"outward_previous_state": "rework", "note": "outward-promise:reply-1",
	}

	for _, tc := range []struct {
		name       string
		withPeer   bool
		autoReview map[string]any
		startAt    time.Time
		judgeOK    bool
		wantAccept bool
	}{
		{name: "single_closeout_no_ledger", autoReview: closeoutRev, startAt: tAutoReview.Add(time.Second)},
		{name: "single_timed_out_no_ledger", autoReview: timedOutRev, startAt: tAutoReview.Add(time.Second)},
		{name: "single_outbound_no_ledger", autoReview: outboundRev, startAt: tAutoReview.Add(time.Second)},
		{name: "single_late_start_read_no_ledger", startAt: tWorkEnd.Add(time.Minute)},
		{name: "single_late_start_read_judge_succeeds", startAt: tWorkEnd.Add(time.Minute), judgeOK: true, wantAccept: true},
		{name: "peer_timed_out", withPeer: true, autoReview: timedOutRev, startAt: tAutoReview.Add(time.Second)},
		{name: "peer_outbound", withPeer: true, autoReview: outboundRev, startAt: tAutoReview.Add(time.Second)},
		{name: "peer_late_start_read", withPeer: true, startAt: tWorkEnd.Add(time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database, todoID, sid := setupBackdatedResumedTask(t, base.Add(-11*time.Minute))
			linked := base.Add(-10 * time.Minute)
			if _, err := database.LinkTodoAgent(ctx, todoID, "box", sid, "Primary", "/code/app", "claude", "", linked); err != nil {
				t.Fatal(err)
			}
			if tc.withPeer {
				if _, err := database.LinkTodoAgent(ctx, todoID, "box", peerSID, "Helper", "/code/app", "claude", "", linked); err != nil {
					t.Fatal(err)
				}
			}

			reviews := []map[string]any{{"at": tRework, "verdict": "rework", "round": 1, "note": "fix migration"}}
			if tc.withPeer {
				reviews = []map[string]any{{
					"at": tRework, "verdict": "parked", "reason": "waiting", "waiting_on": "external_event", "parks": 1,
					"evidence": map[string]any{"kind": "external_event", "target": "deploy", "wake": "deployed", "next_actor": "external", "recorded_by": "main0001"},
				}}
			}
			if tc.autoReview != nil {
				reviews = append(reviews, tc.autoReview)
			}
			reviewsRaw, _ := json.Marshal(reviews)
			rows, err := database.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.TodoID != todoID {
					continue
				}
				r.State = "rework"
				r.ResumedAt = &tResumed
				r.Reviews = reviewsRaw
				r.FollowedUpAt = nil
				r.UpdatedAt = tResumed
				if err := database.PutTodoSupervision(ctx, r); err != nil {
					t.Fatal(err)
				}
			}

			roundLinks := []map[string]any{{"machine": "box", "session": sid, "end": "turn-2", "at": tc.startAt}}
			turns := map[string]any{}
			if tc.withPeer {
				roundLinks = []map[string]any{
					{"machine": "box", "session": sid, "end": "turn-1", "at": tc.startAt},
					{"machine": "box", "session": peerSID, "end": "peer-2", "at": tc.startAt},
				}
				turns[todoID] = map[string]any{
					"machine": "box", "session": sid, "key": "turn-1", "rev": 20,
					"seen": base, "state": "done", "work": base.Add(-time.Minute), "at": base,
					"judged": map[string]any{
						"check": map[string]any{"verdict": "done", "reason": "done"},
						"at":    base.Add(time.Second),
					},
				}
			}
			if err := database.PutSetting(ctx, "assistant.task_rounds", map[string]any{todoID: map[string]any{"links": roundLinks}}); err != nil {
				t.Fatal(err)
			}
			if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{"since": base.Add(-time.Hour), "turns": turns}); err != nil {
				t.Fatal(err)
			}

			judgeReply := ""
			if tc.judgeOK {
				judgeReply = `{"verdict":"done","reason":"done"}`
			}
			hub2 := &reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, judgeReply)}
			if !tc.judgeOK {
				hub2.setJudge("", true)
			}
			hub2.setSessions("server", proto.Session{
				SessionID: "main0001", MachineID: "server", Assistant: true,
				Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
			})
			var boxRows []proto.Session
			if tc.withPeer {
				hub2.setItems(sid, closedClaudeItems(base, "turn-1", "Round one.")...)
				hub2.setItems(peerSID, closedClaudeItems(tWorkEnd, "peer-2", "Helper work: two tests still fail.")...)
				boxRows = []proto.Session{
					{SessionID: sid, MachineID: "box", Agent: "claude", Title: "Primary", Status: proto.StatusDone, State: proto.StateUnread,
						Cwd: "/code/app", Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: base, Rev: 20},
					{SessionID: peerSID, MachineID: "box", Agent: "claude", Title: "Helper", Status: proto.StatusDone, State: proto.StateUnread,
						Cwd: "/code/app", Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tWorkEnd, Rev: 30},
				}
			} else {
				hub2.setItems(sid, closedClaudeItems(tWorkEnd, "turn-2", "Rewrote migration; two tests still fail.")...)
				boxRows = []proto.Session{
					{SessionID: sid, MachineID: "box", Agent: "claude", Title: "Primary", Status: proto.StatusDone, State: proto.StateUnread,
						Cwd: "/code/app", Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tWorkEnd, Rev: 20},
				}
			}
			hub2.setSessions("box", boxRows...)
			devs2 := &reopenDeadlockDevices{
				settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub2.settleIntegrationHub},
				hub2:                     hub2,
			}
			s2 := assistant.New(assistant.Options{Hub: hub2, Devices: devs2, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
			t.Cleanup(s2.Close)

			view, err := runToolOn(t, s2, "server", "main0001", "task_get", map[string]any{"id": todoID})
			if err != nil {
				t.Fatalf("task_get: %v", err)
			}
			if !strings.Contains(view, "new_round_pending") {
				t.Fatalf("%s: task_get must keep new_round_pending when only equal round start exists: %s", tc.name, view)
			}
			res, rerr := runToolOn(t, s2, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "verified", "checks": acceptChecks(),
			})
			accepted := rerr == nil && readReopenTodo(t, s2, todoID).DoneAt != nil
			if accepted != tc.wantAccept {
				t.Fatalf("%s: accepted=%v want=%v res=%q err=%v", tc.name, accepted, tc.wantAccept, res, rerr)
			}
			if tc.wantAccept && hub2.judgeCalls.Load() == 0 {
				t.Fatalf("%s: expected fallback completion judgment, got 0 judge calls", tc.name)
			}
		})
	}
}

// Verifies through the real scheduled-check escalation writer (POST /api/v1/assistant/tasks/{id}/run
// -> FinishScheduledTodo -> raiseScheduledTodo -> toolTaskReview(withScheduledCheck)) that an
// automatic no-progress needs_user review is marked with By=="schedule_check" and never acts as a
// prior judgment boundary over an unjudged work turn — neither with By set nor on pre-upgrade rows
// whose By is empty — while an explicit supervisor needs_user review still acts as a boundary.
func TestResumedNoNewWorkRejectsRealScheduledCheckReview(t *testing.T) {
	for _, tc := range []struct {
		name              string
		stripBy           bool
		supervisorWritten bool
		wantAccept        bool
	}{
		{name: "real_scheduled_check_marked_by", wantAccept: false},
		{name: "real_scheduled_check_legacy_empty_by", stripBy: true, wantAccept: false},
		{name: "explicit_supervisor_needs_user_control", supervisorWritten: true, wantAccept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Second)
			tRework := now.Add(-30 * time.Minute)
			tWorkStart := now.Add(-29 * time.Minute)
			tWorkEnd := now.Add(-10 * time.Minute)
			const schedID = "sched-todo-check-01"
			const checkSID = "sched-check-chat-01"

			database, todoID, sid := setupBackdatedResumedTask(t, now.Add(-3*time.Hour))
			if _, err := database.LinkTodoAgent(ctx, todoID, "box", sid, "Worker", "/code/app", "claude", "", now.Add(-2*time.Hour)); err != nil {
				t.Fatal(err)
			}
			reviewsRaw, _ := json.Marshal([]map[string]any{
				{"at": tRework, "verdict": "rework", "round": 1, "note": "fix backfill"},
			})
			rows, err := database.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.TodoID != todoID {
					continue
				}
				r.State = "rework"
				r.Round = 1
				r.ResumedAt = nil
				r.Reviews = reviewsRaw
				r.FollowedUpAt = nil
				r.UpdatedAt = tRework
				if err := database.PutTodoSupervision(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			if err := database.PutSetting(ctx, "assistant.task_rounds", map[string]any{}); err != nil {
				t.Fatal(err)
			}
			if err := database.PutSetting(ctx, "assistant.task_turns", map[string]any{
				"since": now.Add(-3 * time.Hour),
				"turns": map[string]any{
					todoID: map[string]any{
						"machine": "box", "session": sid, "key": "turn-2", "rev": 20,
						"seen": tWorkEnd, "state": "done", "work": tWorkStart, "at": tWorkEnd, "judge_failures": 3,
					},
				},
			}); err != nil {
				t.Fatal(err)
			}
			if err := database.PutSetting(ctx, "assistant.tasks", []map[string]any{{
				"id": schedID, "title": "Backfill progress check", "prompt": "Check backfill progress",
				"repeat": "interval", "every_minutes": 30, "at": now.Add(time.Hour),
				"enabled": true, "machine_id": "server", "session_id": checkSID,
				"todo_id": todoID, "created_by": "assistant", "notify_target": "main0001",
			}}); err != nil {
				t.Fatal(err)
			}

			hub := &reopenDeadlockHub{settleIntegrationHub: newSettleIntegrationHub(t, "")}
			hub.setJudge("", true)
			var checkRev atomic.Int64
			checkRev.Store(1)
			setServerSessions := func(rev int64, status, state string) {
				hub.setSessions("server",
					proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true,
						Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant"},
					proto.Session{SessionID: checkSID, MachineID: "server", Assistant: true, Title: "Backfill progress check",
						Status: status, State: state, Cwd: "/home/u/.persona/assistant", Rev: rev, UpdatedAt: time.Now().UTC()},
				)
			}
			setServerSessions(1, proto.StatusIdle, proto.StateIdle)
			hub.setItems(sid, closedClaudeItems(tWorkEnd, "turn-2", "Two checks still fail.")...)
			hub.setSessions("box", proto.Session{
				SessionID: sid, MachineID: "box", Agent: "claude", Title: "Worker",
				Status: proto.StatusDone, State: proto.StateUnread, Cwd: "/code/app",
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: tWorkEnd, Rev: 20,
			})
			hub.afterDeviceCall = func(p assistant.DeviceCall) {
				if p.Method != assistantwire.DeviceAssistantSend && p.Method != assistantwire.DeviceSessionSend && p.Method != assistantwire.DeviceSessionSendOnce {
					return
				}
				var args struct {
					SessionID   string `json:"session_id"`
					ClientMsgID string `json:"client_msg_id"`
					Text        string `json:"text"`
					Message     string `json:"message"`
				}
				if json.Unmarshal(p.Params, &args) != nil || args.SessionID != checkSID {
					return
				}
				text := args.Text
				if text == "" {
					text = args.Message
				}
				n := checkRev.Add(1)
				at := time.Now().UTC()
				hub.setItems(checkSID,
					proto.Item{ID: fmt.Sprintf("u-chk-%d", n), ClientMsgID: args.ClientMsgID, Role: "user", Kind: proto.KindText, Text: text, TS: at},
					proto.Item{ID: fmt.Sprintf("a-chk-%d", n), Role: "assistant", Kind: proto.KindText, Text: "Checked: no new progress.", TS: at.Add(time.Millisecond)},
					proto.Item{ID: fmt.Sprintf("chk-end-%d", n), Role: "system", Kind: "turn_duration", TS: at.Add(2 * time.Millisecond),
						TurnDuration: &proto.TurnDuration{DurationMS: 50}},
				)
				setServerSessions(n, proto.StatusDone, proto.StateIdle)
			}

			newSvc := func() *assistant.Service {
				devs := &reopenDeadlockDevices{
					settleIntegrationDevices: &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub},
					hub2:                     hub,
				}
				svc := assistant.New(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
				t.Cleanup(svc.Close)
				return svc
			}
			s := newSvc()

			if tc.supervisorWritten {
				if _, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
					"todo_id": todoID, "verdict": "needs_user", "why_owner": "priority",
					"note":            "Supervisor reviewed worker output and asks owner to decide.",
					"reason":          "Should we keep retrying or switch strategy?",
					"prior_decision":  "None recorded",
					"new_context":     "Two checks still fail.",
					"recommend":       "Switch strategy",
					"cost_of_waiting": "Backfill stays delayed",
					"options": []map[string]any{
						{"label": "Switch strategy", "leads_to": "Try alternate query"},
						{"label": "Keep waiting", "leads_to": "Wait another hour"},
					},
					"reversible": false,
				}); err != nil {
					t.Fatalf("supervisor needs_user review: %v", err)
				}
			} else {
				// Run 1 via the real HTTP route establishes the baseline snapshot.
				if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/assistant/tasks/"+schedID+"/run", nil); code != http.StatusOK {
					t.Fatalf("baseline schedule run: %d %s", code, body)
				}
				waitUntil(t, "baseline todo_progress recorded", func() bool {
					var tasks []map[string]any
					ok, err := database.Setting(ctx, "assistant.tasks", &tasks)
					if err != nil || !ok || len(tasks) == 0 {
						return false
					}
					tp, _ := tasks[0]["todo_progress"].(map[string]any)
					as, _ := tp["assessment"].(map[string]any)
					return as["state"] == "baseline"
				})
				s.Close()

				// Advance the persisted baseline to 1 prior no_progress run 2 hours ago (past the 30m floor)
				// while keeping the real snapshot unchanged, then restart and trigger the real 2nd run.
				var tasks []map[string]any
				if _, err := database.Setting(ctx, "assistant.tasks", &tasks); err != nil {
					t.Fatal(err)
				}
				tp := tasks[0]["todo_progress"].(map[string]any)
				tp["no_progress"] = 1
				tp["since"] = now.Add(-2 * time.Hour)
				tp["at"] = now.Add(-90 * time.Minute)
				if snap, ok := tp["snapshot"].(map[string]any); ok {
					snap["at"] = now.Add(-2 * time.Hour)
				}
				if err := database.PutSetting(ctx, "assistant.tasks", tasks); err != nil {
					t.Fatal(err)
				}
				s = newSvc()
				if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/assistant/tasks/"+schedID+"/run", nil); code != http.StatusOK {
					t.Fatalf("second schedule run: %d %s", code, body)
				}
				waitUntil(t, "real scheduled check writes needs_user review", func() bool {
					supRows, err := database.ListTodoSupervision(ctx)
					if err != nil {
						return false
					}
					for _, r := range supRows {
						if r.TodoID != todoID {
							continue
						}
						var revs []map[string]any
						if json.Unmarshal(r.Reviews, &revs) == nil && len(revs) >= 2 && revs[len(revs)-1]["verdict"] == "needs_user" {
							return true
						}
					}
					return false
				})
				// Verify the real writer tagged By=="schedule_check" (and strip it for the legacy subtest).
				supRows, err := database.ListTodoSupervision(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range supRows {
					if r.TodoID != todoID {
						continue
					}
					var revs []map[string]any
					if err := json.Unmarshal(r.Reviews, &revs); err != nil {
						t.Fatal(err)
					}
					last := revs[len(revs)-1]
					if got, _ := last["by"].(string); got != "schedule_check" {
						t.Fatalf("real scheduled check review by = %q, want schedule_check (review=%v)", got, last)
					}
					if tc.stripBy {
						delete(last, "by")
						revs[len(revs)-1] = last
						r.Reviews, _ = json.Marshal(revs)
						if err := database.PutTodoSupervision(ctx, r); err != nil {
							t.Fatal(err)
						}
					}
				}
			}

			// Move resumed_at strictly after the written review (stale start with unchanged transcript) and restart.
			s.Close()
			supRows, err := database.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range supRows {
				if r.TodoID != todoID {
					continue
				}
				var revs []struct {
					At time.Time `json:"at"`
				}
				if err := json.Unmarshal(r.Reviews, &revs); err != nil || len(revs) == 0 {
					t.Fatalf("read written reviews: %v (%s)", err, r.Reviews)
				}
				tResumed := revs[len(revs)-1].At.Add(time.Minute)
				r.State = "rework"
				r.ResumedAt = &tResumed
				r.FollowedUpAt = nil
				r.UpdatedAt = tResumed
				if err := database.PutTodoSupervision(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			s = newSvc()

			view, err := runToolOn(t, s, "server", "main0001", "task_get", map[string]any{"id": todoID})
			if err != nil {
				t.Fatalf("task_get: %v", err)
			}
			blocked := strings.Contains(view, "new_round_pending")
			res, rerr := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": todoID, "verdict": "accepted", "note": "verified", "checks": acceptChecks(),
			})
			accepted := rerr == nil && readReopenTodo(t, s, todoID).DoneAt != nil
			if accepted != tc.wantAccept || blocked == accepted {
				t.Fatalf("%s: blocked=%v accepted=%v wantAccept=%v res=%q err=%v", tc.name, blocked, accepted, tc.wantAccept, res, rerr)
			}
		})
	}
}

func TestResumedSoleWorkerUnlinked(t *testing.T) {
	for _, interrupted := range []bool{true, false} {
		t.Run(fmt.Sprintf("interrupted=%t", interrupted), func(t *testing.T) {
			s, _, _, id, _, _ := seedStuckResumedDeployTask(t, stuckResumedSeedOpts{ledgerMode: "none", interruptedTurn: interrupted, releaseWorker: true})
			_, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{"todo_id": id, "verdict": "accepted", "checks": acceptChecks(), "note": "Verified delivery"})
			cur := readReopenTodo(t, s, id)
			if interrupted {
				if err == nil || cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
					t.Fatalf("interrupted worker unlinked: err=%v done=%v", err, cur.DoneAt)
				}
			} else if err != nil || cur.DoneAt == nil {
				t.Fatalf("clean release: err=%v done=%v", err, cur.DoneAt)
			}
		})
	}
}

func TestStartMissedTurnResumedPark(t *testing.T) {
	// Keep the default digest gather window so the seeded pending_review reminder does not
	// compete with watchTurn/settleTurn for DeviceSessionItems while the test pauses settleTurn's reread.
	s, hub, database, id, sid, _ := seedStuckResumedDeployTask(t, stuckResumedSeedOpts{ledgerMode: "none", newClosedRound: true})
	// The patrol discovers the end on its first read. Park during settlement's reread.
	read, release := make(chan struct{}, 1), make(chan struct{})
	var reads atomic.Int32
	parked := false
	hub.startMu.Lock()
	hub.afterDeviceCall = func(p assistant.DeviceCall) {
		if p.Method != assistantwire.DeviceSessionItems {
			return
		}
		var req struct {
			SessionID string `json:"session_id"`
			Turns     int    `json:"turns"`
		}
		if json.Unmarshal(p.Params, &req) == nil && req.SessionID == sid && req.Turns == 1 && reads.Add(1) == 2 {
			read <- struct{}{}
			select {
			case <-release:
			case <-t.Context().Done():
			}
		}
	}
	hub.startMu.Unlock()
	var ledger struct {
		Turns map[string]struct{ State string }
	}
	ok := runLoopFor(t, s, 8*time.Second, func() bool {
		select {
		case <-read:
			defer close(release)
			parked = true
			if out, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": id, "verdict": "parked", "until": "2h", "reason": "Waiting for upstream deploy", "waiting_on": "external_event",
				"note":     "outward-promise: wait for the upstream deploy",
				"evidence": map[string]any{"kind": "external_event", "target": "Upstream deploy", "wake": "Deploy reaches green", "next_actor": "external", "url": "https://status.example.com/deploy/1"},
			}); err != nil {
				t.Fatalf("park: %v (%s)", err, out)
			}
			return false
		default:
		}
		if _, err := database.Setting(t.Context(), reviewTurnLedgerKey, &ledger); err != nil {
			t.Fatal(err)
		}
		return parked && (ledger.Turns[id].State != "" || hub.judgeCalls.Load() > 0)
	})
	cur := readReopenTodo(t, s, id)
	if !ok || !parked || cur.Supervision.State != "parked" || hub.judgeCalls.Load() != 0 {
		t.Fatalf("patrol finished=%v reads=%d state=%s judgments=%d ledger=%v", ok, reads.Load(), cur.Supervision.State, hub.judgeCalls.Load(), ledger.Turns[id])
	}
}

func TestStartMissedTurnConcurrentParkKeepsParked(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	s, hub, database, id, sid, _ := seedStuckResumedDeployTask(t, stuckResumedSeedOpts{ledgerMode: "none", newClosedRound: true})
	// Trigger park concurrently with patrol settlement without blocking settleTurn, exercising the
	// write-boundary race between startMissedTurn/taskWorks and task_review(verdict=parked).
	startPark := make(chan struct{}, 1)
	var reads atomic.Int32
	hub.startMu.Lock()
	hub.afterDeviceCall = func(p assistant.DeviceCall) {
		if p.Method != assistantwire.DeviceSessionItems {
			return
		}
		var req struct {
			SessionID string `json:"session_id"`
			Turns     int    `json:"turns"`
		}
		if json.Unmarshal(p.Params, &req) == nil && req.SessionID == sid && req.Turns == 1 && reads.Add(1) == 2 {
			select {
			case startPark <- struct{}{}:
			default:
			}
		}
	}
	hub.startMu.Unlock()
	parked := false
	var ledger struct {
		Turns map[string]struct {
			State  string          `json:"state"`
			Judged json.RawMessage `json:"judged"`
		} `json:"turns"`
	}
	ok := runLoopFor(t, s, 8*time.Second, func() bool {
		select {
		case <-startPark:
			args := map[string]any{
				"todo_id": id, "verdict": "parked", "until": "2h", "reason": "Waiting for upstream deploy", "waiting_on": "external_event",
				"note":     "outward-promise: wait for the upstream deploy",
				"evidence": map[string]any{"kind": "external_event", "target": "Upstream deploy", "wake": "Deploy reaches green", "next_actor": "external", "url": "https://status.example.com/deploy/1"},
			}
			out, err := runToolOn(t, s, "server", "main0001", "task_review", args)
			if err != nil && strings.Contains(out+err.Error(), "task changed before parking was recorded") {
				out, err = runToolOn(t, s, "server", "main0001", "task_review", args)
			}
			if err != nil {
				t.Fatalf("park: %v (%s)", err, out)
			}
			parked = true
			return false
		default:
		}
		if _, err := database.Setting(t.Context(), reviewTurnLedgerKey, &ledger); err != nil {
			t.Fatal(err)
		}
		entry := ledger.Turns[id]
		return parked && (entry.State == "before" || len(entry.Judged) > 0 && string(entry.Judged) != "null")
	})
	cur := readReopenTodo(t, s, id)
	if !ok || !parked || cur.Supervision.State != "parked" {
		t.Fatalf("concurrent park finished=%v parked=%v reads=%d state=%s judgments=%d ledger=%+v", ok, parked, reads.Load(), cur.Supervision.State, hub.judgeCalls.Load(), ledger.Turns[id])
	}
}
