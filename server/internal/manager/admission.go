package manager

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func admitManagerChanges(dir string, lang i18n.Lang) error {
	return upgrade.InstallStateAt(dir).InLanguage(lang).AdmitManagerChanges()
}

// Tests whose fake installations have no PostgreSQL server replace the read-only probe.
var requireManagerDatabase = upgrade.InstallState.RequireManagerDatabase

func checkManagerDatabase(ctx context.Context, dir, url string, lang i18n.Lang) error {
	return requireManagerDatabase(upgrade.InstallStateAt(dir).InLanguage(lang), ctx, url, false)
}

func admitBuiltinBinding(ctx context.Context, home string, lang i18n.Lang) error {
	state := upgrade.InstallStateAt(home).InLanguage(lang)
	if err := state.AdmitManagerChanges(); err != nil {
		return err
	}
	own := managerconf.ReadOwnDatabase(home)
	shared, err := assistant.HubDatabaseURLAt(home)
	if err != nil {
		return err
	}
	database := own.URL
	if own.Name != "" && shared != "" {
		database, err = db.WithDatabase(shared, own.Name)
		if err != nil {
			return err
		}
	}
	if err := requireManagerDatabase(state, ctx, database, false); err != nil {
		return err
	}
	if own.Moved.IsZero() && shared != database {
		return requireManagerDatabase(state, ctx, shared, true)
	}
	return nil
}

// Check the stored database too, even when the join proposes a different address. A blocked installation's
// configuration is part of its recovery material.
func admitJoinDir(ctx context.Context, dir, database string, lang i18n.Lang) error {
	if dir != "" {
		if err := admitManagerChanges(dir, lang); err != nil {
			return err
		}
		if _, err := managerconf.ReadFile(filepath.Join(dir, managerconf.File)); err != nil {
			return ConfigError{err}
		}
		if old, err := managerconf.ReadManagerConfig(dir); err == nil && old.DatabaseURL != database {
			if err := checkManagerDatabase(ctx, dir, old.DatabaseURL, lang); err != nil {
				return err
			}
		}
	}
	return nil
}

func managerDatabaseStartError(err error) error {
	if errors.Is(err, db.ErrUnsupportedGeneration) || errors.Is(err, upgrade.ErrInstallState) {
		return ConfigError{err}
	}
	return err
}
