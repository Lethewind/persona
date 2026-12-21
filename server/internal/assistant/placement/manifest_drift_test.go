package placement

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// T2a: 3-node CLI / Skill / Egress / Repo drift detection.
func TestComputeFleetDriftThreeNodes(t *testing.T) {
	now := time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC)
	m1 := &proto.MachineCapabilityManifest{
		SchemaVersion: 1,
		OS:            "darwin",
		Arch:          "arm64",
		CLIs: []proto.CapabilityCLI{
			{Name: "go", Found: true, Version: "1.27.1", State: proto.CapabilityCLIReady},
			{Name: "swift", Found: true, Version: "6.0.3", State: proto.CapabilityCLIReady},
		},
		Skills: proto.CapabilitySkills{Fingerprint: "s1-aaa"},
		Egress: proto.CapabilityEgress{Class: "us-direct"},
		Repos:  []proto.CapabilityRepo{{Origin: "github.com/nwverse/persona"}},
	}
	m2 := &proto.MachineCapabilityManifest{
		SchemaVersion: 1,
		OS:            "linux",
		Arch:          "amd64",
		CLIs: []proto.CapabilityCLI{
			{Name: "go", Found: true, Version: "1.27.1", State: proto.CapabilityCLIReady},
			{Name: "swift", Found: false, State: proto.CapabilityCLIMissing},
		},
		Skills: proto.CapabilitySkills{Fingerprint: "s1-aaa"},
		Egress: proto.CapabilityEgress{Class: "cn-office", ProxyConfigured: true},
		Repos:  []proto.CapabilityRepo{{Origin: "github.com/nwverse/persona"}},
	}
	m3 := &proto.MachineCapabilityManifest{
		SchemaVersion: 1,
		OS:            "linux",
		Arch:          "amd64",
		CLIs: []proto.CapabilityCLI{
			{Name: "go", Found: true, Version: "1.26.0", State: proto.CapabilityCLIReady},
			{Name: "swift", Found: false, State: proto.CapabilityCLIMissing},
		},
		Skills: proto.CapabilitySkills{Fingerprint: "s1-bbb"},
		Egress: proto.CapabilityEgress{Class: "us-direct"},
		Repos:  nil,
	}

	obs := []ManifestNodeObservation{
		NewManifestNodeObservation("m3", "Box 3", true, true, m3),
		NewManifestNodeObservation("m1", "Mac 1", true, true, m1),
		NewManifestNodeObservation("m2", "Box 2", true, true, m2),
		NewManifestNodeObservation("m-offline", "Offline", false, true, m3),
	}

	drift := ComputeFleetDrift(obs, assistantwire.ManifestPlacementObserve, now)
	if !drift.Drifted || drift.NodesOnline != 3 || drift.NodesReported != 3 || drift.NodesMissing != 0 {
		t.Fatalf("unexpected drift header: %+v", drift)
	}
	gotKinds := map[string]assistantwire.CapabilityDriftItem{}
	for _, it := range drift.Items {
		gotKinds[string(it.Kind)+":"+it.Subject] = it
	}
	for _, want := range []string{
		"cli:go",
		"cli:swift",
		"skills:shared_skills",
		"egress:egress",
		"repo:github.com/nwverse/persona",
	} {
		if _, ok := gotKinds[want]; !ok {
			t.Fatalf("missing expected drift item %q in %+v", want, drift.Items)
		}
	}

	// Homogeneous 3 nodes report zero drift.
	same := []ManifestNodeObservation{
		NewManifestNodeObservation("m1", "Mac 1", true, true, m1),
		NewManifestNodeObservation("m2", "Mac 2", true, true, m1),
		NewManifestNodeObservation("m3", "Mac 3", true, true, m1),
	}
	clean := ComputeFleetDrift(same, assistantwire.ManifestPlacementObserve, now)
	if clean.Drifted || len(clean.Items) != 0 || clean.NodesOnline != 3 || clean.NodesReported != 3 {
		t.Fatalf("homogeneous fleet unexpectedly drifted: %+v", clean)
	}
}

