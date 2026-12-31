package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only the connection can publish a changed model or read launcher settings.
func (n *Node) recoveryRecords() nodeassistant.ModelRecords {
	return nodeassistant.NewModelRecords(n.state, n.notifySessions)
}

// modelRecovery combines the persisted row with the current connection's live overrides.
func (n *Node) modelRecovery(id string) *proto.ModelRecovery {
	row, _ := n.state.Get(id)
	return n.processes.SessionMarker(id, row)
}

func (n *Node) releaseModelRecovery(id, configured string) {
	d := n.recoveryRecords()
	if n.processes.ReleaseMark(d, id, configured) {
		n.processes.RecordMark(d, id)
		n.notifySessions()
	}
}

// probeRecoveryModel resolves the launcher and asks its gateway about the concrete model.
func (n *Node) probeRecoveryModel(ctx context.Context, launcher, model string) bool {
	base, key, headers := n.launcherGateway(ctx, launcher)
	if base == "" || key == "" || model == "" {
		return false
	}
	if list, err := assistantRecoveryModels(ctx, n, launcher); err == nil {
		model = nodeassistant.W122ResolvedModel(list, model)
	}
	return nodeassistant.ProbeGateway(ctx, base, key, model, headers)
}

// launcherGateway resolves base/key/headers with --settings env, user settings then process env; the key is never logged.
func (n *Node) launcherGateway(ctx context.Context, launcher string) (base, key, headers string) {
	p, err := n.launcherProbe(ctx, launcher)
	if err != nil {
		return "", "", ""
	}
	flag := map[string]string{}
	if arg := settingsArg(p.Args); arg != "" {
		if s, err := readLauncherSettings(arg, n.home, n.home); err == nil {
			flag = assistantrecovery.SettingsEnv(s)
		}
	}
	dir := nodeassistant.LauncherGatewayConfigDir(p.Env, n.home)
	user := map[string]string{}
	if s, err := readLauncherSettings(filepath.Join(dir, "settings.json"), n.home, n.home); err == nil {
		user = assistantrecovery.SettingsEnv(s)
	}
	return nodeassistant.W122GatewayEnv(p.Env, flag, user)
}

// The transcript cache and launcher command both belong to the connection.
func (n *Node) assistantFallbackFit(ctx context.Context, id, launcher string, list proto.LauncherModels, attempt *nodeassistant.Attempt) assistantrecovery.Fit {
	m := n.metaOf(id)
	fit, err := attempt.FallbackFit(n.home, list, m.contextTokens, m.contextWindow, func() ([]byte, error) {
		return codexDebugModels(ctx, n, launcher)
	})
	if err != nil {
		n.logger.Printf("assistant recovery: %s's model windows: %v", launcher, err)
	}
	return fit
}

// codexDebugModels is the output of launcher's `codex debug models`, run in an empty directory; a variable for tests.
var codexDebugModels = func(ctx context.Context, n *Node, launcher string) ([]byte, error) {
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "persona-models-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, launcherModelsTimeout)
	defer cancel()
	script := n.launcherForScript(launcher)
	_, managed := n.managed.Launcher(launcher)
	cmd := exec.CommandContext(ctx, shell, shellFlag(shell), nodeassistant.CodexDebugModelsScript(script, managed), "persona")
	if runtime.GOOS == "windows" {
		cmd = shellCLICommand(ctx, shell, script+" debug models", nil)
	}
	cmd.Dir = dir
	killGroupOnCancel(cmd)
	return cmd.Output()
}
