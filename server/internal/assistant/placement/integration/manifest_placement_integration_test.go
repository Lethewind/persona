package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/proto"
)

func newManifestPlacementFixture(t *testing.T) (*assistant.Service, *intTestHub, *intTestDevices) {
	t.Helper()
	svc, hub, devs, _ := newIntegrationService(t, map[string]any{"enabled": true})
	hub.dispatchOn = true
	hub.mu.Lock()
	hub.launchers[preferredExecutionMachine] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "path"}}
	hub.launchers[codexExecutionMachine] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "path"}}
	hub.launchers[hubExecutionMachine] = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "path"}}
	hub.mu.Unlock()

	// Without manifest constraints, preferredExecutionMachine ("low-disk") outranks
	// codexExecutionMachine ("healthy-disk") on memory, disk, load, and active count.
	devs.mu.Lock()
	devs.samples[preferredExecutionMachine] = makeSample(0.2, 64, 16, 0, proto.DiskSpace{Mount: "/", Free: 500 * testGiB, Total: 1000 * testGiB})
	devs.samples[codexExecutionMachine] = makeSample(1.2, 32, 12, 1, proto.DiskSpace{Mount: "/", Free: 240 * testGiB, Total: 500 * testGiB})
	devs.manifests = map[string]*proto.MachineCapabilityManifest{
		preferredExecutionMachine: {
			SchemaVersion: 1,
			OS:            "linux",
			Arch:          "amd64",
			CLIs: []proto.CapabilityCLI{
				{Name: "go", Found: true, Version: "1.24.0", State: proto.CapabilityCLIReady},
				{Name: "swift", Found: false, State: proto.CapabilityCLIMissing},
			},
			Egress: proto.CapabilityEgress{Class: "cn-office"},
		},
		codexExecutionMachine: {
			SchemaVersion: 1,
			OS:            "darwin",
			Arch:          "arm64",
			CLIs: []proto.CapabilityCLI{
				{Name: "go", Found: true, Version: "1.27.1", State: proto.CapabilityCLIReady},
				{Name: "swift", Found: true, Version: "6.1.0", State: proto.CapabilityCLIReady},
			},
			Egress: proto.CapabilityEgress{Class: "us-direct"},
			Repos:  []proto.CapabilityRepo{{Origin: "github.com/nwverse/persona"}},
		},
	}
	devs.mu.Unlock()
	return svc, hub, devs
}

// [B P1-1]: Verify observe mode applies the manifest soft ranking bonus in real scheduling paths
// (task_plan automatic placement / recommendPlanMachine AND dispatch_start auto), while NEVER
// excluding non-matching nodes when no matching node is available.
func TestSchedulerManifestObserveSoftBonusAndFallback(t *testing.T) {
	t.Run("task_plan observe mode prefers manifest-matching node over higher-headroom non-matching node", func(t *testing.T) {
		t.Setenv(placement.EnvManifestPlacementMode, "observe")
		svc, hub, _ := newManifestPlacementFixture(t)

		res := svc.Tool(context.Background(), assistant.ToolCall{
			MachineID: hubExecutionMachine,
			SessionID: "main-sess",
			Name:      "task_plan",
			Arguments: json.RawMessage(`{
				"tasks":[{
					"title":"Swift build observe soft bonus",
					"prompt":"Build package",
					"cwd":"/home/dev/repo",
					"role":"worker",
					"readonly":true,
					"goal":"Verify observe soft bonus in recommendPlanMachine",
					"user_requested":true,
					"why":"Test manifest soft bonus",
					"placement_constraints":{
						"required_clis":["swift>=6.0"],
						"required_repo_origin":"github.com/nwverse/persona"
					}
				}]
			}`),
		})
		if res.IsError {
			t.Fatalf("task_plan failed: %+v", res)
		}
		select {
		case picked := <-hub.starts:
			if picked != codexExecutionMachine {
				t.Fatalf("observe mode recommendPlanMachine picked %q, want manifest-matching %q", picked, codexExecutionMachine)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for automatic placement start")
		}
	})

	t.Run("task_plan observe mode still schedules cleanly when only non-matching nodes are eligible", func(t *testing.T) {
		t.Setenv(placement.EnvManifestPlacementMode, "observe")
		svc, hub, _ := newManifestPlacementFixture(t)

		res := svc.Tool(context.Background(), assistant.ToolCall{
			MachineID: hubExecutionMachine,
			SessionID: "main-sess",
			Name:      "task_plan",
			Arguments: json.RawMessage(fmt.Sprintf(`{
				"tasks":[{
					"title":"Observe non-blocking fallback",
					"prompt":"Run check",
					"cwd":"/home/dev/repo",
					"role":"worker",
					"readonly":true,
					"goal":"Verify observe mode never blocks",
					"user_requested":true,
					"why":"Test observe non-blocking",
					"placement_constraints":{
						"candidate_machines":[%q],
						"required_clis":["swift>=6.0"]
					}
				}]
			}`, preferredExecutionMachine)),
		})
		if res.IsError {
			t.Fatalf("task_plan failed: %+v", res)
		}
		select {
		case picked := <-hub.starts:
			if picked != preferredExecutionMachine {
				t.Fatalf("observe mode fallback picked %q, want %q", picked, preferredExecutionMachine)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for observe-mode fallback start")
		}
	})

	t.Run("dispatch_start auto observe prefers matching node and never blocks; enforce filters mismatch", func(t *testing.T) {
		t.Setenv(placement.EnvManifestPlacementMode, "observe")
		svc, hub, _ := newManifestPlacementFixture(t)

		// Both candidates online in observe mode -> soft bonus picks codexExecutionMachine.
		res := dispatchNodeResult(t, svc, hubExecutionMachine, "caller-1",
			fmt.Sprintf(`{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose","placement_constraints":{"candidate_machines":[%q,%q],"required_clis":["swift>=6.0"]}}`,
				preferredExecutionMachine, codexExecutionMachine))
		if res.IsError {
			t.Fatalf("dispatch_start observe failed: %+v", res)
		}
		picked, _ := readDispatchStart(t, hub)
		if picked != codexExecutionMachine {
			t.Fatalf("dispatch_start observe picked %q, want manifest-matching %q", picked, codexExecutionMachine)
		}

		// Only mismatching candidate in observe mode -> still schedules on preferredExecutionMachine.
		res = dispatchNodeResult(t, svc, hubExecutionMachine, "caller-1",
			fmt.Sprintf(`{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose","placement_constraints":{"candidate_machines":[%q],"required_clis":["swift>=6.0"]}}`,
				preferredExecutionMachine))
		if res.IsError {
			t.Fatalf("dispatch_start observe single mismatch failed: %+v", res)
		}
		picked, _ = readDispatchStart(t, hub)
		if picked != preferredExecutionMachine {
			t.Fatalf("dispatch_start observe fallback picked %q, want %q", picked, preferredExecutionMachine)
		}

		// Only mismatching candidate in enforce mode -> rejected.
		t.Setenv(placement.EnvManifestPlacementMode, "enforce")
		res = dispatchNodeResult(t, svc, hubExecutionMachine, "caller-1",
			fmt.Sprintf(`{"machine":"auto","cwd":"/home/dev/repo","prompt":"choose","placement_constraints":{"candidate_machines":[%q],"required_clis":["swift>=6.0"]}}`,
				preferredExecutionMachine))
		if !res.IsError || !strings.Contains(fmt.Sprint(res), "no available computer") {
			t.Fatalf("dispatch_start enforce should refuse mismatching candidate, got %+v", res)
		}
	})
}
