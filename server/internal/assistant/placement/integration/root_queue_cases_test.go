package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The tests below moved out of the assistant root package so their coverage lives with the placement component.
// They drive the Service through the same MCP tool and HTTP surface external schedulers use.

type queuePlanReroute struct {
	FromMachine string `json:"from_machine"`
	ToMachine   string `json:"to_machine"`
	Reason      string `json:"reason"`
}

type queuePlanTask struct {
	Machine              string                              `json:"machine"`
	Cwd                  string                              `json:"cwd"`
	MachinePolicy        string                              `json:"machine_policy"`
	Queue                *queuePlanQueue                     `json:"queue"`
	PlacementConstraints *assistantwire.PlacementConstraints `json:"placement_constraints"`
	Placement            *queuePlanAudit                     `json:"placement,omitempty"`
	Reroute              *queuePlanReroute                   `json:"reroute,omitempty"`
}

type queuePlanQueue struct {
	Key       string `json:"key"`
	Placement *struct {
		Version int `json:"version"`
	} `json:"placement_wait"`
}

type queuePlanAudit struct {
	Choice    string `json:"choice"`
	Target    string `json:"target"`
	ReasonKey string `json:"reason_key"`
}

type queuePlacementRecord struct {
	ID        string `json:"id"`
	Choice    string `json:"choice"`
	ReasonKey string `json:"reason_key"`
	Reason    string `json:"reason"`
}

func newQueuePlacementService(t *testing.T, health ...models.LauncherHealth) (*assistant.Service, *intTestHub, *intTestDevices, *intMemStore) {
	t.Helper()
	return newQueuePlacementServiceAdm(t, map[string]any{"enabled": true}, nil, health...)
}

func newQueuePlacementServiceAdm(t *testing.T, adm map[string]any, seed func(*intMemStore), health ...models.LauncherHealth) (*assistant.Service, *intTestHub, *intTestDevices, *intMemStore) {
	t.Helper()
	svc, hub, devs, st := newIntegrationServiceSeeded(t, adm, seed, health...)
	home := map[string]string{
		"linux-idle":  "/home/linux",
		"linux-heavy": "/home/linux",
		"mac-1":       "/Users/dev",
	}
	osName := map[string]string{"linux-idle": "linux", "linux-heavy": "linux", "mac-1": "darwin"}
	devs.extraIDs = append(devs.extraIDs, "linux-idle", "linux-heavy", "mac-1")
	for _, id := range []string{"linux-idle", "linux-heavy", "mac-1"} {
		hub.devices = append(hub.devices, assistant.Device{
			ID: id, Name: id, Kind: "remote", Home: home[id], Online: true, Reachable: true, ClaudeVersion: "2.1.0",
		})
		devs.machines[id] = &proto.Machine{
			ID: id, Name: id, Kind: "remote", OS: osName[id], Arch: "amd64", Online: true,
			System: &proto.System{OS: osName[id], Arch: "amd64", Cores: 8, Memory: 32 * testGiB},
		}
		devs.samples[id] = makeSample(0.5, 32, 6, 0)
		hub.launchers[id] = []proto.Launcher{
			{Name: "codex", Agent: "codex", Source: "persona"},
			{Name: "claude", Agent: "claude", Source: "persona"},
			{Name: "traex", Agent: "traex", Source: "persona"},
		}
	}
	devs.samples["linux-heavy"] = makeSample(4.0, 32, 20, 2)
	devs.samples["mac-1"] = makeSample(1.0, 32, 8, 1)
	return svc, hub, devs, st
}

func queuePlanID(t *testing.T, st *intMemStore) string {
	t.Helper()
	st.mu.Lock()
	defer st.mu.Unlock()
	var latest db.TaskPlanRow
	for _, row := range st.plans {
		if latest.ID == "" || row.CreatedAt.After(latest.CreatedAt) {
			latest = row
		}
	}
	if latest.ID == "" {
		t.Fatal("no task plan persisted")
	}
	return latest.ID
}

func queuePlanTasks(t *testing.T, st *intMemStore, planID string) []queuePlanTask {
	t.Helper()
	row, err := st.TaskPlan(context.Background(), planID)
	if err != nil {
		t.Fatal(err)
	}
	var tasks []queuePlanTask
	if err := json.Unmarshal(row.Tasks, &tasks); err != nil {
		t.Fatal(err)
	}
	return tasks
}

