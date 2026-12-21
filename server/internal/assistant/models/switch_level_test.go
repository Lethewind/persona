package models

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// legacySessionEngineAgent is the rule turnresume/engine.go carried before the
// convergence into proto. It is the differential oracle for ExecutionNow's
// launcher fallback.
func legacySessionEngineAgent(row proto.Session) string {
	if row.Agent == "" && row.SourceKind != proto.SourceRuntime {
		return "claude"
	}
	return row.Agent
}

func TestAgyAccountSwitchRequiresHandoff(t *testing.T) {
	d := switchDecl()
	account := proto.ShellChannel("agy@work")
	d.Channels[account] = proto.ChannelSupply{Name: account, Kind: proto.ChannelExternalShell, Runtime: "agy"}
	d.Aliases = append(d.Aliases, ExecAlias{Name: "agy@work", Spec: proto.ExecutionSpec{Runtime: "agy", Channel: account}})
	from := ConversationExecution{Machine: "m1", Runtime: "agy", Channel: "gem", Model: "x"}
	to := ConversationExecution{Machine: "m1", Runtime: "agy", Channel: account, Model: "x"}
	if got := d.ClassifySwitch(from, to); got != SwitchHandoff {
		t.Fatalf("cross-account switch = %s, want handoff", got)
	}
}

