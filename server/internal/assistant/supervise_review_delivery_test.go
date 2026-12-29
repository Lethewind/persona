//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDeliveryGateContractPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, completion, global, title, refusal string
		merged, live, unbound                    bool
	}{
		{name: "draft needs a PR", completion: "draft", global: deliveryGateOff, unbound: true, refusal: "requires a delivery PR"},
		{name: "ready needs a PR", completion: "ready", global: deliveryGateOff, unbound: true, refusal: "requires a delivery PR"},
		{name: "landed needs a PR", completion: "landed", global: deliveryGateMerged, unbound: true, refusal: "requires a delivery PR"},
		{name: "verified needs a PR", completion: "verified", global: deliveryGateLive, unbound: true, refusal: "requires a delivery PR"},
		{name: "local work inherits merged", completion: "inherit", global: deliveryGateMerged, unbound: true},
		{name: "legacy draft respects merged", completion: "draft", global: deliveryGateMerged, refusal: "not merged"},
		{name: "legacy ready respects merged", completion: "ready", global: deliveryGateMerged, refusal: "not merged"},
		{name: "legacy draft respects live", completion: "draft", global: deliveryGateLive, merged: true, refusal: "not live"},
		{name: "legacy ready respects live", completion: "ready", global: deliveryGateLive, merged: true, refusal: "not live"},
		{name: "legacy landed respects live", completion: "landed", global: deliveryGateLive, merged: true, refusal: "not live"},
		{name: "landed requires merge even with global off", completion: "landed", global: deliveryGateOff, title: "Do not stop at PR", refusal: "not merged"},
		{name: "verified requires a live build", completion: "verified", global: deliveryGateOff, merged: true, refusal: "not live"},
		{name: "verified accepts a live build", completion: "verified", global: deliveryGateOff, merged: true, live: true},
		{name: "inherit uses the global gate without guessing", completion: "inherit", global: deliveryGateMerged, title: "Stop at the draft PR", refusal: "not merged"},
		{name: "title never waives the linked PR gate", global: deliveryGateMerged, title: "Stop at the draft PR", refusal: "not merged"},
		{name: "goal never waives the linked PR gate", global: deliveryGateMerged, title: "Do not deploy, stop at the draft PR", refusal: "not merged"},
		{name: "legacy negation does not opt out", global: deliveryGateMerged, title: "Do not stop at PR", refusal: "not merged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, _ := newTaskService(t)
			title := tc.title
			if title == "" {
				title = "Deliver the artifact"
			}
			todo := startPlanTask(t, s, planTaskArgs(false, title, title, "The artifact is reviewed"))
			s.deploy.forge = &fakeForge{merged: tc.merged, sha: mergeSHA, contains: map[string]bool{oldHub: tc.live}}
			s.deploy.hubBuild = (&runningHub{commit: oldHub}).build
			s.deploy.listPaths = []string{}
			if !tc.unbound {
				s.setTaskStage(ctx, todo.ID, "review", "https://github.com/o/r/pull/9")
			}
			setDeliveryGate(t, s, deliveryGateOff)
			if tc.completion != "" {
				if _, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
					"todo_id": todo.ID, "change": "Set the delivery milestone", "why": "Updated task scope",
					"completion_mode": tc.completion,
				}); err != nil {
					t.Fatal(err)
				}
			}
			setDeliveryGate(t, s, tc.global)
			_, err := s.qualifyDelivery(ctx, todoNow(s, todo.ID))
			failSupervisionIf(t, tc.refusal == "" && err != nil, "delivery was refused: %v", err)
			failSupervisionIf(t, tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)), "delivery error = %v, want %q", err, tc.refusal)
		})
	}
}

func TestStructuredAcceptanceReadsTheRecordedPRWithoutTranscriptRecovery(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := t.Context()
	s.deploy.forge = &fakeForge{merged: true}
	const pr = "https://github.com/example/app/pull/42"
	s.setTaskStage(ctx, todo.ID, "review", pr)
	if _, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
		"todo_id": todo.ID, "change": "Use the merge milestone", "why": "Record the delivery contract", "completion_mode": "landed",
	}); err != nil {
		t.Fatal(err)
	}
	f.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: `<closeout status="done">
artifact: pr https://github.com/example/app/pull/44
artifact: pr https://github.com/example/app/pull/45
</closeout>`})
	f.mu.Lock()
	before := f.itemReads
	f.mu.Unlock()
	if _, err := s.qualifyDelivery(ctx, todoNow(s, todo.ID)); err != nil {
		t.Fatalf("the recorded merged PR did not satisfy the contract: %v", err)
	}
	f.mu.Lock()
	after := f.itemReads
	f.mu.Unlock()
	failSupervisionIf(t, after != before || todoNow(s, todo.ID).PRURL != pr, "delivery verification read %d transcript pages or changed the recorded PR", after-before)
}

