package modelswitch

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// `personad launch` drops the shell's CLAUDE_CODE_MAX_OUTPUT_TOKENS only when the provider sets one: a value exported
// for the computer's own gateway still reaches a provider that reports no limit, as before.
func TestEnvClearForMaxOutputTokens(t *testing.T) {
	t.Parallel()
	shell := []string{"CLAUDE_CODE_MAX_OUTPUT_TOKENS=64000", "PATH=/bin"}
	reported := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "r",
		Models: []proto.ProviderModel{{ID: "r", ContextWindow: 1000000, MaxOutputTokens: 100000}}}
	if got := withoutEnv(shell, envClearFor(reported)); !slices.Equal(got, []string{"PATH=/bin"}) {
		t.Errorf("reported: %q", got)
	}
	unreported := reported
	unreported.Models = []proto.ProviderModel{{ID: "r", ContextWindow: 1000000}}
	if got := withoutEnv(shell, envClearFor(unreported)); !slices.Equal(got, shell) {
		t.Errorf("not reported: %q", got)
	}
	if got := envClearFor(unreported); !slices.Equal(got, providerEnvClear) {
		t.Errorf("not reported clear: %q", got)
	}
}

// The provider's default level is not passed as --effort for a session model the gateway says takes none (#8798).
func TestLaunchEffortSkipsModelsWithoutLevels(t *testing.T) {
	t.Parallel()
	none := []string{"flat", "flat2"}
	env := []string{"ANTHROPIC_MODEL=deep", "ANTHROPIC_DEFAULT_OPUS_MODEL=flat2", "ANTHROPIC_DEFAULT_SONNET_MODEL=deep"}
	cases := []struct {
		name               string
		env                []string
		args, launcherArgs []string
		want               string
	}{
		{"default model takes some", env, nil, nil, "high"},
		{"default model takes none", []string{"ANTHROPIC_MODEL=flat"}, nil, nil, ""},
		{"the provider's env names the model", []string{"ANTHROPIC_MODEL=flat[1m]"}, nil, nil, ""},
		{"started on one that takes none", env, []string{"--session-id", "x", "--model", "flat"}, nil, ""},
		{"started on one that takes some", []string{"ANTHROPIC_MODEL=flat"}, []string{"--model", "deep"}, nil, "high"},
		{"marked [1m]", env, []string{"--model=flat[1m]"}, nil, ""},
		{"the last --model counts", env, []string{"--model", "deep", "--model", "flat"}, nil, ""},
		{"a tier alias is its tier's model", env, []string{"--model", "opus"}, nil, ""},
		{"another tier alias", []string{"ANTHROPIC_MODEL=flat", "ANTHROPIC_DEFAULT_SONNET_MODEL=deep"}, []string{"--model", "sonnet"}, nil, "high"},
		{"the launcher's own --model", env, nil, []string{"--model", "flat"}, ""},
		{"the caller's wins over the launcher's", env, []string{"--model", "deep"}, []string{"--model", "flat"}, "high"},
		{"a prompt after -- is no model", env, []string{"--", "--model", "flat"}, nil, "high"},
	}
	for _, c := range cases {
		if got := launchEffort("high", none, sessionModel(c.args, c.launcherArgs, c.env)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if launchEffort("high", nil, "flat") != "high" || launchEffort("", none, "flat") != "" {
		t.Error("an older node lists none / no default level")
	}
	// The launcher response names the same models and default level the effort rule consumes.
	l := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "flat", Effort: "high",
		Models: []proto.ProviderModel{{ID: "flat", NoEffort: true}, {ID: "deep", Efforts: []string{"low", "high"}}}}
	ids := noEffortModels(l)
	if effort := launcherDefaultEffort(l); effort != "high" || !slices.Equal(ids, []string{"flat"}) {
		t.Fatalf("default effort %q, no_effort %v", effort, ids)
	}
	// A provider with no such model sends no list, as before.
	l.Models[0].NoEffort = false
	if ids := noEffortModels(l); len(ids) != 0 {
		t.Error("no_effort computed for a provider without such models")
	}
}

// `personad launch` works the reply limit out again for the model the start names (#8798): launcher.env's value is the
// provider's model's, and a --model beside it runs with the provider's tiers.
func TestSessionOutputFollowsTheStartsModel(t *testing.T) {
	t.Parallel()
	l := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "wide",
		Models: []proto.ProviderModel{{ID: "wide", ContextWindow: 2000000, MaxOutputTokens: 128000},
			{ID: "mid", ContextWindow: 1000000, MaxOutputTokens: 40000}, {ID: "short", ContextWindow: 1000000, MaxOutputTokens: 16000},
			{ID: "plain", ContextWindow: 1000000}, {ID: "narrow", ContextWindow: 128000, MaxOutputTokens: 64000}}, OpusModel: "mid"}
	env := claudeEnvList(l)
	clear := envClearFor(l)
	limits := outputLimits(l)
	if envValue(env, maxOutputEnv) != "40000" || envValue(env, outputMarkEnv) != "40000" || !slices.Contains(clear, maxOutputEnv) ||
		!maps.Equal(limits, map[string]int{"wide": 128000, "mid": 40000, "short": 16000, "narrow": 16000}) {
		t.Fatalf("provider env: %q / %q / %v", env, clear, limits)
	}
	shell := []string{"CLAUDE_CODE_MAX_OUTPUT_TOKENS=64000", "PATH=/bin"}
	for _, c := range []struct {
		name string
		args []string
		want string // "" unset, the shell's then kept
	}{
		{"the provider's model", nil, "40000"},
		{"marked", []string{"--model", "wide[1m]"}, "40000"},
		{"a model with less", []string{"--model", "short"}, ""},
		{"a model reporting none", []string{"--model", "plain"}, ""},
		{"a model whose window allows less", []string{"--model", "narrow"}, ""},
		{"a model the provider does not list", []string{"--model", "other"}, ""},
		{"a Claude model", []string{"--model", "claude-opus-5-5"}, ""},
		{"the Opus tier", []string{"--model", "opus"}, "40000"},
	} {
		e, cl := sessionOutput(env, clear, limits, sessionModel(c.args, nil, env))
		got := envValue(e, maxOutputEnv)
		if got != c.want || envValue(e, outputMarkEnv) != c.want || slices.Contains(cl, maxOutputEnv) != (c.want != "") {
			t.Errorf("%s: %s=%q, clear %v", c.name, maxOutputEnv, got, slices.Contains(cl, maxOutputEnv))
		}
		if c.want == "" && !slices.Equal(withoutEnv(shell, cl), shell) {
			t.Errorf("%s: the shell's value dropped", c.name)
		}
		if n := strings.Count(strings.Join(e, "\n"), maxOutputEnv+"=") + strings.Count(strings.Join(e, "\n"), outputMarkEnv+"="); n > 2 {
			t.Errorf("%s: %d values", c.name, n)
		}
	}
	// An older node sends no limits, and a provider whose env sets the value sends none: the env stands.
	if e, cl := sessionOutput(env, clear, nil, "short"); !slices.Equal(e, env) || !slices.Equal(cl, clear) {
		t.Errorf("no limits: %q %q", e, cl)
	}
}