// Hub classifySwitch must agree with the node's private-profile boundary for Claude Code: managed API-key channels
// resume across channels, while leaving a managed private profile for native/shell or touching an OAuth-only managed
// profile hands off cleanly instead of saving a pick that later fails with HTTP 409 on send.
func TestClassifySwitchClaudeManagedProfileIsolation(t *testing.T) {
	d := switchDecl()
	native := proto.NativeChannel("claude")
	shell := proto.ShellChannel("myclaude")
	d.Channels[native] = proto.ChannelSupply{Name: native, Kind: proto.ChannelNative, Runtime: "claude"}
	d.Channels[shell] = proto.ChannelSupply{Name: shell, Kind: proto.ChannelExternalShell, Runtime: "claude"}
	d.Channels["gw-oauth"] = proto.ChannelSupply{Name: "gw-oauth", Kind: proto.ChannelManaged,
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}}
	d.Aliases = append(d.Aliases,
		ExecAlias{Name: "claude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: native}},
		ExecAlias{Name: "myclaude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: shell}},
		ExecAlias{Name: "gw-oauth", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw-oauth"}},
	)
	d.ClaudeOAuthManaged = map[string]bool{"gw-oauth": true}
	on := func(ch string) ConversationExecution {
		return ConversationExecution{Machine: "m1", Runtime: "claude", Channel: ch, Model: "opus"}
	}
	cases := []struct {
		name     string
		from, to string
		want     proto.SwitchLevel
	}{
		{"managed api-key to managed api-key", "gw", "gw2", SwitchResume},
		{"managed api-key to native claude", "gw", native, SwitchHandoff},
		{"managed api-key to shell launcher", "gw", shell, SwitchHandoff},
		{"native claude to managed api-key", native, "gw", SwitchResume},
		{"managed api-key to managed oauth", "gw", "gw-oauth", SwitchHandoff},
		{"managed oauth to managed api-key", "gw-oauth", "gw", SwitchHandoff},
	}
	for _, tc := range cases {
		if got := d.ClassifySwitch(on(tc.from), on(tc.to)); got != tc.want {
			t.Errorf("%s: classifySwitch = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// An in-place pick checks the same boundary: out of a managed Claude Code profile only to a managed API-key
// connection, and never to a launcher the declarations cannot read (a pick saved in place to native
// claude left every send refused with assistant_launcher_profile_switch).
func TestLeavesPrivateProfile(t *testing.T) {
	d := switchDecl()
	native := proto.NativeChannel("claude")
	d.Channels[native] = proto.ChannelSupply{Name: native, Kind: proto.ChannelNative, Runtime: "claude"}
	d.Channels["gw-oauth"] = proto.ChannelSupply{Name: "gw-oauth", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}}
	d.Aliases = append(d.Aliases, ExecAlias{Name: "claude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: native}},
		ExecAlias{Name: "gw-oauth", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "gw-oauth"}})
	d.ClaudeOAuthManaged = map[string]bool{"gw-oauth": true}
	cases := []struct {
		from, to string
		want     bool
	}{
		{"gw", "claude", true},        // managed API-key to native: the reported stuck move
		{"gw", "unknown-shell", true}, // a launcher no declaration stands for is no managed API-key connection
		{"gw", "gw2", false},          // managed API-key connections resume across each other
		{"gw", "gw", false},
		{"claude", "gw", false},  // native transcripts are not in a managed private profile
		{"gw-oauth", "gw", true}, // an OAuth-managed profile binds its transcript
		{"gw", "gw-oauth", true},
		{"oa-codex", "claude", false}, // another runtime: the engine check refuses it
		{"unknown-shell", "claude", false},
	}
	for _, tc := range cases {
		got := d.LeavesPrivateProfile(ConversationExecution{Launcher: tc.from}, ConversationExecution{Launcher: tc.to})
		if got != tc.want {
			t.Errorf("%s -> %s: LeavesPrivateProfile = %v, want %v", tc.from, tc.to, got, tc.want)
		}
		if tc.want && d.ClassifySwitch(ConversationExecution{Machine: "m1", Launcher: tc.from}, ConversationExecution{Machine: "m1", Launcher: tc.to}) != SwitchHandoff {
			t.Errorf("%s -> %s: an explicit switch does not hand off where a pick is refused", tc.from, tc.to)
		}
	}
}

// TestExecutionNowEngineDefaultDifferential pins the row interpretation the
// model base shares with turnresume after the rule moved to proto: Runtime
// empty values are never guessed as claude, old rows default to claude, an
// explicit launcher wins, the active segment takes priority once epoch > 1,
// and RequestedModel overrides the transcript-reported Model.
func TestExecutionNowEngineDefaultDifferential(t *testing.T) {
	requested := "requested-model"
	segmentConv := &db.LogicalConversation{
		MachineID: "m1", SessionID: "s1", Epoch: 2,
		Segments: []logwire.Segment{{
			ID: "seg-2", MachineID: "m2", SessionID: "s1", State: "active",
			Launcher: "seg-launcher", Model: "seg-model", Effort: "high", PermissionMode: "plan",
		}},
		Routes: map[string]db.SegmentRoute{"seg-2": {Runtime: "codex", Channel: "oa"}},
	}
	cases := []struct {
		name           string
		machine        string
		row            proto.Session
		conv           *db.LogicalConversation
		wantMachine    string
		wantLauncher   string
		wantRuntime    string
		wantChannel    string
		wantModel      string
		wantEffort     string
		wantPermission string
	}{
		{
			name:         "old non-runtime empty agent defaults to claude",
			machine:      "fallback-m",
			row:          proto.Session{SessionID: "old"},
			wantMachine:  "fallback-m",
			wantLauncher: "claude",
		},
		{
			name:         "runtime empty agent stays empty, never claude",
			machine:      "fallback-m",
			row:          proto.Session{SessionID: "rt", SourceKind: proto.SourceRuntime},
			wantMachine:  "fallback-m",
			wantLauncher: "",
		},
		{
			name:         "explicit launcher wins over the inferred engine",
			row:          proto.Session{MachineID: "m1", Launcher: "gw", Agent: "claude"},
			wantMachine:  "m1",
			wantLauncher: "gw",
		},
		{
			name:         "explicit launcher on an old empty row still wins",
			row:          proto.Session{MachineID: "m1", Launcher: "gw"},
			wantMachine:  "m1",
			wantLauncher: "gw",
		},
		{
			name:         "explicit agent is the fallback launcher",
			row:          proto.Session{MachineID: "m1", Agent: "codex"},
			wantMachine:  "m1",
			wantLauncher: "codex",
		},
		{
			name:         "RequestedModel overrides the transcript model",
			row:          proto.Session{MachineID: "m1", Agent: "claude", Model: "reported-model", RequestedModel: &requested},
			wantMachine:  "m1",
			wantLauncher: "claude",
			wantModel:    "requested-model",
		},
		{
			name:         "nil RequestedModel keeps the reported model",
			row:          proto.Session{MachineID: "m1", Agent: "claude", Model: "reported-model"},
			wantMachine:  "m1",
			wantLauncher: "claude",
			wantModel:    "reported-model",
		},
		{
			name:           "active segment wins over the row at epoch above one",
			row:            proto.Session{MachineID: "m1", Agent: "claude", Launcher: "row-launcher", Model: "row-model", Effort: "low"},
			conv:           segmentConv,
			wantMachine:    "m2",
			wantLauncher:   "seg-launcher",
			wantRuntime:    "codex",
			wantChannel:    "oa",
			wantModel:      "seg-model",
			wantEffort:     "high",
			wantPermission: "plan",
		},
		{
			name:         "epoch one keeps reading the row even with a segment",
			row:          proto.Session{MachineID: "m1", Agent: "claude", Model: "row-model"},
			conv:         &db.LogicalConversation{Epoch: 1, Segments: segmentConv.Segments, Routes: segmentConv.Routes},
			wantMachine:  "m1",
			wantLauncher: "claude",
			wantModel:    "row-model",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExecutionNow(tc.machine, tc.row, tc.conv)
			if got.Machine != tc.wantMachine || got.Launcher != tc.wantLauncher || got.Runtime != tc.wantRuntime ||
				got.Channel != tc.wantChannel || got.Model != tc.wantModel || got.Effort != tc.wantEffort ||
				got.PermissionMode != tc.wantPermission {
				t.Fatalf("ExecutionNow = %+v, want machine=%q launcher=%q runtime=%q channel=%q model=%q effort=%q permission=%q",
					got, tc.wantMachine, tc.wantLauncher, tc.wantRuntime, tc.wantChannel, tc.wantModel, tc.wantEffort, tc.wantPermission)
			}
			// The row-only fallback must be the shared rule, identical to the
			// legacy turnresume interpretation for every row shape.
			if tc.conv == nil || tc.conv.Epoch <= 1 {
				if tc.row.Launcher == "" && got.Launcher != legacySessionEngineAgent(tc.row) {
					t.Errorf("launcher fallback %q diverges from legacy rule %q", got.Launcher, legacySessionEngineAgent(tc.row))
				}
				if want := proto.SessionEngineAgent(tc.row); want != legacySessionEngineAgent(tc.row) {
					t.Errorf("proto rule %q diverges from legacy rule %q for %+v", want, legacySessionEngineAgent(tc.row), tc.row)
				}
			}
		})
	}
}

func TestClassifySwitch(t *testing.T) {
	d := switchDecl()
	on := func(runtime, channel, model, effort string) ConversationExecution {
		return ConversationExecution{Machine: "m1", Runtime: runtime, Channel: channel, Model: model, Effort: effort}
	}
	cases := []struct {
		name          string
		before, after ConversationExecution
		want          proto.SwitchLevel
	}{
		// L0: the running Claude Code process takes the model (set_model) and the effort (apply_flag_settings)
		{"model on one channel", on("claude", "gw", "opus", ""), on("claude", "gw", "g", "high"), SwitchLive},
		{"effort carried as the model id's suffix", on("claude", "gw", "g", "high"), on("claude", "gw", "g", "xhigh"), SwitchLive},
		{"effort as the runtime's own", on("claude", "gw", "opus", "low"), on("claude", "gw", "opus", "high"), SwitchLive},
		{"a launcher pick and its spec", ConversationExecution{Machine: "m1", Launcher: "gw", Model: "opus"}, on("claude", "gw", "opus", "high"), SwitchLive},
		// L1: another channel of a protocol the runtime speaks, resumed on the same session
		{"channel of the same protocol", on("claude", "gw", "opus", ""), on("claude", "gw2", "opus", ""), SwitchResume},
		// Antigravity switches its model live but not its effort
		{"agy effort", on("agy", "gem", "x", "low"), on("agy", "gem", "x", "high"), SwitchResume},
		// L2: another runtime or computer, an external adapter, another permission mode, a target that does not run
		{"runtime", on("claude", "gw", "opus", ""), on("codex", "oa", "gpt", ""), SwitchHandoff},
		{"computer", on("claude", "gw", "opus", ""), ConversationExecution{Machine: "m2", Runtime: "claude", Channel: "gw", Model: "opus"}, SwitchHandoff},
		{"external adapter", on("claude", "gw", "opus", ""), ConversationExecution{Machine: "m1", Launcher: proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef"}, SwitchHandoff},
		{"permission mode", on("claude", "gw", "opus", ""), ConversationExecution{Machine: "m1", Runtime: "claude", Channel: "gw", Model: "opus", PermissionMode: "plan"}, SwitchHandoff},
		{"a channel the runtime can't speak", on("claude", "gw", "opus", ""), on("claude", "oa", "opus", ""), SwitchHandoff},
	}
	for _, c := range cases {
		if got := d.ClassifySwitch(c.before, c.after); got != c.want {
			t.Errorf("%s: classifySwitch = %q, want %q", c.name, got, c.want)
		}
	}
	// a runtime that cannot resume on another channel hands the conversation off
	rc := d.Runtimes["claude"]
	rc.ResumeAcrossChannel = false
	d.Runtimes["claude"] = rc
	if got := d.ClassifySwitch(on("claude", "gw", "opus", ""), on("claude", "gw2", "opus", "")); got != SwitchHandoff {
		t.Fatalf("no resume across channels: %q", got)
	}
	// a runtime declared to switch nothing live restarts on the same session for a model change
	rc.LiveSwitch = nil
	d.Runtimes["claude"] = rc
	if got := d.ClassifySwitch(on("claude", "gw", "opus", ""), on("claude", "gw", "g", "high")); got != SwitchResume {
		t.Fatalf("no live switch: %q", got)
	}
}

// A session row records the wire model it ran ("g-xhigh"); the kept target names it canonically ("g" at xhigh): the
// fences that guard a switch read both as one execution.
func TestNormalExecutionReadsTheWireModelCanonically(t *testing.T) {
	d := switchDecl()
	row := d.NormalExecution(ConversationExecution{Machine: "m1", Launcher: "gw", Model: "g-xhigh"})
	kept := d.NormalExecution(ConversationExecution{Machine: "m1", Runtime: "claude", Channel: "gw", Launcher: "gw", Model: "g", Effort: "xhigh"})
	if !SameConversationExecution(row, kept) {
		t.Fatalf("row %+v != kept %+v", row, kept)
	}
}

// What a running process was started with is its process revision: a change of the model list alone keeps it (the
// node restarts nothing), a change of the key or address does not.
func TestProcRevIgnoresTheModelList(t *testing.T) {
	l := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example.com",
		Models: []proto.ProviderModel{{ID: "a"}}}, KeySealed: "k1"}
	l.Updated = time.Unix(1, 0)
	base := l.ProcRevFor(l.KeySealed)
	more := l
	more.Models, more.Updated = []proto.ProviderModel{{ID: "a"}, {ID: "b"}}, time.Unix(2, 0)
	if more.ProcRevFor(more.KeySealed) != base || more.SavedRev() == l.SavedRev() {
		t.Fatal("a model list change moved the process revision, or left the entry's")
	}
	rotated := l
	rotated.KeySealed = "k2"
	moved := l
	moved.BaseURL = "https://other.example.com"
	if rotated.ProcRevFor(rotated.KeySealed) == base || moved.ProcRevFor(moved.KeySealed) == base {
		t.Fatal("a key or address change kept the process revision")
	}
}

func TestClassifySwitchAgyLaunchers(t *testing.T) {
	d := switchDecl()
	shell := proto.ShellChannel("agy-work")
	d.Channels[shell] = proto.ChannelSupply{Name: shell, Kind: proto.ChannelExternalShell, Runtime: "agy"}
	d.Aliases = append(d.Aliases, ExecAlias{Name: "agy-work", Spec: proto.ExecutionSpec{Runtime: "agy", Channel: shell}})
	from := ConversationExecution{Machine: "m1", Runtime: "agy", Channel: "gem", Launcher: "gem-agy", Model: "x"}
	to := ConversationExecution{Machine: "m1", Runtime: "agy", Channel: shell, Launcher: "agy-work", Model: "x"}
	for _, pair := range [][2]ConversationExecution{{from, to}, {to, from}} {
		if got := d.ClassifySwitch(pair[0], pair[1]); got != SwitchResume {
			t.Fatalf("%v: got %s, want resume", pair, got)
		}
	}
	alias := from
	alias.Launcher = "other-agy"
	if d.ClassifySwitch(from, alias) != SwitchResume {
		t.Fatal("a launcher change on the same channel must restart the worker")
	}
	to.Machine = "m2"
	if d.ClassifySwitch(from, to) != SwitchHandoff {
		t.Fatal("cross-machine resume")
	}
	to.Machine, to.PermissionMode = "m1", "plan"
	if d.ClassifySwitch(from, to) != SwitchHandoff {
		t.Fatal("permission change resumed")
	}
}
