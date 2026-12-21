//go:build !assistant_shard || assistant_todo

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type todoHandoffTestResponse struct {
	Handoff TodoContextHandoff `json:"handoff"`
}

func decodeTodoHandoffResponse(t *testing.T, w *httptest.ResponseRecorder) todoHandoffTestResponse {
	t.Helper()
	var result todoHandoffTestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode handoff response (%d), body %s: %v", w.Code, w.Body, err)
	}
	return result
}

// Acceptance Criterion A1:
// On authorized Claude Code -> Codex and Claude profile -> different profile continuations,
// the same to-do retains its brief, decisions, and workspace; the new Agent receives the saved
// handoff before the task prompt; the owner can inspect exact text, generator, source ranges,
// diff base, gaps, and delivery status.
func TestTodoContextHandoffClaudeToCodexAndProfileSwitch(t *testing.T) {
	cases := []struct {
		name           string
		targetLauncher string
		targetAgent    string
	}{
		{name: "claude_to_codex", targetLauncher: "codex", targetAgent: "codex"},
		{name: "claude_profile_to_different_profile", targetLauncher: "profiles-ag", targetAgent: "claude"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, todo, brief := setupHandoffFixture(t, nil, "claude", "claude", "acceptEdits", proto.Session{
				SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
			})
			ctx := context.Background()
			setSettings(t, e.s, func(v *Settings) { enabled := true; v.AgentTasks = &enabled })
			off := todoHandoffHTTPReq(t, e.s, http.MethodPost, "/api/v1/todos/"+todo.ID+"/handoff", `{"preview":true,"launcher":"`+tc.targetLauncher+`"}`, "")
			if off.Code != http.StatusOK || !strings.Contains(off.Body.String(), "deterministic_v1") || strings.Contains(off.Body.String(), `"budget":`) {
				t.Fatalf("default handoff must keep its stable renderer: %d %s", off.Code, off.Body)
			}
			setCollaborationRoles(t, e.s, true)

			e.s.mainPlansWait = false
			// The main conversation may select another provider as part of its existing dispatch
			// authority. user_requested records provenance; it is not an extra Start requirement.
			args, _ := json.Marshal(map[string]any{
				"tasks": []map[string]any{{
					"title":  "Continue auth fix on " + tc.targetLauncher,
					"prompt": "Finish the remaining auth refresh test and run go test -race.", "machine": "box", "cwd": "/code/app",
					"launcher": tc.targetLauncher, "permission": "acceptEdits", "role": "worker", "user_requested": true,
					"continues": todo.ID, "continues_why": "Switch launcher to continue the same to-do",
				}},
			})
			planRes, err := e.s.toolTaskPlan(ctx, "m1", args)
			if err != nil {
				t.Fatalf("toolTaskPlan: %v", err)
			}
			if !strings.Contains(planRes, "without asking") {
				t.Fatalf("authorized cross-launcher continuation waited for Start: %s", planRes)
			}

			planID := planIDRe.FindString(planRes)
			if planID == "" {
				t.Fatalf("no plan id in response: %s", planRes)
			}
			// Repeating the already-started plan must not dispatch or inject the handoff twice.
			if _, err := e.s.startPlan(ctx, planID, nil, false); !errors.Is(err, errPlanNotOpen) {
				t.Fatalf("repeated start must reject the closed plan: %v", err)
			}
			waitFor(t, "replacement agent linked", func() bool {
				return len(todoNow(e.s, todo.ID).Agents) == 2 && e.s.taskStarting.Load() == 0
			})

			// Same to-do retains brief, workspace, and historical link.
			gotTodo := todoNow(e.s, todo.ID)
			if gotTodo.Supervision == nil || gotTodo.Supervision.Supervisor != "m1" {
				t.Fatalf("handoff started an unsupervised replacement: %+v", gotTodo.Supervision)
			}
			if todoCount(e.s) != 1 {
				t.Fatalf("created duplicate to-do: count=%d", todoCount(e.s))
			}
			keptBrief, ok := e.s.briefOfTodo(todo.ID)
			if !ok || keptBrief.ID != brief.ID {
				t.Fatalf("brief not retained: %+v", keptBrief)
			}
			if gotTodo.Agents[0].ReleasedAt == nil {
				t.Fatalf("predecessor not released into history: %+v", gotTodo.Agents[0])
			}
			replacement := gotTodo.Agents[1]
			if replacement.Cwd != "/code/app" {
				t.Fatalf("workspace not retained: cwd=%q", replacement.Cwd)
			}

			// Inspect via GET /api/v1/todos/{id} and GET /api/v1/todos/{id}/handoffs.
			detailW := todoHandoffHTTPReq(t, e.s, "GET", "/api/v1/todos/"+todo.ID, "", "")
			if detailW.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/todos/%s = %d %s", todo.ID, detailW.Code, detailW.Body.String())
			}
			var detail struct {
				Handoff *TodoContextHandoff `json:"handoff"`
			}
			if err := json.Unmarshal(detailW.Body.Bytes(), &detail); err != nil {
				t.Fatalf("decode detail: %v", err)
			}
			if detail.Handoff == nil {
				t.Fatalf("expected optional handoff on to-do detail: %s", detailW.Body.String())
			}
			h := detail.Handoff
			if h.Generator != handoffGeneratorDeterministicV2 || h.Strategy != handoffStrategyFreshFull {
				t.Fatalf("unexpected generator/strategy: %+v", h)
			}
			if h.DeliveryStatus != handoffDeliveryAccepted || h.TargetSession.String() != replacement.SessionID || h.DeliveredAt.IsZero() {
				t.Fatalf("delivery not recorded as accepted: %+v", h)
			}
			if h.SourceSession != "agent01" || h.SourceLauncher != "claude" || h.TargetLauncher != tc.targetLauncher {
				t.Fatalf("source/target metadata mismatch: %+v", h)
			}
			if !strings.HasPrefix(h.BriefRevision, brief.ID+"@") {
				t.Fatalf("brief_revision mismatch: %q", h.BriefRevision)
			}
			if len(h.SourceRanges) == 0 || h.SourceRanges[0].FromSeq != 1 || h.SourceRanges[0].ToSeq != 5 || h.SourceRanges[0].ItemCount != 5 {
				t.Fatalf("source_ranges mismatch: %+v", h.SourceRanges)
			}
			if h.DiffRef == nil || h.DiffRef.Scope != proto.ReviewUncommitted || h.DiffRef.BaseShort != "1111222" || h.DiffRef.Branch != "fix/auth-race" {
				t.Fatalf("diff_ref mismatch: %+v", h.DiffRef)
			}
			if !strings.Contains(h.Summary, "server/auth.go (+18/-4)") || !strings.Contains(h.Summary, ".env.local [refused]") || !strings.Contains(h.Summary, "Initial task prompt:\nInvestigate and fix the refresh race.") {
				t.Fatalf("summary missing workspace snapshot or refused marker:\n%s", h.Summary)
			}
			if h.Budget == nil || h.Budget.KeptTokens+h.Budget.ReservedTokens > h.Budget.LimitTokens {
				t.Fatalf("summary exceeded cap: %d runes", utf8.RuneCountInString(h.Summary))
			}

			// Verify the replacement Agent received the EXACT saved handoff BEFORE the task prompt!
			e.f.mu.Lock()
			starts := append([]map[string]any(nil), e.f.starts...)
			e.f.mu.Unlock()
			if len(starts) != 1 {
				t.Fatalf("expected 1 start, got %d", len(starts))
			}
			sentPrompt, _ := starts[0]["prompt"].(string)
			handoffIdx := strings.Index(sentPrompt, prompts.ContextBody(h.Summary))
			taskIdx := strings.Index(sentPrompt, "Finish the remaining auth refresh test")
			if !strings.HasPrefix(sentPrompt, `<persona-context kind="engine-switch"`) || !strings.Contains(sentPrompt, `handoff_id="`+string(h.ID)+`"`) ||
				starts[0]["compact_handoff_id"] != string(h.ID) || handoffIdx < 0 || taskIdx <= handoffIdx {
				t.Fatalf("saved handoff was not injected before the task prompt: handoffIdx=%d taskIdx=%d", handoffIdx, taskIdx)
			}
			if starts[0]["permission_mode"] != "acceptEdits" {
				t.Fatalf("switch changed permission mode: got %v, want acceptEdits", starts[0]["permission_mode"])
			}

			// GET /api/v1/todos/{id}/handoffs lists the same artifact.
			listW := todoHandoffHTTPReq(t, e.s, "GET", "/api/v1/todos/"+todo.ID+"/handoffs", "", "")
			if listW.Code != http.StatusOK {
				t.Fatalf("GET handoffs = %d %s", listW.Code, listW.Body.String())
			}
			var listed struct {
				Handoffs []TodoContextHandoff `json:"handoffs"`
			}
			if err := json.Unmarshal(listW.Body.Bytes(), &listed); err != nil || len(listed.Handoffs) != 1 || listed.Handoffs[0].ID != h.ID {
				t.Fatalf("handoffs list mismatch: %+v err=%v", listed, err)
			}

			// Extensions cannot inspect handoff content or execute handoffs.
			extDetail := todoHandoffHTTPReq(t, e.s, "GET", "/api/v1/todos/"+todo.ID, "", roleExtension)
			if extDetail.Code == http.StatusOK {
				var extBody struct {
					Handoff *TodoContextHandoff `json:"handoff"`
				}
				mustDo(t, json.Unmarshal(extDetail.Body.Bytes(), &extBody))
				if extBody.Handoff != nil {
					t.Fatal("extension token received private handoff on to-do detail")
				}
			}
			if extList := todoHandoffHTTPReq(t, e.s, "GET", "/api/v1/todos/"+todo.ID+"/handoffs", "", roleExtension); extList.Code != http.StatusForbidden {
				t.Fatalf("extension GET handoffs = %d, want 403", extList.Code)
			}
			if extPost := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff", `{"launcher":"codex"}`, roleExtension); extPost.Code != http.StatusForbidden {
				t.Fatalf("extension POST handoff = %d, want 403", extPost.Code)
			}
		})
	}
}

