//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func startPromotionHeldSupervision(t testing.TB, s *Service, f *fakeHub, machine, session string) proto.Item {
	t.Helper()
	msg := relayMsg{Tool: superviseTool, Text: "Check the example task.", At: time.Now()}
	_, _, err := s.sendRelay(t.Context(), machine, session, msg)
	requireSupervisionOK(t, err)
	f.mu.Lock()
	defer f.mu.Unlock()
	items := f.sentItems[session]
	failSupervisionIf(t, len(items) == 0, "the fake node did not record the supervision delivery")
	input := items[len(items)-1]
	input.Seq = 1
	delete(f.sentItems, session)
	f.items = []proto.Item{input}
	return input
}

func promotionInternalParkArgs(todoID string) map[string]any {
	until := time.Now().UTC().Add(12 * time.Hour).Format(time.RFC3339Nano)
	return map[string]any{
		"todo_id":    todoID,
		"verdict":    todobook.ReviewParked,
		"reason":     "Our deployment queue is done for tonight; our next step can wait until morning",
		"waiting_on": "date",
		"until":      until,
		"evidence": map[string]any{
			"kind":       "date",
			"next_actor": "internal",
			"target":     "our next deployment batch",
			"wake":       "The supervisor chooses to continue the remaining deployment batch",
		},
	}
}

func promotionExternalParkArgs(todoID string) map[string]any {
	a := promotionInternalParkArgs(todoID)
	a["reason"] = "Wait for the announced release window before publishing"
	e := a["evidence"].(map[string]any)
	e["next_actor"] = "external"
	e["target"] = "the announced release window"
	e["wake"] = "The release window opens"
	e["url"] = "https://example.com/releases/window"
	return a
}

func assertSilentFinishPromoted(t testing.TB, s *Service, session string) {
	t.Helper()
	receipt, err := s.toolSupervisionFinish(t.Context(), session, silentSupervisionFinish)
	failSupervisionIf(t, err != nil || !strings.Contains(receipt, `"downgraded":true`) || !strings.Contains(receipt, `"visibility":"user"`) || strings.Contains(receipt, `"visibility":"silent"`),
		"promoted supervision turn must downgrade silent finish, got %q, %v", receipt, err)
}

func assertSilentFinishAllowed(t testing.TB, s *Service, session string) {
	t.Helper()
	receipt, err := s.toolSupervisionFinish(t.Context(), session, silentSupervisionFinish)
	failSupervisionIf(t, err != nil || !strings.Contains(receipt, `"visibility":"silent"`) || strings.Contains(receipt, `"downgraded":true`),
		"quiet supervision turn must allow silent finish, got %q, %v", receipt, err)
}

func TestParkDelayConsentPromotesSupervision(t *testing.T) {
	ctx := t.Context()
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f, todo := newSupervisedServiceOn(t, st)
	startPromotionHeldSupervision(t, s, f, "server", "conv1")

	raw, _ := json.Marshal(promotionInternalParkArgs(todo.ID))
	res, err := s.runTool(ctx, "server", "conv1", "task_review", raw)
	if err != nil {
		t.Fatalf("task_review(parked -> parkDelayConsent): %v", err)
	}
	if !strings.Contains(res, "was NOT parked") {
		t.Fatalf("expected parkDelayConsent reply, got %q", res)
	}
	if a := askOf(s, todo.ID); a == nil || a.Check != parkDelayCheck {
		t.Fatalf("expected parkDelayCheck ask, got %+v", a)
	}
	if cur := todoNow(s, todo.ID); cur.Supervision == nil || cur.Supervision.State != todobook.ReviewNeedsUser {
		t.Fatalf("expected state=needs_user after parkDelayConsent, got %+v", cur.Supervision)
	}
	assertSilentFinishPromoted(t, s, "conv1")
}

func TestTaskReviewStalledReworkCapEscalationPromotes(t *testing.T) {
	ctx := t.Context()
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f, todo := newSupervisedServiceOn(t, st)

	for range 2 {
		waitsForReview(t, s, f, todo.ID, "still working")
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":     todobook.ReviewRework,
			"rework_kind": reworkRepeatedError,
			"note":        "missing item",
		})
	}
	waitsForReview(t, s, f, todo.ID, "still missing item")
	startPromotionHeldSupervision(t, s, f, "server", "conv1")

	raw, _ := json.Marshal(map[string]any{
		"todo_id":         todo.ID,
		"verdict":         todobook.ReviewRework,
		"rework_kind":     reworkRepeatedError,
		"note":            "still failing",
		"why_owner":       "priority",
		"prior_decision":  "none",
		"new_context":     "two stalled rounds",
		"reason":          "Two stalled rounds still failed; how should we proceed?",
		"recommend":       "Accept as-is",
		"cost_of_waiting": "PR remains open",
		"options": []map[string]string{
			{"label": "Accept as-is", "leads_to": "Close with note"},
			{"label": "Try once more", "leads_to": "Spend another round"},
		},
	})
	if _, err := s.runTool(ctx, "server", "conv1", "task_review", raw); err != nil {
		t.Fatalf("task_review(rework at cap with decision): %v", err)
	}
	if cur := todoNow(s, todo.ID); cur.Supervision == nil || cur.Supervision.State != todobook.ReviewNeedsUser {
		t.Fatalf("expected escalated needs_user state, got %+v", cur.Supervision)
	}
	if askOf(s, todo.ID) == nil {
		t.Fatal("expected owner decision ask after rework-cap escalation")
	}
	assertSilentFinishPromoted(t, s, "conv1")
}