// T3: Placement observe (soft bonus + manifest_would_exclude, zero exclusion) vs enforce
// (hard filter on declared constraints, N-1 nodes without manifest unaffected for unconstrained tasks).
func TestBuildDispatchRecommendationsManifestObserveVsEnforceAndNMinusOne(t *testing.T) {
	manifestMatch := &proto.MachineCapabilityManifest{
		SchemaVersion: 1,
		CLIs: []proto.CapabilityCLI{
			{Name: "go", Found: true, Version: "1.27.1", State: proto.CapabilityCLIReady},
			{Name: "swift", Found: true, Version: "6.1.0", State: proto.CapabilityCLIReady},
		},
		Skills: proto.CapabilitySkills{Fingerprint: "s1-abc123"},
		Egress: proto.CapabilityEgress{Class: "us-direct"},
		Repos:  []proto.CapabilityRepo{{Origin: "github.com/nwverse/persona"}},
	}
	manifestOther := &proto.MachineCapabilityManifest{
		SchemaVersion: 1,
		CLIs: []proto.CapabilityCLI{
			{Name: "go", Found: true, Version: "1.23.5", State: proto.CapabilityCLIReady},
			{Name: "swift", Found: false, State: proto.CapabilityCLIMissing},
		},
		Skills: proto.CapabilitySkills{Fingerprint: "s1-old999"},
		Egress: proto.CapabilityEgress{Class: "cn-office"},
	}

	// worker-a has MORE memory in dispatchReview (32 GiB vs 16 GiB for worker-b), so without manifest
	// constraints worker-a wins. With manifest constraints, worker-b matches while worker-a mismatches.
	snaps := []ResourceSnapshot{
		dispatchSnapshot("worker-a", false, "online", "linux", "amd64").WithCapabilityManifest(manifestOther),
		dispatchSnapshot("worker-b", false, "online", "linux", "amd64").WithCapabilityManifest(manifestMatch),
		dispatchSnapshot("worker-n1", false, "online", "linux", "amd64"), // N-1 node: nil manifest
	}

	constrainedReq := assistantwire.PlacementRecommendRequest{
		RequiredCLIs:             []string{"go>=1.24", "swift>=6.0"},
		RequiredRepoOrigin:       "github.com/nwverse/persona",
		RequiredEgressClass:      "us-direct",
		RequiredSkillFingerprint: "s1-abc123",
	}

	t.Run("observe mode soft-prefers matching node and logs manifest_would_exclude with zero exclusion", func(t *testing.T) {
		var observed []string
		hooks := dispatchHooks().
			WithManifestMode(assistantwire.ManifestPlacementObserve).
			WithManifestObserve(func(machineID string, hits []Hit) {
				observed = append(observed, machineID+":"+DiagnosticLog([]DiagnosticCandidate{NewDiagnosticCandidate(machineID, hits)}))
			})
		resp := BuildDispatchRecommendations(context.Background(), snaps, constrainedReq, i18n.En, false, dispatchReview, hooks)
		if resp.AutoMachineID != "worker-b" {
			t.Fatalf("observe mode should soft-rank matching worker-b first, got %q (recs=%+v)", resp.AutoMachineID, resp.Recommendations)
		}
		// ALL 3 nodes remain eligible in observe mode (zero exclusion!).
		for _, id := range []string{"worker-a", "worker-b", "worker-n1"} {
			rec := dispatchRec(t, resp, id)
			if !rec.Eligible {
				t.Fatalf("observe mode must never exclude %s, got %+v", id, rec)
			}
		}
		if len(observed) != 2 {
			t.Fatalf("expected manifest_would_exclude observations for worker-a and worker-n1, got %v", observed)
		}

		// When only mismatching node is online in observe mode, it is STILL selected (never blocks!).
		onlyMismatch := BuildDispatchRecommendations(context.Background(), snaps[:1], constrainedReq, i18n.En, false, dispatchReview, hooks)
		if onlyMismatch.AutoMachineID != "worker-a" {
			t.Fatalf("observe mode blocked when only mismatching node was online: %+v", onlyMismatch)
		}
	})

	t.Run("enforce mode hard-filters mismatching and manifest-less nodes on declared constraints", func(t *testing.T) {
		hooks := dispatchHooks().WithManifestMode(assistantwire.ManifestPlacementEnforce)
		resp := BuildDispatchRecommendations(context.Background(), snaps, constrainedReq, i18n.En, false, dispatchReview, hooks)
		if resp.AutoMachineID != "worker-b" {
			t.Fatalf("enforce mode AutoMachineID = %q, want worker-b", resp.AutoMachineID)
		}
		recA := dispatchRec(t, resp, "worker-a")
		if recA.Eligible {
			t.Fatalf("enforce mode must exclude mismatching worker-a: %+v", recA)
		}
		dispatchExclusion(t, recA, "cli_version_mismatch")
		dispatchExclusion(t, recA, "cli_missing")
		dispatchExclusion(t, recA, "repo_missing")
		dispatchExclusion(t, recA, "egress_mismatch")
		dispatchExclusion(t, recA, "skill_fingerprint_mismatch")

		recN1 := dispatchRec(t, resp, "worker-n1")
		if recN1.Eligible {
			t.Fatalf("enforce mode must exclude N-1 node when manifest constraint is declared: %+v", recN1)
		}
		dispatchExclusion(t, recN1, "manifest_unavailable")

		// When only mismatching node is online in enforce mode, AutoMachineID is empty.
		noneResp := BuildDispatchRecommendations(context.Background(), snaps[:1], constrainedReq, i18n.En, false, dispatchReview, hooks)
		if noneResp.AutoMachineID != "" {
			t.Fatalf("enforce mode unexpectedly selected mismatching node: %+v", noneResp)
		}
	})

	t.Run("unconstrained tasks leave N-1 node completely unaffected in both observe and enforce", func(t *testing.T) {
		onlyN1 := []ResourceSnapshot{dispatchSnapshot("worker-n1", false, "online", "linux", "amd64")}
		for _, mode := range []assistantwire.ManifestPlacementMode{
			assistantwire.ManifestPlacementObserve,
			assistantwire.ManifestPlacementEnforce,
		} {
			hooks := dispatchHooks().WithManifestMode(mode)
			resp := BuildDispatchRecommendations(context.Background(), onlyN1, assistantwire.PlacementRecommendRequest{}, i18n.En, false, dispatchReview, hooks)
			if resp.AutoMachineID != "worker-n1" || !dispatchRec(t, resp, "worker-n1").Eligible {
				t.Fatalf("mode=%s impacted N-1 node on unconstrained task: %+v", mode, resp)
			}
		}
	})
}

