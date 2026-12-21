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
