package dispatchcap

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorkspaceReceipt(t *testing.T) {
	r := &assistantwire.ResolvedLaunchWire{Capability: "workspace", LegacyMode: "acceptEdits"}
	if got := EchoTask(r, ""); got != Echo("workspace", "acceptEdits") {
		t.Fatal(got)
	}
	if got := EchoTask(r, "plan"); got != Echo("workspace", "plan") {
		t.Fatal(got)
	}
}

func TestEcho(t *testing.T) {
	cases := []struct {
		name             string
		capability, mode string
		want             string
	}{
		{"both", "readonly", "plan", " [capability=readonly, permission_mode=plan]"},
		{"capability only", "workspace", "", " [capability=workspace]"},
		{"mode only", "", "default", " [permission_mode=default]"},
		{"neither", "", "", ""},
		{"trims", "  full ", " bypassPermissions ", " [capability=full, permission_mode=bypassPermissions]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Echo(tc.capability, tc.mode); got != tc.want {
				t.Fatalf("Echo(%q,%q) = %q, want %q", tc.capability, tc.mode, got, tc.want)
			}
		})
	}
}

func TestCallerNamedMode(t *testing.T) {
	for _, mode := range []string{"plan", "default", "acceptEdits", "auto", "dontAsk", "bypassPermissions"} {
		if !CallerNamedMode(mode) {
			t.Errorf("CallerNamedMode(%q) = false, want true", mode)
		}
	}
	for _, mode := range []string{"", "  ", "readonly", "workspace", "bypass", "PLAN", "unknown"} {
		if CallerNamedMode(mode) {
			t.Errorf("CallerNamedMode(%q) = true, want false", mode)
		}
	}
}

func TestFailClosedReadonly(t *testing.T) {
	if !FailClosedReadonly(true) {
		t.Error("prompt-only/unsupported readonly must fail closed")
	}
	if FailClosedReadonly(false) {
		t.Error("strong-enforced readonly must proceed")
	}
}

func TestExplicitCallerPermission(t *testing.T) {
	blank := "   "
	named := "plan"
	for _, p := range []*string{nil, &blank} {
		if ExplicitCallerPermission(p) {
			t.Errorf("ExplicitCallerPermission(%v) = true, want false", p)
		}
	}
	if !ExplicitCallerPermission(&named) {
		t.Error("ExplicitCallerPermission(&\"plan\") = false, want true")
	}
}

func TestEchoLaunchPermission(t *testing.T) {
	cases := []struct {
		name             string
		params           map[string]any
		capability, mode string
		want             string
	}{
		{"params mode wins", map[string]any{"permission_mode": "acceptEdits"}, "readonly", "plan", " [capability=readonly, permission_mode=acceptEdits]"},
		{"missing params falls back", map[string]any{}, "readonly", "plan", " [capability=readonly, permission_mode=plan]"},
		{"wrong type falls back", map[string]any{"permission_mode": 7}, "full", "default", " [capability=full, permission_mode=default]"},
		{"nil params", nil, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EchoLaunchPermission(tc.params, tc.capability, tc.mode); got != tc.want {
				t.Fatalf("EchoLaunchPermission = %q, want %q", got, tc.want)
			}
		})
	}
}

// A named full is Allow all on every runtime, Codex's too, whose own default is not Allow all: left to the defaults, a
// capability=full task on Codex used to settle the hub's default mode instead. An explicit caller mode, read-only and
// a read-only launch keep theirs.
func TestNamedFullSettlesAllowAll(t *testing.T) {
	for _, runtime := range []string{"codex", "claude", "agy", "cursor"} {
		r := assistantwire.ResolvedLaunchWire{Capability: "full", Runtime: runtime, LegacyMode: proto.ModeBypass}
		if got := TaskWorkspaceMode(" Full ", r, nil, false); got != proto.ModeBypass {
			t.Errorf("%s: capability=full settled %q", runtime, got)
		}
	}
	r := assistantwire.ResolvedLaunchWire{Capability: "full", Runtime: "codex"}
	caller := proto.ModeDefault
	if got := TaskWorkspaceMode("full", r, &caller, false); got != "" {
		t.Errorf("explicit caller mode overridden with %q", got)
	}
	if got := TaskWorkspaceMode("full", r, nil, true); got != "" {
		t.Errorf("read-only overridden with %q", got)
	}
	if got := TaskWorkspaceMode("full", assistantwire.ResolvedLaunchWire{Capability: "readonly"}, nil, false); got != "" {
		t.Errorf("read-only launch overridden with %q", got)
	}
}

