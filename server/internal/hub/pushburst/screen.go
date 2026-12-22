package pushburst

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// SynthesizedScreen distinguishes terminal probes from ordinary approvals and other input cards.
func SynthesizedScreen(ix proto.Interaction) bool {
	return ix.Kind == proto.IxScreen && strings.HasPrefix(ix.ID, "scr_")
}

// ScreenRetention covers the lifetime of a terminal card, even if the device stays asleep.
func ScreenRetention(id string, ordinary time.Duration) time.Duration {
	if strings.HasPrefix(id, "scr_") {
		return max(ordinary, 24*time.Hour)
	}
	return ordinary
}

type screenKey struct{ manager, machine, session string }
type screenClaim struct{ at time.Time }
type screenLevels [15]*screenClaim

type screenBook struct {
	mu     sync.Mutex
	claims map[screenKey]screenLevels
}

// ScreenReservation is an APNs-only claim. Settle it after device selection;
// a push held by grading or without a selected APNs device does not start a cooldown.
type ScreenReservation struct {
	book  *screenBook
	key   screenKey
	rank  int
	claim *screenClaim
}

// ReserveScreen admits the first terminal alert per session in DefaultWindow, or
// a higher priority. Card IDs can change several times while that same session waits.
func (l *Limiter) ReserveScreen(now time.Time, manager string, ix proto.Interaction, level string) (ScreenReservation, bool) {
	if !SynthesizedScreen(ix) || ix.MachineID == "" || ix.SessionID == "" {
		return ScreenReservation{}, true
	}
	now = now.Round(0)
	key := screenKey{manager, ix.MachineID, ix.SessionID}
	rank := screenRank(ix, level)
	b := &l.screen
	b.mu.Lock()
	defer b.mu.Unlock()
	levels := b.claims[key]
	for i, c := range levels {
		if c != nil && now.Sub(c.at) >= DefaultWindow {
			levels[i] = nil
		}
	}
	for _, c := range levels[rank:] {
		if c != nil {
			return ScreenReservation{}, false
		}
	}
	if b.claims == nil {
		b.claims = make(map[screenKey]screenLevels)
	}
	if _, exists := b.claims[key]; !exists && len(b.claims) >= DefaultMaxEntries {
		b.evictOldest(now)
	}
	claim := &screenClaim{at: now}
	levels[rank] = claim
	b.claims[key] = levels
	return ScreenReservation{b, key, rank, claim}, true
}

func screenRank(ix proto.Interaction, level string) int {
	rank := 0
	switch level {
	case "P1":
		rank = 1
	case "P0":
		rank = 2
	}
	// Concrete owner risks are upgrades even when routine terminal dialogs are
	// already P0 (for example, a parsed deletion after an unreadable terminal).
	if ix.Secret || len(ix.Fields) != 0 {
		return rank + 12
	}
	switch ix.DecisionClass {
	case proto.DecisionIrreversible:
		return rank + 9
	case proto.DecisionMoney:
		return rank + 6
	case proto.DecisionOutward:
		return rank + 3
	}
	return rank
}

func (b *screenBook) evictOldest(now time.Time) {
	var oldest screenKey
	var oldestAt time.Time
	for key, levels := range b.claims {
		var last time.Time
		for _, c := range levels {
			if c != nil && c.at.After(last) {
				last = c.at
			}
		}
		if now.Sub(last) >= DefaultWindow {
			delete(b.claims, key)
		} else if oldestAt.IsZero() || last.Before(oldestAt) {
			oldest, oldestAt = key, last
		}
	}
	if len(b.claims) >= DefaultMaxEntries {
		delete(b.claims, oldest)
	}
}

// Settle keeps a delivered claim. Releasing a failed claim cannot remove an
// earlier alert at a different priority or a later replacement of this claim.
func (r ScreenReservation) Settle(delivered bool) {
	if r.book == nil || delivered {
		return
	}
	b := r.book
	b.mu.Lock()
	defer b.mu.Unlock()
	levels := b.claims[r.key]
	if levels[r.rank] == r.claim {
		levels[r.rank] = nil
		if levels == (screenLevels{}) {
			delete(b.claims, r.key)
		} else {
			b.claims[r.key] = levels
		}
	}
}
