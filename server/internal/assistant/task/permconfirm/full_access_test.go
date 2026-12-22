package permconfirm_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Claude Code launcher hosted by herdr that reaches the hub with a listed permission set (a hub-side launcher
// entry for the computer) still takes Full access: Claude Code's modes are fixed and its start ignores a list, so the
// confirmation check must not narrow them. A runtime agent's list still narrows it.
func TestSupportsConfirmedModeHerdrClaudeIgnoresListedModes(t *testing.T) {
	listed := proto.PermissionModeSetOf(proto.ModeDefault, "acceptEdits", proto.ModePlan)
	launch := assistantwire.ResolvedLaunchWire{LegacyLauncher: "claude", Runtime: "claude", Host: proto.EngineHerdr}
	claude := models.StartAgent{Agent: "claude", Snapshot: "claude", Source: "zshrc", PermissionModes: listed}
	for _, mode := range []string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass} {
		if !permconfirm.SupportsConfirmedMode(proto.EngineHerdr, launch, claude, mode) {
			t.Errorf("herdr Claude Code with a listed set refused %s", mode)
		}
	}
	codex := models.StartAgent{Agent: "codex", Snapshot: "codex", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}
	if permconfirm.SupportsConfirmedMode(proto.EngineHerdr, assistantwire.ResolvedLaunchWire{LegacyLauncher: "codex", Host: proto.EngineHerdr}, codex, proto.ModeBypass) {
		t.Error("a Codex launcher whose list lacks bypassPermissions was offered Full access")
	}

	var p assistantwire.TaskPermissionPreview
	permconfirm.EvaluateResolvedPermission(&p, "mac", proto.EngineHerdr, launch, claude, false, false, false, proto.ModeBypass, "full", "", "", "", "",
		nil, func() string { return proto.ModeDefault }, func() bool { return false })
	if p.Reason != "" || p.Effective != proto.ModeBypass {
		t.Fatalf("herdr Claude Code Full access preview = %+v, want effective %s and no reason", p, proto.ModeBypass)
	}
}

// The card confirms a mode wherever the node's start passes it for the agent (node/workagent.go, runtime.js, the Orca
// bridge), and only there: Antigravity's own flags in a pane (accept-edits, Allow all) and its companion's modes (not
// auto, which can turn into Allow all), Cursor's --force, the modes an Orca launcher lists, and not a pane's default,
// for which neither passes a flag; and for
// default, an Auto Accept launcher's Allow all, and Allow all passed to a runtime engine's provider. Codex in a mode
// its own config decides stays unconfirmed, and so does a mode a launcher's list leaves out.
func TestSupportsConfirmedModeFollowsWhatTheStartPasses(t *testing.T) {
	all := []string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}
	for _, tc := range []struct {
		name, engine string
		launch       assistantwire.ResolvedLaunchWire
		fit          models.StartAgent
		want         []string
	}{
		{"agy in a pane", proto.EngineHerdr, assistantwire.ResolvedLaunchWire{LegacyLauncher: "agy"},
			models.StartAgent{Agent: "agy", Snapshot: "agy", Source: "zshrc"}, []string{"acceptEdits", proto.ModeBypass}}, // no flag for default
		{"agy on its companion", "", assistantwire.ResolvedLaunchWire{Runtime: "agy", Host: "companion"},
			models.StartAgent{Agent: "agy", Snapshot: "agy", Source: "agy"}, []string{proto.ModeDefault, "acceptEdits", proto.ModeBypass}},
		{"agy whose companion lacks Accept edits", "", assistantwire.ResolvedLaunchWire{Runtime: "agy", Host: proto.HostAgy},
			models.StartAgent{Agent: "agy", Snapshot: "agy", Source: "agy", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, proto.ModeBypass)},
			[]string{proto.ModeDefault, proto.ModeBypass}},
		{"cursor in a pane", proto.EngineHerdr, assistantwire.ResolvedLaunchWire{LegacyLauncher: "cursor"},
			models.StartAgent{Agent: "cursor", Snapshot: "cursor", Source: "zshrc"}, []string{proto.ModeBypass}}, // no flag for default
		{"an Orca chat launcher", proto.EngineOrca, assistantwire.ResolvedLaunchWire{LegacyLauncher: "orca-codex", Runtime: "codex", Host: proto.EngineOrca},
			models.StartAgent{Agent: "codex", Snapshot: "codex", Source: proto.EngineOrca, PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, "auto", proto.ModeBypass)},
			[]string{proto.ModeDefault, "auto", proto.ModeBypass}},
		{"Claude Code on Orca (its bridge passes four modes it lists none of)", proto.EngineOrca, assistantwire.ResolvedLaunchWire{LegacyLauncher: "orca-claude", Runtime: "claude", Host: proto.EngineOrca},
			models.StartAgent{Agent: "claude", Snapshot: "claude", Source: proto.EngineOrca}, all},
		{"Claude Code on Paseo with a list", proto.EnginePaseo, assistantwire.ResolvedLaunchWire{LegacyLauncher: "paseo-claude", Runtime: "claude", Host: proto.EnginePaseo},
			models.StartAgent{Agent: "claude", Snapshot: "claude", Source: proto.EnginePaseo, PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}, nil},
		{"Claude Code on Paseo", proto.EnginePaseo, assistantwire.ResolvedLaunchWire{LegacyLauncher: "paseo-claude", Runtime: "claude", Host: proto.EnginePaseo},
			models.StartAgent{Agent: "claude", Snapshot: "claude", Source: proto.EnginePaseo}, []string{proto.ModeBypass}},
		{"an Auto Accept provider", "", assistantwire.ResolvedLaunchWire{LegacyLauncher: "grok"},
			models.StartAgent{Agent: "paseo", Snapshot: "paseo", Source: "paseo", AutoAccept: true}, []string{proto.ModeBypass}},
		{"Codex on Paseo", proto.EnginePaseo, assistantwire.ResolvedLaunchWire{LegacyLauncher: "codex-cpa"},
			models.StartAgent{Agent: "codex", Snapshot: "codex", Source: "paseo"}, []string{proto.ModeBypass}},
		{"Codex in a pane", proto.EngineHerdr, assistantwire.ResolvedLaunchWire{LegacyLauncher: "codex"},
			models.StartAgent{Agent: "codex", Snapshot: "codex", Source: "zshrc"}, []string{proto.ModeBypass}},
		{"Codex whose list lacks Allow all", proto.EngineHerdr, assistantwire.ResolvedLaunchWire{LegacyLauncher: "codex"},
			models.StartAgent{Agent: "codex", Snapshot: "codex", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, mode := range all {
				if permconfirm.SupportsConfirmedMode(tc.engine, tc.launch, tc.fit, mode) {
					got = append(got, mode)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("confirmed %v, want %v", got, tc.want)
			}
		})
	}
}

