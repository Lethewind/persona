package keptwatch

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Wake-by deadline bounds for conversation_send's optional wake_by parameter. The lower bound keeps a deadline a
// real wake cycle away; the upper bound is strictly below relayLaterKeep (7d) so a message can never be TTL-pruned
// before its deadline fires. Both are variables (the same convention as Window) so tests can shorten the floor; no
// production code mutates them.
var (
	MinWakeBy = time.Minute
	MaxWakeBy = 6 * 24 * time.Hour
)

// Delivery modes resolved by ValidateWakeArgs. They are untyped string constants rather than a named primitive
// type: the domain-layer ratchet holds keptwatch's app-named-primitive count at zero (baseline only shrinks), and
// the closed set is still enforced by ValidateWakeArgs' returns and the callers' constant comparisons.
const (
	// WakeImmediate wakes the target now (wake omitted or true), subject to the per-sender fanout cap.
	WakeImmediate = "immediate"
	// WakeNever keeps the message silent until a natural wake carries it (explicit wake: false, no wake_by).
	WakeNever = "never"
	// WakeByDeadline keeps the message quiet until the caller deadline, then wakes once if still unread (wake_by).
	WakeByDeadline = "deadline"
)

// ParseWakeBy parses a wake_by value: a relative duration ("30m", "4h", "1d", or any Go duration such as "90s")
// or an absolute timestamp (RFC 3339, "2006-01-02T15:04:05", "2006-01-02 15:04", or a date in loc). The resolved
// deadline must be within [MinWakeBy, MaxWakeBy] after now.
func ParseWakeBy(raw string, now time.Time, loc *time.Location) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, fmt.Errorf("wake_by is empty")
	}
	if loc == nil {
		loc = time.UTC
	}
	now = now.UTC()
	if d, ok := parseWakeByRelative(raw); ok {
		if d < MinWakeBy {
			return time.Time{}, fmt.Errorf("wake_by %q is too soon: the earliest deadline is %s after now", raw, MinWakeBy)
		}
		if d > MaxWakeBy {
			return time.Time{}, fmt.Errorf("wake_by %q is too far: the latest deadline is %s after now", raw, MaxWakeBy)
		}
		return now.Add(d), nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return checkWakeByRange(t.UTC(), now, raw)
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return checkWakeByRange(t.UTC(), now, raw)
		}
	}
	return time.Time{}, fmt.Errorf("invalid wake_by %q: use a relative duration like 30m, 4h or 1d, or an RFC 3339 timestamp", raw)
}

// parseWakeByRelative accepts a whole-day suffix ("1d", "2D") and otherwise the standard Go duration syntax.
func parseWakeByRelative(raw string) (time.Duration, bool) {
	if day, ok := strings.CutSuffix(raw, "d"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(day)); err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour, true
		}
	}
	if day, ok := strings.CutSuffix(raw, "D"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(day)); err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour, true
		}
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d, true
	}
	return 0, false
}

func checkWakeByRange(deadline, now time.Time, raw string) (time.Time, error) {
	d := deadline.Sub(now)
	if d < MinWakeBy {
		return time.Time{}, fmt.Errorf("wake_by %q must be at least %s after now", raw, MinWakeBy)
	}
	if d > MaxWakeBy {
		return time.Time{}, fmt.Errorf("wake_by %q must be at most %s after now", raw, MaxWakeBy)
	}
	return deadline, nil
}

// ErrOpenHandover tells a sender how to answer without leaving the request open.
var ErrOpenHandover = errors.New("the target conversation handed you the owner's request and is waiting for an answer. You cannot keep it quiet or delay it. Resend your answer without wake: false or wake_by so it wakes the receiver immediately. Skip acknowledgments and FYIs")