func TestWorkspaceSettlement(t *testing.T) {
	r := assistantwire.ResolvedLaunchWire{Capability: "workspace", Runtime: "claude", LegacyMode: "acceptEdits"}
	for _, source := range []string{"explicit", "preset", "space_default"} {
		r.Sources.Capability = source
		request, want := "", ""
		if source == "explicit" {
			request, want = "workspace", "acceptEdits"
		}
		if got := TaskWorkspaceMode(request, r, nil, false); got != want {
			t.Errorf("%s: %q", source, got)
		}
		if got := TaskWorkspaceMode(request, r, nil, true); got != "" {
			t.Errorf("overrode read-only with %s", got)
		}
	}
}

// Every proto.PermissionModes member is explicitly ranked; "auto" is never treated as "plan" and unknown modes fail
// closed (moved from the assistant root's a2a subagent test).
func TestPermissionModeRank(t *testing.T) {
	for _, m := range proto.PermissionModes {
		rank, ok := PermissionModeRank(m)
		if !ok {
			t.Fatalf("proto.PermissionModes entry %q missing from a2aPermissionRank", m)
		}
		if (m == "plan") != (rank == 0) {
			t.Fatalf("mode %q rank=%d, only plan may have rank 0", m, rank)
		}
	}
	if _, ok := PermissionModeRank("unknown_mode"); ok {
		t.Fatal("unknown permission mode must fail closed")
	}
}

func TestBashInspection(t *testing.T) {
	bash := func(command string) proto.Interaction {
		raw, _ := json.Marshal(map[string]string{"command": command})
		return proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Cwd: "/code/app", ToolInput: raw}
	}
	gated := bash("git status")
	gated.GatedCommand = &proto.GatedCommandSummary{}
	loop := "for f in a b; do cat $f; done"
	for _, c := range []struct {
		name                         string
		ix                           proto.Interaction
		loop, read                   bool
		inspection, ask, unconfirmed bool
	}{
		{"proven inspection", bash("git status"), false, true, true, false, false},
		{"inspection its computer did not prove", bash("git status"), false, false, false, true, true},
		{"proven loop", bash(loop), true, true, true, false, false},
		{"loop without its operands proven", bash(loop), false, true, false, false, false},
		{"no command", bash("  "), true, true, false, true, false},
		{"write", bash("rm -rf build"), true, true, false, false, false},
		{"unproven write", bash("rm -rf build"), false, false, false, false, false},
		{"gated", gated, true, true, false, false, false},
	} {
		inspection, ask, unconfirmed := BashInspection(c.ix, c.loop, c.read)
		if inspection != c.inspection || ask != c.ask || unconfirmed != c.unconfirmed {
			t.Errorf("%s: inspection=%v ask=%v unconfirmed=%v, want %v %v %v", c.name, inspection, ask, unconfirmed, c.inspection, c.ask, c.unconfirmed)
		}
	}
}

func TestOnlyNativePermissionClaims(t *testing.T) {
	for _, ix := range []proto.Interaction{
		{Kind: proto.IxPlan}, {Kind: proto.IxPermission, Agent: "codex"}, {Kind: proto.IxPermission, OutwardWrite: true}, {Kind: proto.IxPermission, GatedCommand: &proto.GatedCommandSummary{}}, {Kind: proto.IxPermission, MCPServerName: "external"},
	} {
		ix.ToolName, ix.LoopPathsVerified, ix.WorkspaceWriteVerified, ix.ReadPathsVerified = "Bash", true, true, true
		if loop, write, read := NativeClaims(ix); loop || write || read {
			t.Fatalf("trusted external claim: %+v", ix)
		}
	}
	if _, _, read := NativeClaims(proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ReadPathsVerified: true}); !read {
		t.Fatal("dropped a native read proof")
	}
	if _, _, read := NativeClaims(proto.Interaction{Kind: proto.IxPermission, ToolName: "Read", ReadPathsVerified: true}); read {
		t.Fatal("trusted a read proof on a tool other than Bash")
	}
}

// A named workspace settles accept-edits on Antigravity, as on Claude Code: it is the workspace mode both starts pass
// explicitly (agy --mode accept-edits). Its default is agy's local settings, which the card cannot confirm.
func TestWorkspaceSettlesAcceptEditsOnAgy(t *testing.T) {
	for _, runtime := range []string{"agy", "claude"} {
		if got := TaskWorkspaceMode("workspace", assistantwire.ResolvedLaunchWire{Capability: "workspace", Runtime: runtime, LegacyMode: proto.ModeDefault}, nil, false); got != "acceptEdits" {
			t.Errorf("%s: capability=workspace settled %q, want acceptEdits", runtime, got)
		}
	}
	if got := TaskWorkspaceMode("workspace", assistantwire.ResolvedLaunchWire{Capability: "workspace", Runtime: "codex", LegacyMode: proto.ModeDefault}, nil, false); got != proto.ModeDefault {
		t.Errorf("codex: capability=workspace settled %q, want default", got)
	}
}
