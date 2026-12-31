package placement_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAutoMachineHelpers(t *testing.T) {
	for _, tc := range []struct {
		in     string
		isAuto bool
		norm   string
	}{
		{"", false, ""},
		{"   ", false, ""},
		{"auto", true, ""},
		{"  auto  ", true, ""},
		{"AUTO", true, ""},
		{"Auto", true, ""},
		{"computer-a", false, "computer-a"},
		{"  computer-a  ", false, "computer-a"},
		{"auto-computer", false, "auto-computer"},
	} {
		if got := placement.IsAutoMachine(tc.in); got != tc.isAuto {
			t.Errorf("IsAutoMachine(%q) = %v, want %v", tc.in, got, tc.isAuto)
		}
		if got := placement.NormalizeAutoMachine(tc.in); got != tc.norm {
			t.Errorf("NormalizeAutoMachine(%q) = %q, want %q", tc.in, got, tc.norm)
		}
	}
}

func TestNormalizeMachinePolicyAndCanReroute(t *testing.T) {
	for _, tc := range []struct {
		name       string
		policy     string
		localBound bool
		want       string
		wantErr    bool
	}{
		{"empty_stays_unset", "", false, "", false},
		{"whitespace_stays_unset", "  ", false, "", false},
		{"empty_local_pins_fixed", "", true, placement.MachinePolicyFixed, false},
		{"fixed_stays_fixed", "fixed", false, placement.MachinePolicyFixed, false},
		{"flexible_portable", "flexible", false, placement.MachinePolicyFlexible, false},
		{"flexible_trimmed", " flexible ", false, placement.MachinePolicyFlexible, false},
		{"flexible_local_pins_fixed", "flexible", true, placement.MachinePolicyFixed, false},
		{"auto_rejected", "auto", false, "", true},
		{"unknown_rejected", "anywhere", false, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := placement.NormalizeMachinePolicy(tc.policy, tc.localBound)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "unknown machine_policy") {
					t.Fatalf("NormalizeMachinePolicy(%q, %v) = (%q, %v), want unknown machine_policy error", tc.policy, tc.localBound, got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("NormalizeMachinePolicy(%q, %v) = (%q, %v), want (%q, nil)", tc.policy, tc.localBound, got, err, tc.want)
			}
		})
	}

	if !placement.CanReroute(placement.MachinePolicyFlexible, false) {
		t.Fatal("portable flexible task should be allowed to reroute")
	}
	if placement.CanReroute(placement.MachinePolicyFlexible, true) {
		t.Fatal("local-bound flexible task must not reroute")
	}
	if placement.CanReroute(placement.MachinePolicyFixed, false) || placement.CanReroute("", false) {
		t.Fatal("explicit or implicit fixed task must not take the ordinary reroute path")
	}
	for _, policy := range []string{"", "  ", placement.MachinePolicyFixed, " fixed "} {
		if !placement.IsFixed(policy) {
			t.Fatalf("IsFixed(%q) = false, want the conservative fixed default", policy)
		}
	}
	if placement.IsFixed(placement.MachinePolicyFlexible) {
		t.Fatal("flexible policy must not be fixed")
	}
}

func TestMachineLocalWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name string
		loc  placement.WorkspaceLocality
		want bool
	}{
		{"portable_empty", placement.NewWorkspaceLocality(false, false, false, "", false, false), false},
		{"portable_none", placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeNone, false, false), false},
		{"portable_new_unprepared", placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeNew, false, false), false},
		{"portable_scratch_unprepared", placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeScratch, false, false), false},
		{"portable_inferred_existing", placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeExisting, true, false), false},
		{"local_in_pane", placement.NewWorkspaceLocality(true, false, false, "", false, false), true},
		{"local_remedying_pane", placement.NewWorkspaceLocality(false, true, false, "", false, false), true},
		{"local_prepared", placement.NewWorkspaceLocality(false, false, true, assistantwire.WorkspaceModeNew, false, false), true},
		{"local_explicit_existing", placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeExisting, false, false), true},
		{"local_backend", placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeBackend, false, false), true},
		{"local_container", placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeContainer, false, false), true},
		{"local_space", placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeSpace, false, false), true},
		{"local_resolved_owned", placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeScratch, false, true), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := placement.MachineLocalWorkspace(tc.loc); got != tc.want {
				t.Fatalf("MachineLocalWorkspace(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestApplyPlanMachineEdit(t *testing.T) {
	portable := placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeNone, false, false)
	inferredExisting := placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeExisting, true, false)
	scratchPortable := placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeScratch, false, false)

	t.Run("omitted_machine_preserves_original_for_old_clients", func(t *testing.T) {
		res, err := placement.ApplyPlanMachineEdit("computer-a", placement.MachinePolicyFixed, "", "", portable)
		if err != nil {
			t.Fatal(err)
		}
		if res.Machine() != "computer-a" || res.MachinePolicy() != placement.MachinePolicyFixed || res.Changed() || res.ClearedToAuto() || res.ClearReroute() || res.ClearWorkspaceResolved() {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("explicit_auto_clears_portable_machine_and_stale_state", func(t *testing.T) {
		res, err := placement.ApplyPlanMachineEdit("computer-a", placement.MachinePolicyFlexible, "auto", "", inferredExisting)
		if err != nil {
			t.Fatal(err)
		}
		if res.Machine() != "" || res.MachinePolicy() != placement.MachinePolicyFlexible || !res.Changed() || !res.ClearedToAuto() || !res.ClearReroute() || !res.ClearWorkspaceResolved() || !res.ClearInferredWorkspace() {
			t.Fatalf("unexpected auto clear result: %+v", res)
		}
	})

	t.Run("explicit_auto_case_insensitive_and_keeps_explicit_workspace", func(t *testing.T) {
		res, err := placement.ApplyPlanMachineEdit("computer-a", placement.MachinePolicyFixed, " AUTO ", "flexible", scratchPortable)
		if err != nil {
			t.Fatal(err)
		}
		if res.Machine() != "" || res.MachinePolicy() != placement.MachinePolicyFlexible || !res.ClearedToAuto() || !res.ClearWorkspaceResolved() || res.ClearInferredWorkspace() {
			t.Fatalf("unexpected auto clear result: %+v", res)
		}
	})

	t.Run("explicit_auto_rejects_all_local_bound_tasks", func(t *testing.T) {
		localCases := map[string]placement.WorkspaceLocality{
			"explicit_existing": placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeExisting, false, false),
			"backend":           placement.NewWorkspaceLocality(false, false, true, assistantwire.WorkspaceModeBackend, false, false),
			"container":         placement.NewWorkspaceLocality(false, false, true, assistantwire.WorkspaceModeContainer, false, false),
			"space":             placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeSpace, false, false),
			"in_pane":           placement.NewWorkspaceLocality(true, false, false, assistantwire.WorkspaceModeNone, false, false),
			"remedying_pane":    placement.NewWorkspaceLocality(false, true, false, assistantwire.WorkspaceModeNone, false, false),
			"resolved_owned":    placement.NewWorkspaceLocality(false, false, false, assistantwire.WorkspaceModeNew, false, true),
		}
		for name, loc := range localCases {
			t.Run(name, func(t *testing.T) {
				_, err := placement.ApplyPlanMachineEdit("computer-a", placement.MachinePolicyFixed, "auto", "", loc)
				var msg *i18n.Message
				if !errors.As(err, &msg) || msg.Key != placement.ErrKeyAutoMachineLocalBound {
					t.Fatalf("%s: got err=%v, want i18n key %q", name, err, placement.ErrKeyAutoMachineLocalBound)
				}
			})
		}
	})

	t.Run("retarget_pins_fixed_and_clears_reroute_and_unowned_scratch", func(t *testing.T) {
		res, err := placement.ApplyPlanMachineEdit("computer-a", placement.MachinePolicyFlexible, "computer-b", "", scratchPortable)
		if err != nil {
			t.Fatal(err)
		}
		if res.Machine() != "computer-b" || res.MachinePolicy() != placement.MachinePolicyFixed || !res.Changed() || res.ClearedToAuto() || !res.ClearReroute() || !res.ClearWorkspaceResolved() {
			t.Fatalf("unexpected retarget result: %+v", res)
		}
	})

	t.Run("same_machine_preserves_policy_and_reroute", func(t *testing.T) {
		res, err := placement.ApplyPlanMachineEdit("computer-a", placement.MachinePolicyFlexible, "computer-a", "", portable)
		if err != nil {
			t.Fatal(err)
		}
		if res.Machine() != "computer-a" || res.MachinePolicy() != placement.MachinePolicyFlexible || res.Changed() || res.ClearReroute() {
			t.Fatalf("unexpected same-machine result: %+v", res)
		}
	})
}