func TestTodoContextHandoffSameLauncherChanges(t *testing.T) {
	pred := todoPredecessorInfo{
		agent: TodoAgent{MachineID: "box"}, tier: "fast", hasSess: true,
		session: proto.Session{Agent: "runtime", Launcher: "local", Model: "small"},
	}
	if got := pred.switchTo("box", "local", "runtime", "small", "fast"); got.any() {
		t.Fatalf("same model and role reported as a switch: %+v", got)
	}
	e, _, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{SessionID: "agent01"})
	ctx := context.WithValue(t.Context(), models.ManagedSnapshotKey{}, []models.StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{
		Name: "local", Model: "small", CompactWindow: 32000, MaxContext: 12000,
		Models: []proto.ProviderModel{{ID: "small", ContextWindow: 8000}, {ID: "large", ContextWindow: 64000}},
	}}})
	if small, large := e.s.handoffTargetTokenCap(ctx, "local", ""), e.s.handoffTargetTokenCap(ctx, "local", "large"); small != 8000 || large != 12000 {
		t.Fatalf("destination context limits: default %d, explicit %d", small, large)
	}
	for _, destination := range []struct{ model, tier string }{{"large", "fast"}, {"small", "review"}} {
		setCollaborationRoles(t, e.s, false)
		if got := e.s.classifyContinuationSwitch(t.Context(), pred, "box", "local", "runtime", destination.model, destination.tier); got.any() {
			t.Fatalf("experiment off classified a model or role change as a move: %+v", got)
		}
		setCollaborationRoles(t, e.s, true)
		got := e.s.classifyContinuationSwitch(t.Context(), pred, "box", "local", "runtime", destination.model, destination.tier)
		if !got.modelChanged || !got.any() || got.launcherChanged || got.machineChanged {
			t.Fatalf("expected only model or role switch for %+v, got %+v", destination, got)
		}
	}
}

func TestTodoContextHandoffRerunsOriginalTaskWithSelectedRole(t *testing.T) {
	store := &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
	e, todo, _ := setupHandoffFixture(t, store, "claude", "claude", "default", proto.Session{
		SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
	})
	allowRerunWorkspace(e)
	setCollaborationRoles(t, e.s, true)
	const original = "Check the token refresh lock and add a regression for concurrent refresh."
	plan := &TaskPlan{
		ID: "plan_original", Conversation: todo.Origin, State: planStarted,
		Tasks: []PlanTask{
			{TodoID: "todo_other", Prompt: "Unrelated request in the same plan"},
			{ReservedTodoID: todo.ID, Prompt: original}, // the current assignment already retired this TodoID
		},
	}
	mustDo(t, e.s.savePlan(t.Context(), plan))
	e.s.todos.mu.Lock()
	e.s.todos.todos[todo.ID].PlanID = plan.ID
	e.s.todos.mu.Unlock()
	role := todoHandoffHTTPReq(t, e.s, http.MethodPut, "/api/v1/model-roles/verify",
		`{"revision":0,"launcher":"codex","prompt":"Run the focused tests before the full suite."}`, "")
	if role.Code != http.StatusOK {
		t.Fatalf("save role: %d %s", role.Code, role.Body)
	}

	path := "/api/v1/todos/" + todo.ID + "/handoff"
	execute := func(body string) TodoContextHandoff {
		t.Helper()
		w := todoHandoffHTTPReq(t, e.s, http.MethodPost, path, body, "")
		if w.Code != http.StatusOK {
			t.Fatalf("rerun: %d %s", w.Code, w.Body)
		}
		h := decodeTodoHandoffResponse(t, w).Handoff
		if h.Strategy != handoffStrategyOriginalRerun || h.Summary != original || h.TargetTier != "verify" || h.TargetLauncher != "codex" ||
			h.Budget != nil || len(h.SourceRanges) != 0 || h.DiffRef != nil {
			t.Fatalf("rerun artifact: %+v", h)
		}
		return h
	}
	request := `{"operation_id":"rerun-1","tier":"verify","rerun":true}`
	execute(`{"operation_id":"rerun-1","tier":"verify","rerun":true,"preview":true}`)
	if records, err := e.s.listTodoContextHandoffs(t.Context(), todo.ID); err != nil || len(records) != 0 {
		t.Fatalf("preview wrote a record: %+v %v", records, err)
	}
	e.f.mu.Lock()
	previewStarts, previewStops := len(e.f.starts), len(e.f.stopped)
	e.f.mu.Unlock()
	if previewStarts != 0 || previewStops != 0 {
		t.Fatalf("preview started %d and stopped %d sessions", previewStarts, previewStops)
	}

	saved := execute(request)
	if saved.DeliveryStatus != handoffDeliveryAccepted || execute(request).ID != saved.ID {
		t.Fatalf("operation did not keep its accepted result: %+v", saved)
	}
	conflict := todoHandoffHTTPReq(t, e.s, http.MethodPost, path, `{"operation_id":"rerun-1","tier":"verify"}`, "")
	if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "handoff_operation_conflict") {
		t.Fatalf("continuation reused rerun ID: %d %s", conflict.Code, conflict.Body)
	}

	e.f.mu.Lock()
	starts := append([]map[string]any(nil), e.f.starts...)
	e.f.mu.Unlock()
	if len(starts) != 1 {
		t.Fatalf("rerun started %d sessions", len(starts))
	}
	got := starts[0]
	prompt, _ := got["prompt"].(string)
	if strings.Count(prompt, original) != 1 || !strings.Contains(prompt, "Run the focused tests before the full suite.") ||
		strings.Contains(prompt, "Identified the race in refreshLocked") || strings.Contains(prompt, `kind="engine-switch"`) ||
		got["compact_handoff_id"] != nil || got["op_id"] != string(saved.ID) || got["cwd"] != "/code/app" || got["permission_mode"] != "default" {
		t.Fatalf("rerun received the wrong prompt or launch settings: %+v", got)
	}
	current := todoNow(e.s, todo.ID)
	if todoCount(e.s) != 1 || len(current.Agents) != 2 || current.Agents[0].ReleasedAt == nil || current.Agents[1].SessionID != saved.TargetSession.String() {
		t.Fatalf("rerun did not retain task history: %+v", current.Agents)
	}
}

func TestTodoContextHandoffRerunRequiresVerifiableOriginal(t *testing.T) {
	e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
		SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
	})
	allowRerunWorkspace(e)
	setCollaborationRoles(t, e.s, true)
	for _, body := range []string{
		`{"rerun":true,"launcher":"codex"}`,
		`{"rerun":true,"tier":"daily","launcher":"codex"}`,
		`{"rerun":true,"tier":"daily","prompt":"a new request"}`,
		`{"rerun":true,"tier":"daily","defer_on_missing_sources":true}`,
		`{"rerun":true,"tier":"daily","regenerate":true}`,
	} {
		w := todoHandoffHTTPReq(t, e.s, http.MethodPost, "/api/v1/todos/"+todo.ID+"/handoff", body, "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("accepted conflicting options %s: %d %s", body, w.Code, w.Body)
		}
	}
	for _, tc := range []struct {
		name      string
		seq, size int
		want      int
	}{
		{name: "later message", seq: 4, want: http.StatusConflict},
		{name: "truncated opening", seq: 1, size: 100, want: http.StatusConflict},
		{name: "exact opening", seq: 1, want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.f.mu.Lock()
			e.f.nodes[DeviceSessionItems] = func(_ string, _ json.RawMessage) (any, error) {
				return map[string]any{"items": []proto.Item{{Seq: tc.seq, FullSize: tc.size, Role: "user", Kind: proto.KindText, Text: todo.Notes}}}, nil
			}
			e.f.mu.Unlock()
			path := "/api/v1/todos/" + todo.ID + "/handoff"
			w := todoHandoffHTTPReq(t, e.s, http.MethodPost, path, `{"rerun":true,"tier":"daily","preview":true}`, "")
			if w.Code != tc.want {
				t.Fatalf("preview: %d %s", w.Code, w.Body)
			}
			if tc.want == http.StatusConflict {
				w = todoHandoffHTTPReq(t, e.s, http.MethodPost, path, `{"rerun":true,"tier":"daily"}`, "")
				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "rerun_request_unavailable") {
					t.Fatalf("rerun with unverifiable request = %d %s", w.Code, w.Body)
				}
			}
			if records, err := e.s.listTodoContextHandoffs(t.Context(), todo.ID); err != nil || len(records) != 0 {
				t.Fatalf("unconfirmed rerun wrote a record: %+v %v", records, err)
			}
			e.f.mu.Lock()
			starts, stops := len(e.f.starts), len(e.f.stopped)
			e.f.mu.Unlock()
			if starts != 0 || stops != 0 {
				t.Fatalf("unconfirmed rerun started %d and stopped %d sessions", starts, stops)
			}
		})
	}
}

func allowRerunWorkspace(e *threadEnv) {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	e.f.nodes["workspace.resolve"] = func(_ string, _ json.RawMessage) (any, error) {
		return proto.Workspace{Available: true, Cwd: "/code/app"}, nil
	}
}

// Acceptance Criterion A2 (part 1):
// With 503, expired login, or exhausted quota fixtures, the owner can select an eligible target
// without requiring a response from the old model. Also verifies preview and regeneration superseding.
func TestTodoContextHandoffInterruptionFixturesWithoutOldModelResponse(t *testing.T) {
	fixtures := []struct {
		name string
		sess proto.Session
	}{
		{
			name: "gateway_503",
			sess: proto.Session{
				SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
				TurnError: "API Error: 503 Service Unavailable (upstream pool exhausted)", TurnErrorKind: proto.TurnErrorTransient,
				TurnErrorCode: proto.TurnErrorUpstreamUnavailable,
			},
		},
		{
			name: "expired_login",
			sess: proto.Session{
				SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle, TurnError: "Not logged in · Please run /login",
				TurnErrorKind: proto.TurnErrorUser, TurnErrorCode: proto.TurnErrorNotLoggedIn,
			},
		},
		{
			name: "exhausted_quota",
			sess: proto.Session{
				SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle, TurnError: "You've hit your usage limit",
				TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorCode: proto.TurnErrorRateLimited,
			},
		},
	}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", tc.sess)

			// 1. Preview without touching the predecessor.
			prevW := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
				`{"launcher":"codex","preview":true}`, "")
			if prevW.Code != http.StatusOK {
				t.Fatalf("preview = %d %s", prevW.Code, prevW.Body.String())
			}
			if len(e.f.starts) != 0 || len(e.f.stopped) != 0 {
				t.Fatalf("preview mutated sessions: starts=%d stops=%d", len(e.f.starts), len(e.f.stopped))
			}

			// 2. Owner selects codex directly (no response from old model required).
			body := `{"operation_id":"op_first","launcher":"codex","prompt":"Continue after interruption."}`
			w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff", body, "")
			if w.Code != http.StatusOK {
				t.Fatalf("handoff = %d %s", w.Code, w.Body.String())
			}
			resp := decodeTodoHandoffResponse(t, w)
			if resp.Handoff.DeliveryStatus != handoffDeliveryAccepted || resp.Handoff.TargetSession == "" {
				t.Fatalf("handoff not accepted: %+v", resp.Handoff)
			}
			if !strings.Contains(resp.Handoff.Summary, tc.sess.TurnError) {
				t.Fatalf("summary did not record why predecessor stopped (%q):\n%s", tc.sess.TurnError, resp.Handoff.Summary)
			}

			// 3. Regenerating creates a new artifact superseding the first and preserving both for audit.
			e.sessions("box", proto.Session{
				SessionID: resp.Handoff.TargetSession.String(), MachineID: "box", Cwd: "/code/app", Agent: "codex", Launcher: "codex",
				PermissionMode: "default", Status: proto.StatusIdle, State: proto.StateIdle,
			})
			w2 := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
				`{"operation_id":"op_second","launcher":"profiles-ag","regenerate":true}`, "")
			if w2.Code != http.StatusOK {
				t.Fatalf("regenerate handoff = %d %s", w2.Code, w2.Body.String())
			}
			resp2 := decodeTodoHandoffResponse(t, w2)
			if resp2.Handoff.SupersedesID != resp.Handoff.ID {
				t.Fatalf("supersedes_id = %q, want %q", resp2.Handoff.SupersedesID, resp.Handoff.ID)
			}
			listW := todoHandoffHTTPReq(t, e.s, "GET", "/api/v1/todos/"+todo.ID+"/handoffs", "", "")
			var listed struct {
				Handoffs []TodoContextHandoff `json:"handoffs"`
			}
			mustDo(t, json.Unmarshal(listW.Body.Bytes(), &listed))
			if len(listed.Handoffs) != 2 {
				t.Fatalf("expected 2 preserved handoffs for audit, got %d", len(listed.Handoffs))
			}
		})
	}
}

