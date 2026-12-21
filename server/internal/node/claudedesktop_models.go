package node

import (
	"context"
	"io"
	"net/http"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude Desktop model-list engines (gateway profile query, static fallback,
// headless CLI probe) are sunk behind desktop.DesktopModelsPort in
// agentexec/claude/desktop/modelsflow.go. The shared launcherModelsCache stays
// here in the node kernel because agy/workagent/recovery use it too; its fetch
// closure calls the sunk engines through these thin wrappers.

var desktopGatewayModelsTimeout = desktop.GatewayModelsTimeout

// desktopAppConfig is the active gateway profile; the core owns its fields.
type desktopAppConfig = desktop.AppConfig

// activeDesktopAppConfig returns the active configLibrary gateway profile.
func activeDesktopAppConfig(dirs []string) (desktopAppConfig, string, bool) {
	return desktop.ActiveAppConfig(dirs)
}

// staticDesktopProfileModels maps a profile's configured models for the
// gateway-unreachable fallback.
func staticDesktopProfileModels(cfg desktopAppConfig) []proto.AgentModel {
	return desktop.StaticProfileModels(cfg)
}

func desktopClaudeExecutable(home string) (string, error) {
	return desktop.DesktopModelsExecutable(home, desktopExecPort{})
}

func (n *Node) claudeDesktopLauncherModels(ctx context.Context, refresh bool) (proto.LauncherModels, error) {
	cfg, fp, hasProfile := activeDesktopAppConfig(claudeDesktopDirs(n.home))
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

func (n *Node) fetchDesktopProfileModels(ctx context.Context, cfg desktopAppConfig) []proto.AgentModel {
	return n.desktopModelsFlow().ProfileModels(ctx, cfg)
}

func (n *Node) listDesktopCLIModels(ctx context.Context) ([]proto.AgentModel, error) {
	return n.desktopModelsFlow().ListCLIModels(ctx)
}

// --- DesktopModelsPort adapter ---------------------------------------------

type desktopModelsDeps struct {
	desktopBaseDeps
}

func (d *desktopModelsDeps) Logf(format string, args ...any) { d.n.logf(format, args...) }

func (d *desktopModelsDeps) Redact(s string) string { return redactSecrets(s) }

func (d *desktopModelsDeps) GatewayClient(env map[string]string) *http.Client {
	return gatewayClient(env)
}

func (d *desktopModelsDeps) GatewayTimeout() time.Duration { return desktopGatewayModelsTimeout }

func (d *desktopModelsDeps) CLITimeout() time.Duration { return launcherModelsTimeout }

func (d *desktopModelsDeps) SeedEnv(env []string) []string { return desktopSeedEnv(env) }

func (d *desktopModelsDeps) PrepareChild(cmd *exec.Cmd) { prepareDesktopChild(cmd) }

func (d *desktopModelsDeps) KillGroup(cmd *exec.Cmd) { killGroupOnCancel(cmd) }

func (d *desktopModelsDeps) ModelList(stdin io.Writer, stdout io.Reader) ([]proto.AgentModel, error) {
	return claudeModelList(stdin, stdout)
}
