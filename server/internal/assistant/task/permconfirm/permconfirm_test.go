package permconfirm_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/jsonsubset"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupportsConfirmedMode(t *testing.T) {
	for _, tc := range []struct {
		agent, host, source string
		autoAccept          bool
		mode                string
		want                bool
	}{
		{"agy", "", "zshrc", false, "auto", false},
		{"codex", "", "zshrc", false, "auto", false},
		{"claude", proto.EnginePaseo, "zshrc", false, "auto", false},
		{"claude", "", "zshrc", false, "auto", true},
		{"claude", "", "zshrc", true, "auto", false},
		{"codex", "", "zshrc", false, proto.ModeBypass, true},
		{"agy", proto.HostAgy, "zshrc", false, proto.ModeBypass, true},
		// A resolved launch names the Antigravity companion "companion" (launchadapt), with its own launcher (source agy).
		{"agy", "companion", "agy", false, proto.ModeBypass, true},
		{"agy", "companion", "agy", false, proto.ModeDefault, true}, // the companion applies it (runtime.js)
		{"agy", "companion", "agy", false, "auto", false},
		{"agy", proto.EngineHerdr, "agy", false, proto.ModeBypass, false},
	} {
		launch := assistantwire.ResolvedLaunchWire{LegacyLauncher: tc.agent, Host: tc.host}
		fit := models.StartAgent{Agent: tc.agent, Snapshot: tc.agent, Source: tc.source, AutoAccept: tc.autoAccept}
		if got := permconfirm.SupportsConfirmedMode("", launch, fit, tc.mode); got != tc.want {
			t.Fatalf("SupportsConfirmedMode(%+v) = %v, want %v", tc, got, tc.want)
		}
	}
}

// A plan task for the Antigravity companion with Full access can start: the preview offers bypass and reports no
// reason, as for any launch the policy supports. The companion applies the mode it is passed (runtime.js), so the
// owner may also pick Ask per request or Accept edits on the card, but not Auto.
func TestEvaluateResolvedPermissionAntigravityCompanionFullAccess(t *testing.T) {
	r := assistantwire.ResolvedLaunchWire{Runtime: "agy", Host: "companion", LegacyMode: proto.ModeBypass}
	fit := models.StartAgent{Agent: "agy", Snapshot: "agy", Source: "agy"}
	var p assistantwire.TaskPermissionPreview
	permconfirm.EvaluateResolvedPermission(&p, "box", "", r, fit, false, false, false, proto.ModeBypass, "", "", "", "", "", nil,
		func() string { return "" }, func() bool { return false })
	if p.Reason != "" || p.Effective != proto.ModeBypass || !slices.Equal(p.AllowedModes, []string{proto.ModeDefault, "acceptEdits", proto.ModeBypass}) {
		t.Fatalf("companion Full access preview = %+v, want effective %q among the companion's modes and no reason", p, proto.ModeBypass)
	}
}

func TestValidateExecutionGrantAndStart(t *testing.T) {
	grant := db.TodoDecisionRow{
		ID:                 "dec_1",
		ExecutionMode:      proto.ModeDefault,
		ExecutionWorkspace: "/code/app",
		ExecutionRole:      "dev",
		ExecutionAgent:     "claude",
		ExecutionLauncher:  "claude",
		ExecutionHost:      "herdr",
	}
	if err := permconfirm.ValidateExecutionGrant(grant, "claude", "herdr", "different", "/code/app", "/code/app", true, true, "", "", false, false, ""); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("changed role accepted: %v", err)
	}
	if err := permconfirm.ValidateExecutionGrant(grant, "claude", "herdr", "dev", "/code/app", "/code/app", true, true, proto.ModeDefault, "", false, false, ""); err != nil {
		t.Fatalf("matching grant refused: %v", err)
	}
	launch := assistantwire.ResolvedLaunchWire{Preset: "dev", LegacyLauncher: "claude", Host: "herdr", LegacyMode: proto.ModeDefault}
	fit := models.StartAgent{Agent: "claude", Snapshot: "claude", Source: "zshrc"}
	if err := permconfirm.ValidateExecutionStart(false, proto.ModeDefault, "box", "herdr", "box", "dec_1", launch, fit, grant, true); err != nil {
		t.Fatalf("matching execution start refused: %v", err)
	}
	if err := permconfirm.ValidateExecutionStart(false, proto.ModeBypass, "box", "herdr", "box", "dec_1", launch, fit, grant, true); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("mismatched mode accepted: %v", err)
	}
}

