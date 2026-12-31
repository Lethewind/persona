package mainchat

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autocompact"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMainStatePreparedRecoveryAndEmptyStart(t *testing.T) {
	now := time.Now().UTC()
	state := NewRollingState(box, "conv1", now, []book.Todo{
		{ID: "concern", Kind: db.KindConcern, Origin: "conv1", Title: "Is the sample complete?", UpdatedAt: now},
		{ID: "task", Origin: "conv1", Stage: "verify", Title: "Compare samples", UpdatedAt: now},
	})
	state.Workflows([]proto.Workflow{
		{RunID: "live", Name: "Analyze samples", Phase: "compare", Running: true, Status: proto.WorkflowRunning, StartedAt: now},
		{RunID: "ended", Name: "Finished workflow", Status: proto.WorkflowCompleted, StartedAt: now},
	})
	state.Followups([]schedule.Task{{ID: "reminder", Title: "Check the samples", SessionID: "conv1", MachineID: box, Repeat: schedule.RepeatOnce, Enabled: true, At: now.Add(time.Hour)}})
	choice := proto.AssistantEntry{
		ID: "choice", Type: "decision", Status: "active", By: "user", Text: "Use the smaller set", At: now,
		Scope: proto.AssistantEntryScope{Executor: "assistant"}, Source: proto.AssistantEntrySource{Session: "conv1", Machine: box},
	}
	private, other, worker := choice, choice, choice
	private.ID, private.Text, private.Scope.Personal = "private", "excluded", true
	other.ID, other.Text, other.Source.Session = "other", "excluded", "other"
	worker.ID, worker.Text, worker.Scope.Executor = "worker", "excluded", "agent"
	sensitive, direction, unrelated := choice, choice, choice
	sensitive.ID, sensitive.Text = "sensitive", "excluded"
	direction.ID, direction.Text, direction.Tag = "direction", "excluded", []string{"direction:outside"}
	unrelated.ID, unrelated.Text, unrelated.Tag = "task", "excluded", []string{"todo:outside"}
	state.Ledger([]proto.AssistantEntry{choice, private, other, worker, sensitive, direction, unrelated}, []string{"sensitive"})
	data := prompts.CompactRecovery{MainState: state.Summary()}
	for _, want := range []string{"[user decision] Use the smaller set", "[open concern] Is the sample complete?", "[follow-up]", "Check the samples", "[today] verify - Compare samples", "[today] compare - Analyze samples"} {
		if !strings.Contains(data.MainState, want) {
			t.Errorf("missing %q in state %q", want, data.MainState)
		}
	}
	var recovery string
	synctest.Test(t, func(t *testing.T) {
		key := [2]string{box, "conv1"}
		var cache autocompact.Cache
		cache.Prepare(t.Context(), key, 0, func(context.Context) prompts.CompactRecovery { return data })
		synctest.Wait()
		prepared, ok := cache.Load(key, 0)
		if !ok {
			t.Fatal("checkpoint was not prepared")
		}
		recovery = truth.Assemble("en", "checkpoint", prepared, 6144, false)
	})
	if strings.Contains(data.MainState, "Finished workflow") || strings.Contains(data.MainState, "excluded") {
		t.Fatalf("out-of-scope state: %q", data.MainState)
	}
	p := newProviders(t).withMain("conv1")
	p.rollingState = state.Summary()
	c := p.chat()
	ctx := t.Context()
	_, _, err := c.Renew(ctx, true, "conv1")
	must(t, err)
	sess, err := c.Start(ctx, params{})
	must(t, err)
	first := c.FirstMessage(ctx, sess.SessionID, "", "Continue")
	for name, got := range map[string]string{"recovery": recovery, "first message": first} {
		if data.MainState == "" || strings.Count(got, data.MainState) != 1 || strings.Count(got, "Check the samples") != 1 {
			t.Errorf("%s missing scoped follow-up: %s", name, got)
		}
	}
	if got := c.FirstMessage(ctx, sess.SessionID, "", "Again"); got != "Again" {
		t.Errorf("replayed: %s", got)
	}
}