// ValidateWakeArgs resolves the conversation_send wake arguments into one delivery mode and, for WakeByDeadline,
// the validated deadline. It owns the mutually-exclusive combinations:
//   - wake: true together with a non-empty wake_by is rejected;
//   - a non-empty quote together with wake_by is rejected (a quoted owner request must wake immediately);
//   - wake: false together with a quote keeps the historical quote rejection.
//
// A nil wake means the default immediate wake; wake: false without wake_by means the silent Never mode.
func ValidateWakeArgs(wake *bool, wakeByRaw, quote string, now time.Time, loc *time.Location) (mode string, wakeAt time.Time, err error) {
	wakeByRaw = strings.TrimSpace(wakeByRaw)
	hasQuote := strings.TrimSpace(quote) != ""
	if wakeByRaw != "" {
		if wake != nil && *wake {
			return WakeImmediate, time.Time{}, fmt.Errorf("cannot combine wake: true with wake_by; omit wake or set wake: false to defer waking until the deadline")
		}
		if hasQuote {
			return WakeImmediate, time.Time{}, fmt.Errorf("a quote hands on the owner's request, which must wake its receiver immediately: send it without wake: false or wake_by")
		}
		at, err := ParseWakeBy(wakeByRaw, now, loc)
		if err != nil {
			return WakeImmediate, time.Time{}, err
		}
		return WakeByDeadline, at, nil
	}
	if wake != nil && !*wake {
		if hasQuote {
			return WakeNever, time.Time{}, fmt.Errorf("a quote hands on the owner's request, which must wake its receiver immediately: send it without wake: false")
		}
		return WakeNever, time.Time{}, nil
	}
	return WakeImmediate, time.Time{}, nil
}

// LookByFor returns the 24-hour unread-watch deadline for a kept message. A caller wake_by deadline is watched from
// the deadline onward (WakeAt + LookBy), so a multi-day deadline such as 48h never triggers the 24h relay_kept
// escalation early; ordinary fanout-cap kept messages use QueuedAt + LookBy as before.
func LookByFor(queuedAt, wakeAt time.Time) time.Time {
	if !wakeAt.IsZero() {
		return wakeAt.UTC().Add(LookBy)
	}
	return queuedAt.UTC().Add(LookBy)
}

// EarliestFutureWakeAt returns the earliest time in ats strictly after now (UTC), or the zero time when none is
// future. The timed wake (Due) uses it to re-arm the shared deferred wait at the next remaining caller deadline when
// the due batch is promoted while later same-sender deadline messages stay in Later.
func EarliestFutureWakeAt(ats []time.Time, now time.Time) time.Time {
	now = now.UTC()
	var earliest time.Time
	for _, at := range ats {
		at = at.UTC()
		if at.After(now) && (earliest.IsZero() || at.Before(earliest)) {
			earliest = at
		}
	}
	return earliest
}

// KeptDeadlineAnswer is conversation_send's receipt for a quiet wake_by send. It names the receiver, the number of
// kept messages waiting there, the absolute deadline in the owner's location and its relative wait, and states that
// any earlier natural wake carries the message and cancels the deadline wake.
func KeptDeadlineAnswer(name string, kept int, deadline time.Time, loc *time.Location, now time.Time) string {
	if loc == nil {
		loc = time.UTC
	}
	wait := deadline.Sub(now)
	if wait < 0 {
		wait = 0
	}
	return fmt.Sprintf("Kept for %q (%d kept there) with a wake deadline at %s (%s from now). It stays quiet until then and wakes %q once if the message is still unread; if %s wakes for any other reason first, the message is carried in that turn and the deadline wake is cancelled automatically — no need to send it again.",
		name, kept, deadline.In(loc).Format("2006-01-02 15:04 MST"), humanWakeWait(wait), name, name)
}

// humanWakeWait renders a bounded deadline wait as a compact English relative phrase.
func humanWakeWait(d time.Duration) string {
	if d >= time.Hour {
		d = d.Round(time.Minute)
		hours := int(d / time.Hour)
		mins := int((d % time.Hour) / time.Minute)
		if mins == 0 {
			return fmt.Sprintf("about %d hour%s", hours, pluralS(hours))
		}
		return fmt.Sprintf("about %dh%dm", hours, mins)
	}
	mins := max(1, int(math.Ceil(d.Minutes())))
	if mins == 1 {
		return "about 1 minute"
	}
	return fmt.Sprintf("about %d minutes", mins)
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
