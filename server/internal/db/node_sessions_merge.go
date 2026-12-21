package db

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// MergeNodeSession folds an older complete node state into newer the way two PutNodeSession calls in a row would
// project: it is the in-memory half of the writer's state coalescing. PutNodeSession keeps its own SQL for the
// store-side projections, so the two must stay in lockstep.
func MergeNodeSession(newer *NodeSession, older NodeSession) {
	if len(newer.CodexGoalPause) == 0 {
		newer.CodexGoalPause = older.CodexGoalPause
	}
	if old := discussionRevision(older.DiscussionLedger); newer.DiscussionLedger == "" || old > 0 && old >= discussionRevision(newer.DiscussionLedger) {
		newer.DiscussionLedger = older.DiscussionLedger
	}
	if newer.CompactProfile == "" {
		newer.CompactProfile, newer.CompactInstructions = older.CompactProfile, older.CompactInstructions
	}
	if len(jsonOrNil(newer.MCPPolicy)) == 0 {
		newer.MCPPolicy = older.MCPPolicy
	}
	newer.CreationID = firstNonEmpty(newer.CreationID, older.CreationID)
	newer.TodoCreationID = firstNonEmpty(newer.TodoCreationID, older.TodoCreationID)
	newer.Incarnation = firstNonEmpty(newer.Incarnation, older.Incarnation)
	newer.LaunchTranscript = firstNonEmpty(newer.LaunchTranscript, older.LaunchTranscript)
	newer.ParentSessionID = firstNonEmpty(newer.ParentSessionID, older.ParentSessionID)
	newer.ParentMachineID = firstNonEmpty(newer.ParentMachineID, older.ParentMachineID)
	newer.SubagentOrigin = firstNonEmpty(newer.SubagentOrigin, older.SubagentOrigin)
	newer.SegmentOperation = firstNonEmpty(newer.SegmentOperation, older.SegmentOperation)
	newer.StartOpID = firstNonEmpty(newer.StartOpID, older.StartOpID)
	newer.Cwd = lastNonEmpty(newer.Cwd, older.Cwd)
	newer.Launcher = lastNonEmpty(newer.Launcher, older.Launcher)
	newer.InheritedTitle = lastNonEmpty(newer.InheritedTitle, older.InheritedTitle)

	// started_at_unknown is derived from the pair (StartedAt, UltracodeProcess). A legacy observation has both StartedAt
	// zero and an UltracodeProcess; a newer complete state with no start but no process payload still must keep the
	// existing unknown start across a coalesced write, without carrying the stale process payload. The private override
	// lets PutNodeSession project that without exposing a new wire field.
	olderStartUnknown := older.startedAtUnknown()
	if newer.StartedAt.IsZero() {
		newer.StartedAt = older.StartedAt
	}
	mergedStartUnknown := olderStartUnknown && newer.StartedAt.IsZero()
	newer.startUnknownOverride = &mergedStartUnknown

	newer.RemoteAgent = newer.RemoteAgent || older.RemoteAgent
	newer.RuntimeAssistant = newer.RuntimeAssistant || older.RuntimeAssistant
	newer.IsSubagent = newer.IsSubagent || older.IsSubagent
	// guest, guest_kind, guest_room_id and revoked_guest_room_id latch in lockstep with PutNodeSession: once revoked ([]),
	// stay revoked permanently, clear guest_room_id, and preserve the earliest room tombstone in revoked_guest_room_id;
	// an incoming nil cannot strip an existing guest allowlist; specific guest_kind (excluding fallback "revoked") and
	// guest_room_id remain sticky across coalescing.
	specificGuestKind := func(olderKind, newerKind string) string {
		if olderKind != "" && olderKind != "revoked" {
			return olderKind
		}
		if newerKind != "" && newerKind != "revoked" {
			return newerKind
		}
		return ""
	}
	if (older.Guest != nil && len(older.Guest) == 0) || (newer.Guest != nil && len(newer.Guest) == 0) {
		newer.Guest = []string{}
		newer.GuestKind = specificGuestKind(older.GuestKind, newer.GuestKind)
		if newer.GuestKind == "" {
			newer.GuestKind = "revoked"
		}
		newer.RevokedGuestRoomID = firstNonEmpty(
			firstNonEmpty(newer.GuestRoomID, newer.RevokedGuestRoomID),
			firstNonEmpty(older.GuestRoomID, older.RevokedGuestRoomID),
		)
		newer.GuestRoomID = ""
	} else {
		if newer.Guest == nil && older.Guest != nil {
			newer.Guest = slices.Clone(older.Guest)
		}
		if k := specificGuestKind(older.GuestKind, newer.GuestKind); k != "" {
			newer.GuestKind = k
		} else {
			newer.GuestKind = firstNonEmpty(newer.GuestKind, older.GuestKind)
		}
		newer.GuestRoomID = firstNonEmpty(newer.GuestRoomID, older.GuestRoomID)
		newer.RevokedGuestRoomID = firstNonEmpty(newer.RevokedGuestRoomID, older.RevokedGuestRoomID)
	}
	// external_resume is written on every put, so the SQL COALESCE over an existing boolean keeps the first put's
	// value; false is a real value, not an omission.
	newer.ExternalResume = older.ExternalResume

	if older.RanAt > newer.RanAt {
		newer.RanAt = older.RanAt
	}
	if stopKeepsOlder(older.StopCause, older.StopCauseAt, newer.StopCause, newer.StopCauseAt) {
		newer.StopCause, newer.StopCauseAt = older.StopCause, older.StopCauseAt
	}
	// automatic_compacts: nil on the wire is SQL NULL and keeps the older value; an explicit JSON null or [] is a real
	// value and replaces it.
	if len(newer.AutomaticCompacts) == 0 {
		newer.AutomaticCompacts = older.AutomaticCompacts
	}
	newer.SegmentInputs = mergeSegmentInputs(older.SegmentInputs, newer.SegmentInputs)
	newer.ContentTaint = newer.ContentTaint.Clone()
}