func TestTaskReviewEffectiveUserCheckPromotes(t *testing.T) {
	t.Run("RequireOwnerAcceptance", func(t *testing.T) {
		ctx := t.Context()
		st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
		s, f, todo := newSupervisedServiceOn(t, st)

		waitsForReview(t, s, f, todo.ID, "first pass")
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":     todobook.ReviewRework,
			"rework_kind": reworkSubstantiveNew,
			"note":        "fix test",
		})
		waitsForReview(t, s, f, todo.ID, "fixed")

		reqOwner := true
		setSettings(t, s, func(v *Settings) { v.RequireOwnerAcceptance = &reqOwner })
		if !s.quietInternalAcceptedReview(ctx, todo.ID, false) {
			t.Fatal("precondition failed: expected raw user_check=false to look like a quiet internal review")
		}

		startPromotionHeldSupervision(t, s, f, "server", "conv1")
		raw, _ := json.Marshal(map[string]any{
			"todo_id": todo.ID,
			"verdict": todobook.ReviewAccepted,
			"note":    "Done",
			"checks":  completeReviewChecks(todoNow(s, todo.ID)),
		})
		res, err := s.runTool(ctx, "server", "conv1", "task_review", raw)
		if err != nil {
			t.Fatalf("task_review(accepted with RequireOwnerAcceptance): %v", err)
		}
		if strings.Contains(res, `"background":true`) {
			t.Fatalf("effective user_check review must not be wrapped as background: %q", res)
		}
		cur := todoNow(s, todo.ID)
		if cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.State != todobook.ReviewUserCheck {
			t.Fatalf("expected open user_check task, got done=%v supervision=%+v", cur.DoneAt, cur.Supervision)
		}
		assertSilentFinishPromoted(t, s, "conv1")
	})

	t.Run("pending delivery recheck", func(t *testing.T) {
		ctx := t.Context()
		st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
		s, f, todo := newSupervisedServiceOn(t, st)

		waitsForReview(t, s, f, todo.ID, "first pass")
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":     todobook.ReviewRework,
			"rework_kind": reworkSubstantiveNew,
			"note":        "fix test",
		})
		waitsForReview(t, s, f, todo.ID, "fixed")
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":    todobook.ReviewAccepted,
			"user_check": true,
			"note":       "Please verify",
			"checks":     completeReviewChecks(todoNow(s, todo.ID)),
		})

		cur := todoNow(s, todo.ID)
		currentDelivery, err := s.currentRecheckDelivery(ctx, cur)
		if err != nil {
			t.Fatalf("currentRecheckDelivery: %v", err)
		}
		prevReview := todobook.OwnerDeliveryReview(cur.Supervision)
		if prevReview == nil {
			t.Fatal("expected prior user_check review")
		}
		key := deliveryRecheckKey(prevReview.At, currentDelivery)
		if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
			r := todobook.OwnerDeliveryReview(v)
			r.DeliveryRecheck = &deliveryRecheck{Key: key, At: time.Now().UTC(), Reason: "delivery"}
			return true
		}); err != nil {
			t.Fatalf("updateSupervision(DeliveryRecheck): %v", err)
		}
		if !s.quietInternalAcceptedReview(ctx, todo.ID, false) {
			t.Fatal("precondition failed: expected raw user_check=false to look like a quiet internal review")
		}

		startPromotionHeldSupervision(t, s, f, "server", "conv1")
		raw, _ := json.Marshal(map[string]any{
			"todo_id":             todo.ID,
			"verdict":             todobook.ReviewAccepted,
			"delivery_review_key": key,
			"note":                "Rechecked",
			"checks":              completeReviewChecks(todoNow(s, todo.ID)),
		})
		res, err := s.runTool(ctx, "server", "conv1", "task_review", raw)
		if err != nil {
			t.Fatalf("task_review(accepted recheck): %v", err)
		}
		if strings.Contains(res, `"background":true`) {
			t.Fatalf("effective user_check recheck must not be wrapped as background: %q", res)
		}
		cur = todoNow(s, todo.ID)
		if cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.State != todobook.ReviewUserCheck {
			t.Fatalf("expected open user_check task after recheck, got done=%v supervision=%+v", cur.DoneAt, cur.Supervision)
		}
		assertSilentFinishPromoted(t, s, "conv1")
	})
}

