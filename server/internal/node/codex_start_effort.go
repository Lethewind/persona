package node

import (
	"context"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/host"
)

// codexProfileKey matches a line that selects a Codex profile (`profile = "…"`, quoted or not), in any table.
var codexProfileKey = codexdiscovery.ProfileKey

// codexOwnEffort is e without an effort the Codex that argv starts in cwd already runs (codexEffortInherited).
func (n *Node) codexOwnEffort(ctx context.Context, argv, pane []string, cwd string, e modelExecution) modelExecution {
	if e.Effort != "" && n.codexEffortInherited(ctx, argv, pane, cwd, e.Effort) {
		e.Effort = ""
	}
	return e
}

// codexEffortInherited delegates the config/shell inheritance decision to the
// codexstart core; the node supplies its config, project walk and CLI ports.
func (n *Node) codexEffortInherited(ctx context.Context, argv, pane []string, cwd, effort string) bool {
	return codexstart.EffortInherited(ctx, argv, pane, cwd, effort, codexstart.EffortPorts{
		ConfigPath: n.codexConfigPath,
		ConfigEffort: func(text string) (string, bool) {
			v, ok := tomlTopLevel(text)["model_reasoning_effort"].(string)
			return v, ok
		},
		NoProjectEffort: n.noProjectEffort,
		CodexHome:       n.codexHome,
		ResolveCLI:      n.resolveEffortCLI,
		SameDir:         sameDir,
	})
}

func (n *Node) resolveEffortCLI(ctx context.Context, words, pane, assignments []string, cwd string) (string, string) {
	exe, home, _ := n.codexStartCLI(ctx, words, pane, assignments, cwd)
	return exe, home
}

// codexStartCLI resolves the native executable, home and config override under the same rc files as codex-start.
// Opaque wrappers can change provider, home or permissions before invoking the CLI.
func (n *Node) codexStartCLI(ctx context.Context, words, pane, assignments []string, cwd string) (string, string, string) {
	return codexstart.ResolveCLI(ctx, words, pane, assignments, cwd, codexstart.CLIResolvePorts{
		LookPath:       exec.LookPath,
		StartProgram:   codexStartProgram,
		IsCLI:          codexCLIExecutable,
		ShellProgram:   codexStartShellProgram,
		ShellFlag:      shellFlag,
		Command:        exec.CommandContext,
		KillGroup:      killGroupOnCancel,
		CodexHome:      n.codexHome,
		Marker:         codexStartMarker,
		ResolveTimeout: 2 * time.Second,
	})
}

// codexPaneEnv is what a pane of launch's engine holds before its shell reads the rc files, which may choose another
// codex by it: herdr's pane variables and the HERDR_AGENT codex-start runs with.
func codexPaneEnv(launch host.Launcher) []string {
	if _, ok := launch.(*herdrHost); !ok {
		return nil
	}
	return []string{"HERDR_ENV=1", "TERM_PROGRAM=herdr", herdrAgentEnv + "=" + herdrAgentFor(launch, "codex")}
}

// codexCLIExecutable: path is the Codex CLI itself, a native executable, or one of the official launchers
// that only exec it. The pure identity check lives in codexdiscovery.
func codexCLIExecutable(path string) bool {
	return codexdiscovery.IsCLIExecutable(path)
}

// nativeExecutable: path is a regular file holding a Mach-O or ELF program.
func nativeExecutable(path string) bool {
	return codexdiscovery.IsNativeExecutable(path)
}

// noProjectEffort: none of the project configs Codex may read for dir names an effort or a profile. The pure
// directory walk lives in codexdiscovery; the node supplies this home so the Codex home folder is excluded.
func (n *Node) noProjectEffort(dir string) bool {
	return codexdiscovery.NoProjectEffort(dir, n.codexHome())
}

// codexRootMarker: dir has Codex's default project marker, a .git directory holding HEAD or a .git file.
func codexRootMarker(dir string) bool {
	return codexdiscovery.RootMarker(dir)
}