func TestDeliveryGateRetriesWhenCompletionModeChangesDuringVerification(t *testing.T) {
	ctx := t.Context()
	forge := &fakeForge{merged: true, sha: mergeSHA}
	s, todo := deliveryReviewService(t, forge, nil, false)
	setDeliveryGate(t, s, deliveryGateMerged)
	setMode := func(mode string) {
		if _, err := runJSON(t, s, "conv1", "task_scope", map[string]any{
			"todo_id": todo.ID, "change": "Update the delivery milestone", "why": "The scope changed",
			"completion_mode": mode,
		}); err != nil {
			t.Fatal(err)
		}
	}
	setMode("landed")
	s.deploy.forge = scopeChangeForge{forge, func() { setMode("verified") }}
	if _, err := s.qualifyDelivery(ctx, todoNow(s, todo.ID)); !errors.Is(err, db.ErrTodoDeliveryChanged) {
		t.Fatalf("review used stale delivery checks: %v", err)
	}
}

func TestAcceptedNeedsTheTasksPRLive(t *testing.T) {
	for _, tc := range []struct {
		name          string
		forge         *fakeForge
		hub           string
		off, verified bool
		extra         map[string]any
		refuse        string
	}{
		{name: "unmerged", forge: &fakeForge{}, hub: oldHub, refuse: "not merged"},
		{name: "unmerged, unverifiable hub", forge: &fakeForge{}, refuse: "not merged"},
		{name: "merged, not deployed", forge: &fakeForge{merged: true, sha: mergeSHA, contains: map[string]bool{oldHub: false}}, hub: oldHub, refuse: "does not contain it yet"},
		{name: "forge error", forge: &fakeForge{err: errors.New("403")}, hub: oldHub, refuse: "交付状态暂时无法验证"},
		{name: "forge error, unverifiable hub", forge: &fakeForge{err: errors.New("403")}, refuse: "交付状态暂时无法验证"},
		{name: "the review's link names the unmerged PR", forge: &fakeForge{}, hub: oldHub, extra: map[string]any{"link": "https://github.com/o/r/pull/9"}, refuse: "not merged"},
		{name: "deployed", forge: &fakeForge{merged: true, sha: mergeSHA, contains: map[string]bool{oldHub: true}}, hub: oldHub},
		{name: "merged, commitless hub", forge: &fakeForge{merged: true}},
		{name: "merged, other repository", forge: &fakeForge{merged: true, sha: mergeSHA}, hub: oldHub},
		{name: "verified, commitless hub", forge: &fakeForge{merged: true}, verified: true, refuse: "no applicable deployment"},
		{name: "verified, other repository", forge: &fakeForge{merged: true, sha: mergeSHA}, hub: oldHub, verified: true, refuse: "no applicable deployment"},
		{name: "switch off", forge: &fakeForge{}, hub: oldHub, off: true},
		{name: "outcome cannot", forge: &fakeForge{}, hub: oldHub, extra: map[string]any{"outcome": "cannot", "reason": "做不了"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hub *runningHub
			if tc.hub != "" {
				hub = &runningHub{commit: tc.hub}
			}
			s, todo := deliveryReviewService(t, tc.forge, hub, tc.off)
			if tc.verified {
				requireSupervisionOK(t, supervisionEditError(runJSON(t, s, "conv1", "task_scope", map[string]any{"todo_id": todo.ID, "change": "Require deployment", "why": "Verify the running build", "completion_mode": "verified"})))
			}
			if tc.extra["outcome"] == acceptance.OutcomeCannot {
				if _, err := acceptReview(s, todo.ID, map[string]any{"outcome": "cannot", "reason": "No access", "user_check": true}); err == nil || !strings.Contains(err.Error(), "user_check") {
					t.Fatalf("cannot requested Pass: %v", err)
				}
			}
			res, err := acceptReview(s, todo.ID, tc.extra)
			got := todoNow(s, todo.ID)
			if tc.refuse == "" {
				failSupervisionIf(t, err != nil, "refused: %v", err)
				failSupervisionIf(t, got.DoneAt == nil, "not closed: %s", res)
				if tc.extra["outcome"] == acceptance.OutcomeCannot {
					review := triageLatestReview(got.Supervision)
					if _, ready, err := s.prerequisiteSatisfied(t.Context(), got, true, true); err != nil || ready || !review.Cannot || review.VerifiedDelivery != nil || review.DeliveryVerification != nil || !(&acceptance.Ask{AskedAt: todo.CreatedAt}).Stale(taskFacts(got)) {
						t.Fatalf("cannot counted as delivery: %+v, %v", review, err)
					}
				}
				return
			}
			failSupervisionIf(t, err == nil || !strings.Contains(err.Error(), tc.refuse) || (tc.forge.err == nil && !strings.Contains(err.Error(), "external_event")), "accepted (%v): %s", err, res)
			failSupervisionIf(t, got.DoneAt != nil, "closed at %v", got.DoneAt)
			if v := got.Supervision; v != nil && v.State == reviewAccepted {
				t.Fatalf("the ledger says accepted: %+v", v)
			}
		})
	}
}