// Acceptance Criterion A2 (part 2):
// Provider safety refusals stay visible while allowing explicit switching and continuation.
// Unresolved approvals, permission non-escalation, and workspace quiescence remain enforced.
func TestTodoContextHandoffSafetyRefusalApprovalPermissionAndQuiescence(t *testing.T) {
	t.Run("safety_refusal_allows_every_switch_path_and_preserves_visibility", func(t *testing.T) {
		for _, tc := range []struct {
			name, turnErr, kind string
			answered            bool
		}{
			{"direct_safeguards_refusal", "The model's safeguards flagged this request.", proto.TurnErrorUser, false},
			{"fallback_then_503_turn_error", "API Error: 503 Service Unavailable", proto.TurnErrorTransient, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fb := proto.ModelRefusal{Subtype: "model_refusal_fallback", OriginalModel: "claude-opus", FallbackModel: "claude-sonnet", Category: proto.ModelRecoveryReasonSafeguards, Explanation: "safety classifier refused", FallbackAnswered: tc.answered}
				safetySess := proto.Session{SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle, TurnError: tc.turnErr, TurnErrorKind: tc.kind, ModelFallback: &fb}
				e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", safetySess)
				w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff", `{"operation_id":"op_safety","launcher":"codex"}`, "")
				if w.Code != http.StatusOK || len(e.f.stopped) != 1 || len(e.f.starts) != 1 {
					t.Fatalf("handoff = %d stops=%d starts=%d body=%s", w.Code, len(e.f.stopped), len(e.f.starts), w.Body.String())
				}
				e2, todo2, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", safetySess)
				args, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{"title": "Switch after refusal", "prompt": "Continue on codex", "machine": "box", "cwd": "/code/app", "launcher": "codex", "role": "worker", "continues": todo2.ID, "continues_why": "Switch provider"}}})
				if _, err := e2.s.toolTaskPlan(context.Background(), "m1", args); err != nil {
					t.Fatalf("task_plan.continues blocked safety refusal: %v", err)
				}
				ft, _ := switchRig(t)
				row1, row2, row3 := agentRow("s1safe0001", "sub", proto.StatusIdle), agentRow("s2safe0002", "sub", proto.StatusIdle), agentRow("s3safe0003", "sub", proto.StatusWorking)
				row1.ModelFallback, row1.TurnError, row1.TurnErrorKind = &fb, tc.turnErr, tc.kind
				row2.ModelFallback, row2.TurnError, row2.TurnErrorKind = &fb, tc.turnErr, tc.kind
				ft.sessions("mac", row1, row2, row3)
				if _, err := switchTool(ft, map[string]any{"machine": "mac", "session_id": "s1safe0001", "launcher": "work", "text": "go on"}); err != nil {
					t.Fatalf("agent_switch blocked safety refusal: %v", err)
				}
				batchRes, err := batchSwitch(ft, map[string]any{"launcher": "work", "agents": []map[string]any{{"machine": "mac", "session_id": "s2safe0002"}, {"machine": "mac", "session_id": "s3safe0003"}}})
				if err != nil || !strings.Contains(batchRes, "switched, nothing sent") || !strings.Contains(batchRes, "queued: busy now") {
					t.Fatalf("agents_switch = %q err=%v", batchRes, err)
				}
				row3.Status, row3.State, row3.ModelFallback, row3.TurnError, row3.TurnErrorKind = proto.StatusDone, proto.StateIdle, &fb, tc.turnErr, tc.kind
				ft.sessions("mac", row1, row2, row3)
				waitFor(t, "queued switch after safety refusal", func() bool {
					for _, c := range nodeCalls(ft.f) {
						if c.Method == DeviceSessionSwitch && bytes.Contains(c.Params, []byte(`"s3safe0003"`)) {
							return true
						}
					}
					return false
				})
				if got, ok := ft.s.decoratedSession("mac", "s1safe0001"); !ok || got.ModelFallback == nil || got.ModelFallback.Category != proto.ModelRecoveryReasonSafeguards {
					t.Fatalf("ModelFallback visibility lost: %+v", got.ModelFallback)
				}
			})
		}
	})

	t.Run("unresolved_approval_stays_visible_and_blocks_switch", func(t *testing.T) {
		approvalSess := proto.Session{
			SessionID: "agent01", Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 1,
		}
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", approvalSess)

		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_approval","launcher":"codex"}`, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "unresolved_approval") {
			t.Fatalf("expected 409 unresolved_approval, got %d %s", w.Code, w.Body.String())
		}
		if len(e.f.stopped) != 0 || len(e.f.starts) != 0 {
			t.Fatalf("unresolved approval switch mutated sessions: stops=%d starts=%d", len(e.f.stopped), len(e.f.starts))
		}

		// agent_switch also refuses when an approval is pending.
		ft, _ := switchRig(t)
		pendingRow := agentRow("s1wait0001", "sub", proto.StatusBlocked)
		pendingRow.PendingInteractions = 1
		ft.sessions("mac", pendingRow)
		if _, err := switchTool(ft, map[string]any{"machine": "mac", "session_id": "s1wait0001", "launcher": "work", "text": "go on"}); err == nil || !strings.Contains(err.Error(), "unresolved approval") {
			t.Fatalf("agent_switch did not block unresolved approval: %v", err)
		}
	})

	t.Run("permission_escalation_refused", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
		})
		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_esc","launcher":"codex","permission":"bypassPermissions"}`, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "permission_escalation") {
			t.Fatalf("expected 409 permission_escalation, got %d %s", w.Code, w.Body.String())
		}
		if len(e.f.starts) != 0 || len(e.f.stopped) != 0 {
			t.Fatalf("permission escalation mutated sessions: stops=%d starts=%d", len(e.f.stopped), len(e.f.starts))
		}
	})

	t.Run("workspace_not_quiescent_defers", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusWorking, State: proto.StateWorking,
		})
		e.f.retireErr = errors.New("pane busy: cannot stop cleanly")
		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_defer","launcher":"codex"}`, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "workspace_not_quiescent") {
			t.Fatalf("expected 409 workspace_not_quiescent, got %d %s", w.Code, w.Body.String())
		}
		if len(e.f.starts) != 0 || todoNow(e.s, todo.ID).Agents[0].ReleasedAt != nil {
			t.Fatalf("non-quiescent workspace started replacement or released predecessor")
		}
	})
}