func queuePost(t *testing.T, svc *assistant.Service, path, body string, role, ext string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set(assistant.RoleHeader, role)
	if ext != "" {
		req.Header.Set(assistant.ExtensionHeader, ext)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func queueGet(t *testing.T, svc *assistant.Service, path, ext string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(assistant.RoleHeader, "extension")
	if ext != "" {
		req.Header.Set(assistant.ExtensionHeader, ext)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func activatePlacementLease(t *testing.T, svc *assistant.Service) {
	t.Helper()
	if rec := queueGet(t, svc, "/api/v1/assistant/placement/pending", "sched-ext"); rec.Code != http.StatusOK {
		t.Fatalf("GET pending = %d %s", rec.Code, rec.Body.String())
	}
}

// startQueueTask creates the plan through the task_plan MCP tool and starts it through the HTTP start route.
func startQueueTask(t *testing.T, svc *assistant.Service, st *intMemStore, args string) string {
	t.Helper()
	res := svc.Tool(context.Background(), assistant.ToolCall{
		MachineID: "hub-box", SessionID: "main-sess", Name: "task_plan", Arguments: json.RawMessage(args),
	})
	if res.IsError {
		t.Fatalf("task_plan: %s", toolText(res))
	}
	planID := queuePlanID(t, st)
	rec := queuePost(t, svc, "/api/v1/task-plans/"+planID+"/start", "{}", "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("plan start = %d %s", rec.Code, rec.Body.String())
	}
	return planID
}

func pendingTodoID(t *testing.T, svc *assistant.Service) string {
	t.Helper()
	rec := queueGet(t, svc, "/api/v1/assistant/placement/pending", "sched-ext")
	if rec.Code != http.StatusOK {
		t.Fatalf("pending = %d %s", rec.Code, rec.Body.String())
	}
	var pending struct {
		Tasks []assistantwire.PlacementPendingTask `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pending); err != nil || len(pending.Tasks) != 1 {
		t.Fatalf("pending = %d %s", rec.Code, rec.Body.String())
	}
	return string(pending.Tasks[0].TodoID)
}

func drainStarts(hub *intTestHub) {
	for {
		select {
		case <-hub.starts:
		default:
			return
		}
	}
}

func waitQueueStart(t *testing.T, hub *intTestHub, want string) {
	t.Helper()
	select {
	case got := <-hub.starts:
		if got != want {
			t.Fatalf("started on %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for start on %s", want)
	}
}

func waitSessionStart(t *testing.T, hub *intTestHub) {
	t.Helper()
	select {
	case <-hub.sessionStartCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for session.start")
	}
}

func assertNoQueueStart(t *testing.T, hub *intTestHub) {
	t.Helper()
	select {
	case got := <-hub.starts:
		t.Fatalf("unexpected start on %s", got)
	case <-time.After(250 * time.Millisecond):
	}
}

func confirmQueueSession(t *testing.T, svc *assistant.Service, hub *intTestHub, device string) {
	t.Helper()
	hub.mu.Lock()
	hub.sessions[device] = append(hub.sessions[device], proto.Session{
		SessionID: "worker-1", Status: proto.StatusWorking, Cwd: "/home/linux/repo",
	})
	hub.mu.Unlock()
	svc.FleetUp(context.Background())
}

func waitQueuePlacementChoice(t *testing.T, st *intMemStore, planID, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		tasks := queuePlanTasks(t, st, planID)
		if len(tasks) > 0 && tasks[0].Placement != nil && tasks[0].Placement.Choice == want {
			return
		}
		select {
		case <-st.planUpdated:
		case <-deadline:
			tasks := queuePlanTasks(t, st, planID)
			t.Fatalf("placement choice not recorded: %+v", tasks)
		}
	}
}

func onlyPlacementAudit(t *testing.T, st *intMemStore) queuePlacementRecord {
	t.Helper()
	st.mu.Lock()
	rows := append([]db.PlacementRow(nil), st.placements...)
	st.mu.Unlock()
	if len(rows) == 0 {
		t.Fatal("no placement rows")
	}
	// The in-memory store appends each decision revision; the audit identity is one placement ID.
	var id string
	for _, row := range rows {
		if id == "" {
			id = row.ID
		} else if row.ID != id {
			t.Fatalf("placement rows use different IDs: %+v", rows)
		}
	}
	var p queuePlacementRecord
	if err := json.Unmarshal(rows[len(rows)-1].Decision, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTaskPlanExplicitMachineKeepsBackwardCompatibility(t *testing.T) {
	svc, hub, _, st := newQueuePlacementService(t)
	drainStarts(hub)
	planID := startQueueTask(t, svc, st, `{"tasks":[{"title":"Run explicit check","prompt":"Inspect repository files","machine":"linux-idle","cwd":"~/repo","role":"worker","readonly":true,"goal":"Confirm layout","user_requested":true,"why":"Explicit target requested"}]}`)
	tasks := queuePlanTasks(t, st, planID)
	if got := tasks[0]; got.Machine != "linux-idle" || got.Cwd != "/home/linux/repo" || !placement.IsFixed(got.MachinePolicy) {
		t.Fatalf("explicit machine plan altered: %+v", got)
	}
	if tasks[0].Queue != nil && tasks[0].Queue.Key == "pending_placement" {
		t.Fatalf("explicit machine task must not enter pending_placement: %+v", tasks[0].Queue)
	}
	waitQueueStart(t, hub, "linux-idle")
}

func TestTaskPlanOptionalMachineConstraintsValidationAndPersistence(t *testing.T) {
	svc, hub, devs, st := newQueuePlacementService(t)
	activatePlacementLease(t, svc)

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
			res := svc.Tool(context.Background(), assistant.ToolCall{
				MachineID: "hub-box", SessionID: "main-sess", Name: "task_plan", Arguments: json.RawMessage(tc.args),
			})
			if !res.IsError || !strings.Contains(toolText(res), tc.want) {
				t.Fatalf("got err=%+v, want substring %q", res, tc.want)
			}
		})
	}

	planID := startQueueTask(t, svc, st, `{"tasks":[{"title":"Auto placed task","prompt":"Secret task prompt never shown to scheduler","cwd":"~/repo","launcher":"codex","role":"worker","readonly":true,"goal":"Inspect codebase","user_requested":true,"why":"Any healthy Linux worker","placement_constraints":{"os":"LINUX","capabilities":["GPU","linux"],"workload":"HEAVY","candidate_machines":["linux-idle","linux-heavy"]}}]}`)
	tasks := queuePlanTasks(t, st, planID)
	pt := tasks[0]
	if pt.Machine != "" || pt.Cwd != "~/repo" {
		t.Fatalf("machine/cwd should be deferred: machine=%q cwd=%q", pt.Machine, pt.Cwd)
	}
	if pt.Queue == nil || pt.Queue.Key != "pending_placement" || pt.Queue.Placement == nil || pt.Queue.Placement.Version != 1 {
		t.Fatalf("pending_placement queue not persisted: %+v", pt.Queue)
	}
	if pt.PlacementConstraints == nil || pt.PlacementConstraints.OS != "linux" || pt.PlacementConstraints.Workload != "heavy" {
		t.Fatalf("placement_constraints not normalized: %+v", pt.PlacementConstraints)
	}
	// Restart: a second Service over the same persisted store reads the plan through the public plan API,
	// which deserializes the row with the product's own read code.
	svcRestart := newQueuePlacementServiceFromStore(t, hub, devs, st)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/task-plans/"+planID, nil)
	rec := httptest.NewRecorder()
	svcRestart.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("restart plan = %d %s", rec.Code, rec.Body.String())
	}
	var restarted struct {
		Plan struct {
			Tasks []struct {
				Queue *struct {
					Key       string `json:"key"`
					Placement *struct {
						Version int `json:"version"`
					} `json:"placement_wait"`
				} `json:"queue"`
				PlacementConstraints *assistantwire.PlacementConstraints `json:"placement_constraints"`
			} `json:"tasks"`
		} `json:"plan"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &restarted); err != nil || len(restarted.Plan.Tasks) != 1 {
		t.Fatalf("restart plan tasks = %+v, %s", restarted, rec.Body.String())
	}
	rpt := restarted.Plan.Tasks[0]
	if rpt.Queue == nil || rpt.Queue.Key != "pending_placement" ||
		rpt.Queue.Placement == nil || rpt.Queue.Placement.Version != 1 ||
		rpt.PlacementConstraints == nil || rpt.PlacementConstraints.OS != "linux" {
		t.Fatalf("pending_placement lost after restart reload: %+v", rpt)
	}
	assertNoQueueStart(t, hub)
}

// newQueuePlacementServiceFromStore simulates a hub restart: a fresh Service reuses the persisted store, hub and devices.
func newQueuePlacementServiceFromStore(t *testing.T, hub *intTestHub, devs *intTestDevices, st *intMemStore) *assistant.Service {
	t.Helper()
	return assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
	})
}

func TestProactiveSpillBeforeRefusalHonorsPlacementPins(t *testing.T) {
	for _, tc := range []struct {
		name, spill, policy, workspace, want                                  string
		smallGap, dedicatedTarget, dedicatedSource, sourceOnly, sourceRefused bool
	}{
		{name: "clear winner moves", spill: "proactive", want: "linux-idle"},
		{name: "small gap stays", spill: "proactive", want: "hub-box", smallGap: true},
		{name: "fixed stays", spill: "proactive", policy: "fixed", want: "hub-box"},
		{name: "existing workspace stays", spill: "proactive", workspace: "existing", want: "hub-box"},
		{name: "off stays", spill: "off", want: "hub-box"},
		{name: "on refusal stays before refusal", spill: "on_refusal", want: "hub-box"},
		{name: "dedicated target stays isolated", spill: "proactive", want: "hub-box", dedicatedTarget: true},
		{name: "dedicated source cannot spill", spill: "proactive", want: "hub-box", dedicatedSource: true, sourceRefused: true},
		{name: "source only candidate list stays", spill: "proactive", want: "hub-box", sourceOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adm := map[string]any{"enabled": true, "dynamic_slots": "on", "spill": tc.spill}
			if tc.dedicatedTarget || tc.dedicatedSource {
				id := "linux-idle"
				if tc.dedicatedSource {
					id = "hub-box"
				}
				adm["machines"] = map[string]any{id: map[string]any{"dedicated_capabilities": []string{"gpu"}}}
			}
			svc, hub, devs, st := newQueuePlacementServiceAdm(t, adm, nil)
			devs.samples["hub-box"] = makeSample(6.5, 32, 12, 1)
			if tc.smallGap {
				devs.samples["linux-idle"] = makeSample(6.5, 32, 12, 1)
			} else {
				devs.samples["linux-idle"] = makeSample(0.5, 32, 12, 0)
			}
			task := map[string]any{
				"title": "Portable admission check", "prompt": "Run the requested checks", "cwd": "/home/linux/repo",
				"machine": "hub-box", "role": "worker", "readonly": true,
				"goal": "Verify admission placement", "user_requested": true, "why": "Exercise dynamic spill",
				"placement_constraints": map[string]any{"candidate_machines": []string{"hub-box", "linux-idle"}},
			}
			if tc.sourceOnly {
				task["placement_constraints"] = map[string]any{"candidate_machines": []string{"hub-box"}}
			}
			if tc.dedicatedTarget {
				delete(task, "placement_constraints")
				for i := range hub.devices {
					id := hub.devices[i].ID
					if id != "hub-box" && id != "linux-idle" {
						hub.devices[i].Reachable = false
					}
				}
			}
			if tc.policy != "" {
				task["machine_policy"] = tc.policy
			}
			if tc.workspace == "existing" {
				task["workspace"] = map[string]any{"existing": "/home/linux/repo"}
			} else {
				task["workspace"] = "none"
			}
			raw, err := json.Marshal(map[string]any{"tasks": []any{task}})
			if err != nil {
				t.Fatal(err)
			}
			planID := startQueueTask(t, svc, st, string(raw))
			if tc.sourceRefused {
				tasks := queuePlanTasks(t, st, planID)
				if len(tasks) != 1 || tasks[0].Machine != tc.want {
					t.Fatalf("dedicated source moved: %+v", tasks)
				}
				return
			}
			waitQueueStart(t, hub, tc.want)
			tasks := queuePlanTasks(t, st, planID)
			if len(tasks) != 1 || tasks[0].Machine != tc.want {
				t.Fatalf("persisted placement = %+v, want machine %q", tasks, tc.want)
			}
		})
	}
}

func TestAdmissionSpillSameOSGuardAndRerouteTrail(t *testing.T) {
	t.Run("linux target refuses cross-OS spill to darwin and stays queued", func(t *testing.T) {
		svc, hub, devs, st := newQueuePlacementServiceAdm(t, map[string]any{
			"enabled":       true,
			"dynamic_slots": "on",
			"spill":         "on_refusal",
		}, nil)
		// Overload linux-heavy and make all other Linux machines unreachable, leaving only darwin mac-1 healthy.
		devs.samples["linux-heavy"] = makeSample(99.0, 32, 31, 16)
		devs.samples["mac-1"] = makeSample(0.2, 32, 4, 0)
		for i := range hub.devices {
			if hub.devices[i].ID != "linux-heavy" && hub.devices[i].ID != "mac-1" {
				hub.devices[i].Reachable = false
			}
		}
		planID := startQueueTask(t, svc, st, `{"tasks":[{"title":"Linux build","prompt":"Run linux toolchain","machine":"linux-heavy","cwd":"~/repo","role":"worker","readonly":true,"goal":"Build","user_requested":true,"why":"Linux target"}]}`)
		assertNoQueueStart(t, hub)
		tasks := queuePlanTasks(t, st, planID)
		if len(tasks) != 1 || tasks[0].Machine != "linux-heavy" || tasks[0].Reroute != nil {
			t.Fatalf("linux task must not spill to darwin: %+v", tasks)
		}
	})

	t.Run("darwin target refuses cross-OS spill to linux", func(t *testing.T) {
		svc, hub, devs, st := newQueuePlacementServiceAdm(t, map[string]any{
			"enabled":       true,
			"dynamic_slots": "on",
			"spill":         "on_refusal",
		}, nil)
		// Exhaust mac-1 memory so it refuses while linux-idle has plenty of headroom.
		devs.samples["mac-1"] = makeSample(0.2, 16, 15, 4)
		devs.samples["linux-idle"] = makeSample(0.2, 32, 4, 0)
		for i := range hub.devices {
			if hub.devices[i].ID != "mac-1" && hub.devices[i].ID != "linux-idle" {
				hub.devices[i].Reachable = false
			}
		}
		planID := startQueueTask(t, svc, st, `{"tasks":[{"title":"macOS build","prompt":"Run xcodebuild","machine":"mac-1","cwd":"~/repo","role":"worker","readonly":true,"goal":"Build","user_requested":true,"why":"macOS target"}]}`)
		assertNoQueueStart(t, hub)
		tasks := queuePlanTasks(t, st, planID)
		if len(tasks) != 1 || tasks[0].Machine != "mac-1" || tasks[0].Reroute != nil {
			t.Fatalf("darwin task must not spill to linux: %+v", tasks)
		}
	})

	t.Run("linux target spills to same-OS linux candidate and persists reroute trail", func(t *testing.T) {
		for _, tc := range []struct {
			name, policy string
		}{
			{"unset policy", ""},
			{"explicit flexible", "flexible"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, hub, devs, st := newQueuePlacementServiceAdm(t, map[string]any{
					"enabled":       true,
					"dynamic_slots": "on",
					"spill":         "on_refusal",
				}, nil)
				devs.samples["linux-heavy"] = makeSample(99.0, 32, 31, 16)
				devs.samples["linux-idle"] = makeSample(0.2, 32, 4, 0)
				// mac-1 has even more headroom than linux-idle, proving the OS guard excludes it rather than luck.
				devs.samples["mac-1"] = makeSample(0.1, 64, 4, 0)
				for i := range hub.devices {
					id := hub.devices[i].ID
					if id != "linux-heavy" && id != "linux-idle" && id != "mac-1" {
						hub.devices[i].Reachable = false
					}
				}
				task := map[string]any{
					"title": "Linux build", "prompt": "Run checks", "machine": "linux-heavy", "cwd": "~/repo",
					"role": "worker", "readonly": true, "goal": "Build", "user_requested": true, "why": "Linux target",
				}
				if tc.policy != "" {
					task["machine_policy"] = tc.policy
				}
				raw, err := json.Marshal(map[string]any{"tasks": []any{task}})
				if err != nil {
					t.Fatal(err)
				}
				planID := startQueueTask(t, svc, st, string(raw))
				waitQueueStart(t, hub, "linux-idle")
				waitQueuePlacementChoice(t, st, planID, "linux-idle")
				tasks := queuePlanTasks(t, st, planID)
				if len(tasks) != 1 || tasks[0].Machine != "linux-idle" {
					t.Fatalf("expected same-OS spill to linux-idle, got %+v", tasks)
				}
				if r := tasks[0].Reroute; r == nil || r.FromMachine != "linux-heavy" || r.ToMachine != "linux-idle" || r.Reason == "" {
					t.Fatalf("persisted reroute trail missing or wrong: %+v", r)
				}
			})
		}
	})

	t.Run("proactive spill skips higher-headroom darwin machine for linux task", func(t *testing.T) {
		svc, hub, devs, st := newQueuePlacementServiceAdm(t, map[string]any{
			"enabled":       true,
			"dynamic_slots": "on",
			"spill":         "proactive",
		}, nil)
		devs.samples["linux-heavy"] = makeSample(6.5, 32, 12, 1)
		devs.samples["mac-1"] = makeSample(0.1, 64, 4, 0)
		for i := range hub.devices {
			if hub.devices[i].ID != "linux-heavy" && hub.devices[i].ID != "mac-1" {
				hub.devices[i].Reachable = false
			}
		}
		planID := startQueueTask(t, svc, st, `{"tasks":[{"title":"Linux proactive check","prompt":"Run checks","machine":"linux-heavy","cwd":"~/repo","role":"worker","readonly":true,"goal":"Verify","user_requested":true,"why":"Linux target"}]}`)
		waitQueueStart(t, hub, "linux-heavy")
		tasks := queuePlanTasks(t, st, planID)
		if len(tasks) != 1 || tasks[0].Machine != "linux-heavy" || tasks[0].Reroute != nil {
			t.Fatalf("proactive spill crossed OS boundary: %+v", tasks)
		}
	})

	t.Run("explicit placement_constraints.os allows cross-OS spill when requested", func(t *testing.T) {
		svc, hub, devs, st := newQueuePlacementServiceAdm(t, map[string]any{
			"enabled":       true,
			"dynamic_slots": "on",
			"spill":         "on_refusal",
		}, nil)
		devs.samples["linux-heavy"] = makeSample(99.0, 32, 31, 16)
		devs.samples["mac-1"] = makeSample(0.2, 32, 4, 0)
		for i := range hub.devices {
			if hub.devices[i].ID != "linux-heavy" && hub.devices[i].ID != "mac-1" {
				hub.devices[i].Reachable = false
			}
		}
		planID := startQueueTask(t, svc, st, `{"tasks":[{"title":"Explicit darwin fallback","prompt":"Run checks","machine":"linux-heavy","cwd":"~/repo","role":"worker","readonly":true,"goal":"Verify","user_requested":true,"why":"Allow macOS","placement_constraints":{"os":"darwin"}}]}`)
		waitQueueStart(t, hub, "mac-1")
		waitQueuePlacementChoice(t, st, planID, "mac-1")
		tasks := queuePlanTasks(t, st, planID)
		if len(tasks) != 1 || tasks[0].Machine != "mac-1" || tasks[0].Reroute == nil || tasks[0].Reroute.FromMachine != "linux-heavy" || tasks[0].Reroute.ToMachine != "mac-1" {
			t.Fatalf("explicit placement_constraints.os did not allow spill to mac-1: %+v", tasks)
		}
	})
}

