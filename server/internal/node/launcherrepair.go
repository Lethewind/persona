package node

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/proto"
)

// launcherRepairUpgrade is the one repair a node does by itself for the hub's launcher health (docs/server/launcher-health.md):
// update the Claude Code CLI a launcher runs. Fixed commands only: the hub cannot have the node run anything else.
const launcherRepairUpgrade = "upgrade_cli"

// claudeUpdateScript updates Claude Code in the login shell (tests replace it).
var claudeUpdateScript = "claude update"

// launcherRepairTimeout bounds one repair: an update downloads the CLI.
var launcherRepairTimeout = 5 * time.Minute

// launcherRepair runs one of the fixed repairs for launcher name. A repair that does not apply to the launcher's agent
// (a Codex launcher, an unknown action) answers Unsupported, not an error.
func (n *Node) launcherRepair(ctx context.Context, name, action string) (proto.LauncherRepair, error) {
	if proto.IsExternalLauncher(name) {
		return proto.LauncherRepair{Unsupported: true}, nil
	}
	if action != launcherRepairUpgrade {
		return proto.LauncherRepair{Unsupported: true, Output: fmt.Sprintf("unknown repair %q", action)}, nil
	}
	agent := "claude"
	if _, managed := n.managedLauncher(name); !managed && name != "claude" {
		if d, _ := n.launcherProbeCached(ctx, name); d.Agent != "" {
			agent = d.Agent
		}
	}
	if agent != "claude" {
		return proto.LauncherRepair{Unsupported: true, Output: agent + " is not updated by the node"}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, launcherRepairTimeout)
	defer cancel()
	script := claudeUpdateScript
	if runtime.GOOS != "windows" {
		script += " </dev/null"
	}
	cmd := loginShell(ctx, script)
	killGroupOnCancel(cmd)
	out, err := cmd.CombinedOutput()
	res := proto.LauncherRepair{Output: clipText(redactSecrets(lastLines(strings.TrimSpace(dropShellStartupNoise(string(out))), 6)), 400)}
	switch {
	case ctx.Err() != nil:
		res.Output = strings.TrimSpace(res.Output + "\n" + fmt.Sprintf("timed out after %s", launcherRepairTimeout))
	case err != nil:
		if res.Output == "" {
			res.Output = err.Error()
		}
	default:
		res.OK = true
	}
	return res, nil
}

// dropShellStartupNoise is the root wrapper for the modelpool rule; the pure
// line filter lives with the other execution-domain shell classification.
func dropShellStartupNoise(out string) string { return modelpool.DropShellStartupNoise(out) }
