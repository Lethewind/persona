//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskPlanExplicitMachineKeepsBackwardCompatibility(t *testing.T) {
	e := newPlacementTestEnv(t)
	ctx := context.Background()
	res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{"tasks":[{"title":"Run explicit check","prompt":"Inspect repository files","machine":"linux-idle","cwd":"~/repo","role":"worker","readonly":true,"goal":"Confirm layout","user_requested":true,"why":"Explicit target requested"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	planID := extractPlanID(t, res)
	p, err := e.s.loadPlan(ctx, planID)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Tasks[0]; got.Machine != "linux-idle" || got.Cwd != "/home/linux/repo" || !placementrank.IsFixed(got.MachinePolicy) {
		t.Fatalf("explicit machine plan altered: %+v", got)
	}
	if p.Tasks[0].Queue != nil && p.Tasks[0].Queue.Key == pendingPlacementQueueKey {
		t.Fatalf("explicit machine task must not enter pending_placement: %+v", p.Tasks[0].Queue)
	}
	waitFor(t, "explicit machine agent start", func() bool { return len(taskStartMachines(e.f.Hub.(*fakeHub))) == 1 })
	if got := taskStartMachines(e.f.Hub.(*fakeHub)); got[0] != "linux-idle" {
		t.Fatalf("started on %v, want [linux-idle]", got)
	}
}

func TestTaskPlanOptionalMachineConstraintsValidationAndPersistence(t *testing.T) {
	e := newPlacementTestEnv(t)
	ctx := context.Background()

	// Invalid enum values and machine-bound workspaces without explicit machine are rejected cleanly.
	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"bad-os", `{"tasks":[{"title":"Bad OS","prompt":"p","cwd":"~/repo","role":"worker","readonly":true,"goal":"g","user_requested":true,"why":"w","placement_constraints":{"os":"freebsd"}}]}`, "placement_constraints.os"},
		{"bad-workload", `{"tasks":[{"title":"Bad Workload","prompt":"p","cwd":"~/repo","role":"worker","readonly":true,"goal":"g","user_requested":true,"why":"w","placement_constraints":{"workload":"extreme"}}]}`, "placement_constraints.workload"},
		{"container-without-machine", `{"tasks":[{"title":"Container","prompt":"p","workspace":{"container":{"selected_repo_ids":["r1"]}},"role":"worker","readonly":true,"goal":"g","user_requested":true,"why":"w"}]}`, "explicit machine"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(tc.args))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want substring %q", err, tc.want)
			}
		})
	}

	// Valid optional machine with placement_constraints defers ~ expansion and persists pending_placement across reload.
	res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{"tasks":[{"title":"Auto placed task","prompt":"Secret task prompt never shown to scheduler","cwd":"~/repo","launcher":"codex","role":"worker","readonly":true,"goal":"Inspect codebase","user_requested":true,"why":"Any healthy Linux worker","placement_constraints":{"os":"LINUX","capabilities":["GPU","linux"],"workload":"HEAVY","candidate_machines":["linux-idle","linux-heavy"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	planID := extractPlanID(t, res)
	p, err := e.s.loadPlan(ctx, planID)
	if err != nil {
		t.Fatal(err)
	}
	pt := p.Tasks[0]
	if pt.Machine != "" || pt.Cwd != "~/repo" {
		t.Fatalf("machine/cwd should be deferred: machine=%q cwd=%q", pt.Machine, pt.Cwd)
	}
	if pt.Queue == nil || pt.Queue.Key != pendingPlacementQueueKey || pt.Queue.Placement == nil || pt.Queue.Placement.Version != 1 {
		t.Fatalf("pending_placement queue not persisted: %+v", pt.Queue)
	}
	if pt.PlacementConstraints == nil || pt.PlacementConstraints.OS != "linux" || pt.PlacementConstraints.Workload != "heavy" {
		t.Fatalf("placement_constraints not normalized: %+v", pt.PlacementConstraints)
	}
	// Simulate hub restart by deserializing directly from the persisted TaskPlanRow JSON.
	raw, err := json.Marshal(p.Tasks)
	if err != nil {
		t.Fatal(err)
	}
	restored := planFromRow(db.TaskPlanRow{ID: p.ID, Conversation: p.Conversation, State: p.State, Tasks: raw})
	if rpt := restored.Tasks[0]; rpt.Queue == nil || rpt.Queue.Key != pendingPlacementQueueKey ||
		rpt.Queue.Placement == nil || rpt.Queue.Placement.Version != 1 ||
		rpt.PlacementConstraints == nil || rpt.PlacementConstraints.OS != "linux" {
		t.Fatalf("persisted pending_placement lost after restart reload: %+v", rpt)
	}
	if starts := taskStartMachines(e.f.Hub.(*fakeHub)); len(starts) != 0 {
		t.Fatalf("deferred task should not start before placement: %v", starts)
	}
}

func TestPlacementPendingEndpointLeasePrivacyAndEvents(t *testing.T) {
	e := newPlacementTestEnv(t)
	ctx := context.Background()

	// Missing ExtensionHeader is rejected for extension role.
	if rec := e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("missing ExtensionHeader: got %d, want 403", rec.Code)
	}

	// Polling GET /placement/pending activates a 60s lease that expires when polling stops.
	rec := e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /pending: %d %s", rec.Code, rec.Body.String())
	}
	if !e.s.hasActivePlacementLease(e.clockNow().Add(59 * time.Second)) {
		t.Fatal("lease should remain active at 59s")
	}
	if e.s.hasActivePlacementLease(e.clockNow().Add(60 * time.Second)) {
		t.Fatal("lease should expire at 60s")
	}
	// Refresh lease back to active at current clock.
	_ = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")

	// Enqueue one visible task and one hidden privacy-space task.
	pubRes, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{"tasks":[{"title":"Public Secret Title","context":"Private context hint","prompt":"Ultra secret prompt body","cwd":"~/repo","launcher":"codex","role":"worker","readonly":true,"goal":"Check repo","user_requested":true,"why":"Public work","placement_constraints":{"os":"linux","workload":"standard"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	pubPlanID := extractPlanID(t, pubRes)
	pubPlan, _ := e.s.loadPlan(ctx, pubPlanID)
	pubTodoID := pubPlan.Tasks[0].TodoID

	privRes, err := e.s.toolTaskPlan(ctx, "conv_priv", json.RawMessage(`{"tasks":[{"title":"Health private task","prompt":"Sensitive medical prompt","cwd":"~/notes","role":"worker","readonly":true,"goal":"Check notes","user_requested":true,"why":"Private work"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	privPlanID := extractPlanID(t, privRes)
	privPlan, _ := e.s.loadPlan(ctx, privPlanID)
	privTodoID := privPlan.Tasks[0].TodoID

	// Only the visible task emits placement.pending, carrying only {plan_id, todo_id, batch_size}.
	evs := e.placementEvents()
	if len(evs) != 1 || string(evs[0].PlanID) != pubPlanID || string(evs[0].TodoID) != pubTodoID || evs[0].BatchSize != 1 {
		t.Fatalf("placement.pending events = %+v, want only visible task %s/%s", evs, pubPlanID, pubTodoID)
	}

	// GET /pending returns only the visible task and never leaks prompts/titles/context.
	rec = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /pending: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, leak := range []string{"Ultra secret prompt body", "Public Secret Title", "Private context hint", "Sensitive medical prompt", privTodoID, privPlanID} {
		if strings.Contains(body, leak) {
			t.Fatalf("GET /pending leaked %q: %s", leak, body)
		}
	}
	var pending struct {
		LeaseTTLSeconds int                                  `json:"lease_ttl_seconds"`
		Tasks           []assistantwire.PlacementPendingTask `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pending); err != nil {
		t.Fatal(err)
	}
	if pending.LeaseTTLSeconds != 60 || len(pending.Tasks) != 1 {
		t.Fatalf("pending response = %+v", pending)
	}
	got := pending.Tasks[0]
	if string(got.TodoID) != pubTodoID || got.Version != 1 || got.CwdHint != "~/repo" || got.Launcher != "codex" ||
		got.PlacementConstraints == nil || got.PlacementConstraints.OS != "linux" || got.PlacementConstraints.Workload != "standard" {
		t.Fatalf("pending task payload = %+v", got)
	}

	// Extension cannot assign or defer a hidden privacy-space task (404).
	if rec := e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+privTodoID+"/assign", roleExtension, "sched-ext", `{"machine":"linux-idle","version":1}`); rec.Code != http.StatusNotFound {
		t.Fatalf("assign hidden todo = %d %s, want 404", rec.Code, rec.Body.String())
	}
	if rec := e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+privTodoID+"/defer", roleExtension, "sched-ext", `{"reason":"busy","version":1}`); rec.Code != http.StatusNotFound {
		t.Fatalf("defer hidden todo = %d %s, want 404", rec.Code, rec.Body.String())
	}
}

func TestPlacementAssignEnforcesHardConstraintsAdmissionAndCAS(t *testing.T) {
	e := newPlacementTestEnv(t)
	ctx := context.Background()
	_ = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")

	res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{"tasks":[{"title":"Linux worker job","prompt":"Run tests","cwd":"~/repo","launcher":"codex","role":"worker","readonly":true,"goal":"Verify suite","user_requested":true,"why":"Needs Linux worker","placement_constraints":{"os":"linux","capabilities":["amd64"],"candidate_machines":["linux-idle","linux-heavy","hub-1","mac-1"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	planID := extractPlanID(t, res)
	p, _ := e.s.loadPlan(ctx, planID)
	todoID := p.Tasks[0].TodoID

	// 1. Hub machine rejected when require_hub is false (default).
	rec := e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", roleExtension, "sched-ext", `{"machine":"hub-1","reason":"try hub","version":1}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "hub_excluded") {
		t.Fatalf("hub assign = %d %s, want 422 hub_excluded", rec.Code, rec.Body.String())
	}

	// 2. OS mismatch rejected (mac-1 is darwin).
	rec = e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", roleExtension, "sched-ext", `{"machine":"mac-1","reason":"try mac","version":1}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "os_mismatch") {
		t.Fatalf("os mismatch assign = %d %s, want 422 os_mismatch", rec.Code, rec.Body.String())
	}

	// 3. Admission gate refusal (overload linux-heavy) returns 422 admission_refused and leaks no slot.
	e.d.samples["linux-heavy"] = admissionSample(99.0, 32<<30, 4<<30, 0)
	rec = e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", roleExtension, "sched-ext", `{"machine":"linux-heavy","reason":"try overloaded","version":1}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "admission_refused") {
		t.Fatalf("overloaded assign = %d %s, want 422 admission_refused", rec.Code, rec.Body.String())
	}

	// 4. Failing launcher on target machine returns 422 launcher_unavailable.
	e.s.models().HealthState().Recs = map[string]*models.LauncherHealth{
		"linux-idle/codex": {Machine: "linux-idle", Launcher: "codex", State: models.HealthFailing, Kind: models.ErrKindUsageLimit, Error: "usage limit reached", CheckedAt: time.Now()},
	}
	rec = e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", roleExtension, "sched-ext", `{"machine":"linux-idle","reason":"try broken launcher","version":1}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "launcher_unavailable") {
		t.Fatalf("unhealthy launcher assign = %d %s, want 422 launcher_unavailable", rec.Code, rec.Body.String())
	}
	e.s.models().HealthState().Recs = nil

	// 4b. Missing target directory returns 422 directory_missing.
	e.f.mu.Lock()
	if e.f.Hub.(*fakeHub).nodes == nil {
		e.f.Hub.(*fakeHub).nodes = map[string]nodeAnswer{}
	}
	e.f.Hub.(*fakeHub).nodes["fs.stat"] = func(_ string, _ json.RawMessage) (any, error) {
		return directoryStats("/home/linux/repo", "missing"), nil
	}
	e.f.mu.Unlock()
	rec = e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", roleExtension, "sched-ext", `{"machine":"linux-idle","reason":"try missing dir","version":1}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "directory_missing") {
		t.Fatalf("missing dir assign = %d %s, want 422 directory_missing", rec.Code, rec.Body.String())
	}
	e.f.mu.Lock()
	delete(e.f.Hub.(*fakeHub).nodes, "fs.stat")
	e.f.mu.Unlock()

	// 5. Stale CAS version returns 409 placement_version_mismatch.
	rec = e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", roleExtension, "sched-ext", `{"machine":"linux-idle","reason":"wrong version","version":9}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "placement_version_mismatch") {
		t.Fatalf("wrong version assign = %d %s, want 409 placement_version_mismatch", rec.Code, rec.Body.String())
	}

	// 6. Valid assign succeeds, expands ~/repo on target, writes placement audit, clears queue, and starts agent once.
	rec = e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", roleExtension, "sched-ext", `{"machine":"linux-idle","reason":"selected by score","version":1}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid assign = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var assigned map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &assigned); err != nil {
		t.Fatal(err)
	}
	if assigned["assigned"] != true || assigned["machine"] != "linux-idle" || assigned["cwd"] != "/home/linux/repo" || assigned["placement_id"] == "" {
		t.Fatalf("assign response = %v", assigned)
	}
	waitFor(t, "assigned task starts on linux-idle", func() bool {
		return len(taskStartMachines(e.f.Hub.(*fakeHub))) == 1 && e.s.taskStarting.Load() == 0
	})
	if starts := taskStartMachines(e.f.Hub.(*fakeHub)); len(starts) != 1 || starts[0] != "linux-idle" {
		t.Fatalf("started machines = %v, want [linux-idle]", starts)
	}
	stored, _ := e.s.loadPlan(ctx, planID)
	if stored.Tasks[0].Queue != nil || stored.Tasks[0].Machine != "linux-idle" || stored.Tasks[0].Cwd != "/home/linux/repo" {
		t.Fatalf("stored plan after assign: %+v", stored.Tasks[0])
	}
	if stored.Tasks[0].Placement == nil || stored.Tasks[0].Placement.ReasonKey != placementReasonExtension || stored.Tasks[0].Placement.Choice != "linux-idle" {
		t.Fatalf("placement audit not recorded on task: %+v", stored.Tasks[0].Placement)
	}
	auditRec := onlyStoredPlacement(t, e.store)
	if auditRec.Choice != "linux-idle" || auditRec.ReasonKey != placementReasonExtension || !strings.Contains(auditRec.Reason, "selected by score") {
		t.Fatalf("stored placement audit record = %+v", auditRec)
	}

	// 7. Duplicate CAS assign returns 409 placement_conflict and never double-starts.
	rec = e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", roleExtension, "sched-ext", `{"machine":"linux-idle","reason":"duplicate","version":1}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "placement_conflict") {
		t.Fatalf("duplicate assign = %d %s, want 409 placement_conflict", rec.Code, rec.Body.String())
	}
	if starts := taskStartMachines(e.f.Hub.(*fakeHub)); len(starts) != 1 {
		t.Fatalf("duplicate assign started extra agent: %v", starts)
	}
}

func TestPlacementAssignPreservesTraexModelAndEffort(t *testing.T) {
	e := newPlacementTestEnv(t)
	e.f.Hub.(*fakeHub).launcherList = append(e.f.Hub.(*fakeHub).launcherList, proto.Launcher{Name: "traex", Agent: "traex"})
	ctx := context.Background()
	_ = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")

	res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
		"tasks":[{
			"title":"TRAE CLI terminal task",
			"prompt":"Inspect the repository",
			"cwd":"~/repo",
			"launcher":"traex",
			"model":"example-fast",
			"effort":"xhigh",
			"role":"worker",
			"readonly":true,
			"goal":"Check the repository",
			"user_requested":true,
			"why":"Use the chosen model on a Linux worker",
			"placement_constraints":{"os":"linux"}
		}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := e.s.loadPlan(ctx, extractPlanID(t, res))
	if err != nil {
		t.Fatal(err)
	}
	rec := e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+plan.Tasks[0].TodoID+"/assign",
		roleExtension, "sched-ext", `{"machine":"linux-idle","reason":"selected by score","version":1}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("assign = %d %s, want 200", rec.Code, rec.Body.String())
	}
	waitFor(t, "assigned TRAE CLI task starts", func() bool {
		return len(taskStartMachines(e.f.Hub.(*fakeHub))) == 1 && e.s.taskStarting.Load() == 0
	})
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	if len(e.f.Hub.(*fakeHub).starts) != 1 || e.f.Hub.(*fakeHub).starts[0]["launcher"] != "traex" {
		t.Fatalf("starts = %v, want one TRAE CLI start", e.f.Hub.(*fakeHub).starts)
	}
	start := e.f.Hub.(*fakeHub).starts[0]
	if start["model"] != "example-fast" || start["effort"] != "xhigh" {
		t.Fatalf("TRAE CLI start got model %q and effort %q, want example-fast and xhigh", start["model"], start["effort"])
	}
}

func TestPlacementDeferCASAndVisibility(t *testing.T) {
	e := newPlacementTestEnv(t)
	ctx := context.Background()
	_ = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")

	res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
		"tasks":[{
			"title":"Deferrable job",
			"prompt":"Wait for capacity",
			"cwd":"~/repo",
			"role":"worker",
			"readonly":true,
			"goal":"Run later",
			"user_requested":true,
			"why":"Capacity wait"
		}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	planID := extractPlanID(t, res)
	p, _ := e.s.loadPlan(ctx, planID)
	todoID := p.Tasks[0].TodoID

	nextAt := e.clockNow().Add(45 * time.Second).Format(time.RFC3339)
	rec := e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/defer", roleExtension, "sched-ext",
		fmt.Sprintf(`{"reason":"all workers saturated","next_at":%q,"version":1}`, nextAt))
	if rec.Code != http.StatusOK {
		t.Fatalf("defer = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var out struct {
		Deferred bool `json:"deferred"`
		Version  int  `json:"version"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Deferred || out.Version != 2 {
		t.Fatalf("defer response = %+v", out)
	}

	// Deferred task is hidden from GET /pending until next_at.
	rec = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")
	if strings.Contains(rec.Body.String(), todoID) {
		t.Fatalf("deferred task should not appear before next_at: %s", rec.Body.String())
	}

	// Stale version defer is rejected with 409 placement_version_mismatch.
	rec = e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/defer", roleExtension, "sched-ext", `{"reason":"stale","version":1}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "placement_version_mismatch") {
		t.Fatalf("stale defer = %d %s, want 409 placement_version_mismatch", rec.Code, rec.Body.String())
	}

	// Advance clock past next_at: task reappears with version=2 and last_reason preserved.
	e.advance(46 * time.Second)
	rec = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")
	var pending struct {
		Tasks []assistantwire.PlacementPendingTask `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pending); err != nil {
		t.Fatal(err)
	}
	if len(pending.Tasks) != 1 || pending.Tasks[0].Version != 2 || pending.Tasks[0].LastReason != "all workers saturated" {
		t.Fatalf("pending after defer expiry = %+v", pending.Tasks)
	}
}

func TestPlacementFallbackZeroSecondFifteenSecondAndTimeout(t *testing.T) {
	t.Run("zero-second-without-lease", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
			"tasks":[{
				"title":"No scheduler active",
				"prompt":"Run immediately via fallback",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Quick check",
				"user_requested":true,
				"why":"Fallback check",
				"placement_constraints":{"os":"linux"}
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		planID := extractPlanID(t, res)
		// No lease exists -> 0s immediate fallback on sweep picks linux-idle (lowest load, excluding hub-1).
		e.s.sweepPendingPlacement(ctx)
		p := fallbackStartedOn(t, e, planID, "linux-idle")
		if p.Tasks[0].Placement == nil || p.Tasks[0].Placement.ReasonKey != placementReasonFallback {
			t.Fatalf("fallback placement audit = %+v", p.Tasks[0].Placement)
		}
	})

	t.Run("zero-second-for-hidden-space-even-with-lease", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		_ = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")
		_, err := e.s.toolTaskPlan(ctx, "conv_priv", json.RawMessage(`{
			"tasks":[{
				"title":"Private space job",
				"prompt":"Do not wait 15s for extension",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Private check",
				"user_requested":true,
				"why":"Private work",
				"placement_constraints":{"os":"linux"}
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		e.s.sweepPendingPlacement(ctx)
		fallbackStartedOn(t, e, "", "linux-idle")
	})

	t.Run("fifteen-second-fallback-with-active-lease", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		_ = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")
		_, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
			"tasks":[{
				"title":"Waiting for scheduler",
				"prompt":"Run on mac",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Check mac",
				"user_requested":true,
				"why":"Needs macOS",
				"placement_constraints":{"capabilities":["macos","xcode"]}
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		// At 10s, lease is active and 15s fallback window has not elapsed -> must NOT fall back yet.
		e.advance(10 * time.Second)
		e.s.sweepPendingPlacement(ctx)
		if starts := taskStartMachines(e.f.Hub.(*fakeHub)); len(starts) != 0 {
			t.Fatalf("fell back too early at 10s: %v", starts)
		}
		// At 15s, fallback triggers and picks mac-1 (the only darwin/xcode-capable machine).
		e.advance(5 * time.Second)
		e.s.sweepPendingPlacement(ctx)
		fallbackStartedOn(t, e, "", "mac-1")
	})

	t.Run("no-matching-machine-stays-queued-until-30m-timeout", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
			"tasks":[{
				"title":"Windows only job",
				"prompt":"Run Windows build",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Build on Windows",
				"user_requested":true,
				"why":"Needs Windows",
				"placement_constraints":{"os":"windows"}
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		planID := extractPlanID(t, res)
		e.s.sweepPendingPlacement(ctx)
		p, _ := e.s.loadPlan(ctx, planID)
		todoID := p.Tasks[0].TodoID
		if p.Tasks[0].Queue == nil || p.Tasks[0].Queue.Key != pendingPlacementQueueKey || p.Tasks[0].Queue.Attempt != 1 {
			t.Fatalf("task with no matching machine must stay queued: %+v", p.Tasks[0].Queue)
		}
		if todo := todoNow(e.s, todoID); todo.DoneAt != nil || todo.StartError != "" {
			t.Fatalf("task should remain open before 30m timeout: %+v", todo)
		}
		// Advance to 30m (admissionQueueMaxWait) -> sweep fails the queued start.
		e.advance(admissionQueueMaxWait)
		e.s.sweepPendingPlacement(ctx)
		p, _ = e.s.loadPlan(ctx, planID)
		if p.Tasks[0].Queue != nil || p.Tasks[0].Error == "" {
			t.Fatalf("task should fail at 30m timeout: queue=%+v err=%q", p.Tasks[0].Queue, p.Tasks[0].Error)
		}
		if todo := todoNow(e.s, todoID); todo.StartError == "" {
			t.Fatalf("todo should record StartError at 30m timeout: %+v", todo)
		}
	})
}

func TestPlacementFallbackUsesHubWhenNoEligibleNonHubOnline(t *testing.T) {
	t.Run("hub-only-online-remote-offline", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		e.setDevicesOnline(map[string]bool{"hub-1": true})

		res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
			"tasks":[{
				"title":"Hub only auto placement",
				"prompt":"Run task on the only online computer",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Finish check",
				"user_requested":true,
				"why":"Single online hub computer"
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		planID := extractPlanID(t, res)
		e.s.sweepPendingPlacement(ctx)
		waitFor(t, "hub fallback starts on hub-1", func() bool {
			return len(taskStartMachines(e.f.Hub.(*fakeHub))) == 1 && e.s.taskStarting.Load() == 0
		})
		if starts := taskStartMachines(e.f.Hub.(*fakeHub)); starts[0] != "hub-1" {
			t.Fatalf("started on %v, want [hub-1]", starts)
		}
		p, err := e.s.loadPlan(ctx, planID)
		if err != nil {
			t.Fatal(err)
		}
		if p.Tasks[0].Queue != nil || p.Tasks[0].Machine != "hub-1" {
			t.Fatalf("plan task after hub fallback = %+v", p.Tasks[0])
		}
		if p.Tasks[0].Placement == nil || p.Tasks[0].Placement.Choice != "hub-1" || p.Tasks[0].Placement.ReasonKey != placementReasonFallback {
			t.Fatalf("placement audit = %+v", p.Tasks[0].Placement)
		}
	})

	t.Run("hub-fallback-when-only-non-hub-fails-hard-constraints", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		e.setDevicesOnline(map[string]bool{"hub-1": true, "mac-1": true})

		_, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
			"tasks":[{
				"title":"Linux task on hub with darwin worker online",
				"prompt":"Run linux build",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Build on linux",
				"user_requested":true,
				"why":"Needs linux",
				"placement_constraints":{"os":"linux"}
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		e.s.sweepPendingPlacement(ctx)
		waitFor(t, "linux task falls back to hub-1", func() bool {
			return len(taskStartMachines(e.f.Hub.(*fakeHub))) == 1 && e.s.taskStarting.Load() == 0
		})
		if starts := taskStartMachines(e.f.Hub.(*fakeHub)); starts[0] != "hub-1" {
			t.Fatalf("started on %v, want [hub-1]", starts)
		}
	})

	t.Run("hub-fallback-respects-candidate-machines", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		e.setDevicesOnline(map[string]bool{"hub-1": true})

		res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
			"tasks":[{
				"title":"Pinned to offline worker",
				"prompt":"Wait for worker",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Run on worker",
				"user_requested":true,
				"why":"Must run on linux-idle",
				"placement_constraints":{"candidate_machines":["linux-idle"]}
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		planID := extractPlanID(t, res)
		e.s.sweepPendingPlacement(ctx)
		if starts := taskStartMachines(e.f.Hub.(*fakeHub)); len(starts) != 0 {
			t.Fatalf("hub not in candidate_machines must not start: %v", starts)
		}
		p, _ := e.s.loadPlan(ctx, planID)
		if p.Tasks[0].Queue == nil || !strings.Contains(p.Tasks[0].Queue.Reason, "candidate_machines") {
			t.Fatalf("queue reason should name candidate_machines constraint: %+v", p.Tasks[0].Queue)
		}
	})

	t.Run("extension-assign-allows-hub-when-no-eligible-non-hub-online", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		e.setDevicesOnline(map[string]bool{"hub-1": true})
		_ = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")

		res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
			"tasks":[{
				"title":"Extension hub fallback",
				"prompt":"Run via scheduler on hub",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Confirm hub assign",
				"user_requested":true,
				"why":"Single online hub"
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		planID := extractPlanID(t, res)
		p, _ := e.s.loadPlan(ctx, planID)
		todoID := p.Tasks[0].TodoID
		rec := e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", roleExtension, "sched-ext", `{"machine":"hub-1","reason":"only online computer","version":1}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("hub assign with no online non-hub = %d %s, want 200", rec.Code, rec.Body.String())
		}
		waitFor(t, "assigned hub task starts", func() bool {
			return len(taskStartMachines(e.f.Hub.(*fakeHub))) == 1 && e.s.taskStarting.Load() == 0
		})
		if starts := taskStartMachines(e.f.Hub.(*fakeHub)); starts[0] != "hub-1" {
			t.Fatalf("started on %v, want [hub-1]", starts)
		}
	})
}

func TestPlacementDiagnosticReasonAndGiveUpLogNameGateAndNumbers(t *testing.T) {
	t.Run("overloaded-non-hub-keeps-hub-protected-and-reports-exact-numbers", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		e.f.Hub.(*fakeHub).hello.Locale = "en"
		e.setDevicesOnline(map[string]bool{"hub-1": true, "linux-idle": true, "linux-heavy": true})
		e.d.samples["linux-idle"] = admissionSample(99.0, 32<<30, 8<<30, 0)
		e.d.samples["linux-heavy"] = admissionSample(0.5, 32<<30, 8<<30, 40)

		res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
			"tasks":[{
				"title":"Busy linux fleet",
				"prompt":"Wait for linux capacity",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Check capacity",
				"user_requested":true,
				"why":"Capacity test",
				"placement_constraints":{"os":"linux"}
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		planID := extractPlanID(t, res)
		e.s.sweepPendingPlacement(ctx)

		if starts := taskStartMachines(e.f.Hub.(*fakeHub)); len(starts) != 0 {
			t.Fatalf("hub must stay protected when matching non-hub workers are online: %v", starts)
		}
		p, _ := e.s.loadPlan(ctx, planID)
		todoID := p.Tasks[0].TodoID
		if p.Tasks[0].Queue == nil || p.Tasks[0].Queue.Attempt != 1 {
			t.Fatalf("expected queued attempt 1, got %+v", p.Tasks[0].Queue)
		}
		for _, want := range []string{"Linux Idle", "99.0", "8", "Linux Heavy", "40", "Hub", "require_hub=false"} {
			if !strings.Contains(p.Tasks[0].Queue.Reason, want) {
				t.Errorf("queue reason missing %q: %s", want, p.Tasks[0].Queue.Reason)
			}
		}

		// Task card displays the concrete blocking gate and numbers while waiting.
		cards, err := e.s.taskCards(ctx, []FeedItem{{Kind: feedPlan, Ref: planID, At: e.clockNow()}}, map[string]*TaskPlan{planID: p})
		if err != nil {
			t.Fatal(err)
		}
		var cardReason string
		for _, c := range cards {
			if c.TodoID == todoID {
				cardReason = c.Reason
			}
		}
		if !strings.Contains(cardReason, "99.0") {
			t.Fatalf("waiting task card reason missing concrete load reading: %q", cardReason)
		}

		// Unrelated wakes before pendingPlacementRetryInterval must not hammer retries.
		e.advance(10 * time.Second)
		e.s.sweepPendingPlacement(ctx)
		p, _ = e.s.loadPlan(ctx, planID)
		if p.Tasks[0].Queue.Attempt != 1 {
			t.Fatalf("sweep before retry interval ran attempt %d, want 1", p.Tasks[0].Queue.Attempt)
		}

		// Timeout after 30m writes gate+numbers into StartError and the give-up log.
		e.advance(admissionQueueMaxWait)
		e.s.sweepPendingPlacement(ctx)
		todo := todoNow(e.s, todoID)
		if todo.DoneAt == nil || !strings.Contains(todo.StartError, "99.0") || !strings.Contains(todo.StartError, "40") {
			t.Fatalf("timed-out StartError missing concrete readings: %+v", todo)
		}
	})

	t.Run("hub-only-hits-hub-procs-limit-and-reports-count-and-limit", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		e.f.Hub.(*fakeHub).hello.Locale = "en"
		e.setDevicesOnline(map[string]bool{"hub-1": true})
		e.d.samples["hub-1"] = admissionSample(0.2, 32<<30, 8<<30, admissionHubMaxClaudeProcs)

		res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
			"tasks":[{
				"title":"Hub procs full",
				"prompt":"Wait for hub slot",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Run when free",
				"user_requested":true,
				"why":"Hub admission check"
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		planID := extractPlanID(t, res)
		e.s.sweepPendingPlacement(ctx)
		if starts := taskStartMachines(e.f.Hub.(*fakeHub)); len(starts) != 0 {
			t.Fatalf("hub over hub_max_claude_procs must not start: %v", starts)
		}
		p, _ := e.s.loadPlan(ctx, planID)
		if p.Tasks[0].Queue == nil {
			t.Fatal("expected task to stay queued")
		}
		if strings.Contains(p.Tasks[0].Queue.Reason, "require_hub=false") {
			t.Fatalf("hub-only failure should report actual hub gate, not hub_excluded: %s", p.Tasks[0].Queue.Reason)
		}
		wantProcs := fmt.Sprintf("%d", admissionHubMaxClaudeProcs)
		if !strings.Contains(p.Tasks[0].Queue.Reason, wantProcs) {
			t.Fatalf("queue reason missing hub procs reading %s: %s", wantProcs, p.Tasks[0].Queue.Reason)
		}
	})

	t.Run("hub-only-hits-direction-cap-and-reports-running-and-limit", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		e.f.Hub.(*fakeHub).hello.Locale = "en"
		e.setDevicesOnline(map[string]bool{"hub-1": true})
		on := true
		cap1 := 1
		e.s.admission.cached = &AdmissionSettings{Enabled: &on, DirectionCap: &cap1}
		e.s.admission.directionClaims["conv_pub"] = 1

		res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
			"tasks":[{
				"title":"Direction cap blocked",
				"prompt":"Wait for direction slot",
				"cwd":"~/repo",
				"role":"worker",
				"readonly":true,
				"goal":"Run when slot opens",
				"user_requested":true,
				"why":"Direction cap diagnostic check"
			}]
		}`))
		if err != nil {
			t.Fatal(err)
		}
		planID := extractPlanID(t, res)
		e.s.sweepPendingPlacement(ctx)
		if starts := taskStartMachines(e.f.Hub.(*fakeHub)); len(starts) != 0 {
			t.Fatalf("direction cap exceeded must not start: %v", starts)
		}
		p, _ := e.s.loadPlan(ctx, planID)
		if p.Tasks[0].Queue == nil || !strings.Contains(p.Tasks[0].Queue.Reason, "1 agents running, at its limit of 1") {
			t.Fatalf("queue reason should name direction cap running/limit: %+v", p.Tasks[0].Queue)
		}
	})
}

func TestPlacementTaskRetryReenqueuesLogsAndGuardsDuplicateRemedy(t *testing.T) {
	e := newPlacementTestEnv(t)
	ctx := context.Background()
	e.f.Hub.(*fakeHub).hello.Locale = "en"
	e.setDevicesOnline(map[string]bool{"hub-1": true})
	e.d.samples["hub-1"] = admissionSample(0.2, 32<<30, 8<<30, admissionHubMaxClaudeProcs)

	res, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{
		"tasks":[{
			"title":"Retryable auto-placed task",
			"prompt":"Retry after capacity frees",
			"cwd":"~/repo",
			"launcher":"claude",
			"role":"worker",
			"readonly":true,
			"goal":"Run after retry",
			"user_requested":true,
			"why":"Retry test"
		}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	planID := extractPlanID(t, res)
	e.s.sweepPendingPlacement(ctx)
	e.advance(admissionQueueMaxWait)
	e.s.sweepPendingPlacement(ctx)

	p, _ := e.s.loadPlan(ctx, planID)
	todoID := p.Tasks[0].TodoID
	if todo := todoNow(e.s, todoID); todo.DoneAt == nil || !todo.failedStart() {
		t.Fatalf("precondition failed: todo must be failedStart after timeout: %+v", todo)
	}

	retryArgs, _ := json.Marshal(map[string]string{
		"todo_id":  todoID,
		"reason":   "capacity recovered; switch launcher",
		"launcher": "codex",
	})
	out, err := e.s.toolTaskRetry(ctx, "conv_pub", retryArgs)
	if err != nil {
		t.Fatalf("toolTaskRetry on pending_placement failed: %v", err)
	}
	if !strings.Contains(out, "starting again") || !strings.Contains(out, "codex") {
		t.Fatalf("unexpected toolTaskRetry output: %s", out)
	}
	p, _ = e.s.loadPlan(ctx, planID)
	if p.Tasks[0].Queue == nil || p.Tasks[0].Queue.Key != pendingPlacementQueueKey || !p.Tasks[0].Queue.Retry {
		t.Fatalf("task_retry must re-enqueue pending_placement: %+v", p.Tasks[0].Queue)
	}
	if p.Tasks[0].Launcher != "codex" || p.Tasks[0].Machine != "" {
		t.Fatalf("task_retry launcher override not persisted: launcher=%q machine=%q", p.Tasks[0].Launcher, p.Tasks[0].Machine)
	}
	if todo := todoNow(e.s, todoID); todo.DoneAt != nil || todo.StartError != "" {
		t.Fatalf("task_retry must reopen failed todo: %+v", todo)
	}

	// A second task_retry while the first retry is still queued in remedying must refuse cleanly and keep Queue intact.
	if _, err := e.s.toolTaskRetry(ctx, "conv_pub", retryArgs); err == nil || !strings.Contains(err.Error(), "already queued") {
		t.Fatalf("duplicate task_retry while queued = %v, want already queued error", err)
	}
	p, _ = e.s.loadPlan(ctx, planID)
	if p.Tasks[0].Queue == nil || p.Tasks[0].Queue.Key != pendingPlacementQueueKey {
		t.Fatalf("duplicate task_retry destroyed pending_placement queue: %+v", p.Tasks[0].Queue)
	}

	// Once capacity frees, sweep launches the retried task on hub-1 with the overridden launcher.
	e.d.samples["hub-1"] = admissionSample(0.2, 32<<30, 8<<30, 0)
	e.s.sweepPendingPlacement(ctx)
	waitFor(t, "retried task starts on hub-1", func() bool {
		return len(taskStartMachines(e.f.Hub.(*fakeHub))) == 1 && e.s.taskStarting.Load() == 0
	})
	if starts := taskStartMachines(e.f.Hub.(*fakeHub)); starts[0] != "hub-1" {
		t.Fatalf("retried task started on %v, want [hub-1]", starts)
	}
	p, _ = e.s.loadPlan(ctx, planID)
	if p.Tasks[0].Queue != nil || p.Tasks[0].Machine != "hub-1" || p.Tasks[0].Launcher != "codex" {
		t.Fatalf("retried task final state = %+v", p.Tasks[0])
	}
}

// placementAuditHitKeys returns the filter hit keys recorded on machine in the task's placement audit.
func placementAuditHitKeys(t *testing.T, p *placement, machine string) []string {
	t.Helper()
	if p == nil {
		t.Fatal("no placement audit on task")
	}
	for _, c := range p.Candidates {
		if c.Machine != machine {
			continue
		}
		keys := make([]string, 0, len(c.Hits))
		for _, h := range c.Hits {
			keys = append(keys, h.Key)
		}
		return keys
	}
	t.Fatalf("machine %s not recorded in placement audit %+v", machine, p.Candidates)
	return nil
}

// queuedFallbackTask builds a deferred task (no machine) constrained to linux machines. fields adds caller choices
// such as a tier; the audit and assertions stay in the test itself.
func queuedFallbackTask(t *testing.T, fields map[string]any) json.RawMessage {
	t.Helper()
	task := map[string]any{
		"title":                 "Fallback launcher check",
		"prompt":                "Run the job",
		"cwd":                   "~/repo",
		"role":                  "worker",
		"readonly":              true,
		"goal":                  "Placement regression",
		"user_requested":        true,
		"why":                   "15953 regression",
		"placement_constraints": map[string]any{"os": "linux"},
	}
	for k, v := range fields {
		task[k] = v
	}
	raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func createFallbackPlan(t *testing.T, e *placementTestEnv, args json.RawMessage) string {
	t.Helper()
	res, err := e.s.toolTaskPlan(context.Background(), "conv_pub", args)
	if err != nil {
		t.Fatal(err)
	}
	return extractPlanID(t, res)
}

// failingUsageLimit is a fresh usage-limit health record: unusable without an on-the-spot probe, so the test stays
// deterministic (launcherUnusableNow returns it immediately within healthRecheckThrottle).
func failingUsageLimit(machine, launcher string) *models.LauncherHealth {
	return &models.LauncherHealth{
		Machine: machine, Launcher: launcher, State: models.HealthFailing, Kind: models.ErrKindUsageLimit,
		Error: "usage limit reached", CheckedAt: time.Now(),
	}
}

// failingOther is a fresh non-usage-limit failure: launcherUnusableNow re-probes it on the spot, so the test can
// exercise the stale-record recovery path deterministically through the fake node's health check answer.
func failingOther(machine, launcher string) *models.LauncherHealth {
	return &models.LauncherHealth{
		Machine: machine, Launcher: launcher, State: models.HealthFailing, Kind: models.ErrKindOther,
		Error: "something broke", CheckedAt: time.Now(),
	}
}

// fallbackStartedOn waits for the one fallback start, fails unless it ran on want, and returns plan planID ("": nil).
func fallbackStartedOn(t *testing.T, e *placementTestEnv, planID, want string) *TaskPlan {
	t.Helper()
	hub := e.f.Hub.(*fakeHub)
	waitFor(t, "a fallback start on "+want, func() bool { return len(taskStartMachines(hub)) == 1 })
	if starts := taskStartMachines(hub); starts[0] != want {
		t.Fatalf("fallback picked %v, want [%s]", starts, want)
	}
	p, _ := e.s.loadPlan(context.Background(), planID)
	return p
}

// TestPlacementFallbackChecksResolvedLauncherHealthAndPresence covers #15953: when a deferred task names no launcher,
// the kernel fallback must resolve the effective launcher (default agent.new / claude, or the per-machine tier
// candidate) on every candidate and enforce launcherOn + launcherUnusable there, instead of recommending a computer
// whose launcher is missing or unhealthy and livelocking on the same failure until the 30m deadline.
func TestPlacementFallbackChecksResolvedLauncherHealthAndPresence(t *testing.T) {
	t.Run("unhealthy default launcher skips lowest load and picks healthy machine", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		// pt.Launcher == "" resolves to claude; the lowest-load linux-idle has it failing.
		e.s.models().HealthState().Recs = map[string]*models.LauncherHealth{"linux-idle/claude": failingUsageLimit("linux-idle", "claude")}
		planID := createFallbackPlan(t, e, queuedFallbackTask(t, nil))

		e.s.sweepPendingPlacement(ctx)
		p := fallbackStartedOn(t, e, planID, "linux-heavy")
		if p.Tasks[0].Queue != nil {
			t.Fatalf("task must leave the queue, still queued: %+v", p.Tasks[0].Queue)
		}
		if got := placementAuditHitKeys(t, p.Tasks[0].Placement, "linux-idle"); !slices.Contains(got, "launcher_unhealthy") {
			t.Fatalf("linux-idle audit hits = %v, want launcher_unhealthy", got)
		}
	})

	t.Run("missing configured agent.new launcher skips lowest load and picks machine that has it", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		setModel(t, e.s, "agent.new", ModelBinding{Provider: "launcher.codex"})
		// linux-idle no longer lists codex; the other machines still use the fixture's [codex, claude] list.
		e.f.Hub.(*fakeHub).zshrc = map[string][]proto.Launcher{"linux-idle": {{Name: "claude"}}}
		planID := createFallbackPlan(t, e, queuedFallbackTask(t, nil))

		e.s.sweepPendingPlacement(ctx)
		p := fallbackStartedOn(t, e, planID, "linux-heavy")
		if got := placementAuditHitKeys(t, p.Tasks[0].Placement, "linux-idle"); !slices.Contains(got, "launcher_missing") {
			t.Fatalf("linux-idle audit hits = %v, want launcher_missing", got)
		}
	})

	t.Run("healthy tier candidate accepted even when the default launcher is unhealthy there", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		saveTier(t, e.s, "dev", models.ModelTier{
			Launcher: "codex", Model: "m1",
			Candidates: []models.TierCandidate{{Launcher: "codex", Model: "m1"}, {Launcher: "claude", Model: "m2"}},
		})
		// The default claude launcher fails on the lowest-load machine, but the tier's first candidate codex is fine:
		// filtering the default launcher instead of the tier-resolved one would wrongly skip this machine.
		e.s.models().HealthState().Recs = map[string]*models.LauncherHealth{"linux-idle/claude": failingUsageLimit("linux-idle", "claude")}
		planID := createFallbackPlan(t, e, queuedFallbackTask(t, map[string]any{"tier": "dev"}))

		e.s.sweepPendingPlacement(ctx)
		p := fallbackStartedOn(t, e, planID, "linux-idle")
		got := placementAuditHitKeys(t, p.Tasks[0].Placement, "linux-idle")
		if slices.Contains(got, "launcher_unhealthy") || slices.Contains(got, "launcher_missing") {
			t.Fatalf("linux-idle audit hits = %v, want no launcher failure", got)
		}
	})

	// A tier task names no model: its preset's model is what starts, and both the candidate filter and the assignment
	// judge that model, so a model_route failure on another one spares the computer (#35918 review).
	failingRoute := func(model string) *models.LauncherHealth {
		return &models.LauncherHealth{Machine: "linux-idle", Launcher: "codex", State: models.HealthFailing, Kind: models.ErrKindModelRoute,
			Error: "Unknown model ID: " + model, RouteModel: model, Fails: 2, Source: models.HealthSourceCheck, CheckedAt: time.Now()}
	}
	for name, tc := range map[string]struct {
		rec  *models.LauncherHealth
		want string
	}{
		"unhealthy tier launcher skips lowest load on the per-machine tier resolution": {failingUsageLimit("linux-idle", "codex"), "linux-heavy"},
		"model_route failure on another model leaves a tier task startable":            {failingRoute("m-other"), "linux-idle"},
		"model_route failure on the tier's own model still skips the computer":         {failingRoute("m1"), "linux-heavy"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPlacementTestEnv(t)
			saveTier(t, e.s, "dev", models.ModelTier{Launcher: "codex", Model: "m1"})
			e.s.models().HealthState().Recs = map[string]*models.LauncherHealth{"linux-idle/codex": tc.rec}
			hub := e.f.Hub.(*fakeHub)
			hub.mu.Lock()
			hub.checks = map[string]proto.LauncherCheck{"linux-idle/codex": {Error: tc.rec.Error}} // an on-the-spot probe fails alike
			hub.mu.Unlock()
			planID := createFallbackPlan(t, e, queuedFallbackTask(t, map[string]any{"tier": "dev"}))

			e.s.sweepPendingPlacement(context.Background())
			p := fallbackStartedOn(t, e, planID, tc.want)
			if hit := slices.Contains(placementAuditHitKeys(t, p.Tasks[0].Placement, "linux-idle"), "launcher_unhealthy"); hit != (tc.want != "linux-idle") {
				t.Fatalf("linux-idle launcher_unhealthy hit = %v, want %v", hit, tc.want != "linux-idle")
			}
		})
	}

	t.Run("missing default launcher on every machine still starts through the assignment swap", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		setModel(t, e.s, "agent.new", ModelBinding{Provider: "launcher.codex"})
		// No candidate machine offers codex: fitLauncher swaps a missing default launcher rather than refusing, so
		// the fallback must not starve the task at the queue deadline (it keeps preferring machines that offer it).
		e.f.Hub.(*fakeHub).zshrc = map[string][]proto.Launcher{
			"linux-idle":  {{Name: "claude"}},
			"linux-heavy": {{Name: "claude"}},
		}
		planID := createFallbackPlan(t, e, queuedFallbackTask(t, nil))

		e.s.sweepPendingPlacement(ctx)
		p := fallbackStartedOn(t, e, planID, "linux-idle")
		if p.Tasks[0].Queue != nil {
			t.Fatalf("task must not starve in the queue: %+v", p.Tasks[0].Queue)
		}
	})

	t.Run("stale failing launcher record is probed on the spot and cleared", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		// The fake node answers a passing launchers.check, so launcherUnusableNow clears the stale record instead of
		// requeuing a task this healthy machine can start.
		e.s.models().HealthState().Recs = map[string]*models.LauncherHealth{"linux-idle/claude": failingOther("linux-idle", "claude")}
		_ = createFallbackPlan(t, e, queuedFallbackTask(t, nil))

		e.s.sweepPendingPlacement(ctx)
		fallbackStartedOn(t, e, "", "linux-idle")
		if !slices.Contains(e.f.Hub.(*fakeHub).checked, "linux-idle/claude") {
			t.Fatalf("no on-the-spot health probe ran for linux-idle/claude: %v", e.f.Hub.(*fakeHub).checked)
		}
	})

	t.Run("all machines unusable keeps the safe queue-and-retry behavior without starting", func(t *testing.T) {
		e := newPlacementTestEnv(t)
		ctx := context.Background()
		e.s.models().HealthState().Recs = map[string]*models.LauncherHealth{
			"linux-idle/claude":  failingUsageLimit("linux-idle", "claude"),
			"linux-heavy/claude": failingUsageLimit("linux-heavy", "claude"),
		}
		planID := createFallbackPlan(t, e, queuedFallbackTask(t, nil))

		e.s.sweepPendingPlacement(ctx)
		if starts := taskStartMachines(e.f.Hub.(*fakeHub)); len(starts) != 0 {
			t.Fatalf("no machine is usable, but started on %v", starts)
		}
		p, _ := e.s.loadPlan(ctx, planID)
		if p.Tasks[0].Queue == nil || p.Tasks[0].Queue.Key != pendingPlacementQueueKey || p.Tasks[0].Queue.Attempt != 1 {
			t.Fatalf("task with no usable machine must stay queued for retry: %+v", p.Tasks[0].Queue)
		}
		if p.Tasks[0].Queue.Reason == "" {
			t.Fatal("queued task must record why no machine matched")
		}
		for _, machine := range []string{"linux-idle", "linux-heavy"} {
			if got := placementAuditHitKeys(t, p.Tasks[0].Placement, machine); !slices.Contains(got, "launcher_unhealthy") {
				t.Fatalf("%s audit hits = %v, want launcher_unhealthy", machine, got)
			}
		}
	})
}

// TestFallbackTaskLauncherJudgesTheLauncherResolveLaunchStarts: the fallback judges a deferred task by the launcher
// ResolveLaunch will start it with, in the same order: its own launcher, its tier's pick, its direction lead's pin, the
// profile's balanced pool, then agent.new. Judging agent.new for a pinned or pooled task recommended a computer without
// the launcher the task then started with, rejected every 30s until the 30m deadline.
func TestFallbackTaskLauncherJudgesTheLauncherResolveLaunchStarts(t *testing.T) {
	pool := models.ModelTier{Launcher: "codex", Model: "m1", Balanced: true, CandidatePolicy: models.CandidatePolicyPace,
		Candidates: []models.TierCandidate{{Launcher: "codex", Model: "m1"}, {Launcher: "codex", Model: "m2"}}}
	setup := func(t *testing.T) *placementTestEnv {
		t.Helper()
		e := newPlacementTestEnv(t)
		setSettings(t, e.s, func(v *Settings) { v.Leaders = append(v.Leaders, "lead-pinned") })
		saveTiers(t, e.s, map[string]models.ModelTier{"dev": pool, "review": {Launcher: "claude", Model: "r1"}})
		if err := e.s.store().PutSetting(context.Background(), models.DirectionPinsKey, map[string]assistantwire.ModelDirectionPin{
			"lead-pinned": {Provider: "launcher.pinned", Model: "pin-model"},
		}); err != nil {
			t.Fatal(err)
		}
		return e
	}

	t.Run("resolve order", func(t *testing.T) {
		e := setup(t)
		ctx := context.Background()
		for _, tc := range []struct {
			name string
			pt   PlanTask
			want string
		}{
			{"own launcher before the pin", PlanTask{Launcher: "claude", DirectionID: "lead-pinned"}, "claude"},
			{"own tier before the pin", PlanTask{Tier: "review", DirectionID: "lead-pinned"}, "claude"},
			{"direction pin before the balanced pool", PlanTask{DirectionID: "lead-pinned"}, "pinned"},
			{"no pin: the balanced pool", PlanTask{DirectionID: "not-a-lead"}, "codex"},
			{"nothing chosen: the balanced pool", PlanTask{}, "codex"},
		} {
			got, err := e.s.fallbackTaskLauncher(ctx, tc.pt, "linux-idle")
			if err != nil || got != tc.want {
				t.Fatalf("%s: fallbackTaskLauncher = %q, %v; want %q", tc.name, got, err, tc.want)
			}
		}
		saveTiers(t, e.s, map[string]models.ModelTier{"dev": {Launcher: "codex", Model: "m1"}})
		if got, err := e.s.fallbackTaskLauncher(ctx, PlanTask{}, "linux-idle"); err != nil || got != "claude" {
			t.Fatalf("no balanced pool: fallbackTaskLauncher = %q, %v; want the agent.new launcher claude", got, err)
		}
	})

	t.Run("pooled task skips a computer without the pool's launcher", func(t *testing.T) {
		e := setup(t)
		ctx := context.Background()
		// linux-idle has the least load but only claude, the agent.new launcher; the task joins the codex pool.
		e.f.Hub.(*fakeHub).zshrc = map[string][]proto.Launcher{"linux-idle": {{Name: "claude"}}}
		planID := createFallbackPlan(t, e, queuedFallbackTask(t, nil))

		e.s.sweepPendingPlacement(ctx)
		p := fallbackStartedOn(t, e, planID, "linux-heavy")
		if got := placementAuditHitKeys(t, p.Tasks[0].Placement, "linux-idle"); !slices.Contains(got, "launcher_missing") {
			t.Fatalf("linux-idle audit hits = %v, want launcher_missing", got)
		}
	})
}

// TestPlacementAssignUnhealthyDefaultLauncherNamesResolvedLauncher pins the fixed_launcher_unhealthy wording for a
// task without an explicit launcher: the args carry the resolved launcher name instead of an empty field.
func TestPlacementAssignUnhealthyDefaultLauncherNamesResolvedLauncher(t *testing.T) {
	e := newPlacementTestEnv(t)
	ctx := context.Background()
	_ = e.doReq(http.MethodGet, "/api/v1/assistant/placement/pending", roleExtension, "sched-ext", "")
	planID := createFallbackPlan(t, e, queuedFallbackTask(t, nil))
	p, _ := e.s.loadPlan(ctx, planID)
	todoID := p.Tasks[0].TodoID
	e.s.models().HealthState().Recs = map[string]*models.LauncherHealth{"linux-idle/claude": failingUsageLimit("linux-idle", "claude")}

	rec := e.doReq(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", roleExtension, "sched-ext",
		`{"machine":"linux-idle","reason":"unhealthy default","version":1}`)
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, "launcher_unavailable") {
		t.Fatalf("assign = %d %s, want 422 launcher_unavailable", rec.Code, body)
	}
	if !strings.Contains(body, "claude") || strings.Contains(body, "Launcher  is") {
		t.Fatalf("error must name the resolved claude launcher, got %q", body)
	}
	if starts := taskStartMachines(e.f.Hub.(*fakeHub)); len(starts) != 0 {
		t.Fatalf("refused assignment must not start an agent: %v", starts)
	}
}

func TestTaskPlanRejectsConfirmedMissingDirectoryBeforeSaving(t *testing.T) {
	for _, tc := range []struct {
		name, machine               string
		online                      map[string]bool
		kind                        string
		confirmed, rpcFails, refuse bool
	}{
		{name: "explicit", machine: "linux-idle", online: map[string]bool{"linux-idle": true, "hub-1": true}, kind: "missing", confirmed: true, refuse: true},
		{name: "unique online with offline alternatives", online: map[string]bool{"linux-idle": true}, kind: "missing", confirmed: true, refuse: true},
		{name: "another online candidate", online: map[string]bool{"linux-idle": true, "hub-1": true}, kind: "missing", confirmed: true},
		{name: "only hub online", online: map[string]bool{"hub-1": true}, kind: "missing", confirmed: true, refuse: true},
		{name: "offline candidates", online: map[string]bool{}, kind: "missing", confirmed: true},
		{name: "legacy or timed out stat", online: map[string]bool{"linux-idle": true}, kind: "missing"},
		{name: "connection failed after discovery", online: map[string]bool{"linux-idle": true}, rpcFails: true},
		{name: "permission denied", online: map[string]bool{"linux-idle": true}, kind: "denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPlacementTestEnv(t)
			e.setDevicesOnline(tc.online)
			e.f.Hub.(*fakeHub).nodes = map[string]nodeAnswer{"fs.stat": func(_ string, raw json.RawMessage) (any, error) {
				if tc.rpcFails {
					return nil, errors.New("connection closed")
				}
				return map[string]any{"stats": []map[string]any{{
					"path": statRequestPath(t, raw), "kind": tc.kind, "missing_confirmed": tc.confirmed,
				}}}, nil
			}}
			args := fmt.Sprintf(`{"tasks":[{"title":"Check directory","prompt":"Check the files","cwd":"~/repo",
				"machine":%q,"workspace":"none","readonly":true,"user_requested":true,"goal":"Check directory"}]}`, tc.machine)
			result, err := e.s.toolTaskPlan(t.Context(), "conv_pub", json.RawMessage(args))
			if !tc.refuse {
				if err != nil {
					t.Fatal(err)
				}
				plan, err := e.s.loadPlan(t.Context(), extractPlanID(t, result))
				if err != nil || plan.Tasks[0].Queue == nil || plan.Tasks[0].Queue.Key != pendingPlacementQueueKey {
					t.Fatalf("retryable task did not queue: %#v, %v", plan, err)
				}
				return
			}
			var msg *i18n.Message
			if !errors.As(err, &msg) || msg.Key != "assistant-tasks.placement_directory_missing" ||
				msg.Args["machine"] == "" || msg.Args["directory"] == "" {
				t.Fatalf("task_plan = %q, %v; want a missing directory with the machine and path", result, err)
			}
			plans, err := e.store.TaskPlansQueued(t.Context(), time.Time{})
			if err != nil || len(plans) != 0 || len(e.s.todosOf(t.Context(), "*")) != 0 || len(e.placementEvents()) != 0 {
				t.Fatalf("rejected plan left persisted work: plans=%d, err=%v", len(plans), err)
			}
		})
	}
}

func TestPendingPlacementProjectsLatestReason(t *testing.T) {
	e := newPlacementTestEnv(t)
	ctx := t.Context()
	e.setDevicesOnline(map[string]bool{})
	result, err := e.s.toolTaskPlan(ctx, "conv_pub", json.RawMessage(`{"tasks":[{"title":"Queued directory check",
		"prompt":"Check the files","cwd":"~/repo","workspace":"none","readonly":true,"user_requested":true,
		"goal":"Check directory","placement_constraints":{"candidate_machines":["linux-idle"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	planID := extractPlanID(t, result)
	assertWait := func(detail string) {
		t.Helper()
		plan, err := e.s.loadPlan(ctx, planID)
		if err != nil {
			t.Fatal(err)
		}
		task := plan.Tasks[0]
		if task.Queue == nil || !strings.Contains(task.Queue.Reason, detail) {
			t.Fatalf("persisted wait = %+v; want %q", task.Queue, detail)
		}
		cards, err := e.s.taskCards(ctx, []FeedItem{{Kind: feedPlan, Ref: planID}}, map[string]*TaskPlan{planID: plan})
		if err != nil || len(cards) != 1 || cards[0].State != "waiting" || cards[0].Reason != task.Queue.Reason {
			t.Errorf("task card = %+v, %v; want waiting with %q", cards, err, task.Queue.Reason)
		}
		got, err := e.s.toolTodo(ctx, "hub-1", "conv_pub", "todo_get", json.RawMessage(fmt.Sprintf(`{"id":%q}`, task.TodoID)))
		if err != nil || !strings.Contains(got, task.Queue.Reason) {
			t.Errorf("todo_get = %q, %v; want %q", got, err, task.Queue.Reason)
		}
		snapshot := prompts.RenderSnapshot(prompts.Snapshot{Tasks: e.s.snapshotTasks(ctx, "")})
		if !strings.Contains(snapshot, task.Queue.Reason) {
			t.Errorf("snapshot does not contain %q: %s", task.Queue.Reason, snapshot)
		}
	}
	assertWait(i18n.T(e.s.lang(ctx), "assistant-tasks.placement_waiting"))
	e.s.sweepPendingPlacement(ctx)
	assertWait("Linux Idle: " + i18n.T(e.s.lang(ctx), "assistant-tasks.placement_hit_offline"))
	e.setDevicesOnline(map[string]bool{"linux-idle": true})
	e.f.Hub.(*fakeHub).nodes = map[string]nodeAnswer{"fs.stat": func(_ string, raw json.RawMessage) (any, error) {
		return directoryStats(statRequestPath(t, raw), "missing"), nil
	}}
	e.advance(pendingPlacementRetryInterval)
	e.s.sweepPendingPlacement(ctx)
	assertWait("Linux Idle: " + i18n.T(e.s.lang(ctx), "assistant-tasks.placement_hit_directory_missing"))
}

// A queued task parked on a resource line starts on the first sweep after a time window relaxes that line, without
// waiting for its ordinary NextAt retry: the queue's read-only line check evaluates the window in force now.
func TestAdmissionQueuePullsForwardWhenWindowRelaxes(t *testing.T) {
	s, _, d := admissionHub(t)
	healthyIdle(d)
	dayMemory, nightMemory := int64(32<<30), int64(1<<30)
	cfg := AdmissionSettings{Timezone: "UTC", Windows: []AdmissionWindow{
		{Name: "day", Start: "09:00", End: "18:00", MinMemoryBytes: &dayMemory},
		{Name: "night", Start: "18:00", End: "09:00", MinMemoryBytes: &nightMemory},
	}}
	s.admission.mu.Lock()
	s.admission.cached, s.admission.at = &cfg, time.Now()
	s.admission.mu.Unlock()
	s.placementSched.now = func() time.Time { return time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC) }

	pt := PlanTask{Machine: "idle", Launcher: "work", TodoID: "todo-window"}
	q := &TaskQueue{Key: "assistant-tasks.admission_memory", NextAt: time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)}
	if s.admissionLineClear(t.Context(), s.placementNow(), pt, q) {
		t.Fatal("inside the strict window the memory line must still refuse")
	}
	// 18:30 UTC is the relaxed overnight window: the same queued task's line now passes before NextAt.
	s.placementSched.now = func() time.Time { return time.Date(2026, 1, 5, 18, 30, 0, 0, time.UTC) }
	if !s.admissionLineClear(t.Context(), s.placementNow(), pt, q) {
		t.Fatal("the relaxed window must clear the queued line")
	}
}