func TestPlacementAssignHardConstraintsAdmissionCASAndAudit(t *testing.T) {
	svc, hub, devs, st := newQueuePlacementService(t)
	activatePlacementLease(t, svc)
	planID := startQueueTask(t, svc, st, `{"tasks":[{"title":"Linux worker job","prompt":"Run tests","cwd":"~/repo","launcher":"codex","role":"worker","readonly":true,"goal":"Verify suite","user_requested":true,"why":"Needs Linux worker","placement_constraints":{"os":"linux","capabilities":["amd64"],"candidate_machines":["linux-idle","linux-heavy","mac-1"]}}]}`)
	todoID := pendingTodoID(t, svc)
	drainStarts(hub)

	// Non-candidate/OS mismatch is rejected.
	rec := queuePost(t, svc, "/api/v1/assistant/placement/"+todoID+"/assign", `{"machine":"mac-1","reason":"try mac","version":1}`, "extension", "sched-ext")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "os_mismatch") {
		t.Fatalf("os mismatch assign = %d %s, want 422 os_mismatch", rec.Code, rec.Body.String())
	}

	// Admission gate refusal on an overloaded candidate.
	devs.samples["linux-heavy"] = makeSample(99.0, 32, 4, 0)
	rec = queuePost(t, svc, "/api/v1/assistant/placement/"+todoID+"/assign", `{"machine":"linux-heavy","reason":"try overloaded","version":1}`, "extension", "sched-ext")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "admission_refused") {
		t.Fatalf("overloaded assign = %d %s, want 422 admission_refused", rec.Code, rec.Body.String())
	}

	// Missing confirmed directory.
	hub.statHook = func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
		var in struct {
			Paths []string `json:"paths"`
		}
		if err := json.Unmarshal(raw, &in); err != nil || len(in.Paths) != 1 {
			t.Fatalf("directory check request = %s, %v", raw, err)
		}
		return json.Marshal(map[string]any{"stats": []map[string]any{{
			"path": in.Paths[0], "kind": "missing", "missing_confirmed": true,
		}}})
	}
	rec = queuePost(t, svc, "/api/v1/assistant/placement/"+todoID+"/assign", `{"machine":"linux-idle","reason":"try missing dir","version":1}`, "extension", "sched-ext")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "directory_missing") {
		t.Fatalf("missing dir assign = %d %s, want 422 directory_missing", rec.Code, rec.Body.String())
	}
	hub.statHook = nil

	// Stale CAS version.
	rec = queuePost(t, svc, "/api/v1/assistant/placement/"+todoID+"/assign", `{"machine":"linux-idle","reason":"wrong version","version":9}`, "extension", "sched-ext")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "placement_version_mismatch") {
		t.Fatalf("wrong version assign = %d %s, want 409 placement_version_mismatch", rec.Code, rec.Body.String())
	}

	// Valid assign commits, expands the home directory, audits and starts once.
	rec = queuePost(t, svc, "/api/v1/assistant/placement/"+todoID+"/assign", `{"machine":"linux-idle","reason":"selected by score","version":1}`, "extension", "sched-ext")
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
	waitQueueStart(t, hub, "linux-idle")
	confirmQueueSession(t, svc, hub, "linux-idle")
	waitQueuePlacementChoice(t, st, planID, "linux-idle")
	tasks := queuePlanTasks(t, st, planID)
	if tasks[0].Queue != nil || tasks[0].Machine != "linux-idle" || tasks[0].Cwd != "/home/linux/repo" {
		t.Fatalf("stored plan after assign: %+v", tasks[0])
	}
	if tasks[0].Placement == nil || tasks[0].Placement.ReasonKey != "extension_assigned" || tasks[0].Placement.Choice != "linux-idle" {
		t.Fatalf("placement audit not recorded on task: %+v", tasks[0].Placement)
	}
	audit := onlyPlacementAudit(t, st)
	if audit.Choice != "linux-idle" || audit.ReasonKey != "extension_assigned" || !strings.Contains(audit.Reason, "selected by score") {
		t.Fatalf("stored placement audit record = %+v", audit)
	}

	// Duplicate CAS assign conflicts and never double-starts.
	rec = queuePost(t, svc, "/api/v1/assistant/placement/"+todoID+"/assign", `{"machine":"linux-idle","reason":"duplicate","version":1}`, "extension", "sched-ext")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "placement_conflict") {
		t.Fatalf("duplicate assign = %d %s, want 409 placement_conflict", rec.Code, rec.Body.String())
	}
	assertNoQueueStart(t, hub)
}

