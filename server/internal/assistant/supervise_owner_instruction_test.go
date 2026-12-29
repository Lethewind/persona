//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func ownerInstructionTask(t *testing.T) (*Service, *fakeHub, Todo, time.Time) {
	t.Helper()
	s, f, todo := newSupervisedService(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "The original result.", 0)
	waitFor(t, "the task to await review", func() bool {
		cur := todoNow(s, todo.ID)
		return cur.Supervision != nil && cur.Supervision.State == reviewPending
	})
	linked := todoNow(s, todo.ID).Agents[0].LinkedAt
	at := time.Now().UTC()
	if !at.After(linked) {
		at = linked.Add(time.Millisecond)
	}
	return s, f, todo, at
}

func ownerReport(status, missing, waiting string) string {
	var b strings.Builder
	b.WriteString(`<closeout status="` + status + `" merged="n/a" deployed="n/a">` + "\n")
	b.WriteString("did: addressed the owner's instruction\n")
	if missing != "" {
		b.WriteString("missing: " + missing + "\n")
	}
	if waiting != "" {
		b.WriteString("waiting: " + waiting + "\n")
	}
	b.WriteString("</closeout>")
	return b.String()
}

func ownerReportItem(at time.Time, text string) proto.Item {
	return proto.Item{Role: "assistant", Kind: proto.KindText, Text: text, TS: at}
}

func TestOwnerInstructionKeepsLatestPerSession(t *testing.T) {
	v := &Supervision{}
	first := time.Now().UTC()
	second := first.Add(-time.Minute)
	long := strings.Repeat("x", ownerInstructionExcerptMax+50)
	if !v.recordOwnerInstruction("box", "s1", assistantwire.OwnerInputApp, "m1", "first", first) ||
		!v.recordOwnerInstruction("box", "s1", assistantwire.OwnerInputApp, "m2", long, second) ||
		!v.recordOwnerInstruction("box", "s2", assistantwire.OwnerInputApp, "m3", "other session", first) {
		t.Fatal("owner instructions were not recorded")
	}
	failSupervisionIf(t, len(v.OwnerWork) != 2, "owner work = %+v", v.OwnerWork)
	work := v.ownerSessionWork("box", "s1")
	if work == nil || work.Instruction == nil || work.Instruction.Excerpt != long[:ownerInstructionExcerptMax]+"…" ||
		!work.Instruction.At.Equal(second) || work.Instruction.Source != assistantwire.OwnerInputApp ||
		work.Instruction.ClientMsgID != "m2" || !work.Instruction.NeedsReport {
		t.Fatalf("latest clipped instruction = %+v", work)
	}
	other := v.ownerSessionWork("box", "s2")
	failSupervisionIf(t, other == nil || other.Instruction == nil || other.Instruction.Excerpt != "other session", "other session = %+v", other)
}

func TestOwnerInstructionRedeliveryDoesNotRearmAfterAssignment(t *testing.T) {
	for _, tc := range []struct {
		name, source, clientMsgID string
		redeliveredAt             time.Time
	}{
		{name: "app message id", source: assistantwire.OwnerInputApp, clientMsgID: "m1"},
		{name: "app without an id", source: assistantwire.OwnerInputApp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &Supervision{}
			at := time.Now().UTC()
			failSupervisionIf(t, !v.recordOwnerInstruction("box", "s1", tc.source, tc.clientMsgID, "Keep the check open.", at), "owner instruction was not recorded")
			failSupervisionIf(t, !v.recordAssignment("box", "s1", at.Add(time.Minute)), "Persona assignment was not recorded")
			redeliveredAt := at
			if tc.clientMsgID != "" {
				redeliveredAt = at.Add(-time.Hour)
			}
			failSupervisionIf(t, v.recordOwnerInstruction("box", "s1", tc.source, tc.clientMsgID, "Keep the check open.", redeliveredAt), "a redelivery of the superseded instruction rearmed the guard")
			work := v.ownerSessionWork("box", "s1")
			failSupervisionIf(t, work == nil || work.Instruction == nil || work.Instruction.NeedsReport, "redelivery changed the superseded instruction: %+v", work)
		})
	}
}

func acceptOwnerInstructionTask(t *testing.T, s *Service, todo Todo, extra map[string]any) (string, error) {
	t.Helper()
	fields := map[string]any{
		"todo_id": todo.ID,
		"verdict": reviewAccepted,
		"note":    "Verified against the owner's instruction.",
		"checks":  completeReviewChecks(todoNow(s, todo.ID)),
	}
	for k, v := range extra {
		fields[k] = v
	}
	raw, err := json.Marshal(fields)
	requireSupervisionOK(t, err)
	return s.runTool(context.Background(), "server", "conv1", "task_review", raw)
}

