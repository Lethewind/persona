package node

import (
	"context"
	"os"
	"os/exec"

	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
)

// nativeModelRunCodexCommand uses argv, a working directory and file stdin, with no PowerShell or Bash prerequisite.
// Parsed aliases can run natively too; functions and scripts retain their shell environment. The spec-building
// decision core lives in modelpool; this adapter resolves the command through the Node's source/symlink guards.
func (n *Node) nativeModelRunCodexCommand(ctx context.Context, launcher string, args []string, dir string, input *os.File) (*exec.Cmd, bool, error) {
	words, ok := n.codexArgv(launcher)
	if !ok {
		return nil, false, nil
	}
	spec, handled, err := modelpool.BuildNativeCodexSpec(words, args, os.Environ(), agentExecutableOnDisk)
	if err != nil || !handled {
		return nil, handled, err
	}
	cmd, err := n.resolvedCodexCommand(ctx, spec.Path(), spec.Argv(), spec.Env(), dir, input)
	return cmd, true, err
}