func TestPlacementAssignUnhealthyCodexLauncherRejected(t *testing.T) {
	health := models.LauncherHealth{
		Machine: "linux-idle", Launcher: "codex", State: models.HealthFailing,
		Kind: models.ErrKindUsageLimit, Error: "usage limit reached", CheckedAt: time.Now(),
	}
	svc, _, _, st := newQueuePlacementService(t, health)
	activatePlacementLease(t, svc)
	startQueueTask(t, svc, st, `{"tasks":[{"title":"Linux worker job","prompt":"Run tests","cwd":"~/repo","launcher":"codex","role":"worker","readonly":true,"goal":"Verify suite","user_requested":true,"why":"Needs Linux worker","placement_constraints":{"os":"linux","candidate_machines":["linux-idle"]}}]}`)
	todoID := pendingTodoID(t, svc)
	rec := queuePost(t, svc, "/api/v1/assistant/placement/"+todoID+"/assign", `{"machine":"linux-idle","reason":"try broken launcher","version":1}`, "extension", "sched-ext")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "launcher_unavailable") {
		t.Fatalf("unhealthy launcher assign = %d %s, want 422 launcher_unavailable", rec.Code, rec.Body.String())
	}
}

func TestPlacementAssignPreservesTraexModelAndEffort(t *testing.T) {
	svc, hub, _, st := newQueuePlacementService(t)
	activatePlacementLease(t, svc)
	startQueueTask(t, svc, st, `{"tasks":[{"title":"TRAE CLI terminal task","prompt":"Inspect the repository","cwd":"~/repo","launcher":"traex","model":"example-fast","effort":"xhigh","role":"worker","readonly":true,"goal":"Check the repository","user_requested":true,"why":"Use the chosen model on a Linux worker","placement_constraints":{"os":"linux"}}]}`)
	todoID := pendingTodoID(t, svc)
	drainStarts(hub)
	rec := queuePost(t, svc, "/api/v1/assistant/placement/"+todoID+"/assign", `{"machine":"linux-idle","reason":"selected by score","version":1}`, "extension", "sched-ext")
	if rec.Code != http.StatusOK {
		t.Fatalf("assign = %d %s, want 200", rec.Code, rec.Body.String())
	}
	waitSessionStart(t, hub)
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.sessionStarts) != 1 {
		t.Fatalf("session.start calls = %d, want exactly 1: %v", len(hub.sessionStarts), hub.sessionStarts)
	}
	var start map[string]any
	if err := json.Unmarshal(hub.sessionStarts[0], &start); err != nil {
		t.Fatal(err)
	}
	if start["launcher"] != "traex" || start["model"] != "example-fast" || start["effort"] != "xhigh" {
		t.Fatalf("TRAE CLI start got %+v, want traex/example-fast/xhigh", start)
	}
}

