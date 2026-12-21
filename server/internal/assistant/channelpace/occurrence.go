package channelpace

import (
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// EndedSweepAge bounds how long a terminal occurrence marker is kept for the
// delayed-event guard.
const EndedSweepAge = 10 * time.Minute

// PushedSweepAge bounds how long a recorded push copy is retained.
const PushedSweepAge = time.Hour

// PushedWindow is how long a channel copy counts as having been pushed lately.
const PushedWindow = 3 * time.Minute

// ApplyAnnounce records an announced interaction occurrence. It returns false
// when the event must be ignored: an older replay cannot replace or repost the
// current occurrence, and a newer occurrence is already terminal. When a new
// occurrence supersedes a terminal one inside the guard window, the stale
// terminal markers are cleared so the replacement is deliverable.
//
// The four maps must be non-nil; the caller owns their lifecycle.
func ApplyAnnounce(
	announced map[string]bool,
	announcedAt map[string]time.Time,
	ended map[string]time.Time,
	endedAt map[string]time.Time,
	id string,
	createdAt time.Time,
) bool {
	if announcedAtValue, ok := announcedAt[id]; ok &&
		!announcedAtValue.IsZero() && !createdAt.IsZero() && createdAt.Before(announcedAtValue) {
		return false
	}
	if endedAtValue, ok := endedAt[id]; ok {
		if !endedAtValue.IsZero() && !createdAt.IsZero() && createdAt.Before(endedAtValue) {
			return false
		}
		if !createdAt.Equal(endedAtValue) {
			// A new occurrence must be deliverable and answerable even while the
			// old occurrence's terminal event is still inside the in-flight window.
			delete(ended, id)
			delete(endedAt, id)
		}
	}
	announced[id] = true
	announcedAt[id] = createdAt
	return true
}

// ApplyEnded records a terminal interaction occurrence and sweeps aged markers.
// A delayed terminal event for occurrence A must not remove B's announcement;
// legacy ID-only announcements retain their previous cleanup behavior. The
// newest occurrence timestamp wins.
func ApplyEnded(
	announced map[string]bool,
	announcedAt map[string]time.Time,
	ended map[string]time.Time,
	endedAt map[string]time.Time,
	id string,
	createdAt time.Time,
	now time.Time,
) {
	if announcedAtValue, announcedOK := announcedAt[id]; !announcedOK || announcedAtValue.IsZero() || createdAt.IsZero() || announcedAtValue.Equal(createdAt) {
		delete(announced, id)
		delete(announcedAt, id)
	}
	for key, at := range ended {
		if now.Sub(at) > EndedSweepAge {
			delete(ended, key)
			delete(endedAt, key)
		}
	}
	if previous, ok := endedAt[id]; !ok || previous.IsZero() || createdAt.IsZero() || !createdAt.Before(previous) {
		ended[id] = now
		endedAt[id] = createdAt
	}
}

// EndedFor reports whether occurrence ix is already terminal for the purposes
// of suppressing an in-flight channel post. A delayed A terminal event remains
// a guard for A's post without suppressing B; a current different announcement
// supersedes A.
func EndedFor(
	ix proto.Interaction,
	ended map[string]time.Time,
	endedAt map[string]time.Time,
	announcedAt map[string]time.Time,
) bool {
	if endedAtValue, ok := endedAt[ix.ID]; ok {
		if ix.CreatedAt.IsZero() || endedAtValue.IsZero() || ix.CreatedAt.Equal(endedAtValue) {
			return true
		}
	} else if _, ok := ended[ix.ID]; ok && ix.CreatedAt.IsZero() {
		return true
	}
	if announcedAtValue, ok := announcedAt[ix.ID]; ok && !announcedAtValue.IsZero() && !ix.CreatedAt.IsZero() {
		return !announcedAtValue.Equal(ix.CreatedAt)
	}
	return false
}

// MarkPushed records a delivered notify_user copy for one channel and
// conversation, sweeping entries older than PushedSweepAge. The key is
// [channel, machine, session].
func MarkPushed(notified map[[3]string]time.Time, key [3]string, now time.Time) {
	for k, at := range notified {
		if now.Sub(at) > PushedSweepAge {
			delete(notified, k)
		}
	}
	notified[key] = now
}

// PushedLately reports whether the key received a push within PushedWindow.
func PushedLately(notified map[[3]string]time.Time, key [3]string, now time.Time) bool {
	return now.Sub(notified[key]) < PushedWindow
}

// CatchUpResult is the reconciled catch-up plan.
type CatchUpResult struct {
	missed  []proto.Interaction
	gone    []*channel.Ask
	pending map[string]proto.Interaction
}

// Missed are interactions newly announced while disconnected that must be
// delivered to channels (empty on the process's first connection).
func (r CatchUpResult) Missed() []proto.Interaction { return r.missed }

// Gone are persisted channel asks whose interaction disappeared or was
// replaced by a newer occurrence.
func (r CatchUpResult) Gone() []*channel.Ask { return r.gone }

// Pending is the authoritative interaction snapshot by id.
func (r CatchUpResult) Pending() map[string]proto.Interaction { return r.pending }

// ReconcileCatchUp folds a hub interaction snapshot into the announcement and
// terminal occurrence maps. It returns the interactions to announce and the
// asks to close. The first connection only notes pending state.
func ReconcileCatchUp(
	first bool,
	interactions []proto.Interaction,
	asks []*channel.Ask,
	announced map[string]bool,
	announcedAt map[string]time.Time,
	endedAt map[string]time.Time,
) CatchUpResult {
	pending := map[string]proto.Interaction{}
	var missed []proto.Interaction
	for _, ix := range interactions {
		announcedAtValue, hasOccurrence := announcedAt[ix.ID]
		currentAt := announcedAtValue
		if !announced[ix.ID] {
			currentAt = time.Time{}
		}
		if endedAtValue, ok := endedAt[ix.ID]; ok && endedAtValue.After(currentAt) {
			currentAt = endedAtValue
		}
		if !currentAt.IsZero() && !ix.CreatedAt.IsZero() && ix.CreatedAt.Before(currentAt) {
			// A delayed snapshot must not downgrade newer live state before the
			// announcement guard runs. Keep the newer occurrence in the pending
			// identity used by cleanup, and do not queue the older card as missed.
			ix.CreatedAt = currentAt
			pending[ix.ID] = ix
			continue
		}
		pending[ix.ID] = ix
		same := announced[ix.ID] && (!hasOccurrence || announcedAtValue.IsZero() || ix.CreatedAt.IsZero() || announcedAtValue.Equal(ix.CreatedAt))
		if !same {
			announced[ix.ID] = true
			announcedAt[ix.ID] = ix.CreatedAt
			if !first {
				missed = append(missed, ix)
			}
		}
	}
	for id := range announced {
		if _, ok := pending[id]; !ok {
			delete(announced, id)
			delete(announcedAt, id)
		}
	}
	var gone []*channel.Ask
	for _, a := range asks {
		current, ok := pending[a.ID]
		replaced := ok && !a.CreatedAt.IsZero() && !current.CreatedAt.IsZero() && a.CreatedAt.Before(current.CreatedAt)
		if !ok || replaced {
			gone = append(gone, a)
		}
	}
	return CatchUpResult{missed: missed, gone: gone, pending: pending}
}
