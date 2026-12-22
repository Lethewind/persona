package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// task_plan refuses, when it is submitted, a plan whose Start card would show a task nobody can start, and names what
// the task's computer does take; it no longer refuses a task its card can start. These are the review's cases (a plain
// Codex task with capability=full, the refusal text for workspace and plan, a task that names only a permission mode,
// a machine-free task where no computer can start it), on real Postgres.

// multiDevicePermHub answers launchers.list per computer.
type multiDevicePermHub struct {
	*permTestHub
	perDevice map[string][]proto.Launcher
}

func (h *multiDevicePermHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == w.DeviceLaunchersList {
		var in struct {
			Source string `json:"source"`
		}
		_ = json.Unmarshal(p.Params, &in)
		if in.Source == proto.ExternalLauncherSource {
			return json.Marshal(models.LauncherListing{Source: proto.ExternalLauncherSource, Launchers: []proto.Launcher{}})
		}
		h.mu.Lock()
		list := slices.Clone(h.perDevice[p.Device])
		h.mu.Unlock()
		if len(list) > 0 {
			return json.Marshal(map[string]any{"launchers": list})
		}
	}
	return h.permTestHub.DeviceCall(ctx, p)
}

func setupMultiDevicePermService(t *testing.T, hub *multiDevicePermHub, adm map[string]any) *assistant.Service {
	t.Helper()
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "conv1",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	if adm != nil {
		if err := database.PutSetting(t.Context(), "assistant.admission", adm); err != nil {
			t.Fatal(err)
		}
	}
	svc := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return database },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(svc.Close)
	return svc
}

