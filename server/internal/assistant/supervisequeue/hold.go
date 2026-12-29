package supervisequeue

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A put-back signal waits HoldMin, doubling per put-back up to HoldMax: the bound on how late a released wake or a
// cancelled one is noticed.
const (
	HoldMin = 15 * time.Second
	HoldMax = 2 * time.Minute
)

// Hold keeps a supervision signal that a delivery attempt put back untold (a wake still to come, a recipient in its
// turn) from being taken again at once: putting it back also gives back the last-message time, so without a hold the
// digest would retry it immediately, over and over. The zero Hold holds nothing. Only strict delivery floors survive a restart.
type Hold struct {
	until        time.Time
	count        int
	to           string
	breakerUntil time.Time
	retryAt      time.Time
	recovering   bool
	background   string // identity of an implicit legacy route, independent of timers
}

// Defer is h after one more put-back at now: until retry when that is still to come and sooner than the backoff,
// otherwise for the backoff. busyTo names the recipient seen in its turn, whose end releases it (Release); empty: none.
func (h Hold) Defer(now, retry time.Time, busyTo string) Hold {
	until := now.Add(holdBackoff(h.count))
	if retry.After(now) && retry.Before(until) {
		until = retry
	}
	h.until, h.count, h.to = until, h.count+1, busyTo
	return h
}

// DeferUntil binds an exact lower bound to this pending stretch. A busy
// recipient can release its own wait but never this one.
func (h Hold) DeferUntil(until, notBefore time.Time) (Hold, time.Time) {
	h.breakerUntil = laterReportTime(h.breakerUntil, until)
	h.recovering = false
	return h, laterReportTime(notBefore, h.breakerUntil)
}

// Take consumes an elapsed floor before revalidation. A failed attempt
// must choose a new retry time, never reuse the timer that just fired.
func (h Hold) Take(now time.Time) Hold {
	if !h.breakerUntil.IsZero() && !h.breakerUntil.After(now) {
		h.breakerUntil, h.recovering = time.Time{}, true
	}
	if !h.retryAt.IsZero() && !h.retryAt.After(now) {
		h.retryAt, h.recovering = time.Time{}, true
	}
	return h
}

// Retry gives this key a positive lower bound independent of sibling wakes.
func (h Hold) Retry(now time.Time, delay time.Duration) Hold {
	h = h.Take(now)
	h.retryAt = laterReportTime(h.retryAt, now.Add(max(delay, time.Millisecond)))
	h.recovering = false
	return h
}

// Resume selects the next wake for a restored key. A backoff can expire
// between routing a batch and putting its suppressed members back.
func (h Hold) Resume(now time.Time, delay time.Duration) (Hold, bool) {
	h = h.Take(now)
	if h.recovering {
		h = h.Retry(now, delay)
	}
	return h, h.breakerUntil.After(now) || h.retryAt.After(now)
}

// RememberRoute binds the legacy address while the configuration still
// identifies it. A normal conversation never acquires a timed route.
func (h Hold) RememberRoute(to, background string) Hold {
	if to != "" {
		h.background = ""
		if to == background {
			h.background = to
		}
	}
	return h
}

// Reobserve folds repeated observations of a stop, including a watch with
// no destination. The caller resolves any explicit assignment at dispatch.
func (h Hold) Reobserve(old, next time.Time, previous, to string) (time.Time, string) {
	return laterReportTime(old, next), cmp.Or(to, previous)
}

func (h Hold) ResolveRoute(to, current string, enabled bool) string {
	if to != "" && (to == h.background || to == current) {
		if !enabled {
			return ""
		}
		return current
	}
	return to
}

// Later merges each independent reason, in either arrival order.
func (h Hold) Later(o Hold) Hold {
	if o.until.After(h.until) {
		h.until, h.count, h.to = o.until, o.count, o.to
	}
	h.background = cmp.Or(h.background, o.background)
	h.breakerUntil = laterReportTime(h.breakerUntil, o.breakerUntil)
	h.retryAt = laterReportTime(h.retryAt, o.retryAt)
	return h
}

// Notable reports whether h is worth a log line: its first put-back, or the one whose backoff first reached HoldMax.
// The ones between are the retries a log every time would turn into noise.
func (h Hold) Notable() bool {
	return h.count == 1 || h.count > 1 && holdBackoff(h.count-1) == HoldMax && holdBackoff(h.count-2) < HoldMax
}

// holdBackoff is the wait after n earlier put-backs: HoldMin doubling, capped at HoldMax (and kept from overflowing).
func holdBackoff(n int) time.Duration {
	if n >= 8 {
		return HoldMax
	}
	return min(HoldMin<<n, HoldMax)
}

// Pending reports whether h still holds at now (Holds).
func (h Hold) Pending(now time.Time) bool {
	return h.breakerUntil.After(now) || h.retryAt.After(now) || Holds(h.until, now, false)
}

// Holds reports whether a signal not before notBefore still waits at now. Within a second it is due, so one digest
// takes signals that fall due together; exact (an outage recovery's announced time) allows no such second.
func Holds(notBefore, now time.Time, exact bool) bool {
	if exact {
		return notBefore.After(now)
	}
	return notBefore.After(now.Add(time.Second))
}

// Due is when a signal not before notBefore may go under h.
func (h Hold) Due(notBefore time.Time) time.Time {
	ordinary := laterReportTime(h.until, notBefore)
	return laterReportTime(ordinary, laterReportTime(h.breakerUntil, h.retryAt))
}

// Release ends h's wait, keeping its backoff, when list shows its busy recipient out of its turn; ok reports a change.
func (h Hold) Release(list []proto.Session) (Hold, bool) {
	if h.to == "" {
		return h, false
	}
	for _, c := range list {
		if c.SessionID == h.to && c.Status != proto.StatusWorking && !c.Starting {
			h.until, h.to = time.Time{}, ""
			return h, true
		}
	}
	return h, false
}

// InTurn is to when its listed session c is in its turn (Defer's busyTo), otherwise empty.
func InTurn(c proto.Session, listed bool, to string) string {
	if listed && (c.Status == proto.StatusWorking || c.Starting) {
		return to
	}
	return ""
}
