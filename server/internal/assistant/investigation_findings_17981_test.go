//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type findingTodoStateStore interface {
	ReadTodoState(context.Context, string) (db.TodoStateRow, error)
	WriteTodoState(context.Context, db.TodoStateRow, db.TodoStateRecord, db.TodoStateProjection) error
	CheckTodoAsk(context.Context, string, string) error
}

func issueDecisionRows(t *testing.T, s *Service, id string) []db.TodoDecisionRow {
	t.Helper()
	st := s.todoDB()
	if st == nil {
		t.Fatal("decision store is unavailable")
	}
	rows, err := st.ListTodoDecisions(t.Context(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func seedFindingDropAsk(t *testing.T, s *Service, todo Todo, recommend string, options []DecisionOption) (*investigationFindings, *acceptance.Ask) {
	t.Helper()
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	if _, _, err := s.updateSupervision(context.Background(), todo.ID, func(v *Supervision) bool {
		v.State = todobook.ReviewNeedsUser
		return true
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if database, ok := s.store().(findingTodoStateStore); ok {
		prior, err := database.ReadTodoState(context.Background(), todo.ID)
		if err != nil {
			t.Fatal(err)
		}
		next := prior.State
		canWait := false
		next.ExecutionState, next.AskID, next.CanWait, next.WaitActor =
			"waiting_owner", projection.DecisionAskID(at), &canWait, ""
		if err := database.WriteTodoState(context.Background(), prior, next, db.TodoStateProjection{Todo: prior.Legacy}); err != nil {
			t.Fatal(err)
		}
		if err := database.CheckTodoAsk(context.Background(), todo.ID, projection.DecisionAskID(at)); err != nil {
			t.Fatalf("seed finding-drop ask: %v", err)
		}
	}
	a := &acceptance.Ask{
		MessageID:  "om_finding_drop",
		Messages:   []string{"om_finding_drop"},
		AskedAt:    at,
		Conclusion: true,
		Outcome:    acceptance.OutcomeDecide,
		Reason:     "Drop investigation finding logs?",
		WhyOwner:   whyIrreversible,
		Recommend:  recommend,
		Options:    options,
	}
	if !s.accept.Loaded() {
	}
	acceptancetest.Put(s.accept, todo.ID, *a)
	return report, a
}

func findingDropOptions() []DecisionOption {
	return []DecisionOption{
		{Label: "Keep", LeadsTo: "Keep investigating the missing log"},
		{Label: "Drop", LeadsTo: "Leave this finding as accepted risk"},
	}
}

// postFindingDrop posts body to an API path as a full device, for the owner in person or not.
func postFindingDrop(s *Service, path string, body any, owner bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/"+path, strings.NewReader(string(mustJSON(body))))
	r.Header.Set(RoleHeader, roleFull)
	if owner {
		ownerAppHeaders(r)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec
}

func postAcceptFindingDrop(s *Service, todo Todo, a *acceptance.Ask, option string, owner bool) *httptest.ResponseRecorder {
	body := map[string]string{"asked_at": a.AskedAt.UTC().Format(timeKeyLayout), "option": option}
	return postFindingDrop(s, "todos/"+url.PathEscape(todo.ID)+"/accept", body, owner)
}

func postAskFindingDrop(s *Service, todo Todo, a *acceptance.Ask, body string, owner bool) *httptest.ResponseRecorder {
	ask := askDecisionPrefix + a.AskedAt.UTC().Format(timeKeyLayout)
	return postFindingDrop(s, "todos/"+url.PathEscape(todo.ID)+"/asks/"+url.PathEscape(ask)+"/answer", json.RawMessage(body), owner)
}

func postBatchFindingDrop(s *Service, todo Todo, option string, owner bool) *httptest.ResponseRecorder {
	body := map[string]any{"items": []map[string]string{{"todo_id": todo.ID, "option": option}}}
	return postFindingDrop(s, "todos/decisions/batch", body, owner)
}

func TestIssue17981TodoGetPrintsDecisionIDs(t *testing.T) {
	s, todo := findingTask(t, todoTestDB(t))
	st := s.todoDB()
	if st == nil {
		t.Fatal("decision store is unavailable")
	}
	if ok, err := s.insertDecision(t.Context(), st, db.TodoDecisionRow{
		ID: "dec_todo_get_visible", TodoID: todo.ID, Question: "Which path?", Choice: "Keep the safe path",
		Reason: "The safer path is already supported.", Source: db.DecisionManual, CreatedAt: decisionNow(),
	}); err != nil || !ok {
		t.Fatalf("insert decision: ok=%v err=%v", ok, err)
	}
	out, err := s.toolTodoGet(t.Context(), "server", "conv1", mustJSON(map[string]any{"id": todo.ID}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[dec_todo_get_visible]", "Which path?", "Keep the safe path"} {
		if !strings.Contains(out, want) {
			t.Fatalf("todo_get output lacks %q:\n%s", want, out)
		}
	}
}

func TestIssue17981OwnerFindingDropProvenanceRoutes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		recommend string
		answer    func(*Service, Todo, *acceptance.Ask) *httptest.ResponseRecorder
	}{
		{"accept_recommended", "Drop", func(s *Service, todo Todo, a *acceptance.Ask) *httptest.ResponseRecorder {
			return postAcceptFindingDrop(s, todo, a, "Drop", true)
		}},
		{"accept_plain_ok", "Drop", func(s *Service, todo Todo, a *acceptance.Ask) *httptest.ResponseRecorder {
			return postAcceptFindingDrop(s, todo, a, "", true)
		}},
		{"accept_other_option", "Keep", func(s *Service, todo Todo, a *acceptance.Ask) *httptest.ResponseRecorder {
			return postAcceptFindingDrop(s, todo, a, "Drop", true)
		}},
		{"ask_option", "Keep", func(s *Service, todo Todo, a *acceptance.Ask) *httptest.ResponseRecorder {
			return postAskFindingDrop(s, todo, a, `{"option":"Drop"}`, true)
		}},
		{"ask_text", "Keep", func(s *Service, todo Todo, a *acceptance.Ask) *httptest.ResponseRecorder {
			return postAskFindingDrop(s, todo, a, `{"text":"Drop"}`, true)
		}},
		{"batch_recommended", "Drop", func(s *Service, todo Todo, _ *acceptance.Ask) *httptest.ResponseRecorder {
			return postBatchFindingDrop(s, todo, "Drop", true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := findingTaskWithHub(t, todoTestDB(t))
			report, a := seedFindingDropAsk(t, s, todo, tc.recommend, findingDropOptions())
			before := len(f.agentSent)
			rec := tc.answer(s, todo, a)
			if rec.Code != http.StatusOK {
				t.Fatalf("answer = %d %s", rec.Code, rec.Body.String())
			}
			if got := len(f.agentSent); got != before {
				t.Fatalf("finding-drop answer reached the worker: %d sends", got-before)
			}
			rows := issueDecisionRows(t, s, todo.ID)
			if len(rows) != 1 {
				t.Fatalf("decisions = %+v", rows)
			}
			row := rows[0]
			if row.Source != db.DecisionManual || row.Choice != "Drop" ||
				row.SourceMessage != findingOwnerDecisionPrefix+row.ID || strings.TrimSpace(row.Reason) == "" {
				t.Fatalf("drop provenance = %+v", row)
			}
			if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: investigateLogs.ID, Drop: row.ID}); err != nil {
				t.Fatalf("owner-app provenance did not unlock the drop: %v", err)
			}
			got := askOf(s, todo.ID)
			wantNote := i18n.T(s.botLang(t.Context()), "assistant-reports.decision_chosen_for_supervisor",
				i18n.Args{"option": "Drop"})
			if got == nil || got.AcceptedAt.IsZero() || got.TextDelivery != acceptance.TextRecorded ||
				acceptedNote(s.botLang(t.Context()), got) != wantNote {
				t.Fatalf("card was not marked for supervisor follow-up: %+v", got)
			}
		})
	}
}

func findingDropPress(todo Todo, a *acceptance.Ask, option string) json.RawMessage {
	var press botcard.CardAction
	press.Operator.OpenID = "ou_owner"
	press.Context.MessageID = a.MessageID
	press.Action.Value = map[string]any{"a": "accept", "id": todo.ID, "opt": option}
	return mustJSON(press)
}

func TestFindingDropLarkOwnerButton(t *testing.T) {
	needsLarkLayer(t)
	for _, tc := range []struct{ name, recommend, option string }{
		{"option", "Keep", "Drop"},
		{"recommendation", "Drop", ""},
		{"keep", "Drop", "Keep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := findingTaskWithHub(t, todoTestDB(t))
			report, a := seedFindingDropAsk(t, s, todo, tc.recommend, findingDropOptions())
			before := len(sentToAgent(f))
			resp, err := s.FeishuAction(t.Context(), FeishuAction{Event: findingDropPress(todo, a, tc.option), VerifiedOwnerButton: true})
			if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
				t.Fatalf("owner button response = %+v, err = %v", resp, err)
			}
			rows := issueDecisionRows(t, s, todo.ID)
			if len(rows) != 1 || rows[0].Source != db.DecisionManual || rows[0].Reason == "" {
				t.Fatalf("expected one manual decision with a reason, got %+v", rows)
			}
			row := rows[0]
			if got := askOf(s, todo.ID); got.AcceptedAt.IsZero() || got.TextDelivery != acceptance.TextRecorded || len(sentToAgent(f)) != before {
				t.Fatalf("decision was not handed back to the supervisor: %+v", got)
			}
			if tc.option == "Keep" {
				if row.Choice != "Keep" || row.SourceMessage != "" {
					t.Fatalf("Keep wrote an unexpected decision: %+v", row)
				}
				return
			}
			_, err = confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: investigateLogs.ID, Drop: row.ID})
			if row.Choice != "Drop" || row.SourceMessage != findingOwnerDecisionPrefix+row.ID || err != nil {
				t.Fatalf("card closed with source_message=%q, choice=%q, findings review=%v", row.SourceMessage, row.Choice, err)
			}
		})
	}
}