func TestNormalizePlacementRecommendRequestManifestFields(t *testing.T) {
	req, err := NormalizePlacementRecommendRequest(assistantwire.PlacementRecommendRequest{
		RequiredCLIs:             []string{" Go >= 1.24 ", "go>=1.24", "Swift"},
		RequiredRepoOrigin:       " GITHUB.COM/NWVerse/Persona.git ",
		RequiredEgressClass:      " US-Direct ",
		RequiredSkillFingerprint: " S1-AABB ",
	})
	if err != nil {
		t.Fatalf("NormalizePlacementRecommendRequest: %v", err)
	}
	if !slices.Equal(req.RequiredCLIs, []string{"go>=1.24", "swift"}) ||
		req.RequiredRepoOrigin != "github.com/nwverse/persona" ||
		req.RequiredEgressClass != "us-direct" ||
		req.RequiredSkillFingerprint != "s1-aabb" {
		t.Fatalf("unexpected normalized manifest fields: %+v", req)
	}
	if _, err := NormalizePlacementRecommendRequest(assistantwire.PlacementRecommendRequest{
		RequiredRepoOrigin: "https://token@github.com/nwverse/persona.git",
	}); err == nil {
		t.Fatal("expected credential-bearing repo origin to be rejected")
	}
}

// [B P1-3]: Custom SSH account-<hash>@ prefixes and case/.git/trailing-slash variants must NOT
// cause false repo drift in ComputeFleetDrift or false mismatches in manifestHasRepo.
func TestComputeFleetDriftRepoOriginCanonicalizationNoFalseDrift(t *testing.T) {
	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	m1 := &proto.MachineCapabilityManifest{
		SchemaVersion: 1,
		Repos:         []proto.CapabilityRepo{{Origin: "account-1a2b3c4d@github.com/nwverse/persona"}},
	}
	m2 := &proto.MachineCapabilityManifest{
		SchemaVersion: 1,
		Repos:         []proto.CapabilityRepo{{Origin: "github.com/NWVerse/Persona.git/"}},
	}
	m3 := &proto.MachineCapabilityManifest{
		SchemaVersion: 1,
		Repos:         []proto.CapabilityRepo{{Origin: "github.com/nwverse/persona"}},
	}

	drift := ComputeFleetDrift([]ManifestNodeObservation{
		NewManifestNodeObservation("m1", "Node 1", true, true, m1),
		NewManifestNodeObservation("m2", "Node 2", true, true, m2),
		NewManifestNodeObservation("m3", "Node 3", true, true, m3),
	}, assistantwire.ManifestPlacementObserve, now)
	if drift.Drifted || len(drift.Items) != 0 {
		t.Fatalf("equivalent repo origins produced false drift: %+v", drift)
	}

	// Verify EvaluateManifestConstraints also matches across all variants.
	c := &assistantwire.PlacementConstraints{RequiredRepoOrigin: "github.com/nwverse/persona.git/"}
	for name, m := range map[string]*proto.MachineCapabilityManifest{"m1": m1, "m2": m2, "m3": m3} {
		res := EvaluateManifestConstraints(m, c, assistantwire.ManifestPlacementEnforce)
		if !res.Matched() || res.Exclude() {
			t.Fatalf("%s failed canonical repo match: %+v", name, res)
		}
	}
}

