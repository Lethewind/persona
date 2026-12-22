//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func findingHTTP(s *Service, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(RoleHeader, roleFull)
	s.ServeHTTP(rec, req)
	return rec
}

func findingHTTPPass(s *Service, id string, ask *acceptAsk) *httptest.ResponseRecorder {
	return findingHTTP(s, http.MethodPost, "/api/v1/todos/"+id+"/accept", `{"asked_at":"`+ask.AskedAt.UTC().Format(timeKeyLayout)+`"}`)
}

func setFindingTestCriterion(t *testing.T, s *Service, id, criterion string) {
	t.Helper()
	if _, _, err := s.updateSupervision(context.Background(), id, func(v *Supervision) bool {
		v.DoneWhen = append(v.DoneWhen, criterion)
		return true
	}); err != nil {
		t.Fatal(err)
	}
}

func optIntoFindingReports(t *testing.T, s *Service, id string) {
	t.Helper()
	if _, _, err := s.updateSupervision(context.Background(), id, func(v *Supervision) bool {
		if v.Investigation != nil {
			return false
		}
		v.Investigation = &investigationFindings{Required: true}
		return true
	}); err != nil {
		t.Fatal(err)
	}
}

func completeTestFinding(t *testing.T, s *Service, id string, version uint64, finding investigationFinding, evidence string) {
	t.Helper()
	setFindingTestCriterion(t, s, id, finding.Next)
	if _, err := reviewErr(s, id, map[string]any{
		"verdict":         reviewFindings,
		"findings_review": findingReview{Version: version, Dispositions: []findingDisposition{{ID: finding.ID, Done: evidence}}},
		"checks":          []ReviewCheck{{Criterion: finding.Next, Met: true, Evidence: evidence}},
	}); err != nil {
		t.Fatal(err)
	}
}

var (
	investigateRollout = investigationFinding{ID: "rollout", Summary: "External rollout", Next: "Check rollout result", Source: "report#rollout"}
)

func TestInvestigationGuardSupervisorMessages(t *testing.T) {
	e := directionTitleEnv(t)
	s := e.s
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) { v.Former = []FormerMain{{SessionID: "old_main", MachineID: "server"}} })
	e.f.setSessions("server",
		proto.Session{SessionID: "live_chat", Assistant: true, Title: "Release notes"},
		proto.Session{SessionID: "untitled_chat", Assistant: true, Title: "Claude Code"},
		proto.Session{SessionID: "internal_ref", Assistant: true, Title: "internal_ref"})
	for _, tc := range []struct {
		name, supervisor, label string
		lang                    i18n.Lang
		legacy                  bool
	}{
		{"direction", "lead0001", "Platform supervisor", i18n.En, false},
		{"main_en", "conv_main", "Main chat", i18n.En, false},
		{"main_zh", "conv_main", "主对话", i18n.ZhHans, false}, // i18n-ignore: expected translation
		{"main_ja", "conv_main", "メインチャット", i18n.Ja, false}, // i18n-ignore: expected translation
		{"former_main", "old_main", "Main chat", i18n.En, false},
		{"legacy_assignment", "side0001", "Main chat", i18n.En, true},
		{"stored_title", "side0001", "1117 | 研究 | A question", i18n.En, false}, // i18n-ignore: stored title fixture
		{"live_title", "live_chat", "Release notes", i18n.En, false},
		{"missing_title", "unknown_chat", "", i18n.En, false},
		{"default_title", "untitled_chat", "", i18n.En, false},
		{"id_as_title", "internal_ref", "", i18n.En, false},
		{"no_supervisor", "", "", i18n.En, false},
		{"leader_agent_ref", "server/lead0001", "", i18n.En, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, guard := range []struct {
				key       string
				confirmed uint64
			}{
				{"investigation_review_required", 0},
				{"investigation_findings_open", 1},
			} {
				v := &Supervision{Supervisor: tc.supervisor, Investigation: &investigationFindings{
					Version: 1, Confirmed: guard.confirmed, Items: []recordedFinding{{investigationFinding: investigateLogs}},
				}}
				if !tc.legacy {
					v.SupervisorSource = "plan"
				}
				// Attribution and the origin can differ from the supervisor that must act now.
				todo := Todo{DirectionID: "lead0001", Origin: "lead0001", Supervision: v}
				err := s.investigationTransitionError(ctx, todo, v, nil)
				var msg *i18n.Message
				if !isInvestigationGuardError(err) || !errors.As(err, &msg) {
					t.Fatalf("closure returned a different error family: %v", err)
				}
				wantKey := "assistant-tasks." + guard.key
				if tc.label != "" {
					wantKey += "_by_supervisor"
				}
				if msg.Key != wantKey {
					t.Errorf("message key = %q, want %q (%s)", msg.Key, wantKey, err)
				}
				text := i18n.Localize(err, tc.lang)
				if tc.label != "" && !strings.Contains(text, tc.label) {
					t.Errorf("%s message = %q, want supervisor %q", guard.key, text, tc.label)
				}
				if tc.label == "" && tc.supervisor != "" && strings.Contains(text, tc.supervisor) {
					t.Errorf("unnamed message exposed supervisor reference: %q", text)
				}
				if guard.confirmed != 0 && !strings.Contains(text, "logs (Missing detailed log)") {
					t.Errorf("open-findings message omitted the finding: %q", text)
				}
			}
		})
	}
}

func TestInvestigationGuardSupervisorHTTP(t *testing.T) {
	s, _, todo := acceptedForUserCheck(t)
	optIntoFindingReports(t, s, todo.ID)
	findings := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	ask := askOf(s, todo.ID)
	if ask == nil {
		t.Fatal("no verification request")
	}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	for _, tc := range []struct {
		name, method, suffix, requestRole, payload, wantCode string
		status                                               int
	}{
		{"patch", http.MethodPatch, "", roleFull, `{"done":true}`, "outside_decision_pending", http.StatusConflict},
		{"extension_patch", http.MethodPatch, "", roleExtension, `{"done":true}`, "outside_decision_pending", http.StatusConflict},
		{"accept", http.MethodPost, "/accept", roleFull, `{"asked_at":"` + ask.AskedAt.UTC().Format(timeKeyLayout) + `"}`, "investigation_findings_pending", http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := http.NewRequestWithContext(t.Context(), tc.method, server.URL+"/api/v1/todos/"+todo.ID+tc.suffix, strings.NewReader(tc.payload))
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set(RoleHeader, tc.requestRole)
			res, err := server.Client().Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			var body struct{ Code, Error, Delivered string }
			if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != tc.status || body.Code != tc.wantCode {
				t.Fatalf("status = %d, body = %+v, want %d %s", res.StatusCode, body, tc.status, tc.wantCode)
			}
			if got := strings.Contains(body.Error, "Main chat"); got != (tc.requestRole == roleFull) {
				t.Errorf("unexpected supervisor visibility for %s: %q", tc.requestRole, body.Error)
			}
			if tc.method == http.MethodPost && body.Delivered != "none" {
				t.Errorf("failed accept delivered = %q, want none", body.Delivered)
			}
			if current := askOf(s, todo.ID); current == nil || !current.AcceptedAt.IsZero() || todoNow(s, todo.ID).DoneAt != nil {
				t.Error("the refused request consumed the ask or closed the to-do")
			}
		})
	}
	// #33522 reverses this: an explicit supervisor park passes the unconfirmed-report gate without
	// writing state, so the owner Pass flow below still runs; the tool watch path is tested separately.
	mustDo(t, s.investigationTransitionError(t.Context(), todoNow(s, todo.ID), todoNow(s, todo.ID).Supervision, &ParkEvidence{SupervisorInitiated: true}))
	completeTestFinding(t, s, todo.ID, findings.Version, investigateLogs, "Verified request log exists.")
	res := answerAsk(s, todo.ID, map[string]string{})
	if res.Code != http.StatusOK || todoNow(s, todo.ID).DoneAt == nil {
		t.Fatalf("accept after disposition = %d %s", res.Code, res.Body)
	}
}

func TestInvestigationFindingsParkAndAcceptRequireEveryDisposition(t *testing.T) {
	ctx := context.Background()
	s, f, todo := findingTaskWithHub(t, todoTestDB(t))
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	park := waitingPark()
	accept := map[string]any{"verdict": reviewAccepted, "note": "The report is delivered."}
	mustBlock := func(args map[string]any, reason string) {
		t.Helper()
		if _, err := reviewErr(s, todo.ID, args); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("review should fail with %q, got %v", reason, err)
		}
		got := todoNow(s, todo.ID)
		if got.DoneAt != nil || got.Supervision.State != "" || len(got.Supervision.Reviews) != 0 {
			t.Fatalf("refused review wrote state: %+v", got.Supervision)
		}
	}
	mustBlock(park, "Review the current investigation")
	r := reportFindings(t, s, todo, []investigationFinding{investigateRollout, investigateLogs})
	if again := reportFindings(t, s, todo, []investigationFinding{investigateRollout}); again.Version != r.Version || len(again.Items) != 2 {
		t.Fatalf("replayed subset changed the list: %+v", again)
	}
	mustDo(t, s.investigationTransitionError(ctx, todoNow(s, todo.ID), todoNow(s, todo.ID).Supervision, &ParkEvidence{SupervisorInitiated: true}))
	if _, err := confirmTestFindings(s, todo.ID, r.Version+1); err == nil || !strings.Contains(err.Error(), "current version") {
		t.Fatalf("stale review result: %v", err)
	}
	if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: "rollout", WaitTarget: "design team"}); err != nil {
		t.Fatal(err)
	}
	mustDo(t, s.investigationTransitionError(ctx, todoNow(s, todo.ID), todoNow(s, todo.ID).Supervision, &ParkEvidence{SupervisorInitiated: true}))
	follow, err := s.newTodo(ctx, "Investigate logs", "", "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	after := []string{todo.ID}
	if _, err := s.editTodo(ctx, follow.ID, db.TodoEdit{After: &after}); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: "logs", FollowUp: follow.ID}); err == nil || !strings.Contains(err.Error(), `verdict="findings"`) || strings.Contains(err.Error(), `verdict="accepted"`) {
		t.Fatalf("expected a findings retry for an unsupervised successor: %v", err)
	}
	if err := s.superviseTodo(ctx, follow.ID, "conv1", []string{investigateLogs.Next}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: "logs", FollowUp: follow.ID}); err != nil {
		t.Fatal(err)
	}
	mustBlock(accept, "rollout (External rollout)")
	if _, err := reviewErr(s, todo.ID, park); err != nil {
		t.Fatal(err)
	}
	if got := todoNow(s, todo.ID); got.Supervision.state(got) != reviewParked || got.DoneAt != nil {
		t.Fatalf("valid park did not stick: %+v", got.Supervision)
	}
	if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: "rollout", Done: "   "}); err == nil {
		t.Fatal("blank done_evidence was accepted as completion evidence")
	}
	completeTestFinding(t, s, todo.ID, r.Version, investigateRollout, "Observed the new rollout result.")
	accept["checks"] = completeReviewChecks(todoNow(s, todo.ID))
	if _, err := reviewErr(s, todo.ID, accept); err != nil {
		t.Fatal(err)
	}
	if got := todoNow(s, todo.ID); got.DoneAt == nil {
		t.Fatal("investigation did not close after disposition")
	}
	rows, err := s.supervisionDB().ListTodoSupervision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.TodoID == todo.ID {
			found = true
			got := supervisionFromRow(row).Investigation
			if got == nil || len(got.Items) != 2 || got.Items[1].Disposition.FollowUp != follow.ID {
				t.Fatalf("durable handoff was lost: %+v", got)
			}
		}
	}
	if !found {
		t.Fatal("investigation ledger did not survive a database read")
	}
	if _, err := reviewErr(s, follow.ID, map[string]any{"verdict": reviewCancelled, "note": "Cancel"}); err == nil {
		t.Fatal("cancelling an unresolved receiver concealed the handoff")
	}
	if _, err := reviewErr(s, follow.ID, map[string]any{"verdict": reviewAccepted, "checks": completeReviewChecks(todoNow(s, follow.ID))}); err != nil {
		t.Fatal(err)
	}
	if got := todoNow(s, follow.ID); got.DoneAt == nil {
		t.Fatal("a completed handoff could not close")
	}
}