// What the card shows for a mode Persona cannot confirm depends on who asked for it. A mode the hub alone settled (its
// default, nothing named) goes to the start as it would without the card, so the row is the Agent's own settings and
// can start; a mode the caller, a configuration or the task it continues named is unsupported. An agent that takes no
// mode starts in none whatever the task says. A support judgement lists all the target accepts for an unsupported row.
func TestEvaluateResolvedPermissionSaysWhoDecides(t *testing.T) {
	codex := models.StartAgent{Agent: "codex", Snapshot: "codex", Source: "zshrc"}
	launch := assistantwire.ResolvedLaunchWire{LegacyLauncher: "codex", Runtime: "codex"}
	eval := func(fit models.StartAgent, r assistantwire.ResolvedLaunchWire, taskPerm, taskCap string, caller *string, readonly, support bool) assistantwire.TaskPermissionPreview {
		var p assistantwire.TaskPermissionPreview
		permconfirm.EvaluateResolvedPermission(&p, "box", "", r, fit, readonly, readonly, support, taskPerm, taskCap, "", "", "", proto.ModeDefault, caller,
			func() string { return proto.ModeDefault }, func() bool { return false })
		return p
	}
	if p := eval(codex, launch, proto.ModeDefault, "", nil, false, false); p.Reason != "" || p.Source != "native" {
		t.Errorf("Codex in the hub's default = %+v, want the Agent's own settings", p)
	}
	named := proto.ModeDefault
	if p := eval(codex, launch, proto.ModeDefault, "", &named, false, false); p.Reason != "unsupported" {
		t.Errorf("Codex in a named default = %+v, want unsupported", p)
	}
	configured := launch
	configured.ConfiguredMode = "acceptEdits"
	if p := eval(codex, configured, "", "", nil, false, false); p.Reason != "unsupported" || p.Requested != "acceptEdits" {
		t.Errorf("Codex in a configured acceptEdits = %+v, want unsupported", p)
	}
	if p := eval(codex, launch, "", "full", nil, false, false); p.Reason != "" || p.Effective != proto.ModeBypass {
		t.Errorf("Codex with capability=full = %+v, want Full access", p)
	}
	p := eval(codex, launch, "", "workspace", nil, false, false)
	if p.Reason != "unsupported" || len(p.AllowedModes) != 0 {
		t.Errorf("Codex with capability=workspace on the card = %+v, want unsupported offering nothing above workspace", p)
	}
	p = eval(codex, launch, "", "workspace", nil, false, true)
	if p.Reason != "unsupported" || !slices.Equal(p.AllowedModes, []string{proto.ModePlan, proto.ModeBypass}) {
		t.Errorf("Codex with capability=workspace judged for support = %+v, want plan and bypassPermissions accepted", p)
	}
	for _, agent := range []string{"pi", "traex", "omp"} {
		fit := models.StartAgent{Agent: agent, Snapshot: agent, Source: "zshrc"}
		for _, readonly := range []bool{false, true} {
			if p := eval(fit, assistantwire.ResolvedLaunchWire{LegacyLauncher: agent}, "acceptEdits", "workspace", &named, readonly, false); p.Reason != "" || p.Source != "native" {
				t.Errorf("%s (read-only %v) = %+v, want the Agent's own settings", agent, readonly, p)
			}
		}
	}
	if p := eval(models.StartAgent{Agent: "pi", Snapshot: "pi", Source: "zshrc"}, assistantwire.ResolvedLaunchWire{LegacyLauncher: "pi"}, "", "plan", nil, false, false); p.Reason != "unsupported" {
		t.Errorf("pi with capability=plan = %+v, want unsupported: it holds no plan phase", p)
	}
}

