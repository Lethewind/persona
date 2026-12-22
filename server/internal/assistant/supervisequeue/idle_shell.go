package supervisequeue

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

// IdleShell checks a single worker's unfinished turn. A running shell keeps its
// idle pending. A stalled shell may be stuck, so keep the first alert and use
// the node's quiet interval to distinguish subsequent stalls of the same job.
// Ambiguous or actionable snapshots leave ordinary supervision in charge.
func IdleShell(c proto.Session, raised time.Time) (stalled string, live bool) {
	if c.MachineID == "" || c.SessionID == "" || c.Archived || c.ReadOnlyReason != "" || c.Starting || c.Compaction.Running() ||
		c.Status != proto.StatusDone && c.Status != proto.StatusIdle || c.State == proto.StateOffline || c.State == proto.StateNeedsYou ||
		c.State == proto.StateWorking && !c.BackgroundWorking || c.TurnError != "" || c.PendingInteractions > 0 || len(c.Queued) > 0 || c.QueuedRelayed > 0 ||
		c.Work != nil && (c.Work.On == proto.WaitUser || c.Work.InteractionID != "" || c.Work.Closeout != nil) {
		return "", false
	}
	if fleetstate.BackgroundIsWork(c) || c.BlockingBackgroundCount() != 1 {
		return "", false
	}
	for b := range c.BlockingBackground() {
		if b.Kind != proto.BackgroundTaskKindShell || b.ID == "" || b.StartedAt.IsZero() || b.StartedAt.After(raised) || b.Status != "" || b.EndedAt != nil || b.ExitCode != nil {
			return "", false
		}
		for _, ended := range c.BackgroundEnded() {
			if ended.ID == b.ID && ended.StartedAt.Equal(b.StartedAt) || ended.EndedAt != nil && !ended.EndedAt.Before(raised) {
				return "", false
			}
		}
		if c.BackgroundStalledSince == 0 {
			return "", true
		}
		key, _ := json.Marshal([]any{c.MachineID, c.SessionID, b.ID, b.StartedAt.UTC().UnixNano(), c.BackgroundStalledSince})
		return string(key), false
	}
	return "", false
}