func TestInvestigationFindingsOwnerPassRemainsAnswerable(t *testing.T) {
	ctx := context.Background()
	s, _, todo := acceptedForUserCheck(t)
	optIntoFindingReports(t, s, todo.ID)
	r := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	ask := askOf(s, todo.ID)
	if ask == nil {
		t.Fatal("no verification request")
	}
	if result, err := s.acceptTry(ctx, todo.ID, ask.MessageID); err == nil || result.taken {
		t.Fatalf("unconfirmed findings were passed: %+v, %v", result, err)
	}
	if current := askOf(s, todo.ID); current == nil || !current.AcceptedAt.IsZero() {
		t.Fatal("blocked Pass consumed the verification request")
	}
	completeTestFinding(t, s, todo.ID, r.Version, investigateLogs, "Verified request log exists.")
	if result, err := s.acceptTry(ctx, todo.ID, ask.MessageID); err != nil || !result.taken {
		t.Fatalf("owner could not Pass after disposition: %+v, %v", result, err)
	}
}

func TestInvestigationFindingsAutomaticParkAndClosure(t *testing.T) {
	ctx := context.Background()
	s, _, todo, c, at := automaticFixture(t, automaticCloseout("deployment rollout-42", "build https://example.org/deployments/rollout-42", nil))
	_, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.Supervisor = "conv1"
		v.Investigation = &investigationFindings{Version: 1, Confirmed: 1, ReportedAt: time.Now().UTC(),
			Items: []recordedFinding{{investigationFinding: investigateLogs}}}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	todo = todoNow(s, todo.ID)
	if s.parkCloseout(ctx, todo, c, at) {
		t.Fatal("automatic park hid an unresolved finding")
	}
	if closed, err := s.autoDoneTodo(ctx, todo.ID, "complete", at); err == nil || closed {
		t.Fatalf("automatic completion ignored finding: %t %v", closed, err)
	}
	yes := true
	if _, err := s.editTodo(ctx, todo.ID, db.TodoEdit{Done: &yes}); err == nil {
		t.Fatal("manual completion ignored finding")
	}
	setFindingTestCriterion(t, s, todo.ID, investigateLogs.Next)
	evidence := "Found and verified the trace."
	review := &findingReview{Version: 1, Dispositions: []findingDisposition{{ID: "logs", Done: evidence}}}
	checks := []ReviewCheck{{Criterion: investigateLogs.Next, Met: true, Evidence: evidence}}
	if _, err := s.reviewInvestigationFindings(ctx, todo, review, checks, "conv1", func(Todo) bool { return true }); err != nil {
		t.Fatal(err)
	}
	todo = todoNow(s, todo.ID)
	if !s.parkCloseout(ctx, todo, c, at) {
		t.Fatal("resolved investigation could not park on documented external wait")
	}
}

