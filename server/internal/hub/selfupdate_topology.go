package hub

import (
	"context"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// Process/node/backup topology discovery now lives in hub/updateprogram/topology.go. The root keeps the
// *updater-bound adapter and the lowercase names the end-to-end tests use.

func topologyFinding(reason string) proto.HubUpgradeCheck {
	return updateprogram.TopologyFinding(reason)
}

func (u *updater) breakingTopology(ctx context.Context, plan installupgrade.CutoverPlan, split bool) string {
	deps := updateprogram.TopologyDeps{
		Target:      u.target,
		Services:    u.services,
		InstallRoot: u.dir,
	}
	if u.h.slot != nil {
		deps.EdgeStatus = func() (hubedge.Msg, error) { return hubedge.Status(ControlPath()) }
	}
	if u.h.cfg != nil {
		deps.DatabaseURL = u.h.cfg.DatabaseURL
		deps.ConfigDir = u.h.cfg.dir
		deps.Assistant = updateprogram.AssistantTopologyConfig{
			External:      u.h.cfg.Assistant.External,
			StartsBuiltin: u.h.cfg.Assistant.StartsBuiltin(),
			ServiceBound:  u.h.cfg.Assistant.ServiceBound(),
		}
	}
	return updateprogram.BreakingTopology(ctx, plan, split, deps)
}

func controlledDatabaseTarget(cfg *Config, part string) (backup.Target, error) {
	return updateprogram.ControlledDatabaseTarget(cfg.DatabaseURL, cfg.dir, updateprogram.AssistantTopologyConfig{
		External:      cfg.Assistant.External,
		StartsBuiltin: cfg.Assistant.StartsBuiltin(),
		ServiceBound:  cfg.Assistant.ServiceBound(),
	}, part)
}

func exclusiveHubProgram(ctx context.Context, services serviceFinder, target string) bool {
	return updateprogram.ExclusiveHubProgram(ctx, services, target)
}

func noDarwinNodeShares(target, processes string) bool {
	return updateprogram.NoDarwinNodeShares(target, processes)
}