// Acceptance Criterion A3:
// Target startup rejection preserves recoverable task state. Retrying the same operation or racing
// two requests cannot start two active workers or inject context twice. Unknown delivery remains
// pending. Cover missing transcript/diff and legacy-client behavior.
func TestTodoContextHandoffRejectionIdempotencyConcurrencyUnknownAndGaps(t *testing.T) {
	t.Run("target_rejection_preserves_recoverable_state_and_allows_next_target", func(t *testing.T) {
		e, todo, brief := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
		})
		e.f.failStart = &rpc.Error{Code: proto.CodeLauncherMissing, Message: "launcher codex is missing"}
		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_reject","launcher":"codex"}`, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "target_start_rejected") {
			t.Fatalf("expected 409 target_start_rejected, got %d %s", w.Code, w.Body.String())
		}
		rejected := decodeTodoHandoffResponse(t, w)
		if rejected.Handoff.DeliveryStatus != handoffDeliveryRejected || !strings.Contains(string(rejected.Handoff.DeliveryError), "codex is missing") {
			t.Fatalf("rejected handoff metadata mismatch: %+v", rejected.Handoff)
		}
		// To-do stays open and recoverable with brief and historical link preserved.
		cur := todoNow(e.s, todo.ID)
		if cur.DoneAt != nil || cur.Cancelled() {
			t.Fatalf("target rejection closed to-do: %+v", cur)
		}
		if kept, ok := e.s.briefOfTodo(todo.ID); !ok || kept.ID != brief.ID {
			t.Fatalf("target rejection lost brief: %+v", kept)
		}
		// Owner can recover immediately by selecting another eligible target.
		e.f.failStart = nil
		w2 := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_recover","launcher":"profiles-ag"}`, "")
		if w2.Code != http.StatusOK {
			t.Fatalf("recovery handoff failed: %d %s", w2.Code, w2.Body.String())
		}
		recovered := decodeTodoHandoffResponse(t, w2)
		if recovered.Handoff.DeliveryStatus != handoffDeliveryAccepted || recovered.Handoff.SupersedesID != rejected.Handoff.ID {
			t.Fatalf("recovery handoff mismatch: %+v", recovered.Handoff)
		}
	})

	t.Run("same_operation_retry_is_idempotent", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
		})
		body := `{"operation_id":"op_idem_1","launcher":"codex"}`
		w1 := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff", body, "")
		w2 := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff", body, "")
		if w1.Code != http.StatusOK || w2.Code != http.StatusOK {
			t.Fatalf("codes = %d, %d", w1.Code, w2.Code)
		}
		r1 := decodeTodoHandoffResponse(t, w1)
		r2 := decodeTodoHandoffResponse(t, w2)
		if r1.Handoff.ID != r2.Handoff.ID || len(e.f.starts) != 1 {
			t.Fatalf("idempotent retry duplicated work: id1=%s id2=%s starts=%d", r1.Handoff.ID, r2.Handoff.ID, len(e.f.starts))
		}
	})

	t.Run("concurrent_racing_requests_start_at_most_one_worker", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
		})
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var wg sync.WaitGroup
		releaseStart := sync.OnceFunc(func() { close(release) })
		t.Cleanup(func() { releaseStart(); wg.Wait() })
		e.f.beforeNodeCall(DeviceSessionStart, func(ctx context.Context, _ DeviceCall) error {
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})

		var w1, w2 *httptest.ResponseRecorder
		wg.Add(1)
		go func() {
			defer wg.Done()
			w1 = todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
				`{"operation_id":"op_race_a","launcher":"codex"}`, "")
		}()
		recvWithin(t, entered, 5*time.Second, "the first handoff never reached session.start")
		w2 = todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_race_b","launcher":"profiles-ag"}`, "")
		releaseStart()
		wg.Wait()

		if w1.Code != http.StatusOK {
			t.Fatalf("winner failed: %d %s", w1.Code, w1.Body.String())
		}
		if w2.Code != http.StatusConflict || !strings.Contains(w2.Body.String(), "handoff_in_progress") {
			t.Fatalf("racing request was not serialized: %d %s", w2.Code, w2.Body.String())
		}
		e.f.mu.Lock()
		startsCount := len(e.f.starts)
		e.f.mu.Unlock()
		if startsCount != 1 {
			t.Fatalf("race started %d workers, want 1", startsCount)
		}
	})

	t.Run("unknown_delivery_remains_pending_and_never_replays", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
		})
		oldWait, oldPoll := taskStartAdoptWait, taskStartAdoptPoll
		taskStartAdoptWait, taskStartAdoptPoll = 5*time.Millisecond, time.Millisecond
		defer func() { taskStartAdoptWait, taskStartAdoptPoll = oldWait, oldPoll }()

		e.f.failStart = context.DeadlineExceeded
		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_unknown","launcher":"codex"}`, "")
		if w.Code != http.StatusAccepted {
			t.Fatalf("expected 202 for unknown delivery, got %d %s", w.Code, w.Body.String())
		}
		unknown := decodeTodoHandoffResponse(t, w)
		if unknown.Handoff.DeliveryStatus != handoffDeliveryUnknown {
			t.Fatalf("expected delivery_status=unknown, got %+v", unknown.Handoff)
		}
		e.f.mu.Lock()
		startsBeforeRetry := len(e.f.starts)
		e.f.mu.Unlock()
		// Retrying the same operation_id returns the existing unknown handoff and does NOT replay.
		e.f.failStart = nil
		wRetry := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_unknown","launcher":"codex"}`, "")
		if wRetry.Code != http.StatusOK {
			t.Fatalf("retry of unknown op = %d %s", wRetry.Code, wRetry.Body.String())
		}
		retried := decodeTodoHandoffResponse(t, wRetry)
		if retried.Handoff.ID != unknown.Handoff.ID || retried.Handoff.DeliveryStatus != handoffDeliveryUnknown {
			t.Fatalf("unknown op replayed or mutated: %+v", retried.Handoff)
		}
		e.f.mu.Lock()
		startsAfterRetry := len(e.f.starts)
		e.f.mu.Unlock()
		if startsAfterRetry != startsBeforeRetry {
			t.Fatalf("unknown delivery replayed start: before=%d after=%d", startsBeforeRetry, startsAfterRetry)
		}
	})

	t.Run("missing_transcript_and_diff_gaps_with_defer_option", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
		})
		e.f.nodes[DeviceSessionItems] = func(_ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("transcript file not found")
		}
		e.f.nodes["git.review"] = func(_ string, _ json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: proto.CodeNotGit, Message: "not a Git repository"}
		}

		// With defer_on_missing_sources=true, defers before stopping predecessor.
		deferW := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_gaps_defer","launcher":"codex","defer_on_missing_sources":true}`, "")
		if deferW.Code != http.StatusConflict || !strings.Contains(deferW.Body.String(), "missing_sources") {
			t.Fatalf("expected 409 missing_sources, got %d %s", deferW.Code, deferW.Body.String())
		}
		if len(e.f.stopped) != 0 || len(e.f.starts) != 0 {
			t.Fatalf("deferred handoff mutated sessions")
		}

		// Without defer_on_missing_sources, proceeds and labels both gaps explicitly.
		goW := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_gaps_go","launcher":"codex"}`, "")
		if goW.Code != http.StatusOK {
			t.Fatalf("handoff with gaps = %d %s", goW.Code, goW.Body.String())
		}
		got := decodeTodoHandoffResponse(t, goW)
		if len(got.Handoff.MissingSources) < 2 {
			t.Fatalf("expected transcript and git_diff gaps, got %+v", got.Handoff.MissingSources)
		}
		if !strings.Contains(got.Handoff.Summary, "transcript:") || !strings.Contains(got.Handoff.Summary, "git_diff:") {
			t.Fatalf("summary did not label missing sources:\n%s", got.Handoff.Summary)
		}
	})

	t.Run("legacy_client_decodes_detail_and_starts_legacy_plan", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
		})
		// Legacy plan saved without any handoff fields still starts via existing endpoint.
		legacy := &TaskPlan{
			ID: "plan_legacy_1", Conversation: "m1", State: planOpen,
			Tasks: []PlanTask{{
				Title: "Legacy continue", Prompt: "Keep going", Machine: "box", Cwd: "/code/app",
				Launcher: "codex", Permission: "default", Continues: todo.ID, ContinuesWhy: "Legacy flow",
			}},
		}
		mustDo(t, e.s.savePlan(context.Background(), legacy))
		startW := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/task-plans/"+legacy.ID+"/start", `{}`, "")
		if startW.Code != http.StatusOK {
			t.Fatalf("legacy plan start = %d %s", startW.Code, startW.Body.String())
		}
		waitFor(t, "legacy continuation agent linked", func() bool {
			return len(todoNow(e.s, todo.ID).Agents) == 2 && e.s.taskStarting.Load() == 0
		})
		// Legacy client ignoring unknown fields decodes GET /api/v1/todos/{id} cleanly.
		detailW := todoHandoffHTTPReq(t, e.s, "GET", "/api/v1/todos/"+todo.ID, "", "")
		var legacyClient struct {
			Todo json.RawMessage `json:"todo"`
		}
		if err := json.NewDecoder(bytes.NewReader(detailW.Body.Bytes())).Decode(&legacyClient); err != nil || len(legacyClient.Todo) == 0 {
			t.Fatalf("legacy client failed to decode detail: err=%v body=%s", err, detailW.Body.String())
		}
	})
}