// task_plan's refusal names the capability the task asked, as asked, and everything the target accepts with the
// capability that asks for each; it refuses only an unsupported row.
func TestRefuseUnstartableNamesAcceptedCapabilities(t *testing.T) {
	for _, reason := range []string{"", "unverified", "readonly", "blocked_dependency"} {
		if err := permconfirm.RefuseUnstartable(assistantwire.TaskPermissionPreview{Reason: reason}, nil, "full", false, permconfirm.OutcomeNotSaved); err != nil {
			t.Fatalf("reason %q refused: %v", reason, err)
		}
	}
	p := assistantwire.TaskPermissionPreview{Reason: "unsupported", Requested: proto.ModeDefault, Source: "explicit", Machine: "box", Launcher: "codex", Agent: "codex"}
	accepted := []string{proto.ModePlan, proto.ModeBypass}
	err := permconfirm.RefuseUnstartable(p, accepted, "workspace", false, permconfirm.OutcomeNotSaved)
	for _, want := range []string{"codex on box runs Codex", "default (capability=workspace)", "capability=readonly (plan), capability=full (bypassPermissions)"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal = %v, want it to say %q", err, want)
		}
	}
	p.Requested = proto.ModePlan
	if err := permconfirm.RefuseUnstartable(p, []string{proto.ModeBypass}, " Plan ", false, permconfirm.OutcomeNotSaved); err == nil ||
		!strings.Contains(err.Error(), "plan (capability=plan)") || strings.Contains(err.Error(), "capability=readonly") {
		t.Fatalf("plan refusal = %v, want capability=plan as asked, not readonly", err)
	}
	p.Requested = "acceptEdits"
	if err := permconfirm.RefuseUnstartable(p, []string{proto.ModeDefault, "acceptEdits", proto.ModeBypass}, "", false, permconfirm.OutcomeNotSaved); err == nil ||
		!strings.Contains(err.Error(), "acceptEdits (permission source: explicit)") || !strings.Contains(err.Error(), "capability=workspace (default, acceptEdits), capability=full (bypassPermissions)") {
		t.Fatalf("refusal = %v, want the mode's source and modes grouped by capability", err)
	}
	if err := permconfirm.RefuseUnstartable(p, nil, "full", true, permconfirm.OutcomeNotSaved); err == nil || !strings.HasPrefix(err.Error(), "no computer this task may go to can start it: codex on box") ||
		!strings.Contains(err.Error(), "Persona can confirm no start there") {
		t.Fatalf("placed refusal with nothing accepted = %v", err)
	}

	rev := assistantwire.PlanPermissionReview{Permissions: []assistantwire.TaskPermissionPreview{{}, p}}
	task := func(int) (string, bool) { return "", false }
	if err := permconfirm.RefuseUnstartablePlan(rev, nil, permconfirm.OutcomeNotSaved, task); err == nil || !strings.HasPrefix(err.Error(), "task 2: ") {
		t.Fatalf("plan refusal = %v, want task 2", err)
	}
	if err := permconfirm.RefuseUnstartablePlan(rev, errors.New("review failed"), permconfirm.OutcomeNotSaved, task); err != nil {
		t.Fatalf("a failed review refused the plan: %v", err)
	}
	if err := permconfirm.RefuseUnstartablePlan(assistantwire.PlanPermissionReview{Permissions: rev.Permissions[:1]}, nil, permconfirm.OutcomeNotSaved, task); err != nil {
		t.Fatalf("a startable plan was refused: %v", err)
	}
}

