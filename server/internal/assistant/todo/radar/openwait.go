package radar

import (
	"strings"
	"time"
)

// OpenEndedWaitAfter is the quiet age after which an unbounded external wait receives one low-noise
// recheck to its supervisor. It matches the longest stale ladder rung: a wait with no explicit
// deadline owns no clock of its own, so the backstop is weekly rather than hourly.
const OpenEndedWaitAfter = 7 * 24 * time.Hour

// OpenWaitKeyPrefix names the open-ended-wait review phase in the shared supervision fingerprint
// namespace. It stays distinct from the generic "unplanned@" key so the two paths never dedupe each
// other's reminder and the sweep keeps this at supervisor level instead of the owner escalation.
const OpenWaitKeyPrefix = "open_wait@"

// OpenEndedWaitEligible is the I/O-free verdict for one unbounded external wait. The root layer
// projects the to-do's deadline and live-next-step facts into deadline/blocked; this package keeps
// no store or service dependency. It returns the stable weekly phase key and elapsed minutes.
func OpenEndedWaitEligible(now, since time.Time, kind, text string, deadline, blocked bool) (key string, minutes int, ok bool) {
	if since.IsZero() || now.Before(since) {
		return "", 0, false
	}
	if strings.TrimSpace(kind) != "external" || strings.TrimSpace(text) == "" || deadline || blocked {
		return "", 0, false
	}
	age := now.Sub(since)
	if age < OpenEndedWaitAfter {
		return "", 0, false
	}
	return OpenWaitPhaseKey(since, now), int(age / time.Minute), true
}

// OpenWaitReview is the stale-candidate hook for a skip reason. It returns the weekly recheck only
// for the structured external-wait skip; every other reason (review, agent, dependency, ...)
// keeps the old "no candidate" result. deadline projects every explicit clock the root layer knows.
func OpenWaitReview(now, anchor time.Time, kind, text, reason string, deadline bool) (key string, minutes int, ok bool) {
	if reason != StaleSkipWaitingKind {
		return "", 0, false
	}
	return OpenEndedWaitEligible(now, anchor, kind, text, deadline, false)
}

// OpenWaitPhaseKey names one weekly review window anchored to the wait's last real change. All ages
// inside the same seven-day bucket share a key, so the durable fingerprint delivers at most one
// reminder per window; the next bucket mints a new key and allows one more low-frequency recheck.
func OpenWaitPhaseKey(since, now time.Time) string {
	since = since.UTC()
	week := int(now.UTC().Sub(since) / OpenEndedWaitAfter)
	if week < 0 {
		week = 0
	}
	bucket := since.Add(time.Duration(week) * OpenEndedWaitAfter)
	return OpenWaitKeyPrefix + bucket.Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// OpenWaitAnchor is the stable start of an unbounded external wait. It advances only on an explicit
// re-declaration (reopen/restore or a later real review/blocker event), never on the ordinary
// UpdatedAt column that bookkeeping writes even when the wait itself did not move.
func OpenWaitAnchor(created time.Time, reopened, restored *time.Time, realEvents ...time.Time) time.Time {
	anchor := created
	for _, at := range []*time.Time{reopened, restored} {
		if at != nil && at.After(anchor) {
			anchor = *at
		}
	}
	for _, at := range realEvents {
		if at.After(anchor) {
			anchor = at
		}
	}
	return anchor
}