func TestPlacementAssignUnhealthyDefaultLauncherNamesResolvedLauncher(t *testing.T) {
	health := models.LauncherHealth{
		Machine: "linux-idle", Launcher: "claude", State: models.HealthFailing,
		Kind: models.ErrKindUsageLimit, Error: "usage limit reached", CheckedAt: time.Now(),
	}
	svc, hub, _, st := newQueuePlacementService(t, health)
	activatePlacementLease(t, svc)
	startQueueTask(t, svc, st, `{"tasks":[{"title":"Worker job","prompt":"Run tests","cwd":"~/repo","role":"worker","readonly":true,"goal":"Verify suite","user_requested":true,"why":"Needs Linux worker","placement_constraints":{"os":"linux","candidate_machines":["linux-idle"]}}]}`)
	todoID := pendingTodoID(t, svc)
	drainStarts(hub)
	rec := queuePost(t, svc, "/api/v1/assistant/placement/"+todoID+"/assign", `{"machine":"linux-idle","reason":"unhealthy default","version":1}`, "extension", "sched-ext")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "launcher_unavailable") {
		t.Fatalf("assign = %d %s, want 422 launcher_unavailable", rec.Code, rec.Body.String())
	}
	assertNoQueueStart(t, hub)
	body := rec.Body.String()
	if !strings.Contains(body, "claude") || strings.Contains(body, "Launcher  is") {
		t.Fatalf("error must name the resolved claude launcher, got %q", body)
	}
}

