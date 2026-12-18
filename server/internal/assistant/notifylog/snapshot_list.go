package notifylog

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Snapshot window and listing limits for the snapshot's "recently notified" section.
const (
	SnapshotWindow = 12 * time.Hour // the delivery dedup window: older ones no longer suppress anything
	SnapshotMax    = 5
	SnapshotTitle  = 60 // runes of a title: enough to recognise the matter
)

// SnapshotList applies the snapshot section's filters to the log's records: notifications of a source the
// caller's allowlist (listed) names, sent in the main space (positively: a record whose space could not be told is of
// no space we know), inside the window, whose delivery did not fail (a failed push told nobody; the failure has its
// own follow-up). Titles are clipped to one line. The result is oldest first and bounded to the newest SnapshotMax;
// total is the number before bounding. This is the behaviour extracted verbatim from the assistant root package.
func SnapshotList(items []assistantwire.NotificationRecord, now time.Time, loc *time.Location, listed func(assistantwire.NotificationKind, string) bool) ([]prompts.SnapshotNotified, int) {
	var all []prompts.SnapshotNotified
	for _, it := range items {
		if !it.SpaceKnown || it.Space != "" || it.DeliveryFailed || it.At.IsZero() || it.At.After(now) || now.Sub(it.At) > SnapshotWindow {
			continue
		}
		if !listed(it.Kind, it.Source) {
			continue
		}
		title := textfmt.Clip(textfmt.OneLine(strings.TrimSpace(it.Title)), SnapshotTitle-1) // clip adds an ellipsis: at most SnapshotTitle in all
		if title == "" {
			continue
		}
		level := it.PushLevel
		if level != assistantwire.LevelP0 && level != assistantwire.LevelP1 && level != assistantwire.LevelP2 {
			level = ""
		}
		all = append(all, prompts.SnapshotNotified{At: it.At.In(loc), Level: level, Title: title, Held: it.Held})
	}
	slices.SortStableFunc(all, func(a, b prompts.SnapshotNotified) int { return a.At.Compare(b.At) })
	total := len(all)
	if len(all) > SnapshotMax {
		all = all[len(all)-SnapshotMax:]
	}
	return all, total
}