func TestValidateTaskPermissionStart(t *testing.T) {
	r := assistantwire.ResolvedLaunchWire{Preset: "dev", LegacyLauncher: "claude", LegacyMode: proto.ModeBypass}
	fit := models.StartAgent{Agent: "claude", Snapshot: "claude", Source: "zshrc"}
	p := assistantwire.TaskPermissionPreview{Effective: proto.ModeBypass, AllowedModes: []string{proto.ModeBypass}, Workspace: "/code/app", Revision: "v1"}
	permconfirm.FillTarget(&p, "box", "", r, fit)
	if err := permconfirm.ValidateTaskPermissionStart(&p, false, proto.ModeBypass, "", "box", "", "/code/app", "", r, fit); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*assistantwire.ResolvedLaunchWire){
		func(r *assistantwire.ResolvedLaunchWire) { r.LegacyMode = proto.ModeDefault },
		func(r *assistantwire.ResolvedLaunchWire) { r.Preset = "different" },
		func(r *assistantwire.ResolvedLaunchWire) { r.Host = proto.EnginePaseo },
	} {
		other := r
		change(&other)
		if err := permconfirm.ValidateTaskPermissionStart(&p, false, proto.ModeBypass, "", "box", "", "/code/app", "", other, fit); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			t.Fatalf("drift accepted: %+v", other)
		}
	}
}

func TestBuildExecutionOfferAndBlockDependents(t *testing.T) {
	preview := assistantwire.TaskPermissionPreview{
		Effective: proto.ModeBypass, Source: "agent", RoleLabel: "Dev", RoleHandle: "dev",
		Machine: "box", Launcher: "claude", Agent: "claude", Workspace: "/code/app",
		AllowedModes: []string{proto.ModeDefault, proto.ModeBypass}, Revision: "rev1",
	}
	offer := permconfirm.BuildExecutionOffer(preview, "sess1", time.Unix(100, 0).UTC(), "scope1")
	if offer.RoleLabel != "Dev" || offer.RoleHandle != "dev" || offer.Revision == "" {
		t.Fatalf("unexpected offer: %+v", offer)
	}

	previews := []assistantwire.TaskPermissionPreview{
		{Revision: "a"},
		{Revision: "b"},
		{Revision: "c", Reason: "readonly"},
		{},
	}
	afters := [][]string{{}, {"todo_c"}, {}, {}}
	partOfs := []string{"todo_b", "", "", ""}
	reserved := []string{"todo_a", "todo_b", "todo_c", ""}
	reuse := []string{"", "", "", ""}
	ready, blocked := permconfirm.BlockDependents(previews, afters, partOfs, reserved, reuse)
	if ready != 0 || blocked != 3 || previews[0].Reason != "blocked_dependency" || previews[1].Reason != "blocked_dependency" {
		t.Fatalf("ready=%d blocked=%d previews=%+v", ready, blocked, previews)
	}
}