func TestOwnerInstructionMissingTranscriptDoesNotBlockAuthorizedAcceptance(t *testing.T) {
	s, _, todo, at := ownerInstructionTask(t)
	s.noteOwnerInstruction(t.Context(), SessionRef{MachineID: "box", SessionID: "s1"}, "Check the migration before closing.", assistantwire.OwnerInputApp, "owner-message-1", at)
	if out, err := s.toolTodoGet(t.Context(), "server", "conv1", mustJSON(map[string]any{"id": todo.ID})); err != nil ||
		!strings.Contains(out, "unconfirmed_owner_instructions: 1") || strings.Contains(out, "Check the migration before closing.") {
		t.Fatalf("unexpected owner instruction evidence: %s, %v", out, err)
	}
	if res, err := acceptOwnerInstructionTask(t, s, todo, nil); err != nil || !strings.Contains(res, "accepted and closed") {
		t.Fatalf("acceptance with an uncorroborated owner instruction: %s, %v", res, err)
	}
	got := todoNow(s, todo.ID)
	review := triageLatestReview(got.Supervision)
	failSupervisionIf(t, got.DoneAt == nil || review == nil || review.Verdict != reviewAccepted || review.UnconfirmedOwnerInstructions != 1, "acceptance did not record the missing evidence: %+v", got.Supervision)
}

func TestOwnerInstructionUsesAssignmentOrderAcrossClockSkew(t *testing.T) {
	s, _, todo, at := ownerInstructionTask(t)
	s.notePersonaAssignment(context.Background(), "box", "s1", at.Add(time.Minute))
	if work := todoNow(s, todo.ID).Supervision.ownerSessionWork("box", "s1"); work == nil || work.AssignedAt.IsZero() {
		t.Fatalf("prior Persona assignment was not recorded: %+v", work)
	}

	// The linked node's clock is a day ahead of the hub. That must not make the owner's later event look older than
	// Persona's assignment.
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Agents[0].LinkedAt = at.Add(24 * time.Hour)
	s.todos.mu.Unlock()
	s.noteOwnerInstruction(context.Background(), SessionRef{MachineID: "box", SessionID: "s1"}, "Keep the migration check open.", assistantwire.OwnerInputApp, "owner-message-clock-skew", at)
	if work := todoNow(s, todo.ID).Supervision.ownerSessionWork("box", "s1"); work == nil || work.Instruction == nil || !work.Instruction.NeedsReport {
		t.Fatalf("owner instruction after assignment did not require a report: %+v", work)
	}

	s.notePersonaAssignment(context.Background(), "box", "s1", at.Add(2*time.Minute))
	if work := todoNow(s, todo.ID).Supervision.ownerSessionWork("box", "s1"); work == nil || work.Instruction == nil || work.Instruction.NeedsReport {
		t.Fatalf("later Persona assignment did not clear the report requirement: %+v", work)
	}
	if _, err := acceptOwnerInstructionTask(t, s, todo, nil); err != nil {
		t.Fatalf("acceptance after assignment: %v", err)
	}
}

func TestOwnerInstructionScopeUpdateUsesCriteriaGuard(t *testing.T) {
	s, f, todo, at := ownerInstructionTask(t)
	s.noteOwnerInstruction(context.Background(), SessionRef{MachineID: "box", SessionID: "s1"}, "Please add the migration safety check.", assistantwire.OwnerInputApp, "", at)
	f.setItems(ownerReportItem(at.Add(-time.Minute), ownerReport("done", "", "")))

	if _, err := s.toolTaskScope(context.Background(), "", "conv1", json.RawMessage(`{"todo_id":"`+todo.ID+`","change":"Add the migration safety check to acceptance","why":"The owner asked for it in the Agent session","done_when":["PR 合并到 master","浅色 / 深色截图贴进 PR","The migration is safe"]}`)); err != nil {
		t.Fatalf("scope update: %v", err)
	}
	cur := todoNow(s, todo.ID)
	work := cur.Supervision.ownerSessionWork("box", "s1")
	failSupervisionIf(t, work == nil || !work.AssignedAt.After(at), "scope update did not record a newer Persona assignment: %+v", work)
	if _, err := acceptOwnerInstructionTask(t, s, todo, map[string]any{"checks": completeReviewChecks(cur)[:2]}); err == nil ||
		!strings.Contains(err.Error(), "has no check") {
		t.Fatalf("the new criterion was not evaluated by the existing guard: %v", err)
	}
	if _, err := acceptOwnerInstructionTask(t, s, todo, nil); err != nil {
		t.Fatalf("criteria-covered owner instruction was refused: %v", err)
	}
}

func TestOwnerInstructionUserCheckIsExplicitOwnerConfirmation(t *testing.T) {
	s, _, todo, at := ownerInstructionTask(t)
	s.noteOwnerInstruction(context.Background(), SessionRef{MachineID: "box", SessionID: "s1"}, "Please check the migration before closing.", assistantwire.OwnerInputApp, "", at)
	if res, err := acceptOwnerInstructionTask(t, s, todo, map[string]any{"user_check": true}); err != nil ||
		!strings.Contains(res, "user_check") {
		t.Fatalf("explicit owner verification was refused: %s %v", res, err)
	}
	if got := todoNow(s, todo.ID); got.DoneAt != nil || got.Supervision.State != reviewUserCheck {
		t.Fatalf("owner confirmation did not keep the task for the owner: %+v", got.Supervision)
	}
}