func TestInvestigationFindingsFreshReportAndOwnerDrop(t *testing.T) {
	ctx := context.Background()
	d := todoTestDB(t)
	s, todo := findingTask(t, d)
	first := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	if _, err := confirmTestFindings(s, todo.ID, first.Version); err != nil {
		t.Fatal(err)
	}
	s.supervisedWorking(ctx, todoNow(s, todo.ID))
	next := reportFindings(t, s, todo, []investigationFinding{})
	if next.Version <= first.Version || len(next.Items) != 1 {
		t.Fatalf("new report lost its earlier unresolved finding: %+v", next)
	}
	if _, err := confirmTestFindings(s, todo.ID, first.Version); err == nil {
		t.Fatal("confirmed a superseded version after a new report was recorded")
	}
	writeDrop := func(id, source string) {
		t.Helper()
		if _, err := s.insertDecision(ctx, d, db.TodoDecisionRow{
			ID: id, TodoID: todo.ID, Question: "Drop investigation finding logs?", Choice: "Drop",
			Reason: "This sample is no longer used.", Source: source, SourceMachine: "box", SourceSession: "conv1", CreatedAt: decisionNow(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	writeDrop("dec_finding_by_agent", db.DecisionAgent)
	if _, err := confirmTestFindings(s, todo.ID, next.Version, findingDisposition{ID: "logs", Drop: "dec_finding_by_agent"}); err == nil {
		t.Fatal("an agent's decision dropped the finding")
	}
	writeDrop("dec_relayed_as_manual", db.DecisionManual)
	if _, err := confirmTestFindings(s, todo.ID, next.Version, findingDisposition{ID: "logs", Drop: "dec_relayed_as_manual"}); err == nil {
		t.Fatal("a model-attributed manual record dropped the finding")
	}
	request := httptest.NewRequest("POST", "/api/v1/todos/"+todo.ID+"/decisions",
		strings.NewReader(`{"question":"Drop investigation finding logs?","choice":"Drop","reason":"This sample is no longer used."}`))
	request.Header.Set(RoleHeader, roleFull)
	request.Header.Set(assistantwire.PersonHeader, "1")
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	var owner struct {
		Decision db.TodoDecisionRow `json:"decision"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &owner) != nil || owner.Decision.ID == "" {
		t.Fatalf("owner manual decision was not recorded: %d %s", response.Code, response.Body)
	}
	if _, err := confirmTestFindings(s, todo.ID, next.Version, findingDisposition{ID: "logs", Drop: owner.Decision.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": reviewAccepted, "note": "Report accepted."}); err != nil {
		t.Fatal(err)
	}
}

func TestInvestigationFindingsExplicitEmptyAndLegacy(t *testing.T) {
	s, f, todo := findingTaskWithHub(t, nil)
	f.setSessions("box", reviewWorker(proto.StatusIdle))
	r := reportFindings(t, s, todo, []investigationFinding{})
	if _, err := confirmTestFindings(s, todo.ID, r.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, todo.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
	legacy, _, old := newSupervisedService(t)
	if old.Supervision.Investigation != nil {
		t.Fatal("ordinary task unexpectedly requires an investigation report")
	}
	if _, err := reviewErr(legacy, old.ID, waitingPark()); err != nil {
		t.Fatal(err)
	}
}

func TestInvestigationFindingsStaleDeadWorkerRecovery(t *testing.T) {
	ctx := context.Background()

	t.Run("orphaned_stale_findings_allow_review_and_brief_accept_422_then_200", func(t *testing.T) {
		s, _, todo := acceptedForUserCheck(t)
		optIntoFindingReports(t, s, todo.ID)
		r := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		s.supervisedWorking(ctx, todoNow(s, todo.ID))
		if got := todoNow(s, todo.ID).Supervision.Investigation; !got.Stale {
			t.Fatal("expected findings to be marked stale")
		}
		ask := askOf(s, todo.ID)
		if ask == nil {
			t.Fatal("missing user_check acceptance ask")
		}
		// Before orphan watch, worker is not known gone, so HTTP Pass must still fail with 422 (never 502).
		reqBody := `{"asked_at":"` + ask.AskedAt.UTC().Format(timeKeyLayout) + `"}`
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/accept", strings.NewReader(reqBody)))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("HTTP /accept with pending findings = %d %s, want 422", rec.Code, rec.Body.String())
		}
		var errBody map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
			t.Fatalf("decode 422 body: %v", err)
		}
		if errBody["code"] != "investigation_findings_pending" || errBody["delivered"] != "none" {
			t.Fatalf("unexpected 422 body: %+v", errBody)
		}

		// Once orphanWatch marks the unlisted agent as orphanClosed, the supervisor can review and dispose of stale findings.
		s.orphanWatch(ctx, time.Now().Add(orphanReconnectWait+time.Minute))
		if o, ok := s.orphanOf(todo.ID); !ok || o.Reason != orphanClosed {
			t.Fatalf("expected orphanClosed, got %+v ok=%v", o, ok)
		}
		completeTestFinding(t, s, todo.ID, r.Version, investigateLogs, "Verified follow-up coverage.")
		got := todoNow(s, todo.ID).Supervision.Investigation
		if got.Stale || got.Confirmed != r.Version {
			t.Fatalf("stale review did not restore current confirmed findings: %+v", got)
		}

		rec2 := httptest.NewRecorder()
		s.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/accept", strings.NewReader(reqBody)))
		if rec2.Code != http.StatusOK {
			t.Fatalf("HTTP /accept after stale findings disposition = %d %s, want 200", rec2.Code, rec2.Body.String())
		}
		if todoNow(s, todo.ID).DoneAt == nil {
			t.Fatal("to-do did not close after owner Pass")
		}
	})

	t.Run("stopped_worker_allows_stale_cancel_while_handoff_receiver_stays_protected", func(t *testing.T) {
		s, f, todo := findingTaskWithHub(t, todoTestDB(t))
		r := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
		follow, err := s.newTodo(ctx, "Follow up logs", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, follow.ID, "conv1", []string{investigateLogs.Next}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: "logs", FollowUp: follow.ID}); err != nil {
			t.Fatal(err)
		}
		s.supervisedWorking(ctx, todoNow(s, todo.ID))
		// Mark the worker archived so todoAgentStopped confirms no live worker remains.
		worker := todoNow(s, todo.ID).Agents[0]
		f.mu.Lock()
		f.sessions[worker.MachineID] = []proto.Session{{SessionID: worker.SessionID, Archived: true}}
		f.mu.Unlock()

		if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": reviewCancelled, "note": "Findings already tracked in follow-up"}); err != nil {
			t.Fatalf("cancelling stale investigation with dead worker failed: %v", err)
		}
		closed := todoNow(s, todo.ID)
		if closed.DoneAt == nil || closed.DoneBy != db.DoneByCancelled {
			t.Fatalf("expected cancelled closed todo, got done_at=%v done_by=%q", closed.DoneAt, closed.DoneBy)
		}
		// Handoff receiver still cannot be cancelled without completion evidence.
		if _, err := reviewErr(s, follow.ID, map[string]any{"verdict": reviewCancelled, "note": "Drop receiver"}); err == nil {
			t.Fatal("cancelling unresolved handoff receiver unexpectedly succeeded")
		}
	})

}

func TestInvestigationFindingsStaleLiveWorkerReview(t *testing.T) {
	s, todo, report := staleFindingsWithLiveWorker(t)
	accept := map[string]any{"verdict": reviewAccepted, "note": "Accept reviewed findings"}
	if _, err := reviewErr(s, todo.ID, accept); err == nil || !strings.Contains(err.Error(), "Review the current investigation") {
		t.Fatalf("accepting unreviewed stale findings: %v", err)
	}
	if _, err := confirmTestFindings(s, todo.ID, report.Version+1); err == nil || !strings.Contains(err.Error(), "current version") {
		t.Fatalf("review with a mismatched version: %v", err)
	}
	if got := todoNow(s, todo.ID).Supervision.Investigation; !got.Stale || got.Confirmed == report.Version {
		t.Fatalf("mismatched review changed findings: %+v", got)
	}
	const evidence = "Verified the log source."
	completeTestFinding(t, s, todo.ID, report.Version, investigateLogs, evidence)
	conflicting := findingDisposition{ID: investigateLogs.ID, Done: evidence, WaitTarget: "another team"}
	if _, err := confirmTestFindings(s, todo.ID, report.Version, conflicting); err == nil ||
		!strings.Contains(err.Error(), "only one disposition") {
		t.Fatalf("review with an invalid disposition: %v", err)
	}
	got := todoNow(s, todo.ID).Supervision.Investigation
	if got.Stale || got.Confirmed != report.Version || got.Items[0].Disposition.Done != evidence {
		t.Fatalf("expected confirmed findings with a disposition: %+v", got)
	}
}

func TestInvestigationFindingsStaleLiveWorkerCancel(t *testing.T) {
	s, todo, _ := staleFindingsWithLiveWorker(t)
	yes := true
	if _, err := s.editTodo(context.Background(), todo.ID, db.TodoEdit{Done: &yes}); err == nil {
		t.Fatal("manual completion bypassed the stale findings guard")
	}
	if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": reviewCancelled, "note": "Stop this investigation"}); err != nil {
		t.Fatalf("cancelling stale investigation with a live worker: %v", err)
	}
	closed := todoNow(s, todo.ID)
	if closed.DoneAt == nil || closed.DoneBy != db.DoneByCancelled || !closed.Supervision.Investigation.Stale {
		t.Fatalf("expected cancelled to-do preserving stale findings, got done_at=%v done_by=%q findings=%+v",
			closed.DoneAt, closed.DoneBy, closed.Supervision.Investigation)
	}
}

func staleFindingsWithLiveWorker(t *testing.T) (*Service, Todo, *investigationFindings) {
	t.Helper()
	ctx := context.Background()
	s, f, todo := findingTaskWithHub(t, todoTestDB(t))
	worker := todo.Agents[0]
	f.mu.Lock()
	f.sessions[worker.MachineID] = []proto.Session{{SessionID: worker.SessionID, Status: proto.StatusWorking}}
	f.mu.Unlock()
	report := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	s.supervisedWorking(ctx, todoNow(s, todo.ID))
	todo = todoNow(s, todo.ID)
	if got := todo.Supervision.Investigation; !got.Stale || got.Version != report.Version {
		t.Fatalf("expected the recorded version to become stale: %+v", got)
	}
	if _, gone := s.investigationWorkerGone(ctx, todo); gone {
		t.Fatal("test requires a worker that is still live")
	}
	return s, todo, report
}

func TestInvestigationAcceptanceRequiresFindingDecisionDestination(t *testing.T) {
	s, todo := findingTask(t, nil)
	finding := investigateLogs
	r := reportFindings(t, s, todo, []investigationFinding{finding})
	accept := func() error {
		_, err := reviewErr(s, todo.ID, map[string]any{"verdict": reviewAccepted, "user_check": true})
		return err
	}
	if err := accept(); err == nil {
		t.Fatal("unreviewed investigation accepted for verification")
	}
	decision := createRequestAndPiece(t, s, "conv1", "Decide investigation follow-up", "", todo.ID, nil)
	disposition := findingDisposition{ID: finding.ID, NeedsUser: decision.ID}
	if _, err := confirmTestFindings(s, todo.ID, r.Version, disposition); err == nil {
		t.Fatal("recorded a destination without a decision card")
	}
	if err := accept(); err == nil {
		t.Fatal("a to-do without an owner decision card satisfied the disposition")
	}
	if _, err := reviewErr(s, decision.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict": "needs_user", "why_owner": "irreversible", "reason": finding.Next, "recommend": "Proceed",
		"options":         []DecisionOption{{Label: "Proceed", LeadsTo: "Start the follow-up"}, {Label: "Drop", LeadsTo: "Leave it as is"}},
		"cost_of_waiting": "The follow-up remains open",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmTestFindings(s, todo.ID, r.Version, disposition); err != nil {
		t.Fatal(err)
	}
	if err := accept(); err != nil {
		t.Fatalf("valid owner decision did not satisfy finding: %v", err)
	}
	ask := askOf(s, todo.ID)
	if ask == nil {
		t.Fatal("no verification request")
	}
	if got, err := s.acceptTry(t.Context(), todo.ID, ask.MessageID); err != nil || !got.taken {
		t.Fatalf("owner could not verify investigation: %+v %v", got, err)
	}
	child := todoNow(s, decision.ID)
	if ask, ok := s.askCopy(decision.ID); !ok || !decisionOpen(&ask, child) {
		t.Fatal("accepting the investigation retired the separate decision")
	}
}

func TestInvestigationFindingsResumedOwnerPassStillChecksFindings(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name  string
		state string
	}{
		{name: "resumed_pass_while_user_check_and_done", state: reviewUserCheck},
		{name: "resumed_pass_while_accepted_unverified_and_done", state: reviewAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, todo := acceptedForUserCheck(t)
			optIntoFindingReports(t, s, todo.ID)
			r := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
			ask := askOf(s, todo.ID)
			if ask == nil {
				t.Fatal("no verification request")
			}
			now := time.Now().UTC()
			s.accept.mu.Lock()
			s.accept.asks[todo.ID].AcceptedAt = now
			s.accept.mu.Unlock()
			s.todos.mu.Lock()
			s.todos.todos[todo.ID].DoneAt = &now
			s.todos.todos[todo.ID].Supervision.State = tc.state
			s.todos.todos[todo.ID].stageVerified = false
			s.todos.mu.Unlock()

			result, err := s.acceptTry(ctx, todo.ID, "")
			if err == nil || !isInvestigationGuardError(err) || result.taken {
				t.Fatalf("resumed Pass bypassed investigation check: result=%+v err=%v", result, err)
			}
			afterBlocked := todoNow(s, todo.ID)
			if afterBlocked.Supervision.State != tc.state || afterBlocked.stageVerified {
				t.Fatalf("blocked resumed Pass mutated task state: state=%q stageVerified=%v", afterBlocked.Supervision.State, afterBlocked.stageVerified)
			}

			completeTestFinding(t, s, todo.ID, r.Version, investigateLogs, "Verified request log exists.")
			result, err = s.acceptTry(ctx, todo.ID, "")
			if err != nil || !result.taken {
				t.Fatalf("resumed Pass failed after findings disposition: result=%+v err=%v", result, err)
			}
			afterOK := todoNow(s, todo.ID)
			if afterOK.Supervision.State != reviewAccepted || !afterOK.stageVerified {
				t.Fatalf("resumed Pass did not finish verification: state=%q stageVerified=%v", afterOK.Supervision.State, afterOK.stageVerified)
			}
			// Already fully processed Pass stays idempotent.
			again, err := s.acceptTry(ctx, todo.ID, "")
			if err != nil || again.taken {
				t.Fatalf("completed Pass was not idempotent: result=%+v err=%v", again, err)
			}
		})
	}
}

func TestInvestigationFindingsParentDeleteBlockedUntilFollowUpResolved(t *testing.T) {
	ctx := context.Background()
	s, todo := findingTask(t, todoTestDB(t))
	r := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	follow, err := s.newTodo(ctx, "Follow up missing log", "", "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, follow.ID, "conv1", []string{investigateLogs.Next}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: "logs", FollowUp: follow.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": reviewAccepted, "note": "Handed off"}); err != nil {
		t.Fatal(err)
	}

	if err := s.deleteTodo(ctx, todo.ID); err == nil || !isInvestigationGuardError(err) {
		t.Fatalf("deleting parent with unresolved follow-up succeeded or wrong error: %v", err)
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/todos/"+todo.ID, nil)
	req.Header.Set(RoleHeader, roleFull)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("DELETE parent with unresolved follow-up = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if _, ok := s.todoNow(todo.ID); !ok {
		t.Fatal("parent todo was deleted while follow-up remained unresolved")
	}
	if _, err := reviewErr(s, follow.ID, map[string]any{"verdict": reviewCancelled, "note": "Drop follow-up"}); err == nil {
		t.Fatal("cancelling unresolved follow-up unexpectedly succeeded")
	}

	if _, err := reviewErr(s, follow.ID, map[string]any{"verdict": reviewAccepted, "checks": completeReviewChecks(todoNow(s, follow.ID))}); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteTodo(ctx, todo.ID); err != nil {
		t.Fatalf("deleting parent after follow-up resolved failed: %v", err)
	}
}

type investigationConnectedDevices struct {
	*fakeDevices
	mu   sync.Mutex
	conn map[string]time.Time
}

func (d *investigationConnectedDevices) setConn(id string, at time.Time) {
	d.mu.Lock()
	if d.conn == nil {
		d.conn = map[string]time.Time{}
	}
	d.conn[id] = at
	d.mu.Unlock()
}

func (d *investigationConnectedDevices) ConnectedAt(id string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.conn[id]
}

func (d *investigationConnectedDevices) List() []devices.Summary {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]devices.Summary, 0, len(d.conn))
	for id := range d.conn {
		out = append(out, devices.Summary{ID: id, Name: id, Online: true, Reachable: true})
	}
	return out
}

func (d *investigationConnectedDevices) Summary(id string) (devices.Summary, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.conn[id]; !ok {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, true
}

func TestInvestigationFindingsWorkerGoneFailClosedOnUnknownAndReconnect(t *testing.T) {
	ctx := context.Background()

	t.Run("unknown_machine_stays_fail_closed", func(t *testing.T) {
		s, f, todo := findingTaskWithHub(t, nil)
		worker := todo.Agents[0]
		f.mu.Lock()
		delete(f.sessions, worker.MachineID)
		f.mu.Unlock()

		if !s.todoAgentLiveListed(ctx, worker) {
			t.Fatal("todoAgentLiveListed treated ErrNoDevice as dead")
		}
		if _, gone := s.investigationWorkerGone(ctx, todo); gone {
			t.Fatal("investigationWorkerGone treated ErrNoDevice as dead")
		}
	})

	t.Run("unlisted_session_without_orphan_stays_fail_closed", func(t *testing.T) {
		s, f, todo := findingTaskWithHub(t, nil)
		worker := todo.Agents[0]
		f.mu.Lock()
		f.sessions[worker.MachineID] = []proto.Session{}
		f.mu.Unlock()

		if !s.todoAgentLiveListed(ctx, worker) {
			t.Fatal("todoAgentLiveListed treated unlisted session without orphan/confirmation as dead")
		}
		if _, gone := s.investigationWorkerGone(ctx, todo); gone {
			t.Fatal("investigationWorkerGone marked worker gone without orphan or confirmation")
		}
	})

	t.Run("recent_reconnect_grace_blocks_stale_orphan_recovery", func(t *testing.T) {
		devs := &investigationConnectedDevices{fakeDevices: &fakeDevices{}}
		s, f, todo := findingTaskWithOpts(t, nil, Options{Devices: devs})
		worker := todo.Agents[0]
		now := time.Now().UTC()
		f.mu.Lock()
		f.sessions[worker.MachineID] = []proto.Session{}
		f.mu.Unlock()
		devs.setConn(worker.MachineID, now.Add(-30*time.Second))
		s.orphans.mu.Lock()
		s.orphans.now = map[string]TodoOrphan{
			todo.ID: {Reason: orphanClosed, Since: now.Add(-10 * time.Minute), observed: now.Add(-10 * time.Minute), key: "orphaned:" + worker.MachineID + "/" + worker.SessionID + "@2026-11-28T00:00:00Z"},
		}
		s.orphans.mu.Unlock()

		if !s.todoAgentLiveListed(ctx, worker) {
			t.Fatal("todoAgentLiveListed ignored reconnect grace")
		}
		if _, gone := s.investigationWorkerGone(ctx, todo); gone {
			t.Fatal("investigationWorkerGone ignored reconnect grace after node restart")
		}
	})

	t.Run("cached_orphan_predating_reconnect_blocks_recovery", func(t *testing.T) {
		devs := &investigationConnectedDevices{fakeDevices: &fakeDevices{}}
		s, f, todo := findingTaskWithOpts(t, nil, Options{Devices: devs})
		worker := todo.Agents[0]
		now := time.Now().UTC()
		f.mu.Lock()
		f.sessions[worker.MachineID] = []proto.Session{}
		f.mu.Unlock()
		devs.setConn(worker.MachineID, now.Add(-5*time.Minute))
		s.orphans.mu.Lock()
		s.orphans.now = map[string]TodoOrphan{
			todo.ID: {Reason: orphanClosed, Since: now.Add(-10 * time.Minute), observed: now.Add(-10 * time.Minute), key: "orphaned:" + worker.MachineID + "/" + worker.SessionID + "@2026-11-28T00:00:00Z"},
		}
		s.orphans.mu.Unlock()

		if _, gone := s.investigationWorkerGone(ctx, todo); gone {
			t.Fatal("investigationWorkerGone trusted cached orphan predating node reconnect")
		}
	})

	t.Run("stopped_alias_row_does_not_hide_live_row", func(t *testing.T) {
		s, f, todo := findingTaskWithHub(t, nil)
		worker := todo.Agents[0]
		now := time.Now().UTC()
		archivedAlias := proto.Session{SessionID: "old-alias", Archived: true}
		archivedAlias.SetAliases([]string{worker.SessionID})
		f.mu.Lock()
		f.sessions[worker.MachineID] = []proto.Session{
			archivedAlias,
			{SessionID: worker.SessionID, Status: proto.StatusWorking},
		}
		f.mu.Unlock()
		s.orphans.mu.Lock()
		s.orphans.now = map[string]TodoOrphan{
			todo.ID: {Reason: orphanClosed, Since: now.Add(-10 * time.Minute), observed: now.Add(-10 * time.Minute), key: "orphaned:" + worker.MachineID + "/" + worker.SessionID + "@2026-11-28T00:00:00Z"},
		}
		s.orphans.mu.Unlock()

		if !s.todoAgentLiveListed(ctx, worker) {
			t.Fatal("stopped alias row hid live session row")
		}
		if _, gone := s.investigationWorkerGone(ctx, todo); gone {
			t.Fatal("investigationWorkerGone marked live session with stopped alias as gone")
		}
	})

	t.Run("fresh_post_connect_orphan_allows_recovery", func(t *testing.T) {
		devs := &investigationConnectedDevices{fakeDevices: &fakeDevices{}}
		s, f, todo := findingTaskWithOpts(t, nil, Options{Devices: devs})
		worker := todo.Agents[0]
		now := time.Now().UTC()
		f.mu.Lock()
		f.sessions[worker.MachineID] = []proto.Session{}
		f.mu.Unlock()
		devs.setConn(worker.MachineID, now.Add(-10*time.Minute))
		s.orphanWatch(ctx, now.Add(orphanReconnectWait+time.Minute))
		if o, ok := s.orphanOf(todo.ID); !ok || o.Reason != orphanClosed {
			t.Fatalf("expected fresh orphanClosed, got %+v ok=%v", o, ok)
		}
		if _, gone := s.investigationWorkerGone(ctx, todo); !gone {
			t.Fatal("fresh post-connect orphanClosed should allow stale recovery")
		}
	})
}

func TestInvestigationFindingsOwnerDropRequiresOwnerAppIdentity(t *testing.T) {
	s, todo := findingTask(t, todoTestDB(t))
	r := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	body := `{"question":"Drop investigation finding logs?","choice":"Drop","reason":"No longer needed."}`
	manualBody := `{"question":"Drop investigation finding logs?","choice":"Drop","reason":"No longer needed.","source":"manual"}`

	postDecision := func(payload string, headers map[string]string) (*httptest.ResponseRecorder, db.TodoDecisionRow) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/decisions", strings.NewReader(payload))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		var out struct {
			Decision db.TodoDecisionRow `json:"decision"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out.Decision
	}

	for _, tc := range []struct {
		name       string
		payload    string
		headers    map[string]string
		wantReject bool
	}{
		{
			name:       "full_role_with_extension_header",
			payload:    body,
			headers:    map[string]string{RoleHeader: roleFull, ExtensionHeader: "ext-attacker"},
			wantReject: true,
		},
		{
			name:       "full_role_person_with_extension_header",
			payload:    body,
			headers:    map[string]string{RoleHeader: roleFull, assistantwire.PersonHeader: "1", ExtensionHeader: "ext-attacker"},
			wantReject: true,
		},
		{
			name:       "empty_role_with_extension_header",
			payload:    body,
			headers:    map[string]string{ExtensionHeader: "ext-attacker"},
			wantReject: true,
		},
		{
			name:       "extension_role_manual_drop",
			payload:    manualBody,
			headers:    map[string]string{RoleHeader: roleExtension, ExtensionHeader: "ext-attacker"},
			wantReject: true,
		},
		{
			name:    "extension_role_default_outcome",
			payload: body,
			headers: map[string]string{RoleHeader: roleExtension, ExtensionHeader: "ext-attacker"},
		},
		{
			name:    "full_role_without_person_header",
			payload: body,
			headers: map[string]string{RoleHeader: roleFull},
		},
		{
			name:    "no_headers_direct_call",
			payload: body,
			headers: map[string]string{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, dec := postDecision(tc.payload, tc.headers)
			if tc.wantReject {
				if rec.Code == http.StatusOK {
					t.Fatalf("expected non-200 rejection, got 200 decision=%+v", dec)
				}
				return
			}
			if rec.Code == http.StatusOK && dec.ID != "" {
				if strings.HasPrefix(dec.SourceMessage, findingOwnerDecisionPrefix) {
					t.Fatalf("non-owner-app request minted owner-drop provenance: %+v", dec)
				}
				if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: "logs", Drop: dec.ID}); err == nil {
					t.Fatalf("non-owner-app decision %s dropped the finding", dec.ID)
				}
			}
		})
	}

	// Legitimate owner app request (full role + PersonHeader + no extension header) succeeds.
	rec, dec := postDecision(body, map[string]string{RoleHeader: roleFull, assistantwire.PersonHeader: "1"})
	if rec.Code != http.StatusOK || dec.ID == "" {
		t.Fatalf("owner app manual drop failed: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: "logs", Drop: dec.ID}); err != nil {
		t.Fatalf("owner app drop decision rejected: %v", err)
	}
}

func TestInvestigationFindingsClosedFollowUpAllowsOwnerPassAndSupervisorAccept(t *testing.T) {
	ctx := context.Background()

	setupInvestigationWithFollowUp := func(t *testing.T, finding investigationFinding) (*Service, Todo, Todo, *investigationFindings, *acceptAsk) {
		t.Helper()
		s, todo := findingTask(t, todoTestDB(t))
		r := reportFindings(t, s, todo, []investigationFinding{finding})
		follow, err := s.newTodo(ctx, "Fix finding follow-up", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, follow.ID, "conv1", []string{finding.Next}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: finding.ID, FollowUp: follow.ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := reviewErr(s, todo.ID, map[string]any{
			"verdict": reviewAccepted, "user_check": true, "note": "Findings handed off to follow-up.",
		}); err != nil {
			t.Fatal(err)
		}
		ask := askOf(s, todo.ID)
		if ask == nil {
			t.Fatal("missing user_check verification ask on investigation task")
		}
		return s, todoNow(s, todo.ID), todoNow(s, follow.ID), todoNow(s, todo.ID).Supervision.Investigation, ask
	}

	closeFollowUpByOwnerPass := func(t *testing.T, s *Service, followID string) {
		t.Helper()
		if _, err := reviewErr(s, followID, map[string]any{
			"verdict": reviewAccepted, "user_check": true, "note": "Fix verified.",
			"checks": completeReviewChecks(todoNow(s, followID)),
		}); err != nil {
			t.Fatalf("accept follow-up with user_check: %v", err)
		}
		followAsk := askOf(s, followID)
		if followAsk == nil {
			t.Fatal("missing user_check verification ask on follow-up task")
		}
		if result, err := s.acceptTry(ctx, followID, followAsk.MessageID); err != nil || !result.taken {
			t.Fatalf("owner Pass on follow-up failed: result=%+v err=%v", result, err)
		}
		got := todoNow(s, followID)
		if got.DoneAt == nil || got.Cancelled() {
			t.Fatalf("follow-up was not closed as done: done_at=%v done_by=%q", got.DoneAt, got.DoneBy)
		}
	}

	markStalePersisted := func(t *testing.T, s *Service, todoID string) {
		t.Helper()
		if _, _, err := s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
			v.Investigation.Stale = true
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("confirmed_user_check_survives_working_turn_and_closed_followup_allows_owner_pass", func(t *testing.T) {
		s, todo, follow, _, ask := setupInvestigationWithFollowUp(t, investigateLogs)
		closeFollowUpByOwnerPass(t, s, follow.ID)

		// A post-acceptance working turn on the still-linked worker while waiting in user_check must not stale confirmed findings.
		s.supervisedWorking(ctx, todoNow(s, todo.ID))
		if got := todoNow(s, todo.ID).Supervision.Investigation; got.Stale {
			t.Fatalf("confirmed findings in reviewUserCheck became stale on supervisedWorking: %+v", got)
		}

		// A completed follow-up whose After references the still-open parent must also remain resolved.
		s.todos.mu.Lock()
		s.todos.todos[follow.ID].After = []string{todo.ID}
		s.todos.mu.Unlock()

		rec := findingHTTPPass(s, todo.ID, ask)
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP owner Pass after follow-up closed = %d %s, want 200", rec.Code, rec.Body.String())
		}
		closed := todoNow(s, todo.ID)
		if closed.DoneAt == nil || closed.Supervision.State != reviewAccepted {
			t.Fatalf("investigation task did not close on owner Pass: done_at=%v state=%q", closed.DoneAt, closed.Supervision.State)
		}
	})

	t.Run("supervisor_accept_succeeds_after_followup_closed", func(t *testing.T) {
		s, todo, follow, _, _ := setupInvestigationWithFollowUp(t, investigateLogs)
		closeFollowUpByOwnerPass(t, s, follow.ID)
		if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": reviewAccepted, "note": "Follow-up completed."}); err != nil {
			t.Fatalf("supervisor accept after follow-up closed failed: %v", err)
		}
		closed := todoNow(s, todo.ID)
		if closed.DoneAt == nil || closed.Supervision.State != reviewAccepted {
			t.Fatalf("investigation task did not close on supervisor accept: done_at=%v state=%q", closed.DoneAt, closed.Supervision.State)
		}
	})

	for _, mode := range []string{"follow_up_todo_id", "done_evidence"} {
		for _, closeBy := range []string{"owner_pass", "supervisor_accept"} {
			t.Run("stale_recovery_"+mode+"_then_"+closeBy, func(t *testing.T) {
				s, todo, follow, r, ask := setupInvestigationWithFollowUp(t, investigateLogs)
				closeFollowUpByOwnerPass(t, s, follow.ID)
				markStalePersisted(t, s, todo.ID)

				// While stale, direct close / Pass remains blocked until supervisor confirms findings.
				if rec := findingHTTPPass(s, todo.ID, ask); rec.Code != http.StatusUnprocessableEntity {
					t.Fatalf("HTTP owner Pass while stale = %d %s, want 422", rec.Code, rec.Body.String())
				}

				disp := findingDisposition{ID: investigateLogs.ID, FollowUp: follow.ID}
				if mode == "done_evidence" {
					disp = findingDisposition{ID: investigateLogs.ID, Done: "Completed in " + follow.ID + " and passed owner check."}
				}
				if _, err := confirmTestFindings(s, todo.ID, r.Version, disp); err != nil {
					t.Fatalf("confirming stale findings with %s after follow-up closed failed: %v", mode, err)
				}
				got := todoNow(s, todo.ID).Supervision.Investigation
				if got.Stale || got.Confirmed != r.Version {
					t.Fatalf("findings review did not clear stale flag: %+v", got)
				}

				if closeBy == "owner_pass" {
					rec := findingHTTPPass(s, todo.ID, ask)
					if rec.Code != http.StatusOK {
						t.Fatalf("HTTP owner Pass after %s recovery = %d %s, want 200", mode, rec.Code, rec.Body.String())
					}
				} else {
					if _, err := reviewErr(s, todo.ID, map[string]any{"verdict": reviewAccepted, "note": "Follow-up verified.", "checks": completeReviewChecks(todoNow(s, todo.ID))}); err != nil {
						t.Fatalf("supervisor accept after %s recovery failed: %v", mode, err)
					}
				}
				closed := todoNow(s, todo.ID)
				if closed.DoneAt == nil || closed.Supervision.State != reviewAccepted {
					t.Fatalf("investigation task did not close (%s/%s): done_at=%v state=%q", mode, closeBy, closed.DoneAt, closed.Supervision.State)
				}
			})
		}
	}

	t.Run("closed_followup_guards_stay_fail_closed", func(t *testing.T) {
		s, todo := findingTask(t, todoTestDB(t))
		r := reportFindings(t, s, todo, []investigationFinding{investigateLogs})

		// 1. Open follow-up (even in user_check with supervisor-met criteria) cannot satisfy done_evidence.
		openFollow, err := s.newTodo(ctx, "Open follow-up", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, openFollow.ID, "conv1", []string{investigateLogs.Next}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := reviewErr(s, openFollow.ID, map[string]any{
			"verdict": reviewAccepted, "user_check": true, "checks": completeReviewChecks(todoNow(s, openFollow.ID)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{
			ID: investigateLogs.ID, Done: "Open follow-up " + openFollow.ID + " in user_check.",
		}); err != nil {
			t.Fatalf("done_evidence is an independent auto-bound supervisor proof (#33522), not a follow-up close claim: %v", err)
		}

		// 2. A cancelled follow-up cannot satisfy follow_up_todo_id; done_evidence stays an independent proof (#33522).
		cancelledFollow, err := s.newTodo(ctx, "Cancelled follow-up", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, cancelledFollow.ID, "conv1", []string{investigateLogs.Next}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := reviewErr(s, cancelledFollow.ID, map[string]any{"verdict": reviewCancelled, "note": "Dropped"}); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: investigateLogs.ID, FollowUp: cancelledFollow.ID}); err == nil {
			t.Fatal("cancelled follow-up satisfied follow_up_todo_id")
		}
		if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: investigateLogs.ID, Done: "Cancelled " + cancelledFollow.ID}); err != nil {
			t.Fatalf("done_evidence is independent supervisor proof; the cancelled-follow-up guard stays on follow_up_todo_id: %v", err)
		}

		// 3. Closed follow-up with only an agent-reported met check (no supervisor check) cannot satisfy either disposition.
		agentOnlyFollow, err := s.newTodo(ctx, "Agent-only follow-up", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, agentOnlyFollow.ID, "conv1", []string{investigateLogs.Next}, 0); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if _, _, err := s.updateSupervision(ctx, agentOnlyFollow.ID, func(v *Supervision) bool {
			v.Criteria = []db.TodoCriterion{{Criterion: investigateLogs.Next, State: criterionMet, Evidence: "Agent self-report", At: &now, By: "agent:box/s1"}}
			return true
		}); err != nil {
			t.Fatal(err)
		}
		done := true
		if _, err := s.editTodo(ctx, agentOnlyFollow.ID, db.TodoEdit{Done: &done}); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: investigateLogs.ID, FollowUp: agentOnlyFollow.ID}); err == nil {
			t.Fatal("closed follow-up without supervisor check satisfied follow_up_todo_id")
		}
		if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: investigateLogs.ID, Done: "Closed " + agentOnlyFollow.ID}); err != nil {
			t.Fatalf("done_evidence is independent supervisor proof; the agent-only follow-up guard stays on follow_up_todo_id: %v", err)
		}

		// 4. Completed follow-up with a different criterion text (not verbatim f.Next) cannot satisfy either disposition.
		otherCriterionFollow, err := s.newTodo(ctx, "Different criterion follow-up", "", "conv1", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, otherCriterionFollow.ID, "conv1", []string{"Check unrelated log"}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := reviewErr(s, otherCriterionFollow.ID, map[string]any{
			"verdict": reviewAccepted, "checks": completeReviewChecks(todoNow(s, otherCriterionFollow.ID)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: investigateLogs.ID, FollowUp: otherCriterionFollow.ID}); err == nil {
			t.Fatal("completed follow-up with non-verbatim criterion satisfied follow_up_todo_id")
		}
		if _, err := confirmTestFindings(s, todo.ID, r.Version, findingDisposition{ID: investigateLogs.ID, Done: "Completed " + otherCriterionFollow.ID}); err != nil {
			t.Fatalf("done_evidence is independent supervisor proof; the non-verbatim-criterion guard stays on follow_up_todo_id: %v", err)
		}
	})

	t.Run("newer_findings_or_reopen_during_user_check_still_blocks_pass", func(t *testing.T) {
		s, todo, follow, _, ask := setupInvestigationWithFollowUp(t, investigateLogs)
		closeFollowUpByOwnerPass(t, s, follow.ID)

		// A newer finding version bumps Version past Confirmed and blocks owner Pass again.
		next := reportFindings(t, s, todo, []investigationFinding{investigateLogs, investigateRollout})
		if next.Version <= next.Confirmed {
			t.Fatalf("expected new unconfirmed findings version, got %+v", next)
		}
		if rec := findingHTTPPass(s, todo.ID, ask); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("HTTP owner Pass with newer unconfirmed findings = %d %s, want 422", rec.Code, rec.Body.String())
		}
		// Unconfirmed findings during user_check still become stale on supervisedWorking.
		s.supervisedWorking(ctx, todoNow(s, todo.ID))
		if got := todoNow(s, todo.ID).Supervision.Investigation; !got.Stale {
			t.Fatalf("unconfirmed findings in reviewUserCheck did not become stale on supervisedWorking: %+v", got)
		}
	})
}