func TestFindingDropLarkRejectsUnverifiedAndGroupedAnswers(t *testing.T) {
	needsLarkLayer(t)
	s, _, todo := findingTaskWithHub(t, todoTestDB(t))
	_, a := seedFindingDropAsk(t, s, todo, "Drop", findingDropOptions())
	// Make the decision come through every other eligibility check. The finding itself still requires individual review.
	a.WhyOwner, a.Reversible, a.Deadline = whyPriority, true, a.AskedAt.Add(time.Hour)
	for _, tc := range []struct {
		name, option, card string
		verified           bool
		want               string
	}{
		{"unverified drop", "Drop", a.MessageID, false, "error"},
		{"unverified keep", "Keep", a.MessageID, false, "error"},
		{"unverified recommendation", "", a.MessageID, false, "error"},
		{"missing message ID", "Drop", "", true, "error"},
		{"stale card", "Drop", "om_stale", true, "info"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var press botcard.CardAction
			press.Context.MessageID = tc.card
			press.Action.Value = map[string]any{"a": "accept", "id": todo.ID, "opt": tc.option, "verified_owner_button": true}
			resp, err := s.FeishuAction(t.Context(), FeishuAction{Event: mustJSON(press), VerifiedOwnerButton: tc.verified})
			if resp == nil || resp.Toast == nil || resp.Toast.Type != tc.want || err != nil {
				t.Fatalf("rejected callback: response=%+v err=%v", resp, err)
			}
			if tc.want == "error" && resp.Toast.Content != i18n.T(s.botLang(t.Context()), "assistant-reports.finding_drop_owner_required") {
				t.Fatalf("the refusal should direct the owner to the app: %+v", resp.Toast)
			}
			assertFindingDropStillPending(t, s, todo)
		})
	}

	round := a.AskedAt.UTC().Format(timeKeyLayout)
	items := mustJSON([]batchDecisionItem{{TodoID: todo.ID, Option: "Drop", ExpectedAskID: askDecisionPrefix + round, ExpectedAskedAt: round}})
	resp := pressBatchCard(t, s, map[string]any{"a": "batch_decide", "label": "Grouped confirmation", "items": string(items)}, "om_group")
	if resp.Toast == nil || resp.Toast.Type != "warning" {
		t.Fatalf("grouped confirmation was not refused: %+v", resp.Toast)
	}
	assertFindingDropStillPending(t, s, todo)
	if rec := postAcceptFindingDrop(s, todo, a, "Drop", true); rec.Code != http.StatusOK {
		t.Fatalf("owner could not answer the retained card: %d %s", rec.Code, rec.Body.String())
	}
}

func assertFindingDropStillPending(t *testing.T, s *Service, todo Todo) {
	t.Helper()
	rows := issueDecisionRows(t, s, todo.ID)
	if got := askOf(s, todo.ID); len(rows) != 0 || got == nil || !got.AcceptedAt.IsZero() || !got.DueAt.IsZero() ||
		got.AgentReply != nil || todoNow(s, todo.ID).Supervision.State != todobook.ReviewNeedsUser {
		t.Fatalf("answer changed the pending card: decision rows=%d, ask=%+v", len(rows), got)
	}
}