func TestTodoContextHandoffPostgresPersistence(t *testing.T) {
	database := taskRecoveryDatabase(t)
	e, todo, _ := setupHandoffFixture(t, database, "claude", "claude", "default", proto.Session{
		SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
	})
	w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
		`{"operation_id":"op_pg_1","launcher":"codex","prompt":"Continue with Postgres persistence."}`, "")
	if w.Code != http.StatusOK {
		t.Fatalf("handoff = %d %s", w.Code, w.Body.String())
	}
	got := decodeTodoHandoffResponse(t, w)
	// Reload in a brand new Service backed by the same database: handoff survives restarts
	// and preserves idempotency for op_pg_1.
	restarted := newServiceOn(t, e.f, database)
	listW := todoHandoffHTTPReq(t, restarted, "GET", "/api/v1/todos/"+todo.ID+"/handoffs", "", "")
	if listW.Code != http.StatusOK {
		t.Fatalf("restarted GET handoffs = %d %s", listW.Code, listW.Body.String())
	}
	var listed struct {
		Handoffs []TodoContextHandoff `json:"handoffs"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listed); err != nil || len(listed.Handoffs) != 1 {
		t.Fatalf("restarted handoffs mismatch: %+v err=%v", listed, err)
	}
	if listed.Handoffs[0].ID != got.Handoff.ID || listed.Handoffs[0].DeliveryStatus != handoffDeliveryAccepted ||
		listed.Handoffs[0].Summary != got.Handoff.Summary {
		t.Fatalf("restarted handoff did not preserve exact fields: %+v", listed.Handoffs[0])
	}
	if !strings.Contains(listed.Handoffs[0].Summary, "Single-flight per token key") {
		t.Fatalf("persisted handoff summary missing recorded decision:\n%s", listed.Handoffs[0].Summary)
	}
	// Retrying op_pg_1 after restart stays strictly idempotent via the Postgres unique index.
	startsBefore := len(e.f.starts)
	retryW := todoHandoffHTTPReq(t, restarted, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
		`{"operation_id":"op_pg_1","launcher":"codex","prompt":"Continue with Postgres persistence."}`, "")
	if retryW.Code != http.StatusOK {
		t.Fatalf("restarted idempotent retry = %d %s", retryW.Code, retryW.Body.String())
	}
	retried := decodeTodoHandoffResponse(t, retryW)
	if retried.Handoff.ID != got.Handoff.ID {
		t.Fatalf("restarted retry created new handoff: %+v", retried)
	}
	if len(e.f.starts) != startsBefore {
		t.Fatalf("restarted retry started another worker: before=%d after=%d", startsBefore, len(e.f.starts))
	}
}

func TestTodoContextHandoffPostgresWriteFailureKeepsPredecessor(t *testing.T) {
	freshDatabases(t) // adds a constraint that refuses a write
	for _, path := range []string{"owner", "plan"} {
		t.Run(path, func(t *testing.T) {
			url := newMigratedDatabase(t, db.ManagerSet)
			database, err := db.Open(t.Context(), url, db.ManagerSet)
			mustDo(t, err)
			t.Cleanup(database.Close)
			e, todo, brief := setupHandoffFixture(t, database, "claude", "claude", "default", proto.Session{
				SessionID: "agent01", Status: proto.StatusWorking, State: proto.StateWorking,
			})
			var stops atomic.Int32
			e.f.beforeNodeCall(deviceSessionStop, func(context.Context, DeviceCall) error {
				stops.Add(1)
				return nil
			})
			conn, err := pgx.Connect(t.Context(), url)
			mustDo(t, err)
			defer conn.Close(context.Background())
			if _, err := conn.Exec(t.Context(), "ALTER TABLE todo_context_handoffs ADD CONSTRAINT test_reject_snapshot CHECK (false) NOT VALID"); err != nil {
				t.Fatal(err)
			}

			switch path {
			case "owner":
				response := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
					`{"operation_id":"op_write_failure","launcher":"codex"}`, "")
				if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "handoff_persist_failed") {
					t.Fatalf("handoff = %d %s", response.Code, response.Body.String())
				}
			case "plan":
				args, err := json.Marshal(map[string]any{"tasks": []map[string]any{{
					"title": "Continue the task", "prompt": "Finish the remaining verification.",
					"machine": "box", "cwd": "/code/app", "launcher": "codex", "role": "worker",
					"continues": todo.ID, "continues_why": "Switch launchers to finish verification",
				}}})
				mustDo(t, err)
				result, err := e.s.toolTaskPlan(t.Context(), "m1", args)
				mustDo(t, err)
				plan, err := e.s.startPlan(ownerStart(t.Context()), planIDRe.FindString(result), nil, false)
				mustDo(t, err)
				if !strings.Contains(plan.Tasks[0].Error, "test_reject_snapshot") {
					t.Fatalf("plan start error = %q", plan.Tasks[0].Error)
				}
			}
			if stopped, started := stops.Load(), len(startCalls(e.f)); stopped != 0 || started != 0 {
				t.Fatalf("failed snapshot write stopped %d predecessors and launched %d replacements", stopped, started)
			}
			current := todoNow(e.s, todo.ID)
			if len(current.Agents) != 1 || current.Agents[0].SessionID != "agent01" || !current.Agents[0].active() {
				t.Fatalf("failed snapshot write changed the predecessor link: %+v", current.Agents)
			}
			saved, err := database.ListTodoContextHandoffs(t.Context(), todo.ID)
			if err != nil || len(saved) != 0 {
				t.Fatalf("handoffs after rejected write = %+v, %v", saved, err)
			}
			if currentBrief, ok := e.s.briefOfTodo(todo.ID); !ok || !currentBrief.scopeRevision().Equal(brief.scopeRevision()) {
				t.Fatal("failed snapshot write changed the brief revision")
			}
		})
	}
}

// Regression tests for PR #14334 review findings on task_plan ordering and owner handoff validation/state.

func TestTodoContextHandoffPlanContinuationOrderingGuards(t *testing.T) {
	t.Run("inherit_plan_sets_readonly_and_constrains_no_mode_and_mode_launchers", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			launcher        string
			expectMode      string
			expectRefused   string
			expectNoModeKey bool
		}{
			{name: "no_mode_traex_gets_readonly_constraint", launcher: "traex", expectNoModeKey: true},
			{name: "work_agent_pi_refused_as_readonly_unsupported", launcher: "pi", expectRefused: "readonly_unsupported"},
			{name: "codex_keeps_plan_mode_and_readonly", launcher: "codex", expectMode: "plan"},
			{name: "claude_profile_keeps_plan_mode_and_readonly", launcher: "profiles-ag", expectMode: "plan"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "plan", proto.Session{
					SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
				})
				e.f.launcherList = append(e.f.launcherList,
					proto.Launcher{Name: "traex", Agent: "traex"},
					proto.Launcher{Name: "pi", Agent: "pi"},
				)
				ctx := context.Background()

				args, _ := json.Marshal(map[string]any{
					"tasks": []map[string]any{{
						"title": "Continue read-only plan on " + tc.launcher, "prompt": "Audit remaining auth paths without editing.",
						"machine": "box", "cwd": "/code/app", "launcher": tc.launcher, "role": "worker", "user_requested": true,
						"continues": todo.ID, "continues_why": "Switch launcher while preserving read-only plan mode",
					}},
				})
				planRes, err := e.s.toolTaskPlan(ctx, "m1", args)
				if tc.expectRefused != "" {
					if err == nil || !strings.Contains(err.Error(), tc.expectRefused) {
						var rerr *rpc.Error
						if err == nil || !errors.As(err, &rerr) || rerr.Code != tc.expectRefused {
							t.Fatalf("expected %s refusal, got res=%q err=%v", tc.expectRefused, planRes, err)
						}
					}
					return
				}
				if err != nil {
					t.Fatalf("toolTaskPlan: %v", err)
				}
				if !strings.Contains(planRes, "nothing has started") {
					t.Fatalf("expected owner approval card, got: %s", planRes)
				}
				planID := planIDRe.FindString(planRes)
				plan, err := e.s.loadPlan(ctx, planID)
				if err != nil {
					t.Fatalf("loadPlan: %v", err)
				}
				if !plan.Tasks[0].Readonly {
					t.Fatalf("inheriting plan left Readonly=false on planned task: %+v", plan.Tasks[0])
				}
				if plan.Tasks[0].Permission != "plan" {
					t.Fatalf("expected Permission=plan, got %q", plan.Tasks[0].Permission)
				}

				if _, err := e.s.startPlan(ownerStart(ctx), planID, nil, false); err != nil {
					t.Fatalf("startPlan: %v", err)
				}
				waitFor(t, "replacement agent linked", func() bool {
					return len(todoNow(e.s, todo.ID).Agents) == 2 && e.s.taskStarting.Load() == 0
				})

				e.f.mu.Lock()
				starts := append([]map[string]any(nil), e.f.starts...)
				e.f.mu.Unlock()
				if len(starts) != 1 {
					t.Fatalf("expected 1 start, got %d", len(starts))
				}
				sentPrompt, _ := starts[0]["prompt"].(string)
				roConstraint := prompts.RenderReadonlyTaskConstraint(answerLanguage(e.s.hello(ctx).Locale))
				if !strings.Contains(sentPrompt, roConstraint) {
					t.Fatalf("startTaskAgent skipped read-only prompt constraint:\n%s", sentPrompt)
				}
				if tc.expectNoModeKey {
					if _, hasMode := starts[0]["permission_mode"]; hasMode {
						t.Fatalf("no-mode launcher received permission_mode=%v", starts[0]["permission_mode"])
					}
				} else if starts[0]["permission_mode"] != tc.expectMode {
					t.Fatalf("permission_mode = %v, want %q", starts[0]["permission_mode"], tc.expectMode)
				}
			})
		}
	})

	t.Run("omitted_launcher_resolved_from_agent_new_is_detected_as_provider_switch", func(t *testing.T) {
		store := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
		e, todo, _ := setupHandoffFixture(t, store, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
		})
		ctx := context.Background()
		setModel(t, e.s, "agent.new", ModelBinding{Provider: "launcher.codex"})
		e.s.mainPlansWait = false

		// Escalating permission with omitted launcher must be refused.
		escArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Escalate via omitted launcher", "prompt": "Continue with bypassPermissions", "machine": "box", "cwd": "/code/app",
				"permission": "bypassPermissions", "role": "worker", "user_requested": true, "continues": todo.ID,
				"continues_why": "Continue on default launcher",
			}},
		})
		if _, err := e.s.toolTaskPlan(ctx, "m1", escArgs); err == nil || !strings.Contains(err.Error(), "cannot raise permissions") {
			t.Fatalf("expected permission escalation refusal when omitted launcher resolves to codex, got: %v", err)
		}

		// The supervisor may use the resolved launcher while preserving predecessor permission.
		okArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Continue via omitted launcher", "prompt": "Continue work", "machine": "box", "cwd": "/code/app", "role": "worker",
				"user_requested": true, "continues": todo.ID, "continues_why": "Continue on default launcher",
			}},
		})
		planRes, err := e.s.toolTaskPlan(ctx, "m1", okArgs)
		if err != nil {
			t.Fatalf("toolTaskPlan: %v", err)
		}
		if strings.Contains(planRes, "nothing has started") {
			t.Fatalf("resolved launcher continuation waited for Start: %s", planRes)
		}
		plan, err := e.s.loadPlan(ctx, planIDRe.FindString(planRes))
		if err != nil {
			t.Fatalf("loadPlan: %v", err)
		}
		if plan.Tasks[0].HandoffOperationID == "" {
			t.Fatalf("expected HandoffOperationID on resolved provider switch: %+v", plan.Tasks[0])
		}
		if plan.Tasks[0].Permission != "default" {
			t.Fatalf("expected inherited Permission=default, got %q", plan.Tasks[0].Permission)
		}
	})

	t.Run("swapped_default_launcher_on_target_machine_is_detected_as_provider_switch", func(t *testing.T) {
		store := &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}
		e, todo, _ := setupHandoffFixture(t, store, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
		})
		ctx := context.Background()
		// Machine lacks default launcher "missing-default" and claude; fitPlanTask swaps default to "codex".
		setModel(t, e.s, "agent.new", ModelBinding{Provider: "launcher.missing-default"})
		e.f.launcherList = []proto.Launcher{
			{Name: "codex", Agent: "codex"},
		}
		e.f.devices = []Device{{ID: "box", Name: "box", Online: true, Reachable: true}}
		e.s.mainPlansWait = false

		escArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Escalate via swapped launcher", "prompt": "Continue with bypassPermissions", "machine": "box", "cwd": "/code/app",
				"permission": "bypassPermissions", "role": "worker", "user_requested": true, "continues": todo.ID,
				"continues_why": "Continue on swapped launcher",
			}},
		})
		if _, err := e.s.toolTaskPlan(ctx, "m1", escArgs); err == nil || !strings.Contains(err.Error(), "cannot raise permissions") {
			t.Fatalf("expected permission escalation refusal on swapped launcher, got: %v", err)
		}

		okArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Continue via swapped launcher", "prompt": "Continue work", "machine": "box", "cwd": "/code/app", "role": "worker",
				"user_requested": true, "continues": todo.ID, "continues_why": "Continue on swapped launcher",
			}},
		})
		planRes, err := e.s.toolTaskPlan(ctx, "m1", okArgs)
		if err != nil {
			t.Fatalf("toolTaskPlan: %v", err)
		}
		if strings.Contains(planRes, "nothing has started") {
			t.Fatalf("swapped launcher continuation waited for Start: %s", planRes)
		}
		plan, err := e.s.loadPlan(ctx, planIDRe.FindString(planRes))
		if err != nil {
			t.Fatalf("loadPlan: %v", err)
		}
		if plan.Tasks[0].Launcher != "codex" || plan.Tasks[0].HandoffOperationID == "" || plan.Tasks[0].Permission != "default" {
			t.Fatalf("unexpected swapped plan task: %+v", plan.Tasks[0])
		}
	})

	t.Run("flexible_health_detour_to_other_machine_is_detected_as_provider_switch", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
		})
		ctx := context.Background()
		e.f.devices = []Device{
			{ID: "box", Name: "box", Online: true, Reachable: true, ClaudeVersion: "1.0"},
			{ID: "box2", Name: "box2", Online: true, Reachable: true, ClaudeVersion: "1.0"},
		}
		e.sessions("box2")
		reset := time.Now().Add(2 * time.Hour)
		e.s.models().RecordHealth(ctx, "box", "claude", models.HealthResult{
			Err: "You've hit your usage limit", Kind: models.ErrKindUsageLimit, ResetsAt: &reset, Source: models.HealthSourceSession,
		})
		e.s.mainPlansWait = false

		escArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Escalate via flexible detour", "prompt": "Continue with bypassPermissions", "machine": "box",
				"machine_policy": "flexible", "cwd": "/code/app", "launcher": "claude", "permission": "bypassPermissions", "role": "worker",
				"user_requested": true, "continues": todo.ID, "continues_why": "Continue on healthy machine",
			}},
		})
		if _, err := e.s.toolTaskPlan(ctx, "m1", escArgs); err == nil || !strings.Contains(err.Error(), "cannot raise permissions") {
			t.Fatalf("expected permission escalation refusal after healthyPlace detour, got: %v", err)
		}

		okArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Continue via flexible detour", "prompt": "Continue work", "machine": "box", "machine_policy": "flexible",
				"cwd": "/code/app", "launcher": "claude", "role": "worker", "user_requested": true, "continues": todo.ID,
				"continues_why": "Continue on healthy machine",
			}},
		})
		planRes, err := e.s.toolTaskPlan(ctx, "m1", okArgs)
		if err != nil {
			t.Fatalf("toolTaskPlan: %v", err)
		}
		if !strings.Contains(planRes, "nothing has started") {
			t.Fatalf("health-detoured continuation auto-started without owner approval: %s", planRes)
		}
		plan, err := e.s.loadPlan(ctx, planIDRe.FindString(planRes))
		if err != nil {
			t.Fatalf("loadPlan: %v", err)
		}
		if plan.Tasks[0].Machine != "box2" || plan.Tasks[0].HandoffOperationID == "" || plan.Tasks[0].Permission != "default" {
			t.Fatalf("unexpected detoured plan task: %+v", plan.Tasks[0])
		}
	})
}

func TestTodoContextHandoffOwnerValidationBeforeStoppingPredecessor(t *testing.T) {
	t.Run("missing_launcher_leaves_predecessor_running_and_linked", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusWorking, State: proto.StateWorking,
		})
		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_missing","launcher":"codex-typo"}`, "")
		if w.Code != http.StatusConflict {
			t.Fatalf("expected 409 for missing launcher, got %d %s", w.Code, w.Body.String())
		}
		if len(e.f.stopped) != 0 || len(e.f.starts) != 0 {
			t.Fatalf("missing launcher stopped or started agents: stops=%d starts=%d", len(e.f.stopped), len(e.f.starts))
		}
		if todoNow(e.s, todo.ID).Agents[0].ReleasedAt != nil {
			t.Fatalf("missing launcher released predecessor link")
		}
	})

	t.Run("unhealthy_launcher_leaves_predecessor_running_and_linked", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusWorking, State: proto.StateWorking,
		})
		reset := time.Now().Add(2 * time.Hour)
		e.s.models().RecordHealth(context.Background(), "box", "codex", models.HealthResult{
			Err: "You've hit your usage limit", Kind: models.ErrKindUsageLimit, ResetsAt: &reset, Source: models.HealthSourceSession,
		})
		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_unhealthy","launcher":"codex"}`, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "launcher_unhealthy") {
			t.Fatalf("expected 409 launcher_unhealthy, got %d %s", w.Code, w.Body.String())
		}
		if len(e.f.stopped) != 0 || len(e.f.starts) != 0 {
			t.Fatalf("unhealthy launcher stopped or started agents: stops=%d starts=%d", len(e.f.stopped), len(e.f.starts))
		}
		if todoNow(e.s, todo.ID).Agents[0].ReleasedAt != nil {
			t.Fatalf("unhealthy launcher released predecessor link")
		}
	})

	t.Run("incompatible_permission_or_effort_for_no_mode_launcher_leaves_predecessor_running", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusWorking, State: proto.StateWorking,
		})
		e.f.launcherList = append(e.f.launcherList,
			proto.Launcher{Name: "traex", Agent: "traex"},
			proto.Launcher{Name: "omp", Agent: "omp"},
		)
		wPerm := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_traex_perm","launcher":"traex","permission":"default"}`, "")
		if wPerm.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for traex permission mode, got %d %s", wPerm.Code, wPerm.Body.String())
		}
		wEff := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_omp_effort","launcher":"omp","effort":"high"}`, "")
		if wEff.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for omp effort, got %d %s", wEff.Code, wEff.Body.String())
		}
		if len(e.f.stopped) != 0 || len(e.f.starts) != 0 {
			t.Fatalf("incompatible modes stopped or started agents: stops=%d starts=%d", len(e.f.stopped), len(e.f.starts))
		}
		if todoNow(e.s, todo.ID).Agents[0].ReleasedAt != nil {
			t.Fatalf("incompatible modes released predecessor link")
		}
	})

	t.Run("readonly_predecessor_onto_work_agent_refused_before_stopping", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "plan", proto.Session{
			SessionID: "agent01", Status: proto.StatusWorking, State: proto.StateWorking,
		})
		e.f.launcherList = append(e.f.launcherList, proto.Launcher{Name: "pi", Agent: "pi"})
		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_pi_ro","launcher":"pi"}`, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "readonly_unsupported") {
			t.Fatalf("expected 409 readonly_unsupported, got %d %s", w.Code, w.Body.String())
		}
		if len(e.f.stopped) != 0 || len(e.f.starts) != 0 {
			t.Fatalf("readonly refusal stopped or started agents: stops=%d starts=%d", len(e.f.stopped), len(e.f.starts))
		}
		if todoNow(e.s, todo.ID).Agents[0].ReleasedAt != nil {
			t.Fatalf("readonly refusal released predecessor link")
		}
	})
}