func TestQuietInternalAcceptedReviewAllowsSilentFinish(t *testing.T) {
	ctx := t.Context()
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f, todo := newSupervisedServiceOn(t, st)

	waitsForReview(t, s, f, todo.ID, "first pass")
	reviewTask(t, s, todo.ID, map[string]any{
		"verdict":     todobook.ReviewRework,
		"rework_kind": reworkSubstantiveNew,
		"note":        "fix test",
	})
	waitsForReview(t, s, f, todo.ID, "fixed")

	startPromotionHeldSupervision(t, s, f, "server", "conv1")
	raw, _ := json.Marshal(map[string]any{
		"todo_id": todo.ID,
		"verdict": todobook.ReviewAccepted,
		"note":    "Internal check done",
		"checks":  completeReviewChecks(todoNow(s, todo.ID)),
	})
	res, err := s.runTool(ctx, "server", "conv1", "task_review", raw)
	if err != nil {
		t.Fatalf("task_review(quiet internal accepted): %v", err)
	}
	var body struct {
		Background bool `json:"background"`
	}
	if err := json.Unmarshal([]byte(res), &body); err != nil || !body.Background {
		t.Fatalf("expected background=true JSON response, got %q (err=%v)", res, err)
	}
	assertSilentFinishAllowed(t, s, "conv1")
}

type rapidCleanupTB struct {
	testing.TB
	cleanups []func()
}

func (r *rapidCleanupTB) Cleanup(fn func()) {
	r.cleanups = append(r.cleanups, fn)
}

func (r *rapidCleanupTB) runCleanups() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
}

