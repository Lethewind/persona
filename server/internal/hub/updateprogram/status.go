package updateprogram

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// StatusView is the projected GET /api/v1/hub/update body. It is an alias to an unexported wire shape so the
// application package introduces no exported-field record while the root keeps the identical JSON contract.
type StatusView = statusView

type statusView struct {
	CanCancel        bool                      `json:"can_cancel"`
	Cancelling       bool                      `json:"cancelling"`
	SupportsPreview  bool                      `json:"supports_preview"`
	Source           string                    `json:"source"`
	Development      *DevelopmentView          `json:"development,omitempty"`
	Backup           *update.DevelopmentBackup `json:"backup,omitempty"`
	Version          string                    `json:"version"`
	Build            int64                     `json:"build"`
	Channel          string                    `json:"channel"`
	CanUpdate        bool                      `json:"can_update"`
	Why              string                    `json:"why_not,omitempty"`
	BridgeVersion    *string                   `json:"bridge_version,omitempty"`
	Latest           *LatestView               `json:"latest,omitempty"`
	State            string                    `json:"state"`
	Progress         string                    `json:"progress,omitempty"`
	Busy             []BusyItem                `json:"busy"`
	Error            string                    `json:"error,omitempty"`
	Auto             bool                      `json:"auto"`
	AutoUpdateNodes  bool                      `json:"auto_update_nodes"`
	AutoNotice       bool                      `json:"auto_notice"`
	HideUpdateNotice bool                      `json:"hide_update_notice"`
	LastCheck        *time.Time                `json:"last_check,omitempty"`
	Confirmed        bool                      `json:"confirmed"`
	Image            *ImageView                `json:"image,omitempty"`

	DevelopmentProgress *update.DevelopmentProgress         `json:"development_progress,omitempty"`
	Upgrade             *proto.HubUpgradeStatus             `json:"upgrade,omitempty"`
	ConfirmClientCompat string                              `json:"confirm_client_compat,omitempty"`
	Layers              *assistantwire.RedactedUpdateLayers `json:"layers,omitempty"`

	UpdateURL    string      `json:"update_url,omitempty"`
	UpdateFrom   string      `json:"update_url_from,omitempty"`
	UpdateProxy  string      `json:"update_proxy,omitempty"`
	SourceBehind bool        `json:"source_behind,omitempty"`
	Process      ProcessView `json:"process"`
}

// ImageView is the Docker image reference the app shows for a pinned tag.
type ImageView = imageView

type imageView struct {
	Name   string `json:"name"`
	Tag    string `json:"tag"`
	Pinned bool   `json:"pinned"`
}

// LatestView is one available release in the status view.
type LatestView = latestView

type latestView struct {
	Commit    string     `json:"commit,omitempty"`
	UpdatedAt string     `json:"updated_at,omitempty"`
	Branch    string     `json:"branch,omitempty"`
	BackupID  string     `json:"backup_id,omitempty"`
	Version   string     `json:"version"`
	Build     int64      `json:"build"`
	Released  *time.Time `json:"released,omitempty"`
	Notes     string     `json:"notes,omitempty"`
	Newer     bool       `json:"newer"`
	Bad       bool       `json:"bad"`
	Held      string     `json:"held,omitempty"`
}

// DevelopmentView is the web-development source section of the status view.
type DevelopmentView = developmentView

type developmentView struct {
	Configured               bool   `json:"configured"`
	Why                      string `json:"why,omitempty"`
	Branch                   string `json:"branch"`
	BackupDirectory          string `json:"backup_directory,omitempty"`
	BackupDefaultDirectory   string `json:"backup_default_directory,omitempty"`
	BackupDirectoryIsDefault bool   `json:"backup_directory_is_default"`
	BackupRetain             int    `json:"backup_retain,omitempty"`
	BuiltinQuiesce           bool   `json:"builtin_quiesce,omitempty"`
	CurrentCommit            string `json:"current_commit,omitempty"`
	CurrentUpdatedAt         string `json:"current_updated_at,omitempty"`
}

// BusyItem is one restart-blocking item in the shared status event.
type BusyItem = busyItem

