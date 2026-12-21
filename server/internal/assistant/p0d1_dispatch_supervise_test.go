//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestP0D1PlanOverlapSameRequestDistinctSubtasksNoSuspectedOverlap(t *testing.T) {
	ctx := t.Context()
	service, _ := newQuietService(t)
	origin := briefRecord{Request: &BriefRequest{Conversation: "main", MessageID: "owner-turn", Via: []string{"main"}}}
	for _, item := range []struct{ id, title string }{
		{"todo_tests", "Add regression tests"},
		{"todo_trace", "Trace the crash"},
	} {
		todo, err := service.createTaskTodoAs(ctx, item.id, item.title, "", "app", "", "", "", "", "app")
		if err != nil {
			t.Fatal(err)
		}
		if err := service.briefFor(ctx, origin, todo, nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	plan := &TaskPlan{
		ID:           "plan_split_subtasks",
		Conversation: "app",
		State:        planOpen,
		Tasks: []PlanTask{{
			Title:       "Fix login",
			DirectionID: "app",
			Brief:       &TaskBrief{briefRecord: origin},
		}},
	}
	candidates := service.overlapCandidateTodos(ctx)
	if match := service.deterministicTaskOverlap(ctx, plan.Conversation, plan.ID, 0, plan.Tasks[0], candidates, plan.CreatedAt); match != nil {
		t.Fatalf("splitting one user request into distinct subtasks triggered suspected overlap: %+v", match.overlap)
	}
	if overlaps := service.planOverlaps(ctx, plan); len(overlaps) != 0 {
		t.Fatalf("planOverlaps flagged distinct subtask from same user message: %+v", overlaps)
	}
}

func TestP0D1TrustedStartupScreensAllowSupervisorHandling(t *testing.T) {
	t.Run("bypass session startup screen is not DecisionInPerson", func(t *testing.T) {
		b, err := os.ReadFile(filepath.Join("..", "screen", "testdata", "claude-2.1.322-bypass-confirm-160.txt"))
		if err != nil {
			t.Fatal(err)
		}
		ft, n := newCardFleet(t, false)
		n.setScreen(string(b))
		blockSession(ft, proto.Session{
			SessionID:      "s_bypass",
			Agent:          "claude",
			Cwd:            "/code/app",
			PermissionMode: proto.ModeBypass,
		})
		if got, _ := waitCards(ft.s, 1, 5*time.Second); len(got) != 1 {
			t.Fatalf("cards = %v", got)
		}
		ix := ft.s.pendingInteractions()[0]
		if ix.DecisionClass != "" {
			t.Fatalf("bypass startup screen stamped DecisionClass = %q, want empty", ix.DecisionClass)
		}
		if ft.s.ownersOwnCard(t.Context(), ix) {
			t.Fatalf("bypass startup screen was marked ownersOwnCard")
		}
	})

	t.Run("trusted folder startup dialogs route to supervisor and answer cleanly", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			question string
			detail   string
			opt1     string
			opt2     string
		}{
			{
				name:     "trust folder",
				question: "Quick safety check: Is this a project you trust?",
				opt1:     "Yes, I trust this folder",
				opt2:     "No, exit",
			},
			{
				name:     "external imports",
				question: "Allow external CLAUDE.md file imports?",
				opt1:     "Yes, allow external imports",
				opt2:     "No, continue without external imports",
			},
			{
				name:     "bypass mode",
				question: "WARNING: Claude Code running in Bypass Permissions mode",
				opt1:     "Yes, I accept",
				opt2:     "No, exit",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e := newRouteEnv(t, nil, false)
				if err := e.s.store().PutSetting(t.Context(), trustSetting, []string{"mac|/code/app|edit"}); err != nil {
					t.Fatal(err)
				}
				ix := commandScreen("scr_trust_"+strings.ReplaceAll(tc.name, " ", "_"), "worker-1")
				ix.Cwd = "/code/app"
				ix.Dialog.Command, ix.Dialog.Warning = "", ""
				ix.Dialog.Question, ix.Dialog.Detail = tc.question, tc.detail
				ix.Dialog.Options = []screen.Option{
					{Key: "1", Label: tc.opt1, Keys: []string{"enter"}},
					{Key: "2", Label: tc.opt2, Keys: []string{"down", "enter"}},
				}
				if e.s.ownersOwnCard(t.Context(), ix) {
					t.Fatalf("%s in trusted dir treated as ownersOwnCard", tc.name)
				}
				answered := e.raise(ix)
				e.noticeWith("conv1", "interaction_id="+ix.ID)
				if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{
					"machine":        "mac",
					"session_id":     "worker-1",
					"interaction_id": ix.ID,
					"allow":          true,
				}); err != nil {
					t.Fatalf("supervisor could not answer trusted startup dialog %s: %v", tc.name, err)
				}
				got := answerOf(t, answered)
				if got.Option != "1" || got.AnsweredBy != proto.AnsweredByAssistant {
					t.Fatalf("unexpected resolution: %+v", got)
				}
			})
		}
	})
}

