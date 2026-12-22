package dispatchcontrol

import (
	"strings"
	"time"
)

// BackgroundPark is the scalar park descriptor for a background-task wait.
// The root maps it into its private Parked/ParkEvidence types.
type BackgroundPark struct {
	reason   string
	until    time.Time
	target   string
	evidence string // Wake text carried by the external-event evidence
}

// Reason is the clipped park reason.
func (p BackgroundPark) Reason() string { return p.reason }

// Until is the resolved park deadline.
func (p BackgroundPark) Until() time.Time { return p.until }

// Target is the external-event target.
func (p BackgroundPark) Target() string { return p.target }

// Evidence is the wake text carried by the external-event evidence.
func (p BackgroundPark) Evidence() string { return p.evidence }

// BackgroundParkArgs is the host-supplied, already-trimmed wait input.
type BackgroundParkArgs struct {
	background   string
	reason       string
	untilRaw     string
	defaultUntil time.Duration
	now          time.Time
	clipReason   func(string, int) string
	parseUntil   func(string, time.Time) (time.Time, error)
}

// NewBackgroundParkArgs gathers the host wait inputs and injected parsers.
func NewBackgroundParkArgs(background, reason, untilRaw string, defaultUntil time.Duration, now time.Time,
	clipReason func(string, int) string, parseUntil func(string, time.Time) (time.Time, error)) BackgroundParkArgs {
	return BackgroundParkArgs{
		background: background, reason: reason, untilRaw: untilRaw, defaultUntil: defaultUntil,
		now: now, clipReason: clipReason, parseUntil: parseUntil,
	}
}

// BuildBackgroundPark resolves the default deadline and parses the park time
// for a background-task wait, keeping the pure construction in dc.
func BuildBackgroundPark(a BackgroundParkArgs) (BackgroundPark, error) {
	raw := a.untilRaw
	if strings.TrimSpace(raw) == "" {
		raw = a.defaultUntil.String()
	}
	until, err := a.parseUntil(raw, a.now)
	if err != nil {
		return BackgroundPark{}, err
	}
	return BackgroundPark{
		reason:   a.clipReason(a.reason, 200),
		until:    until,
		target:   "background_task:" + a.background,
		evidence: a.reason,
	}, nil
}