type busyItem struct {
	MachineID string `json:"machine_id"`
	Machine   string `json:"machine"`
	SessionID string `json:"session_id,omitempty"`
	Title     string `json:"title"`
	Code      string `json:"code"`
}

// ProcessView is the process health section of the status view.
type ProcessView = processView

type processView struct {
	StartedAt   time.Time `json:"started_at"`
	Errors      int       `json:"errors"`
	ErrorsHours int       `json:"errors_hours"`
}

const (
	BusyConversationTurn     = "conversation_turn"
	BusyConversationNeedsYou = "conversation_needs_you"
	BusyMachineRedeploying   = "machine_redeploying"
)

var (
	upgradeOpaqueID     = lazyre.New(`^[a-f0-9]{32}$`)
	updatePublicVersion = lazyre.New(`^(v?[0-9]+(\.[0-9]+){0,2}([-+][0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?|web-dev-[a-f0-9]{12}-[0-9]{12}|(dev|[a-f0-9]{7,40})(-dirty)?(-[0-9]{12})?|latest)$`)
	updatePublicCommit  = lazyre.New(`^[a-f0-9]{40}(-dirty)?$`)
	updatePublicBackup  = lazyre.New(`^snapshot-[0-9]{20}-[a-f0-9]{12}$`)
	updateImageRegistry = lazyre.New(`^(?:[A-Za-z0-9][A-Za-z0-9.-]*|\[[a-fA-F0-9:]+\])(?::[0-9]+)?$`)
	updateImageRepo     = lazyre.New(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
	updateImageTag      = lazyre.New(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)
)

// PublicUpgradeStatus copies only declared wire vocabulary. A producer may report recovery even if corruption makes
// the candidate and attempt IDs unavailable.
func PublicUpgradeStatus(s *proto.HubUpgradeStatus) *proto.HubUpgradeStatus {
	if s == nil || s.Revision < 1 || int64(s.Revision) > 1<<53-1 || !upgradeOpaqueID.MatchString(s.Epoch.String()) {
		return nil
	}
	out := &proto.HubUpgradeStatus{Epoch: s.Epoch, Revision: s.Revision}
	if s.Risk.Valid() {
		out.Risk = s.Risk
	}
	if upgradeOpaqueID.MatchString(s.CandidateID.String()) {
		out.CandidateID = s.CandidateID
		out.NewlyIncompatibleCount = max(0, s.NewlyIncompatibleCount)
		out.PreviouslyIncompatibleCount = max(0, s.PreviouslyIncompatibleCount)
		for _, c := range s.Checks {
			if !c.Category.Valid() || !c.Severity.Valid() {
				continue
			}
			code, next := c.Code, c.NextStep
			if !code.Valid() {
				code = proto.HubUpgradeCodeCheckRequired
			}
			if !next.Valid() {
				next = proto.HubUpgradeNextStepReviewUpdate
			}
			check := proto.HubUpgradeCheck{Category: c.Category, Severity: c.Severity, Code: code, NextStep: next}
			if installupgrade.IsClientIncompatibility(check) {
				check.Severity = proto.HubUpgradeSeverityWarning
			}
			for _, affected := range c.Affected {
				if affected.Valid() {
					check.Affected = append(check.Affected, affected)
				}
			}
			out.Checks = append(out.Checks, check)
		}
	}
	if a := s.Attempt; a != nil && a.Phase.Valid() {
		attempt := &proto.HubUpgradeAttempt{Phase: a.Phase}
		if upgradeOpaqueID.MatchString(a.ID.String()) {
			attempt.ID = a.ID
		}
		if a.Percent != nil && *a.Percent >= 0 && *a.Percent <= 100 {
			attempt.Percent = new(*a.Percent)
		}
		if a.NextStep.Valid() {
			attempt.NextStep = a.NextStep
		}
		if a.Phase == proto.HubUpgradePhaseRecoveryBlocked {
			attempt.NextStep = proto.HubUpgradeNextStepInspectLocalRecovery
		}
		out.Attempt = attempt
	}
	return out
}

// ControlledUpdateState projects a controlled phase into the states recognized by the shipped clients.
func ControlledUpdateState(state string, status *proto.HubUpgradeStatus) string {
	if status == nil || status.Attempt == nil {
		return state
	}
	switch status.Attempt.Phase {
	case proto.HubUpgradePhaseBackingUp:
		return "downloading"
	case proto.HubUpgradePhaseSwitching:
		return "restarting"
	case proto.HubUpgradePhaseMayCommit, proto.HubUpgradePhaseConfirming:
		return "confirming"
	case proto.HubUpgradePhaseRecoveryBlocked:
		return "failed"
	}
	return state
}

// PublicUpdateVersion validates the version string exposed to the shared event.
func PublicUpdateVersion(version string) string {
	if len(version) <= 96 && updatePublicVersion.MatchString(version) {
		return version
	}
	return ""
}

// PublicUpdateTimestamp canonicalizes an RFC3339 timestamp for the wire.
func PublicUpdateTimestamp(s string) string {
	if timestamp, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return timestamp.Format(time.RFC3339Nano)
	}
	return ""
}

