package hub

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// Status projection rules moved to hub/updateprogram/status.go. The root's updateView/imageView/latestView/
// developmentView/busyItem/processView are aliases of the package's wire-identical shapes (declared next to the
// rest of the updater state), so no conversion or duplicate JSON tag is needed.

// setUpgradeStatusLocked publishes a snapshot from the installer for the current candidate or recovery. The caller
// holds u.mu and has checked that its source and operation are current. An empty snapshot clears the candidate
// while retaining the ordering cursor. It has no effect before the first report.
func (u *updater) setUpgradeStatusLocked(candidate proto.HubUpgradeCandidateID, checks []proto.HubUpgradeCheck, attempt *proto.HubUpgradeAttempt) {
	if u.upgradeStatus == nil && candidate == "" && attempt == nil {
		return
	}
	var epoch proto.HubUpgradeEpoch
	revision := 1
	if previous := u.upgradeStatus; previous != nil {
		epoch, revision = previous.Epoch, previous.Revision+1
	} else {
		epoch = proto.HubUpgradeEpoch(randomHex(16))
	}
	u.upgradeStatus = publicUpgradeStatus(&proto.HubUpgradeStatus{
		Epoch: epoch, Revision: revision, CandidateID: candidate, Checks: checks, Attempt: attempt,
		Risk: installupgrade.DecideHubUpgrade(checks, attempt),
	})
	if u.upgradeStatus.Risk != proto.HubUpgradeRiskClientCompatWarning {
		u.clientConfirmation = nil
	}
}

func publicUpgradeStatus(s *proto.HubUpgradeStatus) *proto.HubUpgradeStatus {
	return updateprogram.PublicUpgradeStatus(s)
}

func controlledUpdateState(state string, status *proto.HubUpgradeStatus) string {
	return updateprogram.ControlledUpdateState(state, status)
}

func publicUpdateImage(view *imageView) *imageView {
	return (*imageView)(updateprogram.PublicUpdateImage((*updateprogram.ImageView)(view)))
}

// publicUpdateView is the broadcast allowlist projection. The root DTO is an alias of the package shape.
func publicUpdateView(v updateView, lang i18n.Lang) updateView {
	return updateprogram.PublicUpdateView(v, lang)
}

type updateBroadcastEnvelope = updateprogram.BroadcastEnvelope

// redactUpdateEnvelope projects a raw hub_update envelope for broadcast/replay. An envelope without an update fails,
// so the caller drops it (or restarts the replay) instead of sending a made-up idle status.
func redactUpdateEnvelope(e updateBroadcastEnvelope, lang i18n.Lang) ([]byte, error) {
	var view updateView
	if err := json.Unmarshal(e.Update, &view); err != nil {
		return nil, err
	}
	projected := newHubUpdateEvent(publicUpdateView(view, lang))
	projected.Redacted = true
	return json.Marshal(projected)
}