// These cases cover the two round-4 capacity classification fixes. They drive the real
// placement fallback loop inside a synctest bubble so the 30-second retry cadence advances
// without wall-clock sleeps.

func queueTaskJSON(t *testing.T, st *intMemStore, planID string) []map[string]any {
	t.Helper()
	row, err := st.TaskPlan(context.Background(), planID)
	if err != nil {
		t.Fatal(err)
	}
	var tasks []map[string]any
	if err := json.Unmarshal(row.Tasks, &tasks); err != nil {
		t.Fatal(err)
	}
	return tasks
}

func backdatePlacementQueue(t *testing.T, st *intMemStore, planID string, age time.Duration) {
	t.Helper()
	tasks := queueTaskJSON(t, st, planID)
	q, ok := tasks[0]["queue"].(map[string]any)
	if !ok {
		t.Fatalf("queue missing before backdate: %+v", tasks[0])
	}
	q["queued_at"] = time.Now().Add(-age).UTC().Format(time.RFC3339Nano)
	raw, err := json.Marshal(tasks)
	if err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	row := st.plans[planID]
	row.Tasks = raw
	st.plans[planID] = row
}

func queueCapacityOnly(t *testing.T, st *intMemStore, planID string) (present, capacityOnly bool) {
	t.Helper()
	tasks := queueTaskJSON(t, st, planID)
	q, ok := tasks[0]["queue"].(map[string]any)
	if !ok {
		return false, false
	}
	pw, _ := q["placement_wait"].(map[string]any)
	capacityOnly, _ = pw["capacity_only"].(bool)
	return true, capacityOnly
}