// PublicUpdateImage admits only the canonical registry/repository/tag spelling of an image reference.
func PublicUpdateImage(view *ImageView) *ImageView {
	if view == nil || !updateImageTag.MatchString(view.Tag) {
		return nil
	}
	im, err := update.ParseImage(view.Name + ":" + view.Tag)
	if err != nil || im.Name() != view.Name || im.Tag != view.Tag ||
		!updateImageRegistry.MatchString(im.Registry) || !updateImageRepo.MatchString(im.Repo) {
		return nil
	}
	return &ImageView{Name: im.Name(), Tag: im.Tag, Pinned: im.Pinned()}
}

// PublicUpdateView is the broadcast allowlist. Errors, descriptions, paths, URLs and arbitrary subprocess strings are
// useful to an authorized HTTP caller but are never copied into this event or its replay.
func PublicUpdateView(v StatusView, lang i18n.Lang) StatusView {
	out := StatusView{
		Version: PublicUpdateVersion(v.Version), Build: v.Build, CanUpdate: v.CanUpdate,
		CanCancel: v.CanCancel, Cancelling: v.Cancelling, SupportsPreview: v.SupportsPreview,
		Auto: v.Auto, AutoUpdateNodes: v.AutoUpdateNodes, AutoNotice: v.AutoNotice, HideUpdateNotice: v.HideUpdateNotice, Confirmed: v.Confirmed,
		LastCheck: v.LastCheck, SourceBehind: v.SourceBehind, Process: v.Process,
		Busy: make([]BusyItem, len(v.Busy)), Upgrade: PublicUpgradeStatus(v.Upgrade),
	}
	switch v.Channel {
	case update.Release, update.Docker, update.Dev, update.ChannelBeta:
		out.Channel = v.Channel
	default:
		out.Channel = update.Dev
	}
	if out.Channel == update.Docker {
		out.Image = PublicUpdateImage(v.Image)
	}
	switch v.Source {
	case "release", "beta", "web-dev":
		out.Source = v.Source
	default:
		out.Source = "release"
	}
	switch v.State {
	case "idle", "checking", "available", "downloading", "waiting_idle", "restarting", "confirming",
		"updated", "rolled_back", "failed", "resolving", "building", "backing_up", "applying_backup", "installing":
		out.State = v.State
	default:
		out.State = "idle"
	}
	out.State = ControlledUpdateState(out.State, out.Upgrade)
	switch v.Progress {
	case "hub", "personad", "persona-hub", "persona-manager", "persona-node", "persona-link":
		out.Progress = v.Progress
	}
	if v.Why != "" {
		out.Why = updateText(lang, "broadcast_unavailable")
	}
	if v.Error != "" {
		out.Error = updateText(lang, "broadcast_error")
	}
	if out.Upgrade != nil {
		switch {
		case out.Upgrade.Attempt == nil && out.Upgrade.Risk == proto.HubUpgradeRiskHardBlock:
			out.Error = updateText(lang, "upgrade_checks_blocked")
			if v.BridgeVersion != nil {
				out.BridgeVersion = installupgrade.PublicBridgeVersion(*v.BridgeVersion)
				out.Error = i18n.Localize(installupgrade.BridgeMessage(*out.BridgeVersion), lang)
			}
			out.Why = out.Error
		case out.Upgrade.Attempt != nil && out.Upgrade.Attempt.Phase == proto.HubUpgradePhaseRecoveryBlocked:
			out.Error = updateText(lang, "broadcast_recovery")
			out.Why = out.Error
		}
	}
	for i := range out.Busy {
		// Only the count and a row identity are needed in the shared event. The authorized read can name the work.
		out.Busy[i] = BusyItem{SessionID: strconv.Itoa(i + 1), Title: updateText(lang, "broadcast_busy")}
		switch code := v.Busy[i].Code; code {
		case BusyConversationTurn, BusyConversationNeedsYou, BusyMachineRedeploying:
			out.Busy[i].Code = code
		}
	}
	if l := v.Latest; l != nil {
		out.Latest = &LatestView{Version: PublicUpdateVersion(l.Version), Build: l.Build, Released: l.Released,
			Newer: l.Newer, Bad: l.Bad, UpdatedAt: PublicUpdateTimestamp(l.UpdatedAt)}
		if updatePublicCommit.MatchString(l.Commit) {
			out.Latest.Commit = l.Commit
		}
		if l.Branch == "main" {
			out.Latest.Branch = "main"
		}
		if updatePublicBackup.MatchString(l.BackupID) {
			out.Latest.BackupID = l.BackupID
		}
		if l.Held != "" {
			out.Latest.Held = updateText(lang, "broadcast_held")
		}
	}
	if d := v.Development; d != nil {
		out.Development = &DevelopmentView{Configured: d.Configured, Branch: "main", BackupRetain: d.BackupRetain,
			BackupDirectoryIsDefault: d.BackupDirectoryIsDefault, BuiltinQuiesce: d.BuiltinQuiesce,
			CurrentUpdatedAt: PublicUpdateTimestamp(d.CurrentUpdatedAt)}
		if updatePublicCommit.MatchString(d.CurrentCommit) {
			out.Development.CurrentCommit = d.CurrentCommit
		}
		if d.Why != "" {
			out.Development.Why = updateText(lang, "broadcast_unavailable")
		}
	}
	if b := v.Backup; b != nil && updatePublicBackup.MatchString(b.ID) {
		out.Backup = &update.DevelopmentBackup{ID: b.ID, Retained: b.Retained}
		for _, id := range b.Pruned {
			if updatePublicBackup.MatchString(id) {
				out.Backup.Pruned = append(out.Backup.Pruned, id)
			}
		}
	}
	out.DevelopmentProgress = PublicDevelopmentProgress(v.DevelopmentProgress)
	// The layers are redacted by type (assistantwire.RedactedUpdateLayers has no title or ref field).
	out.Layers = v.Layers
	return out
}

