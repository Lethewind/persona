package devices

import (
	"strconv"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

// timelineModeChanges projects durable mode-change rows without changing the legacy changes array. Rows without
// their database id or timestamp have no stable anchor and stay raw instead of receiving a fabricated position.
func timelineModeChanges(changes []db.SessionModeChange) []timelinewire.TimelineEntryMeta {
	out := make([]timelinewire.TimelineEntryMeta, 0, len(changes))
	for _, change := range changes {
		if change.ID <= 0 || change.At.IsZero() {
			continue
		}
		class, facts := timelineModeChangeFacts(change)
		if change.To == "" && change.Kind != db.ModeChangeRestartDropped {
			facts.Incomplete = true
		}
		anchor := timelinewire.TimelineAnchor{
			SourceKind: timelinewire.TimelineSourceKindModeChange,
			At:         change.At,
			EventID:    timelinewire.TimelineEventID(strconv.FormatInt(change.ID, 10)),
			SourceRank: 40,
		}
		out = append(out, timelinewire.Meta("mode_change:"+strconv.FormatInt(change.ID, 10), class, anchor, facts))
	}
	return out
}

func timelineModeChangeFacts(change db.SessionModeChange) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassModeChange
	var facts timelinewire.SafetyFacts
	switch change.Kind {
	case db.ModeChangeSet:
		switch change.Applied {
		case db.ModeAppliedNow:
		case db.ModeAppliedRestart, db.ModeAppliedResume:
			facts.Pending = true
		case "":
			// An older node omitted applied; the hub cannot prove the switch completed.
			facts.Unconfirmed = true
		default:
			facts.Unknown = true
		}
	case db.ModeChangeRestartDone:
	case db.ModeChangeRestartFailed, db.ModeChangeRestartDropped:
		facts.FailureOrAlert = true
	case db.ModeChangeRuntimeObserved:
		if change.From == "" || change.To == "" || change.From == change.To {
			facts.Incomplete = true
		}
	default:
		class = timelinewire.TimelineEntryClassUnknown
		facts.Unknown = true
	}
	return class, facts
}