func TestIssue17981FindingDropRejectsForgedProvenance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(*Service, Todo, *acceptance.Ask) *httptest.ResponseRecorder
	}{
		{"accept", func(s *Service, todo Todo, a *acceptance.Ask) *httptest.ResponseRecorder {
			return postAcceptFindingDrop(s, todo, a, "Drop", false)
		}},
		{"accept_recommendation", func(s *Service, todo Todo, a *acceptance.Ask) *httptest.ResponseRecorder {
			return postAcceptFindingDrop(s, todo, a, "", false)
		}},
		{"ask", func(s *Service, todo Todo, a *acceptance.Ask) *httptest.ResponseRecorder {
			return postAskFindingDrop(s, todo, a, `{"option":"Drop"}`, false)
		}},
		{"batch", func(s *Service, todo Todo, a *acceptance.Ask) *httptest.ResponseRecorder {
			return postBatchFindingDrop(s, todo, "Drop", false)
		}},
		{"ask_text", func(s *Service, todo Todo, a *acceptance.Ask) *httptest.ResponseRecorder {
			return postAskFindingDrop(s, todo, a, `{"text":"Please drop it"}`, false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := findingTaskWithHub(t, todoTestDB(t))
			_, a := seedFindingDropAsk(t, s, todo, "Drop", findingDropOptions())
			rec := tc.answer(s, todo, a)
			assertFindingDropStillPending(t, s, todo)
			if tc.name == "batch" {
				var body batchDecisionResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Failed != 1 || body.Succeeded != 0 {
					t.Fatalf("batch answer = %d %s", rec.Code, rec.Body.String())
				}
			} else if rec.Code < 400 {
				t.Fatalf("unverified answer = %d %s", rec.Code, rec.Body.String())
			}
		})
	}

	for _, name := range []string{"task_decided", "task_decided_already_told"} {
		t.Run(name, func(t *testing.T) {
			s, _, todo := findingTaskWithHub(t, todoTestDB(t))
			seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
			_, err := s.toolTaskDecided(t.Context(), "server", "conv1", mustJSON(map[string]any{
				"todo_id": todo.ID, "option": "Drop", "said": "Drop it", "told_agent": name == "task_decided_already_told",
			}))
			assertFindingDropStillPending(t, s, todo)
			if err == nil {
				t.Fatal("task_decided accepted a claimed owner answer")
			}
		})
	}

	t.Run("agent_chat", func(t *testing.T) {
		s, _, todo := findingTaskWithHub(t, todoTestDB(t))
		_, a := seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
		worker := todo.Agents[0]
		s.agentDecisionSpoke(t.Context(), SessionRef{MachineID: worker.MachineID, SessionID: worker.SessionID}, a.AskedAt.Add(time.Second), "Drop")
		assertFindingDropStillPending(t, s, todo)
	})
	t.Run("supervisor_chat", func(t *testing.T) {
		s, _, todo := findingTaskWithHub(t, todoTestDB(t))
		_, a := seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
		r := SessionRef{MachineID: "server", SessionID: todo.Supervision.Supervisor}
		s.supervisorDecisionSpoke(t.Context(), r, a.AskedAt.Add(time.Second), "Drop", "message_fixture")
		if s.supervisorSettlePending(todo.ID, time.Now()) {
			t.Fatal("a chat message queued a finding-drop answer")
		}
		assertFindingDropStillPending(t, s, todo)
	})

	t.Run("companion_callback", func(t *testing.T) {
		needsLarkLayer(t)
		s, _, todo := findingTaskWithHub(t, todoTestDB(t))
		_, a := seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/feishu/notices/action", strings.NewReader(string(findingDropPress(todo, a, "Drop"))))
		r.Header.Set(RoleHeader, roleFull)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, r)
		assertFindingDropStillPending(t, s, todo)
		var out botcard.CardResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil || out.Toast == nil || out.Toast.Type != "error" {
			t.Fatalf("companion response = %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("lark_reply", func(t *testing.T) {
		s, f, todo := findingTaskWithHub(t, todoTestDB(t))
		_, a := seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
		before := len(f.agentSent)
		if !s.acceptReply(t.Context(), "om_finding_drop_reply", "Drop", false, a.MessageID) {
			t.Fatal("the finding-drop reply was not handled")
		}
		if len(f.agentSent) != before {
			t.Fatalf("the finding-drop reply reached the worker: %v", f.agentSent[before:])
		}
		assertFindingDropStillPending(t, s, todo)
	})

	t.Run("automatic_default", func(t *testing.T) {
		s, _, todo := findingTaskWithHub(t, todoTestDB(t))
		report, a := seedFindingDropAsk(t, s, todo, "Drop", findingDropOptions())
		a.Reversible, a.Deadline, a.WhyOwner = true, time.Now().UTC().Add(-time.Hour), whyPriority
		result, err := s.acceptTryAs(t.Context(), todo.ID, "", true)
		if err != nil {
			t.Fatalf("automatic default: result=%+v err=%v", result, err)
		}
		if result.taken {
			t.Fatalf("finding-drop decision was taken by default: %+v", result)
		}
		if rows := issueDecisionRows(t, s, todo.ID); len(rows) != 0 {
			t.Fatalf("automatic default recorded a decision: %+v", rows)
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: investigateLogs.ID, Drop: "dec_default"}); err == nil {
			t.Fatal("a nonexistent automatic default satisfied an owner finding drop")
		}
	})
}

