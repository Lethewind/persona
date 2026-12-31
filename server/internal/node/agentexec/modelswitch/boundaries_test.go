package modelswitch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBuildClaudeSourceSettingsNullEnvAndAdminBounds(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	own := map[string]any{
		"env": map[string]any{
			"ANTHROPIC_BASE_URL":       nil,
			"ANTHROPIC_CUSTOM_HEADERS": nil,
		},
	}
	mine := map[string]any{
		"env": map[string]any{
			"ANTHROPIC_BASE_URL":       nil,
			"ANTHROPIC_CUSTOM_HEADERS": nil,
		},
	}
	bundle, err := json.Marshal(map[string]any{"merged": mine, "own": own, "mine": mine})
	if err != nil {
		t.Fatal(err)
	}
	layers := []map[string]string{
		{"ANTHROPIC_BASE_URL": "https://gw.example.com/v1", "ANTHROPIC_CUSTOM_HEADERS": "X-Team: blue"},
	}

	raw, applied, err := BuildClaudeSourceSettings(bundle, false, layers, nil, 0, modelhttp.Source{Role: "task_agent", Todo: "todo_1"})
	if err != nil || !applied {
		t.Fatalf("null env shadowed lower layer: applied=%v err=%v", applied, err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	envMap, _ := parsed["env"].(map[string]any)
	if got, _ := envMap["ANTHROPIC_BASE_URL"].(string); got != "https://gw.example.com/v1" {
		t.Fatalf("ANTHROPIC_BASE_URL = %q, want lower-layer URL", got)
	}
	headers, _ := envMap["ANTHROPIC_CUSTOM_HEADERS"].(string)
	if !strings.Contains(headers, "X-Team: blue") || !strings.Contains(headers, "X-Persona-Role: task_agent") {
		t.Fatalf("ANTHROPIC_CUSTOM_HEADERS = %q, want preserved X-Team and attribution", headers)
	}

	// Out-of-bounds adminCount must clamp cleanly without panicking.
	for _, adminCount := range []int{-2, len(layers) + 5} {
		gotRaw, gotApplied, gotErr := BuildClaudeSourceSettings(bundle, false, layers, nil, adminCount, modelhttp.Source{Role: "main"})
		if gotErr != nil || !gotApplied || len(gotRaw) == 0 {
			t.Fatalf("adminCount=%d: applied=%v err=%v", adminCount, gotApplied, gotErr)
		}
	}
}

func TestCodexModelSourceDeterminismCloneAndVarCollision(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	home, cwd := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(cwd, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := `model_provider = "custom"
[model_providers.custom]
name = "Example"
base_url = "https://gw.example.com/v1"
wire_api = "responses"
http_headers = { "x-team" = "lower", "X-Team" = "upper", "Authorization" = "secret-token" }
env_http_headers = { "x-var" = "VAR_LOWER", "X-Var" = "VAR_UPPER", "X-Other" = "PERSONA_SOURCE_HEADER_0" }
`
	if err := os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	baseEnv := ModelSourceEnvironment(modelhttp.Source{Role: "task_agent", Todo: "todo_1"}, "/example/personad")
	backing := make([]string, len(baseEnv), len(baseEnv)+8)
	copy(backing, baseEnv)
	fullBacking := backing[:len(baseEnv)+4]
	for i := len(baseEnv); i < len(fullBacking); i++ {
		fullBacking[i] = "SENTINEL"
	}
	callerEnv := fullBacking[:len(baseEnv)]

	firstArgv, firstEnv := CodexModelSource([]string{"codex", "exec", "-"}, callerEnv, cwd, home)
	// Caller's spare capacity must remain intact.
	for i := len(baseEnv); i < len(fullBacking); i++ {
		if fullBacking[i] != "SENTINEL" {
			t.Fatalf("CodexModelSource mutated caller env backing slot %d to %q", i, fullBacking[i])
		}
	}

	// Unset PERSONA_SOURCE_HEADER_0 referenced by X-Other must not be populated with another header's value.
	if got := modelhttp.CodexEnvValue(firstEnv, "PERSONA_SOURCE_HEADER_0"); got != "" {
		t.Fatalf("PERSONA_SOURCE_HEADER_0 collided with existing env_http_headers binding: got %q", got)
	}

	// Repeated invocations with case-colliding header keys must produce identical argv and env.
	for i := 0; i < 40; i++ {
		argv, env := CodexModelSource([]string{"codex", "exec", "-"}, slices.Clone(baseEnv), cwd, home)
		if !slices.Equal(argv, firstArgv) || !slices.Equal(env, firstEnv) {
			t.Fatalf("nondeterministic output on iteration %d:\nargv: %v vs %v\nenv:  %v vs %v", i, argv, firstArgv, env, firstEnv)
		}
	}
}

func TestReplyAfterBoundsShrinkageAndNilScanned(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")

	preReply := `{"type":"assistant","message":{"role":"assistant","model":"old-model","content":[{"type":"text","text":"before"}]}}` + "\n"
	nonReply := `{"type":"user","message":{"role":"user","content":"follow-up"}}` + "\n"
	postReply := `{"type":"assistant","message":{"role":"assistant","model":"new-model","content":[{"type":"text","text":"after"}]}}` + "\n"

	if err := os.WriteFile(path, []byte(preReply+nonReply), 0o600); err != nil {
		t.Fatal(err)
	}
	markSize := int64(len(preReply))

	// Nil scanned pointer must not panic and must start at markSize (ignoring pre-mark reply).
	if ReplyAfter(path, markSize, nil) {
		t.Fatal("nil scanned falsely treated pre-mark reply as post-mark reply")
	}

	// Scanned cursor behind markSize (including negative) must clamp to markSize, not scan pre-mark lines or fail ReadAt.
	for _, start := range []int64{-50, 0} {
		sc := start
		if ReplyAfter(path, markSize, &sc) {
			t.Fatalf("start=%d falsely detected pre-mark reply", start)
		}
		if sc != int64(len(preReply+nonReply)) {
			t.Fatalf("start=%d did not advance scanned to EOF: got %d want %d", start, sc, len(preReply+nonReply))
		}
	}

	// Negative markSize is invalid and must fail safe (end the mark).
	negScanned := int64(0)
	if !ReplyAfter(path, -1, &negScanned) {
		t.Fatal("negative markSize did not end restore mark")
	}

	// File rewritten smaller than *scanned while still >= markSize must end the mark rather than blinding scans.
	bigNonReply := strings.Repeat(nonReply, 6)
	if err := os.WriteFile(path, []byte(preReply+bigNonReply), 0o600); err != nil {
		t.Fatal(err)
	}
	scanned := markSize
	if ReplyAfter(path, markSize, &scanned) {
		t.Fatal("non-reply lines should not end mark")
	}
	if scanned <= int64(len(preReply+postReply)) {
		t.Fatalf("expected scanned (%d) > rewritten file size (%d)", scanned, len(preReply+postReply))
	}
	if err := os.WriteFile(path, []byte(preReply+postReply), 0o600); err != nil {
		t.Fatal(err)
	}
	if !ReplyAfter(path, markSize, &scanned) {
		t.Fatal("file shrunk below scanned offset blinded ReplyAfter")
	}
}

func TestModelCommandPrefixBoundaryAndBlankRecord(t *testing.T) {
	t.Parallel()

	// Scrollback containing "/model opus[1m]" and its confirmation must not confirm a queued "/model opus".
	scrollback := "❯ /model opus[1m]\n  ⎿  Set model to Opus 4.6 (1M)\n"
	q := &recordwire.QueuedModel{Pane: "p1"}
	p := &fakeModelCommandPort{
		before:  "idle\n",
		screens: []string{scrollback},
	}
	err := RunModelCommand(context.Background(), p, "s1", "p1", "opus", "/model opus", "", "opus[1m]", 0, q)
	if !errors.As(err, &ModelUnconfirmed{}) {
		t.Fatalf("queued /model opus falsely confirmed by /model opus[1m] scrollback: err=%v noted=%v", err, p.noted)
	}
	if len(p.noted) != 0 {
		t.Fatalf("expected no noted model, got %v", p.noted)
	}

	// ModelOutcome must not confuse "/model opus[1m]" with "/model opus" when finding the latest matching command.
	screen := "❯ /model opus\n  ⎿  Model 'opus' not found\n❯ /model opus[1m]\n"
	if got := ModelOutcome(screen, "opus"); got == nil || errors.As(got, &ModelUnconfirmed{}) {
		t.Fatalf("ModelOutcome sliced at /model opus[1m] instead of /model opus: got %v", got)
	}

	// Blank model must never match empty <command-args></command-args>.
	emptyCmd := []byte(`<command-args></command-args><local-command-stdout>Set model to Opus</local-command-stdout>`)
	if ModelRecordIn(emptyCmd, "") || ModelRecordIn(emptyCmd, "   ") {
		t.Fatal("ModelRecordIn matched blank model ID")
	}

}

func TestModeStateBoundsAndShrinkage(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	if d, checked, pick := AdvanceAwaitedDecision(nil, now, 100, true, true); d != AwaitedDrop || checked != 0 || pick != nil {
		t.Fatalf("nil awaited switch: (%d, %d, %+v)", d, checked, pick)
	}

	// Zero At must not stay alive even when now is zero.
	zeroAt := &AwaitedSwitch{Model: "opus", From: "sonnet", Offset: 10, Checked: 10}
	if d, _, _ := AdvanceAwaitedDecision(zeroAt, time.Time{}, 20, true, false); d != AwaitedDrop {
		t.Fatalf("zero At with zero now: got %d, want AwaitedDrop", d)
	}
	if got := ShownModelDecision(&ModePick{Model: "opus", From: "sonnet"}, "sonnet", time.Time{}, time.Time{}); got != "sonnet" {
		t.Fatalf("zero-At ModePick stood active with zero now: got %q", got)
	}

	// Transcript truncation below Offset or Checked (and negative offset/size) must drop rather than moving Checked backwards or stalling.
	base := &AwaitedSwitch{Model: "opus", From: "sonnet", Offset: 100, Checked: 200, At: now.Add(-time.Minute)}
	for _, tc := range []struct {
		name   string
		sw     *AwaitedSwitch
		size   int64
		read   bool
		record bool
	}{
		{"shrunk below offset unread", base, 50, false, false},
		{"shrunk below offset read", base, 50, true, false},
		{"shrunk below checked", base, 150, true, false},
		{"negative size", base, -1, false, false},
		{"negative offset", &AwaitedSwitch{Model: "opus", From: "sonnet", Offset: -5, Checked: 0, At: now.Add(-time.Minute)}, 50, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if d, _, pick := AdvanceAwaitedDecision(tc.sw, now, tc.size, tc.read, tc.record); d != AwaitedDrop || pick != nil {
				t.Fatalf("got (%d, %+v), want AwaitedDrop", d, pick)
			}
		})
	}
}

func TestProviderEnvAliasChainsNegativeBoundsAndExactModel(t *testing.T) {
	t.Parallel()
	const gw = "https://gw.example.com"

	// 1. opusplan / opusplan[1m] resolve in withoutTierAliases, sessionModelFor, outputTokens, and launchEffort.
	lOpusPlan := proto.ManagedLauncher{
		Name: "gw", Kind: "api", BaseURL: gw, Model: "vendor/default",
		Env: "ANTHROPIC_DEFAULT_OPUS_MODEL=vendor/opus\nANTHROPIC_MODEL=opusplan[1m]",
	}
	envOpusPlan := providerEnv(lOpusPlan, "", "", false)
	if got := envOpusPlan["ANTHROPIC_MODEL"]; got != "vendor/opus[1m]" {
		t.Fatalf("opusplan[1m] in l.Env: ANTHROPIC_MODEL=%q, want vendor/opus[1m]", got)
	}
	envSlice := []string{"ANTHROPIC_MODEL=vendor/default", "ANTHROPIC_DEFAULT_OPUS_MODEL=vendor/opus"}
	if got := sessionModel([]string{"--model", "opusplan"}, nil, envSlice); got != "vendor/opus" {
		t.Fatalf("sessionModel(--model opusplan) = %q, want vendor/opus", got)
	}
	if got := launchEffort("high", nil, []string{"vendor/opus"}, sessionModel([]string{"--model", "opusplan[1m]"}, nil, envSlice)); got != "" {
		t.Fatalf("launchEffort(opusplan[1m]) = %q, want empty for no-effort opus model", got)
	}
	limits := map[string]int{"vendor/opus": 64000, "vendor/default": 64000}
	outEnv, _ := sessionOutput(envSlice, nil, limits, sessionModel([]string{"--model", "opusplan"}, nil, envSlice))
	if got := envValue(outEnv, maxOutputEnv); got != "64000" {
		t.Fatalf("sessionOutput(opusplan) max output = %q, want 64000", got)
	}

	// 2. Uppercase [1M] suffix on tier aliases and model IDs must not leak raw alias or double-mark.
	lUpper := proto.ManagedLauncher{
		Name: "gw", Kind: "api", BaseURL: gw, Model: "vendor/default", OpusModel: "vendor/opus",
		Models: []proto.ProviderModel{{ID: "vendor/opus", ContextWindow: 1000000}},
	}
	if !isTierAlias("opus[1M]") || !isTierAlias("OPUSPLAN[1M]") {
		t.Fatal("uppercase [1M] tier alias not recognized")
	}
	if got := providerEnv(lUpper, "opus[1M]", "", false)["ANTHROPIC_MODEL"]; got != "vendor/opus[1m]" {
		t.Fatalf("providerEnv(opus[1M]) = %q, want vendor/opus[1m]", got)
	}
	if got := sdkModel(lUpper, "vendor/opus[1M]", lUpper.Models[0]); got != "vendor/opus[1M]" {
		t.Fatalf("sdkModel double-marked [1M]: %q", got)
	}

	// 3. Acyclic chained tier aliases in l.Env must resolve regardless of tierModelVars order.
	lChain := proto.ManagedLauncher{
		Name: "gw", Kind: "api", BaseURL: gw, Model: "vendor/default",
		Env: "ANTHROPIC_DEFAULT_OPUS_MODEL=sonnet\nANTHROPIC_DEFAULT_SONNET_MODEL=fable\nANTHROPIC_DEFAULT_FABLE_MODEL=vendor/fable-1",
	}
	chainEnv := providerEnv(lChain, "", "", false)
	for _, k := range []string{"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_FABLE_MODEL"} {
		if chainEnv[k] != "vendor/fable-1" {
			t.Fatalf("chained alias %s=%q, want vendor/fable-1", k, chainEnv[k])
		}
	}

	// 4. Negative TimeoutMS / CompactWindow must fall back to positive defaults rather than emitting negative/dropping window.
	lNeg := proto.ManagedLauncher{
		Name: "gw", Kind: "api", BaseURL: gw, Model: "big",
		TimeoutMS: -500, CompactWindow: -100,
		Models: []proto.ProviderModel{{ID: "big", ContextWindow: 300000}},
	}
	negEnv := providerEnv(lNeg, "", "", false)
	if negEnv["API_TIMEOUT_MS"] != "3000000" {
		t.Fatalf("negative TimeoutMS produced API_TIMEOUT_MS=%q, want 3000000", negEnv["API_TIMEOUT_MS"])
	}
	if negEnv["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] != "300000" {
		t.Fatalf("negative CompactWindow dropped model window: got %q, want 300000", negEnv["CLAUDE_CODE_AUTO_COMPACT_WINDOW"])
	}

	// 5. providerModel must reject empty model ID and prefer exact [1m] match over bare prefix.
	lModels := proto.ManagedLauncher{
		Models: []proto.ProviderModel{
			{ID: "", ContextWindow: 999999, DefaultEffort: "max"},
			{ID: "foo", ContextWindow: 200000},
			{ID: "foo[1m]", ContextWindow: 1000000},
		},
	}
	if pm, ok := providerModel(lModels, ""); ok || pm.ContextWindow != 0 {
		t.Fatalf("providerModel matched blank model ID: %+v %v", pm, ok)
	}
	if pm, ok := providerModel(lModels, "foo[1m]"); !ok || pm.ContextWindow != 1000000 {
		t.Fatalf("providerModel(foo[1m]) returned bare model %+v (ok=%v), want 1000000", pm, ok)
	}

	// 6. providerCapacityLocal must honor the last CLAUDE_CODE_MAX_CONTEXT_TOKENS line in l.Env.
	lCap := proto.ManagedLauncher{
		Name: "gw", Kind: "api", BaseURL: gw, Model: "wide",
		Env:    "CLAUDE_CODE_MAX_CONTEXT_TOKENS=100000\nCLAUDE_CODE_MAX_CONTEXT_TOKENS=800000",
		Models: []proto.ProviderModel{{ID: "wide", ContextWindow: 1000000, MaxOutputTokens: 128000}},
	}
	if got := outputLimit(lCap, "wide"); got != 100000 {
		t.Fatalf("outputLimit with overridden CLAUDE_CODE_MAX_CONTEXT_TOKENS = %d, want 100000", got)
	}

	// 7. Nil lookup callbacks must not panic.
	if got := withInheritedNoProxy([]string{"NO_PROXY=a.example.com", "no_proxy=a.example.com"}, nil); !slices.Equal(got, []string{"NO_PROXY=a.example.com", "no_proxy=a.example.com"}) {
		t.Fatalf("withInheritedNoProxy(nil) = %v", got)
	}
	if got := inheritedOutputClear([]string{"PATH"}, nil, nil); !slices.Equal(got, []string{"PATH"}) {
		t.Fatalf("inheritedOutputClear(nil) = %v", got)
	}
}

func TestLegacyManagedConfigDiffersNoProxySpacingAndStrippedAlias(t *testing.T) {
	t.Parallel()
	const gw = "https://gw.example.com"

	// Merged NO_PROXY with spaces after commas must not trigger a false diff.
	lNoProxy := proto.ManagedLauncher{Name: "gw", Kind: "api", BaseURL: gw, NoProxy: "api.example.com"}
	runningEnv := providerEnv(lNoProxy, "", "", false)
	runningEnv["NO_PROXY"] = "localhost, api.example.com"
	runningEnv["no_proxy"] = "localhost, api.example.com"
	if LegacyManagedConfigDiffers(runningEnv, lNoProxy, nil) {
		t.Fatal("NO_PROXY with spaces after commas triggered false config diff")
	}

	// Gateway-stripped tier alias in l.Env (absent from want) must not false-diff when absent from running env,
	// and must report a diff if still present in running env.
	lStripped := proto.ManagedLauncher{Name: "gw", Kind: "api", BaseURL: gw, Env: "ANTHROPIC_MODEL=opus"}
	cleanEnv := providerEnv(lStripped, "", "", false)
	if LegacyManagedConfigDiffers(cleanEnv, lStripped, nil) {
		t.Fatal("clean process without stripped tier alias triggered false config diff")
	}
	staleEnv := providerEnv(lStripped, "", "", false)
	staleEnv["ANTHROPIC_MODEL"] = "opus"
	if !LegacyManagedConfigDiffers(staleEnv, lStripped, nil) {
		t.Fatal("stale process carrying stripped tier alias was not detected as differing")
	}
}

func TestFirstPartyHostAndAnthropicEndpointTrailingDot(t *testing.T) {
	t.Parallel()
	for _, base := range []string{
		"https://api.anthropic.com./v1",
		" https://api.anthropic.com ",
		"https://API.Anthropic.com./v1/messages",
	} {
		if !FirstPartyHost(base) {
			t.Errorf("FirstPartyHost(%q) = false, want true", base)
		}
		if !anthropicEndpoint(base) {
			t.Errorf("anthropicEndpoint(%q) = false, want true", base)
		}
	}
	if FirstPartyHost("https://api.anthropic.com../v1") {
		t.Error("double trailing dot should not match FirstPartyHost")
	}
	if anthropicEndpoint("https://api.anthropic.com../v1") {
		t.Error("double trailing dot should not match anthropicEndpoint")
	}

	// FetchGatewayModels must not make outbound calls for trailing-dot first-party host.
	var calls atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("unexpected network call")
	})}
	if got := FetchGatewayModels(context.Background(), client, "https://api.anthropic.com./v1", "", "sk-test", "", nil); got != nil {
		t.Fatalf("expected nil for trailing-dot first-party host, got %v", got)
	}
	if calls.Load() != 0 {
		t.Fatalf("FetchGatewayModels made %d outbound calls to trailing-dot first-party host", calls.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDefaultSettingsTrimmedOverrideDanglingFlagsAndEmptyHome(t *testing.T) {
	t.Parallel()
	catalog := []proto.AgentModel{
		{ID: "default", Default: true},
		{ID: "chosen", Efforts: []string{"low", "high", "max"}, DefaultEffort: "low"},
	}

	// Whitespace-padded settings.Env["ANTHROPIC_MODEL"] must agree with ClaudeSettingsModel instead of self-rejecting.
	got, selected := ConfiguredClaudeModelDefault(
		ClaudeDefaultSettings{Env: map[string]string{"ANTHROPIC_MODEL": " chosen "}}, nil,
		nil, nil, catalog,
	)
	if selected != 1 || !got[1].Default {
		t.Fatalf("padded settings env self-rejected: selected=%d got=%+v", selected, got)
	}

	// Whitespace-only env value must not act as a competing override.
	got, selected = ConfiguredClaudeModelDefault(
		ClaudeDefaultSettings{Model: "chosen", Env: map[string]string{"ANTHROPIC_MODEL": "   "}}, nil,
		nil, nil, catalog,
	)
	if selected != 1 || !got[1].Default {
		t.Fatalf("whitespace-only env rejected model: selected=%d got=%+v", selected, got)
	}

	// Dangling --effort before "--" must not consume "--" or read prompt flags after "--".
	if effort := claudeCatalogEffortArg([]string{"--effort", "--", "--effort", "max"}); effort != "" {
		t.Fatalf("claudeCatalogEffortArg consumed -- separator: got %q", effort)
	}
	if effort := claudeCatalogEffortArg([]string{"--effort=low", "--effort", "--", "--effort", "max"}); effort != "low" {
		t.Fatalf("claudeCatalogEffortArg lost earlier effort on dangling --effort: got %q, want low", effort)
	}

	// Dangling --settings before "--" must not consume "--" or prompt flags, and value must not be re-parsed as a flag.
	if picked := PickOwnSettings([]string{"--settings", "--", "--settings", "/prompt.json"}, "/fallback.json"); picked != "/fallback.json" {
		t.Fatalf("PickOwnSettings consumed -- separator: got %q, want /fallback.json", picked)
	}
	if picked := PickOwnSettings([]string{"--settings", "--settings=/bad.json"}, "/fallback.json"); picked != "--settings=/bad.json" {
		t.Fatalf("PickOwnSettings re-parsed flag value: got %q", picked)
	}

	// ResolveDiscoveredClaudeEnv must not panic on nil callbacks and must fail closed on empty home.
	if _, known := ResolveDiscoveredClaudeEnv(map[string]string{"CLAUDE_CONFIG_DIR": "/tmp/x"}, nil, nil, "/tmp", "", nil, func(string) (map[string]string, error) { return nil, os.ErrNotExist }); known {
		t.Fatal("nil absDir returned known=true")
	}
	if _, known := ResolveDiscoveredClaudeEnv(map[string]string{}, nil, nil, "/tmp", "", AbsConfigDir, nil); known {
		t.Fatal("nil readEnv returned known=true")
	}
	if _, known := ResolveDiscoveredClaudeEnv(map[string]string{}, nil, nil, "", "", AbsConfigDir, func(string) (map[string]string, error) { return nil, os.ErrNotExist }); known {
		t.Fatal("empty home returned known=true with relative .claude")
	}

	// ResolveClaudeConfigDir must return unknown instead of relative ".claude" when Home is empty or relative.
	for _, home := range []string{"", "relative-home"} {
		if dir, known := ResolveClaudeConfigDir(ClaudeDirInput{
			Home:       home,
			Managed:    true,
			LoginShell: func() (string, bool) { return "", true },
		}); known || dir != "" {
			t.Fatalf("ResolveClaudeConfigDir(home=%q) = (%q, %v), want unknown", home, dir, known)
		}
		if dir, known := ResolveClaudeConfigDir(ClaudeDirInput{
			Home:  home,
			Probe: func() (ProbeView, bool) { return ProbeView{Unset: []string{"CLAUDE_CONFIG_DIR"}}, true },
		}); known || dir != "" {
			t.Fatalf("ResolveClaudeConfigDir probe unset(home=%q) = (%q, %v), want unknown", home, dir, known)
		}
	}
}

func TestPlanBoundsPrefixValidationRuntimeStaleAndHistoryIsolation(t *testing.T) {
	t.Parallel()
	const conv = "11111111-2222-4333-8444-555555555555"

	// 1. PickHandoffItems with limit <= 0 must return 0 items.
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	items := []proto.Item{{ID: "1", TS: base}, {ID: "2", TS: base.Add(time.Second)}}
	for _, lim := range []int{0, -1, -10} {
		if got := PickHandoffItems(items, time.Time{}, time.Time{}, lim); len(got) != 0 {
			t.Fatalf("PickHandoffItems(limit=%d) returned %d items, want 0", lim, len(got))
		}
	}

	// 2. AgyManagedConversation must reject path-traversal/hostile prefixes even with stateLauncher="agy" or matching ownerRuntime,
	//    and accept "_" separator for valid ownerRuntime.
	isManaged := func(name string) bool { return name == "agy-work" }
	for _, bad := range []string{
		"../agy-" + conv,
		"foo/bar-" + conv,
		"user@host-" + conv,
		"bad prefix-" + conv,
	} {
		if got, ok := AgyManagedConversation(bad, "", "agy", isManaged); ok {
			t.Fatalf("AgyManagedConversation(%q, state=agy) unexpectedly matched %q", bad, got)
		}
	}
	if got, ok := AgyManagedConversation("../evil-"+conv, "../evil", "", nil); ok {
		t.Fatalf("AgyManagedConversation hostile ownerRuntime unexpectedly matched %q", got)
	}
	if got, ok := AgyManagedConversation("agy-work_"+conv, "agy-work", "", nil); !ok || got != conv {
		t.Fatalf("AgyManagedConversation underscore ownerRuntime = (%q, %v), want (%q, true)", got, ok, conv)
	}

	// 3. RuntimeModeDecision must report CodeSwitchStale when from != own even if launcher == from,
	//    trim own launcher, and allow empty launcher when own is known.
	in := RuntimeModeInput{RuntimeAssistant: true, RecordLauncher: " runtime-new "}
	handled, code, _ := RuntimeModeDecision(in, "runtime-old", "runtime-old")
	if !handled || code != proto.CodeSwitchStale {
		t.Fatalf("stale client echoing old launcher got (handled=%v, code=%q), want CodeSwitchStale", handled, code)
	}
	handled, code, _ = RuntimeModeDecision(in, "runtime-new", "")
	if !handled || code != "" {
		t.Fatalf("trimmed own launcher rejected: handled=%v code=%q", handled, code)
	}
	handled, code, _ = RuntimeModeDecision(in, "", "")
	if !handled || code != "" {
		t.Fatalf("empty launcher rejected: handled=%v code=%q", handled, code)
	}

	// 4. ParkedRow(nil) must not panic.
	if ParkedRow(nil) {
		t.Fatal("ParkedRow(nil) = true")
	}

	// 5. JoinStretches must use the latest Until for repeated legs of the same session.
	t1 := base
	t2 := base.Add(10 * time.Minute)
	list := []proto.Session{
		{SessionID: "a", Status: proto.StatusOffline, UpdatedAt: t2.Add(time.Minute)},
		{SessionID: "b", Status: proto.StatusIdle},
	}
	chains := map[string][]proto.EngineLeg{
		"b": {
			{SessionID: "a", Agent: "claude", Until: t2},
			{SessionID: "a", Agent: "claude", Until: t1}, // earlier timestamp later in list
		},
	}
	hidden := JoinStretches(list, chains)
	if !hidden["a"] {
		t.Fatalf("JoinStretches ignored latest Until for repeated session leg: hidden=%v", hidden)
	}
}
