//go:build !assistant_shard || assistant_task

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// testModelRoles are the live worker roles pipeline tests start from. They live in /model-roles, the one source
// (docs/assistant/collaboration-roles.md), and carry real launchers rather than bare runtimes.
func testModelRoles() map[string]assistantwire.ModelTier {
	return map[string]assistantwire.ModelTier{
		"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Description: "Read-only investigation."},
		"dev":         {Launcher: "isoline-claude", DisplayName: "Developer", Description: "Implements the change."},
		"fast":        {Launcher: "codex", DisplayName: "Fast Fixer"},
		"review":      {Launcher: "claude", DisplayName: "Reviewer", Description: "Checks the exact commit."},
		"summarizer":  {Launcher: "claude", DisplayName: "Summarizer", PipelineKind: assistantwire.RolePipelineStageKindCustom},
	}
}

// seedModelRoles installs roles as the live catalog of s's models component, the way Settings › Models saves them.
func seedModelRoles(t testing.TB, s *Service, roles map[string]assistantwire.ModelTier) {
	t.Helper()
	st := s.store()
	if st == nil {
		t.Fatal("seed model roles: no store")
	}
	profiles := models.ModelProfiles{Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}}}
	if err := st.PutSetting(t.Context(), models.ModelProfilesKey, profiles); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
		t.Fatal(err)
	}
}

// enablePipelineOffline turns the Labs switch on when the service has no settings store; tests that only exercise
// dispatch save their document with saveTestPipeline instead of normalizing it against a live catalog.
func enablePipelineOffline(t testing.TB, s *Service) {
	t.Helper()
	on := true
	setSettings(t, s, func(v *Settings) { v.CollaborationRoles = &on })
}

// saveTestPipeline normalizes stages against the test roles and saves the document, for a service without a store.
func saveTestPipeline(t testing.TB, s *Service, todo Todo, stages []assistantwire.RolePipelineStage) *assistantwire.RolePipeline {
	t.Helper()
	p, err := rolepipeline.Normalize(todo.ID, todo.Title, assistantwire.RolePipelineStartRequest{Stages: stages}, 2, time.Now(), testCollaborationRoles())
	require(t, err == nil, "%v", err)
	saved, err := s.saveRolePipeline(t.Context(), p, 0, time.Now())
	require(t, err == nil, "%v", err)
	return saved
}

// enablePipeline turns the Labs switch on and installs roles (testModelRoles plus extra) as the live catalog.
func enablePipeline(t testing.TB, s *Service, extra map[string]assistantwire.ModelTier) {
	t.Helper()
	on := true
	setSettings(t, s, func(v *Settings) { v.CollaborationRoles = &on })
	roles := testModelRoles()
	maps.Copy(roles, extra)
	seedModelRoles(t, s, roles)
}
func testCollaborationRoles() []assistantwire.CollaborationRole {
	tiers := testModelRoles()
	out := make([]assistantwire.CollaborationRole, 0, len(tiers))
	for _, id := range rolepipeline.Order(tiers) {
		out = append(out, rolepipeline.FromTier(id, tiers[id]))
	}
	return out
}

// pipelineTestStore keeps the pipeline rows of this test across service restarts, as the database does.
type pipelineTestStore struct {
	*memStore
	mu    sync.Mutex
	rows  map[string][]byte
	revs  map[string]int64
	times map[string]time.Time
}

