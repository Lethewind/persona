package autofresh

import (
	"strconv"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

// timelineEntries projects the accepted fresh-session boundaries without changing fresh_sessions. Automatic
// rollovers are movable dividers only when their durable ordinal identifies them. A manual switch is a real history
// partition and stays outside; the client still reaches it through the unchanged boundary fields.
func timelineEntries(boundaries []db.FreshSessionBoundary) []timelinewire.TimelineEntryMeta {
	out := make([]timelinewire.TimelineEntryMeta, 0, len(boundaries))
	for _, boundary := range boundaries {
		if boundary.Ordinal <= 0 {
			continue
		}
		facts := timelinewire.SafetyFacts{}
		if boundary.Kind != "auto" {
			facts.Unknown = true
		}
		anchor := timelinewire.TimelineAnchor{
			SourceKind:      timelinewire.TimelineSourceKindAutofresh,
			At:              boundary.StartedAt,
			BoundaryOrdinal: int64(boundary.Ordinal),
			SourceRank:      30,
		}
		id := "autofresh:" + strconv.Itoa(boundary.Ordinal)
		out = append(out, timelinewire.Meta(id, timelinewire.TimelineEntryClassAutoRollover, anchor, facts))
	}
	return out
}
