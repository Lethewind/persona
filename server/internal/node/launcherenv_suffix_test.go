//go:build !node_shard || node_launcher

package node

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// relayWindowLauncher is the shape of a relay whose model catalog names bare IDs and carries the 1M window as a
// numeric field (models[].context_window plus max_context/compact_window). disableMarker is the per-launcher
// capability the fix adds: such a relay does not route the "[1m]" name marker, so Persona must keep every model ID
// bare while still sending the window numerically.
func relayWindowLauncher(disableMarker bool) proto.ManagedLauncher {
	return proto.ManagedLauncher{
		Name: "relay", Kind: "launcher", API: "messages",
		BaseURL: "https://relay.example.com", Auth: "bearer", APIKey: "sk-test-relay",
		Model:         "vendor/glm-model",
		OpusModel:     "vendor/glm-model",
		SonnetModel:   "vendor/glm-model",
		FableModel:    "vendor/glm-model",
		HaikuModel:    "vendor/flash-model",
		SmallModel:    "vendor/flash-model",
		SubagentModel: "vendor/flash-model",
		MaxContext:    1000000,
		CompactWindow: 1000000,
		Models: []proto.ProviderModel{
			{ID: "vendor/glm-model", Name: "GLM Model", ContextWindow: 1000000},
			{ID: "vendor/flash-model", Name: "Flash Model", ContextWindow: 1000000},
		},
		DisableOneMillionSuffix: disableMarker,
	}
}

// relayBareModelVars are the seven process model variables the relay catalog knows as bare IDs.
var relayBareModelVars = map[string]string{
	"ANTHROPIC_MODEL":                "vendor/glm-model",
	"ANTHROPIC_DEFAULT_OPUS_MODEL":   "vendor/glm-model",
	"ANTHROPIC_DEFAULT_SONNET_MODEL": "vendor/glm-model",
	"ANTHROPIC_DEFAULT_FABLE_MODEL":  "vendor/glm-model",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "vendor/flash-model",
	"ANTHROPIC_SMALL_FAST_MODEL":     "vendor/flash-model",
	"CLAUDE_CODE_SUBAGENT_MODEL":     "vendor/flash-model",
}

// The inferred launcher projection used to attribute running sessions matches the bare model the process runs.
func TestBuildManagedInferLaunchersKeepsBareRelayModel(t *testing.T) {
	l := relayWindowLauncher(true)
	infer := buildManagedInferLaunchers(map[string]proto.ManagedLauncher{l.Name: l})
	if len(infer) != 1 || infer[0].Model != "vendor/glm-model" {
		t.Fatalf("buildManagedInferLaunchers = %+v, want one relay projected with the bare model", infer)
	}
}

// Session starts, health checks, resumes and per-start gateway alias settings (control.go -> claudeModelAliasSettings)
// keep all seven model variables and --model bare when DisableOneMillionSuffix is true, while the default launcher
// continues to emit "[1m]".
func TestProviderModelArgAndGatewaySettingsHonorSuffixCapability(t *testing.T) {
	bare := relayWindowLauncher(true)
	marked := relayWindowLauncher(false)
	marked.Name = "relay-marked"

	for _, tc := range []struct {
		alias, wantBare, wantMarked string
	}{
		{"opus[1m]", "vendor/glm-model", "vendor/glm-model[1m]"},
		{"sonnet[1m]", "vendor/glm-model", "vendor/glm-model[1m]"},
		{"fable[1m]", "vendor/glm-model", "vendor/glm-model[1m]"},
		{"best[1m]", "vendor/glm-model", "vendor/glm-model[1m]"},
		{"opusplan[1m]", "vendor/glm-model", "vendor/glm-model[1m]"},
		{"haiku[1m]", "vendor/flash-model", "vendor/flash-model[1m]"},
	} {
		if got := providerModelArg(bare, tc.alias); got != tc.wantBare {
			t.Errorf("bare providerModelArg(%q) = %q, want %q", tc.alias, got, tc.wantBare)
		}
		if got := providerModelArg(marked, tc.alias); got != tc.wantMarked {
			t.Errorf("control providerModelArg(%q) = %q, want %q", tc.alias, got, tc.wantMarked)
		}
	}

	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	n.setManaged([]proto.ManagedLauncher{bare, marked})
	bareShared, err := n.mergeManagedSettings(bare.Name, bare, "")
	if err != nil {
		t.Fatal(err)
	}
	markedShared, err := n.mergeManagedSettings(marked.Name, marked, "")
	if err != nil {
		t.Fatal(err)
	}

	for _, requested := range []string{"", "opus[1m]", "opusplan[1m]", "claude[1m]"} {
		path, selected, err := n.claudeModelAliasSettings(t.Context(), bare.Name, home, bareShared, nil, requested)
		if err != nil {
			t.Fatalf("bare claudeModelAliasSettings(%q): %v", requested, err)
		}
		if selected != "vendor/glm-model" {
			t.Errorf("bare requested=%q: selected=%q, want vendor/glm-model", requested, selected)
		}
		settings := readSettings(t, path)
		if settings["model"] != "vendor/glm-model" {
			t.Errorf("bare requested=%q: settings model=%v, want vendor/glm-model", requested, settings["model"])
		}
		settingsEnv := settings["env"].(map[string]any)
		for key, want := range relayBareModelVars {
			if got := settingsEnv[key]; got != want {
				t.Errorf("bare requested=%q: settings env %s=%v, want %q", requested, key, got, want)
			}
		}
		if got := settingsEnv["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]; got != "1000000" {
			t.Errorf("bare requested=%q: CLAUDE_CODE_MAX_CONTEXT_TOKENS=%v, want 1000000", requested, got)
		}
		for key, value := range settingsEnv {
			if s, ok := value.(string); ok && strings.Contains(s, oneMillionSuffix) {
				t.Errorf("bare requested=%q: settings env %s=%q still carries [1m]", requested, key, s)
			}
		}

		controlPath, controlSelected, err := n.claudeModelAliasSettings(t.Context(), marked.Name, home, markedShared, nil, requested)
		if err != nil {
			t.Fatalf("control claudeModelAliasSettings(%q): %v", requested, err)
		}
		if controlSelected != "vendor/glm-model[1m]" {
			t.Errorf("control requested=%q: selected=%q, want vendor/glm-model[1m]", requested, controlSelected)
		}
		controlEnv := readSettings(t, controlPath)["env"].(map[string]any)
		if got := controlEnv["ANTHROPIC_MODEL"]; got != "vendor/glm-model[1m]" {
			t.Errorf("control requested=%q: ANTHROPIC_MODEL=%v, want vendor/glm-model[1m]", requested, got)
		}
		if got := controlEnv["ANTHROPIC_DEFAULT_HAIKU_MODEL"]; got != "vendor/flash-model[1m]" {
			t.Errorf("control requested=%q: ANTHROPIC_DEFAULT_HAIKU_MODEL=%v, want vendor/flash-model[1m]", requested, got)
		}
	}
}