func newPipelineTestStore() *pipelineTestStore {
	return &pipelineTestStore{memStore: &memStore{}, rows: map[string][]byte{}, revs: map[string]int64{}, times: map[string]time.Time{}}
}
func (s *pipelineTestStore) TodoRolePipeline(_ context.Context, id string) (*db.TodoRolePipelineRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.rows[id]
	if !ok {
		return nil, db.ErrTodoRolePipelineNotFound
	}
	return &db.TodoRolePipelineRow{TodoID: id, Pipeline: raw, Revision: s.revs[id], UpdatedAt: s.times[id]}, nil
}
func (s *pipelineTestStore) TodoRolePipelines(_ context.Context, ids []string) ([]*db.TodoRolePipelineRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*db.TodoRolePipelineRow, 0, len(ids))
	for _, id := range ids {
		if raw, ok := s.rows[id]; ok {
			out = append(out, &db.TodoRolePipelineRow{TodoID: id, Pipeline: raw, Revision: s.revs[id], UpdatedAt: s.times[id]})
		}
	}
	return out, nil
}
func (s *pipelineTestStore) PutTodoRolePipeline(_ context.Context, id string, pipeline json.RawMessage, expected int64, at time.Time) (*db.TodoRolePipelineRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revs[id] != expected {
		return nil, db.ErrTodoRolePipelineConflict
	}
	s.revs[id]++
	s.rows[id] = append([]byte(nil), pipeline...)
	s.times[id] = at
	return &db.TodoRolePipelineRow{TodoID: id, Pipeline: pipeline, Revision: s.revs[id], UpdatedAt: at}, nil
}
func (s *pipelineTestStore) DeleteTodoRolePipeline(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
	delete(s.revs, id)
	return nil
}
func pipelinePost(t *testing.T, s *Service, path, body string, device ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if len(device) != 0 {
		r.Header.Set(assistantwire.RoleHeader, "full")
		r.Header.Set(assistantwire.DeviceIDHeader, device[0])
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func TestRolePipelineRoutesGatedAndDurableAcrossRestart(t *testing.T) {
	f := newFakeHub().withMachine()
	st := newPipelineTestStore()
	s := newServiceOn(t, f, st)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "Fix the retry loop", "the counter never resets", "conv1", "")
	require(t, err == nil, "%v", err)
	body := `{"title":"Bug fix","max_rework_rounds":2,"stages":[` +
		`{"role":"@codeinsight","kind":"investigate","model":"claude-sonnet-5","prompt":"find the failing path"},` +
		`{"role":"@dev","kind":"implement","prompt":"fix it"},` +
		`{"role":"@review","kind":"review","prompt":"check the exact commit"}]}`
	// Off: no route answers; nothing is created.
	w := pipelinePost(t, s, "/api/v1/todos/"+todo.ID+"/pipeline", body)
	require(t, !(w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"collaboration_roles_off"`)), "off: %d %s", w.Code, w.Body.String())
	enablePipeline(t, s, nil)
	w = pipelinePost(t, s, "/api/v1/todos/"+todo.ID+"/pipeline", body)
	require(t, !(w.Code != http.StatusOK), "create: %d %s", w.Code, w.Body.String())
	var created assistantwire.RolePipelineResponse
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	require(t, !(created.Pipeline == nil || created.Pipeline.State != assistantwire.RolePipelineRunning || len(created.Pipeline.Stages) != 3), "created = %+v", created.Pipeline)
	if !created.Pipeline.Stages[0].ReadOnly || !created.Pipeline.Stages[0].Contract.Artifact ||
		!created.Pipeline.Stages[1].Worktree || !created.Pipeline.Stages[1].Contract.Commit ||
		!created.Pipeline.Stages[2].Contract.Verdict {
		t.Fatalf("stage contracts = %+v", created.Pipeline.Stages)
	}
	for i, want := range []string{"claude", "isoline-claude", "claude"} {
		require(t, !(created.Pipeline.Stages[i].Launcher != want), "stage %d launcher = %q, want %q", i+1, created.Pipeline.Stages[i].Launcher, want)
	}
	// A restart reads the same document from the store.
	restarted := newServiceOn(t, f, st)
	p, err := restarted.loadRolePipeline(ctx, todo.ID)
	require(t, !(err != nil || p == nil || p.Title != "Bug fix" || p.MaxReworkRounds != 2 || p.Revision != created.Pipeline.Revision), "after restart: %+v %v", p, err)
	// Hot-swap changes the role in place and records the handoff; the runtime follows the role catalog and the
	// workspace and permission are untouched.
	w = pipelinePost(t, restarted, "/api/v1/todos/"+todo.ID+"/pipeline/hot-swap",
		`{"role":"@fast","reason":"smaller change"}`)
	require(t, !(w.Code != http.StatusOK), "hot-swap: %d %s", w.Code, w.Body.String())
	var swapped assistantwire.RolePipelineResponse
	_ = json.Unmarshal(w.Body.Bytes(), &swapped)
	if swapped.Pipeline == nil || swapped.Pipeline.Stages[0].Role != "@fast" || swapped.Pipeline.Stages[0].Launcher != "codex" ||
		swapped.Pipeline.Stages[0].Model != "" || len(swapped.Pipeline.HotSwaps) != 1 ||
		swapped.Pipeline.HotSwaps[0].HandoffSent || swapped.Pipeline.HotSwaps[0].FromRole != "@codeinsight" {
		t.Fatalf("swapped = %+v", swapped.Pipeline)
	}
	// Receipts advance the same durable document end to end.
	head := strings.Repeat("e", 40)
	for _, step := range []struct{ body, wantState string }{
		{`{"receipt":{"stage_index":0,"kind":"done","artifact_ref":"artifacts/findings.md"}}`, assistantwire.RolePipelineRunning},
		{`{"receipt":{"stage_index":1,"kind":"done","head":"` + head + `"}}`, assistantwire.RolePipelineRunning},
		{`{"receipt":{"stage_index":2,"kind":"done","head":"` + head + `","verdict":"pass"}}`, assistantwire.RolePipelinePendingReview},
	} {
		rec := pipelinePost(t, restarted, "/api/v1/todos/"+todo.ID+"/pipeline/receipt", strings.NewReplacer("STAGE", "").Replace(step.body))
		require(t, !(rec.Code != http.StatusOK), "receipt %s: %d %s", step.body, rec.Code, rec.Body.String())
		var got assistantwire.RolePipelineResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		require(t, !(got.Pipeline == nil || got.Pipeline.State != assistantwire.RolePipelineState(step.wantState)), "receipt %s: state %+v", step.body, got.Pipeline)
	}
}

// A cancelled pipeline can be started again: the new document is written against the revision it replaces,
// including on a storeless manager (the fallback compares that revision itself).
func TestRolePipelineRestartAfterCancel(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	todo, err := s.createTodo(context.Background(), "Fix the retry loop", "the counter never resets", "conv1", "")
	require(t, err == nil, "%v", err)
	enablePipeline(t, s, nil)
	body := `{"max_rework_rounds":2,"stages":[` +
		`{"role":"@codeinsight","kind":"investigate","prompt":"find it"},` +
		`{"role":"@dev","kind":"implement","prompt":"fix it"},` +
		`{"role":"@review","kind":"review","prompt":"review it"}]}`
	path := "/api/v1/todos/" + todo.ID + "/pipeline"
	require(t, pipelinePost(t, s, path, body).Code == http.StatusOK, "create pipeline")
	h := rolePipelineManagerHost{s}.Delivery(todo.ID)
	p, err := rolepipeline.ClaimDelivery(t.Context(), h, mustRolePipeline(t, s, todo.ID), assistantwire.RolePipelineStageSession{MachineID: "box"}, "", time.Now())
	require(t, err == nil, "claim: %v", err)
	require(t, pipelinePost(t, s, path, body).Code == http.StatusConflict, "replaced an unconfirmed handoff")
	require(t, pipelinePost(t, s, path+"/cancel", `{}`).Code == http.StatusOK, "cancel")
	again := pipelinePost(t, s, path, body)
	require(t, again.Code == http.StatusOK, "create after cancel: %d %s", again.Code, again.Body.String())
	err = rolepipeline.FinishDelivery(t.Context(), h, p.Delivery, "late", "claude", nil, time.Now())
	require(t, err == rolepipeline.ErrConflict, "stale delivery: %v", err)
	out := mustRolePipeline(t, s, todo.ID)
	require(t, out.State == assistantwire.RolePipelineRunning && out.Revision > p.Revision && out.Delivery == nil && len(out.StageSessions) == 0, "recreated pipeline = %+v", out)
}
func TestRolePipelineHotSwapRespectsReadonlyCeiling(t *testing.T) {
	now := time.Now()
	s := newServiceOn(t, newFakeHub().withMachine(), newPipelineTestStore())
	enablePipeline(t, s, nil)
	todo, err := s.createTodo(t.Context(), "Fix it", "", "conv1", "")
	require(t, err == nil, "%v", err)
	created, err := s.createRolePipeline(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "find"}, {Role: "@dev", Prompt: "fix"}, {Role: "@review", Prompt: "review"},
	}}, now)
	require(t, err == nil, "%v", err)
	if _, dec, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "a.md"}, created.Revision, now); err != nil || !dec.Accepted {
		t.Fatalf("advance to implement: %+v %v", dec, err)
	}
	if _, err := s.hotSwapRole(t.Context(), todo.ID, assistantwire.RolePipelineHotSwapRequest{Role: "@review"}, now); err == nil {
		t.Fatal("a readonly review role was allowed to take over a writing worktree stage")
	}
}
func TestRolePipelineAcceptsValidModelRoleHandles(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, map[string]assistantwire.ModelTier{
		"qa_1":     {Launcher: "claude", DisplayName: "QA One"},
		"0-verify": {Launcher: "claude", DisplayName: "Verify Zero"},
	})
	todo, err := s.createTodo(t.Context(), "Check it", "", "conv1", "")
	require(t, err == nil, "%v", err)
	created, err := s.createRolePipeline(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@qa_1", Prompt: "check it"},
	}}, time.Now())
	require(t, !(err != nil || string(created.Stages[0].Role) != "@qa_1"), "create with an underscore handle: %+v %v", created, err)
	if _, err := s.hotSwapRole(t.Context(), todo.ID, assistantwire.RolePipelineHotSwapRequest{Role: "@0-verify"}, time.Now()); err != nil {
		t.Fatalf("hot-swap to a leading-digit handle: %v", err)
	}
}
func TestRolePipelineStageZeroKeepsItsRoleOverTheDefault(t *testing.T) {
	st := &pipelinePlanStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}, rp: newPipelineTestStore()}
	s, f := newQuietServiceOn(t, st)
	f.setItems()
	seedVerifiedOwnerTurn(t, s, f, "server", "conv1", "Fix the login crash")
	enablePipeline(t, s, map[string]assistantwire.ModelTier{
		"review": {Launcher: "isoline-claude", DisplayName: "Reviewer"},
	})
	require(t, s.store().PutSetting(t.Context(), trustSetting, []string{trustKey(PlanTask{Machine: "box", Cwd: "/code/app"})}) == nil, "trust workspace")
	args := planArgsWithOverrides(t, map[string]any{
		"role_pipeline": map[string]any{"enabled": true, "stages": []map[string]any{
			{"role": "@review", "prompt": "Investigate read-only."},
			{"role": "@dev", "prompt": "Implement the fix."},
		}},
	})
	res, err := s.toolTaskPlan(t.Context(), "conv1", args)
	require(t, err == nil, "%v", err)
	id := planID(t, res)
	var plan *TaskPlan
	waitFor(t, "the linked Stage 0 worker and its saved dispatch", func() bool {
		plan, err = s.loadPlan(t.Context(), id)
		return err == nil && len(plan.Tasks) > 0 && plan.Tasks[0].Dispatch != nil && len(onlyTodo(s).Agents) == 1
	})
	d := plan.Tasks[0].Dispatch
	require(t, d.Tier == "review" && d.RequestedTier == "review" && d.Launcher == "isoline-claude", "Stage 0 dispatched as %+v, want the @review role", d)
}
func TestTodoRolePipelineSummaryProjectionAndLiveUpdates(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	todo, err := s.createTodo(t.Context(), "Fix it", "", "conv1", "")
	require(t, err == nil, "%v", err)
	pipeline, err := s.createRolePipeline(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "find"}, {Role: "@dev", Prompt: "fix"}, {Role: "@review", Prompt: "review"},
	}}, time.Now())
	require(t, err == nil, "%v", err)
	list, err := s.listedTodos(t.Context(), false)
	require(t, !(err != nil || len(list) != 1 || list[0].RolePipeline == nil || list[0].RolePipeline.Total != 3), "summary on: %+v %v", list, err)
	if raw, _ := json.Marshal(list[0].Todo); !strings.Contains(string(raw), `"role_pipeline"`) {
		t.Fatal("role_pipeline was omitted while on")
	}
	head := strings.Repeat("a", 40)
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "a.md"}, pipeline.Revision, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.hotSwapRole(t.Context(), todo.ID, assistantwire.RolePipelineHotSwapRequest{Role: "@fast"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	list, _ = s.listedTodos(t.Context(), false)
	if rp := list[0].RolePipeline; rp == nil || rp.Current != 1 || rp.LastSwap == nil || rp.LastSwap.ToRole != "@fast" || !rp.Stages[0].Done {
		t.Fatalf("summary after advance and swap: %+v", rp)
	}
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"timer leak"}}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	list, _ = s.listedTodos(t.Context(), false)
	if rp := list[0].RolePipeline; rp == nil || rp.State != "rework" || rp.LastFinding != "timer leak" || !rp.Stages[2].SentBack || rp.ReworkRounds != 1 {
		t.Fatalf("summary rework: %+v", rp)
	}
	off := false
	setSettings(t, s, func(v *Settings) { v.CollaborationRoles = &off })
	list, _ = s.listedTodos(t.Context(), false)
	require(t, !(list[0].RolePipeline != nil), "summary while off: %+v", list[0].RolePipeline)
	if raw, _ := json.Marshal(list[0].Todo); strings.Contains(string(raw), `"role_pipeline"`) {
		t.Fatal("role_pipeline was not omitted while off")
	}
}
func TestRolePipelineSummaryClearsReworkAfterPass(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	todo, err := s.createTodo(t.Context(), "Fix it", "", "conv1", "")
	require(t, err == nil, "%v", err)
	pipeline, err := s.createRolePipeline(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@dev", Prompt: "fix"}, {Role: "@review", Prompt: "review"},
	}}, time.Now())
	require(t, err == nil, "%v", err)
	first, second := strings.Repeat("a", 40), strings.Repeat("b", 40)
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: first}, pipeline.Revision, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: first,
		Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"timer leak"}}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	list, err := s.listedTodos(t.Context(), false)
	require(t, !(err != nil || len(list) != 1 || list[0].RolePipeline == nil), "rework summary: %+v %v", list, err)
	if rp := list[0].RolePipeline; rp.State != assistantwire.RolePipelineStateRework || !rp.Stages[1].SentBack || rp.LastFinding != "timer leak" {
		t.Fatalf("active rework should carry its sent-back stage and finding: %+v", rp)
	}
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: second}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: second,
		Verdict: assistantwire.RoleVerdictPass, Summary: "passed"}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	list, _ = s.listedTodos(t.Context(), false)
	rp := list[0].RolePipeline
	require(t, !(rp == nil || rp.State != assistantwire.RolePipelinePendingReview), "passed summary state: %+v", rp)
	for i, stage := range rp.Stages {
		if !stage.Done || stage.SentBack {
			t.Fatalf("stage %d after pass = %+v; every passed stage is done and none is sent back", i, stage)
		}
	}
	require(t, !(rp.LastFinding != ""), "pending review kept the old rework finding: %+v", rp)
}
func TestTrustedWriteRolePipelinePlanAutoStarts(t *testing.T) {
	st := &pipelinePlanStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}, rp: newPipelineTestStore()}
	s, f := newQuietServiceOn(t, st)
	seedVerifiedOwnerTurn(t, s, f, s.mainMachine(t.Context()), "conv1", "Implement the fix")
	enablePipeline(t, s, nil)
	require(t, s.store().PutSetting(t.Context(), trustSetting, []string{trustKey(PlanTask{Machine: "box", Cwd: "/code/app"})}) == nil, "trust workspace")
	args := planArgsWithOverrides(t, map[string]any{
		"role_pipeline": map[string]any{"enabled": true, "stages": []map[string]any{
			{"role": "@codeinsight", "prompt": "Investigate read-only and hand on the findings."},
			{"role": "@dev", "prompt": "Implement the fix and commit it."},
		}},
	})
	res, err := s.toolTaskPlan(t.Context(), "conv1", args)
	require(t, err == nil, "%v", err)
	require(t, !(strings.Contains(res, "needs the user's Start") || !strings.Contains(res, "without asking")), "a trusted write role pipeline waited for a manual Start: %s", res)
	waitFor(t, "the trusted write pipeline's task to start", func() bool { return len(onlyTodo(s).Agents) == 1 })
	p, err := s.loadRolePipeline(t.Context(), onlyTodo(s).ID)
	require(t, !(err != nil || p == nil || p.State != assistantwire.RolePipelineRunning || len(p.Stages) != 2 || p.Stages[1].Role != "@dev"), "trusted write pipeline = %+v %v", p, err)
	require(t, len(f.pushed()) == 0, "trusted write pipeline pushed a card: %+v", f.pushed())
}
func TestAutoStartedPlanSendsStageZeroOnce(t *testing.T) {
	st := &pipelinePlanStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}, rp: newPipelineTestStore()}
	s, f := newQuietServiceOn(t, st)
	enablePipeline(t, s, nil)
	next := map[string]any{"role": "@dev", "prompt": "Implement the fix and hand it on."}
	plan := map[string]any{"readonly": true, "permission": "plan", "role_pipeline": map[string]any{"enabled": true, "stages": []map[string]any{
		{"role": "@codeinsight", "prompt": "Investigate the failing retry path."}, next,
	}}}
	_, err := s.toolTaskPlan(t.Context(), "conv1", planArgsWithOverrides(t, plan))
	require(t, err != nil && len(startsOf(f)) == 0, "read-only plan with a writer: %v", err)
	next["role"], next["prompt"] = "@review", "Review the investigation."
	_, err = s.toolTaskPlan(t.Context(), "conv1", planArgsWithOverrides(t, plan))
	require(t, err == nil, "submit: %v", err)
	waitFor(t, "the auto-started Stage 0 link", func() bool { return len(onlyTodo(s).Agents) == 1 })
	checkInitialRoleStage(t, s, f, onlyTodo(s))
}

func checkInitialRoleStage(t *testing.T, s *Service, f *fakeHub, todo Todo) {
	t.Helper()
	p := mustRolePipeline(t, s, todo.ID)
	require(t, len(p.StageSessions) == 1 && len(todo.Agents) == 1 && p.StageSessions[0].StageIndex == 0 && string(p.StageSessions[0].SessionID) == todo.Agents[0].SessionID, "stage binding: %+v", p.StageSessions)
	starts := startsOf(f)
	require(t, len(starts) == 1 && f.sent() == 0, "starts: %d, sends: %d", len(starts), f.sent())
	require(t, strings.Contains(starts[0]["prompt"].(string), "Investigate the failing retry path."), "stage missing: %v", starts[0]["prompt"])
}

func TestRolePipelineReconnectPreservesFirstStage(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		s, f := newTaskService(t)
		enablePipelineOffline(t, s)
		reconnectDevice(s, f, false)
		plan := reconnectPlan(t, s)
		task := &plan.Tasks[0]
		p := saveTestPipeline(t, s, todoNow(s, task.TodoID), []assistantwire.RolePipelineStage{{Role: "@review", Prompt: "Investigate the failing retry path."}})
		task.RolePipeline = &assistantwire.RolePipelinePlanSpec{Enabled: true, Stages: p.Stages}
		s.prepareRolePlanStart(t.Context(), task, p.Stages[0], p.Stages[0].Prompt)
		require(t, s.savePlan(t.Context(), plan) == nil, "save role plan")
		s.startPlanTask(plan.ID, plan.Conversation, 0, *task, false)
		require(t, loadedQueue(t, s, plan.ID) != nil, "offline task did not queue")
		require(t, !cancel || pipelinePost(t, s, "/api/v1/todos/"+task.TodoID+"/pipeline/cancel", `{}`).Code == http.StatusOK, "cancel queued stage")
		reconnectDevice(s, f, true)
		s.NodeConnected(t.Context(), "box")
		queueSettle(t, s)
		todo := todoNow(s, task.TodoID)
		require(t, loadedQueue(t, s, plan.ID) == nil, "stale role queue")
		if cancel {
			require(t, len(startsOf(f)) == 0 && todo.failedStart(), "cancelled start: %+v", todo)
		} else {
			checkInitialRoleStage(t, s, f, todo)
		}
	}
}

func TestRoleStageHandoffStartsNewRuntimeAndReleasesPrevious(t *testing.T) {
	f := newFakeHub().withMachine()
	f.startReply = roleStartReply
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, map[string]assistantwire.ModelTier{
		"codexdesign": {Launcher: "codex", Runtime: "codex", DisplayName: "Codex Design", Description: "Designs on codex.",
			Readonly: true, PipelineKind: assistantwire.RolePipelineStageKindDesign},
	})
	todo, err := s.createTodo(t.Context(), "Design it", "", "conv1", "")
	require(t, err == nil, "%v", err)
	if err := s.linkTodoAgent(t.Context(), todo.ID, "server", "s0", todo.Title, "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	_, err = s.createRolePipeline(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "Investigate read-only."}, {Role: "@codexdesign", Prompt: "Shape the design on codex."},
	}}, time.Now())
	require(t, err == nil, "create pipeline: %v", err)
	s.bindTestRoleStage(t.Context(), todo.ID, 0, "server", "s0", "claude", "", "/code/app", true, false, time.Now())
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "findings.md"}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	cur0, _ := s.todoNow(todo.ID)
	s.dispatchRoleStage(t.Context(), cur0, mustRolePipeline(t, s, todo.ID))
	waitFor(t, "the stage handoff start", func() bool {
		cur, ok := s.todoNow(todo.ID)
		agent, linked := rolePipelineAgent(cur)
		return ok && linked && agent.SessionID != "s0" && mustRolePipeline(t, s, todo.ID).Delivery == nil
	})
	cur, _ := s.todoNow(todo.ID)
	next, ok := rolepipeline.StageSessionFor(mustRolePipeline(t, s, todo.ID), 1)
	require(t, ok && next.Agent == "codex" && next.SessionID != "" && next.SessionID != "s0", "stage 1 session = %+v (found %v)", next, ok)
	agent, _ := rolePipelineAgent(cur)
	require(t, agent.SessionID == string(next.SessionID), "active agent: %+v", cur.Agents)
	waitFor(t, "the previous stage agent release", func() bool {
		return !slices.ContainsFunc(todoNow(s, todo.ID).Agents, func(a TodoAgent) bool {
			return a.SessionID == "s0" && a.ReleasedAt == nil
		})
	})
	starts := startsOf(f)
	require(t, len(starts) == 1, "handoff starts = %+v", starts)
	prompt, _ := starts[0]["prompt"].(string)
	require(t, strings.Contains(prompt, "Shape the design on codex."), "missing stage prompt: %q", prompt)
}
func mustRolePipeline(t *testing.T, s *Service, todoID string) *assistantwire.RolePipeline {
	t.Helper()
	p, err := s.loadRolePipeline(t.Context(), todoID)
	require(t, err == nil && p != nil, "pipeline %s = %+v %v", todoID, p, err)
	return p
}
func TestAgentStartRolePipelineStartsFirstStage(t *testing.T) {
	s, f := newQuietService(t)
	enablePipelineOffline(t, s)
	args, _ := json.Marshal(map[string]any{
		"machine": "box", "cwd": "/code/app", "prompt": "Plan the retry fix",
		"role_pipeline": map[string]any{"enabled": true, "stages": []map[string]any{
			{"role": "@review", "prompt": "Investigate the retry path read-only."},
			{"role": "@dev", "prompt": "Implement the fix and hand it on."},
		}},
	})
	_, err := s.runTool(t.Context(), "server", "conv1", "agent_start", args)
	require(t, err == nil, "agent_start: %v", err)
	todo := onlyTodo(s)
	require(t, len(todo.Agents) == 1, "agents: %+v", todo.Agents)
	p := mustRolePipeline(t, s, todo.ID)
	require(t, p.State == assistantwire.RolePipelineRunning && len(p.Stages) == 2 && p.Stages[0].Role == "@review", "agent_start pipeline: %+v", p)
	starts := startsOf(f)
	require(t, len(starts) == 1 && starts[0]["enforce_readonly"] == true, "starts: %+v", starts)
	prompt, _ := starts[0]["prompt"].(string)
	require(t, strings.Contains(prompt, "Investigate the retry path read-only.") && strings.Contains(prompt, "Plan the retry fix"), "direct start lost goal or stage: %q", prompt)
}
func TestRolePipelinePreviewDefersUnavailableCatalog(t *testing.T) {
	store := &memStore{}
	s, _ := newQuietServiceOn(t, &memOver{memStore: store, setting: func(ctx context.Context, key string, out any) (bool, error) {
		if key == models.ModelProfileStateKey {
			return false, fmt.Errorf("catalog offline")
		}
		return store.Setting(ctx, key, out)
	}})
	enablePipelineOffline(t, s)
	task := PlanTask{Title: "Inspect", RolePipeline: &assistantwire.RolePipelinePlanSpec{Enabled: true}}
	p, err := s.previewRolePlan(t.Context(), task)
	require(t, err == nil && p == nil && !s.pureReadOnlyRolePipeline(t.Context(), task), "unavailable catalog: %+v, %v", p, err)
}
func TestReadOnlyRolePipelinePlanAutoStarts(t *testing.T) {
	s, f := newQuietService(t)
	enablePipelineOffline(t, s)
	args := planArgsWithOverrides(t, map[string]any{
		"role_pipeline": map[string]any{"enabled": true, "stages": []map[string]any{
			{"role": "@review", "prompt": "Investigate read-only and hand on the findings."},
			{"role": "@review", "prompt": "Check the work from the findings."},
		}},
	})
	res, err := s.toolTaskPlan(t.Context(), "conv1", args)
	require(t, err == nil, "%v", err)
	require(t, !strings.Contains(res, "needs the user's Start") && strings.Contains(res, "without asking"), "read-only plan waited: %s", res)
	waitFor(t, "the read-only pipeline's task to start", func() bool { return len(onlyTodo(s).Agents) == 1 })
	p, err := s.loadRolePipeline(t.Context(), onlyTodo(s).ID)
	require(t, err == nil && p != nil && p.State == assistantwire.RolePipelineRunning && len(p.Stages) == 2, "auto-started pipeline = %+v %v", p, err)
	require(t, p.Stages[0].Role == "@review" && p.Stages[1].Role == "@review", "auto-started stages = %+v", p.Stages)
	require(t, len(f.pushed()) == 0, "auto-started read-only plan pushed a card")
}
func TestPlanStartCreatesAndProjectsRolePipeline(t *testing.T) {
	on, off := true, false
	request := &assistantwire.RolePipelinePlanSpec{Enabled: true, Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "Investigate retries."},
		{Role: "@review", Prompt: "Check the findings."},
	}}
	for _, tc := range []struct {
		name string
		labs *bool
		spec *assistantwire.RolePipelinePlanSpec
		want bool
	}{
		{"fresh settings", nil, request, false},
		{"disabled since planning", &off, request, false},
		{"no pipeline requested", &on, nil, false},
		{"single agent", &on, &assistantwire.RolePipelinePlanSpec{}, false},
		{"explicit stages", &on, request, true},
		{"default stages with authorized implementation", &on, &assistantwire.RolePipelinePlanSpec{Enabled: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := &pipelinePlanStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}, rp: newPipelineTestStore()}
			s, f := newQuietServiceOn(t, st)
			seedModelRoles(t, s, testModelRoles())
			if tc.labs != nil {
				enablePipelineOffline(t, s)
			}
			plan := &TaskPlan{ID: "plan_opt_in", Conversation: "conv1", State: planOpen, Tasks: []PlanTask{{
				Title: "Trace a retry", Prompt: "Trace the retry path.", Machine: "box", Cwd: "/code/app",
				Readonly: true, Permission: "plan", RolePipeline: tc.spec,
			}}}
			if tc.spec != nil && tc.spec.Enabled && len(tc.spec.Stages) == 0 {
				plan.Tasks[0].Readonly, plan.Tasks[0].Permission = false, "default"
			}
			require(t, s.savePlan(ctx, plan) == nil, "save plan")
			setSettings(t, s, func(v *Settings) { v.CollaborationRoles = tc.labs })
			_, err := s.startPlan(ctx, plan.ID, nil, false)
			require(t, err == nil, "%v", err)
			waitFor(t, "one linked agent", func() bool { return len(onlyTodo(s).Agents) == 1 })
			task := onlyTodo(s)
			// Inspect the store even when the disabled API would hide a pipeline.
			rows, err := st.TodoRolePipelines(ctx, []string{task.ID})
			require(t, err == nil && (len(rows) != 0) == tc.want, "stored pipelines: %v, err: %v", len(rows), err)
			require(t, len(startsOf(f)) == 1, "expected one worker")
			if !tc.want {
				return
			}
			loaded, err := s.loadPlan(ctx, plan.ID)
			require(t, err == nil && len(loaded.Tasks) == 1 && loaded.Tasks[0].TodoID == task.ID, "started plan = %+v %v", loaded, err)
			list, err := s.listedTodos(ctx, false)
			require(t, err == nil && len(list) == 1 && list[0].RolePipeline != nil, "missing pipeline: %v", err)
			rp := list[0].RolePipeline
			require(t, rp.State == assistantwire.RolePipelineRunning && len(rp.Stages) == cmp.Or(len(tc.spec.Stages), 3) && rp.Stages[0].Role == "@codeinsight", "pipeline = %+v", rp)
		})
	}
}

// pipelinePlanStore keeps task plans and collaboration pipelines in memory for the plan-start test.
type pipelinePlanStore struct {
	*profileTaskStore
	rp *pipelineTestStore
}

func (s *pipelinePlanStore) TodoRolePipeline(ctx context.Context, id string) (*db.TodoRolePipelineRow, error) {
	return s.rp.TodoRolePipeline(ctx, id)
}
func (s *pipelinePlanStore) TodoRolePipelines(ctx context.Context, ids []string) ([]*db.TodoRolePipelineRow, error) {
	return s.rp.TodoRolePipelines(ctx, ids)
}
func (s *pipelinePlanStore) PutTodoRolePipeline(ctx context.Context, id string, pipeline json.RawMessage, expected int64, at time.Time) (*db.TodoRolePipelineRow, error) {
	return s.rp.PutTodoRolePipeline(ctx, id, pipeline, expected, at)
}
func (s *pipelinePlanStore) DeleteTodoRolePipeline(ctx context.Context, id string) error {
	return s.rp.DeleteTodoRolePipeline(ctx, id)
}

// roleReportFixture stores a two-stage investigation → review pipeline on a supervised to-do with no live Agent.
func roleReportFixture(t *testing.T, s *Service, id string) {
	t.Helper()
	putTodo(s, Todo{ID: id, Title: "Review the retry path", Supervision: &Supervision{Supervisor: "conv1"}})
	one := 1
	if _, err := s.createRolePipeline(t.Context(), todoNow(s, id), assistantwire.RolePipelineStartRequest{
		MaxReworkRounds: &one,
		Stages: []assistantwire.RolePipelineStage{
			{Role: "@codeinsight", Prompt: "Investigate it."},
			{Role: "@review", Prompt: "Review the exact commit."},
		},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
}
func TestRolePipelineReportSuppressesIntermediateDoneAndWakesOnlyOnFinalPass(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	roleReportFixture(t, s, "todo_report")
	todo := todoNow(s, "todo_report")
	out := s.rolePipelineReport(t.Context(), todo, "", "", upReportDone, "", "findings.md", "", "found the retry loop", nil, nil, time.Now())
	if !out.Handled || out.Refused || out.WaitReview || !out.Intermediate {
		t.Fatalf("intermediate outcome = %+v", out)
	}
	if got := pendingKinds(s, todo.ID); len(got) != 0 {
		t.Fatalf("an intermediate stage woke the supervisor: %v", got)
	}
	if v := todoNow(s, todo.ID).Supervision; v.State != "" || v.Waits != nil {
		t.Fatalf("intermediate stage moved supervision: %+v", v)
	}
	if p := mustRolePipeline(t, s, todo.ID); p.State != assistantwire.RolePipelineRunning || p.Current != 1 {
		t.Fatalf("intermediate stage pipeline = %+v", p)
	}
	head := strings.Repeat("a", 40)
	out = s.rolePipelineReport(t.Context(), todoNow(s, todo.ID), "", "", upReportDone, head, "", assistantwire.RoleVerdictPass, "passed", nil, nil, time.Now())
	if !out.Handled || !out.WaitReview || out.Intermediate {
		t.Fatalf("final outcome = %+v", out)
	}
	v := todoNow(s, todo.ID).Supervision
	if v.State != reviewPending || v.Waits != nil {
		t.Fatalf("final pass supervision = %+v", v)
	}
	if got := pendingKinds(s, todo.ID); !slices.Contains(got, sigReview) {
		t.Fatalf("final pass signals = %v, want %s", got, sigReview)
	}
	if p := mustRolePipeline(t, s, todo.ID); p.State != assistantwire.RolePipelinePendingReview {
		t.Fatalf("final pass pipeline = %+v", p)
	}
}
func TestRolePipelineReportRefusesAContractMissWithoutWakingOrClosing(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	roleReportFixture(t, s, "todo_refuse")
	todo := todoNow(s, "todo_refuse")
	out := s.rolePipelineReport(t.Context(), todo, "", "", upReportDone, "", "", "", "done", nil, nil, time.Now())
	if !out.Handled || !out.Refused || out.WaitReview {
		t.Fatalf("contract miss outcome = %+v", out)
	}
	if got := pendingKinds(s, todo.ID); len(got) != 0 {
		t.Fatalf("a refused receipt woke the supervisor: %v", got)
	}
	if got := todoNow(s, todo.ID); got.DoneAt != nil || got.Supervision.State != "" {
		t.Fatalf("a refused receipt closed or moved the task: done=%v supervision=%+v", got.DoneAt, got.Supervision)
	}
	if p := mustRolePipeline(t, s, todo.ID); p.State != assistantwire.RolePipelineRunning || p.Current != 0 || len(p.Attempts) != 0 {
		t.Fatalf("refused receipt changed the pipeline = %+v", p)
	}
}
func TestRolePipelineTaskReviewReverseSyncSettlesAndReopens(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	pending := func(id string) Todo {
		t.Helper()
		todo, err := s.createTodo(t.Context(), "Fix "+id, "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.createRolePipeline(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
			{Role: "@dev", Prompt: "fix"}, {Role: "@review", Prompt: "review"},
		}}, time.Now()); err != nil {
			t.Fatal(err)
		}
		head := strings.Repeat("b", 40)
		for _, r := range []assistantwire.RolePipelineReceipt{
			{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: head},
			{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictPass},
		} {
			if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, r, 0, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		return todo
	}
	accepted, cancelled := pending("accepted"), pending("cancelled")
	s.syncRolePipelineTaskReview(t.Context(), accepted, reviewAccepted, "", time.Now())
	if p := mustRolePipeline(t, s, accepted.ID); p.State != assistantwire.RolePipelineCompleted {
		t.Fatalf("accepted task_review left pipeline %+v", p)
	}
	s.syncRolePipelineTaskReview(t.Context(), cancelled, reviewCancelled, "", time.Now())
	if p := mustRolePipeline(t, s, cancelled.ID); p.State != assistantwire.RolePipelineCancelled {
		t.Fatalf("cancelled task_review left pipeline %+v", p)
	}
}
func TestRolePipelineTaskReviewReworkReopensTheProducingStage(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	todo, err := s.createTodo(t.Context(), "Fix it", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.createRolePipeline(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "find"}, {Role: "@dev", Prompt: "fix"}, {Role: "@review", Prompt: "review"},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("c", 40)
	for _, r := range []assistantwire.RolePipelineReceipt{
		{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "findings.md"},
		{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head},
		{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictPass},
	} {
		if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, r, 0, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	s.syncRolePipelineTaskReview(t.Context(), todo, reviewRework, "the timer still leaks", time.Now())
	p := mustRolePipeline(t, s, todo.ID)
	if p.State != assistantwire.RolePipelineStateRework || p.Current != 1 || p.ReworkRounds != 1 {
		t.Fatalf("rework sync = %+v", p)
	}
	if len(p.Reworks) != 1 || p.Reworks[0].ToStage != 1 || !slices.Contains(p.Reworks[0].Findings, "the timer still leaks") {
		t.Fatalf("rework round = %+v", p.Reworks)
	}
}
func TestRolePipelineGuardsReviewAndAutoReview(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	roleReportFixture(t, s, "todo_guard")
	todo := todoNow(s, "todo_guard")
	if blocked, why := s.rolePipelineBlocksReview(t.Context(), todo); !blocked || !strings.Contains(why, "@codeinsight") {
		t.Fatalf("an unfinished pipeline did not block review: %v %q", blocked, why)
	}
	if began, why := s.autoReviewBegin(t.Context(), todo, time.Now(), "done", db.TodoSupervisionGuard{}); began || !strings.Contains(why, "pipeline") {
		t.Fatalf("a pipeline with its own verdict stage started auto-review: %v %q", began, why)
	}
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "findings.md"}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("d", 40)
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictPass}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if blocked, why := s.rolePipelineBlocksReview(t.Context(), todo); blocked {
		t.Fatalf("a passed pipeline still blocked review: %q", why)
	}
}
func TestCoreTaskListAndDetailProjectRolePipelineOnlyWhenOn(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		enableCoreTaskReads(t, e.s)
		enablePipelineOffline(t, e.s)
		todo := createLegacyTask(t, e, "Fix the retry path")
		before := e.must(http.MethodGet, "/api/v1/tasks/revision", "").Header().Get("ETag")
		saveTestPipeline(t, e.s, todo, []assistantwire.RolePipelineStage{
			{Role: "@codeinsight", Prompt: "find"}, {Role: "@dev", Prompt: "fix"},
		})
		list := decodeTaskReply[assistantwire.TaskList](t, e.must(http.MethodGet, "/api/v1/tasks", ""))
		if len(list.Tasks) != 1 || list.Tasks[0].RolePipeline == nil || list.Tasks[0].RolePipeline.Total != 2 {
			t.Fatalf("Core list summary = %+v", list.Tasks)
		}
		var detail struct {
			Task struct {
				RolePipeline *assistantwire.RolePipelineSummary `json:"role_pipeline"`
			} `json:"task"`
		}
		if err := json.Unmarshal(e.must(http.MethodGet, "/api/v1/tasks/"+todo.ID, "").Body.Bytes(), &detail); err != nil || detail.Task.RolePipeline == nil {
			t.Fatalf("Core detail summary = %+v (%v)", detail.Task.RolePipeline, err)
		}
		after := e.must(http.MethodGet, "/api/v1/tasks/revision", "").Header().Get("ETag")
		if before == "" || after == "" || before == after {
			t.Fatalf("tasks revision did not change with the pipeline: before %q after %q", before, after)
		}
		off := false
		setSettings(t, e.s, func(v *Settings) { v.CollaborationRoles = &off })
		w := e.must(http.MethodGet, "/api/v1/tasks", "")
		list = decodeTaskReply[assistantwire.TaskList](t, w)
		if len(list.Tasks) != 1 || list.Tasks[0].RolePipeline != nil {
			t.Fatalf("Core list summary while off = %+v", list.Tasks)
		}
		if strings.Contains(w.Body.String(), "role_pipeline") {
			t.Fatalf("Core list leaked role_pipeline while off: %s", w.Body)
		}
		var offDetail struct {
			Task map[string]json.RawMessage `json:"task"`
		}
		_ = json.Unmarshal(e.must(http.MethodGet, "/api/v1/tasks/"+todo.ID, "").Body.Bytes(), &offDetail)
		if _, has := offDetail.Task["role_pipeline"]; has {
			t.Fatalf("Core detail leaked role_pipeline while off: %s", offDetail.Task["role_pipeline"])
		}
	})
}
func TestRolePipelineToolReportDoesNotCloseOnAnIntermediateStage(t *testing.T) {
	s, f, todo := newSupervisedServiceOn(t, nil)
	enablePipelineOffline(t, s)
	f.agents = 1
	agentTurn(s, f, proto.StatusWorking, "", 0)
	saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "find"}, {Role: "@review", Prompt: "review"},
	})
	s.bindTestRoleStage(t.Context(), todo.ID, 0, "box", "s1", "claude", "", "/code/app", true, false, time.Now())
	fresh, _ := s.todoNow(todo.ID)
	s.dispatchRoleStage(t.Context(), fresh, mustRolePipeline(t, s, todo.ID))
	out, err := s.reportToSupervisor(t.Context(), "box", "s1", json.RawMessage(
		`{"kind":"done","text":"found the retry loop","artifact_ref":"findings.md"}`), time.Now())
	if err != nil || !strings.Contains(out, "Continue with the next stage") {
		t.Fatalf("intermediate report = %q %v", out, err)
	}
	cur := todoNow(s, todo.ID)
	if cur.DoneAt != nil || cur.Supervision.State != "" {
		t.Fatalf("an intermediate stage closed the task: done=%v supervision=%+v", cur.DoneAt, cur.Supervision)
	}
	if got := pendingKinds(s, todo.ID); slices.Contains(got, sigReview) {
		t.Fatalf("an intermediate stage raised %s: %v", sigReview, got)
	}
	head := strings.Repeat("e", 40)
	waitFor(t, "independent reviewer", func() bool {
		active, ok := rolePipelineAgent(todoNow(s, todo.ID))
		return ok && active.SessionID != "s1" && mustRolePipeline(t, s, todo.ID).Delivery == nil
	})
	reviewer, _ := rolePipelineAgent(todoNow(s, todo.ID))
	out, err = s.reportToSupervisor(t.Context(), "box", reviewer.SessionID, json.RawMessage(
		`{"kind":"done","text":"passed","head":"`+head+`","verdict":"pass"}`), time.Now())
	if err != nil || !strings.Contains(out, "pending review") {
		t.Fatalf("final report = %q %v", out, err)
	}
	if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending {
		t.Fatalf("final stage supervision = %+v", v)
	}
	if got := pendingKinds(s, todo.ID); !slices.Contains(got, sigReview) {
		t.Fatalf("final stage signals = %v, want %s", got, sigReview)
	}
}
func TestSuperviseJudgedKeepsAMidPipelineTaskOutOfReview(t *testing.T) {
	s, f, todo := newSupervisedServiceOn(t, nil)
	enablePipelineOffline(t, s)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "find"}, {Role: "@dev", Prompt: "fix"}, {Role: "@review", Prompt: "review"},
	})
	s.superviseJudged(t.Context(), todoNow(s, todo.ID), time.Now().UTC(), taskDoneCheck{Verdict: verdictDone, Reason: "finished"}, nil)
	cur := todoNow(s, todo.ID)
	if cur.DoneAt != nil || cur.Supervision.State == reviewPending {
		t.Fatalf("a stopped mid-pipeline Agent moved the task to review: done=%v state=%q", cur.DoneAt, cur.Supervision.State)
	}
	if got := pendingKinds(s, todo.ID); slices.Contains(got, sigReview) {
		t.Fatalf("a stopped mid-pipeline Agent raised %s: %v", sigReview, got)
	}
}
func TestRoleHotSwapStartsANewAgentWhenTheRuntimeChanges(t *testing.T) {
	f := newFakeHub().withMachine()
	f.startReply = roleStartReply
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, map[string]assistantwire.ModelTier{
		"codexdesign": {Launcher: "codex", Runtime: "codex", DisplayName: "Codex Design", Description: "Designs on codex.",
			Readonly: true, PipelineKind: assistantwire.RolePipelineStageKindDesign},
	})
	todo, err := s.createTodo(t.Context(), "Investigate it", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(t.Context(), todo.ID, "server", "s0", todo.Title, "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.createRolePipeline(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "Investigate read-only."},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.bindTestRoleStage(t.Context(), todo.ID, 0, "server", "s0", "claude", "", "/code/app", true, false, time.Now())
	if _, err := s.hotSwapRole(t.Context(), todo.ID, assistantwire.RolePipelineHotSwapRequest{Role: "@codexdesign"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the hot-swapped stage's new Agent", func() bool {
		cur, ok := s.todoNow(todo.ID)
		agent, linked := rolePipelineAgent(cur)
		return ok && linked && agent.SessionID != "s0" && agent.Agent == "codex" && mustRolePipeline(t, s, todo.ID).Delivery == nil
	})
	cur, _ := s.todoNow(todo.ID)
	agent, _ := rolePipelineAgent(cur)
	ss, ok := rolepipeline.StageSessionFor(mustRolePipeline(t, s, todo.ID), 0)
	if !ok || string(ss.SessionID) != agent.SessionID || ss.Agent != "codex" || !ss.ReadOnly {
		t.Fatalf("hot-swapped stage session = %+v (active %+v)", ss, agent)
	}
	waitFor(t, "the previous runtime release", func() bool {
		return !slices.ContainsFunc(todoNow(s, todo.ID).Agents, func(a TodoAgent) bool {
			return a.SessionID == "s0" && a.ReleasedAt == nil
		})
	})
	if starts := startsOf(f); len(starts) != 1 {
		t.Fatalf("hot-swap starts = %+v", starts)
	}
	if p := mustRolePipeline(t, s, todo.ID); len(p.HotSwaps) != 1 || !p.HotSwaps[0].HandoffSent {
		t.Fatalf("hot swap record = %+v", p.HotSwaps)
	}
}
func TestRoleStageAdvanceKeepsTheSameSessionWhenItFits(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, map[string]assistantwire.ModelTier{
		"architect": {Launcher: "claude", DisplayName: "Architect", Description: "Shapes the design.",
			Readonly: true, PipelineKind: assistantwire.RolePipelineStageKindDesign},
	})
	todo, err := s.createTodo(t.Context(), "Design it", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(t.Context(), todo.ID, "server", "s0", todo.Title, "/code/app", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.createRolePipeline(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "Investigate."}, {Role: "@architect", Prompt: "Shape the design."},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.bindTestRoleStage(t.Context(), todo.ID, 0, "server", "s0", "claude", "", "/code/app", true, false, time.Now())
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "findings.md"}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	cur, _ := s.todoNow(todo.ID)
	s.dispatchRoleStage(t.Context(), cur, mustRolePipeline(t, s, todo.ID))
	if starts := startsOf(f); len(starts) != 0 {
		t.Fatalf("a compatible stage advance started another Agent: %+v", starts)
	}
	if got := sentToAgent(f); len(got) != 1 || !strings.Contains(got[0], "Shape the design.") {
		t.Fatalf("compatible stage advance sends = %q, want one compact handoff", got)
	}
	if agent, _ := rolePipelineAgent(todoNow(s, todo.ID)); agent.SessionID != "s0" || agent.ReleasedAt != nil {
		t.Fatalf("compatible stage advance changed the session: %+v", agent)
	}
}
func TestRolePipelineBlockedReceiptNeedsTheUserWithoutAFalseReview(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	roleReportFixture(t, s, "todo_blocked")
	out := s.rolePipelineReport(t.Context(), todoNow(s, "todo_blocked"), "", "", upReportBlocked, "", "", "", "the checkout is gone", nil, nil, time.Now())
	if !out.Handled || !out.NeedsUser || out.WaitReview || out.Intermediate {
		t.Fatalf("blocked outcome = %+v", out)
	}
	if p := mustRolePipeline(t, s, "todo_blocked"); p.State != assistantwire.RolePipelineNeedsUser {
		t.Fatalf("blocked pipeline = %+v", p)
	}
	if got := pendingKinds(s, "todo_blocked"); slices.Contains(got, sigReview) {
		t.Fatalf("a blocked stage raised %s: %v", sigReview, got)
	}
}

// roleTestTodo makes an open to-do with one active Agent link, without starting anything.
func roleTestTodo(t *testing.T, s *Service, title, machine, session, agent, cwd string) Todo {
	t.Helper()
	todo, err := s.createTodo(t.Context(), title, "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	todo.Agents = []TodoAgent{{MachineID: machine, SessionID: session, LinkedAt: time.Now().UTC(), Title: title, Cwd: cwd, Agent: agent}}
	putTodo(s, todo)
	return todoNow(s, todo.ID)
}

// roleTestSettings turns the pipeline on and installs these roles as live /model-roles roles, preserving the
// handle, display name, capability, read-only constraint, runtime/launcher and worktree the old test wrote.
// bindTestRoleStage keeps the old positional test call: it builds the stage-session record the service now takes.
func (s *Service) bindTestRoleStage(ctx context.Context, todoID string, stageIndex int, machineID, sessionID, agent, model, cwd string, readonly, worktree bool, now time.Time) {
	s.bindRoleStageSession(ctx, todoID, assistantwire.RolePipelineStageSession{StageIndex: stageIndex,
		MachineID: assistantwire.RolePipelineMachineID(machineID), SessionID: assistantwire.RolePipelineSessionID(sessionID),
		Agent: agent, Model: model, Cwd: cwd, ReadOnly: readonly, Worktree: worktree}, now)
}
func roleTestSettings(t *testing.T, s *Service, roles ...assistantwire.CollaborationRoleConfig) {
	t.Helper()
	extra := map[string]assistantwire.ModelTier{}
	for _, r := range roles {
		tier := assistantwire.ModelTier{Launcher: cmp.Or(r.Runtime, "claude"), Runtime: r.Runtime, DisplayName: r.Name, Description: r.Purpose}
		if r.ReadOnly != nil {
			tier.Readonly = bool(*r.ReadOnly)
		}
		if r.Worktree != nil {
			tier.PipelineWorktree = r.Worktree
		}
		kind := cmp.Or(r.Capability, string(r.Kind))
		if kind != "" {
			tier.PipelineKind = assistantwire.RolePipelineStageKind(kind)
		}
		tier.PipelineContract = r.DefaultContract
		extra[strings.TrimPrefix(string(r.Role), "@")] = tier
	}
	enablePipeline(t, s, extra)
}
func TestRolePipelineCrossRuntimeReworkReusesTheExistingWorktree(t *testing.T) {
	f := newFakeHub().withMachine()
	f.startReply = roleStartReply
	s := newServiceOn(t, f, newPipelineTestStore())
	readonly := true
	roleTestSettings(t, s, assistantwire.CollaborationRoleConfig{
		Role: "@codexreview", Name: "Codex Review", Purpose: "Reviews on codex.", Capability: assistantwire.RoleStageReview,
		ReadOnly: assistantwire.OptionalBoolPtr(readonly), Runtime: "codex",
	})
	todo := roleTestTodo(t, s, "Review the retry fix", "server", "s2", "codex", "/wt/app")
	if _, err := s.createRolePipelineDocument(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "find"}, {Role: "@dev", Prompt: "fix"}, {Role: "@codexreview", Prompt: "review"},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.bindTestRoleStage(t.Context(), todo.ID, 0, "server", "s0", "claude", "", "/code/app", true, false, time.Now())
	s.bindTestRoleStage(t.Context(), todo.ID, 1, "server", "s1", "claude", "", "/wt/app", false, true, time.Now())
	s.bindTestRoleStage(t.Context(), todo.ID, 2, "server", "s2", "codex", "", "/wt/app", true, true, time.Now())
	head := strings.Repeat("f", 40)
	for _, r := range []assistantwire.RolePipelineReceipt{
		{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "findings.md"},
		{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head},
		{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"the timer leaks"}},
	} {
		if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, r, 0, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	sentBefore := len(sentToAgent(f))
	cur, _ := s.todoNow(todo.ID)
	s.dispatchRoleStage(t.Context(), cur, mustRolePipeline(t, s, todo.ID))
	waitFor(t, "the rework's fresh writable Stage 1 Agent", func() bool {
		active, linked := rolePipelineAgent(todoNow(s, todo.ID))
		return linked && active.SessionID != "s2" && active.Agent == "claude" && !slices.ContainsFunc(todoNow(s, todo.ID).Agents, func(a TodoAgent) bool { return a.SessionID == "s2" && a.ReleasedAt == nil })
	})
	if len(f.worktrees) != 0 {
		t.Fatalf("rework created a nested worktree: %+v", f.worktrees)
	}
	starts := startsOf(f)
	if len(starts) != 1 || starts[0]["cwd"] != "/wt/app" || starts[0]["launcher"] != "isoline-claude" || starts[0]["permission_mode"] != "default" {
		t.Fatalf("rework start = %+v", starts)
	}
	if got := sentToAgent(f); len(got) != sentBefore {
		t.Fatalf("rework messaged the old review Agent instead of starting: %v", got)
	}
	next, ok := rolepipeline.StageSessionFor(mustRolePipeline(t, s, todo.ID), 1)
	active, _ := rolePipelineAgent(todoNow(s, todo.ID))
	if !ok || string(next.SessionID) != active.SessionID || !next.Worktree || next.Cwd != "/wt/app" {
		t.Fatalf("rework Stage 1 session = %+v (active %+v)", next, active)
	}
	for _, a := range todoNow(s, todo.ID).Agents {
		if a.SessionID == "s2" && a.ReleasedAt == nil {
			t.Fatalf("the old review Agent was not released: %+v", todoNow(s, todo.ID).Agents)
		}
	}
}
func TestRolePipelineCrossRuntimeReworkToStageZeroStartsTheAgent(t *testing.T) {
	f := newFakeHub().withMachine()
	f.startReply = roleStartReply
	s := newServiceOn(t, f, newPipelineTestStore())
	readonly := true
	roleTestSettings(t, s, assistantwire.CollaborationRoleConfig{
		Role: "@codexreview", Name: "Codex Review", Purpose: "Reviews on codex.", Capability: assistantwire.RoleStageReview,
		ReadOnly: assistantwire.OptionalBoolPtr(readonly), Runtime: "codex",
	})
	todo := roleTestTodo(t, s, "Implement the retry fix", "server", "s9", "codex", "/wt/app")
	if _, err := s.createRolePipelineDocument(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@dev", Prompt: "fix"}, {Role: "@codexreview", Prompt: "review"},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.bindTestRoleStage(t.Context(), todo.ID, 0, "server", "s0", "claude", "", "/wt/app", false, true, time.Now())
	s.bindTestRoleStage(t.Context(), todo.ID, 1, "server", "s9", "codex", "", "/wt/app", true, true, time.Now())
	head := strings.Repeat("a", 40)
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: head}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head,
		Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"wrong counter reset"}}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	p := mustRolePipeline(t, s, todo.ID)
	if p.State != assistantwire.RolePipelineStateRework || p.Current != 0 {
		t.Fatalf("rework to Stage 0 = %+v", p)
	}
	sentBefore := len(sentToAgent(f))
	cur, _ := s.todoNow(todo.ID)
	s.dispatchRoleStage(t.Context(), cur, p)
	waitFor(t, "the rework's fresh Stage 0 Agent", func() bool {
		active, linked := rolePipelineAgent(todoNow(s, todo.ID))
		return linked && active.SessionID != "s9" && active.Agent == "claude" && mustRolePipeline(t, s, todo.ID).Delivery == nil
	})
	if got := sentToAgent(f); len(got) != sentBefore {
		t.Fatalf("Stage 1→0 messaged @codexreview instead of starting Stage 0: %v", got)
	}
	starts := startsOf(f)
	if len(starts) != 1 || starts[0]["launcher"] != "isoline-claude" || starts[0]["cwd"] != "/wt/app" {
		t.Fatalf("Stage 0 start = %+v", starts)
	}
	next, ok := rolepipeline.StageSessionFor(mustRolePipeline(t, s, todo.ID), 0)
	active, _ := rolePipelineAgent(todoNow(s, todo.ID))
	if !ok || string(next.SessionID) != active.SessionID || next.Agent != "claude" {
		t.Fatalf("Stage 0 session = %+v (active %+v)", next, active)
	}
}
func TestRoleHotSwapWithoutStageSessionsStartsTheNewRuntime(t *testing.T) {
	f := newFakeHub().withMachine()
	f.startReply = roleStartReply
	s := newServiceOn(t, f, newPipelineTestStore())
	worktree, readonly := true, false
	roleTestSettings(t, s, assistantwire.CollaborationRoleConfig{
		Role: "@codeximpl", Name: "Codex Implementer", Purpose: "Implements on codex.", Capability: assistantwire.RoleStageImplement,
		Runtime: "codex", Worktree: assistantwire.OptionalBoolPtr(worktree), ReadOnly: assistantwire.OptionalBoolPtr(readonly),
	})
	todo := roleTestTodo(t, s, "Implement on codex", "server", "s0", "claude", "/code/app")
	if _, err := s.createRolePipelineDocument(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@dev", Prompt: "fix"},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.hotSwapRole(t.Context(), todo.ID, assistantwire.RolePipelineHotSwapRequest{Role: "@codeximpl"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the hot-swapped runtime", func() bool {
		active, linked := rolePipelineAgent(todoNow(s, todo.ID))
		return linked && active.SessionID != "s0" && active.Agent == "codex" && mustRolePipeline(t, s, todo.ID).Delivery == nil
	})
	starts := startsOf(f)
	if len(starts) != 1 || starts[0]["launcher"] != "codex" {
		t.Fatalf("hot-swap start = %+v", starts)
	}
	if len(f.worktrees) < 2 {
		t.Fatalf("hot-swap did not create the stage worktree: %+v", f.worktrees)
	}
	next, ok := rolepipeline.StageSessionFor(mustRolePipeline(t, s, todo.ID), 0)
	if !ok || next.Agent != "codex" || next.SessionID == "s0" || !next.Worktree {
		t.Fatalf("hot-swapped stage session = %+v", next)
	}
}
func TestRolePipelineReportToolAdvancesASummaryOnlyStage(t *testing.T) {
	s, f, todo := newSupervisedServiceOn(t, nil)
	enablePipelineOffline(t, s)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{
		{Role: "@summarizer", Prompt: "summarize the result"},
	})
	s.bindTestRoleStage(t.Context(), todo.ID, 0, "box", "s1", "claude", "", "/code/app", false, false, time.Now())
	out, err := s.reportToSupervisor(t.Context(), "box", "s1", json.RawMessage(`{"kind":"done","text":"all checks passed"}`), time.Now())
	if err != nil || !strings.Contains(out, "pending review") {
		t.Fatalf("summary-only report = %q %v", out, err)
	}
	if p := mustRolePipeline(t, s, todo.ID); p.State != assistantwire.RolePipelinePendingReview || len(p.Attempts) != 1 {
		t.Fatalf("summary-only stage did not advance through the contract: %+v", p)
	}
	cur := todoNow(s, todo.ID)
	if cur.DoneAt != nil || cur.Supervision.State != reviewPending {
		t.Fatalf("summary-only final pass supervision = %+v", cur.Supervision)
	}
	if got := pendingKinds(s, todo.ID); !slices.Contains(got, sigReview) {
		t.Fatalf("summary-only final pass signals = %v", got)
	}
}
func TestRolePipelineReportToolRefusesMissingContractFields(t *testing.T) {
	s, f, todo := newSupervisedServiceOn(t, nil)
	enablePipelineOffline(t, s)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "find and hand on the artifact"},
	})
	s.bindTestRoleStage(t.Context(), todo.ID, 0, "box", "s1", "claude", "", "/code/app", false, false, time.Now())
	out, err := s.reportToSupervisor(t.Context(), "box", "s1", json.RawMessage(`{"kind":"done","text":"finished without the artifact"}`), time.Now())
	if err != nil || !strings.Contains(out, "receipt not accepted") {
		t.Fatalf("missing contract fields = %q %v", out, err)
	}
	if p := mustRolePipeline(t, s, todo.ID); p.State != assistantwire.RolePipelineRunning || p.Current != 0 || len(p.Attempts) != 0 {
		t.Fatalf("missing-field report changed the pipeline: %+v", p)
	}
	cur := todoNow(s, todo.ID)
	if cur.DoneAt != nil || cur.Supervision.State != "" {
		t.Fatalf("missing-field report closed or moved the task: done=%v supervision=%+v", cur.DoneAt, cur.Supervision)
	}
	if got := pendingKinds(s, todo.ID); slices.Contains(got, sigReview) {
		t.Fatalf("missing-field report woke the supervisor: %v", got)
	}
}
func TestRolePipelineReportToolDoesNotInterceptWhileOff(t *testing.T) {
	s, f, todo := newSupervisedServiceOn(t, nil)
	enablePipelineOffline(t, s)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "find it"},
	})
	s.bindTestRoleStage(t.Context(), todo.ID, 0, "box", "s1", "claude", "", "/code/app", false, false, time.Now())
	off := false
	setSettings(t, s, func(v *Settings) { v.CollaborationRoles = &off })
	if out := s.rolePipelineReport(t.Context(), todoNow(s, todo.ID), "", "", upReportDone, "", "", "", "done", nil, nil, time.Now()); out.Handled {
		t.Fatalf("rolePipelineReport intercepted while off: %+v", out)
	}
	out, err := s.reportToSupervisor(t.Context(), "box", "s1", json.RawMessage(`{"kind":"done","text":"plain report"}`), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Collaboration pipeline") || strings.Contains(out, "receipt not accepted") {
		t.Fatalf("report_to_supervisor intercepted while off: %q", out)
	}
	enablePipelineOffline(t, s)
	if p := mustRolePipeline(t, s, todo.ID); p.State != assistantwire.RolePipelineRunning || p.Current != 0 || len(p.Attempts) != 0 {
		t.Fatalf("off report changed the pipeline: %+v", p)
	}
}
func TestOwnerUserCheckPassCompletesThePipelineAndCompletedCannotBeCancelled(t *testing.T) {
	s, _, todo := acceptedForUserCheck(t)
	enablePipelineOffline(t, s)
	saveTestPipeline(t, s, todo, []assistantwire.RolePipelineStage{
		{Role: "@summarizer", Prompt: "summarize it"},
	})
	s.bindTestRoleStage(t.Context(), todo.ID, 0, "box", "s1", "claude", "", "/code/app", false, false, time.Now())
	if _, _, err := s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone,
		Summary: "ready for the owner"}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if p := mustRolePipeline(t, s, todo.ID); p.State != assistantwire.RolePipelinePendingReview {
		t.Fatalf("pipeline before owner Pass = %+v", p)
	}
	a := askOf(s, todo.ID)
	if a == nil {
		t.Fatal("the owner has no verification ask")
	}
	if result, err := s.acceptTry(t.Context(), todo.ID, a.MessageID); err != nil || !result.taken {
		t.Fatalf("owner user_check Pass: %+v %v", result, err)
	}
	if p := mustRolePipeline(t, s, todo.ID); p.State != assistantwire.RolePipelineCompleted {
		t.Fatalf("owner user_check Pass left pipeline %+v", p)
	}
	if w := pipelinePost(t, s, "/api/v1/todos/"+todo.ID+"/pipeline/cancel", `{}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"pipeline_not_running"`) {
		t.Fatalf("cancel completed pipeline: %d %s", w.Code, w.Body.String())
	}
	if p := mustRolePipeline(t, s, todo.ID); p.State != assistantwire.RolePipelineCompleted {
		t.Fatalf("failed cancel changed the completed pipeline: %+v", p)
	}
}
func require(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
func parallelDoc(t *testing.T, s *Service, title string) (Todo, string) {
	todo, now, head := roleTestTodo(t, s, title, "server", "writer", "claude", "/code/app"), time.Now(), strings.Repeat("a", 40)
	_, err := s.createRolePipelineDocument(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{{Role: "@dev", Prompt: "fix"}, {Role: "@review", Kind: assistantwire.RoleStageReview, ParallelRoles: []assistantwire.CollaborationRoleSlug{"@review", "@codeinsight"}, Prompt: "verify"}}}, now)
	require(t, err == nil, "create pipeline: %v", err)
	_, _, err = s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: head}, 0, now)
	require(t, err == nil, "stage 0 receipt: %v", err)
	return todo, head
}
func seatsRunning(t *testing.T, s *Service, todoID string) bool {
	seats := mustRolePipeline(t, s, todoID).Stages[1].VerifySeats
	return len(seats) > 0 && !slices.ContainsFunc(seats, func(seat assistantwire.RolePipelineVerifySeat) bool {
		return seat.SessionID == "" || seat.State != assistantwire.RolePipelineSeatStateRunning
	})
}
func TestRolePipelineRestartRearmsSeatTimeouts(t *testing.T) {
	f, st := newFakeHub().withMachine(), newPipelineTestStore()
	s := newServiceOn(t, f, st)
	enablePipeline(t, s, nil)
	todo, _ := parallelDoc(t, s, "Fix it")
	now, p := time.Now(), mustRolePipeline(t, s, todo.ID)
	require(t, rolepipeline.SeatStarted(p, 1, "@review", "server", "old1", now.Add(-rolepipeline.SeatTimeout-time.Second)) && rolepipeline.SeatStarted(p, 1, "@codeinsight", "server", "old2", now.Add(-rolepipeline.SeatTimeout+2*time.Second)), "failed to seed running seats")
	_, err := s.saveRolePipeline(t.Context(), p, p.Revision, now)
	require(t, err == nil, "save pipeline: %v", err)
	again := newServiceOn(t, f, st)
	require(t, again.ensureTodosLoaded(t.Context()) == nil, "load todos")
	got := mustRolePipeline(t, again, todo.ID)
	require(t, got.State == assistantwire.RolePipelineRunning && got.Stages[1].VerifySeats[0].State == assistantwire.RolePipelineSeatStateFailed && got.Stages[1].VerifySeats[1].State == assistantwire.RolePipelineSeatStateRunning, "after restart load seats = %+v", got.Stages[1].VerifySeats)
	waitFor(t, "the restored seat timer to expire", func() bool { return mustRolePipeline(t, again, todo.ID).State == assistantwire.RolePipelineNeedsUser })
}
func TestParallelVerifyStartsReadOnlySeatsLinksImmediately(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	todo, head := parallelDoc(t, s, "Verify the fix")
	blocked, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	f.beforeNodeCall(DeviceSessionStart, func(ctx context.Context, call DeviceCall) error {
		if strings.Contains(string(call.Params), "@codeinsight") {
			once.Do(func() { close(blocked) })
			select {
			case <-gate:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	s.dispatchRoleStage(t.Context(), todoNow(s, todo.ID), mustRolePipeline(t, s, todo.ID))
	recvWithin(t, blocked, 5*time.Second, "the @codeinsight seat start did not block")
	var first assistantwire.RolePipelineVerifySeat
	waitFor(t, "first seat linked before sibling returns", func() bool {
		for _, seat := range mustRolePipeline(t, s, todo.ID).Stages[1].VerifySeats {
			if seat.SessionID == "" {
				continue
			}
			s.todos.mu.RLock()
			mapped := s.todos.activeBySession[[2]string{"server", string(seat.SessionID)}] == todo.ID
			s.todos.mu.RUnlock()
			if mapped {
				first = seat
			}
			return mapped
		}
		return false
	})
	out := s.rolePipelineReport(t.Context(), todoNow(s, todo.ID), "server", string(first.SessionID), upReportDone, head, "", assistantwire.RoleVerdictPass, "checked", nil, nil, time.Now())
	require(t, out.Handled && !out.Refused && out.Intermediate, "early seat report = %+v", out)
	w := pipelinePost(t, s, "/api/v1/todos/"+todo.ID+"/pipeline/cancel", "{}")
	require(t, w.Code == http.StatusOK, "cancel: %d %s", w.Code, w.Body)
	release()
	waitFor(t, "in-flight seat starts released", func() bool {
		s.todos.mu.RLock()
		active := len(s.todos.activeBySession)
		s.todos.mu.RUnlock()
		return active == 0 && len(startsOf(f)) == 2
	})
	require(t, !slices.ContainsFunc(startsOf(f), func(st map[string]any) bool {
		return st["readonly"] != true || st["enforce_readonly"] != true || st["permission_mode"] != "plan"
	}), "seat start params = %+v", startsOf(f))
	p := mustRolePipeline(t, s, todo.ID)
	require(t, p.State == assistantwire.RolePipelineCancelled && len(p.Attempts) == 2 && p.Stages[1].VerifySeats[1].SessionID == "" && p.Stages[1].VerifySeats[1].State == assistantwire.RolePipelineSeatStatePending, "cancelled pipeline changed: %s %d %+v", p.State, len(p.Attempts), p.Stages[1].VerifySeats)
	require(t, func() bool { _, ok := rolePipelineAgent(todoNow(s, todo.ID)); return !ok }(), "an Agent stayed active after cancel")
}
func TestParallelVerifyReworkHandsOffFromRecordedSingleAgent(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, newPipelineTestStore())
	enablePipeline(t, s, nil)
	todo, now := roleTestTodo(t, s, "Upgrade to pipeline", "server", "writer", "claude", "/code/app"), time.Now()
	todo.Agents = append([]TodoAgent{{MachineID: "server", SessionID: "older", Agent: "claude", Cwd: "/obsolete", LinkedAt: now.Add(-time.Hour)}}, todo.Agents...)
	putTodo(s, todo)
	_, err := s.createRolePipeline(t.Context(), todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{{Role: "@dev", Kind: assistantwire.RoleStageCustom, Prompt: "fix it", Contract: assistantwire.RolePipelineStageContract{Commit: true}}, {Role: "@review", Kind: assistantwire.RoleStageReview, ParallelRoles: []assistantwire.CollaborationRoleSlug{"@review", "@codeinsight"}, Prompt: "verify"}}}, now)
	require(t, err == nil, "create pipeline: %v", err)
	ss, ok := rolepipeline.StageSessionFor(mustRolePipeline(t, s, todo.ID), 0)
	require(t, ok && string(ss.SessionID) == "writer", "single Agent was not recorded for stage 0: %+v found=%v", ss, ok)
	head := strings.Repeat("a", 40)
	_, _, err = s.applyRolePipelineReceipt(t.Context(), todo.ID, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: head}, 0, now)
	require(t, err == nil, "stage 0 receipt: %v", err)
	s.dispatchRoleStage(t.Context(), todoNow(s, todo.ID), mustRolePipeline(t, s, todo.ID))
	waitFor(t, "both seats running and previous writers released", func() bool {
		_, active := rolePipelineAgent(todoNow(s, todo.ID))
		return !active && seatsRunning(t, s, todo.ID)
	})
	for _, seat := range mustRolePipeline(t, s, todo.ID).Stages[1].VerifySeats {
		verdict, findings := assistantwire.RoleVerdictPass, []string(nil)
		if seat.Role == "@review" {
			verdict, findings = assistantwire.RoleVerdictChanges, []string{"timer leaks"}
		}
		out := s.rolePipelineReport(t.Context(), todoNow(s, todo.ID), "server", string(seat.SessionID), upReportDone, head, "", verdict, "summary", findings, nil, time.Now())
		require(t, out.Handled && !out.Refused, "seat report %s: %+v", seat.Role, out)
	}
	waitFor(t, "rework handoff starts from the recorded writer session", func() bool {
		active, ok := rolePipelineAgent(todoNow(s, todo.ID))
		bound, found := rolepipeline.StageSessionFor(mustRolePipeline(t, s, todo.ID), 0)
		return ok && active.SessionID != "writer" && len(startsOf(f)) == 3 && found && string(bound.SessionID) == active.SessionID
	})
	p := mustRolePipeline(t, s, todo.ID)
	require(t, p.State == assistantwire.RolePipelineStateRework && p.Current == 0, "pipeline after parallel changes = %+v", p)
	last := startsOf(f)[2]
	require(t, last["cwd"] == "/code/app" && last["permission_mode"] == "default", "rework handoff start = %+v", last)
}
func parallelStuckSeats(t *testing.T, s *Service, title string, started time.Time) Todo {
	todo, head := parallelDoc(t, s, title)
	now, p := time.Now(), mustRolePipeline(t, s, todo.ID)
	require(t, rolepipeline.BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 0, MachineID: "server", SessionID: "writer", Agent: "claude", Cwd: "/code/app"}, now) &&
		rolepipeline.SeatStarted(p, 1, "@review", "server", "s1", started) && rolepipeline.SeatStarted(p, 1, "@codeinsight", "server", "s2", started), "seed seats")
	_, err := rolepipeline.Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, SeatRole: "@review", Head: head, Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"fix the retry"}}, now)
	require(t, err == nil, "seat changes receipt: %v", err)
	_, err = s.saveRolePipeline(t.Context(), p, p.Revision, now)
	require(t, err == nil, "save stuck pipeline: %v", err)
	return todo
}
func TestRolePipelineOffBlocksSeatTimeoutRecovery(t *testing.T) {
	f, st := newFakeHub().withMachine(), newPipelineTestStore()
	s := newServiceOn(t, f, st)
	enablePipeline(t, s, nil)
	todo := parallelStuckSeats(t, s, "Fix it", time.Now().Add(-rolepipeline.SeatTimeout-time.Second))
	setCollaborationRoles(t, s, false)
	st.mu.Lock()
	before, rev := string(st.rows[todo.ID]), st.revs[todo.ID]
	st.mu.Unlock()
	again := newServiceOn(t, f, st)
	require(t, again.ensureTodosLoaded(t.Context()) == nil, "load todos")
	p, err := again.loadRolePipeline(t.Context(), todo.ID)
	require(t, err == nil && p == nil, "off load returned %+v %v", p, err)
	st.mu.Lock()
	changed := string(st.rows[todo.ID]) != before || st.revs[todo.ID] != rev
	st.mu.Unlock()
	require(t, !changed, "off restart rewrote the persisted pipeline")
	require(t, len(startsOf(f)) == 0, "off restart started %v", startsOf(f))
}
func TestRolePipelineOffStopsArmedSeatTimeout(t *testing.T) {
	f, st := newFakeHub().withMachine(), newPipelineTestStore()
	s := newServiceOn(t, f, st)
	enablePipeline(t, s, nil)
	todo := parallelStuckSeats(t, s, "Fix it", time.Now().Add(-rolepipeline.SeatTimeout+500*time.Millisecond))
	st.mu.Lock()
	before, rev := string(st.rows[todo.ID]), st.revs[todo.ID]
	st.mu.Unlock()
	armed := newServiceOn(t, f, st)
	p, err := armed.loadRolePipeline(t.Context(), todo.ID)
	require(t, err == nil && p != nil && p.State == assistantwire.RolePipelineRunning, "armed load: %+v %v", p, err)
	setCollaborationRoles(t, armed, false)
	<-time.After(800 * time.Millisecond)
	st.mu.Lock()
	changed := string(st.rows[todo.ID]) != before || st.revs[todo.ID] != rev
	st.mu.Unlock()
	require(t, !changed, "off timer expiry rewrote the persisted pipeline")
	require(t, len(startsOf(f)) == 0, "off timer expiry started %v", startsOf(f))
}

const stageCatalog = `{"accounts":[
   {"name":"Research","account_id":"a","status":"active","assistant_control":"confirm","can_start":true,
    "sessions":[{"session_key":"old","title":"Earlier work","can_send":true},{"session_key":"readonly","can_send":false}]},
   {"name":"Review","account_id":"b","status":"active","assistant_control":"follow","sessions":[
    {"session_key":"check","can_send":true,"title":"Review","follow_lease":{"status":"active","remaining_turns":2,"allow_background":true}}]}
   ]}`

func waitPersonalTurn(t *testing.T, s *Service, id string) *assistantwire.RolePipeline {
	t.Helper()
	waitForCondition(t, 3*time.Second, "personal Agent turn bound", func() bool {
		p := mustRolePipeline(t, s, id)
		return p.PersonalTurn != nil && p.PersonalTurn.SessionKey != ""
	})
	return mustRolePipeline(t, s, id)
}

func TestPersonalStageHandoffUsesExactConversationAndTurn(t *testing.T) {
	s := newServiceOn(t, newFakeHub().withMachine(), newPipelineTestStore())
	enablePipeline(t, s, nil)
	e := &clubExtension{catalog: stageCatalog}
	s.SetExtensions(e)
	todo := roleTestTodo(t, s, "Review redirects", "box", "s1", "claude", "/work")
	ctx := t.Context()
	path := "/api/v1/todos/" + todo.ID + "/pipeline"
	body := `{"stages":[{"role":"@codeinsight","prompt":"find","personal_agent":{"account_id":"a"}},
 {"role":"@summarizer","prompt":"summarize","personal_agent":{"account_id":"a","session_key":"old","background":true}}]}`
	if w := pipelinePost(t, s, path, body, "dev_phone"); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	p := waitPersonalTurn(t, s, todo.ID)
	turn := p.PersonalTurn.ID
	if e.device != "dev_phone" || p.PersonalTurn.SessionKey != clubTestKey || !strings.Contains(string(e.argsOf(clubAgentStartTool)[0]), string(turn)) {
		t.Fatal("wrong dispatch identity")
	}
	if result := s.rolePipelineReport(ctx, todo, "box", "s1", upReportDone, "", "other.md", "", "wrong session", nil, nil, time.Now()); !result.Refused {
		t.Fatal("a linked terminal advanced the personal stage")
	}
	if w := pipelinePost(t, s, path+"/receipt", `{"receipt":{"stage_index":0,"kind":"done","artifact_ref":"other.md"}}`, "dev_phone"); w.Code != http.StatusConflict {
		t.Fatal("manual receipt bypassed the active conversation", w.Code)
	}
	s.dispatchRoleStage(ctx, todo, p)
	e.setRead(clubRead("waiting"))
	s.pollPersonalStages(ctx)
	if !mustRolePipeline(t, s, todo.ID).PersonalTurn.Waiting {
		t.Fatal("confirmation not reflected")
	}
	deliver := func(key, role, text string) {
		e.setRead(map[string]any{"session_key": key, "state": "idle", "messages": []any{map[string]string{"role": role, "text": text}}})
		s.pollPersonalStages(ctx)
	}
	receipt := fmt.Sprintf(`{"kind":"done","turn":"%s","artifact_ref":"result.md","summary":"redirect is missing"}`, turn)
	deliver(clubTestKey, "assistant", strings.ReplaceAll(receipt, string(turn), "old"))
	if p = mustRolePipeline(t, s, todo.ID); p.Current != 0 || len(e.argsOf(clubAgentStartTool)) != 1 {
		t.Fatal("stale receipt or duplicate dispatch")
	}
	deliver(clubTestKey, "assistant", receipt)
	p = mustRolePipeline(t, s, todo.ID)
	if p.Current != 1 || p.PersonalTurn == nil || p.PersonalTurn.ID != "" || len(e.argsOf(clubAgentSendTool)) != 0 {
		t.Fatalf("expected owner handoff: %+v", p)
	}
	b := fmt.Sprintf(`{"expected_revision":%d}`, p.Revision)
	if w := pipelinePost(t, s, path+"/dispatch", b); w.Code != 403 {
		t.Fatal("unpaired dispatch", w.Code)
	}
	if w := pipelinePost(t, s, path+"/dispatch", b, "dev_phone"); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := pipelinePost(t, s, path+"/dispatch", b, "dev_phone"); w.Code != 409 {
		t.Fatal("stale dispatch", w.Code)
	}
	p = waitPersonalTurn(t, s, todo.ID)
	sent := e.argsOf(clubAgentSendTool)
	if len(sent) != 1 || !strings.Contains(string(sent[0]), "result.md") || !strings.Contains(string(sent[0]), "redirect is missing") {
		t.Fatalf("bad handoff: %s", sent)
	}
	deliver("old", "assistant", fmt.Sprintf(`{"kind":"done","turn":"%s","summary":"done"}`, p.PersonalTurn.ID))
	if p = mustRolePipeline(t, s, todo.ID); p.State != assistantwire.RolePipelinePendingReview || p.PersonalTurn != nil || len(p.Attempts) != 2 {
		t.Fatalf("final: %+v", p)
	}
}

func TestPersonalStagePlanDefersTerminalUntilHandoff(t *testing.T) {
	st := &pipelinePlanStore{profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}, rp: newPipelineTestStore()}
	s, _ := restartHubWithStore(t, st)
	enablePipeline(t, s, nil)
	e := &clubExtension{catalog: stageCatalog}
	s.SetExtensions(e)
	ctx := t.Context()
	spec := &assistantwire.RolePipelinePlanSpec{Enabled: true, Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Prompt: "find", PersonalAgent: &assistantwire.RolePersonalAgent{AccountID: "b", SessionKey: "check"}},
		{Role: "@summarizer", Prompt: "summarize"},
	}}
	plan := &TaskPlan{ID: "plan_personal", Conversation: "conv1", State: planOpen, Tasks: []PlanTask{{
		Title: "Inspect redirects", Prompt: "Inspect redirects", Machine: "box", Cwd: "/Users/me/code/app", RolePipeline: spec,
	}}}
	if err := s.savePlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	started, err := s.startPlan(ctx, plan.ID, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	id := started.Tasks[0].TodoID
	p := waitPersonalTurn(t, s, id)
	if len(p.StageSessions) != 0 || e.device != "" {
		t.Fatal("unexpected terminal launch or originating device for background work")
	}
	e.setRead(map[string]any{"session_key": "check", "state": "idle", "messages": []any{map[string]string{
		"role": "assistant", "text": fmt.Sprintf(`{"turn":"%s","kind":"done","artifact_ref":"findings.md","summary":"missing check"}`, p.PersonalTurn.ID),
	}}})
	s.pollPersonalStages(ctx)
	waitForCondition(t, 5*time.Second, "first terminal stage", func() bool {
		p := mustRolePipeline(t, s, id)
		return p.Current == 1 && len(p.StageSessions) == 1 && p.StageSessions[0].StageIndex == 1
	})
}

func roleStartReply(a map[string]any, sess *proto.Session) *proto.StartInstead {
	if a["launcher"] == "codex" {
		sess.Agent = "codex"
	}
	return nil
}

func roleExecutionService(t *testing.T, mode string) (*Service, *fakeHub) {
	t.Helper()
	s, f := newQuietServiceOn(t, managerDB(t))
	f.mu.Lock()
	f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}}
	f.startReply = func(args map[string]any, sess *proto.Session) *proto.StartInstead {
		sess.PermissionMode, _ = args["permission_mode"].(string)
		sess.Launcher, _ = args["launcher"].(string)
		return nil
	}
	f.mu.Unlock()
	enablePipeline(t, s, map[string]assistantwire.ModelTier{"dev": {Launcher: "claude", DisplayName: "Developer", PermissionMode: mode}})
	return s, f
}

func TestRoleExecutionPermissionHandoffPostgres(t *testing.T) {
	ctx := t.Context()
	s, f := roleExecutionService(t, "acceptEdits")
	f.answerNode(proto.MethodGitStatus, engineIdentity)
	const cwd = "/wt/app/actual"
	f.answerNode(DeviceWorktreePrepare, ownBranchPrepare(func(branch string) (map[string]any, error) {
		return map[string]any{"branch": branch, "path": cwd}, nil
	}))
	plan := &TaskPlan{ID: "plan_execution", Conversation: "conv1", State: planOpen, Tasks: []PlanTask{{
		Title: "Repair retry", Prompt: "Fix the retry and check the commit.", Machine: "box", Cwd: "/code/app", Tier: "dev", Permission: "acceptEdits",
		RolePipeline: &assistantwire.RolePipelinePlanSpec{Enabled: true, Stages: []assistantwire.RolePipelineStage{
			{Role: "@dev", Prompt: "Fix retries."}, {Role: "@review", Prompt: "Check the commit."},
		}},
	}}}
	require(t, s.savePlan(ctx, plan) == nil, "save plan")
	endpoint := "/api/v1/task-plans/" + plan.ID + "/permission-"
	body := map[string]any{"tasks": []PlanTask{{Permission: proto.ModeBypass}}}
	post := func(op string) []byte {
		t.Helper()
		rec := pipelinePost(t, s, endpoint+op, string(mustJSON(body)), "owner")
		require(t, rec.Code == http.StatusOK, "%s = %d: %s", op, rec.Code, rec.Body)
		return rec.Body.Bytes()
	}
	var review assistantwire.PlanPermissionReview
	err := json.Unmarshal(post("preview"), &review)
	require(t, err == nil && len(review.Permissions) == 1 && review.Permissions[0].Effective == proto.ModeBypass && review.Permissions[0].Reason == "" && review.Permissions[0].Source == "once", "preview %v: %+v", err, review)
	body["permissions"] = review.Permissions
	post("start")
	waitFor(t, "first worker", func() bool { return len(onlyTodo(s).Agents) == 1 || onlyTodo(s).StartError != "" })
	todo := onlyTodo(s)
	require(t, todo.StartError == "" && cwd != review.Permissions[0].Workspace, "expected a reused checkout: %s", todo.StartError)
	p := mustRolePipeline(t, s, todo.ID)
	starts := startsOf(f)
	require(t, len(starts) == 1 && starts[0]["permission_mode"] == proto.ModeBypass && starts[0]["cwd"] == cwd, "initial launch %+v", starts)
	require(t, len(p.StageSessions) == 1 && p.StageSessions[0].Cwd == cwd && p.StageSessions[0].Worktree, "initial stage %+v", p.StageSessions)
	// Simulate a successful replacement with a stage ledger still pointing at the old worker.
	p.StageSessions[0].SessionID, p.StageSessions[0].Cwd = "obsolete", "/wt/obsolete"
	p, err = s.saveRolePipeline(ctx, p, p.Revision, time.Now())
	require(t, err == nil, "%v", err)
	s.dispatchRoleStage(ctx, todo, p)
	check := func(index int, readonly bool) {
		t.Helper()
		waitFor(t, "stage binding", func() bool {
			v := mustRolePipeline(t, s, todo.ID)
			a, ok := rolePipelineAgent(todoNow(s, todo.ID))
			return ok && v.Delivery == nil && len(v.StageSessions) > index && string(v.StageSessions[index].SessionID) == a.SessionID
		})
		ss := mustRolePipeline(t, s, todo.ID).StageSessions[index]
		r, ok := s.resolvedLaunchFor(ctx, string(ss.MachineID), string(ss.SessionID))
		starts := startsOf(f)
		last := starts[len(starts)-1]
		require(t, ok && ss.Cwd == cwd && last["cwd"] == cwd && ss.ReadOnly == readonly, "stage %d: %+v, launch %+v", index, ss, r)
		if readonly {
			require(t, r.Capability == "readonly" && last["enforce_readonly"] == true, "review %+v", r)
		} else {
			require(t, r.Capability == "full" && last["permission_mode"] == proto.ModeBypass && last["enforce_readonly"] != true, "writer %+v", r)
		}
	}
	check(1, false)
	head := strings.Repeat("a", 40)
	for i, receipt := range []assistantwire.RolePipelineReceipt{
		{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: head},
		{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"Retry still stalls."}},
	} {
		p, _, err = s.applyRolePipelineReceipt(ctx, todo.ID, receipt, 0, time.Now())
		require(t, err == nil, "%v", err)
		s.dispatchRoleStage(ctx, todoNow(s, todo.ID), p)
		check(i+2, i == 0)
	}

	// A reused topic has no plan ID. The started plan still owns the approved mode.
	current := todoNow(s, todo.ID)
	current.PlanID = ""
	writer, ok := rolePipelineAgent(current)
	require(t, ok, "missing rework writer")
	stopped := proto.Session{
		MachineID: writer.MachineID, SessionID: writer.SessionID, Cwd: writer.Cwd, Agent: writer.Agent, Launcher: "claude",
		PermissionMode: proto.ModeBypass, Status: proto.StatusOffline, State: proto.StateOffline, ReadOnlyReason: "stopped",
	}
	before := len(startsOf(f))
	successor, err := s.startTaskSuccessor(ctx, current, stopped, "Continue fixing retries.")
	require(t, err == nil, "successor: %v", err)
	check(4, false)
	active, ok := rolePipelineAgent(todoNow(s, todo.ID))
	require(t, ok && active.SessionID == successor.SessionID && len(startsOf(f)) == before+1, "successor replaced: %+v", active)

	// A contradictory node receipt must not replace the active writer.
	f.mu.Lock()
	f.startReply = func(_ map[string]any, sess *proto.Session) *proto.StartInstead {
		sess.Launcher, sess.PermissionMode = "claude", "acceptEdits"
		return nil
	}
	f.mu.Unlock()
	stopped.SessionID = successor.SessionID
	current = todoNow(s, todo.ID)
	current.PlanID = ""
	_, err = s.startTaskSuccessor(ctx, current, stopped, "Check the fix.")
	require(t, errors.Is(err, permconfirm.ErrExecutionPermissionChanged), "accepted native downgrade: %v", err)
	f.mu.Lock()
	interrupted := false
	for _, call := range f.calls {
		if call.Method == deviceSessionInterrupt {
			var args proto.Session
			interrupted = json.Unmarshal(call.Params, &args) == nil && args.SessionID != "" && args.SessionID != successor.SessionID
		}
	}
	f.mu.Unlock()
	active, ok = rolePipelineAgent(todoNow(s, todo.ID))
	require(t, interrupted && ok && active.SessionID == successor.SessionID && len(startsOf(f)) == before+2, "mismatched worker published or retried: %+v", active)

	// The same approval cannot follow a later binding to an unrelated directory.
	nStarts, nSends := len(startsOf(f)), len(sentToAgent(f))
	mustDo(t, s.linkTodoAgent(ctx, todo.ID, "box", "unconfirmed", todo.Title, "/other/app", "claude"))
	p = mustRolePipeline(t, s, todo.ID)
	require(t, p.State == assistantwire.RolePipelineNeedsUser && p.Delivery == nil, "drifted pipeline: %+v", p)
	require(t, len(startsOf(f)) == nStarts && len(sentToAgent(f)) == nSends, "unconfirmed checkout received work")
}

func TestRoleExecutionReplacementPostgres(t *testing.T) {
	ctx := t.Context()
	s, f := roleExecutionService(t, "")
	todo, err := s.createTodo(ctx, "Repair retry", "", "conv1", "plan_retry")
	require(t, err == nil, "%v", err)
	require(t, s.savePlan(ctx, &TaskPlan{ID: todo.PlanID, Conversation: "prior-owner", State: planStarted, Tasks: []PlanTask{{
		ReservedTodoID: todo.ID, Permission: "acceptEdits",
	}}}) == nil, "save reserved task")
	_, err = s.createRolePipelineDocument(ctx, todo, assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{{Role: "@dev", Prompt: "Fix retries."}}}, time.Now())
	require(t, err == nil, "%v", err)
	s.bindTestRoleStage(ctx, todo.ID, 0, "box", "obsolete", "claude", "", "/wt/obsolete", false, true, time.Now())

	// A transferred reservation without a grant permits an independently authorized direct replacement.
	_, err = s.runTool(ctx, "server", "conv1", "agent_start", mustJSON(map[string]any{
		"todo_id": todo.ID, "machine": "box", "cwd": "/code/app", "tier": "dev",
		"permission_mode": proto.ModeBypass, "prompt": "Repair the retry.",
	}))
	require(t, err == nil, "agent_start: %v", err)
	waitFor(t, "replacement binding", func() bool {
		p := mustRolePipeline(t, s, todo.ID)
		return p.Delivery == nil && len(p.StageSessions) > 1
	})
	ss := mustRolePipeline(t, s, todo.ID).StageSessions[1]
	starts := startsOf(f)
	active, ok := rolePipelineAgent(todoNow(s, todo.ID))
	require(t, ok && string(ss.SessionID) == active.SessionID && ss.Cwd == "/code/app" && len(starts) == 1 && starts[0]["permission_mode"] == proto.ModeBypass, "replacement %+v; starts %+v", ss, starts)
}