func TestTodoContextHandoffSnapshotIsCommittedBeforeStop(t *testing.T) {
	database := taskRecoveryDatabase(t)
	e, todo, brief := setupHandoffFixture(t, database, "claude", "claude", "default", proto.Session{
		SessionID: "agent01", Status: proto.StatusWorking, State: proto.StateWorking, TurnError: "pre-stop failure",
	})
	prior, _, err := e.s.persistTodoContextHandoff(t.Context(), TodoContextHandoff{
		ID: "handoff_prior", OperationID: "op_prior", TodoID: wireids.TodoID(todo.ID), Summary: "prior handoff",
		DeliveryStatus: handoffDeliveryRejected,
	})
	mustDo(t, err)
	var seen *db.TodoContextHandoffRow
	e.f.beforeNodeCall(deviceSessionStop, func(ctx context.Context, call DeviceCall) error {
		var readErr error
		seen, readErr = database.GetTodoContextHandoffByOperation(ctx, todo.ID, "op_before_stop")
		if readErr != nil {
			return readErr
		}
		e.sessions(call.Device, proto.Session{
			MachineID: call.Device, SessionID: "agent01", Cwd: "/code/app", Agent: "claude", Launcher: "claude", PermissionMode: "default",
			Status: proto.StatusDone, State: proto.StateIdle, TurnError: "post-stop failure",
		})
		return nil
	})

	response := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
		`{"operation_id":"op_before_stop","launcher":"codex"}`, "")
	if response.Code != http.StatusOK {
		t.Fatalf("handoff = %d %s", response.Code, response.Body.String())
	}
	result := decodeTodoHandoffResponse(t, response)
	if seen == nil || seen.ID != string(result.Handoff.ID) || seen.DeliveryStatus != handoffDeliveryPending ||
		seen.BriefRevision != handoffBriefRevision(&brief) || seen.SupersedesID != string(prior.ID) ||
		seen.Summary != result.Handoff.Summary || !strings.Contains(seen.Summary, "pre-stop failure") ||
		strings.Contains(seen.Summary, "post-stop failure") {
		t.Fatalf("snapshot visible at stop = %+v", seen)
	}
	if starts := startCalls(e.f); len(starts) != 1 || starts[0]["op_id"] != seen.ID {
		t.Fatalf("standard launch did not use the committed handoff identity: %+v", starts)
	}
}

func TestTodoContextHandoffReviewRegressions(t *testing.T) {
	t.Run("agents_switch_refuses_and_drops_unresolved_approval", func(t *testing.T) {
		ft, _ := switchRig(t)
		pendingRow := agentRow("s1wait0002", "sub", proto.StatusBlocked)
		pendingRow.PendingInteractions = 1
		ft.sessions("mac", pendingRow)

		// switchPlan refuses immediately instead of queueing.
		refused, why := ft.s.agentSwitch().SwitchPlanForTest(context.Background(), Device{ID: "mac", Name: "Mac", Reachable: true}, pendingRow, "work")
		if !refused || !strings.Contains(why, "unresolved approval") {
			t.Fatalf("agents_switch plan = refused %v (%s), want refused for unresolved approval", refused, why)
		}

		// A queued switch whose session later gains an unresolved approval is dropped by runSwitchQueue.
		k := ft.s.switchQ.PutQueuedForTest("mac", "s1wait0002", "sub", "work", time.Now().UTC())

		ft.s.agentSwitch().RunQueueForTest(context.Background(), "mac")
		_, items, _, _ := ft.s.switchQ.QueueStateForTest()
		_, stillQueued := items[k]
		if stillQueued {
			t.Fatal("runSwitchQueue kept a queued switch after session gained an unresolved approval")
		}
	})

	t.Run("empty_predecessor_permission_fails_closed_and_recovers_plan_readonly", func(t *testing.T) {
		// 1) Empty live PermissionMode without plan permission fails closed against bypassPermissions.
		e, todo, _ := setupHandoffFixture(t, nil, "codex", "codex", "", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle, PermissionMode: "",
		})
		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_empty_perm_esc","launcher":"claude","permission":"bypassPermissions"}`, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "permission_escalation") {
			t.Fatalf("empty live permission allowed escalation: %d %s", w.Code, w.Body.String())
		}

		// 2) Readonly plan predecessor with empty live PermissionMode recovers "plan" from current plan assignment.
		ctx := context.Background()
		e2, todo2, _ := setupHandoffFixture(t, nil, "codex", "codex", "", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle, PermissionMode: "",
		})
		roPlan := &TaskPlan{
			ID: "plan_ro_1", Conversation: todo2.Origin, State: "started",
			Tasks: []PlanTask{{
				Title: todo2.Title, Machine: "box", Cwd: "/code/app", Launcher: "codex", Readonly: true, Permission: "plan",
				TodoID: todo2.ID,
			}},
		}
		mustDo(t, e2.s.savePlan(ctx, roPlan))
		e2.s.todos.mu.Lock()
		e2.s.todos.todos[todo2.ID].PlanID = roPlan.ID
		e2.s.todos.mu.Unlock()
		todo2 = todoNow(e2.s, todo2.ID)

		w2 := todoHandoffHTTPReq(t, e2.s, "POST", "/api/v1/todos/"+todo2.ID+"/handoff",
			`{"operation_id":"op_ro_plan_esc","launcher":"claude","permission":"default"}`, "")
		if w2.Code != http.StatusConflict || !strings.Contains(w2.Body.String(), "permission_escalation") {
			t.Fatalf("readonly plan predecessor with empty live PermissionMode allowed default escalation: %d %s", w2.Code, w2.Body.String())
		}
	})

	t.Run("target_start_rejected_does_not_release_predecessor_or_advance_supervision_round", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
		})
		e.s.supervise.mu.Lock()
		roundBefore := e.s.supervise.roundEpochs[todo.ID]
		e.s.supervise.mu.Unlock()
		e.f.failStart = &rpc.Error{Code: proto.CodeLauncherMissing, Message: "launcher codex is missing"}

		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_reject_keep_link","launcher":"codex"}`, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "target_start_rejected") {
			t.Fatalf("expected 409 target_start_rejected, got %d %s", w.Code, w.Body.String())
		}
		cur := todoNow(e.s, todo.ID)
		if len(cur.Agents) == 0 || cur.Agents[0].ReleasedAt != nil {
			t.Fatalf("target_start_rejected released predecessor link (orphaning to-do): %+v", cur.Agents)
		}
		e.s.supervise.mu.Lock()
		roundAfter := e.s.supervise.roundEpochs[todo.ID]
		e.s.supervise.mu.Unlock()
		if roundAfter != roundBefore {
			t.Fatalf("target_start_rejected bumped supervision round from %d to %d", roundBefore, roundAfter)
		}
	})

	t.Run("delivery_record_error_returns_503_with_saved_handoff", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
		})
		fs := newFailingHandoffStore(e.s.store(), errors.New("db write failed"), nil)
		e.s.setStore(func() Store { return fs })
		e.f.failStart = &rpc.Error{Code: proto.CodeLauncherMissing, Message: "launcher codex is missing"}

		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_rec_fail","launcher":"codex"}`, "")
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "handoff_delivery_record_failed") {
			t.Fatalf("expected 503 handoff_delivery_record_failed, got %d %s", w.Code, w.Body.String())
		}
		resp := decodeTodoHandoffResponse(t, w)
		if resp.Handoff.ID == "" {
			t.Fatalf("expected non-empty saved handoff in 503 response, got %s", w.Body.String())
		}
	})

	t.Run("link_failure_after_start_returns_503_and_records_delivery_unknown", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
		})
		fs := newFailingHandoffStore(e.s.store(), nil, errors.New("link write failed"))
		e.s.setStore(func() Store { return fs })

		w := todoHandoffHTTPReq(t, e.s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
			`{"operation_id":"op_link_fail","launcher":"codex"}`, "")
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "link_failed") {
			t.Fatalf("expected 503 link_failed, got %d %s", w.Code, w.Body.String())
		}
		if fs.linkAttempts < 2 {
			t.Fatalf("linkAttempts = %d, want retry (>=2)", fs.linkAttempts)
		}
		resp := decodeTodoHandoffResponse(t, w)
		if resp.Handoff.DeliveryStatus != handoffDeliveryUnknown {
			t.Fatalf("delivery_status = %q, want %q on link failure", resp.Handoff.DeliveryStatus, handoffDeliveryUnknown)
		}
	})
}