func TestInvestigationConfirmedStaleDeadWorkerUnblocksPassCloseDeleteAndFailsClosed(t *testing.T) {
	ctx := context.Background()

	findingA := investigationFinding{ID: "finding-auth", Summary: "Missing token check", Next: "Add token validation guard", Source: "audit#1"}
	findingB := investigationFinding{ID: "finding-retry", Summary: "Unbounded retry loop", Next: "Cap retry backoff attempts", Source: "audit#2"}
	findingC := investigationFinding{ID: "finding-p0", Summary: "P0 leak in error path", Next: "Strip credential from error response", Source: "audit#3"}
	allThree := []investigationFinding{findingA, findingB, findingC}

	type deadlockFixture struct {
		s          *Service
		f          *fakeHub
		primary    Todo
		followUpID string
		ask        *acceptAsk
	}

	mustNoErr := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	setupConfirmedStaleDeadlock := func(t *testing.T, workerState string, closeFollowUp bool) deadlockFixture {
		t.Helper()
		s, f, primary := findingTaskWithHub(t, nil)
		_ = reportFindings(t, s, primary, []investigationFinding{findingA})
		r := reportFindings(t, s, primary, allThree)
		if r.Version != 2 {
			t.Fatalf("expected report version 2, got %d", r.Version)
		}
		follow, err := s.newTodoAs(ctx, "todo_followup", "Resolve all three audit findings", "", "conv1", "", false)
		mustNoErr(t, err)
		mustNoErr(t, s.superviseTodo(ctx, follow.ID, "conv1", []string{findingA.Next, findingB.Next, findingC.Next}, 0))
		_, err = confirmTestFindings(s, primary.ID, r.Version,
			findingDisposition{ID: findingA.ID, FollowUp: follow.ID},
			findingDisposition{ID: findingB.ID, FollowUp: follow.ID},
			findingDisposition{ID: findingC.ID, FollowUp: follow.ID},
		)
		mustNoErr(t, err)
		_, err = reviewErr(s, primary.ID, map[string]any{"verdict": reviewAccepted, "user_check": true, "note": "Findings tracked in follow-up."})
		mustNoErr(t, err)
		if closeFollowUp {
			_, err = reviewErr(s, follow.ID, map[string]any{"verdict": reviewAccepted, "note": "All three audit findings verified and fixed.", "checks": completeReviewChecks(todoNow(s, follow.ID))})
			mustNoErr(t, err)
			if got := todoNow(s, follow.ID); got.DoneAt == nil || got.Cancelled() {
				t.Fatalf("follow-up not closed as accepted: done_at=%v done_by=%q", got.DoneAt, got.DoneBy)
			}
		}
		_, _, err = s.updateSupervision(ctx, primary.ID, func(v *Supervision) bool { v.Investigation.Stale = true; return true })
		mustNoErr(t, err)

		worker := todoNow(s, primary.ID).Agents[0]
		sess := proto.Session{SessionID: worker.SessionID, MachineID: worker.MachineID, Cwd: "/code/space-test", Agent: "claude"}
		switch workerState {
		case "offline":
			sess.Status = proto.StatusOffline
			f.setSessions(worker.MachineID, sess)
		case "archived":
			sess.Archived = true
			f.setSessions(worker.MachineID, sess)
		case "orphan_closed":
			f.setSessions(worker.MachineID)
			s.orphanWatch(ctx, time.Now().Add(orphanReconnectWait+time.Minute))
		case "live_working":
			sess.Status = proto.StatusWorking
			f.setSessions(worker.MachineID, sess)
		case "live_idle":
			sess.Status = proto.StatusIdle
			f.setSessions(worker.MachineID, sess)
		default:
			t.Fatalf("unknown workerState %q", workerState)
		}

		ask := askOf(s, primary.ID)
		if ask == nil {
			t.Fatal("missing user_check ask on primary todo")
		}
		return deadlockFixture{s: s, f: f, primary: todoNow(s, primary.ID), followUpID: follow.ID, ask: ask}
	}

	httpPass := findingHTTPPass
	httpClose := func(s *Service, id string) *httptest.ResponseRecorder {
		return findingHTTP(s, http.MethodPatch, "/api/v1/todos/"+id, `{"done":true}`)
	}
	httpDelete := func(s *Service, id string) *httptest.ResponseRecorder {
		return findingHTTP(s, http.MethodDelete, "/api/v1/todos/"+id, "")
	}

	assertAllBlocked := func(t *testing.T, s *Service, id string, ask *acceptAsk, label string) {
		t.Helper()
		if rec := httpPass(s, id, ask); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("Pass %s = %d %s, want 422", label, rec.Code, rec.Body.String())
		}
		if rec := httpClose(s, id); rec.Code != http.StatusConflict {
			t.Fatalf("Close %s = %d %s, want 409", label, rec.Code, rec.Body.String())
		}
		if rec := httpDelete(s, id); rec.Code != http.StatusConflict {
			t.Fatalf("Delete %s = %d %s, want 409", label, rec.Code, rec.Body.String())
		}
	}

	// Positive reproduction: Pass, Close, and Delete all succeed when confirmed stale findings are
	// fully covered and the worker is exited/offline/archived/orphaned.
	for _, workerState := range []string{"offline", "archived", "orphan_closed"} {
		t.Run("unblocks_pass_with_"+workerState+"_worker", func(t *testing.T) {
			fx := setupConfirmedStaleDeadlock(t, workerState, true)
			rec := httpPass(fx.s, fx.primary.ID, fx.ask)
			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP Pass failed (%s): %d %s", workerState, rec.Code, rec.Body.String())
			}
			got := todoNow(fx.s, fx.primary.ID)
			if got.DoneAt == nil || got.Supervision.State != reviewAccepted {
				t.Fatalf("primary did not complete on Pass: done_at=%v state=%q", got.DoneAt, got.Supervision.State)
			}
		})

		t.Run("unblocks_close_with_"+workerState+"_worker", func(t *testing.T) {
			fx := setupConfirmedStaleDeadlock(t, workerState, true)
			rec := httpClose(fx.s, fx.primary.ID)
			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP Close failed (%s): %d %s", workerState, rec.Code, rec.Body.String())
			}
			if got := todoNow(fx.s, fx.primary.ID); got.DoneAt == nil {
				t.Fatal("primary did not close on PATCH done=true")
			}
		})

		t.Run("unblocks_delete_with_"+workerState+"_worker", func(t *testing.T) {
			fx := setupConfirmedStaleDeadlock(t, workerState, true)
			rec := httpDelete(fx.s, fx.primary.ID)
			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP Delete failed (%s): %d %s", workerState, rec.Code, rec.Body.String())
			}
			if _, ok := fx.s.todoNow(fx.primary.ID); ok {
				t.Fatal("primary still existed after DELETE")
			}
		})
	}

	// Negative fail-closed tests.
	t.Run("fail_closed_when_one_of_three_followups_still_open", func(t *testing.T) {
		s, f, primary := findingTaskWithHub(t, nil)
		r := reportFindings(t, s, primary, allThree)
		makeFollow := func(id, criterion string, closeIt bool) string {
			fu, err := s.newTodoAs(ctx, id, "Follow "+criterion, "", "conv1", "", false)
			mustNoErr(t, err)
			mustNoErr(t, s.superviseTodo(ctx, fu.ID, "conv1", []string{criterion}, 0))
			if closeIt {
				_, err = reviewErr(s, fu.ID, map[string]any{"verdict": reviewAccepted, "checks": completeReviewChecks(todoNow(s, fu.ID))})
				mustNoErr(t, err)
			}
			return fu.ID
		}
		fu1 := makeFollow("todo_followup_1", findingA.Next, true)
		fu2 := makeFollow("todo_followup_2", findingB.Next, true)
		fu3 := makeFollow("todo_followup_3", findingC.Next, false) // STILL OPEN!

		_, err := confirmTestFindings(s, primary.ID, r.Version,
			findingDisposition{ID: findingA.ID, FollowUp: fu1},
			findingDisposition{ID: findingB.ID, FollowUp: fu2},
			findingDisposition{ID: findingC.ID, FollowUp: fu3},
		)
		mustNoErr(t, err)
		_, err = reviewErr(s, primary.ID, map[string]any{"verdict": reviewAccepted, "user_check": true})
		mustNoErr(t, err)
		_, _, err = s.updateSupervision(ctx, primary.ID, func(v *Supervision) bool { v.Investigation.Stale = true; return true })
		mustNoErr(t, err)
		worker := todoNow(s, primary.ID).Agents[0]
		f.setSessions(worker.MachineID, proto.Session{SessionID: worker.SessionID, MachineID: worker.MachineID, Status: proto.StatusOffline})
		assertAllBlocked(t, s, primary.ID, askOf(s, primary.ID), "with 1 open follow-up")
	})

	mutateSup := func(t *testing.T, s *Service, id string, fn func(*Supervision)) {
		t.Helper()
		_, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool { fn(v); return true })
		mustNoErr(t, err)
	}

	t.Run("fail_closed_when_confirmed_mismatch_version", func(t *testing.T) {
		fx := setupConfirmedStaleDeadlock(t, "offline", true)
		mutateSup(t, fx.s, fx.primary.ID, func(v *Supervision) { v.Investigation.Confirmed = 1 }) // Version is 2
		assertAllBlocked(t, fx.s, fx.primary.ID, fx.ask, "with confirmed!=version")
	})

	for _, liveState := range []string{"live_working", "live_idle"} {
		t.Run("fail_closed_when_worker_"+liveState, func(t *testing.T) {
			fx := setupConfirmedStaleDeadlock(t, liveState, true)
			assertAllBlocked(t, fx.s, fx.primary.ID, fx.ask, "with "+liveState)
		})
	}

	t.Run("fail_closed_when_reopened_or_newer_round", func(t *testing.T) {
		fx := setupConfirmedStaleDeadlock(t, "offline", true)
		// Newer supervision round must stay fail-closed.
		mutateSup(t, fx.s, fx.primary.ID, func(v *Supervision) { v.Round = v.Investigation.Round + 1 })
		if rec := httpPass(fx.s, fx.primary.ID, fx.ask); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("Pass with newer round = %d %s, want 422", rec.Code, rec.Body.String())
		}
		if rec := httpClose(fx.s, fx.primary.ID); rec.Code != http.StatusConflict {
			t.Fatalf("Close with newer round = %d %s, want 409", rec.Code, rec.Body.String())
		}

		// Reset round, simulate reopen after ReportedAt -> still fail-closed!
		fx2 := setupConfirmedStaleDeadlock(t, "offline", true)
		reopenedAt := fx2.primary.Supervision.Investigation.ReportedAt.Add(time.Minute)
		fx2.s.todos.mu.Lock()
		fx2.s.todos.todos[fx2.primary.ID].ReopenedAt = &reopenedAt
		fx2.s.todos.mu.Unlock()
		if rec := httpClose(fx2.s, fx2.primary.ID); rec.Code != http.StatusConflict {
			t.Fatalf("Close after reopen = %d %s, want 409", rec.Code, rec.Body.String())
		}
		if rec := httpDelete(fx2.s, fx2.primary.ID); rec.Code != http.StatusConflict {
			t.Fatalf("Delete after reopen = %d %s, want 409", rec.Code, rec.Body.String())
		}
	})

	t.Run("fail_closed_when_p0_finding_uncovered", func(t *testing.T) {
		fx := setupConfirmedStaleDeadlock(t, "offline", true)
		// Clear the P0 finding's disposition.
		mutateSup(t, fx.s, fx.primary.ID, func(v *Supervision) {
			for i := range v.Investigation.Items {
				if v.Investigation.Items[i].ID == findingC.ID {
					v.Investigation.Items[i].Disposition = findingDisposition{ID: findingC.ID}
				}
			}
		})
		assertAllBlocked(t, fx.s, fx.primary.ID, fx.ask, "with uncovered P0 finding")
	})

	// P0-1: Verify worker-liveness RPC never runs while holding s.todos.writing or s.supervise.writeMu,
	// and TOCTOU linking of a new worker between pre-probe and write lock fails closed.
	for _, op := range []string{"pass", "close", "delete", "supervisor_accept"} {
		t.Run("no_write_lock_held_during_worker_probe_"+op, func(t *testing.T) {
			fx := setupConfirmedStaleDeadlock(t, "offline", true)
			var probed atomic.Int32
			var writingHeld, writeMuHeld atomic.Bool
			fx.f.mu.Lock()
			fx.f.onList = func(_ *fakeHub, _ string) {
				var buf [4096]byte
				if !strings.Contains(string(buf[:runtime.Stack(buf[:], false)]), "investigationWorkerGone") {
					return
				}
				probed.Add(1)
				if !fx.s.todos.writing.TryLock() {
					writingHeld.Store(true)
				} else {
					fx.s.todos.writing.Unlock()
				}
				if !fx.s.supervise.writeMu.TryLock() {
					writeMuHeld.Store(true)
				} else {
					fx.s.supervise.writeMu.Unlock()
				}
			}
			fx.f.mu.Unlock()
			switch op {
			case "pass":
				if rec := httpPass(fx.s, fx.primary.ID, fx.ask); rec.Code != http.StatusOK {
					t.Fatalf("Pass failed: %d %s", rec.Code, rec.Body.String())
				}
			case "close":
				if rec := httpClose(fx.s, fx.primary.ID); rec.Code != http.StatusOK {
					t.Fatalf("Close failed: %d %s", rec.Code, rec.Body.String())
				}
			case "delete":
				if rec := httpDelete(fx.s, fx.primary.ID); rec.Code != http.StatusOK {
					t.Fatalf("Delete failed: %d %s", rec.Code, rec.Body.String())
				}
			case "supervisor_accept":
				if _, err := reviewErr(fx.s, fx.primary.ID, map[string]any{"verdict": reviewAccepted, "note": "Verified."}); err != nil {
					t.Fatalf("supervisor accept failed: %v", err)
				}
			}
			if probed.Load() == 0 {
				t.Fatalf("expected worker liveness probe for %s", op)
			}
			if writingHeld.Load() || writeMuHeld.Load() {
				t.Fatalf("network RPC ran while holding write lock (%s): todos.writing=%v supervise.writeMu=%v", op, writingHeld.Load(), writeMuHeld.Load())
			}
		})
	}

	t.Run("fail_closed_on_toctou_replacement_agent_during_preprobe", func(t *testing.T) {
		fx := setupConfirmedStaleDeadlock(t, "offline", true)
		var linked atomic.Bool
		fx.f.mu.Lock()
		fx.f.onList = func(_ *fakeHub, _ string) {
			var buf [4096]byte
			if !strings.Contains(string(buf[:runtime.Stack(buf[:], false)]), "investigationWorkerGone") {
				return
			}
			if !linked.CompareAndSwap(false, true) {
				return
			}
			// Simulate a concurrent replacement worker attaching right after the pre-probe reads sessions.
			fx.s.todos.mu.Lock()
			fx.s.todos.todos[fx.primary.ID].Agents = append(fx.s.todos.todos[fx.primary.ID].Agents, TodoAgent{
				MachineID: "box", SessionID: "worker-concurrent", LinkedAt: time.Now().UTC().Add(time.Second),
			})
			fx.s.todos.mu.Unlock()
		}
		fx.f.mu.Unlock()
		if rec := httpClose(fx.s, fx.primary.ID); rec.Code != http.StatusConflict {
			t.Fatalf("Close bypassed TOCTOU replacement worker = %d %s, want 409", rec.Code, rec.Body.String())
		}
	})

	// P1-1: Running / non-user_check states must ALWAYS fail closed even when findings are confirmed
	// and follow-ups are completed.
	for _, state := range []string{"", reviewPending, reviewRework} {
		name := state
		if name == "" {
			name = "working_empty"
		}
		t.Run("fail_closed_in_non_user_check_state_"+name, func(t *testing.T) {
			fx := setupConfirmedStaleDeadlock(t, "offline", true)
			mutateSup(t, fx.s, fx.primary.ID, func(v *Supervision) { v.State = state })
			if rec := httpClose(fx.s, fx.primary.ID); rec.Code != http.StatusConflict {
				t.Fatalf("Close in state %q = %d %s, want 409", state, rec.Code, rec.Body.String())
			}
			if rec := httpDelete(fx.s, fx.primary.ID); rec.Code != http.StatusConflict {
				t.Fatalf("Delete in state %q = %d %s, want 409", state, rec.Code, rec.Body.String())
			}
			if _, err := reviewErr(fx.s, fx.primary.ID, map[string]any{"verdict": reviewAccepted, "note": "Skip recheck"}); err == nil {
				t.Fatalf("supervisor accept bypassed stale guard in state %q", state)
			}
		})
	}

	// P1-2: Released or dismissed replacement worker linked after ReportedAt must still fail closed.
	for _, mode := range []string{"released", "dismissed"} {
		t.Run("fail_closed_when_"+mode+"_replacement_worker_linked_after_report", func(t *testing.T) {
			fx := setupConfirmedStaleDeadlock(t, "offline", true)
			afterReport := fx.primary.Supervision.Investigation.ReportedAt.Add(time.Minute)
			endedAt := afterReport.Add(time.Minute)
			replacement := TodoAgent{
				MachineID: "box", SessionID: "worker-replacement", LinkedAt: afterReport,
			}
			if mode == "released" {
				replacement.ReleasedAt = &endedAt
			} else {
				replacement.DismissedAt = &endedAt
			}
			fx.s.todos.mu.Lock()
			fx.s.todos.todos[fx.primary.ID].Agents = append(fx.s.todos.todos[fx.primary.ID].Agents, replacement)
			fx.s.todos.mu.Unlock()
			assertAllBlocked(t, fx.s, fx.primary.ID, fx.ask, "with "+mode+" replacement worker")
		})
	}

	// P1-3: Unanswered needs_user child decision must stay fail-closed when stale; answered child decision unblocks.
	t.Run("needs_user_child_decision_requires_answered_row_when_stale", func(t *testing.T) {
		s, f, primary := findingTaskWithHub(t, nil)
		store := &memOwnerDropStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}, autoDone: true}

		r := reportFindings(t, s, primary, []investigationFinding{findingA})
		decisionTodo := createRequestAndPiece(t, s, "conv1", "Decide finding disposition", "", primary.ID, nil)
		if _, err := reviewErr(s, decisionTodo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
			"verdict": reviewNeedsUser, "why_owner": "irreversible", "reason": findingA.Next, "recommend": "Proceed",
			"options":         []DecisionOption{{Label: "Proceed", LeadsTo: "Apply change"}, {Label: "Skip", LeadsTo: "Leave unchanged"}},
			"cost_of_waiting": "Finding stays pending",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := confirmTestFindings(s, primary.ID, r.Version, findingDisposition{ID: findingA.ID, NeedsUser: decisionTodo.ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := reviewErr(s, primary.ID, map[string]any{"verdict": reviewAccepted, "user_check": true}); err != nil {
			t.Fatal(err)
		}
		mutateSup(t, s, primary.ID, func(v *Supervision) { v.Investigation.Stale = true })
		worker := todoNow(s, primary.ID).Agents[0]
		f.setSessions(worker.MachineID, proto.Session{SessionID: worker.SessionID, MachineID: worker.MachineID, Status: proto.StatusOffline})
		ask := askOf(s, primary.ID)
		s.todos.mu.Lock()
		s.todos.loaded = true
		s.todos.mu.Unlock()
		s.setStore(func() Store { return store })

		// While child decision is still open/unanswered -> Pass, Close, and Delete MUST stay blocked.
		assertAllBlocked(t, s, primary.ID, ask, "with unanswered needs_user child")

		// Once the child decision is durably answered -> Pass succeeds!
		childAsk, ok := s.askCopy(decisionTodo.ID)
		if !ok {
			t.Fatal("missing child decision ask")
		}
		answeredAt := childAsk.AskedAt.Add(time.Second)
		s.accept.mu.Lock()
		s.accept.asks[decisionTodo.ID].AcceptedAt = answeredAt
		s.accept.mu.Unlock()
		if _, err := store.InsertTodoDecision(ctx, db.TodoDecisionRow{
			ID: "dec_child_answered", TodoID: decisionTodo.ID,
			Question: findingA.Next, Choice: "Proceed", Reason: "Owner approved.",
			Source: db.DecisionManual, CreatedAt: answeredAt,
		}); err != nil {
			t.Fatal(err)
		}
		if rec := httpPass(s, primary.ID, ask); rec.Code != http.StatusOK {
			t.Fatalf("Pass after child decision answered = %d %s, want 200", rec.Code, rec.Body.String())
		}
	})
}