// PublicDevelopmentProgress projects a development build progress step onto the allowed phase vocabulary.
func PublicDevelopmentProgress(p *update.DevelopmentProgress) *update.DevelopmentProgress {
	if p == nil {
		return nil
	}
	for _, op := range []string{"build", "preflight", "backup", "prepare_backup"} {
		step := update.DevelopmentStep(op, p.Step)
		if step.Phase == "" || step.Phase != p.Phase || step.StepIndex != p.StepIndex || step.StepTotal != p.StepTotal {
			continue
		}
		step.ElapsedSeconds = p.ElapsedSeconds
		step.ItemDone, step.ItemTotal = p.ItemDone, p.ItemTotal
		step.BytesDone, step.BytesTotal, step.BytesPerSecond = p.BytesDone, p.BytesTotal, p.BytesPerSecond
		step.Percent = p.Percent
		return &step
	}
	return nil
}

// BroadcastEnvelope is the stored/update event envelope that carries the authorized view.
type broadcastEnvelope struct {
	Type   string          `json:"type"`
	Update json.RawMessage `json:"update"`
}

func updateText(lang i18n.Lang, name string, args ...i18n.Args) string {
	return i18n.T(lang, "hub-selfupdate."+name, args...)
}

// BroadcastEnvelope is the exported alias of the envelope the root broadcast and event-log adapters decode.
type BroadcastEnvelope = broadcastEnvelope