// [B P2-2]: Explicit tests for ParseManifestPlacementMode invalid inputs, 0/1-node ComputeFleetDrift,
// blank RequiredCLIs guard, deduplicated observe callbacks across launcher-swap retries, and
// EvaluateTaskManifestConstraints observe vs enforce behavior.
func TestManifestPlacementEdgeCasesAndObserveDedup(t *testing.T) {
	t.Run("ParseManifestPlacementMode defaults invalid values to observe", func(t *testing.T) {
		for _, raw := range []string{"", " ", "observe", "OBSERVE", "strict", "block", "true", "1"} {
			if got := ParseManifestPlacementMode(raw); got != assistantwire.ManifestPlacementObserve {
				t.Errorf("ParseManifestPlacementMode(%q) = %q, want observe", raw, got)
			}
		}
		for _, raw := range []string{"enforce", " ENFORCE ", "EnForce"} {
			if got := ParseManifestPlacementMode(raw); got != assistantwire.ManifestPlacementEnforce {
				t.Errorf("ParseManifestPlacementMode(%q) = %q, want enforce", raw, got)
			}
		}
	})

	t.Run("ComputeFleetDrift with 0 or 1 online reporting node never drifts", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
		empty := ComputeFleetDrift(nil, assistantwire.ManifestPlacementObserve, now)
		if empty.Drifted || empty.NodesOnline != 0 || empty.NodesReported != 0 || empty.NodesMissing != 0 {
			t.Fatalf("0-node drift = %+v", empty)
		}
		one := ComputeFleetDrift([]ManifestNodeObservation{
			NewManifestNodeObservation("m1", "Mac 1", true, true, &proto.MachineCapabilityManifest{SchemaVersion: 1}),
			NewManifestNodeObservation("m2", "N-1", true, false, nil),
		}, assistantwire.ManifestPlacementObserve, now)
		if one.Drifted || one.NodesOnline != 2 || one.NodesReported != 1 || one.NodesMissing != 1 {
			t.Fatalf("1-reporting-node drift = %+v", one)
		}
	})

	t.Run("HasManifestConstraints ignores blank CLI slices", func(t *testing.T) {
		blank := &assistantwire.PlacementConstraints{RequiredCLIs: []string{"", "   ", "\t"}}
		if HasManifestConstraints(blank) {
			t.Fatal("HasManifestConstraints returned true for blank RequiredCLIs")
		}
		eval := EvaluateManifestConstraints(nil, blank, assistantwire.ManifestPlacementEnforce)
		if !eval.Matched() || eval.Exclude() || eval.HasConstraints() {
			t.Fatalf("blank RequiredCLIs should be treated as unconstrained, got %+v", eval)
		}
		mixed := &assistantwire.PlacementConstraints{RequiredCLIs: []string{" ", "go>=1.24"}}
		if !HasManifestConstraints(mixed) {
			t.Fatal("HasManifestConstraints returned false for mixed RequiredCLIs")
		}
		res := EvaluateManifestConstraints(&proto.MachineCapabilityManifest{
			CLIs: []proto.CapabilityCLI{{Name: "go", Found: true, Version: "1.27.1", State: proto.CapabilityCLIReady}},
		}, mixed, assistantwire.ManifestPlacementEnforce)
		if !res.Matched() || res.Exclude() {
			t.Fatalf("mixed RequiredCLIs with blank entry failed unexpectedly: %+v", res)
		}
	})

	t.Run("BuildDispatchRecommendations deduplicates onManifestObserve across allowLauncherSwap retries", func(t *testing.T) {
		snaps := []ResourceSnapshot{
			dispatchSnapshot("worker-a", false, "online", "linux", "amd64").WithCapabilityManifest(&proto.MachineCapabilityManifest{
				SchemaVersion: 1,
				CLIs:          []proto.CapabilityCLI{{Name: "swift", Found: false, State: proto.CapabilityCLIMissing}},
			}),
		}
		observeCalls := 0
		base := dispatchHooks()
		base.launcherOn = func(context.Context, string, string) bool { return false } // forces allowLauncherSwap retry pass
		hooks := base.
			WithManifestMode(assistantwire.ManifestPlacementObserve).
			WithManifestObserve(func(machineID string, hits []Hit) {
				observeCalls++
			})
		resp := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{
			RequiredCLIs: []string{"swift>=6.0"},
		}, i18n.En, false, dispatchReview, hooks)
		if resp.AutoMachineID != "worker-a" {
			t.Fatalf("expected launcher swap pass to select worker-a in observe mode, got %+v", resp)
		}
		if observeCalls != 1 {
			t.Fatalf("onManifestObserve fired %d times for worker-a across retry passes, want 1", observeCalls)
		}
	})

	t.Run("EvaluateTaskManifestConstraints observe logs cleanly without repeating machineID and enforce rejects", func(t *testing.T) {
		devs := fakeManifestGetter{
			manifests: map[string]*proto.MachineCapabilityManifest{
				"worker-a": {
					SchemaVersion: 1,
					CLIs:          []proto.CapabilityCLI{{Name: "go", Found: true, Version: "1.23.0", State: proto.CapabilityCLIReady}},
				},
			},
		}
		c := &assistantwire.PlacementConstraints{RequiredCLIs: []string{"go>=1.25"}}

		t.Setenv(EnvManifestPlacementMode, "observe")
		var logs []string
		key, args, err := EvaluateTaskManifestConstraints(devs, "worker-a", "Worker A", "todo-42", c, func(format string, a ...any) {
			logs = append(logs, fmt.Sprintf(format, a...))
		})
		if err != nil || key != "" || args != nil {
			t.Fatalf("observe mode should not error: key=%q args=%v err=%v", key, args, err)
		}
		if len(logs) != 1 || !strings.Contains(logs[0], "manifest_would_exclude machine=worker-a task=todo-42 reasons=cli_version_mismatch(") {
			t.Fatalf("unexpected observe log: %v", logs)
		}
		if strings.Contains(logs[0], "reasons=worker-a[") {
			t.Fatalf("observe log duplicated machine ID in reasons: %q", logs[0])
		}

		t.Setenv(EnvManifestPlacementMode, "enforce")
		key, args, err = EvaluateTaskManifestConstraints(devs, "worker-a", "Worker A", "todo-42", c, nil)
		if err == nil || key != "cli_version_mismatch" || args["required"] != "go>=1.25" {
			t.Fatalf("enforce mode expected cli_version_mismatch error, got key=%q args=%v err=%v", key, args, err)
		}
	})
}

type fakeManifestGetter struct {
	manifests map[string]*proto.MachineCapabilityManifest
}

func (f fakeManifestGetter) CapabilityManifest(id string) (*proto.MachineCapabilityManifest, bool) {
	m, ok := f.manifests[id]
	return m, ok && m != nil
}