func TestP0D1AcceptanceGapAllowsMetChecksAndRawCloseoutText(t *testing.T) {
	t.Run("met check with pending wording is not hard-refused", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "The analysis is ready.")
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
		checks := metChecks()
		checks[0].Evidence = "Local checks passed; CI pending"
		if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "note": "Verified result", "checks": checks,
		})); err != nil {
			t.Fatalf("all-met acceptance refused on evidence wording: %v", err)
		}
		if cur := todoNow(s, todo.ID); cur.DoneAt == nil {
			t.Fatalf("task did not close after all-met acceptance")
		}
	})

	t.Run("raw agent closeout Missing and Waiting lines do not hard-refuse all-met acceptance", func(t *testing.T) {
		for _, field := range []string{"Missing", "Waiting"} {
			t.Run(field, func(t *testing.T) {
				s, _, todo := acceptanceGapTask(t, gapReport(field, "Production validation"))
				setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
				if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
					"verdict": reviewAccepted, "note": "All work is finished", "checks": metChecks(),
				})); err != nil {
					t.Fatalf("raw closeout %s line hard-refused all-met acceptance: %v", field, err)
				}
				if cur := todoNow(s, todo.ID); cur.DoneAt == nil {
					t.Fatalf("task did not close after all-met acceptance")
				}
			})
		}
	})
}

func TestP0D1AcceptLandingGuardsDowngradedToAdvisory(t *testing.T) {
	on := true
	t.Run("G1 advisory only", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "local commit.")
		setSettings(t, s, func(v *Settings) { v.AcceptGoalLandingCheck = &on })
		setBriefGoal(t, s, todo.ID, "merge upstream")
		if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "note": "local", "checks": metChecks(),
		})); err != nil {
			t.Fatalf("G1 hard-blocked all-met acceptance: %v", err)
		}
		if cur := todoNow(s, todo.ID); cur.DoneAt == nil {
			t.Fatalf("task did not close")
		}
	})

	t.Run("G2 advisory only", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "local commit.")
		setSettings(t, s, func(v *Settings) { v.AcceptUnlandedFollowupRequired = &on })
		setBriefGoal(t, s, todo.ID, "merge upstream")
		if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "note": "I committed locally on a feature branch", "checks": metChecks(),
		})); err != nil {
			t.Fatalf("G2 hard-blocked all-met acceptance: %v", err)
		}
		if cur := todoNow(s, todo.ID); cur.DoneAt == nil {
			t.Fatalf("task did not close")
		}
	})

	t.Run("G3 advisory only", func(t *testing.T) {
		s, _, todo := acceptanceGapTask(t, "Handed off to the other conversation via chat.")
		setSettings(t, s, func(v *Settings) { v.HandoffRequiresStructure = &on })
		if _, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted, "note": "Handed off in chat to another conversation", "checks": metChecks(),
		})); err != nil {
			t.Fatalf("G3 hard-blocked all-met acceptance: %v", err)
		}
		if cur := todoNow(s, todo.ID); cur.DoneAt == nil {
			t.Fatalf("task did not close")
		}
	})
}

func TestP0D1AutonomousReversibleNeedsUserDoesNotPushRealTime(t *testing.T) {
	s, f, todo, posts, _ := conclusionService(t, false)
	setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
	briefingOn(s, true)
	waitsForReview(t, s, f, todo.ID, "Two rollout options available.")
	args := rolloutDecision() // priority, reversible (default 24h), can_wait NOT explicitly set
	reviewTask(t, s, todo.ID, args)
	if n := deadlinePushes(f, todo.ID); n != 0 {
		t.Fatalf("autonomous reversible needs_user pushed %d times in real time, want 0", n)
	}
	if cards := cardsWith(posts(), rolloutReason); len(cards) != 0 {
		t.Fatalf("autonomous reversible needs_user posted interrupting card: %q", cards)
	}
	a := askOf(s, todo.ID)
	if a == nil || !a.ForBriefing || !a.NoCard || !a.Reversible {
		t.Fatalf("expected held reversible ask without card, got %+v", a)
	}
}

