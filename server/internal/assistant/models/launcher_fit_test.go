package models

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLauncherInstead(t *testing.T) {
	runtime := proto.Launcher{Name: "dsh", Source: "dsh"}
	codex := proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"}
	codexApp := proto.Launcher{Name: "codex-app", Agent: "codex", Source: "codex_app"}
	for _, c := range []struct {
		m    assistantwire.Device
		list []proto.Launcher
		want string
	}{
		{assistantwire.Device{ClaudeVersion: "2.1.0"}, []proto.Launcher{codex}, "claude"},
		{assistantwire.Device{}, []proto.Launcher{{Name: "claude", Source: "zshrc"}, codex}, "claude"},
		{assistantwire.Device{}, []proto.Launcher{runtime, codex}, "codex"}, // no Claude Code there: the first that takes a prompt
		{assistantwire.Device{}, []proto.Launcher{runtime}, "claude"},
		{assistantwire.Device{}, nil, "claude"},
		// the Codex App's launcher is only ever an explicit pick: a default gives way to plain codex, never to it (#10437)
		{assistantwire.Device{}, []proto.Launcher{codexApp, codex}, "codex"},
		{assistantwire.Device{}, []proto.Launcher{codexApp}, "claude"},
	} {
		if got := LauncherInstead(c.m, c.list); got != c.want {
			t.Errorf("launcherInstead(%+v, %v) = %q, want %q", c.m, c.list, got, c.want)
		}
	}
	if got := strings.Join(LauncherNamesOn(assistantwire.Device{ClaudeVersion: "2.1.0"}, []proto.Launcher{codex, {Name: "claude"}}), ", "); got != "claude, codex" {
		t.Errorf("names: %s", got)
	}
}

func TestFitLauncherPrefersConfiguredDefaultFamily(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.sessions["mac"], f.sessions["linux"] = nil, nil
	f.devices = []assistantwire.Device{
		{ID: "mac", Name: "mac", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		{ID: "linux", Name: "linux", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	}
	f.zshrc = map[string][]proto.Launcher{
		"mac": {
			{Name: "agy", Agent: "agy", Source: "agy", Assistant: true},
			{Name: "claude", Agent: "claude", Source: "builtin"},
			{Name: ClaudeDesktopLauncher, Agent: "claude", Source: proto.SourceClaudeDesktop},
		},
		"linux": {
			{Name: "agy", Agent: "agy", Source: "agy", Assistant: true},
			{Name: "claude", Agent: "claude", Source: "builtin"},
			{Name: "custom-wrap", Source: "zshrc"},
		},
	}
	withRootHostL2(f) // a start waits for its machine's list as long as the root's does
	s := newServiceOn(t, f, &platformtest.MemStore{})
	putLaunchers(t, s, StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{Name: "cc-work", Agent: "claude", Model: "sonnet"},
		Share:           "selected",
		ScopeMachines:   []string{"linux"},
	})

	t.Run("managed Claude launcher out of scope falls back to plain claude before agy", func(t *testing.T) {
		params := map[string]any{"launcher": "cc-work", "model": "sonnet"}
		note, agent, err := s.FitLauncher(ctx, f.devices[0], StartPick{}, params)
		if err != nil {
			t.Fatalf("fitLauncher: %v", err)
		}
		if params["launcher"] != "claude" || agent.Agent != "claude" || note == "" {
			t.Fatalf("got launcher=%v agent=%+v note=%q, want claude", params["launcher"], agent, note)
		}
	})

	t.Run("claude-desktop fallback prefers plain claude before agy", func(t *testing.T) {
		params := map[string]any{"launcher": ClaudeDesktopLauncher}
		_, _, err := s.FitLauncher(ctx, f.devices[0], StartPick{}, params)
		if err != nil {
			t.Fatalf("fitLauncher claude-desktop: %v", err)
		}
		if params["launcher"] != "claude" {
			t.Fatalf("fitLauncher claude-desktop launcher=%v, want claude", params["launcher"])
		}
		got := s.DesktopDefaultHere(ctx, f.devices[0], map[string]any{"provider": ClaudeDesktopLauncher}, []assistantwire.ConfiguredLauncher{
			{Launcher: proto.Launcher{Name: "agy", Agent: "agy", Source: "agy"}},
			{Launcher: proto.Launcher{Name: "claude", Agent: "claude", Source: "builtin"}},
		})
		if got["provider"] != "claude" {
			t.Fatalf("desktopDefaultHere=%v, want claude", got["provider"])
		}
	})

	t.Run("unknown custom wrapper without agent metadata still falls back via launcherInstead", func(t *testing.T) {
		params := map[string]any{"launcher": "mystery-wrap"}
		_, _, err := s.FitLauncher(ctx, f.devices[1], StartPick{}, params)
		if err != nil {
			t.Fatalf("fitLauncher unknown wrapper: %v", err)
		}
		if params["launcher"] != "agy" {
			t.Fatalf("unknown wrapper fallback launcher=%v, want agy", params["launcher"])
		}
	})
}

func TestRetrySourceAgentWithoutInventory(t *testing.T) {
	ctx := t.Context()
	c, h := newRoleLaunchComponent(t)
	c.models.Zshrc = nil
	h.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) { return nil, assistantwire.ErrNoDevice })
	if list, known := c.LaunchersHere(ctx, "box"); known || len(list) > 0 {
		t.Fatalf("expected no inventory, got %v", list)
	}
	for _, tc := range []struct{ launcher, agent string }{
		{"codex", "codex"}, {"claude", "claude"}, {"agy", "agy"}, {"traex", "traex"},
		{"cursor", "cursor"}, {"omp", "omp"}, {"pi", "pi"}, {"custom-wrap", ""}, {"", ""},
	} {
		if a := c.RetrySourceAgent(ctx, "box", tc.launcher); a.Agent != tc.agent {
			t.Errorf("%q: runtime = %q, want %q", tc.launcher, a.Agent, tc.agent)
		}
	}
	hello := h.Hello(ctx)
	hello.Models.Launchers = map[string][]assistantwire.ConfiguredLauncher{"box": {{Launcher: proto.Launcher{Name: "codex", Source: "zshrc"}, AgentType: "claude"}}}
	h.SetHello(hello)
	if got := c.RetrySourceAgent(ctx, "box", "codex"); got.Agent != "claude" {
		t.Fatalf("configured source lost to the built-in fallback: %+v", got)
	}
}

// A Claude-type provider Persona manages is stored with no agent, and the live list then names it only by the Claude
// compatibility default. The kind it is stored with proves it, so a plan's launch-time permission check can confirm a
// mode for it; a shell wrapper the computer lists without a kind stays unproven.
func TestManagedClaudeProviderProvesItsKind(t *testing.T) {
	ctx := t.Context()
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "cc-wrap", Source: "zshrc"})
	if err := h.MemStore().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "relay"}}}); err != nil {
		t.Fatal(err)
	}
	if list, known := c.LaunchersHere(ctx, "box"); !known || !slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == "relay" && l.Source == "persona" }) {
		t.Fatalf("the managed provider is not in the live list: %v", list)
	}
	if got := c.RetrySourceAgent(ctx, "box", "relay"); got.Agent != "claude" || got.Snapshot != "claude" || got.Source != "persona" {
		t.Fatalf("managed Claude provider = %+v, want agent and snapshot claude from persona", got)
	}
	if got := c.RetrySourceAgent(ctx, "box", "cc-wrap"); got.Snapshot != "" {
		t.Fatalf("an unproven shell wrapper got snapshot %q", got.Snapshot)
	}
}
