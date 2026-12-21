package hub

import (
	"context"
	"encoding/json"
	"io"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
)

// The standalone upgrade readiness inspection moved to hub/updateprogram/upgrade_check.go. The root keeps the
// exported hub.UpgradeCheck entry hubcli calls and the lowercase verdict/test seam.

const upgradeCheckLimit = updateprogram.UpgradeCheckLimit

type upgradeVerdict = updateprogram.Verdict

var (
	directStart       = updateprogram.DirectStart
	controlledUpdate  = updateprogram.ControlledUpdate
	incompatibleStart = updateprogram.IncompatibleStart
	blockedRecovery   = updateprogram.BlockedRecovery
	unknownStart      = updateprogram.UnknownStart
)

// UpgradeCheck reports whether this executable can start against the installation's current databases. It reads
// the journal, configuration and ledgers without using any startup or installer entry point.
func UpgradeCheck(ctx context.Context, out io.Writer, allowClientIncompat bool) (bool, error) {
	return updateprogram.CheckUpgrade(ctx, out, allowClientIncompat, decodeHubJSON)
}

// decodeHubJSON decodes hub.json into the whole Config, as the hub's start does: the upgrade check refuses what it would.
func decodeHubJSON(raw []byte) error {
	return json.Unmarshal(raw, new(Config))
}

func inspectUpgrade(ctx context.Context, home string, declaration func() (json.RawMessage, error),
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy) (upgradeVerdict, error) {
	return updateprogram.InspectUpgrade(ctx, home, declaration, compatibility, decodeHubJSON)
}

func inspectUpgradeWithContract(ctx context.Context, home string, declaration func() (json.RawMessage, error),
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy,
	contractCheck func(db.Sets) ([]db.MigrationContractViolation, error)) (upgradeVerdict, error) {
	return updateprogram.InspectUpgradeWithContract(ctx, home, declaration, compatibility, contractCheck, decodeHubJSON)
}