func TestAcceptedLocalDeployWithDisplayPR(t *testing.T) {
	const pr, issue = "https://github.com/o/r/pull/9", "https://github.com/o/r/issues/42"
	for _, tc := range []struct {
		name, binding, role, refusal string
		deploy, stagePR, merged      bool
	}{
		{name: "local deploy", deploy: true},
		{name: "reference issue", deploy: true, binding: issue, role: repository.LinkRoleReference},
		{name: "display link without ownership"},
		{name: "stage PR", deploy: true, stagePR: true, refusal: "the PR is not merged"},
		{name: "delivery PR", deploy: true, binding: pr, role: repository.LinkRoleDelivery, merged: true, refusal: "does not contain it yet"},
		{name: "delivery issue", deploy: true, binding: issue, role: repository.LinkRoleDelivery, refusal: "still open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newMemRepoStore()
			s, _ := newQuietServiceOn(t, st)
			todo := startPlanTask(t, s, planTaskArgs(false, "Deploy locally", "Verify the local build", "Local deployment verified"))
			setDeliveryGate(t, s, deliveryGateLive)
			if tc.stagePR {
				s.setTaskStage(t.Context(), todo.ID, "review", pr)
			}
			if tc.binding != "" {
				if _, err := st.SetTodoRepositoryLinks(t.Context(), todo.ID, "repo_o_r", repository.LinksInput{
					Links: []repository.LinkInput{{URL: tc.binding, Role: tc.role}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			s.deploy.forge = &fakeForge{merged: tc.merged, sha: mergeSHA, contains: map[string]bool{oldHub: false}}
			s.deploy.hubBuild = (&runningHub{commit: oldHub}).build
			s.deploy.listPaths = []string{}
			checks := completeReviewChecks(todo)
			if tc.deploy {
				checks[0].Artifacts = []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "local-build"}}
			}
			_, err := acceptReview(s, todo.ID, map[string]any{"link": pr, "checks": checks})
			got := todoNow(s, todo.ID)
			if tc.refusal != "" {
				failSupervisionIf(t, err == nil || !strings.Contains(err.Error(), tc.refusal) || got.DoneAt != nil, "delivery should stay open with %q, got %v", tc.refusal, err)
				return
			}
			failSupervisionIf(t, err != nil || got.DoneAt == nil, "local deployment did not close: %v", err)
			last := got.Supervision.Reviews[len(got.Supervision.Reviews)-1]
			failSupervisionIf(t, last.Link != pr || got.PRURL != "", "display PR was lost or bound to the task: review %q, task %q", last.Link, got.PRURL)
		})
	}
}

func TestDeliveryHostSetupGuidance(t *testing.T) {
	service := withKnowledge(&Service{hub: &fakeHub{}})
	for _, cause := range []error{errGitHubUnconfigured, errGitLabTokenUnreadable, &repository.ProviderError{Code: "not_signed_in"}, errReviewUnsupported} {
		err := service.deliveryUnavailable(t.Context(), "task", "PR", fmt.Errorf("lookup: %w", cause))
		if !errors.Is(err, cause) || !strings.Contains(err.Error(), "reference") || !strings.Contains(err.Error(), "delivery_gate") {
			t.Errorf("missing recovery guidance for %v: %v", cause, err)
		}
	}
}

func TestAcceptedUnavailableDoesNotCallWorkUnfinished(t *testing.T) {
	s, todo := deliveryReviewService(t, &fakeForge{err: errors.New("verification unavailable")}, &runningHub{commit: oldHub}, false)
	_, err := acceptReview(s, todo.ID, nil)
	failSupervisionIf(t, err == nil || !strings.Contains(err.Error(), "交付状态暂时无法验证"), "missing unavailable-verification guidance: %v", err)
	for _, old := range []string{"is not live", "agent_send", "external_event", "outcome cannot"} {
		failSupervisionIf(t, strings.Contains(err.Error(), old), "unfinished-work guidance %q remains: %v", old, err)
	}
	if got := todoNow(s, todo.ID); got.DoneAt != nil {
		t.Fatalf("unavailable verification closed the task: %+v", got)
	}
	t.Logf("unavailable verification refusal: %v", err)
}

func TestAcceptedRemovesConfirmedNonPR(t *testing.T) {
	for _, hub := range []string{"", oldHub} {
		for _, kind := range []string{"issue", "missing", "cached outage"} {
			t.Run(kind+"/"+hub, func(t *testing.T) {
				var running *runningHub
				if hub != "" {
					running = &runningHub{commit: hub}
				}
				s, todo := deliveryReviewService(t, &fakeForge{}, running, false)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/repos/o/r/issues/9":
						if kind == "missing" {
							http.NotFound(w, r)
						} else {
							_, _ = w.Write([]byte(`{"number":9}`))
						}
					case "/repos/o/r/pulls":
						_, _ = w.Write([]byte(`[]`))
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				s.deploy.forge = githubForge{base: server.URL, client: server.Client()}
				ctx := context.Background()
				s.watchDeploy(ctx, todo.ID, deployWatch{PR: "https://github.com/o/r/pull/9", Since: time.Now()})
				s.setTaskDelivery(ctx, todo.ID, TodoDelivery{State: deliveryMerged})
				if kind == "cached outage" {
					s.deploy.githubDown = time.Now().Add(time.Hour)
				}
				if res, err := acceptReview(s, todo.ID, map[string]any{"link": "https://github.com/o/r/issues/9"}); err != nil {
					t.Fatalf("confirmed non-PR still blocked acceptance: %v (%s)", err, res)
				}
				got := todoNow(s, todo.ID)
				failSupervisionIf(t, got.DoneAt == nil || got.PRURL != "" || len(got.PRs) != 0 || got.Supervision.State != reviewAccepted, "not accepted without the false PR: %+v", got)
				stages := s.todoStages(ctx)
				if st := stages[todo.ID]; st.PR != "" || len(st.PRs) != 0 || st.Deploy != nil {
					t.Fatalf("false PR survived in stage storage: %+v", st)
				}
			})
		}
	}
}

func TestAcceptedDoesNotDiscardUnconfirmedPR(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		repo   int
	}{
		{"private repository 404", 404, "", 404},
		{"PR access denied despite visible repository", 404, "", 403},
		{"PR access response not authoritative", 404, `{}`, 200},
		{"PR metadata still exists", 200, `{"pull_request":{}}`, 0},
		{"authentication required", 401, "", 0},
		{"forbidden", 403, "", 0},
		{"invalid request", 422, "", 0},
		{"rate limited", 429, "", 0},
		{"upstream failure", 503, "", 0},
		{"invalid JSON", 200, `{`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, todo := deliveryReviewService(t, &fakeForge{}, &runningHub{commit: oldHub}, false)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status, body := 404, ""
				if r.URL.Path == "/repos/o/r/issues/9" {
					status, body = tc.status, tc.body
				} else if r.URL.Path == "/repos/o/r/pulls" {
					status, body = tc.repo, tc.body
				} else if r.URL.Path == "/repos/o/r" {
					status, body = http.StatusOK, `{"full_name":"o/r"}`
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			s.deploy.forge = githubForge{base: server.URL, client: server.Client()}
			if _, err := acceptReview(s, todo.ID, nil); err == nil {
				t.Fatal("accepted an unconfirmed PR")
			}
			got := todoNow(s, todo.ID)
			failSupervisionIf(t, got.DoneAt != nil || got.PRURL != "https://github.com/o/r/pull/9", "unconfirmed PR was discarded: %+v", got)
		})
	}
}

