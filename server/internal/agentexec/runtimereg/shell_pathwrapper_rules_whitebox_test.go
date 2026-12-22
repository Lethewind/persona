package runtimereg_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/proto"
)

const agyAgent = "agy"

// A companion started with --launcher agy-c keeps that name over a wrapper
// script of the same name on PATH, which the hub would not list until it is
// allowed (#25149). Moved verbatim from the node root registry test; the root
// withShell wrapper only adds warning/agy-assistant enrichment that does not
// fire for these fixtures.
func TestWithShellRuntimeLauncherWinsOverPathWrapper(t *testing.T) {
	shell := []proto.Launcher{
		{Name: "codex", Agent: "codex", Source: "zshrc"},
		{Name: "agy-c", Agent: agyAgent, Source: "path"},
	}
	runtime := []proto.Launcher{{Name: "agy-c", Agent: agyAgent, Source: "agy-c", Assistant: true}}
	out := runtimereg.MergeShellLaunchers(runtime, shell)
	if len(out) != 2 {
		t.Fatalf("launchers = %+v, want codex and the runtime's agy-c", out)
	}
	if got := out[1]; got.Name != "agy-c" || got.Source != "agy-c" || !got.Assistant {
		t.Fatalf("agy-c = %+v, want the runtime's launcher", got)
	}
}

// An explicit shell definition (a ~/.zshrc function or alias) still keeps its
// name, and so does a wrapper script for another agent.
func TestWithShellExplicitShellLauncherKeepsItsName(t *testing.T) {
	for _, shellOne := range []proto.Launcher{
		{Name: "agy-c", Agent: agyAgent, Source: "zshrc"},
		{Name: "agy-c", Agent: "claude", Source: "path"},
	} {
		out := runtimereg.MergeShellLaunchers([]proto.Launcher{{Name: "agy-c", Agent: agyAgent, Source: "agy-c"}}, []proto.Launcher{shellOne})
		if len(out) != 1 || out[0].Source != shellOne.Source {
			t.Fatalf("shell %+v: launchers = %+v, want the shell's kept", shellOne, out)
		}
	}
}

// Replacing a shell fallback or PATH wrapper of the same agent carries forward
// RunHere so terminal panes can run the local CLI, while runtime-only launchers
// and mismatched-agent replacements (including empty-agent Claude Code
// providers replacing an agy fallback) stay RunHere=false (#37993, #38500).
func TestMergeShellLaunchersPreservesRunHereForMatchingAgentOnly(t *testing.T) {
	shell := []proto.Launcher{
		{Name: agyAgent, Agent: agyAgent, Source: "zshrc", RuntimeFallback: true, RunHere: true},
		{Name: "agy-c", Agent: agyAgent, Source: "path", RunHere: true},
		{Name: "mismatch", Agent: agyAgent, Source: "zshrc", RuntimeFallback: true, RunHere: true},
		{Name: "claude-on-agy", Agent: agyAgent, Source: "zshrc", RuntimeFallback: true, RunHere: true},
		{Name: "claude-fb", Agent: "", Source: "zshrc", RuntimeFallback: true, RunHere: true},
	}
	runtime := []proto.Launcher{
		{Name: agyAgent, Agent: agyAgent, Source: agyAgent, Assistant: true},
		{Name: "agy-c", Agent: agyAgent, Source: "agy-c"},
		{Name: "mismatch", Agent: "codex", Source: "other"},
		{Name: "claude-on-agy", Agent: "", Source: "other"},
		{Name: "claude-fb", Agent: "", Source: "other"},
		{Name: "runtime-only", Agent: agyAgent, Source: "other"},
	}
	out := runtimereg.MergeShellLaunchers(runtime, shell)
	byName := map[string]proto.Launcher{}
	for _, l := range out {
		byName[l.Name] = l
	}
	if got := byName[agyAgent]; got.Source != agyAgent || !got.RunHere {
		t.Fatalf("fallback agy = %+v, want Source=%q and RunHere=true", got, agyAgent)
	}
	if got := byName["agy-c"]; got.Source != "agy-c" || !got.RunHere {
		t.Fatalf("path wrapper agy-c = %+v, want Source=agy-c and RunHere=true", got)
	}
	if got := byName["mismatch"]; got.RunHere {
		t.Fatalf("mismatched agent replacement = %+v, want RunHere=false", got)
	}
	if got := byName["claude-on-agy"]; got.Source != "other" || got.RunHere {
		t.Fatalf("empty-agent (Claude) replacement of agy fallback = %+v, want RunHere=false", got)
	}
	if got := byName["claude-fb"]; got.Source != "other" || !got.RunHere {
		t.Fatalf("empty-agent (Claude) replacement of Claude fallback = %+v, want RunHere=true", got)
	}
	if got := byName["runtime-only"]; got.RunHere {
		t.Fatalf("runtime-only launcher = %+v, want RunHere=false", got)
	}
}