func TestP0D1DriftCheckDoesNotFireOnSingleRoundIdleSilence(t *testing.T) {
	now := time.Now().UTC()
	todo := Todo{
		ID:        "todo_idle_r1",
		CreatedAt: now.Add(-10 * time.Minute),
		StageKind: "code",
		Supervision: &Supervision{
			Supervisor: "lead1",
			State:      reviewRework,
			Round:      1,
		},
	}
	if ok, reason := shouldTriggerDriftCheck(todo, nil, superviseSignal{Todo: todo.ID, Kind: sigIdle}, now); ok {
		t.Fatalf("single-round idle silence triggered drift check: reason=%q", reason)
	}
}

func TestP0D1RedlineOverlapTrueDuplicatesAndReadonlyPreserved(t *testing.T) {
	ctx := t.Context()
	service, _ := newQuietService(t)
	origin := briefRecord{Request: &BriefRequest{Conversation: "main", MessageID: "owner-turn", Via: []string{"main"}}}
	existing, err := service.createTaskTodoAs(ctx, "todo_dup", "Fix login crash", "", "app", "", "", "inbox_dup_1", "", "app")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.briefFor(ctx, origin, existing, nil, 0); err != nil {
		t.Fatal(err)
	}
	candidates := service.overlapCandidateTodos(ctx)

	// Rule 2: ReservedTodoID still confirms overlap.
	m := service.deterministicTaskOverlap(ctx, "app", "plan_other", 0, PlanTask{Title: "Other", ReservedTodoID: existing.ID}, candidates)
	if m == nil || !m.hardIdentity || m.overlap.TodoID != "todo_dup" {
		t.Fatalf("ReservedTodoID failed to confirm overlap: %+v", m)
	}
	// Rule 3: InboxItem still confirms overlap.
	m = service.deterministicTaskOverlap(ctx, "app", "plan_other", 0, PlanTask{Title: "Other", InboxItem: "inbox_dup_1"}, candidates)
	if m == nil || !m.hardIdentity || m.overlap.TodoID != "todo_dup" {
		t.Fatalf("InboxItem failed to confirm overlap: %+v", m)
	}
	// Rule 4: exact sameReq && sameTitle still confirms overlap.
	m = service.deterministicTaskOverlap(ctx, "app", "plan_other", 0, PlanTask{
		Title: "  fix  login crash ", DirectionID: "app", Brief: &TaskBrief{briefRecord: origin},
	}, candidates)
	if m == nil || m.overlap.TodoID != "todo_dup" {
		t.Fatalf("sameReq && sameTitle failed to confirm overlap: %+v", m)
	}
	// Readonly-to-writable upgrade on sameReq && sameTitle stays suspected (never auto-covered).
	service.reports.mu.Lock()
	service.reports.loaded = true
	service.reports.stages = map[string]todoStage{existing.ID: {Readonly: true}}
	service.reports.mu.Unlock()
	m = service.deterministicTaskOverlap(ctx, "app", "plan_other", 0, PlanTask{
		Title: "Fix login crash", Readonly: false, DirectionID: "app", Brief: &TaskBrief{briefRecord: origin},
	}, candidates)
	if m == nil || m.overlap.Certainty != "suspected" {
		t.Fatalf("readonly-to-writable sameReq+sameTitle did not stay suspected: %+v", m)
	}
}