func TestTodoContextHandoffSameEngineCrossMachineAutoStart(t *testing.T) {
	t.Run("main_chat_explicit_same_engine_cross_machine_auto_starts_with_auditable_handoff", func(t *testing.T) {
		e, todo, brief := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
		})
		ctx := context.Background()
		e.f.devices = []Device{
			{ID: "box", Name: "box", Online: true, Reachable: true, ClaudeVersion: "1.0"},
			{ID: "box2", Name: "box2", Online: true, Reachable: true, ClaudeVersion: "1.0"},
		}
		e.sessions("box2")
		e.s.mainPlansWait = false

		args, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Continue on box2 with same launcher", "prompt": "Finish auth refresh test on box2.", "machine": "box2",
				"cwd": "/code/app", "launcher": "claude", "role": "worker", "user_requested": false, "continues": todo.ID,
				"continues_why": "Move task to idle owned machine on same engine",
			}},
		})
		planRes, err := e.s.toolTaskPlan(ctx, "m1", args)
		if err != nil {
			t.Fatalf("toolTaskPlan: %v", err)
		}
		if strings.Contains(planRes, "nothing has started") {
			t.Fatalf("expected same-engine cross-machine continuation from main to auto-start, got: %s", planRes)
		}
		waitFor(t, "replacement agent linked on box2", func() bool {
			return len(todoNow(e.s, todo.ID).Agents) == 2 && e.s.taskStarting.Load() == 0
		})

		gotTodo := todoNow(e.s, todo.ID)
		if gotTodo.Agents[0].ReleasedAt == nil {
			t.Fatalf("predecessor was not released: %+v", gotTodo.Agents[0])
		}
		if gotTodo.Agents[1].MachineID != "box2" {
			t.Fatalf("replacement landed on %q, want box2", gotTodo.Agents[1].MachineID)
		}
		if keptBrief, ok := e.s.briefOfTodo(todo.ID); !ok || keptBrief.ID != brief.ID {
			t.Fatalf("brief not preserved: %+v", keptBrief)
		}
		h := e.s.latestTodoContextHandoff(ctx, todo.ID)
		if h == nil || h.SourceMachine != "box" || h.TargetMachine != "box2" || h.TargetLauncher != "claude" {
			t.Fatalf("expected persisted auditable handoff box->box2, got: %+v", h)
		}
		plan, err := e.s.loadPlan(ctx, planIDRe.FindString(planRes))
		if err != nil {
			t.Fatalf("loadPlan: %v", err)
		}
		if plan.Tasks[0].HandoffOperationID == "" || plan.Tasks[0].HandoffID == "" || plan.Tasks[0].Permission != "default" {
			t.Fatalf("expected handoff provenance and preserved default permission, got: %+v", plan.Tasks[0])
		}
	})

	t.Run("direction_leader_explicit_same_engine_cross_machine_auto_starts", func(t *testing.T) {
		e, _, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
		})
		ctx := context.Background()
		e.f.devices = []Device{
			{ID: "box", Name: "box", Online: true, Reachable: true, ClaudeVersion: "1.0"},
			{ID: "box2", Name: "box2", Online: true, Reachable: true, ClaudeVersion: "1.0"},
		}
		e.sessions("box2")
		setSettings(t, e.s, func(v *Settings) { v.Leaders = []string{"lead1"} })
		e.sessions("box",
			proto.Session{SessionID: "m1", Title: "Main", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "lead1", Title: "Direction Lead", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "agent02", MachineID: "box", Cwd: "/code/app", Agent: "claude", Launcher: "claude", PermissionMode: "default", Status: proto.StatusIdle, State: proto.StateIdle},
		)
		leadTodo, err := e.s.createTaskTodo(ctx, "Leader task", "Work.", "lead1", "", "")
		mustDo(t, err)
		if _, err := e.s.putTaskBrief(ctx, briefRecord{
			StartedBy: briefByOwner, Conversation: "lead1", Goal: "Finish work", DoneWhen: []string{"tests pass"},
		}, leadTodo.ID); err != nil {
			t.Fatal(err)
		}
		mustDo(t, e.s.linkTodoAgent(ctx, leadTodo.ID, "box", "agent02", leadTodo.Title, "/code/app", "claude"))

		args, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Leader continues on box2", "prompt": "Continue on box2.", "machine": "box2", "cwd": "/code/app",
				"launcher": "claude", "role": "worker", "user_requested": false, "continues": leadTodo.ID,
				"continues_why": "Move task to healthy box2",
			}},
		})
		planRes, err := e.s.toolTaskPlan(ctx, "lead1", args)
		if err != nil {
			t.Fatalf("toolTaskPlan: %v", err)
		}
		if strings.Contains(planRes, "nothing has started") {
			t.Fatalf("expected direction leader same-engine cross-machine continuation to auto-start, got: %s", planRes)
		}
		waitFor(t, "leader replacement linked on box2", func() bool {
			return len(todoNow(e.s, leadTodo.ID).Agents) == 2 && e.s.taskStarting.Load() == 0
		})
		if h := e.s.latestTodoContextHandoff(ctx, leadTodo.ID); h == nil || h.TargetMachine != "box2" {
			t.Fatalf("expected auditable handoff recorded for leader continuation, got: %+v", h)
		}
	})

	t.Run("safety_invariants_and_provider_authority_on_cross_machine_continuation", func(t *testing.T) {
		e, todo, _ := setupHandoffFixture(t, nil, "claude", "claude", "default", proto.Session{
			SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
		})
		ctx := context.Background()
		e.f.devices = []Device{
			{ID: "box", Name: "box", Online: true, Reachable: true, ClaudeVersion: "1.0"},
			{ID: "box2", Name: "box2", Online: true, Reachable: true, ClaudeVersion: "1.0"},
		}
		e.sessions("box2")
		e.s.mainPlansWait = false

		// 1) Permission escalation on same-engine cross-machine move is still refused fail-closed.
		escArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Escalate across machines", "prompt": "Continue with bypassPermissions", "machine": "box2", "cwd": "/code/app",
				"launcher": "claude", "permission": "bypassPermissions", "role": "worker", "user_requested": true, "continues": todo.ID,
				"continues_why": "Try to raise permission on box2",
			}},
		})
		if _, err := e.s.toolTaskPlan(ctx, "m1", escArgs); err == nil || !strings.Contains(err.Error(), "cannot raise permissions") {
			t.Fatalf("expected permission escalation refusal, got: %v", err)
		}

		// 2) owner_step still requires explicit owner Start card even for same-engine cross-machine move.
		ownerStepArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Outward step on box2", "prompt": "Publish update", "machine": "box2", "cwd": "/code/app", "launcher": "claude",
				"owner_step": "outward", "role": "worker", "user_requested": true, "continues": todo.ID,
				"continues_why": "Continue with outward owner_step",
			}},
		})
		ownerRes, err := e.s.toolTaskPlan(ctx, "m1", ownerStepArgs)
		if err != nil {
			t.Fatalf("toolTaskPlan owner_step: %v", err)
		}
		if !strings.Contains(ownerRes, "nothing has started") {
			t.Fatalf("owner_step continuation auto-started: %s", ownerRes)
		}

		// 3) Cross-machine AND cross-provider choice is also within the main supervisor's authority.
		crossProvArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Switch to codex on box2", "prompt": "Continue with codex", "machine": "box2", "cwd": "/code/app",
				"launcher": "codex", "role": "worker", "user_requested": true, "continues": todo.ID,
				"continues_why": "Switch engine and machine",
			}},
		})
		crossRes, err := e.s.toolTaskPlan(ctx, "m1", crossProvArgs)
		if err != nil {
			t.Fatalf("toolTaskPlan cross-provider: %v", err)
		}
		if strings.Contains(crossRes, "nothing has started") {
			t.Fatalf("authorized provider continuation waited for Start: %s", crossRes)
		}

		waitFor(t, "cross-provider replacement linked", func() bool {
			return len(todoNow(e.s, todo.ID).Agents) == 2 && e.s.taskStarting.Load() == 0
		})

		// 4) Non-orchestrator (ordinary conversation) moving across machines on same launcher still waits for Start.
		e.sessions("box",
			proto.Session{SessionID: "m1", Title: "Main", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "ord1", Title: "Ordinary", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "agent01", MachineID: "box", Cwd: "/code/app", Agent: "claude", Launcher: "claude", PermissionMode: "default", Status: proto.StatusIdle, State: proto.StateIdle},
		)
		ordTodo, err := e.s.createTaskTodo(ctx, "Ordinary task", "Work.", "ord1", "", "")
		mustDo(t, err)
		if _, err := e.s.putTaskBrief(ctx, briefRecord{
			StartedBy: briefByOwner, Conversation: "ord1", Goal: "Do work", DoneWhen: []string{"done"},
		}, ordTodo.ID); err != nil {
			t.Fatal(err)
		}
		mustDo(t, e.s.linkTodoAgent(ctx, ordTodo.ID, "box", "agent01", ordTodo.Title, "/code/app", "claude"))
		ordArgs, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{{
				"title": "Ordinary moves to box2", "prompt": "Continue on box2", "machine": "box2", "cwd": "/code/app",
				"launcher": "claude", "role": "worker", "user_requested": true, "continues": ordTodo.ID, "continues_why": "Move to box2",
			}},
		})
		ordRes, err := e.s.toolTaskPlan(ctx, "ord1", ordArgs)
		if err != nil {
			t.Fatalf("toolTaskPlan ordinary: %v", err)
		}
		if !strings.Contains(ordRes, "nothing has started") {
			t.Fatalf("ordinary conversation cross-machine continuation auto-started: %s", ordRes)
		}
	})
}