func TestHandleStartGuards(t *testing.T) {
	lang := func(*http.Request) i18n.Lang { return i18n.Lang("en") }
	owner := func(ctx context.Context) context.Context { return ctx }
	writeErr := func(w http.ResponseWriter, _ *http.Request, err error) {
		http.Error(w, err.Error(), http.StatusBadRequest)
	}

	// Read-only role -> 403
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(`{}`))
	permconfirm.HandleStart[struct{}](w, r, true, func(*http.Request) bool { return false }, owner, lang, nil, writeErr)
	if w.Code != http.StatusForbidden {
		t.Fatalf("readonly = %d, want 403", w.Code)
	}

	// Missing preview on reviewed start -> 409 permission_preview_required
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(`{}`))
	permconfirm.HandleStart[struct{}](w, r, true, func(*http.Request) bool { return true }, owner, lang, nil, writeErr)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "permission_preview_required") {
		t.Fatalf("missing preview = %d %s", w.Code, w.Body.String())
	}

	// Conflict review -> 409 permission_preview_changed with counts
	w = httptest.NewRecorder()
	body, _ := json.Marshal(map[string]any{"permissions": []assistantwire.TaskPermissionPreview{{Revision: "old"}}})
	r = httptest.NewRequest(http.MethodPost, "/start", strings.NewReader(string(body)))
	permconfirm.HandleStart[struct{}](w, r, true, func(*http.Request) bool { return true }, owner, lang,
		func(context.Context, string, []struct{}, bool, []int, []int, []assistantwire.TaskPermissionPreview, bool) (any, error) {
			return nil, permconfirm.CheckConfirmedReview(
				[]assistantwire.TaskPermissionPreview{{Revision: "old"}},
				[]assistantwire.TaskPermissionPreview{{Revision: "new", Reason: "unsupported"}},
				0, 1, false,
			)
		}, writeErr)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "permission_preview_changed") || !strings.Contains(w.Body.String(), `"blocked_count":1`) {
		t.Fatalf("conflict = %d %s", w.Code, w.Body.String())
	}
}

func TestContinuationHelpersAndRetrySave(t *testing.T) {
	linked := time.Unix(100, 0).UTC()
	asked := linked.Add(10 * time.Second)
	decided := asked.Add(5 * time.Second)
	scopeAt := decided.Add(5 * time.Second)
	rows := []db.TodoDecisionRow{{
		ID: "dec1", TodoID: "t1", GrantsExecute: true, Source: db.DecisionCard,
		SourceMachine: "box", SourceSession: "s1", SourceMessage: "ask:decision:" + asked.Format(time.RFC3339Nano),
		CreatedAt: decided, ExecutionMode: proto.ModeDefault,
	}}
	if got, ok := permconfirm.FindContinuationDecision(rows, "t1", "dec1", "box", "s1", "ask:decision:", linked, scopeAt); !ok || got.ID != "dec1" {
		t.Fatalf("FindContinuationDecision = %+v, %v", got, ok)
	}
	if !permconfirm.ContinuationPermissionAllowed("plan", proto.ModeDefault, true, false, false, "box", "box", true, rows[0]) {
		t.Fatal("approved continuation refused")
	}
	if permconfirm.ContinuationPermissionAllowed("plan", proto.ModeBypass, true, false, false, "box", "box", true, rows[0]) {
		t.Fatal("escalated continuation allowed")
	}
	attempts := 0
	saved, err := permconfirm.RetrySavePlan(3, func() (bool, error) {
		attempts++
		return attempts == 2, nil
	})
	if err != nil || !saved || attempts != 2 {
		t.Fatalf("RetrySavePlan = %v %v %d", saved, err, attempts)
	}
}

func TestResumedUnchanged(t *testing.T) {
	encode := func(tasks []string) json.RawMessage { raw, _ := json.Marshal(tasks); return raw }
	reviewed, excluded := []string{"started", "deferred"}, map[int]bool{0: true}
	if !permconfirm.ResumedUnchanged([]string{"started and running", "deferred"}, reviewed, excluded, encode) {
		t.Fatal("progress of an already started task refused the resume")
	}
	if permconfirm.ResumedUnchanged([]string{"started", "resumed elsewhere"}, reviewed, excluded, encode) {
		t.Fatal("a resumed task that changed since the review was claimed")
	}
	if permconfirm.ResumedUnchanged([]string{"started"}, reviewed, excluded, encode) {
		t.Fatal("a plan that lost a task since the review was claimed")
	}
}

