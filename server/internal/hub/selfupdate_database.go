package hub

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// Database generation inspection moved to hub/updateprogram/database.go. The root keeps the Config projection and
// the lowercase name the upgrade-check/preflight call sites and white-box test use.

var errReadManagerDatabase = updateprogram.ErrReadManagerDatabase

type (
	hubUpgradeDatabases = updateprogram.HubUpgradeDatabases
	hubStartupTrack     = updateprogram.StartupTrack
)

func databaseConfig(cfg *Config) *updateprogram.DatabaseConfig {
	if cfg == nil {
		return nil
	}
	return &updateprogram.DatabaseConfig{
		Dir:                    cfg.dir,
		DatabaseURL:            cfg.DatabaseURL,
		AssistantExternal:      cfg.Assistant.External,
		AssistantStartsBuiltin: cfg.Assistant.StartsBuiltin(),
		AssistantServiceBound:  cfg.Assistant.ServiceBound(),
	}
}

func inspectHubDatabases(ctx context.Context, cfg *Config, hub *db.DB, policy installupgrade.HubPolicy) (hubUpgradeDatabases, error) {
	return updateprogram.InspectHubDatabases(ctx, databaseConfig(cfg), hub, policy)
}