// The refusal offers only what a start could confirm, never a mode the launcher is not proven to take, and says what
// became of the plan: an unproven wrapper accepts nothing (its rows are only unverified), a wrapper whose list lacks
// plan is not offered read-only, nor is a runtime without a plan phase; an unknown agent is named as such. Its error is
// one a failed automatic start keeps (IsUnstartable).
func TestRefusalOffersOnlyWhatAStartConfirms(t *testing.T) {
	refused := func(r assistantwire.ResolvedLaunchWire, fit models.StartAgent) assistantwire.TaskPermissionPreview {
		var p assistantwire.TaskPermissionPreview
		permconfirm.EvaluateResolvedPermission(&p, "box", proto.EngineHerdr, r, fit, false, false, true, proto.ModeBypass, "full", "", "", "", "", nil,
			func() string { return proto.ModeDefault }, func() bool { return false })
		return p
	}
	ext := assistantwire.ResolvedLaunchWire{LegacyLauncher: proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef", Runtime: "claude", Host: proto.EngineHerdr}
	if p := refused(ext, models.StartAgent{Agent: "claude", Snapshot: "claude", Source: proto.ExternalLauncherSource, PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault)}); p.Reason != "unsupported" ||
		!slices.Equal(p.AllowedModes, []string{proto.ModeDefault}) {
		t.Errorf("an external wrapper listing only default = %+v, want unsupported accepting only default", p)
	}
	if p := refused(assistantwire.ResolvedLaunchWire{LegacyLauncher: "cc-wrap", Host: proto.EngineHerdr}, models.StartAgent{Agent: "claude", Source: "zshrc"}); len(p.AllowedModes) != 0 {
		t.Errorf("an unproven wrapper's refusal = %+v, want nothing accepted", p)
	}
	agy := models.StartAgent{Agent: "agy", Snapshot: "agy", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan)}
	if p := refused(assistantwire.ResolvedLaunchWire{LegacyLauncher: "agy", Host: proto.EngineHerdr}, agy); p.Reason != "unsupported" || len(p.AllowedModes) != 0 {
		t.Errorf("agy listing default and plan = %+v, want nothing accepted: no flag for default, and a read-only agy task is refused", p)
	}
	// Claude Code on Orca asked Allow all under a workspace ceiling: the refusal lists the bridge's four modes and not
	// plan, a read-only start the Orca bridge refuses.
	var orca assistantwire.TaskPermissionPreview
	permconfirm.EvaluateResolvedPermission(&orca, "box", proto.EngineOrca, assistantwire.ResolvedLaunchWire{LegacyLauncher: "orca-claude", Runtime: "claude", Host: proto.EngineOrca},
		models.StartAgent{Agent: "claude", Snapshot: "claude", Source: proto.EngineOrca}, false, false, true, proto.ModeBypass, "workspace", "", "", "", "", nil,
		func() string { return proto.ModeDefault }, func() bool { return false })
	if orca.Reason != "unsupported" || !slices.Equal(orca.AllowedModes, []string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}) {
		t.Errorf("orca-claude over its workspace ceiling = %+v, want the bridge's four modes accepted and no plan", orca)
	}
	err := permconfirm.RefuseUnstartable(assistantwire.TaskPermissionPreview{Reason: "unsupported", Requested: proto.ModeBypass, Machine: "box", Launcher: "cc-wrap"}, nil, "full", false, permconfirm.OutcomeStartFailed)
	if err == nil || strings.Contains(err.Error(), "runs ,") || !strings.Contains(err.Error(), "runs an Agent Persona cannot verify") ||
		!strings.Contains(err.Error(), permconfirm.OutcomeStartFailed) || !permconfirm.IsUnstartable(err) {
		t.Fatalf("refusal of an unknown agent = %v", err)
	}
	if permconfirm.FallbackOutcome(true) != permconfirm.OutcomeCardKept || permconfirm.FallbackOutcome(false) != permconfirm.OutcomeStartFailed {
		t.Fatal("FallbackOutcome")
	}
}

// Only a computer placement's rules considered is judged; with none (its only candidate offline), the row waits.
func TestNoComputerStartsJudgesOnlyWhatPlacementConsidered(t *testing.T) {
	unsupported := func(string) string { return "unsupported" }
	if got := permconfirm.NoComputerStarts(nil, unsupported); got != "" {
		t.Errorf("nothing considered: blamed %q", got)
	}
	if got := permconfirm.NoComputerStarts([]string{"a", "b"}, unsupported); got != "a" {
		t.Errorf("all considered refuse: blamed %q, want a", got)
	}
	if got := permconfirm.NoComputerStarts([]string{"a", "b"}, func(id string) string {
		if id == "b" {
			return "unverified"
		}
		return "unsupported"
	}); got != "" {
		t.Errorf("one considered might start it: blamed %q", got)
	}
}