func TestApplyPlanEditFieldsClearsRepoOnAuto(t *testing.T) {
	machine, policy, title, prompt, cwd := "box", "", "Fix", "Run", "/repo"
	launcher, model, tier, effort, speed, permission := "", "", "", "", "", ""
	forceMachine, forceReason, repo := true, "pin", "github.com/org/repo"
	var callerPerm *string
	inferredCleared := false

	// Switching to auto clears ForceMachine, ForceReason, Repo, and inferred workspace.
	loc := placementrank.NewWorkspaceLocality(false, false, false, "existing", true, false)
	if err := permconfirm.ApplyPlanEditFields(
		&machine, &policy, "auto", "", loc,
		&title, &prompt, &cwd, &launcher, &model, &tier, &effort, &speed, &permission,
		"", "", "", "", "", "", "", "", "",
		&callerPerm, &forceMachine, &forceReason, &repo, false, "",
		func() {}, func() {}, func() { inferredCleared = true }, func() {}, func() {},
	); err != nil {
		t.Fatalf("ApplyPlanEditFields(auto): %v", err)
	}
	if repo != "" || forceMachine || forceReason != "" || machine != "" || !inferredCleared {
		t.Fatalf("after auto: machine=%q repo=%q force=%v reason=%q inferredCleared=%v", machine, repo, forceMachine, forceReason, inferredCleared)
	}

	// Keeping a pinned machine preserves Repo.
	machine, repo = "box", "github.com/org/repo"
	if err := permconfirm.ApplyPlanEditFields(
		&machine, &policy, "box", "", placementrank.WorkspaceLocality{},
		&title, &prompt, &cwd, &launcher, &model, &tier, &effort, &speed, &permission,
		"", "", "", "", "", "", "", "", "",
		&callerPerm, &forceMachine, &forceReason, &repo, false, "",
		func() {}, func() {}, func() {}, func() {}, func() {},
	); err != nil {
		t.Fatalf("ApplyPlanEditFields(pinned): %v", err)
	}
	if repo != "github.com/org/repo" {
		t.Fatalf("pinned edit cleared repo: %q", repo)
	}
}

func TestBuildPlanReviewSkippedRowEmitsEmptyAllowedModesAndMatchesSchema(t *testing.T) {
	type task struct {
		deferred bool
		title    string
	}
	tasks := []task{
		{deferred: false, title: "Already started"},
		{deferred: true, title: "Deferred task"},
	}
	rev, err := permconfirm.BuildPlanReview(
		tasks,
		nil,
		nil,
		true,
		func(task) bool { return false },
		func(tk task) bool { return tk.deferred },
		func(_ int, _ task) (assistantwire.TaskPermissionPreview, *assistantwire.RolePipelineStage, error) {
			return assistantwire.TaskPermissionPreview{
				Requested: proto.ModeDefault,
				Effective: proto.ModeDefault,
				Source:    "once",
				Revision:  "rev-2",
				Machine:   "box",
				Workspace: "/code/app",
				Launcher:  "claude",
				Agent:     "claude",
				// Nil AllowedModes must be normalized to [] to match schema.
			}, nil, nil
		},
		func(task) []string { return nil },
		func(task) string { return "" },
		func(task) string { return "" },
		func(task) string { return "" },
		func(int, []int, []int) (map[int]bool, map[int]bool, error) {
			return map[int]bool{}, map[int]bool{}, nil
		},
		func(err error) error { return err },
	)
	if err != nil {
		t.Fatalf("BuildPlanReview: %v", err)
	}
	review := rev.Review()
	if review.Permissions[0].AllowedModes == nil || len(review.Permissions[0].AllowedModes) != 0 {
		t.Fatalf("skipped row AllowedModes = %#v, want non-nil empty slice", review.Permissions[0].AllowedModes)
	}
	if review.Permissions[1].AllowedModes == nil || len(review.Permissions[1].AllowedModes) != 0 {
		t.Fatalf("reviewed row AllowedModes = %#v, want non-nil empty slice", review.Permissions[1].AllowedModes)
	}

	raw, err := json.Marshal(review)
	if err != nil {
		t.Fatalf("marshal review: %v", err)
	}
	if strings.Contains(string(raw), `"allowed_modes":null`) {
		t.Fatalf("review JSON emitted null allowed_modes: %s", raw)
	}

	schemaPath := filepath.Join("..", "..", "..", "..", "..", "schema", "wire", "plan-permissions.schema.json")
	schemaBytes, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read schema %s: %v", schemaPath, err)
	}
	root, err := jsonsubset.Compile(schemaBytes)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	v, err := jsonsubset.Decode(raw)
	if err != nil {
		t.Fatalf("decode review for schema check: %v", err)
	}
	schema, _ := root["$defs"].(map[string]any)["PlanPermissionReview"].(map[string]any)
	if schema == nil {
		t.Fatal("PlanPermissionReview definition missing from schema")
	}
	if problem := jsonsubset.ValidateAt(root, schema, v, "$", 0); problem != "" {
		t.Fatalf("PlanPermissionReview schema validation failed for %s: %s", raw, problem)
	}

	// CheckConfirmedReview accepts both canonical empty slice and legacy nil slice.
	if err := permconfirm.CheckConfirmedReview(review.Permissions, review.Permissions, review.ReadyCount, review.BlockedCount, false); err != nil {
		t.Fatalf("canonical empty slice rejected: %v", err)
	}
	legacy := []assistantwire.TaskPermissionPreview{
		{},
		review.Permissions[1],
	}
	legacy[1].AllowedModes = nil
	if err := permconfirm.CheckConfirmedReview(legacy, review.Permissions, review.ReadyCount, review.BlockedCount, false); err != nil {
		t.Fatalf("legacy nil AllowedModes rejected: %v", err)
	}
}