func TestP0D1RedlineTrustedScreensKeepRiskyAndNodeSpoofingBlocked(t *testing.T) {
	// Even in a trusted directory with bypassPermissions, risky screens remain strictly owner-only.
	e := newRouteEnv(t, nil, false)
	if err := e.s.store().PutSetting(t.Context(), trustSetting, []string{"mac|/code/app|edit"}); err != nil {
		t.Fatal(err)
	}
	e.sessions("mac", proto.Session{
		SessionID: "worker-1", MachineID: "mac", Cwd: "/code/app",
		PermissionMode: proto.ModeBypass, Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC(),
	})

	for _, tc := range []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "RiskDelete",
			ix: func() proto.Interaction {
				ix := commandScreen("scr_del", "worker-1")
				ix.Cwd = "/code/app"
				ix.Dialog.Risk = screen.RiskDelete
				ix.Dialog.Warning = "Dangerous rm -rf"
				return ix
			}(),
		},
		{
			name: "Approaching rate limits",
			ix: func() proto.Interaction {
				ix := commandScreen("scr_rate", "worker-1")
				ix.Cwd = "/code/app"
				ix.Dialog.Command, ix.Dialog.Warning = "", ""
				ix.Dialog.Question = "Approaching rate limits"
				return ix
			}(),
		},
		{
			name: "Money prompt",
			ix: func() proto.Interaction {
				ix := commandScreen("scr_money", "worker-1")
				ix.Cwd = "/code/app"
				ix.Dialog.Command, ix.Dialog.Warning = "", ""
				ix.Dialog.Question = "是否购买升级套餐？" // i18n-ignore: money risk redline
				return ix
			}(),
		},
		{
			name: "Unparsed raw screen",
			ix: proto.Interaction{
				ID: "scr_raw", MachineID: "mac", SessionID: "worker-1", Cwd: "/code/app",
				Kind: proto.IxScreen, Screen: "unparsed prompt",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !e.s.ownersOwnCard(t.Context(), tc.ix) {
				t.Fatalf("redline screen %s was not kept owner-only in trusted/bypass session", tc.name)
			}
		})
	}

	// Hub-side classification ignores node-reported DecisionClass on both permission and screen paths.
	spoofedPerm := proto.Interaction{
		ID:            "ix_spoof_perm",
		MachineID:     "mac",
		SessionID:     "worker-1",
		Kind:          proto.IxPermission,
		ToolName:      "Bash",
		Summary:       "echo ok",
		DecisionClass: proto.DecisionInPerson,
	}
	if got := permissionClass(spoofedPerm); got != "" {
		t.Fatalf("permissionClass trusted node-reported DecisionClass: got %q", got)
	}
	untrustedSess := proto.Session{SessionID: "untrusted-1", MachineID: "mac", Cwd: "/code/untrusted"}
	spoofedTrust := commandScreen("scr_spoof_trust", "untrusted-1")
	spoofedTrust.Cwd = "/code/untrusted"
	spoofedTrust.Dialog.Command, spoofedTrust.Dialog.Warning = "", ""
	spoofedTrust.Dialog.Question = "Quick safety check: Is this a project you trust?"
	spoofedTrust.Dialog.Options = []screen.Option{
		{Key: "1", Label: "Yes, I trust this folder"},
		{Key: "2", Label: "No, exit"},
	}
	if got := e.s.screenDecisionClassFor(t.Context(), untrustedSess, spoofedTrust); got != proto.DecisionInPerson {
		t.Fatalf("untrusted session trust dialog class = %q, want %q", got, proto.DecisionInPerson)
	}
}

func TestP0D1RedlineAutonomousIrreversibleAndExplicitOwnerNeedsUserStillPush(t *testing.T) {
	for _, tc := range []struct {
		name string
		args func() map[string]any
	}{
		{
			name: "irreversible why_owner",
			args: dropTableDecision,
		},
		{
			name: "visible_to_others why_owner",
			args: func() map[string]any {
				a := rolloutDecision()
				a["why_owner"] = whyVisible
				return a
			},
		},
		{
			name: "only_owner_knows why_owner",
			args: func() map[string]any {
				a := rolloutDecision()
				a["why_owner"] = whyOnlyOwnerKnow
				return a
			},
		},
		{
			name: "explicit reversible false with deadline",
			args: func() map[string]any {
				a := rolloutDecision()
				a["deadline"] = "20h"
				a["reversible"] = false
				return a
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, _, _ := conclusionService(t, false)
			setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = orchestrationAutonomous })
			briefingOn(s, true)
			waitsForReview(t, s, f, todo.ID, "Needs an owner decision.")
			reviewTask(t, s, todo.ID, tc.args())
			a := askOf(s, todo.ID)
			if a == nil || a.ForBriefing {
				t.Fatalf("%s must not be auto-held for briefing: %+v", tc.name, a)
			}
			if n := deadlinePushes(f, todo.ID); n != 1 {
				t.Fatalf("%s pushed %d times, want 1", tc.name, n)
			}
		})
	}
}
