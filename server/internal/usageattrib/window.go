package usageattrib

import (
	"fmt"
	"time"
)

// AllowedDays are the only windows v1 exposes, matching the usage page's
// today / 3 days / 7 days entry (contract v1.1 §1).
var AllowedDays = []int{1, 3, 7}

// ValidateDays accepts only 1, 3, 7.
func ValidateDays(days int) error {
	for _, d := range AllowedDays {
		if days == d {
			return nil
		}
	}
	return fmt.Errorf("days must be one of 1, 3, 7")
}

// DayWindow resolves the last `days` calendar days in loc to a half-open UTC
// interval [from, to). days=1 is today's local start→tomorrow's local start in loc;
// days=3/7 start at the local start of (today-(days-1)). The returned To is the end
// of today (start of tomorrow in loc), so the window always includes now.
func DayWindow(now time.Time, loc *time.Location, days int) (from, to time.Time, err error) {
	if err := ValidateDays(days); err != nil {
		return time.Time{}, time.Time{}, err
	}
	if loc == nil {
		loc = time.UTC
	}
	y, m, d := now.In(loc).Date()
	from = localDateStart(y, m, d-(days-1), loc).UTC()
	to = localDateStart(y, m, d+1, loc).UTC()
	return from, to, nil
}

// localDateStart returns the earliest valid instant on or after the local calendar
// date (year, month, day) in loc. When midnight falls inside a spring-forward DST
// gap (or on a skipped date-line calendar day), Go's time.Date resolves to an instant
// on an adjacent local day; advancing to ZoneBounds()'s transition boundary lands on
// the exact first instant of the day (for example 01:00 on a midnight spring-forward).
// When midnight occurs twice on the same calendar date (an East-of-UTC fall-back
// transition where time.Date resolves to the later offset), ZoneBounds() detects the
// same-day predecessor offset and steps back to the first pass.
func localDateStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	y, m, d := time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	ty, tm, td := t.Date()
	if ty != y || tm != m || td != d {
		target := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		got := time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC)
		start, end := t.ZoneBounds()
		if got.Before(target) && !end.IsZero() {
			return end.In(loc)
		}
		if got.After(target) && !start.IsZero() {
			sy, sm, sd := start.In(loc).Date()
			if !time.Date(sy, sm, sd, 0, 0, 0, 0, time.UTC).Before(target) {
				return start.In(loc)
			}
		}
	} else if start, _ := t.ZoneBounds(); !start.IsZero() {
		sy, sm, sd := start.In(loc).Date()
		if sy == y && sm == m && sd == d {
			prev := start.Add(-time.Nanosecond).In(loc)
			if py, pm, pd := prev.Date(); py == y && pm == m && pd == d {
				_, prevOff := prev.Zone()
				_, curOff := t.Zone()
				if earlier := t.Add(time.Duration(curOff-prevOff) * time.Second); earlier.Year() == y && earlier.Month() == m && earlier.Day() == d {
					return earlier
				}
			}
		}
	}
	return t
}

// RFC3339 formats a time as UTC RFC3339; zero time yields "".
func RFC3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