// `personad launch` (launcher.env -> launcherEnvResponse.claudeArgs) and managedClaudeFingerprint propagate
// DisableOneMillionSuffix so command-line tier aliases keep bare IDs in both argv and generated override settings.
func TestPersonadLaunchAndFingerprintHonorSuffixCapability(t *testing.T) {
	dir := t.TempDir()
	n := &Node{home: dir, dir: dir}
	bare := relayWindowLauncher(true)
	marked := relayWindowLauncher(false)
	marked.Name = "relay-marked"

	bareBase, err := n.mergeManagedSettings(bare.Name, bare, "")
	if err != nil {
		t.Fatal(err)
	}
	markedBase, err := n.mergeManagedSettings(marked.Name, marked, "")
	if err != nil {
		t.Fatal(err)
	}
	n.setManaged([]proto.ManagedLauncher{bare, marked})

	runLaunchArgs := func(name, settingsPath, alias string) ([]string, map[string]any) {
		t.Helper()
		raw, err := json.Marshal(n.launcherEnv(name))
		if err != nil {
			t.Fatal(err)
		}
		var resp launcherEnvResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		argv, err := resp.claudeArgs([]string{"--settings", settingsPath, "--model", alias}, dir, func(msg string) { t.Fatal(msg) })
		if err != nil {
			t.Fatal(err)
		}
		return argv, readSettings(t, settingsArg(argv))["env"].(map[string]any)
	}

	for _, alias := range []string{"opus[1m]", "opusplan[1m]"} {
		argv, bareEnv := runLaunchArgs(bare.Name, bareBase, alias)
		if got := modelArg(argv); got != "vendor/glm-model" {
			t.Errorf("bare launch %s: modelArg=%q, want vendor/glm-model", alias, got)
		}
		if slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, oneMillionSuffix) }) {
			t.Errorf("bare launch %s: argv %q still carries [1m]", alias, argv)
		}
		for key, want := range relayBareModelVars {
			if got := bareEnv[key]; got != want {
				t.Errorf("bare launch %s: settings env %s=%v, want %q", alias, key, got, want)
			}
		}
		if got := bareEnv["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]; got != "1000000" {
			t.Errorf("bare launch %s: CLAUDE_CODE_MAX_CONTEXT_TOKENS=%v, want 1000000", alias, got)
		}

		controlArgv, controlEnv := runLaunchArgs(marked.Name, markedBase, alias)
		if got := modelArg(controlArgv); got != "vendor/glm-model[1m]" {
			t.Errorf("control launch %s: modelArg=%q, want vendor/glm-model[1m]", alias, got)
		}
		if got := controlEnv["ANTHROPIC_MODEL"]; got != "vendor/glm-model[1m]" {
			t.Errorf("control launch %s: ANTHROPIC_MODEL=%v, want vendor/glm-model[1m]", alias, got)
		}
	}

	// Even when Models lists no >200K entry, toggling DisableOneMillionSuffix updates the config fingerprint because
	// launch-time tier-alias resolution depends on it.
	unlisted := proto.ManagedLauncher{Name: "gw", BaseURL: "https://relay.example.com", Model: "vendor/glm-model", Args: []string{"--model=opus[1m]"}}
	unlistedBare := unlisted
	unlistedBare.DisableOneMillionSuffix = true
	if managedClaudeFingerprint(unlisted) == managedClaudeFingerprint(unlistedBare) {
		t.Fatal("managedClaudeFingerprint did not change when DisableOneMillionSuffix toggled")
	}
}