func TestAcceptedNonPRCannotHideEarlierRealPR(t *testing.T) {
	s, todo := deliveryReviewServiceOn(t, &fakeForge{}, &runningHub{commit: oldHub}, false, repositorystore.New(todoTestDB(t)))
	ctx := context.Background()
	s.setTaskStage(ctx, todo.ID, "review", "https://github.com/o/r/pull/10")
	s.hub.(*fakeHub).setItems(append(artifactCreationItems(todo, "https://github.com/o/r/pull/9"), proto.Item{Role: "assistant", Kind: proto.KindText, TS: artifactTurnAt(todo),
		Text: "<closeout status=\"not_done\" merged=\"no\" deployed=\"no\">\n" +
			"artifact: pr https://github.com/o/r/pull/9\n</closeout>"})...)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/10":
			_, _ = w.Write([]byte(`{"number":10}`))
		case "/repos/o/r/issues/9":
			_, _ = w.Write([]byte(`{"pull_request":{}}`))
		case "/repos/o/r/pulls/9":
			_, _ = w.Write([]byte(`{"merged":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	s.deploy.forge = githubForge{base: server.URL, client: server.Client()}
	if _, err := acceptReview(s, todo.ID, nil); err == nil || !strings.Contains(err.Error(), "not merged") {
		t.Fatalf("earlier unmerged PR was not checked: %v", err)
	}
	got := todoNow(s, todo.ID)
	failSupervisionIf(t, got.DoneAt != nil || got.PRURL != "https://github.com/o/r/pull/9" || slices.Contains(got.PRs, "https://github.com/o/r/pull/10"), "incorrect PR history after recovery: %+v", got)
	failSupervisionIf(t, !s.deploy.githubDown.IsZero(), "a non-PR 404 put unrelated PR verification on cooldown")
}

func TestForgetTaskPRKeepsStateOnWriteFailure(t *testing.T) {
	st := &memStore{}
	s, _ := newTaskServiceOn(t, st)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "Research findings", "", "conv1", "")
	requireSupervisionOK(t, err)
	pr := "https://github.com/o/r/pull/9"
	s.setTaskStage(ctx, todo.ID, "review", pr)
	st.FailPuts(errors.New("database unavailable"))
	if err := s.forgetTaskPR(ctx, todo.ID, pr, "https://github.com/o/r/pull/8"); err == nil {
		t.Fatal("non-PR removal succeeded without persisting it")
	}
	st.FailPuts(nil)
	if got := todoNow(s, todo.ID); got.PRURL != pr {
		t.Fatalf("in-memory task changed on failed write: %+v", got)
	}
	if got := s.todoStages(ctx)[todo.ID]; got.PR != pr {
		t.Fatalf("stage book changed on failed write: %+v", got)
	}
}

func TestForgetTaskPRPersistsRemoval(t *testing.T) {
	st := &memStore{}
	s, _ := newTaskServiceOn(t, st)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "Research findings", "", "conv1", "")
	requireSupervisionOK(t, err)
	pr := "https://github.com/o/r/pull/9"
	real := "https://github.com/o/r/pull/8"
	s.setTaskStage(ctx, todo.ID, "review", pr)
	s.setTaskStage(ctx, todo.ID, "review", real)
	s.setTaskStage(ctx, todo.ID, "review", pr)
	s.watchDeploy(ctx, todo.ID, deployWatch{PR: pr, Since: time.Now()})
	requireSupervisionOK(t, s.forgetTaskPR(ctx, todo.ID, pr, real))
	restarted, _ := newTaskServiceOn(t, st)
	got := restarted.todoStages(ctx)[todo.ID]
	failSupervisionIf(t, got.PR != real || slices.Contains(got.PRs, pr) || got.Deploy != nil, "non-PR removal did not survive restart: %+v", got)
	if current := todoNow(s, todo.ID); current.PRURL != real || slices.Contains(current.PRs, pr) {
		t.Fatalf("task disagrees with persisted stages: %+v", current)
	}
}

func TestDefaultMergedDeliveryGate(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	if got := s.deliveryGate(t.Context()); got != deliveryGateMerged {
		t.Fatalf("default delivery_gate = %q, want %q", got, deliveryGateMerged)
	}
	s.setTaskStage(t.Context(), todo.ID, "review", "https://github.com/o/r/pull/21")
	s.deploy.forge = &fakeForge{}
	if _, err := acceptReview(s, todo.ID, nil); err == nil || !strings.Contains(err.Error(), "not merged") || !strings.Contains(err.Error(), "external_event") || !strings.Contains(err.Error(), "someone_else") || !strings.Contains(err.Error(), "pr_event=terminal") {
		t.Fatalf("missing merge wait guidance: %v", err)
	}
	s.deploy.forge = &fakeForge{err: errors.New("429 rate limited")}
	if _, err := acceptReview(s, todo.ID, nil); err == nil || !strings.Contains(err.Error(), "交付状态暂时无法验证") || todoNow(s, todo.ID).DoneAt != nil {
		t.Fatalf("unavailable host did not block acceptance: %v", err)
	}
	s.deploy.forge = &fakeForge{merged: true, sha: mergeSHA}
	if _, err := acceptReview(s, todo.ID, nil); err != nil || todoNow(s, todo.ID).DoneAt == nil {
		t.Fatalf("merged PR required deployment: %v", err)
	}
}

func newDeliveryGateTask(t *testing.T, task map[string]any, forge *fakeForge, links ...repository.LinkInput) (*Service, *memRepoStore, Todo) {
	t.Helper()
	st := newMemRepoStore()
	s, f := newQuietServiceOn(t, st)
	seedVerifiedOwnerTurn(t, s, f, s.mainMachine(t.Context()), "conv1", "Fix issue")
	base := map[string]any{"machine": "box", "cwd": "/code/app", "readonly": false, "user_requested": true, "why": "repo"}
	for k, v := range task {
		base[k] = v
	}
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{base}})
	requireSupervisionOK(t, supervisionEditError(s.toolTaskPlan(context.Background(), "conv1", raw)))
	waitFor(t, "agent", func() bool { return len(onlyTodo(s).Agents) == 1 })
	todo := onlyTodo(s)
	if len(links) > 0 {
		if _, err := st.SetTodoRepositoryLinks(context.Background(), todo.ID, "repo_o_r", repository.LinksInput{Links: links}); err != nil {
			t.Fatalf("link todo repositories: %v", err)
		}
	}
	s.deploy.forge = forge
	s.deploy.hubBuild = func(context.Context) (string, string, error) { return "dev", "", nil }
	s.deploy.listPaths = []string{}
	return s, st, todo
}

// Under merged (default) and live, linked repository issues must be CLOSED and repository PR links must be MERGED;
// under off, neither blocks.
func TestDeliveryGateChecksLinkedRepositoryIssuesAndPRs(t *testing.T) {
	t.Run("landed requires linked issue closure even with global off", func(t *testing.T) {
		forge := &fakeForge{merged: true, sha: mergeSHA, issueStates: map[string]string{"o/r#42": "open"}}
		s, _, todo := newDeliveryGateTask(t, map[string]any{
			"title": "Fix bug #42", "prompt": "Fix issue #42", "completion_mode": "landed",
			"done_when": []string{"PR merged and issue #42 closed"},
		}, forge, repository.LinkInput{URL: "https://github.com/o/r/issues/42"}, repository.LinkInput{URL: "https://github.com/o/r/pull/9"})
		setDeliveryGate(t, s, deliveryGateOff)
		checks := []ReviewCheck{{Criterion: "PR merged and issue #42 closed", Met: true, Evidence: "PR #9 merged"}}
		_, err := acceptReview(s, todo.ID, map[string]any{"checks": checks})
		failSupervisionIf(t, err == nil || !strings.Contains(err.Error(), "https://github.com/o/r/issues/42") || !strings.Contains(err.Error(), "still open") || !strings.Contains(err.Error(), "external_event"), "open linked issue did not block acceptance: %v", err)
		if got := todoNow(s, todo.ID); got.DoneAt != nil {
			t.Fatal("task closed while linked issue remained open")
		}
		forge.mu.Lock()
		forge.issueStates["o/r#42"] = "closed"
		forge.mu.Unlock()
		if _, err := acceptReview(s, todo.ID, map[string]any{"checks": checks}); err != nil {
			t.Fatalf("closed issue still blocked acceptance: %v", err)
		}
		if got := todoNow(s, todo.ID); got.DoneAt == nil {
			t.Fatal("task did not close after PR merged and issue closed")
		}
	})

	t.Run("unmerged repository pull_request link blocks even without t.PRURL", func(t *testing.T) {
		s, _, todo := newDeliveryGateTask(t, map[string]any{
			"title": "Ship fix", "prompt": "Ship fix", "done_when": []string{"Fix merged"},
		}, &fakeForge{merged: false}, repository.LinkInput{URL: "https://github.com/o/r/pull/15"})
		checks := []ReviewCheck{{Criterion: "Fix merged", Met: true, Evidence: "opened PR #15"}}
		if _, err := acceptReview(s, todo.ID, map[string]any{"checks": checks}); err == nil || !strings.Contains(err.Error(), "not merged") {
			t.Fatalf("unmerged repository PR link did not block: %v", err)
		}
		setDeliveryGate(t, s, deliveryGateOff)
		if _, err := acceptReview(s, todo.ID, map[string]any{"checks": checks}); err != nil {
			t.Fatalf("delivery_gate=off still blocked: %v", err)
		}
	})

	t.Run("delivery link roles and explicit modes control acceptance", func(t *testing.T) {
		s, st, roTodo := newDeliveryGateTask(t, map[string]any{
			"title": "Investigate issue #42", "prompt": "Investigate issue #42", "readonly": true, "goal": "Root cause of #42",
		}, &fakeForge{merged: false, issueStates: map[string]string{"o/r#42": "open"}}, repository.LinkInput{URL: "https://github.com/o/r/issues/42"})
		st.mu.Lock()
		st.sets[roTodo.ID].Repositories[0].Links[0].Role = repository.LinkRoleReference
		st.mu.Unlock()
		reportCleanFindings(t, s, roTodo)
		if _, err := acceptReview(s, roTodo.ID, map[string]any{"checks": []ReviewCheck{}, "user_check": true}); err != nil {
			t.Fatalf("read-only task was blocked under default merged: %v", err)
		}
		s2, _, prOnlyTodo := newDeliveryGateTask(t, map[string]any{
			"title": "Open draft PR", "prompt": "Prepare a draft PR", "done_when": []string{"仅提交草稿 PR 并附测试日志"},
		}, &fakeForge{merged: false})
		s2.setTaskStage(context.Background(), prOnlyTodo.ID, "review", "https://github.com/o/r/pull/21")
		checks := []ReviewCheck{{Criterion: "仅提交草稿 PR 并附测试日志", Met: true, Evidence: "draft PR #21"}}
		for _, gate := range []string{deliveryGateLive, deliveryGateMerged} {
			setDeliveryGate(t, s2, gate)
			if _, err := acceptReview(s2, prOnlyTodo.ID, map[string]any{"checks": checks}); err == nil || !strings.Contains(err.Error(), "not merged") {
				t.Fatalf("PR-only prose bypassed %s: %v", gate, err)
			}
		}
		if _, err := runJSON(t, s2, "conv1", "task_scope", map[string]any{
			"todo_id": prOnlyTodo.ID, "change": "Deliver a draft PR", "why": "The scope is a draft", "completion_mode": "draft",
		}); err == nil || !strings.Contains(err.Error(), "inherit") {
			t.Fatalf("draft scope under merged: %v", err)
		}
	})

	t.Run("unconfigured GitHub linked issue fails closed under merged and live", func(t *testing.T) {
		s, _, todo := newDeliveryGateTask(t, map[string]any{
			"title": "Fix bug #42", "prompt": "Fix issue #42", "done_when": []string{"Issue #42 closed"},
		}, &fakeForge{merged: true, sha: mergeSHA, issueStateErr: fmt.Errorf("%w: no gh auth", errGitHubUnconfigured)}, repository.LinkInput{URL: "https://github.com/o/r/issues/42"})
		checks := []ReviewCheck{{Criterion: "Issue #42 closed", Met: true, Evidence: "verified"}}
		for _, gate := range []string{deliveryGateLive, deliveryGateMerged} {
			setDeliveryGate(t, s, gate)
			_, err := acceptReview(s, todo.ID, map[string]any{"checks": checks})
			failSupervisionIf(t, err == nil || !strings.Contains(err.Error(), "github.com") || todoNow(s, todo.ID).DoneAt != nil ||
				!strings.Contains(err.Error(), "reference") || !strings.Contains(err.Error(), "delivery_gate"), "%s gate needs a verified issue: %v", gate, err)
		}
	})

	t.Run("repository link store failure fails closed as temporary verification error", func(t *testing.T) {
		s, st, todo := newDeliveryGateTask(t, map[string]any{
			"title": "Fix bug #42", "prompt": "Fix issue #42", "done_when": []string{"Fix merged"},
		}, &fakeForge{merged: true, sha: mergeSHA})
		st.mu.Lock()
		st.todoReposErr = errors.New("db connection reset")
		st.mu.Unlock()
		checks := []ReviewCheck{{Criterion: "Fix merged", Met: true, Evidence: "merged"}}
		res, err := acceptReview(s, todo.ID, map[string]any{"checks": checks})
		failSupervisionIf(t, err == nil || !strings.Contains(err.Error(), "db connection reset") ||
			(!strings.Contains(err.Error(), "暂时无法验证") && !strings.Contains(err.Error(), "temporarily cannot be verified")), "repository store failure did not fail closed: res=%q err=%v", res, err)
		if got := todoNow(s, todo.ID); got.DoneAt != nil {
			t.Fatal("task closed despite repository link store failure")
		}
		st.mu.Lock()
		st.todoReposErr = nil
		st.mu.Unlock()
		if _, err := acceptReview(s, todo.ID, map[string]any{"checks": checks}); err != nil {
			t.Fatalf("acceptance failed after repository store recovery: %v", err)
		}
		if got := todoNow(s, todo.ID); got.DoneAt == nil {
			t.Fatal("task did not close after repository store recovery")
		}
	})
}

func TestReferenceIssueDoesNotBlockAcceptance(t *testing.T) {
	issueURL := "https://github.com/o/r/issues/42"
	s, _, todo := newDeliveryGateTask(t, map[string]any{
		"title": "Fix bug #42", "prompt": "Fix issue #42", "done_when": []string{"Issue #42 closed"},
	}, &fakeForge{issueStates: map[string]string{"o/r#42": "open"}}, repository.LinkInput{URL: issueURL, Role: repository.LinkRoleReference})
	requireSupervisionEqual(t, linkRoles(t, s, todo.ID)[issueURL], repository.LinkRoleReference, "issue stored as %q, want reference")
	checks := []ReviewCheck{{Criterion: "Issue #42 closed", Met: true, Evidence: "reference only"}}
	if _, err := acceptReview(s, todo.ID, map[string]any{"checks": checks}); err != nil {
		t.Fatalf("open reference issue blocked acceptance: %v", err)
	}
	if got := todoNow(s, todo.ID); got.DoneAt == nil {
		t.Fatal("task stayed open although its only linked issue was a reference")
	}
}

// Three-tier delivery_gate setting works via HTTP PUT/GET and persona_settings while staying backward-compatible
// with legacy done_needs_delivery boolean configs.
func TestDeliveryGateSettingsAndBackwardCompat(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())

	checkGate := func(want string) {
		t.Helper()
		if view := s.view(ctx, false); view.DeliveryGate != want || view.DoneNeedsDelivery != (want == deliveryGateLive) {
			t.Fatalf("view = %q / %v, want %q", view.DeliveryGate, view.DoneNeedsDelivery, want)
		}
	}
	checkGate(deliveryGateMerged)
	setSettings(t, s, func(v *Settings) { v.DoneNeedsDelivery = new(true) })
	checkGate(deliveryGateLive)
	setSettings(t, s, func(v *Settings) { v.DoneNeedsDelivery = new(false) })
	checkGate(deliveryGateOff)

	// persona_settings get/set for assistant.delivery_gate.
	tool := settingsToolAs(ctx, s, "c1")
	if out, _ := tool(`{"action":"get","key":"assistant.delivery_gate"}`); out != deliveryGateOff {
		t.Fatalf("get delivery_gate = %q, want off", out)
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.delivery_gate","value":"invalid"}`); !isErr || !strings.Contains(out, "off, merged or live") {
		t.Fatalf("invalid tier not refused: %v %s", isErr, out)
	}
	wantCard := i18n.T(i18n.Default, "assistant-settings_tool.change_delivery_gate", i18n.Args{
		"before": i18n.T(i18n.Default, "assistant-settings_tool.delivery_gate_off"),
		"after":  i18n.T(i18n.Default, "assistant-settings_tool.delivery_gate_merged"),
	})
	approveNext := func(wantSummary string) {
		card, ok := awaitCard(s)
		if !ok {
			t.Error("no approval card")
			return
		}
		if wantSummary != "" && cardChange(card.Summary) != wantSummary {
			t.Errorf("card %q, want %q", card.Summary, wantSummary)
		}
		raw, _ := json.Marshal(proto.Resolution{Allow: new(true)})
		_, _ = s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: raw})
	}
	go approveNext(wantCard)
	if out, isErr := tool(`{"action":"set","key":"assistant.delivery_gate","value":"merged"}`); isErr || !strings.Contains(out, "assistant.delivery_gate is merged") {
		t.Fatalf("set delivery_gate merged failed: %v %s", isErr, out)
	}
	if out, _ := tool(`{"action":"get","key":"assistant.delivery_gate"}`); out != deliveryGateMerged {
		t.Fatalf("after set, get = %q, want merged", out)
	}

	// Regression: passing JSON null to legacy assistant.done_needs_delivery must be rejected, create no approval card,
	// and keep the default merged gate unchanged.
	if out, isErr := tool(`{"action":"set","key":"assistant.done_needs_delivery","value":null}`); !isErr || !strings.Contains(out, "value must be true or false") {
		t.Fatalf("legacy done_needs_delivery=null not refused: %v %q", isErr, out)
	}
	if len(s.pendingQuestions()) != 0 {
		t.Fatalf("legacy done_needs_delivery=null created approval card(s): %d", len(s.pendingQuestions()))
	}
	checkGate(deliveryGateMerged)

	// Regression: setting legacy assistant.done_needs_delivery=false from default merged must disable the gate (off),
	// not return "unchanged", and clearing DeliveryGate persists the off tier.
	wantMergedToOff := i18n.T(i18n.Default, "assistant-settings_tool.change_delivery_gate", i18n.Args{
		"before": i18n.T(i18n.Default, "assistant-settings_tool.delivery_gate_merged"),
		"after":  i18n.T(i18n.Default, "assistant-settings_tool.delivery_gate_off"),
	})
	go approveNext(wantMergedToOff)
	if out, isErr := tool(`{"action":"set","key":"assistant.done_needs_delivery","value":false}`); isErr || !strings.Contains(out, "assistant.done_needs_delivery is false") {
		t.Fatalf("legacy done_needs_delivery=false from merged failed: %v %s", isErr, out)
	}
	checkGate(deliveryGateOff)
	// Repeating false when already off reports unchanged without asking again.
	if out, isErr := tool(`{"action":"set","key":"assistant.done_needs_delivery","value":false}`); isErr || !strings.Contains(out, "没有变化") {
		t.Fatalf("repeat legacy false = %v %q, want unchanged", isErr, out)
	}
	// Legacy true transitions off -> live.
	go approveNext("")
	if out, isErr := tool(`{"action":"set","key":"assistant.done_needs_delivery","value":true}`); isErr || !strings.Contains(out, "assistant.done_needs_delivery is true") {
		t.Fatalf("legacy done_needs_delivery=true failed: %v %s", isErr, out)
	}
	checkGate(deliveryGateLive)

}