func TestTaskLeaderAcceptanceRecordsUnconfirmedOwnerInstruction(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	startTaskLeader(t, s, f)
	w := planWorker(t, s, f, nil)
	a := w.Agents[0]
	at := a.LinkedAt.Add(time.Second)
	s.noteOwnerInstruction(ctx, SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}, "Please cover the owner's new case.", assistantwire.OwnerInputApp, "", at)
	before := todoNow(s, w.ID)
	res := s.mcpCall(ctx, "box", "s1", "task_review", mustJSON(map[string]any{
		"todo_id": w.ID, "verdict": "accepted", "checks": completeReviewChecks(before),
	}), false)
	failSupervisionIf(t, res.IsError, "leader acceptance was refused: %+v", res)
	after := todoNow(s, w.ID)
	if review := triageLatestReview(after.Supervision); after.DoneAt == nil || review == nil || review.UnconfirmedOwnerInstructions != 1 {
		t.Fatalf("leader acceptance did not record the missing evidence: %+v", after.Supervision)
	}
}

func TestOwnerInstructionIgnoresUnverifiedInput(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, ownerReport("not_done", "still working", ""), 0)
	waitFor(t, "the task to await review", func() bool {
		cur := todoNow(s, todo.ID)
		return cur.Supervision != nil && cur.Supervision.State == reviewPending
	})
	linked := todoNow(s, todo.ID).Agents[0].LinkedAt
	s.noteOwnerInstruction(context.Background(), SessionRef{MachineID: "box", SessionID: "s1"}, "This is a generated note.", "", "", linked.Add(time.Second))
	if work := todoNow(s, todo.ID).Supervision.ownerSessionWork("box", "s1"); work != nil && work.Instruction != nil {
		t.Fatalf("unverified input was recorded as owner-authored: %+v", work.Instruction)
	}
}

func TestOwnerInstructionSurvivesRestart(t *testing.T) {
	database := todoTestDB(t)
	s, f, todo := newSupervisedServiceOn(t, database)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "No later report.", 0)
	waitFor(t, "the task to await review", func() bool {
		cur := todoNow(s, todo.ID)
		return cur.Supervision != nil && cur.Supervision.State == reviewPending
	})
	at := todoNow(s, todo.ID).Agents[0].LinkedAt.Add(time.Second)
	text := "Keep the owner's migration check open."
	s.noteOwnerInstruction(context.Background(), SessionRef{MachineID: "box", SessionID: "s1"}, text, assistantwire.OwnerInputApp, "", at)

	reloaded := newServiceOn(t, f, database)
	reloaded.id = s.id
	requireSupervisionOK(t, reloaded.ensureTodosLoaded(context.Background()))
	work := todoNow(reloaded, todo.ID).Supervision.ownerSessionWork("box", "s1")
	failSupervisionIf(t, work == nil || work.Instruction == nil || !work.Instruction.NeedsReport || work.Instruction.Excerpt != text || work.Instruction.Source != assistantwire.OwnerInputApp, "owner instruction did not survive restart: %+v", work)
}

func TestTodoSupervisionPersistsOwnerWork(t *testing.T) {
	database := todoTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	requireSupervisionOK(t, database.CreateTodo(ctx, db.TodoRow{ID: "owner-work", Title: "Owner work", CreatedAt: now, UpdatedAt: now}))
	raw, _ := json.Marshal([]ownerSessionWork{{
		MachineID: "box", SessionID: "s1", AssignedAt: now.Add(time.Minute),
		Instruction: &ownerInstruction{At: now, Source: assistantwire.OwnerInputTerminal, Excerpt: "keep this instruction", NeedsReport: true},
	}})
	requireSupervisionOK(t, database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: "owner-work", Supervisor: "conv1", Reviews: json.RawMessage("[]"), OwnerWork: raw, UpdatedAt: now}))
	rows, err := database.ListTodoSupervision(ctx)
	failSupervisionIf(t, err != nil || len(rows) != 1 || !strings.Contains(string(rows[0].OwnerWork), "keep this instruction"), "owner work after reload: %+v (%v)", rows, err)
}

// Only the owner's own app proves the owner wrote the text (#22055): the Agent-message route is open to every full
// device, so what it delivers is not an owner instruction, and neither is an older hub's "terminal" for that route.
func TestOnlyTheAppsSendIsAnOwnerInstruction(t *testing.T) {
	for _, source := range []string{assistantwire.InputAgentMessage, assistantwire.OwnerInputTerminal, "", "runtime", "user"} {
		v := &Supervision{}
		if v.recordOwnerInstruction("box", "s1", source, "m1", "Park the check.", time.Now().UTC()) {
			t.Errorf("source %q was recorded as an owner instruction", source)
		}
		if len(v.OwnerWork) != 0 {
			t.Errorf("source %q left owner work %+v", source, v.OwnerWork)
		}
	}
	v := &Supervision{}
	failSupervisionIf(t, !v.recordOwnerInstruction("box", "s1", assistantwire.OwnerInputApp, "m1", "Park the check.", time.Now().UTC()), "the app's own send was not recorded")
}