func TestIssue17981FindingDropHandsBackWithoutStalingReport(t *testing.T) {
	s, f, todo := findingTaskWithHub(t, todoTestDB(t))
	report, a := seedFindingDropAsk(t, s, todo, "Keep", findingDropOptions())
	holdFindingHandoffs(s)
	before := len(f.agentSent)
	rec := postAcceptFindingDrop(s, todo, a, "Drop", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"delivered":"none"`) {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body.String())
	}
	if len(f.agentSent) != before {
		t.Fatalf("finding-drop answer reached the worker: %v", f.agentSent[before:])
	}
	rows := issueDecisionRows(t, s, todo.ID)
	if len(rows) != 1 {
		t.Fatalf("decisions = %+v", rows)
	}
	decisionID := rows[0].ID
	waitForFindingHandoff(t, s, rows[0])
	firstAt := report.Items[0].ReportedAt
	again := reportFindings(t, s, todoNow(s, todo.ID), []investigationFinding{investigateLogs})
	if again.Version != report.Version || !again.Items[0].ReportedAt.Equal(firstAt) {
		t.Fatalf("unchanged report refreshed its finding: before=%s after=%+v", firstAt, again.Items[0].ReportedAt)
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: investigateLogs.ID, Drop: decisionID}); err != nil {
		t.Fatal(err)
	}
}

func TestIssue17981DoneEvidenceUsesScopedSupervisorCheck(t *testing.T) {
	t.Run("direct_without_duplicate_check", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		setFindingTestCriterion(t, s, todo.ID, investigateLogs.Next)
		const evidence = "The request log exists and was inspected."
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewFindings,
			"findings_review": findingReview{Version: report.Version, Dispositions: []findingDisposition{{
				ID: investigateLogs.ID, Done: evidence,
			}}},
		}); err != nil {
			t.Fatal(err)
		}
		got := todoNow(s, todo.ID)
		i := slices.Index(got.Supervision.DoneWhen, investigateLogs.Next)
		if i < 0 || got.Supervision.Criteria[i].State != "met" ||
			got.Supervision.Criteria[i].Evidence != evidence ||
			!strings.HasPrefix(got.Supervision.Criteria[i].By, "supervisor:") {
			t.Fatalf("done_evidence was not recorded as a supervisor check: %+v", got.Supervision.Criteria)
		}
	})

	t.Run("unscoped_is_auto_bound", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewFindings,
			"findings_review": findingReview{Version: report.Version, Dispositions: []findingDisposition{{
				ID: investigateLogs.ID, Done: "I checked it.",
			}}},
		}); err != nil {
			t.Fatalf("unscoped done_evidence is auto-bound to done_when (#33522): %v", err)
		}
		got := todoNow(s, todo.ID).Supervision
		if got.Investigation.Items[0].Disposition.Done == "" || !slices.Contains(got.DoneWhen, investigateLogs.Next) || !findingActionMet(got, investigateLogs.Next) {
			t.Fatalf("done_evidence must append and meet the exact next criterion: %+v", got)
		}
	})

	t.Run("contradictory_false_check", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		setFindingTestCriterion(t, s, todo.ID, investigateLogs.Next)
		_, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewFindings,
			"findings_review": findingReview{Version: report.Version, Dispositions: []findingDisposition{{
				ID: investigateLogs.ID, Done: "I checked it.",
			}}},
			"checks": []ReviewCheck{{Criterion: investigateLogs.Next, Met: false, Evidence: "Still missing."}},
		})
		if err == nil || !strings.Contains(err.Error(), "met: false") {
			t.Fatalf("contradictory check error = %v", err)
		}
		got := todoNow(s, todo.ID)
		if got.Supervision.Criteria[0].State == "met" || got.Supervision.Investigation.Items[0].Disposition.Done != "" {
			t.Fatalf("contradictory review was partially written: %+v", got.Supervision)
		}
	})
}

func TestIssue17981FindingsRequireExplicitOptIn(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	worker := todo.Agents[0]

	empty, _ := json.Marshal(map[string]any{"kind": "done", "text": "No actionable findings.", "findings": []any{}})
	if _, err := s.reportToSupervisor(t.Context(), worker.MachineID, worker.SessionID, empty, time.Now()); err != nil {
		t.Fatalf("empty findings on an ordinary task: %v", err)
	}
	if got := todoNow(s, todo.ID).Supervision.Investigation; got != nil {
		t.Fatalf("empty findings polluted the task: %+v", got)
	}

	nonempty, _ := json.Marshal(map[string]any{
		"kind": "done", "text": "Found one.",
		"findings": []investigationFinding{investigateLogs},
	})
	if _, err := s.reportToSupervisor(t.Context(), worker.MachineID, worker.SessionID, nonempty, time.Now()); err == nil {
		t.Fatalf("non-empty findings on an ordinary task = %v", err)
	}
	if got := todoNow(s, todo.ID).Supervision.Investigation; got != nil {
		t.Fatalf("rejected findings polluted the task: %+v", got)
	}
}

func TestIssue17981SplitAndCrossDirectionFollowUps(t *testing.T) {
	ctx := context.Background()
	s, todo := findingTask(t, todoTestDB(t))
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})

	exact := findingReceiver(t, s, "Fix the missing log", "", "conv1", investigateLogs.Next, "plan")

	cross := findingReceiver(t, s, "Harden request logging", "Completes: "+investigateLogs.Next, "lead2", "Logging hardening is deployed", "plan")
	if _, _, err := s.updateSupervision(ctx, cross.ID, func(v *Supervision) bool {
		v.SupervisorSource = "plan"
		return true
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
		ID: investigateLogs.ID, FollowUps: []string{exact.ID, cross.ID},
	}); err != nil {
		t.Fatalf("split/cross-direction handoff was refused: %v", err)
	}
	stored := todoNow(s, todo.ID).Supervision.Investigation.Items[0].Disposition.FollowUps
	if !slices.Equal(stored, []string{exact.ID, cross.ID}) {
		t.Fatalf("split disposition was not stored: %v", stored)
	}
	if _, err := reviewErr(s, cross.ID, map[string]any{"verdict": todobook.ReviewCancelled, "note": "Drop the cross-direction follow-up"}); err == nil {
		t.Fatal("cross-direction handoff receiver could be cancelled without evidence")
	}
	if _, err := reviewAs(s, "lead2", cross.ID, map[string]any{
		"verdict": todobook.ReviewAccepted,
		"checks":  []ReviewCheck{{Criterion: "Logging hardening is deployed", Met: true, Evidence: "deployment logging-hardening-7 is live"}},
	}); err != nil {
		t.Fatalf("normal evidenced accepted closure: %v", err)
	}
	if _, err := reviewErr(s, exact.ID, map[string]any{
		"verdict": todobook.ReviewAccepted,
		"checks":  []ReviewCheck{{Criterion: investigateLogs.Next, Met: true, Evidence: "The missing request log is present"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteTodo(ctx, todo.ID); err != nil {
		t.Fatalf("parent remained blocked after both split receivers closed: %v", err)
	}
}

func TestIssue17981FollowUpBindingRejectsSpoofAndKeepsLegacy(t *testing.T) {
	ctx := context.Background()

	t.Run("legacy_single_id", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		child := findingReceiver(t, s, "Fix the missing log", "", "conv1", investigateLogs.Next, "plan")
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: investigateLogs.ID, FollowUp: child.ID,
		}); err != nil {
			t.Fatalf("legacy follow_up_todo_id broke: %v", err)
		}
	})

	t.Run("part_of_binding_with_own_criteria", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		child := findingReceiver(t, s, "Production logging follow-up", "Owned by another direction", "conv1", "Dedicated logging policy is live", "plan")
		part := todo.ID
		if _, err := s.editTodo(ctx, child.ID, db.TodoEdit{PartOf: &part}); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: investigateLogs.ID, FollowUps: []string{child.ID},
		}); err != nil {
			t.Fatalf("part_of binding was refused: %v", err)
		}
	})

	t.Run("unrelated_second_receiver_rejects_split", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		good := findingReceiver(t, s, "Fix the missing log", "", "conv1", investigateLogs.Next, "plan")
		spoof := findingReceiver(t, s, "Unrelated production task", "No finding reference", "conv1", "Some unrelated criterion", "plan")
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: investigateLogs.ID, FollowUps: []string{good.ID, spoof.ID},
		}); err == nil {
			t.Fatal("an unrelated split receiver was accepted")
		}
	})

	t.Run("single_and_many_are_exclusive", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: investigateLogs.ID, FollowUp: "td_one", FollowUps: []string{"td_two"},
		}); err == nil || !strings.Contains(err.Error(), "follow_up_todo_id") {
			t.Fatalf("mutual exclusion error = %v", err)
		}
		if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
			ID: investigateLogs.ID, FollowUps: []string{"td_two"}, WaitTarget: "another team",
		}); err == nil || !strings.Contains(err.Error(), "only one disposition") {
			t.Fatalf("split plus wait_target error = %v", err)
		}
	})
}

func TestIssue17981UnverifiedFollowUpCannotClose(t *testing.T) {
	ctx := context.Background()
	s, todo := findingTask(t, todoTestDB(t))
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	child, err := s.newTodo(ctx, "Follow-up without evidence", "", "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	part := todo.ID
	if _, err := s.editTodo(ctx, child.ID, db.TodoEdit{PartOf: &part}); err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, child.ID, "conv1", nil, 0, "plan"); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
		ID: investigateLogs.ID, FollowUps: []string{child.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, child.ID, map[string]any{"verdict": todobook.ReviewAccepted, "note": "No evidence was supplied"}); err == nil {
		t.Fatal("an unverified receiver closed a finding handoff")
	}
}

func TestIssue17981DoneEvidenceFromCrossDirectionFollowUp(t *testing.T) {
	ctx := context.Background()
	s, todo := findingTask(t, todoTestDB(t))
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	child, err := s.newTodo(ctx, "Harden request logging", "Completes: "+investigateLogs.Next, "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	part := todo.ID
	if _, err := s.editTodo(ctx, child.ID, db.TodoEdit{PartOf: &part}); err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, child.ID, "conv1", []string{"Logging policy is deployed"}, 0, "plan"); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, child.ID, map[string]any{
		"verdict": todobook.ReviewAccepted,
		"checks":  []ReviewCheck{{Criterion: "Logging policy is deployed", Met: true, Evidence: "logging policy rollout completed"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{
		ID: investigateLogs.ID, Done: "Completed in " + child.ID,
	}); err != nil {
		t.Fatalf("done_evidence from a bound completed follow-up was refused: %v", err)
	}
}

func findingDropReview(ids []string) map[string]any {
	return map[string]any{
		"verdict": todobook.ReviewNeedsUser, "headline": "还要继续排查吗？", "why_owner": whyPriority,
		"prior_decision": "none", "new_context": "历史数据已经过期", "cost_of_waiting": "排查会暂停",
		"recommend": "保留", "options": []DecisionOption{
			{Label: "放弃", LeadsTo: "停止排查", DropsFindings: ids},
			{Label: "保留", LeadsTo: "继续排查"},
		},
	}
}

func findingDropUserCheck(t *testing.T) (*Service, Todo, *investigationFindings) {
	t.Helper()
	s, hub, todo := findingTaskWithHub(t, todoTestDB(t))
	worker := todo.Agents[0]
	hub.setSessions(worker.MachineID, proto.Session{MachineID: worker.MachineID, SessionID: worker.SessionID, Status: proto.StatusIdle})
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	completeTestFinding(t, s, todo.ID, report.Version, investigateLogs, "Verified the missing log")
	reviewTask(t, s, todo.ID, map[string]any{"verdict": todobook.ReviewAccepted, "user_check": true, "note": "Review the diagnosis"})
	todo = todoNow(s, todo.ID)
	if todo.DoneAt != nil || todo.ReopenedAt != nil || todo.Supervision.State != todobook.ReviewUserCheck || todo.Supervision.Investigation.Confirmed != report.Version {
		t.Fatal("expected an open user check with confirmed findings")
	}
	return s, todo, report
}

func TestFindingDropAfterUserCheck(t *testing.T) {
	s, todo, report := findingDropUserCheck(t)
	reviewTask(t, s, todo.ID, findingDropReview([]string{investigateLogs.ID}))
	ask := askOf(s, todo.ID)
	if ask == nil || len(ask.Options) != 2 || !slices.Equal(ask.Options[1].DropsFindings, []string{investigateLogs.ID}) {
		t.Fatalf("expected a finding drop card: %+v", ask)
	}
	if rec := postAcceptFindingDrop(s, todo, ask, ask.Options[1].Label, true); rec.Code != http.StatusOK {
		t.Fatalf("owner answer: %d %s", rec.Code, rec.Body.String())
	}
	current := todoNow(s, todo.ID)
	if _, gone := s.investigationWorkerGone(t.Context(), current); gone || current.ReopenedAt == nil || !current.Supervision.Investigation.Items[0].ReportedAt.Equal(report.Items[0].ReportedAt) {
		t.Fatal("expected a live worker and the original finding after the decision")
	}
	rows := issueDecisionRows(t, s, todo.ID)
	if len(rows) != 1 {
		t.Fatalf("expected one owner decision: %+v", rows)
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: investigateLogs.ID, Drop: rows[0].ID}); err != nil {
		t.Fatal(err)
	}
	reviewTask(t, s, todo.ID, map[string]any{"verdict": todobook.ReviewAccepted, "note": "Owner declined further investigation"})
	closed := todoNow(s, todo.ID)
	if closed.DoneAt == nil || closed.Supervision.Investigation.Items[0].Disposition.Drop != rows[0].ID {
		t.Fatal("task did not close with the owner decision")
	}
	done := false
	if _, err := s.editTodo(t.Context(), todo.ID, db.TodoEdit{Done: &done}); err != nil {
		t.Fatal(err)
	}
	assertOldFindingDropRejected(t, s, todo.ID)
}

func TestFindingDropAfterUserCheckPark(t *testing.T) {
	s, todo, report := findingDropUserCheck(t)
	reviewTask(t, s, todo.ID, parkEvidenceArgs("date"))
	parked := todoNow(s, todo.ID)
	if parked.Supervision.State != todobook.ReviewParked || parked.ReopenedAt == nil {
		t.Fatal("expected a parked task after user check")
	}
	reopened := parked.ReopenedAt.Truncate(time.Microsecond)
	parked.ReopenedAt = &reopened
	findings := parked.Supervision.Investigation
	if !findings.ReportedAt.Equal(report.ReportedAt) || !findings.Current(parked, parked.Supervision) {
		t.Fatal("parking changed the report or lost it at database precision")
	}
	parked.Agents = append(parked.Agents, TodoAgent{MachineID: "box", SessionID: "replacement", LinkedAt: report.ReportedAt.Add(time.Nanosecond)})
	if findings.Current(parked, parked.Supervision) {
		t.Fatal("restart hid a worker linked after the report")
	}
}

func TestFindingDropAfterRework(t *testing.T) {
	s, todo, report := findingDropUserCheck(t)
	reviewTask(t, s, todo.ID, map[string]any{"verdict": todobook.ReviewRework, "note": "Check the missing log again"})
	if todoNow(s, todo.ID).Supervision.Round <= report.Round {
		t.Fatal("rework did not advance the round")
	}
	assertOldFindingDropRejected(t, s, todo.ID)
}

func assertOldFindingDropRejected(t *testing.T, s *Service, id string) {
	t.Helper()
	todo := todoNow(s, id)
	if todo.DoneAt != nil || todo.Supervision.Investigation.Current(todo, todo.Supervision) {
		t.Fatal("expected an open task with an obsolete report")
	}
	if _, err := reviewErr(s, id, findingDropReview([]string{investigateLogs.ID})); err == nil || !strings.Contains(err.Error(), "requires a current investigation report") {
		t.Fatalf("old finding drop: %v", err)
	}
}

func TestStructuredFindingDropReview(t *testing.T) {
	s, f, todo := findingTaskWithHub(t, todoTestDB(t))
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	args := findingDropReview([]string{"logs"})
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		at := time.Now().Add(time.Second)
		return map[string]any{"items": []proto.Item{
			{ID: "q", Role: "assistant", Kind: proto.KindText, Text: args["headline"].(string), TS: at},
			{ID: "a", Role: "user", Kind: proto.KindText, Text: "放弃", TS: at.Add(time.Second)},
		}}, nil
	})
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	a := askOf(s, todo.ID)
	if a == nil || a.AgentReply != nil || !a.Deadline.IsZero() || a.Reversible || a.Options[1].Label != "放弃" || !slices.Equal(a.Options[1].DropsFindings, []string{"logs"}) {
		t.Fatalf("wrong card after reordering: %+v", a)
	}
	app := s.todoAsks(t.Context())[todo.ID]
	if len(app.Options) != 2 || !strings.Contains(app.Options[1].LeadsTo, "logs") || strings.Contains(app.Options[0].LeadsTo, "logs") || app.Default != defaultNever {
		t.Fatalf("App consent: %+v", app)
	}
	notice := decisionformat.FindingDropNotice(s.botLang(t.Context()), 1, a.Options[1])
	card := s.decisionConclusionCard(t.Context(), todo, *a)
	visible := false
	for _, el := range card.Body.Elements {
		if e, ok := el.(map[string]any); ok && e["tag"] == "markdown" && e["content"] == notice {
			visible = true
		}
	}
	if !visible {
		t.Fatalf("missing unfolded notice %q in %v", notice, card.Body.Elements)
	}
	before := len(sentToAgent(f))
	rec := postAcceptFindingDrop(s, todo, a, "放弃", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	rows := issueDecisionRows(t, s, todo.ID)
	if len(rows) != 1 || rows[0].Choice != "放弃" || rows[0].Question != args["headline"] || !slices.Equal(rows[0].DropsFindings, []string{"logs"}) || rows[0].SourceMessage != findingOwnerDecisionPrefix+rows[0].ID {
		t.Fatalf("decision: %+v", rows)
	}
	if len(sentToAgent(f)) != before || askOf(s, todo.ID).TextDelivery != acceptance.TextRecorded {
		t.Fatal("answer escaped supervisor path")
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: "logs", Drop: rows[0].ID}); err != nil {
		t.Fatal(err)
	}
}

func TestStructuredFindingDropInvalid(t *testing.T) {
	s, todo := findingTask(t, todoTestDB(t))
	if _, err := reviewErr(s, todo.ID, findingDropReview([]string{"logs"})); err == nil {
		t.Fatal("accepted missing report")
	}
	reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	many := make([]string, 31)
	for i := range many {
		many[i] = fmt.Sprintf("id%d", i)
	}
	for _, ids := range [][]string{{"unknown"}, {"logs", "logs"}, {"*"}, {" logs"}, {"logs", "bad id"}, many} {
		if _, err := reviewErr(s, todo.ID, findingDropReview(ids)); err == nil || !strings.Contains(err.Error(), "drops_findings") {
			t.Fatalf("scope %q: %v", ids, err)
		}
	}
	cur := todoNow(s, todo.ID)
	cur.Supervision.Round++
	if err := validateFindingDropOptions(cur, []DecisionOption{{DropsFindings: []string{"logs"}}}, time.Time{}); err == nil {
		t.Fatal("accepted old generation")
	}
	if a := askOf(s, todo.ID); a != nil {
		t.Fatalf("invalid review sent card: %+v", a)
	}
}

func TestStructuredFindingDropLarkAndKeep(t *testing.T) {
	needsLarkLayer(t)
	for _, tc := range []struct{ label, via string }{
		{"放弃", "lark_recommendation"}, {"放弃", "lark"}, {"放弃", "accept"}, {"放弃", "ask"},
		{"保留", "lark_recommendation"}, {"保留", "lark"}, {"保留", "accept"}, {"保留", "ask"}, {"Drop", "ask"},
	} {
		for _, report := range findingReportAges {
			t.Run(tc.label+"/"+tc.via+"/"+report.name, func(t *testing.T) {
				s, f, todo := findingTaskWithHub(t, todoTestDB(t))
				holdFindingHandoffs(s)
				opts := []DecisionOption{{Label: "放弃", DropsFindings: []string{"logs"}, LeadsTo: "不再调查"}, {Label: "保留", LeadsTo: "继续调查"}, {Label: "Drop", LeadsTo: "No scope"}}
				recommend, opt := "放弃", tc.label
				if tc.via == "lark_recommendation" {
					recommend, opt = tc.label, ""
				}
				reported, a := seedFindingDropAsk(t, s, todo, recommend, opts)
				report.age(t, s, todo)
				before := len(sentToAgent(f))
				drop, taken, said := tc.label == "放弃", false, ""
				switch tc.via {
				case "accept":
					rec := postAcceptFindingDrop(s, todo, a, opt, true)
					taken, said = rec.Code == http.StatusOK, rec.Body.String()
				case "ask":
					rec := postAskFindingDrop(s, todo, a, fmt.Sprintf(`{"option":%q}`, opt), true)
					taken, said = rec.Code == http.StatusOK, rec.Body.String()
				default:
					resp, err := s.FeishuAction(t.Context(), FeishuAction{Event: findingDropPress(todo, a, opt), VerifiedOwnerButton: true})
					if err != nil || resp == nil || resp.Toast == nil {
						t.Fatalf("press: %+v %v", resp, err)
					}
					taken, said = resp.Toast.Type == "success", resp.Toast.Content
				}
				if drop && report.refusal != "" {
					if taken || !strings.Contains(said, report.refusal) {
						t.Fatalf("an obsolete drop got taken=%t %s", taken, said)
					}
					assertFindingDropStillPending(t, s, todo)
					return
				}
				rows := issueDecisionRows(t, s, todo.ID)
				if !taken || len(rows) != 1 || rows[0].Choice != tc.label || len(sentToAgent(f)) != before || askOf(s, todo.ID).TextDelivery != acceptance.TextRecorded {
					t.Fatalf("taken=%t %s decision: %+v", taken, said, rows)
				}
				d := rows[0]
				if taskapp.OwnerFindingDrop(d, d.ID, "logs", reported.ReportedAt) != drop || taskapp.OwnerFindingDrop(d, d.ID, "other", reported.ReportedAt) || !drop && (len(d.DropsFindings) > 0 || d.SourceMessage != "") {
					t.Fatalf("bad scope: %+v", d)
				}
				waitForFindingHandoff(t, s, d)
			})
		}
	}
}

func TestStructuredFindingDropRequiresIndividualOwnerPress(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo := findingTaskWithHub(t, todoTestDB(t))
	opts := findingDropReview([]string{"logs"})["options"].([]DecisionOption)
	_, a := seedFindingDropAsk(t, s, todo, "放弃", opts)
	a.Reason, a.WhyOwner, a.Reversible, a.Deadline = "还要继续排查吗？", whyPriority, true, time.Now().Add(-time.Hour)
	before := len(sentToAgent(f))
	for _, label := range []string{"放弃", "保留"} {
		if rec := postAcceptFindingDrop(s, todo, a, label, false); rec.Code < 400 {
			t.Fatalf("unverified App: %s", rec.Body.String())
		}
		resp, err := s.FeishuAction(t.Context(), FeishuAction{Event: findingDropPress(todo, a, label)})
		if err != nil || resp == nil || resp.Toast == nil || resp.Toast.Type != "error" {
			t.Fatalf("unverified Lark: %+v %v", resp, err)
		}
	}
	if rec := postAskFindingDrop(s, todo, a, `{"text":"放弃"}`, true); rec.Code < 400 {
		t.Fatalf("text: %s", rec.Body.String())
	}
	rec := postBatchFindingDrop(s, todo, "放弃", true)
	var batch batchDecisionResponse
	if json.Unmarshal(rec.Body.Bytes(), &batch) != nil || batch.Failed != 1 || batchRecommendEligible(todo, a) {
		t.Fatalf("batch: %s", rec.Body.String())
	}
	round := a.AskedAt.UTC().Format(timeKeyLayout)
	items := mustJSON([]batchDecisionItem{{TodoID: todo.ID, Option: "放弃", ExpectedAskID: askDecisionPrefix + round, ExpectedAskedAt: round}})
	resp := pressBatchCard(t, s, map[string]any{"a": "batch_decide", "label": "Confirm", "items": string(items)}, "om_group")
	if resp.Toast == nil || resp.Toast.Type != "warning" {
		t.Fatalf("Lark batch: %+v", resp)
	}
	for _, told := range []bool{true, false} {
		if _, err := s.toolTaskDecided(t.Context(), "server", "conv1", mustJSON(map[string]any{"todo_id": todo.ID, "option": "放弃", "said": "放弃", "told_agent": told})); err == nil {
			t.Fatal("task_decided succeeded")
		}
	}
	worker := todo.Agents[0]
	at := a.AskedAt.Add(time.Second)
	s.agentDecisionSpoke(t.Context(), SessionRef{MachineID: worker.MachineID, SessionID: worker.SessionID}, at, "放弃")
	s.supervisorDecisionSpoke(t.Context(), SessionRef{MachineID: "server", SessionID: todo.Supervision.Supervisor}, at, "放弃", "fixture")
	if s.supervisorSettlePending(todo.ID, time.Now()) || !s.acceptReply(t.Context(), "om_reply", "放弃", false, a.MessageID) {
		t.Fatal("chat reply bypassed guard")
	}
	if r, err := s.acceptTryAs(t.Context(), todo.ID, "", true); err != nil || r.taken {
		t.Fatalf("default: %+v %v", r, err)
	}
	assertFindingDropStillPending(t, s, todo)
	s.handleTaskDeadline(t.Context(), todo.ID, a.AskedAt, time.Now())
	if len(issueDecisionRows(t, s, todo.ID)) != 0 || !askOf(s, todo.ID).AcceptedAt.IsZero() || len(sentToAgent(f)) != before {
		t.Fatal("automatic settlement or worker delivery")
	}
}

func TestStructuredFindingDropOnlySelectedOption(t *testing.T) {
	s, todo := findingTask(t, todoTestDB(t))
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs,
		{ID: "metrics", Summary: "Missing data", Next: "Restore data", Source: "report#metrics"},
		{ID: "other", Summary: "Other issue", Next: "Check another source", Source: "report#other"}})
	args := findingDropReview([]string{"logs", "metrics"})
	args["options"] = append(args["options"].([]DecisionOption), DecisionOption{Label: "只放弃其他项", LeadsTo: "保留日志和指标", DropsFindings: []string{"other"}})
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	a := askOf(s, todo.ID)
	// A finding reported again refuses only the option that drops it.
	report = reportFindings(t, s, todo, []investigationFinding{{ID: "other", Summary: "Other issue, on two hosts", Next: "Check another source", Source: "report#other"}})
	if rec := postAcceptFindingDrop(s, todo, a, "只放弃其他项", true); rec.Code < 400 || !strings.Contains(rec.Body.String(), "is missing or changed") {
		t.Fatalf("dropped a changed finding: %d %s", rec.Code, rec.Body.String())
	}
	assertFindingDropStillPending(t, s, todo)
	if rec := postAcceptFindingDrop(s, todo, a, "放弃", true); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	rows := issueDecisionRows(t, s, todo.ID)
	if len(rows) != 1 || !slices.Equal(rows[0].DropsFindings, []string{"logs", "metrics"}) {
		t.Fatalf("wrong selected scope: %+v", rows)
	}
	d := rows[0]
	for _, f := range report.Items {
		if got := taskapp.OwnerFindingDrop(d, d.ID, f.ID, f.ReportedAt); got != (f.ID != "other") {
			t.Errorf("finding %s allowed=%v", f.ID, got)
		}
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: "logs", Drop: d.ID}, findingDisposition{ID: "metrics", Drop: d.ID}, findingDisposition{ID: "other", Drop: d.ID}); err == nil {
		t.Fatal("unselected option released")
	}
}

// However a card's findings are spread over its options and whenever they were last reported, only an answer that drops findings needs the report current and each of its own findings unchanged since the card was asked. It records exactly those findings; every other answer settles the card and records none.
func TestStructuredFindingDropChecksOnlyTheChosenScope(t *testing.T) {
	s, _, todo := findingTaskWithHub(t, nil)
	holdFindingHandoffs(s)
	report, card := seedFindingDropAsk(t, s, todo, "", nil)
	card.MessageID, card.Messages = "", nil
	store := &memOwnerDropStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s.setStore(func() Store { return store })
	const missing = time.Duration(-1)
	rapid.Check(t, func(rt *rapid.T) {
		card.AskedAt = card.AskedAt.Add(time.Second) // a round of its own
		a, cur := *card, todoNow(s, todo.ID)
		a.Options = make([]DecisionOption, rapid.IntRange(2, 4).Draw(rt, "options"))
		for i := range a.Options {
			a.Options[i].Label = fmt.Sprint("option ", i)
		}
		v, r, unchanged := *cur.Supervision, report.Clone(), map[string]bool{}
		cur.Supervision, v.Investigation, r.Items = &v, r, nil
		for _, id := range []string{"logs", "metrics", "traces"} {
			o := &a.Options[rapid.IntRange(0, len(a.Options)-1).Draw(rt, id+" is dropped by")]
			o.DropsFindings = append(o.DropsFindings, id)
			// The ledger keeps microseconds, so a report within the card's own microsecond came before it.
			after := rapid.SampledFrom([]time.Duration{0, -time.Hour, time.Microsecond - 1, time.Microsecond, time.Hour, missing}).Draw(rt, id+" reported after the card")
			if unchanged[id] = after != missing && after < time.Microsecond; after != missing {
				r.Items = append(r.Items, recordedFinding{ID: id, ReportedAt: a.AskedAt.Add(after)})
			}
		}
		// Mostly a current report, where the chosen option and its findings' times decide.
		r.Stale = rapid.SampledFrom([]bool{false, false, false, true}).Draw(rt, "the worker resumed")
		r.Round -= rapid.SampledFrom([]int{0, 0, 0, 1}).Draw(rt, "rounds since the report")
		current, scope := !r.Stale && r.Round == v.Round, []string(nil)
		choice := rapid.SampledFrom([]string{"option 0", "option 1", "option 2", "option 3", "my own words"}).Draw(rt, "answer")
		freeText := choice == "my own words" && rapid.Bool().Draw(rt, "as text")
		i := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == choice })
		if i >= 0 {
			scope = a.Options[i].DropsFindings
		}
		noOption := i < 0 && !freeText
		refused := noOption || len(scope) > 0 && (!current || slices.ContainsFunc(scope, func(id string) bool { return !unchanged[id] }))
		store.decisions = nil
		acceptancetest.Put(s.accept, todo.ID, a)
		_, err := s.settleFindingDrop(withOwnerFindingDrop(t.Context()), cur, &a, choice, "", freeText)
		got, rows := askOf(s, todo.ID), store.decisions
		if (err != nil) != refused || errors.Is(err, errDecisionOption) != noOption || got.AcceptedAt.IsZero() != refused || (len(rows) == 0) != refused {
			rt.Fatalf("answer %q: err %v, %d decisions, want refused %t", choice, err, len(rows), refused)
		}
		if !refused && (len(rows) != 1 || !slices.Equal(rows[0].DropsFindings, scope) || (rows[0].SourceMessage != "") != (len(scope) > 0)) {
			rt.Fatalf("answer %q recorded %+v, want the scope %v", choice, rows, scope)
		}
	})
}

func TestStructuredFindingDropFullScope(t *testing.T) {
	s, _, todo := findingTaskWithHub(t, todoTestDB(t))
	var ids []string
	var findings []investigationFinding
	for i := range 30 {
		f := investigateLogs
		f.ID = fmt.Sprintf("finding%041d", i)
		ids = append(ids, f.ID)
		findings = append(findings, f)
	}
	reportFindings(t, s, todo, findings)
	args := findingDropReview(ids)
	args["options"].([]DecisionOption)[0].Label = strings.Repeat("Stop ", 6) + "now"
	if _, err := reviewErr(s, todo.ID, args); err != nil {
		t.Fatal(err)
	}
	a := askOf(s, todo.ID)
	app := s.todoAsks(t.Context())[todo.ID]
	o := app.Options[1]
	notice := decisionformat.FindingDropNotice(s.botLang(t.Context()), 1, a.Options[1])
	if !slices.Equal(o.DropsFindings, ids) || o.FindingDropNotice != notice || !strings.Contains(notice, strings.Join(ids, ", ")) ||
		app.Question != decisionFullQuestion(a)+"\n\n"+notice || o.LeadsTo != notice+"\n"+a.Options[1].LeadsTo {
		t.Fatalf("incomplete or duplicated fallback: %+v", app)
	}
	for _, el := range s.decisionConclusionCard(t.Context(), todo, *a).Body.Elements {
		if e, ok := el.(map[string]any); ok && e["tag"] == "markdown" && e["content"] == notice {
			return
		}
	}
	t.Fatal("full scope missing from unfolded card body")
}

func TestStructuredFindingDropRejectsMixedCard(t *testing.T) {
	for action, value := range map[string]any{
		"grants_execute":    true,
		"attests_delivery":  true,
		"follow_up_message": map[string]any{"channel": "larkcli", "identity": "bot", "target": "oc_example_group", "text": "Approved"},
	} {
		t.Run(action, func(t *testing.T) {
			s, _, todo := findingTaskWithHub(t, todoTestDB(t))
			reportFindings(t, s, todo, []investigationFinding{investigateLogs})
			args := findingDropReview([]string{"logs"})
			args["options"] = []map[string]any{
				{"label": "Stop", "leads_to": "End investigation", "drops_findings": []string{"logs"}},
				{"label": "Keep", "leads_to": "Continue", action: value},
			}
			args["recommend"] = "Stop"
			if _, err := reviewErr(s, todo.ID, args); err == nil || !strings.Contains(err.Error(), "drops_findings requires a separate card") {
				t.Fatalf("expected mixed card rejection, got %v", err)
			}
			if askOf(s, todo.ID) != nil {
				t.Fatal("mixed card was published")
			}
		})
	}
}

func postRouteFindingDrop(s *Service, todo Todo, a *acceptance.Ask, text string, owner bool) *httptest.ResponseRecorder {
	body := map[string]string{"todo_id": todo.ID, "asked_at": a.AskedAt.UTC().Format(timeKeyLayout), "text": text}
	return postFindingDrop(s, "assistant/conversations/"+url.PathEscape(todo.Origin)+"/route", body, owner)
}

// findingReportAges are the states a card's report can be in when the owner answers: current, or out of date because the
// worker started another turn or reported the finding again. refusal is what an option that drops the finding then gets.
var findingReportAges = []struct {
	name, refusal string
	age           func(*testing.T, *Service, Todo)
}{
	{"current", "", func(*testing.T, *Service, Todo) {}},
	{"worker_resumed", "requires a current investigation report", func(t *testing.T, s *Service, todo Todo) {
		s.supervisedWorking(t.Context(), todoNow(s, todo.ID))
	}},
	{"finding_changed", "is missing or changed", func(t *testing.T, s *Service, todo Todo) {
		changed := investigateLogs
		changed.Summary = "The log is missing on two hosts"
		reportFindings(t, s, todo, []investigationFinding{changed})
	}},
}

// holdFindingHandoffs keeps supervision signals in the queue, where waitForFindingHandoff looks for the owner's answer.
func holdFindingHandoffs(s *Service) {
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	s.supervise.stopped = true
}

func waitForFindingHandoff(t *testing.T, s *Service, row db.TodoDecisionRow) {
	t.Helper()
	waitFor(t, "the finding decision's supervisor handoff", func() bool {
		s.supervise.mu.Lock()
		defer s.supervise.mu.Unlock()
		signals := slices.Concat(slices.Collect(maps.Values(s.supervise.queued))...)
		return slices.ContainsFunc(slices.AppendSeq(signals, maps.Values(s.supervise.pending)), func(g superviseSignal) bool {
			return g.Todo == row.TodoID && g.Kind == sigIdle && g.Handoff && strings.Contains(g.Detail, row.ID) && strings.Contains(g.Detail, row.Choice)
		})
	})
}

func TestStructuredFindingDropCustomReplyForSupervisor(t *testing.T) {
	const customReply = "先只修第 1 项配置，其余暂不改文档"

	for _, tc := range []struct {
		name   string
		submit func(*Service, Todo, *acceptance.Ask, string, bool) *httptest.ResponseRecorder
	}{
		{"ask_route", func(s *Service, todo Todo, a *acceptance.Ask, text string, owner bool) *httptest.ResponseRecorder {
			return postAskFindingDrop(s, todo, a, string(mustJSON(map[string]string{"text": text})), owner)
		}},
		{"conversation_route", postRouteFindingDrop},
	} {
		for _, age := range findingReportAges {
			t.Run(tc.name+"/verified_custom_reply_recorded_for_supervisor/"+age.name, func(t *testing.T) {
				s, f, todo := findingTaskWithHub(t, todoTestDB(t))
				holdFindingHandoffs(s)
				opts := findingDropReview([]string{investigateLogs.ID})["options"].([]DecisionOption)
				report, a := seedFindingDropAsk(t, s, todo, "保留", opts)
				age.age(t, s, todo)
				before := len(sentToAgent(f))

				rec := tc.submit(s, todo, a, customReply, true)
				if rec.Code != http.StatusOK {
					t.Fatalf("custom reply = %d %s", rec.Code, rec.Body.String())
				}
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["delivered"] != "none" {
					t.Fatalf("expected delivered=none, got %s", rec.Body.String())
				}
				if len(sentToAgent(f)) != before {
					t.Fatalf("custom reply reached the worker: %d sends", len(sentToAgent(f))-before)
				}
				rows := issueDecisionRows(t, s, todo.ID)
				if len(rows) != 1 {
					t.Fatalf("decisions = %+v", rows)
				}
				row := rows[0]
				if row.Source != db.DecisionManual || row.Choice != customReply || len(row.DropsFindings) != 0 || row.SourceMessage != "" {
					t.Fatalf("unexpected non-drop custom decision = %+v", row)
				}
				if taskapp.OwnerFindingDrop(row, row.ID, investigateLogs.ID, report.ReportedAt) {
					t.Fatalf("custom text unexpectedly satisfied OwnerFindingDrop: %+v", row)
				}
				if _, err := confirmTestFindings(s, todo.ID, report.Version, findingDisposition{ID: investigateLogs.ID, Drop: row.ID}); err == nil {
					t.Fatal("custom text decision unlocked finding drop")
				}
				if got := askOf(s, todo.ID); got == nil || got.AcceptedAt.IsZero() || got.TextDelivery != acceptance.TextRecorded {
					t.Fatalf("card was not settled for supervisor follow-up: %+v", got)
				}
				waitForFindingHandoff(t, s, row)
			})
		}

		t.Run(tc.name+"/rejects_unverified_caller", func(t *testing.T) {
			s, _, todo := findingTaskWithHub(t, todoTestDB(t))
			opts := findingDropReview([]string{investigateLogs.ID})["options"].([]DecisionOption)
			_, a := seedFindingDropAsk(t, s, todo, "保留", opts)

			rec := tc.submit(s, todo, a, customReply, false)
			if rec.Code < 400 {
				t.Fatalf("unverified custom reply = %d %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), i18n.T(i18n.En, "assistant-reports.finding_drop_owner_required")) {
				t.Fatalf("expected finding_drop_owner_required, got %d %s", rec.Code, rec.Body.String())
			}
			assertFindingDropStillPending(t, s, todo)
		})

		t.Run(tc.name+"/rejects_drop_option_text", func(t *testing.T) {
			s, _, todo := findingTaskWithHub(t, todoTestDB(t))
			opts := findingDropReview([]string{investigateLogs.ID})["options"].([]DecisionOption)
			_, a := seedFindingDropAsk(t, s, todo, "保留", opts)

			for _, text := range []string{"放弃", "「放弃」", "放弃。"} {
				rec := tc.submit(s, todo, a, text, true)
				wantCode := http.StatusBadRequest
				if tc.name == "conversation_route" {
					wantCode = http.StatusConflict
				}
				if rec.Code != wantCode {
					t.Fatalf("drop label text %q = %d %s, want %d", text, rec.Code, rec.Body.String(), wantCode)
				}
				if !strings.Contains(rec.Body.String(), i18n.T(i18n.En, "assistant-reports.finding_drop_text_cannot_drop")) {
					t.Fatalf("drop label text %q missing finding_drop_text_cannot_drop: %s", text, rec.Body.String())
				}
				assertFindingDropStillPending(t, s, todo)
			}
		})
	}
}