// A `personad launch` run from inside a session Persona launched with a reply limit (Claude Code passes its environment
// to the commands it runs) drops the inherited value when it sets none of its own, and only while the value is still
// the one Persona marked: one the user set stays (#8816).
func TestNestedLaunchDropsOnlyPersonasValue(t *testing.T) {
	t.Parallel()
	outer := map[string]string{maxOutputEnv: "128000", outputMarkEnv: "128000"}
	cases := []struct {
		name       string
		shell, env map[string]string
		clear      []string // what goes, of the two
	}{
		{"Persona's value, the launch sets none", outer, nil, []string{maxOutputEnv, outputMarkEnv}},
		{"the user changed it since", map[string]string{maxOutputEnv: "64000", outputMarkEnv: "128000"}, nil, []string{outputMarkEnv}},
		{"the user's own, no mark", map[string]string{maxOutputEnv: "64000"}, nil, nil},
		{"nothing inherited", nil, nil, nil},
		{"the launch sets its own", outer, map[string]string{maxOutputEnv: "40000"}, []string{outputMarkEnv}},
		{"the provider's env sets it empty", outer, map[string]string{maxOutputEnv: ""}, []string{outputMarkEnv}},
	}
	for _, c := range cases {
		var env []string
		for k, v := range c.env {
			env = append(env, k+"="+v)
		}
		got := inheritedOutputClear(slices.Clone(providerEnvClear), env, func(k string) string { return c.shell[k] })
		var gone []string
		for _, k := range []string{maxOutputEnv, outputMarkEnv} {
			if slices.Contains(got, k) {
				gone = append(gone, k)
			}
		}
		if !slices.Equal(gone, c.clear) {
			t.Errorf("%s: clears %q, want %q", c.name, gone, c.clear)
		}
	}
	// End to end, as `personad launch` puts it together: an outer session's 128000 inside a provider that reports no
	// limit, and inside one that reports less.
	shell := []string{maxOutputEnv + "=128000", outputMarkEnv + "=128000", "PATH=/bin"}
	lookup := func(k string) string { return envValue(shell, k) }
	none := proto.ManagedLauncher{Name: "b", Kind: "api", BaseURL: "https://gw.example.com", Model: "x",
		Models: []proto.ProviderModel{{ID: "x", ContextWindow: 1000000}}}
	less := none
	less.Models = []proto.ProviderModel{{ID: "x", ContextWindow: 1000000, MaxOutputTokens: 40000}}
	for _, c := range []struct {
		l    proto.ManagedLauncher
		want []string
	}{
		{none, []string{"PATH=/bin"}},
		{less, []string{"PATH=/bin", maxOutputEnv + "=40000", outputMarkEnv + "=40000"}},
	} {
		baseEnv := claudeEnvList(c.l)
		baseClear := envClearFor(c.l)
		env, clear := sessionOutput(baseEnv, baseClear, outputLimits(c.l), sessionModel(nil, nil, baseEnv))
		clear = inheritedOutputClear(clear, env, lookup)
		final := append(withoutEnv(shell, clear), env...)
		var kept []string
		for _, kv := range final {
			if k, _, _ := strings.Cut(kv, "="); k == "PATH" || k == maxOutputEnv || k == outputMarkEnv {
				kept = append(kept, kv)
			}
		}
		if !slices.Equal(kept, c.want) {
			t.Errorf("%v: %q, want %q", c.l.Models, kept, c.want)
		}
	}
}