// End-to-end closeout loop: default merged gate refuses early acceptance on an open PR, supervisor parks with
// external_event + pr_event=terminal, sweepPRStatuses wakes on merge, and final acceptance succeeds.
func TestDefaultMergedGateParkAndWakeCloseoutLoop(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	holdDigest(s)
	ctx := context.Background()
	prURL := "https://github.com/o/r/pull/9"
	s.setTaskStage(ctx, todo.ID, "review", prURL)
	forge := &statusForge{status: TodoPRStatus{State: "open"}}
	s.deploy.forge = forge
	s.deploy.hubBuild = func(context.Context) (string, string, error) { return "dev", "", nil }
	s.deploy.listPaths = []string{}

	// 1. Premature acceptance is refused under default delivery_gate=merged.
	if _, err := acceptReview(s, todo.ID, nil); err == nil || !strings.Contains(err.Error(), "not merged") {
		t.Fatalf("open PR was accepted prematurely: %v", err)
	}

	// 2. Supervisor parks waiting on PR terminal event.
	parkArgs, _ := json.Marshal(map[string]any{
		"todo_id":    todo.ID,
		"verdict":    "parked",
		"waiting_on": "external_event",
		"reason":     "Waiting for PR merge: " + prURL,
		"evidence": map[string]any{
			"kind":       "external_event",
			"next_actor": "external",
			"target":     "PR #9",
			"url":        prURL,
			"pr_event":   "terminal",
			"wake":       "PR #9 is merged or closed",
		},
	})
	if _, err := s.runTool(ctx, "server", "conv1", "task_review", parkArgs); err != nil {
		t.Fatalf("park failed: %v", err)
	}
	if got := todoNow(s, todo.ID); got.Supervision == nil || got.Supervision.State != reviewParked {
		t.Fatalf("task not parked: %+v", got.Supervision)
	}

	// 3. PR merges -> sweepPRStatuses wakes supervision to reviewPending.
	forge.status = TodoPRStatus{State: "merged"}
	forge.merged = true
	forge.sha = mergeSHA
	s.sweepPRStatuses(ctx, time.Now().Add(time.Minute))
	if got := todoNow(s, todo.ID); got.Supervision.State != reviewPending {
		t.Fatalf("parked PR did not wake on merge: state=%q", got.Supervision.State)
	}

	// 4. Supervisor runs final acceptance -> now succeeds and closes the todo.
	if _, err := acceptReview(s, todo.ID, nil); err != nil {
		t.Fatalf("acceptance after merge failed: %v", err)
	}
	if got := todoNow(s, todo.ID); got.DoneAt == nil {
		t.Fatal("todo did not close after merge")
	}
}