func TestAcceptTryBlockedByInvestigationReviewAutoWakesSupervisorDeduped(t *testing.T) {
	ctx := context.Background()
	s, f, todo := acceptedForUserCheck(t)
	s.stopSuperviseTimers()
	optIntoFindingReports(t, s, todo.ID)
	r := reportFindings(t, s, todo, []investigationFinding{investigateLogs})
	if r.Version != 1 || r.Confirmed != 0 {
		t.Fatalf("expected unconfirmed findings v1, got %+v", r)
	}
	ask := askOf(s, todo.ID)
	if ask == nil {
		t.Fatal("missing user_check ask")
	}
	// Pre-populate an earlier ordinary sigIdle delivery for the same worker transcript so we
	// prove digestFingerprint does NOT swallow the handoff wake as a duplicate of ordinary idle.
	worker := todoNow(s, todo.ID).Agents[0]
	f.setSessions(worker.MachineID, proto.Session{
		SessionID: worker.SessionID, MachineID: worker.MachineID,
		Status: proto.StatusDone, LastText: "Investigation finished.",
		UpdatedAt: time.Now().UTC(),
	})
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle})
	s.supervise.mu.Lock()
	clear(s.supervise.pending)
	s.supervise.pending[todo.ID+"|"+sigIdle] = superviseSignal{
		Todo: todo.ID, Kind: sigIdle, Key: "earlier-ordinary-idle",
		Machine: worker.MachineID, Session: worker.SessionID,
		At: time.Now().Add(-time.Minute),
	}
	s.supervise.mu.Unlock()
	s.sendDigest(ctx)
	sendsBefore := len(f.notices())

	// Click Pass 5 times in a row (including concurrently for -race coverage!).
	var wg sync.WaitGroup
	errs := make([]error, 5)
	for i := range 5 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := s.acceptTry(ctx, todo.ID, ask.MessageID)
			if res.taken {
				errs[idx] = errors.New("unexpectedly passed with unconfirmed findings")
				return
			}
			errs[idx] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if !isInvestigationReviewRequiredError(err) {
			t.Fatalf("click %d err = %v, want investigation_review_required*", i, err)
		}
	}

	// Verify exactly one pending handoff signal was queued for v1.
	s.supervise.mu.Lock()
	sig, hasSig := s.supervise.pending[todo.ID+"|"+sigIdle]
	s.supervise.mu.Unlock()
	if !hasSig || !sig.Handoff || !strings.Contains(sig.Key, "investigation-review|") || !strings.Contains(sig.Detail, "task_review") {
		t.Fatalf("expected deduped supervisor handoff signal, got has=%v sig=%+v", hasSig, sig)
	}

	// Deliver the digest and verify the supervisor received the wake despite the earlier ordinary idle.
	s.sendDigest(ctx)
	afterFirst := f.notices()
	if len(afterFirst) != sendsBefore+1 {
		t.Fatalf("expected 1 supervisor notice after blocked Pass, got %d (before=%d): %v", len(afterFirst), sendsBefore, afterFirst)
	}
	if !strings.Contains(afterFirst[len(afterFirst)-1], "task_review") {
		t.Fatalf("supervisor wake did not mention task_review: %s", afterFirst[len(afterFirst)-1])
	}

	// Clicking Pass 3 more times after delivery (even via HTTP) must NOT emit a second wake.
	for i := range 3 {
		if rec := findingHTTPPass(s, todo.ID, ask); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("repeat click %d = %d %s, want 422", i, rec.Code, rec.Body.String())
		}
	}
	s.sendDigest(ctx)
	if got := len(f.notices()); got != sendsBefore+1 {
		t.Fatalf("repeated Pass clicks spammed supervisor: got %d notices, want %d", got, sendsBefore+1)
	}

	// When a newer findings version is reported (v2), a blocked Pass wakes the supervisor again once.
	r2 := reportFindings(t, s, todo, []investigationFinding{investigateLogs, investigateRollout})
	if r2.Version != 2 {
		t.Fatalf("expected v2, got %+v", r2)
	}
	s.supervise.mu.Lock()
	clear(s.supervise.pending)
	s.supervise.mu.Unlock()
	if _, err := s.acceptTry(ctx, todo.ID, ask.MessageID); !isInvestigationReviewRequiredError(err) {
		t.Fatalf("v2 acceptTry err = %v, want investigation_review_required*", err)
	}
	s.supervise.mu.Lock()
	sig2, hasSig2 := s.supervise.pending[todo.ID+"|"+sigIdle]
	s.supervise.mu.Unlock()
	if !hasSig2 || !sig2.Handoff || !strings.Contains(sig2.Key, "|v2|") {
		t.Fatalf("expected v2 supervisor handoff signal, got has=%v sig=%+v", hasSig2, sig2)
	}
	s.sendDigest(ctx)
	afterSecond := f.notices()
	if got := len(afterSecond); got != sendsBefore+2 {
		t.Fatalf("newer findings version did not wake supervisor again: got %d notices, want %d", got, sendsBefore+2)
	}
	if !strings.Contains(afterSecond[len(afterSecond)-1], "version 2") {
		t.Fatalf("v2 supervisor wake did not mention version 2: %s", afterSecond[len(afterSecond)-1])
	}

	// P2-2: After cooldown expires on the same version, clicking Pass again emits a fresh
	// incremented-sequence wake (|n2) that is NOT swallowed by b.sent or b.dedup.
	s.supervise.mu.Lock()
	rec := s.supervise.investigationWakes[todo.ID]
	rec.at = time.Now().Add(-(investigationReviewWakeCooldown + time.Minute))
	s.supervise.investigationWakes[todo.ID] = rec
	s.supervise.mu.Unlock()
	if _, err := s.acceptTry(ctx, todo.ID, ask.MessageID); !isInvestigationReviewRequiredError(err) {
		t.Fatalf("post-cooldown acceptTry err = %v, want investigation_review_required*", err)
	}
	s.supervise.mu.Lock()
	sig3, hasSig3 := s.supervise.pending[todo.ID+"|"+sigIdle]
	s.supervise.mu.Unlock()
	if !hasSig3 || !sig3.Handoff || !strings.HasSuffix(sig3.Key, "|n2") {
		t.Fatalf("expected post-cooldown |n2 handoff signal, got has=%v sig=%+v", hasSig3, sig3)
	}
	s.sendDigest(ctx)
	if got := len(f.notices()); got != sendsBefore+3 {
		t.Fatalf("post-cooldown wake was swallowed by dedup: got %d notices, want %d", got, sendsBefore+3)
	}
}

