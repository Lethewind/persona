package node

import (
	"github.com/nwverse/persona/server/internal/node/launchhook"
)

// Node.js interpreter discovery moved to node/launchhook (which owns agent
// executable discovery); these root wrappers preserve the Node call sites.

func nvmVersionsDirs(home string) []string { return launchhook.NvmVersionsDirs(home) }

func fnmVersionsDirs(home string) []string { return launchhook.FnmVersionsDirs(home) }

func fnmNodePaths(home string) []string { return launchhook.FnmNodePaths(home) }

func launcherNodeDir(exe string) (dir string, needsNode bool) {
	return launchhook.LauncherNodeDir(exe)
}

func hasLauncherNode(dir string) bool { return launchhook.HasLauncherNode(dir) }

func envNodeScript(path string) bool { return launchhook.EnvNodeScript(path) }