// firstNonEmpty matches the SQL terms that keep an existing non-empty value and accept the incoming
// value only when the existing value is empty.
func firstNonEmpty(newer, older string) string {
	if older != "" {
		return older
	}
	return newer
}

// lastNonEmpty matches the node_sessions launcher/cwd columns: the newest non-empty value wins, and
// the existing value is only a fallback when the incoming value is empty.
func lastNonEmpty(newer, older string) string {
	if newer != "" {
		return newer
	}
	return older
}

// stopKeepsOlder mirrors the PutNodeSession stop-cause tie: a greater stop_cause_at always wins, and an equal one is
// won by an existing user stop over an incoming non-user stop.
func stopKeepsOlder(older proto.StopCause, olderAt int64, newer proto.StopCause, newerAt int64) bool {
	if olderAt != newerAt {
		return olderAt > newerAt
	}
	return older == proto.StopUser && newer != proto.StopUser
}

// mergeSegmentInputs mirrors the two-put SQL projection: each put first normalizes its own receipts, then the store
// union keeps the newer snapshot's copy of a repeated receipt. The result is normalized again for the single Put.
func mergeSegmentInputs(older, newer []string) []string {
	older = normalizeSegmentInputs(older)
	newer = normalizeSegmentInputs(newer)
	if len(older) == 0 {
		return normalizeSegmentInputs(newer)
	}
	out := slices.Clone(older)
	for _, val := range newer {
		if val == "" {
			continue
		}
		for i := range out {
			if out[i] == val {
				out = slices.Delete(out, i, i+1)
				break
			}
		}
		out = append(out, val)
		if len(out) > maxNodeSegmentInputs {
			out = slices.Delete(out, 0, len(out)-maxNodeSegmentInputs)
		}
	}
	return normalizeSegmentInputs(out)
}

// The session writer orders only the revision. Section contents remain
// opaque to storage. Legacy writers omit the revision and retain their
// original last-nonempty behavior until the first revisioned capture.
func discussionRevision(raw string) int64 {
	var header struct {
		Revision int64 `json:"revision"`
	}
	if raw == "" || json.Unmarshal([]byte(raw), &header) != nil {
		return 0
	}
	return max(0, header.Revision)
}