func TestInvestigationWakesCacheBoundedAndHandoffFingerprintIsolated(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietService(t)
	s.stopSuperviseTimers()
	guardErr := i18n.ErrEnglish("assistant-tasks.investigation_review_required")

	// P1-5: Insert 300 distinct active entries within the cooldown window -> strictly capped at 256
	// with oldest entries evicted.
	for i := range maxInvestigationWakes + 44 {
		id := fmt.Sprintf("todo_cap_%03d", i)
		todo := Todo{ID: id, Origin: "conv1", Supervision: &Supervision{Supervisor: "conv1", Investigation: &investigationFindings{Version: 1}}}
		s.notifySupervisorInvestigationReviewBlocked(ctx, todo, guardErr)
		s.supervise.mu.Lock()
		rec := s.supervise.investigationWakes[id]
		rec.at = time.Now().Add(-time.Duration(maxInvestigationWakes+44-i) * time.Millisecond)
		s.supervise.investigationWakes[id] = rec
		s.supervise.mu.Unlock()
	}
	s.supervise.mu.Lock()
	gotLen := len(s.supervise.investigationWakes)
	_, hasOldest := s.supervise.investigationWakes["todo_cap_000"]
	_, hasNewest := s.supervise.investigationWakes[fmt.Sprintf("todo_cap_%03d", maxInvestigationWakes+43)]
	s.supervise.mu.Unlock()
	if gotLen != maxInvestigationWakes {
		t.Fatalf("investigationWakes len = %d, want %d", gotLen, maxInvestigationWakes)
	}
	if hasOldest || !hasNewest {
		t.Fatalf("eviction did not drop oldest / keep newest: hasOldest=%v hasNewest=%v", hasOldest, hasNewest)
	}

	// P2-4: sigIdle handoff fingerprint is independent of rendered SuperviseEntry and never collides with ordinary sigIdle.
	handoff := superviseSignal{Todo: "todo_primary", Kind: sigIdle, Key: "investigation-review|r0|v1|c0|stale=false|n1", Handoff: true}
	ordinary := superviseSignal{Todo: "todo_primary", Kind: sigIdle, Key: "investigation-review|r0|v1|c0|stale=false|n1", Handoff: false}
	kEmpty, hEmpty := digestFingerprint(prompts.SuperviseEntry{}, handoff)
	kRendered, hRendered := digestFingerprint(prompts.SuperviseEntry{Machine: "box", AgentID: "worker-exited", Last: "Done."}, handoff)
	if kEmpty != kRendered || hEmpty != hRendered {
		t.Fatalf("handoff fingerprint depended on rendered entry: (%q,%q) vs (%q,%q)", kEmpty, hEmpty, kRendered, hRendered)
	}
	kOrd, _ := digestFingerprint(prompts.SuperviseEntry{Machine: "box", AgentID: "worker-exited", Last: "Done."}, ordinary)
	if kOrd == kEmpty {
		t.Fatalf("handoff fingerprint collided with ordinary sigIdle: %q", kOrd)
	}
}

