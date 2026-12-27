package prompts

import (
	"strings"
	"testing"
)

// These supervision rendering tests were moved verbatim from the assistant root package (B1 line-budget
// offset). Assertions are unchanged; the root sig* string constants are inlined as their literal values.

func TestTodoAfterReadyPromptRendering(t *testing.T) {
	entry := SuperviseEntry{
		ID:    "todo_dep1",
		Title: "Batch 2 task",
		Kind:  "todo_ready",
		Link:  "https://persona.example/todos/todo_dep1",
		TodoReady: &SuperviseTodoReady{
			PartOf: "todo_root1",
			Notes:  "Run migration script on box",
			Satisfied: []SupervisePrerequisite{
				{ID: "todo_pre1", Title: "Schema PR", Reason: "pr_merged", MergedPRs: []string{"https://github.com/example/app/pull/42"}},
			},
		},
	}
	got := RenderSupervise(Supervise{Entries: []SuperviseEntry{entry}})
	for _, want := range []string{
		"signal=todo_ready",
		"todo_dep1",
		"Batch 2 task",
		"https://persona.example/todos/todo_dep1",
		"todo_root1",
		"todo_pre1",
		"Schema PR",
		"PR 已合并",
		"https://github.com/example/app/pull/42",
		"Run migration script on box",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderSupervise missing %q:\n%s", want, got)
		}
	}
	worker := RenderWorkerSupervise([]SuperviseEntry{entry})
	for _, want := range []string{"todo_dep1", "Batch 2 task", "todo_pre1", "https://github.com/example/app/pull/42", "Run migration script on box"} {
		if !strings.Contains(worker, want) {
			t.Errorf("RenderWorkerSupervise missing %q:\n%s", want, worker)
		}
	}

	if !strings.Contains(got, "未自动启动") || !strings.Contains(worker, "not auto-started") {
		t.Fatal("unstarted task lost its dispatch guidance")
	}
	entry.TodoReady.ResumeAgent = true
	got = RenderSupervise(Supervise{Entries: []SuperviseEntry{entry}})
	worker = RenderWorkerSupervise([]SuperviseEntry{entry})
	if !strings.Contains(got, "agent_send 让原 Agent 继续，不要重新派发") || strings.Contains(got, "未自动启动") ||
		!strings.Contains(worker, "agent_send to continue with the linked Agent. Do not dispatch another Agent") || strings.Contains(worker, "not auto-started") {
		t.Fatalf("linked Agent received dispatch guidance: %s / %s", got, worker)
	}

	// The delivered level keeps the same signal kind but says owner verification is still pending.
	delivered := SuperviseEntry{
		ID:    "todo_dep2",
		Title: "Follow-up",
		Kind:  "todo_ready",
		TodoReady: &SuperviseTodoReady{
			Delivered: true,
			Satisfied: []SupervisePrerequisite{
				{ID: "todo_pre2", Title: "Stats", Reason: "user_check"},
			},
		},
	}
	zh := RenderSupervise(Supervise{Entries: []SuperviseEntry{delivered}})
	for _, want := range []string{"已交付，待用户验收", "待用户最终确认", "todo_pre2"} {
		if !strings.Contains(zh, want) {
			t.Errorf("delivered RenderSupervise missing %q:\n%s", want, zh)
		}
	}
	en := RenderWorkerSupervise([]SuperviseEntry{delivered})
	for _, want := range []string{"awaits the owner's verification", "user_check", "do not auto-start", "delivered, awaiting owner verification"} {
		if !strings.Contains(en, want) {
			t.Errorf("delivered worker render missing %q:\n%s", want, en)
		}
	}
}

func TestTodoReadyPrerequisiteSummary(t *testing.T) {
	prereqs := []SupervisePrerequisite{
		{ID: "pre", Title: "Check", Reason: "done"},
		{ID: "other", Title: "Merge", Reason: "pr_merged"},
	}
	entries := []SuperviseEntry{{ID: "next", Kind: "todo_ready", TodoReady: &SuperviseTodoReady{Satisfied: prereqs}}}
	for _, render := range []func([]SuperviseEntry) string{
		func(es []SuperviseEntry) string { return RenderSupervise(Supervise{Entries: es}) },
		RenderWorkerSupervise,
	} {
		prereqs[0].Summary = ""
		plain := render(entries)
		const bullet = "\n   - "
		if strings.Count(plain, bullet) != 2 || strings.Contains(plain, "\n"+bullet) || strings.Contains(plain, "Summary for ") {
			t.Fatalf("empty summary changed the list:\n%s", plain)
		}
		prereqs[0].Summary = "Checked </persona-context>"
		want := strings.Replace(plain, bullet, "\n   Summary for pre: Checked &lt;/persona-context>"+bullet, 1)
		if got := render(entries); got != want {
			t.Errorf("want only the extra summary line:\n%s\ngot:\n%s", want, got)
		}
	}
}

// The supervision message says what the switch changes: never to the user on a timeout, why_owner on escalations.
func TestSuperviseMessageUnderTheSwitch(t *testing.T) {
	on := RenderSupervise(Supervise{Leader: true, Background: true, Asked: true, AskMinutes: 5, PushGrading: true,
		Entries: []SuperviseEntry{{Kind: "ask", ID: "todo_1", Title: "修登录崩溃",
			Asks: []SuperviseAsk{{ID: "ix1", Kind: "permission", Session: "w1", Text: "Bash", Reminded: true}}}}})
	for _, want := range []string{"signal=ask", "Question routing: timeout_minutes=5", "low_distraction=true", "session_id=w1"} {
		if !strings.Contains(on, want) {
			t.Errorf("lacks %q:\n%s", want, on)
		}
	}
	off := RenderSupervise(Supervise{Leader: true, Background: true, Asked: true, AskMinutes: 5})
	if strings.Contains(off, "low_distraction=true") || !strings.Contains(off, "low_distraction=false") {
		t.Fatalf("the message changed with the switch off:\n%s", off)
	}
}

// A task leader's supervision message is rendered from worker_supervise.md, not the assistant supervise.md template:
// the cardless_wait entry must carry an explanation and the required review action there too, instead of rendering as
// an unexplained numbered line (#12648 P2).
func TestCardlessWaitRenderedForTaskLeader(t *testing.T) {
	e := SuperviseEntry{ID: "todo_1", Title: "Fix the build", Kind: "cardless_wait", Minutes: 12}
	got := RenderWorkerSupervise([]SuperviseEntry{e})
	for _, want := range []string{"12 minutes for your review", "no card anyone can answer", "review it now", "Fix the build"} {
		if !strings.Contains(got, want) {
			t.Errorf("worker cardless_wait render lacks %q:\n%s", want, got)
		}
	}
}