func TestPolicyTextHelpers(t *testing.T) {
	if got := placement.AppendWhyNote("dir ok", "note"); got != "dir ok (note)" {
		t.Fatalf("AppendWhyNote = %q", got)
	}
	if got := placement.AppendWhyNote("dir ok (note)", "note"); got != "dir ok (note)" {
		t.Fatalf("AppendWhyNote duplicate = %q", got)
	}
	if err := placement.CheckAliasAgent(true, "codex"); err == nil {
		t.Fatal("expected error for aliases on codex")
	}
	if err := placement.CheckAliasAgent(true, "claude"); err != nil {
		t.Fatalf("unexpected error for claude: %v", err)
	}
	dst := "old"
	if placement.ApplyTrimmed(&dst, "   ") || dst != "old" {
		t.Fatalf("blank ApplyTrimmed mutated dst: %q", dst)
	}
	if !placement.ApplyTrimmed(&dst, " new ") || dst != "new" {
		t.Fatalf("ApplyTrimmed did not update dst: %q", dst)
	}
	if placement.ApplyTrimmed(&dst, "new") {
		t.Fatal("unchanged ApplyTrimmed reported change")
	}
	l, m, tr, ef, sp := "claude", "opus", "dev", "high", "standard"
	if placement.ApplyLaunchFields(&l, &m, &tr, &ef, &sp, "", "opus", "", "", "standard") {
		t.Fatal("unchanged ApplyLaunchFields reported change")
	}
	if !placement.ApplyLaunchFields(&l, &m, &tr, &ef, &sp, " codex ", " gpt ", "", " low ", " fast ") {
		t.Fatal("changed ApplyLaunchFields did not report change")
	}
	if l != "codex" || m != "gpt" || tr != "dev" || ef != "low" || sp != "fast" {
		t.Fatalf("ApplyLaunchFields = (%q, %q, %q, %q, %q)", l, m, tr, ef, sp)
	}
}

type fakeOSDevs map[string]string

func (f fakeOSDevs) MachineResources(id string) (*proto.Machine, *proto.MetricSample, *bool) {
	osName, ok := f[id]
	if !ok {
		return nil, nil, nil
	}
	return &proto.Machine{ID: id, OS: osName, System: &proto.System{OS: osName}}, nil, nil
}

func TestCheckSameOSDeviceRerouteAndRehomeFallback(t *testing.T) {
	devs := fakeOSDevs{"linux-a": "linux", "linux-b": "linux", "mac-a": "darwin"}
	linuxA := assistantwire.Device{ID: "linux-a", Name: "Linux A", Home: "/home/dev"}
	linuxB := assistantwire.Device{ID: "linux-b", Name: "Linux B", Home: "/home/dev2"}
	macA := assistantwire.Device{ID: "mac-a", Name: "Mac A", Home: "/Users/dev"}
	canon := func(id string) string { return id }
	rehome := func(dir string, from, to assistantwire.Device) string {
		if rest, ok := strings.CutPrefix(dir, from.Home+"/"); ok {
			return to.Home + "/" + rest
		}
		return dir
	}

	if key, _, err := placement.CheckSameOSDeviceReroute(devs, "linux-a", linuxA, macA, canon, nil); err == nil || key != "os_mismatch" {
		t.Fatalf("linux->darwin = (%q, %v), want os_mismatch", key, err)
	}
	if key, _, err := placement.CheckSameOSDeviceReroute(devs, "linux-a", linuxA, linuxB, canon, nil); err != nil || key != "" {
		t.Fatalf("linux->linux = (%q, %v), want allowed", key, err)
	}
	if got := placement.RehomeFallback(devs, "/home/dev/repo", linuxA, macA, rehome); got != "/home/dev/repo" {
		t.Fatalf("cross-OS absolute path must not rehome: got %q", got)
	}
	if got := placement.RehomeFallback(devs, "/home/dev/repo", linuxA, linuxB, rehome); got != "/home/dev2/repo" {
		t.Fatalf("same-OS path should rehome: got %q", got)
	}
	if got := placement.RehomeFallback(devs, "~/repo", linuxA, macA, rehome); got != "~/repo" {
		t.Fatalf("tilde path stays tilde for alt expansion: got %q", got)
	}
}
