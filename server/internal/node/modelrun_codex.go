package node

import (
	"context"
	"os"
	"os/exec"

	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/modelhttp"
)

// codexRunHome keeps the node method used by the codex home discovery tests;
// the resolution core lives in modelpool.
func (n *Node) codexRunHome(dir string) (string, error) { return modelpool.CodexRunHome(n.dir, dir) }

// codexExecDeps supplies the node-owned process and discovery operations the
// codex preparation cores need.
func (n *Node) codexExecDeps() modelpool.CodexExecDeps {
	return modelpool.NewCodexExecDeps(codexStartProgram, agentExecutableOnDisk, killGroupOnCancel)
}

// codexResolvePorts supplies the node-owned source attribution, shim rewrite
// and symlink guard operations the command-resolution core needs.
func (n *Node) codexResolvePorts() modelpool.CodexResolvePorts {
	return modelpool.NewCodexResolvePorts(
		func() []string { return modelSourceEnvironment(modelhttp.Source{Role: "background"}, n.bin) },
		codexStartProgram,
		guardCodexWritableSymlinks,
		codexModelSource,
	)
}

// codexRunDeps supplies the full codex run port set: command construction stays
// on the Node because it owns managed launchers, probes and shell fallback.
func (n *Node) codexRunDeps() modelpool.CodexRunDeps {
	return modelpool.NewCodexRunDeps(
		n.dir,
		n.codexExecDeps(),
		func(ctx context.Context, launcher string, args []string, dir string, input *os.File) (*exec.Cmd, error) {
			return n.modelRunCodexCommand(ctx, launcher, args, dir, input)
		},
		checkOutput,
		func(s string) string { return clipText(redactCheck(s), 400) },
	)
}