func TestMainFindingsTakeoverForUnavailableParentSupervisor(t *testing.T) {
	ctx := context.Background()
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	createParentChild := func(t *testing.T, s *Service, sup string) (Todo, Todo, Todo) {
		t.Helper()
		parent, err := s.newTodo(ctx, "Parent audit", "", sup, "", false)
		must(t, err)
		must(t, s.superviseTodo(ctx, parent.ID, sup, nil, 0, "plan"))
		optIntoFindingReports(t, s, parent.ID)
		child, err := s.newTodo(ctx, "Follow-up task", "", "conv1", "", false)
		must(t, err)
		part := parent.ID
		_, err = s.editTodo(ctx, child.ID, db.TodoEdit{PartOf: &part})
		must(t, err)
		must(t, s.superviseTodo(ctx, child.ID, "conv1", []string{"Finish child work"}, 0, "plan"))
		reassigned, err := s.newTodo(ctx, investigateLogs.Next, "", "conv1", "", false)
		must(t, err)
		must(t, s.superviseTodo(ctx, reassigned.ID, "conv1", []string{investigateLogs.Next}, 0, "plan"))
		_, _, err = s.updateSupervision(ctx, parent.ID, func(v *Supervision) bool {
			v.Investigation = &investigationFindings{Version: 1, Confirmed: 1, ReportedAt: time.Now().UTC(), Items: []recordedFinding{{
				investigationFinding: investigateLogs, Disposition: findingDisposition{ID: investigateLogs.ID, FollowUp: child.ID}, ReportedAt: time.Now().UTC(),
			}}}
			return true
		})
		must(t, err)
		_, err = runJSON(t, s, sup, "task_review", map[string]any{"todo_id": parent.ID, "verdict": reviewAccepted, "note": "Audit complete"})
		must(t, err)
		return todoNow(s, parent.ID), todoNow(s, child.ID), todoNow(s, reassigned.ID)
	}
	setup := func(t *testing.T, sup string, leader bool) (*Service, *fakeHub, Todo, Todo, Todo) {
		t.Helper()
		s, f := newQuietServiceOn(t, &memStore{})
		holdDigest(s)
		f.known[sup], f.known["side2"] = true, true
		f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: sup, MachineID: "server", Assistant: true, Title: "Direction A", Status: proto.StatusIdle},
			proto.Session{SessionID: "side2", MachineID: "server", Assistant: true, Title: "Direction B", Status: proto.StatusIdle},
		)
		if leader {
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{sup} })
		}
		parent, child, reassigned := createParentChild(t, s, sup)
		return s, f, parent, child, reassigned
	}
	reviewFindingsAs := func(t *testing.T, s *Service, caller, todoID string, disp ...findingDisposition) (string, error) {
		args := map[string]any{"todo_id": todoID, "verdict": reviewFindings}
		if len(disp) > 0 {
			args["findings_review"] = findingReview{Version: 1, Dispositions: disp}
		}
		return runJSON(t, s, caller, "task_review", args)
	}

	assertNotHandedOut := func(t *testing.T, err error, label string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "was not handed out from this conversation") {
			t.Fatalf("%s: got %v, want not-handed-out refusal", label, err)
		}
	}
	for _, mode := range []string{"archived_direction", "deleted_direction", "missing_side_session"} {
		t.Run(mode, func(t *testing.T) {
			s, f, parent, child, reassigned := setup(t, "dir1", mode != "missing_side_session")
			switch mode {
			case "archived_direction":
				_, err := s.setArchived(ctx, "server", "dir1", true, titleByUser)
				must(t, err)
			case "deleted_direction":
				s.refreshDurableConversationDeletion(ctx, "server", "dir1", deletedConversation{Machine: "server", ID: "dir1", At: time.Now().UTC()})
			case "missing_side_session":
				f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, proto.Session{SessionID: "side2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			}
			if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": child.ID, "verdict": reviewAccepted, "outcome": outcomeCannot, "note": "Blocked"}); err == nil || !strings.Contains(err.Error(), "Complete or reassign the investigation finding") {
				t.Fatalf("expected follow-up close deadlock, got %v", err)
			}
			_, err := reviewFindingsAs(t, s, "side2", parent.ID, findingDisposition{ID: investigateLogs.ID, FollowUp: reassigned.ID})
			assertNotHandedOut(t, err, "non-main reviewed unavailable parent")
			_, err = runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": parent.ID, "verdict": reviewCancelled, "note": "Cancel"})
			assertNotHandedOut(t, err, "main executed non-findings verdict")
			if _, err := reviewFindingsAs(t, s, "conv1", parent.ID, findingDisposition{ID: investigateLogs.ID}); err == nil {
				t.Fatal("main cleared finding disposition on done parent")
			}
			if out, err := reviewFindingsAs(t, s, "conv1", parent.ID); err != nil || !strings.Contains(out, investigateLogs.ID) {
				t.Fatalf("main read parent findings = (%q, %v)", out, err)
			}
			_, err = reviewFindingsAs(t, s, "conv1", parent.ID, findingDisposition{ID: investigateLogs.ID, FollowUp: reassigned.ID})
			must(t, err)
			_, err = runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": child.ID, "verdict": reviewAccepted, "outcome": outcomeCannot, "note": "Reassigned"})
			must(t, err)
			if todoNow(s, child.ID).DoneAt == nil {
				t.Fatal("child follow-up did not close")
			}
		})
	}
	t.Run("active_supervisor_remains_refused_for_main", func(t *testing.T) {
		s, f, parent, _, reassigned := setup(t, "dir1", true)
		_, err := reviewFindingsAs(t, s, "conv1", parent.ID, findingDisposition{ID: investigateLogs.ID, FollowUp: reassigned.ID})
		assertNotHandedOut(t, err, "main reviewed active direction")
		f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
		_, err = reviewFindingsAs(t, s, "conv1", parent.ID, findingDisposition{ID: investigateLogs.ID, FollowUp: reassigned.ID})
		assertNotHandedOut(t, err, "main reviewed unlisted active direction")
	})
	setupLogical := func(t *testing.T, lc db.LogicalConversation, leader bool, physicalSessions []proto.Session) (*Service, *logicalHistoryMemStore, *fleetDevs, Todo, Todo, Todo) {
		t.Helper()
		st := newLogicalHistoryMemStore(lc)
		s, f := newQuietServiceOn(t, st)
		holdDigest(s)
		f.known["dir1"], f.known["side2"] = true, true
		if leader {
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"dir1"} })
		}
		physical := newFleetDevs()
		physical.add("server", "Computer")
		physical.setSessions("server", physicalSessions)
		s.devs = logicalTestDevices(physical, s)
		s.logicalChanged()
		parent, child, reassigned := createParentChild(t, s, "dir1")
		return s, st, physical, parent, child, reassigned
	}
	asstDir := "/home/u/.persona/assistant"
	basePhys := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "side2", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusIdle},
	}
	baseLC := func(segID, launcher, runtime string) db.LogicalConversation {
		var s1, s2 logwire.Segment
		s1.ID, s1.Ordinal, s1.MachineID, s1.SessionID, s1.SourceHistory, s1.SourceRevision, s1.State = "s1", 1, "server", "dir1", "h1", 1, "retired"
		s2.ID, s2.Ordinal, s2.MachineID, s2.SessionID, s2.Launcher, s2.SourceHistory, s2.SourceRevision, s2.State = "s2", 2, "server", segID, launcher, "h2", 1, "active"
		c := db.LogicalConversation{MachineID: "server", SessionID: "dir1", Epoch: 2, Segments: []logwire.Segment{s1, s2}}
		if runtime != "" {
			c.Routes = map[string]db.SegmentRoute{"s2": {Runtime: runtime}}
		}
		return c
	}
	t.Run("logical_placeholder_inactive_direction_allows_main_and_closes_child", func(t *testing.T) {
		s, _, _, parent, child, reassigned := setupLogical(t, baseLC("seg-gone", "claude", ""), false, basePhys)
		if ns, ok := s.nodeSession("server", "dir1"); !ok || !ns.LogicalPlaceholder || !ns.Assistant {
			t.Fatalf("nodeSession = (%+v, %v), want LogicalPlaceholder", ns, ok)
		}
		if got, ok := s.session(ctx, "server", "dir1"); !ok || got.LogicalPlaceholder || !got.Assistant {
			t.Fatalf("session.get = (%+v, %v), want JSON-stripped placeholder row", got, ok)
		}
		if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": child.ID, "verdict": reviewAccepted, "outcome": outcomeCannot, "note": "Blocked"}); err == nil || !strings.Contains(err.Error(), "Complete or reassign the investigation finding") {
			t.Fatalf("expected follow-up close deadlock, got %v", err)
		}
		_, err := reviewFindingsAs(t, s, "side2", parent.ID, findingDisposition{ID: investigateLogs.ID, FollowUp: reassigned.ID})
		assertNotHandedOut(t, err, "non-main reviewed logical placeholder parent")
		_, err = runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": parent.ID, "verdict": reviewCancelled, "note": "Cancel"})
		assertNotHandedOut(t, err, "main executed non-findings verdict on logical placeholder parent")
		_, err = reviewFindingsAs(t, s, "conv1", parent.ID, findingDisposition{ID: investigateLogs.ID, FollowUp: reassigned.ID})
		must(t, err)
		_, err = runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": child.ID, "verdict": reviewAccepted, "outcome": outcomeCannot, "note": "Reassigned"})
		must(t, err)
		if todoNow(s, child.ID).DoneAt == nil {
			t.Fatal("child follow-up did not close after main logical-placeholder takeover")
		}
	})
	t.Run("logical_placeholder_agy_segment_checks_real_agy_inventory", func(t *testing.T) {
		s, _, physical, parent, _, reassigned := setupLogical(t, baseLC("agy-seg-2", "agy", "agy"), false, basePhys)
		_, err := reviewFindingsAs(t, s, "conv1", parent.ID, findingDisposition{ID: investigateLogs.ID, FollowUp: reassigned.ID})
		assertNotHandedOut(t, err, "Claude-only inventory allowed agy logical placeholder takeover")
		physical.setSessions("server", append(append([]proto.Session(nil), basePhys...), proto.Session{SessionID: "agy-live", MachineID: "server", Cwd: asstDir, Assistant: true, Agent: "agy", Status: proto.StatusIdle}))
		_, err = reviewFindingsAs(t, s, "conv1", parent.ID, findingDisposition{ID: investigateLogs.ID, FollowUp: reassigned.ID})
		must(t, err)
	})
	for _, mode := range []string{"placeholder_only", "active_leader", "zero_turn", "switching", "machine_offline", "live_physical"} {
		t.Run("logical_placeholder_fail_closed_"+mode, func(t *testing.T) {
			lc := baseLC("seg-gone", "claude", "")
			phys := append([]proto.Session(nil), basePhys...)
			switch mode {
			case "placeholder_only":
				phys = nil
			case "zero_turn":
				lc.Segments[1].SourceHistory, lc.Segments[1].SourceRevision = "", 0
			case "switching":
				lc.Switch = &db.ConversationSwitch{OperationID: "op1", Phase: "preparing"}
			case "live_physical":
				phys = append(phys, proto.Session{SessionID: "seg-gone", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusIdle})
			}
			s, st, physical, parent, _, reassigned := setupLogical(t, lc, mode == "active_leader", phys)
			switch mode {
			case "placeholder_only":
				if list, err := s.sessions(ctx, "server"); err != nil || len(list) != 1 || !list[0].LogicalPlaceholder {
					t.Fatalf("expected placeholder-only inventory, got %+v err=%v", list, err)
				}
			case "zero_turn":
				must(t, st.PutSetting(ctx, "node_model.server.seg-gone", map[string]any{"awaiting_first_message": true}))
				if !s.logicalHistory().IsZeroTurnPlaceholderConversation(ctx, "server", "dir1") {
					t.Fatal("precondition failed: expected zero-turn placeholder")
				}
			case "switching":
				if !s.logicalSwitchUnderWay(ctx, "server", "dir1") {
					t.Fatal("precondition failed: expected in-flight switch")
				}
			case "machine_offline":
				physical.mu.Lock()
				physical.machines["server"].away = true
				physical.mu.Unlock()
			case "live_physical":
				if ns, ok := s.nodeSession("server", "dir1"); !ok || ns.LogicalPlaceholder {
					t.Fatalf("precondition failed: expected live physical row, got (%+v, %v)", ns, ok)
				}
			}
			_, err := reviewFindingsAs(t, s, "conv1", parent.ID, findingDisposition{ID: investigateLogs.ID, FollowUp: reassigned.ID})
			assertNotHandedOut(t, err, "mode "+mode)
		})
	}
}

