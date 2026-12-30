package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFallbackSkipsOfflineAndAdmissionFailedNodesBeforeRPC(t *testing.T) {
	svc, hub, devs, st := newQueuePlacementService(t)
	drainStarts(hub)

	// Make linux-heavy fail local memory/load admission and add an unreachable device.
	devs.mu.Lock()
	devs.samples["linux-heavy"] = makeSample(32.0, 32, 31, 16)
	devs.extraIDs = append(devs.extraIDs, "offline-node")
	hub.devices = append(hub.devices, assistant.Device{
		ID: "offline-node", Name: "Offline Node", Kind: "remote", Home: "/home/off", Online: false, Reachable: false,
	})
	devs.machines["offline-node"] = &proto.Machine{
		ID: "offline-node", Name: "Offline Node", Kind: "remote", OS: "linux", Arch: "amd64", Online: false,
		System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8, Memory: 32 * testGiB},
	}
	devs.samples["offline-node"] = makeSample(0.1, 32, 2, 0)
	hub.launchers["linux-idle"] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "persona"}}
	hub.launchers["mac-1"] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "persona"}}
	devs.mu.Unlock()

	var mu sync.Mutex
	var statPaths []string
	hub.statHook = func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Paths []string `json:"paths"`
		}
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		statPaths = append(statPaths, req.Paths...)
		mu.Unlock()
		type stat struct {
			Path string `json:"path"`
			Kind string `json:"kind"`
		}
		out := make([]stat, 0, len(req.Paths))
		for _, p := range req.Paths {
			out = append(out, stat{Path: p, Kind: "dir"})
		}
		return json.Marshal(map[string]any{"stats": out})
	}

	_ = startQueueTask(t, svc, st, `{"tasks":[{"title":"Check local filter pruning","prompt":"Inspect repository","cwd":"~/repo","role":"worker","readonly":true,"goal":"Done","user_requested":true,"why":"Check placement"}]}`)
	waitQueueStart(t, hub, "linux-idle")

	mu.Lock()
	probed := slices.Clone(statPaths)
	mu.Unlock()
	if len(probed) == 0 {
		t.Fatal("expected fs.stat probe on eligible local survivors")
	}
	for _, p := range probed {
		if strings.HasPrefix(p, "/home/off") {
			t.Fatalf("unreachable node path %q should have been filtered before fs.stat RPC", p)
		}
	}
}

func TestFallbackNASMultiMountDiskHeadroom(t *testing.T) {
	svc, hub, devs, st := newQueuePlacementService(t)
	drainStarts(hub)

	devs.mu.Lock()
	devs.extraIDs = append(devs.extraIDs, "nas-box")
	hub.devices = append(hub.devices, assistant.Device{
		ID: "nas-box", Name: "NAS Box", Kind: "remote", Home: "/volume2/home", Online: true, Reachable: true, ClaudeVersion: "2.1.0",
	})
	devs.machines["nas-box"] = &proto.Machine{
		ID: "nas-box", Name: "NAS Box", Kind: "remote", OS: "linux", Arch: "amd64", Online: true,
		System: &proto.System{OS: "linux", Arch: "amd64", Cores: 16, Memory: 64 * testGiB},
	}
	hub.launchers["nas-box"] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "persona"}}
	devs.samples["nas-box"] = makeSample(0.2, 64, 8, 0,
		proto.DiskSpace{Mount: "/", Free: 4 * testGiB, Total: 10 * testGiB, Holds: []string{proto.DiskHoldsSystem}},
		proto.DiskSpace{Mount: "/volume2", Free: 837 * testGiB, Total: 2000 * testGiB, Holds: []string{proto.DiskHoldsWorkspace, proto.DiskHoldsPersona}},
	)
	devs.samples["linux-idle"] = makeSample(1.5, 32, 20, 2,
		proto.DiskSpace{Mount: "/", Free: 60 * testGiB, Total: 200 * testGiB, Holds: []string{proto.DiskHoldsWorkspace}},
	)
	devs.samples["mac-1"] = makeSample(2.0, 32, 22, 2,
		proto.DiskSpace{Mount: "/", Free: 50 * testGiB, Total: 200 * testGiB, Holds: []string{proto.DiskHoldsWorkspace}},
	)
	devs.samples["linux-heavy"] = makeSample(6.0, 32, 28, 6,
		proto.DiskSpace{Mount: "/", Free: 50 * testGiB, Total: 200 * testGiB, Holds: []string{proto.DiskHoldsWorkspace}},
	)
	devs.mu.Unlock()

	_ = startQueueTask(t, svc, st, `{"tasks":[{"title":"Schedule onto NAS with roomy workspace mount","prompt":"Inspect code","cwd":"~/repo","role":"worker","readonly":true,"goal":"Done","user_requested":true,"why":"NAS disk check"}]}`)
	waitQueueStart(t, hub, "nas-box")
}