func savedPlanIDs(t *testing.T, svc *assistant.Service) []string {
	t.Helper()
	body := permHTTP(t, svc, http.MethodGet, "/api/v1/task-plans", nil, "", http.StatusOK)
	var list struct {
		Plans []struct {
			ID string `json:"id"`
		} `json:"plans"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range list.Plans {
		ids = append(ids, p.ID)
	}
	return ids
}

func planReview(t *testing.T, svc *assistant.Service, planID string) w.PlanPermissionReview {
	t.Helper()
	raw := permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-preview", map[string]any{}, "", http.StatusOK)
	var rev w.PlanPermissionReview
	if err := json.Unmarshal(raw, &rev); err != nil {
		t.Fatal(err)
	}
	return rev
}

func refusedPlan(t *testing.T, svc *assistant.Service, hub *permTestHub, err error, out string, wants ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("task_plan accepted a task its card cannot start: %s", out)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal = %q, want it to say %q", err, want)
		}
	}
	if ids := savedPlanIDs(t, svc); len(ids) != 0 {
		t.Fatalf("a refused plan was saved: %v", ids)
	}
	if starts := hub.startedList(); len(starts) != 0 {
		t.Fatalf("a refused plan started %v", starts)
	}
}

// A Codex launcher with Full access and a task that names capability=full and no permission mode: the task settles Full
// access, its card can start it, and it starts in bypassPermissions. It used to settle the hub's default mode, which
// its card could not confirm, and task_plan then refused it saying it should ask for Full access.
func TestTaskPlanCapabilityFullStartsCodexInFullAccess(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "codex", Agent: "codex"})
	svc, _ := setupPermService(t, hub)
	out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title": "Codex full work", "prompt": "Run full access", "machine": "box", "cwd": "/code/app",
			"launcher": "codex", "capability": "full", "role": "worker", "done_when": []string{"Done"},
		}},
	})
	if err != nil {
		t.Fatalf("task_plan refused a Codex task with capability=full: %v", err)
	}
	ids := savedPlanIDs(t, svc)
	if len(ids) != 1 {
		t.Fatalf("plans = %v (%s)", ids, out)
	}
	rev := planReview(t, svc, ids[0])
	if p := rev.Permissions[0]; rev.ReadyCount != 1 || p.Reason != "" || p.Effective != proto.ModeBypass || p.Agent != "codex" {
		t.Fatalf("card review = %+v, want Codex ready in %s", rev, proto.ModeBypass)
	}
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+ids[0]+"/permission-start", map[string]any{"permissions": rev.Permissions}, "", http.StatusOK)
	waitWorkspaceCond(t, "Codex Full access start", func() bool { return len(hub.startedList()) == 1 })
	if got := hub.startedList()[0]["permission_mode"]; got != proto.ModeBypass {
		t.Fatalf("started in %v, want %s", got, proto.ModeBypass)
	}
}

// The refusal names the capability the task asked, as asked (plan, not readonly), and everything the computer's
// launcher takes, Full access included where the card would offer only what the capability asked allows.
func TestTaskPlanRefusalNamesWhatTheComputerTakes(t *testing.T) {
	t.Run("workspace on Codex", func(t *testing.T) {
		hub := newPermTestHub(proto.Launcher{Name: "codex", Agent: "codex"})
		svc, _ := setupPermService(t, hub)
		out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{
			"tasks": []map[string]any{{
				"title": "Journal", "prompt": "Write a journal", "machine": "box", "cwd": "/code/app",
				"launcher": "codex", "capability": "workspace", "role": "worker", "done_when": []string{"Done"},
			}},
		})
		refusedPlan(t, svc, hub, err, out, "task 1: ", "codex on box runs Codex", "default (capability=workspace)",
			"capability=readonly (plan), capability=full (bypassPermissions)")
	})
	t.Run("plan on a Codex launcher without plan", func(t *testing.T) {
		hub := newPermTestHub(proto.Launcher{Name: "codex", Agent: "codex", PermissionModes: proto.PermissionModeSetOf(proto.ModeBypass)})
		svc, _ := setupPermService(t, hub)
		out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{
			"tasks": []map[string]any{{
				"title": "Plan work", "prompt": "Plan changes", "machine": "box", "cwd": "/code/app",
				"launcher": "codex", "capability": "plan", "role": "worker", "done_when": []string{"Done"},
			}},
		})
		refusedPlan(t, svc, hub, err, out, "task 1: ", "plan (capability=plan)", "capability=full (bypassPermissions)")
		if strings.Contains(err.Error(), "capability=readonly") {
			t.Fatalf("refusal = %q names readonly for a task that asked capability=plan", err)
		}
	})
}

// A plan with one task nobody can start is refused whole: nothing is saved or started. A task that names only a
// permission mode (no capability) is judged too: Codex cannot confirm a named default.
func TestTaskPlanRefusesAWholePlanForOneUnstartableTask(t *testing.T) {
	t.Run("a named capability", func(t *testing.T) {
		hub := newPermTestHub(
			proto.Launcher{Name: "claude", Agent: "claude"},
			proto.Launcher{Name: "codex", Agent: "codex", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)},
		)
		svc, _ := setupPermService(t, hub)
		out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": []map[string]any{
			{"title": "T1 valid full", "prompt": "Do 1", "machine": "box", "launcher": "claude", "capability": "full", "workspace": "scratch", "role": "worker", "done_when": []string{"Done"}},
			{"title": "T2 bad codex full", "prompt": "Do 2", "machine": "box", "launcher": "codex", "capability": "full", "cwd": "/code/app", "role": "worker", "done_when": []string{"Done"}},
			{"title": "T3 valid workspace", "prompt": "Do 3", "machine": "box", "launcher": "claude", "capability": "workspace", "cwd": "/code/app", "role": "worker", "done_when": []string{"Done"}},
		}})
		refusedPlan(t, svc, hub, err, out, "task 2: ", "bypassPermissions (capability=full)", "Persona can confirm no start there")
	})
	t.Run("a named permission mode", func(t *testing.T) {
		hub := newPermTestHub(
			proto.Launcher{Name: "claude", Agent: "claude"},
			proto.Launcher{Name: "codex", Agent: "codex"},
		)
		svc, _ := setupPermService(t, hub)
		out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": []map[string]any{
			{"title": "T1 perm-only", "prompt": "Do 1", "machine": "box", "launcher": "codex", "permission": proto.ModeDefault, "cwd": "/code/app", "role": "worker", "done_when": []string{"Done"}},
			{"title": "T2 valid named cap", "prompt": "Do 2", "machine": "box", "launcher": "claude", "capability": "full", "workspace": "scratch", "role": "worker", "done_when": []string{"Done"}},
		}})
		refusedPlan(t, svc, hub, err, out, "task 1: ", "codex on box runs Codex", "default (permission source: explicit)", "capability=full (bypassPermissions)")
	})
}

// A hub-side launcher entry still decides by its agent: a herdr-hosted Claude Code one with a listed set starts in
// Full access, while a Codex one whose list lacks Allow all is refused.
func TestTaskPlanCapabilityWithLauncherOverride(t *testing.T) {
	t.Run("herdr Claude Code with listed modes starts in Full access", func(t *testing.T) {
		hub := newPermTestHub(proto.Launcher{Name: "claude", DisplayName: "Claude Code"})
		hub.devices[1].Engine = proto.EngineHerdr
		hub.hello.Models.Launchers = map[string][]w.ConfiguredLauncher{"box": {{
			Launcher:  proto.Launcher{Name: "claude-team", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, "acceptEdits")},
			AgentType: "claude",
		}}}
		svc, _ := setupPermService(t, hub)
		planID := createPlanID(t, svc, []map[string]any{{
			"title": "Override Claude", "prompt": "Run task", "machine": "box", "cwd": "/code/app", "launcher": "claude-team", "capability": "full",
		}})
		rev := planReview(t, svc, planID)
		if p := rev.Permissions[0]; rev.ReadyCount != 1 || p.Reason != "" || p.Effective != proto.ModeBypass || p.Launcher != "claude-team" || p.Agent != "claude" {
			t.Fatalf("herdr custom Claude Code review = %+v", rev)
		}
		permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"permissions": rev.Permissions}, "", http.StatusOK)
		waitWorkspaceCond(t, "custom Claude Code start", func() bool { return len(hub.startedList()) == 1 })
		if got := hub.startedList()[0]["permission_mode"]; got != proto.ModeBypass {
			t.Fatalf("started in %v, want %s", got, proto.ModeBypass)
		}
	})
	t.Run("a Codex entry without Allow all is refused", func(t *testing.T) {
		hub := newPermTestHub(proto.Launcher{Name: "claude", Agent: "claude"})
		hub.hello.Models.Launchers = map[string][]w.ConfiguredLauncher{"box": {{
			Launcher:  proto.Launcher{Name: "codex-capped", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)},
			AgentType: "codex",
		}}}
		svc, _ := setupPermService(t, hub)
		out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
			"title": "Override Codex", "prompt": "Run task", "machine": "box", "cwd": "/code/app", "launcher": "codex-capped", "capability": "full",
			"role": "worker", "done_when": []string{"Done"},
		}}})
		refusedPlan(t, svc, hub, err, out, "codex-capped on box", "bypassPermissions (capability=full)")
	})
}

// The original report's shape: a task that names neither a capability nor a permission mode, on Codex, with the hub's
// default mode. Codex's own settings decide a mode Persona cannot confirm there, as they do without the card, so the
// card shows the task as the Agent's own settings and starts it instead of leaving a pending row nobody can start.
func TestTaskPlanHubDefaultOnCodexStartsFromItsCard(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "codex", Agent: "codex"})
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server", "main": "conv1", "done_delay_ms": 1, "default_permission_mode": proto.ModeDefault,
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
	t.Cleanup(svc.Close)
	planID := createPlanID(t, svc, []map[string]any{{
		"title": "Hub default", "prompt": "Run task", "machine": "box", "cwd": "/code/app", "launcher": "codex",
	}})
	rev := planReview(t, svc, planID)
	if p := rev.Permissions[0]; rev.ReadyCount != 1 || rev.BlockedCount != 0 || p.Reason != "" || p.Source != "native" {
		t.Fatalf("card review = %+v, want the task ready on the Agent's own settings", rev)
	}
	permHTTP(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"permissions": rev.Permissions}, "", http.StatusOK)
	waitWorkspaceCond(t, "Codex start from the card", func() bool { return len(hub.startedList()) == 1 })
}

// A machine-free task whose only allowed computer (candidate_machines) is offline is kept: its card waits for that
// computer, as before this check, rather than being refused for an online one the task may not go to.
func TestTaskPlanKeepsAMachineFreeTaskWhoseOnlyCandidateIsOffline(t *testing.T) {
	base := newPermTestHub()
	base.devices = []assistant.Device{
		{ID: "server", Name: "Server", Home: "/home/server", Online: true, Reachable: true},
		{ID: "box1", Name: "Box1", Home: "/home/me", Online: false, Reachable: false},
	}
	hub := &multiDevicePermHub{permTestHub: base, perDevice: map[string][]proto.Launcher{
		"server": {{Name: "codex", Agent: "codex", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}},
	}}
	svc := setupMultiDevicePermService(t, hub, map[string]any{"enabled": true})
	out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Run on offline box1", "prompt": "Do work", "cwd": "/code/app", "launcher": "codex", "capability": "full",
		"role": "worker", "done_when": []string{"Done"}, "placement_constraints": map[string]any{"candidate_machines": []string{"box1"}},
	}}})
	if err != nil {
		t.Fatalf("task_plan refused a task for a computer it may not go to: %v", err)
	}
	if ids := savedPlanIDs(t, svc); len(ids) != 1 {
		t.Fatalf("plans = %v (%s)", ids, out)
	}
}

// Terminal Antigravity in a named default is refused: its pane passes no flag for default, so its local settings
// would decide. The refusal names accept-edits and Allow all, the modes its pane does pass.
func TestTaskPlanRefusesTerminalAgyInADefaultItsPaneCannotPass(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "agy", Source: "zshrc", Agent: "agy"})
	hub.devices[1].Engine = proto.EngineHerdr
	svc, _ := setupPermService(t, hub)
	out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Terminal agy default", "prompt": "Run agy default", "machine": "box", "cwd": "/code/app", "launcher": "agy",
		"permission": proto.ModeDefault, "role": "worker", "done_when": []string{"Done"},
	}}})
	refusedPlan(t, svc, hub, err, out, "task 1: agy on box", "Persona cannot start in default",
		"capability=workspace (acceptEdits), capability=full (bypassPermissions)")
}

// An unproven wrapper of Claude Code is offered nothing in a refusal: whatever it asked, its rows are only ever
// unverified, so read-only is not suggested, and the refusal names no empty agent.
func TestTaskPlanRefusalOffersAnUnprovenWrapperNothing(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "cc-wrap", Source: "zshrc"})
	hub.devices[1].Engine = proto.EngineHerdr
	svc, _ := setupPermService(t, hub)
	out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Wrapper over ceiling", "prompt": "Fix prices", "machine": "box", "cwd": "/code/app", "launcher": "cc-wrap",
		"permission": proto.ModeBypass, "capability": "workspace", "role": "worker", "done_when": []string{"Done"},
	}}})
	refusedPlan(t, svc, hub, err, out, "task 1: cc-wrap on box", "Persona can confirm no start there")
	if strings.Contains(err.Error(), "capability=readonly") || strings.Contains(err.Error(), "runs ,") {
		t.Fatalf("refusal = %q offers read-only or names an empty agent", err)
	}
}

// A plain capability=workspace on terminal Antigravity settles accept-edits, the workspace mode its pane passes
// (--mode accept-edits), and its card can start it. It used to settle default, which the pane passes no flag for, and
// was then refused with advice to ask for capability=workspace.
func TestTaskPlanTerminalAgyWorkspaceSettlesAcceptEdits(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "agy", Source: "zshrc", Agent: "agy"})
	hub.devices[1].Engine = proto.EngineHerdr
	svc, _ := setupPermService(t, hub)
	planID := createPlanID(t, svc, []map[string]any{{
		"title": "Terminal agy workspace", "prompt": "Run agy", "machine": "box", "cwd": "/code/app", "launcher": "agy", "capability": "workspace",
	}})
	if rev := planReview(t, svc, planID); rev.ReadyCount != 1 || rev.Permissions[0].Reason != "" || rev.Permissions[0].Effective != "acceptEdits" {
		t.Fatalf("terminal agy workspace card = %+v, want ready in acceptEdits", rev)
	}
}

// Claude Code on Orca takes the four modes the Orca bridge passes for it, which its launcher lists none of by
// protocol: capability=full plans and its card can start it in Allow all. (That a refusal on Orca offers no read-only,
// which the bridge refuses, is permconfirm's TestRefusalOffersOnlyWhatAStartConfirms: this harness proves no agent but
// Claude Code.)
func TestTaskPlanOrcaTakesWhatItsBridgePasses(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "orca-claude", Source: proto.EngineOrca, Agent: "claude"})
	hub.devices[1].Engine = proto.EngineOrca
	hub.hello.Models.Launchers = map[string][]w.ConfiguredLauncher{"box": {{
		Launcher: proto.Launcher{Name: "orca-claude", Source: proto.EngineOrca}, AgentType: "claude",
	}}}
	svc, _ := setupPermService(t, hub)
	planID := createPlanID(t, svc, []map[string]any{{
		"title": "Orca Claude full", "prompt": "Run full", "machine": "box", "cwd": "/code/app", "launcher": "orca-claude", "capability": "full",
	}})
	if rev := planReview(t, svc, planID); rev.ReadyCount != 1 || rev.Permissions[0].Reason != "" || rev.Permissions[0].Effective != proto.ModeBypass {
		t.Fatalf("orca-claude card = %+v, want ready in Allow all", rev)
	}
}

// An explicit capability=readonly is judged too: a read-only task that waits for the owner's Start (here an outward
// owner step) on a Codex launcher whose list has no plan mode is refused, naming capability=readonly as asked.
func TestTaskPlanRefusesReadonlyWhereNoPlanModeStarts(t *testing.T) {
	hub := newPermTestHub(proto.Launcher{Name: "codex", Agent: "codex", PermissionModes: proto.PermissionModeSetOf(proto.ModeBypass)})
	svc, _ := setupPermService(t, hub)
	out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Read", "prompt": "Read the code", "machine": "box", "cwd": "/code/app", "launcher": "codex", "capability": "readonly",
		"readonly": true, "role": "worker", "goal": "Findings", "owner_step": "outward",
	}}})
	refusedPlan(t, svc, hub, err, out, "task 1: ", "plan (capability=readonly)", "capability=full (bypassPermissions)")
}