func TestMainStateIsolationAndConcurrentReads(t *testing.T) {
	now := time.Now().UTC()
	if got := NewRollingState("server", "conv1", now, nil).Summary(); got != "" {
		t.Fatalf("empty state: %q", got)
	}
	todos := []book.Todo{
		{ID: "other", Origin: "other", Supervision: &book.Supervision{Supervisor: "conv1"}},
		{ID: "private", Origin: "conv1", DirectionID: "other"},
		{ID: "thread", Origin: "conv1", Thread: &book.TodoThread{ThreadID: "work"}},
		{ID: "closed", Origin: "conv1", DoneAt: &now},
		{ID: "cancelled", Origin: "conv1", CancelledAt: &now},
		{ID: "linked", Origin: "conv1", ConversationID: "other"},
		{ID: "space", Origin: "conv1", Spaces: []book.TodoSpace{{Space: "other"}}},
	}
	for i := range todos {
		todos[i].Kind, todos[i].Title = db.KindConcern, "excluded"
	}
	task := schedule.Task{ID: "active", Title: "Review", MachineID: "server", SessionID: "conv1", Repeat: schedule.RepeatInterval, At: now.Add(time.Hour), Enabled: true, StateNote: &schedule.TaskStateNote{UpdatedAt: now, Text: "Page two"}}
	tasks := []schedule.Task{task}
	for _, change := range []func(*schedule.Task){
		func(t *schedule.Task) { t.Space = "other" },
		func(t *schedule.Task) { t.SessionID = "other" },
		func(t *schedule.Task) { t.MachineID = "other" },
		func(t *schedule.Task) { t.Visitor = true },
		func(t *schedule.Task) { t.DMVisitor = "visitor" },
		func(t *schedule.Task) { t.TodoID = "private" },
		func(t *schedule.Task) { t.Enabled = false },
		func(t *schedule.Task) { t.Until = now },
	} {
		other := task
		other.ID, other.Title = "outside", "excluded"
		other.StateNote = &schedule.TaskStateNote{UpdatedAt: now, Text: "excluded"}
		change(&other)
		tasks = append(tasks, other)
	}
	read := func() string {
		state := NewRollingState("server", "conv1", now, todos)
		state.Followups(tasks)
		return state.Summary()
	}
	want := read()
	if strings.Contains(want, "excluded") || !strings.Contains(want, "Review") || !strings.Contains(want, "Page two") {
		t.Fatalf("scope: %q", want)
	}
	result := make(chan string, 8)
	for range cap(result) {
		go func() { result <- read() }()
	}
	for range cap(result) {
		if got := <-result; got != want {
			t.Errorf("concurrent read = %q, want %q", got, want)
		}
	}
}

type mainDecisions []db.TodoDecisionRow

func (d mainDecisions) ListTodoDecisions(_ context.Context, id string, all bool) ([]db.TodoDecisionRow, error) {
	if id != "t" || all {
		return nil, nil
	}
	return d, nil
}

func TestMainStateDecisionScopeAndImmediateStart(t *testing.T) {
	now := time.Now().UTC()
	// A recent choice stays relevant even after its task has closed.
	state := NewRollingState(box, "conv1", now, []book.Todo{{ID: "t", Origin: "conv1", DoneAt: &now}})
	ctx := t.Context()
	state.ReadDecisions(ctx, mainDecisions{
		{ID: "ok", TodoID: "t", Source: db.DecisionManual, Choice: "Check both sets", CreatedAt: now},
		{ID: "agent", TodoID: "t", Source: db.DecisionAgent, Choice: "excluded", CreatedAt: now},
		{ID: "old", TodoID: "t", Source: db.DecisionCard, Choice: "excluded", CreatedAt: now.AddDate(0, 0, -8)},
		{ID: "other", TodoID: "t", Source: db.DecisionCard, SourceSession: "other", Choice: "excluded", CreatedAt: now},
		{ID: "past", TodoID: "t", Source: db.DecisionManual, SupersededBy: "ok", Choice: "excluded", CreatedAt: now},
	})
	p := newProviders(t).withMain("conv1")
	p.rollingState = state.Summary()
	p.HandleCalls(func(context.Context, string, string, any) (any, error) { return handoff{}, nil })
	c := p.chat()
	_, carried, err := c.Renew(ctx, true, "conv1")
	must(t, err)
	if !carried {
		t.Fatal("state alone did not count as a handoff")
	}
	sess, err := c.Start(ctx, params{Text: "Continue"})
	must(t, err)
	text := p.started[0].Text
	if strings.Count(text, "Check both sets") != 1 || strings.Contains(text, "excluded") || !strings.HasSuffix(text, "Continue") {
		t.Errorf("initial text: %q", text)
	}
	if got := c.FirstMessage(ctx, sess.SessionID, "", "Again"); got != "Again" {
		t.Errorf("replayed: %q", got)
	}
}