func TestDefaultFallbackFailsOverWhenFirstCandidateFailsPreWorkspace(t *testing.T) {
	svc, hub, devs, st := newQueuePlacementService(t)
	drainStarts(hub)

	devs.mu.Lock()
	devs.samples["linux-idle"] = makeSample(0.2, 32, 4, 0, proto.DiskSpace{Mount: "/", Free: 200 * testGiB, Total: 400 * testGiB})
	devs.samples["mac-1"] = makeSample(0.8, 32, 8, 1, proto.DiskSpace{Mount: "/", Free: 200 * testGiB, Total: 400 * testGiB})
	devs.samples["linux-heavy"] = makeSample(12.0, 32, 30, 8, proto.DiskSpace{Mount: "/", Free: 200 * testGiB, Total: 400 * testGiB})
	devs.machines["mac-1"].OS, devs.machines["mac-1"].System.OS = "linux", "linux"
	devs.mu.Unlock()

	// Make linux-idle pass initial ranking under os="linux", then change its reported OS before assign Stage 1
	// commits so RunDefaultCandidateFallback hits 422 constraint_violated and immediately fails over to mac-1.
	var dropOnce sync.Once
	hub.statHook = func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Paths []string `json:"paths"`
		}
		_ = json.Unmarshal(raw, &req)
		type stat struct {
			Path string `json:"path"`
			Kind string `json:"kind"`
		}
		out := make([]stat, 0, len(req.Paths))
		for _, p := range req.Paths {
			if p == "/home/linux/repo" {
				dropOnce.Do(func() {
					devs.mu.Lock()
					devs.machines["linux-idle"].OS = "darwin"
					devs.machines["linux-idle"].System.OS = "darwin"
					devs.mu.Unlock()
				})
			}
			out = append(out, stat{Path: p, Kind: "dir"})
		}
		return json.Marshal(map[string]any{"stats": out})
	}

	_ = startQueueTask(t, svc, st, `{"tasks":[{"title":"Verify immediate default candidate failover","prompt":"Inspect repo","cwd":"~/repo","role":"worker","readonly":true,"goal":"Done","user_requested":true,"why":"Failover check","placement_constraints":{"os":"linux","candidate_machines":["linux-idle","mac-1"]}}]}`)
	waitQueueStart(t, hub, "mac-1")
}

func TestDispatchRecommendationDynamicSlotsAndPass2Pruning(t *testing.T) {
	svc, hub, devs, _ := newQueuePlacementServiceAdm(t, map[string]any{"enabled": true, "dynamic_slots": "on"}, nil)
	devs.mu.Lock()
	// healthy only on linux-idle and mac-1; give linux-idle fewer free slots than mac-1 and make linux-heavy overloaded.
	devs.samples["linux-idle"] = makeSample(2.5, 32, 20, 4, proto.DiskSpace{Mount: "/", Free: 150 * testGiB, Total: 300 * testGiB})
	devs.samples["mac-1"] = makeSample(0.2, 64, 8, 0, proto.DiskSpace{Mount: "/", Free: 300 * testGiB, Total: 500 * testGiB})
	devs.samples["linux-heavy"] = makeSample(32.0, 32, 31, 16, proto.DiskSpace{Mount: "/", Free: 150 * testGiB, Total: 300 * testGiB})
	hub.launchers["linux-idle"] = nil // launcher_missing on Pass 1 -> Pass 2 still allows default-launcher candidates
	hub.launchers["mac-1"] = nil
	devs.mu.Unlock()

	rec := httptest.NewRecorder()
	body := `{"plan_id":"draft-pass2","task_index":0,"os":"","capabilities":[],"candidate_machines":["linux-idle","mac-1","linux-heavy"],"launcher":"","cwd":"/tmp/repo","check_cwd":false}`
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/recommend", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /placement/recommend = %d %s", rec.Code, rec.Body.String())
	}
	var resp assistantwire.PlacementRecommendResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.AutoMachineID != "mac-1" {
		t.Fatalf("expected dynamic_slots=on Pass-2 winner mac-1, got %q (%+v)", resp.AutoMachineID, resp.Recommendations)
	}
	if got := dispatchRecommendation(t, resp.Recommendations, "linux-heavy"); got.Eligible {
		t.Fatalf("linux-heavy should remain ineligible across Pass 2: %+v", got)
	}
	_ = db.TaskPlanRow{}
	_ = fmt.Sprintf("")
}

func TestFallbackSlowCandidateBackoffConcurrentLocalChecks(t *testing.T) {
	svc, hub, devs, st := newQueuePlacementServiceAdm(t, map[string]any{
		"enabled":                true,
		"slow_candidate_backoff": map[string]any{"enabled": true},
	}, nil)
	drainStarts(hub)

	devs.mu.Lock()
	for _, id := range []string{"linux-a", "linux-b", "linux-c"} {
		devs.extraIDs = append(devs.extraIDs, id)
		hub.devices = append(hub.devices, assistant.Device{
			ID: id, Name: id, Kind: "remote", Home: "/home/" + id, Online: true, Reachable: true, ClaudeVersion: "2.1.0",
		})
		devs.machines[id] = &proto.Machine{
			ID: id, Name: id, Kind: "remote", OS: "linux", Arch: "amd64", Online: true,
			System: &proto.System{OS: "linux", Arch: "amd64", Cores: 8, Memory: 32 * testGiB},
		}
		devs.samples[id] = makeSample(0.2, 32, 4, 0, proto.DiskSpace{Mount: "/", Free: 200 * testGiB, Total: 400 * testGiB})
		hub.launchers[id] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "persona"}}
	}
	hub.launchers["linux-idle"] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "persona"}}
	hub.launchers["mac-1"] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "persona"}}
	devs.mu.Unlock()

	_ = startQueueTask(t, svc, st, `{"tasks":[{"title":"Concurrent local checks under slow_candidate_backoff","prompt":"Inspect repo","cwd":"~/repo","role":"worker","readonly":true,"goal":"Done","user_requested":true,"why":"Concurrency check"}]}`)
	select {
	case got := <-hub.starts:
		if got == "" {
			t.Fatal("expected a non-empty started machine")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for task start under slow_candidate_backoff")
	}
}
