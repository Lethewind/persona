package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
)

// The Claude Desktop catalog parser, session folding/linking, platform link
// openers, attendance probe, project placement and the import and open waits
// live in node/agentexec/claude/desktop. This file keeps the physical-dir
// bridge and the platform open flag referenced by ccplugin.

// claudeDesktopOpens stays node-owned because ccplugin reads it directly and
// white-box tests toggle it to model platforms with or without background open.
var claudeDesktopOpens = desktop.OpensOnThisPlatform()

func readClaudeDesktopIndex(home string) desktop.ClaudeDesktopIndex {
	return desktop.ReadIndex(home)
}

// physicalRoot resolves a project folder through the node's guarded cache.
func physicalRoot(dir string) string { return gitops.PhysicalDirs.Lookup(dir).Root() }

// desktopExecPort finds the CLI that writes the app's sessions.
type desktopExecPort struct{}

func (desktopExecPort) DesktopCLI() (string, error) { return desktopClaudeCLI() }
func (desktopExecPort) CLIsIn(goos string, dirs []string) []string {
	return claudeDesktopCLIsIn(goos, dirs)
}
func (desktopExecPort) Program(path string) (string, []string, error) {
	return desktopClaudeProgram(path)
}
func (desktopExecPort) Dirs(home string) []string { return desktop.DefaultDirs(home) }