func runPlacementLoop(t *testing.T, svc *assistant.Service) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Run(ctx)
	}()
	return cancel, done
}

func stopPlacementLoop(cancel context.CancelFunc, done <-chan struct{}) {
	cancel()
	<-done
}

// A physical total-memory floor (admission_memory_total) cannot free up, so a sole candidate
// rejected for it keeps the ordinary 30-minute cap and fails the queue.
func TestPlacementTotalMemoryFloorStillBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		adm := map[string]any{
			"enabled":          true,
			"min_memory_bytes": 2 * testGiB,
			"adaptive_placement": map[string]any{
				"enabled":                     true,
				"heavy_min_total_bytes":       24 * testGiB,
				"heavy_preferred_total_bytes": 48 * testGiB,
			},
		}
		svc, hub, devs, st := newQueuePlacementServiceAdm(t, adm, nil)
		devs.mu.Lock()
		devs.samples["linux-idle"] = makeSample(0.2, 4, 1, 0)
		devs.mu.Unlock()
		_ = hub

		planID := startQueueTask(t, svc, st, `{"tasks":[{"title":"Heavy build","prompt":"Run tests","cwd":"~/repo","role":"worker","readonly":true,"goal":"Build","user_requested":true,"why":"Heavy workload","placement_constraints":{"os":"linux","workload":"HEAVY","candidate_machines":["linux-idle"]}}]}`)
		synctest.Wait()
		if present, capacityOnly := queueCapacityOnly(t, st, planID); !present || capacityOnly {
			t.Fatalf("total-memory refusal must not be capacity-only: present=%v capacity=%v", present, capacityOnly)
		}

		backdatePlacementQueue(t, st, planID, 31*time.Minute)
		cancel, done := runPlacementLoop(t, svc)
		defer stopPlacementLoop(cancel, done)
		synctest.Wait()

		if present, _ := queueCapacityOnly(t, st, planID); present {
			t.Fatal("total-memory floor wait must fail at the ordinary 30m cap")
		}
	})
}

