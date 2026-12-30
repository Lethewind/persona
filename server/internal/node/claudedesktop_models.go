package node

import (
	"context"
	"io"
	"net/http"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/claudemodels"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretref"
)

// Claude Desktop model-list engines (gateway profile query, static fallback,
// headless CLI probe) are sunk behind desktop.DesktopModelsPort in
// node/agentexec/claude/desktop/modelsflow.go. The shared launcherModelsCache stays
// here in the node kernel because agy/workagent/recovery use it too; its fetch
// closure calls the sunk engines through these thin wrappers.

func (n *Node) claudeDesktopLauncherModels(ctx context.Context, refresh bool) (proto.LauncherModels, error) {
	cfg, fp, hasProfile := desktop.ActiveAppConfig(desktop.DefaultDirs(n.home))
	key := n.home + "\x00" + claudeDesktopLauncher + "\x00" + fp
	launcherModelsCache.Lock()
	at, ok := launcherModelsCache.at[key]
	cached := launcherModelsCache.got[key]
	launcherModelsCache.Unlock()
	ask := func() (any, error) {
		res := proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{}}
		switch {
		case hasProfile:
			res.Models = n.fetchDesktopProfileModels(ctx, cfg)
		default:
			if models, err := n.listDesktopCLIModels(ctx); err == nil {
				res.Models = models
			}
		}
		launcherModelsCache.Lock()
		if len(launcherModelsCache.got) > 64 {
			launcherModelsCache.at, launcherModelsCache.got = map[string]time.Time{}, map[string]proto.LauncherModels{}
		}
		launcherModelsCache.at[key], launcherModelsCache.got[key] = time.Now(), res
		launcherModelsCache.Unlock()
		return res, nil
	}
	if ok && !refresh {
		switch age := time.Since(at); {
		case age < launcherModelsTTL:
			return cached, nil
		case age < launcherModelsStale:
			launcherModelsCache.flight.DoChan(key, ask)
			return cached, nil
		}
	}
	v, err, _ := launcherModelsCache.flight.Do(key, ask)
	if err != nil {
		return proto.LauncherModels{}, err
	}
	return v.(proto.LauncherModels), nil
}

func (n *Node) fetchDesktopProfileModels(ctx context.Context, cfg desktop.AppConfig) []proto.AgentModel {
	return desktop.NewDesktopModelsFlow(desktopModelsDeps{n: n}).ProfileModels(ctx, cfg)
}

func (n *Node) listDesktopCLIModels(ctx context.Context) ([]proto.AgentModel, error) {
	return desktop.NewDesktopModelsFlow(desktopModelsDeps{n: n}).ListCLIModels(ctx)
}

// --- DesktopModelsPort adapter ---------------------------------------------

type desktopModelsDeps struct {
	desktopExecPort
	n *Node
}

func (d desktopModelsDeps) Home() string { return d.n.home }

func (d desktopModelsDeps) Logf(format string, args ...any) { d.n.logf(format, args...) }

func (d desktopModelsDeps) Redact(s string) string { return secretref.MaskFreeText(s) }

func (d desktopModelsDeps) GatewayClient(env map[string]string) *http.Client {
	return gatewayClient(env)
}

func (d desktopModelsDeps) GatewayTimeout() time.Duration { return desktop.GatewayModelsTimeout }

func (d desktopModelsDeps) CLITimeout() time.Duration { return launcherModelsTimeout }

func (d desktopModelsDeps) SeedEnv(env []string) []string { return desktopSeedEnv(env) }

func (d desktopModelsDeps) PrepareChild(cmd *exec.Cmd) { prepareDesktopChild(cmd) }

func (d desktopModelsDeps) KillGroup(cmd *exec.Cmd) { killGroupOnCancel(cmd) }

func (d desktopModelsDeps) ModelList(stdin io.Writer, stdout io.Reader) ([]proto.AgentModel, error) {
	return claudemodels.List(stdin, stdout)
}