func TestReplacementOwner(t *testing.T) {
	for _, tc := range []struct {
		name, origin, assigned, supervisor string
		allow                              bool
	}{
		{"planner", "topic", "", "topic", true},
		{"space lead", "topic", "", "lead", true},
		{"chosen supervisor", "topic", "direction", "direction", true},
		{"different supervisor", "topic", "", "another", false},
		{"replaced explicit lead", "topic", "direction", "lead", false},
		{"transferred origin", "another", "", "lead", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := permconfirm.ValidateReplacementOwner("topic", tc.origin, tc.assigned, tc.supervisor, func() string { return "lead" })
			if tc.allow && err != nil || !tc.allow && !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
				t.Fatalf("ownership decision: %v", err)
			}
		})
	}
}

func TestTaskPermissionPlanCeiling(t *testing.T) {
	r := assistantwire.ResolvedLaunchWire{LegacyLauncher: "claude", LegacyMode: proto.ModePlan}
	fit := models.StartAgent{Agent: "claude", Snapshot: "claude", Source: "zshrc"}
	p := assistantwire.TaskPermissionPreview{Effective: proto.ModePlan, AllowedModes: []string{proto.ModePlan}, Workspace: "/code/app", Revision: "v1"}
	permconfirm.FillTarget(&p, "box", "", r, fit)
	for _, tc := range []struct{ approved, want string }{
		{"plan", "workspace"}, {"workspace", "workspace"}, {"full", "full"}, {"", "readonly"}, {"readonly", "readonly"},
	} {
		for _, actual := range []string{"readonly", "workspace", "full"} {
			r.Capability = actual
			err := permconfirm.ValidateTaskPermissionStart(&p, false, proto.ModePlan, tc.approved, "box", "", "/code/app", "", r, fit)
			if (err == nil) != (actual == tc.want) {
				t.Errorf("approved %q, actual %q: %v", tc.approved, actual, err)
			}
		}
	}
}

func TestWorkerPermissionAfterPlanApproval(t *testing.T) {
	for _, tc := range []struct {
		mode, capability, actual string
		start, live              bool
	}{
		{proto.ModePlan, "full", proto.ModePlan, true, true},
		{proto.ModePlan, "full", proto.ModeBypass, false, true},
		{proto.ModePlan, "workspace", "acceptEdits", false, true},
		{proto.ModePlan, "plan", proto.ModeDefault, false, true},
		{proto.ModePlan, "workspace", proto.ModeBypass, false, false},
		{proto.ModePlan, "full", "unknown", false, false},
		{proto.ModeBypass, "full", "acceptEdits", false, false},
		{proto.ModeBypass, "full", "", true, true},
	} {
		if permconfirm.MatchesWorkerMode(tc.mode, tc.capability, tc.actual, false) != tc.start ||
			permconfirm.MatchesWorkerMode(tc.mode, tc.capability, tc.actual, true) != tc.live {
			t.Errorf("unexpected mode check: %+v", tc)
		}
	}
}