// When every machine lacks the default launcher, the relaxed second pass replaces it with an
// installed launcher; first-pass launcher_missing hits must not make a later full-capacity
// second pass look like a hard miss. The wait then stays open past 30m and starts once on recovery.
func TestPlacementMissingDefaultLauncherSecondRoundCapacityWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		seed := func(st *intMemStore) {
			if err := st.PutSetting(context.Background(), models.ModelRecordKey("agent.new"), models.ModelRecord{
				Revision: 1,
				Binding:  assistantwire.ModelBinding{Provider: "launcher.codex"},
			}); err != nil {
				t.Fatal(err)
			}
		}
		svc, hub, devs, st := newQueuePlacementServiceAdm(t, map[string]any{"enabled": true}, seed)
		// The configured default launcher (codex) is absent from every machine; claude remains the swap target.
		hub.launchers["linux-idle"] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "persona"}}
		hub.launchers["linux-heavy"] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "persona"}}
		overloaded := func() {
			devs.mu.Lock()
			defer devs.mu.Unlock()
			devs.samples["linux-idle"] = makeSample(99.0, 32, 4, 0)
			devs.samples["linux-heavy"] = makeSample(99.0, 32, 4, 0)
		}
		healthy := func() {
			devs.mu.Lock()
			defer devs.mu.Unlock()
			devs.samples["linux-idle"] = makeSample(0.5, 32, 6, 0)
			devs.samples["linux-heavy"] = makeSample(0.5, 32, 6, 0)
		}
		overloaded()

		planID := startQueueTask(t, svc, st, `{"tasks":[{"title":"Auto placed task","prompt":"Run the job","cwd":"~/repo","role":"worker","readonly":true,"goal":"Check","user_requested":true,"why":"Any Linux worker","placement_constraints":{"os":"linux","candidate_machines":["linux-idle","linux-heavy"]}}]}`)
		synctest.Wait()
		present, capacityOnly := queueCapacityOnly(t, st, planID)
		if !present || !capacityOnly {
			t.Fatalf("second-round capacity must classify capacity-only: present=%v capacity=%v", present, capacityOnly)
		}

		backdatePlacementQueue(t, st, planID, 31*time.Minute)
		cancel, done := runPlacementLoop(t, svc)
		defer stopPlacementLoop(cancel, done)
		synctest.Wait()
		if present, capacityOnly := queueCapacityOnly(t, st, planID); !present || !capacityOnly {
			t.Fatalf("capacity wait must survive the old deadline: present=%v capacity=%v", present, capacityOnly)
		}

		healthy()
		synctest.Wait()

		select {
		case <-hub.sessionStartCh:
		case <-time.After(60 * time.Second):
			t.Fatal("recovered capacity must start the task")
		}
		hub.mu.Lock()
		starts := len(hub.sessionStarts)
		hub.mu.Unlock()
		if starts != 1 {
			t.Fatalf("session.start calls = %d, want exactly 1", starts)
		}
		if present, _ := queueCapacityOnly(t, st, planID); present {
			t.Fatal("task must leave the placement queue after recovery")
		}
	})
}
