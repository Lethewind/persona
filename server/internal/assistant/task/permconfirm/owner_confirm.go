package permconfirm

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// OwnerConfirmedSource is the source of a plan row the owner started at its requested mode although its permission
// could not be verified: the target resolved (computer, launcher, agent, host, workspace) but nothing proves what
// agent the launcher runs (reason unverified, e.g. a shell wrapper of Claude Code). The owner confirms it explicitly on
// the plan card ("confirm_unverified" on permission-start); the confirmation the task keeps carries this source, the
// requested mode and the unverified reason, so the start and the task's permission source record who decided it.
// Nothing else starts such a row: an automatic start and a start without the confirmation still defer it.
const OwnerConfirmedSource = "owner_confirmed"

// The causes of an unverified row (unverified_cause), so the plan card can say what to do about it.
const (
	CauseAgentUnknown     = "agent_unknown"     // the target resolved; nothing proves which agent its launcher runs
	CauseComputerOffline  = "computer_offline"  // its computer is not connected
	CauseTargetUnresolved = "target_unresolved" // its computer, folder, launcher or role steps could not be settled
)

// Unverified is p blocked as unverified for cause.
func Unverified(p assistantwire.TaskPermissionPreview, cause string) assistantwire.TaskPermissionPreview {
	p.Reason, p.UnverifiedCause = "unverified", cause
	return p
}

// unverifiedCause is the cause p's card shows: none unless p is unverified, target_unresolved where the review that
// blocked it named none.
func unverifiedCause(p assistantwire.TaskPermissionPreview) string {
	if p.Reason != "unverified" {
		return ""
	}
	return cmp.Or(p.UnverifiedCause, CauseTargetUnresolved)
}

// OwnerConfirmable says the owner may confirm p, a fresh preview, at its requested mode: its permission is unverified
// only because the launcher's agent is unproven, while the target itself resolved.
func OwnerConfirmable(p assistantwire.TaskPermissionPreview) bool {
	return p.Reason == "unverified" && p.UnverifiedCause == CauseAgentUnknown && p.Requested != "" && p.Requested != proto.ModePlan &&
		p.Machine != "" && p.Launcher != "" && p.Agent != "" && p.Host != "" && proto.NodeAbs(p.Workspace)
}

// ownerConfirmed says p is a kept confirmation the owner gave to an unverified row (OwnerConfirmedSource).
func ownerConfirmed(p assistantwire.TaskPermissionPreview) bool {
	return p.Source == OwnerConfirmedSource && p.Reason == "unverified" && p.Effective != "" && p.Effective == p.Requested
}

// MarkOwnerConfirmed marks the submitted previews of the rows the owner confirmed (indices into submitted), so the
// review accepts them; a row that is not unverified, or an index out of range, is left as submitted.
func MarkOwnerConfirmed(submitted []assistantwire.TaskPermissionPreview, indices []int) []assistantwire.TaskPermissionPreview {
	if len(indices) == 0 {
		return submitted
	}
	out := slices.Clone(submitted)
	for _, i := range indices {
		if i >= 0 && i < len(out) && out[i].Reason == "unverified" {
			out[i].Source = OwnerConfirmedSource
		}
	}
	return out
}

// ownerConfirms says the owner confirmed fresh by submitting sub, its preview marked by MarkOwnerConfirmed: the same
// preview the owner saw, and one the owner may confirm.
func ownerConfirms(sub, fresh assistantwire.TaskPermissionPreview) bool {
	return sub.Source == OwnerConfirmedSource && OwnerConfirmable(fresh) && sub.Revision == fresh.Revision
}

// asOwnerConfirmed is fresh as the confirmation an owner-confirmed row keeps: its requested mode, the only mode the
// start accepts, and the owner as its source; the unverified reason stays as the record of what was confirmed.
func asOwnerConfirmed(fresh assistantwire.TaskPermissionPreview) assistantwire.TaskPermissionPreview {
	fresh.Effective, fresh.Source, fresh.AllowedModes = fresh.Requested, OwnerConfirmedSource, []string{fresh.Requested}
	return fresh
}
