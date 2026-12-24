package durablehistory

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/db"
)

// An unlisted conversation has no current inventory revision and no periodic history sweep.
// Check its opaque generation on demand. Readers can use the new export immediately while
// its pages replace the previously stored generation, starting at sequence zero.
//
// A retired frozen segment keeps the stored copy of the generation it is pinned to. A copy of any
// other generation is replaced once the source proves to be at the pinned one: reads the copy covers
// would otherwise report its generation and reads past its end the source's, and every such pair of
// reads would rewrite the pin twice and rotate the whole logical conversation each time. Generations are
// compared as the pin is (db.EquivalentSourceHistory): a copy whose token differs from it only in a
// transport suffix is settled, and probing the source for it would never end.
func (c *Component) archivedAgyChanged(ctx context.Context, st PageStore, h *db.ConversationHistory) bool {
	pinned, _, frozen := histguard.FrozenSegment(ctx)
	if histguard.HasFrozenSegment(ctx) && (!frozen || db.EquivalentSourceHistory(pinned, h.History)) {
		return false
	}
	if !agyHistorySession(h.SessionID) || c.MachineOffline(ctx, h.MachineID) {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, historyDurableReadTimeout)
	defer cancel()
	probe, err := c.SharedRead(probeCtx, h.MachineID, map[string]any{
		"session_id": h.SessionID, "before_seq": 1, "limit": 1, "lazy_images": true,
	})
	if err != nil || probe.History == "" || probe.History == h.History || frozen && !db.EquivalentSourceHistory(pinned, probe.History) {
		return false
	}
	c.history.archiveSync.DoChan(h.MachineID+"\x00"+h.SessionID+"\x00"+probe.History, func() (any, error) {
		live, _ := devicelist.LiveContext(ctx)
		syncCtx, stop := context.WithTimeout(context.WithoutCancel(live), histguard.ReadTimeout)
		defer stop()
		cancelOnShutdown := context.AfterFunc(c.host.RunCtx(), stop)
		defer cancelOnShutdown()
		err := c.RetainArchived(syncCtx, st, h, probe.History)
		if err != nil && syncCtx.Err() == nil && !errors.Is(err, db.ErrConversationHistoryChanged) && !IsConversationDeleted(err) {
			c.host.Logf("assistant: refresh archived history: %v", err)
		}
		return nil, err
	})
	return true
}

// Retain only pages of the generation the reader observed. The first write is fenced against
// the old generation. Subsequent writes are fenced against the replacement. A stopped repair
// leaves only the coverage actually read, so later ordinary reads can fill the remaining ranges.
func (c *Component) RetainArchived(ctx context.Context, st PageStore, h *db.ConversationHistory, generation string) error {
	previous := *h
	after := 0
	for ctx.Err() == nil {
		page, err := c.historyAfter(ctx, h.MachineID, h.SessionID, after)
		if err != nil {
			return err
		}
		if page.History != generation {
			return db.ErrConversationHistoryChanged
		}
		next := page.endSeq()
		if page.MoreAfter && next <= after {
			return errors.New("runtime history cursor did not advance")
		}
		p := Params{SessionID: h.SessionID, After: &after, LazyImages: true}
		if err := c.Remember(ctx, st, h.MachineID, h.SessionID, &previous, p, page, 0); err != nil || !page.MoreAfter {
			return err
		}
		previous.History = generation
		after = next
	}
	return ctx.Err()
}