func TestTaskReviewPromotionRapidProperty(t *testing.T) {
	if quietNoticeDelay != 30*time.Millisecond {
		old := quietNoticeDelay
		quietNoticeDelay = 30 * time.Millisecond
		t.Cleanup(func() { quietNoticeDelay = old })
	}

	rapid.Check(t, func(rt *rapid.T) {
		verdict := rapid.SampledFrom([]string{
			todobook.ReviewRework,
			todobook.ReviewParked,
			todobook.ReviewAccepted,
			todobook.ReviewCancelled,
			todobook.ReviewNeedsUser,
		}).Draw(rt, "verdict")
		requireOwnerAcceptance := rapid.Bool().Draw(rt, "requireOwnerAcceptance")
		rawUserCheck := rapid.Bool().Draw(rt, "rawUserCheck")
		reworkAtCap := rapid.Bool().Draw(rt, "reworkAtCap")
		parkInternal := rapid.Bool().Draw(rt, "parkInternal")
		quietCandidate := rapid.Bool().Draw(rt, "quietCandidate")

		tb := &rapidCleanupTB{TB: t}
		defer tb.runCleanups()

		ctx := t.Context()
		st := &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
		s, f := newQuietServiceWithOpts(tb, st, shortSuperviseTimings, Options{})
		f.setSessions("box", reviewWorker(proto.StatusDone))
		setSettings(tb, s, func(v *Settings) {
			req := requireOwnerAcceptance
			v.RequireOwnerAcceptance = &req
		})

		const planID = "plan-rapid"
		doneWhen := []string{"PR 合并到 master", "浅色 / 深色截图贴进 PR"}
		todo, err := s.createTaskTodo(ctx, "修登录崩溃", "iPad 横屏时登录页崩溃", "conv1", planID, "")
		if err != nil {
			rt.Fatalf("createTaskTodo: %v", err)
		}
		if err := s.superviseTodo(ctx, todo.ID, "conv1", doneWhen, 30); err != nil {
			rt.Fatalf("superviseTodo: %v", err)
		}
		if err := s.linkTodoAgent(ctx, todo.ID, "box", "s1", "Worker", reviewWork, "claude"); err != nil {
			rt.Fatalf("linkTodoAgent: %v", err)
		}
		tasksJSON, _ := json.Marshal([]PlanTask{{
			Machine:       "box",
			Title:         "修登录崩溃",
			Prompt:        "fix",
			Cwd:           reviewWork,
			Role:          "worker",
			TodoID:        todo.ID,
			DoneWhen:      doneWhen,
			ExpectMinutes: 30,
		}})
		if err := st.CreateTaskPlan(ctx, db.TaskPlanRow{
			ID:           planID,
			Conversation: "conv1",
			State:        planStarted,
			Tasks:        tasksJSON,
			CreatedAt:    time.Now().UTC(),
			UpdatedAt:    time.Now().UTC(),
		}); err != nil {
			rt.Fatalf("CreateTaskPlan: %v", err)
		}

		if verdict == todobook.ReviewRework && reworkAtCap {
			if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
				v.State = todobook.ReviewPending
				v.Round = 2
				v.StalledReworkRounds = 2
				v.Reviews = []TaskReview{
					{At: time.Now().UTC(), Verdict: todobook.ReviewRework, ReworkKind: reworkRepeatedError, Round: 1, StalledReworkRounds: 1, Note: "r1"},
					{At: time.Now().UTC(), Verdict: todobook.ReviewRework, ReworkKind: reworkRepeatedError, Round: 2, StalledReworkRounds: 2, Note: "r2"},
				}
				return true
			}); err != nil {
				rt.Fatalf("updateSupervision(reworkAtCap): %v", err)
			}
		} else if quietCandidate {
			if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
				v.State = todobook.ReviewPending
				v.Round = 1
				v.Reviews = []TaskReview{
					{At: time.Now().UTC(), Verdict: todobook.ReviewRework, ReworkKind: reworkSubstantiveNew, Round: 1, StalledReworkRounds: 0, Note: "r1"},
				}
				return true
			}); err != nil {
				rt.Fatalf("updateSupervision(quietCandidate): %v", err)
			}
		}

		startPromotionHeldSupervision(tb, s, f, "server", "conv1")

		var args map[string]any
		switch verdict {
		case todobook.ReviewAccepted:
			args = map[string]any{
				"todo_id":    todo.ID,
				"verdict":    todobook.ReviewAccepted,
				"user_check": rawUserCheck,
				"note":       "Done",
				"checks":     completeReviewChecks(todoNow(s, todo.ID)),
			}
		case todobook.ReviewCancelled:
			args = map[string]any{
				"todo_id": todo.ID,
				"verdict": todobook.ReviewCancelled,
				"note":    "No longer needed",
			}
		case todobook.ReviewParked:
			if parkInternal {
				args = promotionInternalParkArgs(todo.ID)
			} else {
				args = promotionExternalParkArgs(todo.ID)
			}
		case todobook.ReviewNeedsUser:
			args = map[string]any{
				"todo_id":         todo.ID,
				"verdict":         todobook.ReviewNeedsUser,
				"why_owner":       "priority",
				"prior_decision":  "none",
				"new_context":     "new context",
				"reason":          "Should we ship this change?",
				"recommend":       "Ship now",
				"cost_of_waiting": "Release slips",
				"options": []map[string]string{
					{"label": "Ship now", "leads_to": "Deploy immediately"},
					{"label": "Hold", "leads_to": "Wait for next window"},
				},
			}
		case todobook.ReviewRework:
			args = map[string]any{
				"todo_id":     todo.ID,
				"verdict":     todobook.ReviewRework,
				"rework_kind": reworkRepeatedError,
				"note":        "still missing item",
			}
			if reworkAtCap {
				args["why_owner"] = "priority"
				args["prior_decision"] = "none"
				args["new_context"] = "two stalled rounds"
				args["reason"] = "Two stalled rounds still failed; how should we proceed?"
				args["recommend"] = "Accept as-is"
				args["cost_of_waiting"] = "PR remains open"
				args["options"] = []map[string]string{
					{"label": "Accept as-is", "leads_to": "Close with note"},
					{"label": "Try once more", "leads_to": "Spend another round"},
				}
			}
		}

		raw, _ := json.Marshal(args)
		res, err := s.runTool(ctx, "server", "conv1", "task_review", raw)
		if err != nil {
			rt.Fatalf("unexpected task_review error for verdict=%s: %v", verdict, err)
		}

		cur := todoNow(s, todo.ID)
		ask := askOf(s, todo.ID)
		ownerAcceptanceOrDecision := (ask != nil && ask.Outcome == acceptance.OutcomeDecide) ||
			(cur.Supervision != nil && (cur.Supervision.State == todobook.ReviewNeedsUser || cur.Supervision.State == todobook.ReviewUserCheck))
		if ownerAcceptanceOrDecision {
			var body struct {
				Background bool `json:"background"`
			}
			if json.Unmarshal([]byte(res), &body) == nil && body.Background {
				rt.Fatalf("owner acceptance/decision review returned background=true: %q", res)
			}
			receipt, finishErr := s.toolSupervisionFinish(ctx, "conv1", silentSupervisionFinish)
			if finishErr != nil {
				rt.Fatalf("supervision_finish(silent) failed after promoted task_review: %v", finishErr)
			}
			if strings.Contains(receipt, `"visibility":"silent"`) || !strings.Contains(receipt, `"downgraded":true`) {
				rt.Fatalf("owner acceptance/decision review allowed silent finish: %q", receipt)
			}
		}
	})
}