// Launcher selection belongs to the supervisor's existing dispatch authority. These are the three
// observed switch shapes, including provenance-only user_requested and a read-only retry. No new
// owner permission, duplicate to-do or unaudited handoff may result from that choice.
func TestTodoContextHandoffAuthorizedLauncherSwitches(t *testing.T) {
	for _, tc := range []struct {
		name     string
		source   string
		agent    string
		target   string
		readonly bool
		mixed    bool
	}{
		{name: "gateway_to_agy", source: "gateway-claude", agent: "claude", target: "agy"},
		{name: "codex_gateway_to_agy", source: "gateway-codex", agent: "codex", target: "agy"},
		{name: "agy_to_claude", source: "agy", agent: "agy", target: "claude"},
		{name: "readonly_plan_retry", source: "gateway-claude", agent: "claude", target: "agy", readonly: true},
		{name: "mixed_new_and_continuations", source: "gateway-claude", agent: "claude", target: "agy", mixed: true},
	} {
		for _, leader := range []bool{false, true} {
			for _, requested := range []bool{false, true} {
				name := tc.name
				if leader {
					name += "/leader"
				} else {
					name += "/main"
				}
				if requested {
					name += "/user_requested"
				}
				t.Run(name, func(t *testing.T) {
					e, todo, brief := setupHandoffFixture(t, nil, tc.source, tc.agent, "bypassPermissions", proto.Session{
						SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
					})
					e.s.mainPlansWait = false
					if leader {
						setSettings(t, e.s, func(v *Settings) { v.Main, v.Leaders = "other-main", []string{"m1"} })
					}
					e.f.launcherList = append(e.f.launcherList,
						proto.Launcher{Name: "gateway-claude", Agent: "claude"},
						proto.Launcher{Name: "gateway-codex", Agent: "codex"},
						proto.Launcher{Name: "agy", Agent: "agy", Source: proto.HostAgy},
					)
					ctx := context.Background()
					continued := map[string]any{
						"title": "Continue the refresh fix", "prompt": "Finish the regression test.",
						"machine": "box", "cwd": "/code/app", "launcher": tc.target,
						"continues": todo.ID, "continues_why": "Use an available launcher", "user_requested": requested, "role": "worker",
					}
					if tc.readonly {
						continued["readonly"], continued["permission"] = true, "plan"
					}
					tasks := []map[string]any{continued}
					wantTodos := 1
					if tc.mixed {
						second, err := e.s.createTaskTodo(ctx, "Check refresh diagnostics", "Inspect diagnostics.", "m1", "", "")
						mustDo(t, err)
						if _, err := e.s.putTaskBrief(ctx, briefRecord{StartedBy: briefByOwner, Conversation: "m1", Goal: "Inspect diagnostics", DoneWhen: []string{"diagnosis recorded"}}, second.ID); err != nil {
							t.Fatal(err)
						}
						mustDo(t, e.s.linkTodoAgent(ctx, second.ID, "box", "agent02", second.Title, "/code/diagnostics", "codex"))
						e.sessions("box",
							proto.Session{SessionID: "agent01", MachineID: "box", Cwd: "/code/app", Launcher: tc.source, Agent: tc.agent, PermissionMode: "bypassPermissions", Status: proto.StatusIdle, State: proto.StateIdle},
							proto.Session{SessionID: "agent02", MachineID: "box", Cwd: "/code/diagnostics", Launcher: "gateway-codex", Agent: "codex", PermissionMode: "default", Status: proto.StatusIdle, State: proto.StateIdle},
						)
						tasks = append(tasks, map[string]any{
							"title": second.Title, "prompt": "Continue diagnostics.", "machine": "box", "cwd": "/code/diagnostics",
							"launcher": "agy", "continues": second.ID, "continues_why": "Use an available launcher", "role": "worker",
						}, map[string]any{
							"title": "Independent verification", "prompt": "Verify refresh behavior.", "goal": "Verify refresh behavior",
							"done_when": []string{"verification recorded"}, "machine": "box", "cwd": "/code/verification", "launcher": "claude", "role": "worker",
						})
						wantTodos = 3
					}
					raw, err := json.Marshal(map[string]any{"tasks": tasks})
					mustDo(t, err)
					res, err := e.s.toolTaskPlan(ctx, "m1", raw)
					if tc.readonly && tc.target == "agy" {
						assertReadonlyUnsupported(t, err)
						if starts := e.f.started(); len(starts) != 0 {
							t.Fatalf("read-only-refused agy retry started %d agent(s)", len(starts))
						}
						return
					}
					if err != nil || !strings.Contains(res, "without asking") {
						t.Fatalf("authorized switch did not auto-start: %s %v", res, err)
					}
					planID := planIDRe.FindString(res)
					waitFor(t, "authorized plan dispatched", func() bool {
						return len(todoNow(e.s, todo.ID).Agents) == 2 && e.s.taskStarting.Load() == 0
					})
					plan, err := e.s.loadPlan(ctx, planID)
					if err != nil || plan.State != planStarted {
						t.Fatalf("plan not started: %+v %v", plan, err)
					}
					for _, task := range plan.Tasks {
						if task.Error != "" {
							t.Fatalf("dispatch failed: %+v", task)
						}
						if task.Continues == "" {
							continue
						}
						h := e.s.latestTodoContextHandoff(ctx, task.TodoID)
						if task.TodoID != task.Continues || h == nil || string(h.ID) != task.HandoffID || string(h.OperationID) != task.HandoffOperationID || h.DeliveryStatus != handoffDeliveryAccepted || len(h.SourceRanges) == 0 || h.DiffRef == nil {
							t.Fatalf("continuation audit broken: task=%+v handoff=%+v", task, h)
						}
					}
					if tc.readonly && (!plan.Tasks[0].Readonly || plan.Tasks[0].Permission != "plan") {
						t.Fatalf("read-only retry lost its constraint: %+v", plan.Tasks[0])
					}
					if kept, ok := e.s.briefOfTodo(todo.ID); !ok || kept.ID != brief.ID {
						t.Fatalf("brief lost: %+v", kept)
					}
					// Retrying the same plan must not create another todo, replacement or audit record.
					if _, err := e.s.startPlan(ctx, planID, nil, false); !errors.Is(err, errPlanNotOpen) {
						t.Fatalf("repeated start must reject the closed plan: %v", err)
					}
					if todoCount(e.s) != wantTodos || len(taskStartMachines(e.f)) != len(tasks) || len(todoNow(e.s, todo.ID).Agents) != 2 {
						t.Fatalf("duplicate dispatch: todos=%d starts=%v", todoCount(e.s), taskStartMachines(e.f))
					}
					if handoffs, err := e.s.listTodoContextHandoffs(ctx, todo.ID); err != nil || len(handoffs) != 1 {
						t.Fatalf("duplicate audit: %+v %v", handoffs, err)
					}
					for _, push := range e.f.pushed() {
						if push.CardID == planID {
							t.Fatalf("authorized continuation produced owner push: %+v", push)
						}
					}
					if c := cardsToday(t, e.s)[cardPlanWaiting]; c.N != 0 {
						t.Fatalf("category-zero plan was emitted: %+v", c)
					}
				})
			}
		}
	}
}

func TestTodoContextHandoffPostgresColdBrief(t *testing.T) {
	for _, path := range []string{"owner", "plan"} {
		t.Run(path, func(t *testing.T) {
			ctx := t.Context()
			st := taskRecoveryDatabase(t)
			e, todo, _ := setupHandoffFixture(t, st, "claude", "claude", "default", proto.Session{
				SessionID: "agent01", Status: proto.StatusDone, State: proto.StateIdle,
			})
			old := time.Now().UTC().Add(-8 * 24 * time.Hour)
			mustDo(t, st.UnlinkTaskBriefTodo(ctx, todo.ID))
			_, err := st.UpdateTodo(ctx, todo.ID, nil, nil, new(true), old)
			mustDo(t, err)
			const criterion = "verify the result"
			mustDo(t, st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
				TodoID: todo.ID, Supervisor: "m1", DoneWhen: []string{criterion}, ExpectMinutes: 45, UpdatedAt: old,
			}))
			s := newServiceOn(t, e.f, st)
			mustDo(t, s.ensureTodosLoaded(ctx))
			if _, ok := s.briefOfTodo(todo.ID); ok || todoNow(s, todo.ID).Notes != "" {
				t.Fatal("expected a cold predecessor without a brief")
			}
			if path == "owner" {
				w := todoHandoffHTTPReq(t, s, "POST", "/api/v1/todos/"+todo.ID+"/handoff",
					`{"operation_id":"op_cold","launcher":"codex","prompt":"Continue verification."}`, "")
				if w.Code != http.StatusOK {
					t.Fatalf("handoff = %d %s", w.Code, w.Body.String())
				}
			} else {
				tasks := []PlanTask{{Continues: todo.ID}}
				mustDo(t, s.planBriefs(ctx, "server", "m1", tasks))
				if len(tasks[0].DoneWhen) != 1 || tasks[0].DoneWhen[0] != criterion {
					t.Fatalf("lost continuation criteria: %v", tasks[0].DoneWhen)
				}
			}
			restarted := newServiceOn(t, e.f, st)
			mustDo(t, restarted.ensureTodosLoaded(ctx))
			b, ok := restarted.briefOfTodo(todo.ID)
			if !ok || !b.Reconstructed || b.Handover != todo.Notes || b.ExpectMinutes != 45 || len(b.DoneWhen) != 1 || b.DoneWhen[0] != criterion {
				t.Fatalf("incomplete reconstruction: %+v", b)
			}
		})
	}
}