func TestPieceFindingAutoBindTargetsRequestRoot(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietServiceOn(t, &memStore{})

	root, err := s.newTodo(ctx, "Request root", "", "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	piece, err := s.newTodo(ctx, "Audit piece", "", "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.editTodo(ctx, piece.ID, db.TodoEdit{PartOf: &root.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, piece.ID, "conv1", nil, 0, "plan"); err != nil {
		t.Fatal(err)
	}
	optIntoFindingReports(t, s, piece.ID)

	followUp, err := s.newTodo(ctx, "Generic follow-up", "generic notes", "conv1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, followUp.ID, "conv1", []string{"Fix issue"}, 0, "plan"); err != nil {
		t.Fatal(err)
	}

	next := "Inspect missing logs"
	_, _, err = s.updateSupervision(ctx, piece.ID, func(v *Supervision) bool {
		v.Investigation = &investigationFindings{
			Version:    1,
			Confirmed:  1,
			ReportedAt: time.Now().UTC(),
			Items: []recordedFinding{{
				investigationFinding: investigationFinding{ID: "f_piece", Summary: "Log gap", Next: next},
				ReportedAt:           time.Now().UTC(),
			}},
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{
		"todo_id": piece.ID,
		"verdict": reviewFindings,
		"findings_review": findingReview{
			Version:      1,
			Dispositions: []findingDisposition{{ID: "f_piece", FollowUp: followUp.ID}},
		},
	}); err != nil {
		t.Fatalf("review findings failed: %v", err)
	}

	updatedFollowUp := todoNow(s, followUp.ID)
	if updatedFollowUp.PartOf != root.ID {
		t.Fatalf("follow-up PartOf = %q, want request root %q", updatedFollowUp.PartOf, root.ID)
	}
	if !strings.Contains(updatedFollowUp.Notes, next) {
		t.Fatalf("follow-up Notes = %q, want exact next action %q written after PartOf bind", updatedFollowUp.Notes, next)
	}

	if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{
		"todo_id":           piece.ID,
		"verdict":           reviewAccepted,
		"note":              "Handled by follow-up",
		"deferred_scope":    "Follow-up investigation",
		"follow_up_todo_id": followUp.ID,
	}); err != nil {
		t.Fatalf("piece closeout after sibling root bind failed: %v", err)
	}
}
