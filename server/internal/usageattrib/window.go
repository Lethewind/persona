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
// interval [from, to). days=1 is today midnight→tomorrow midnight in loc;
// days=3/7 start at midnight of (today-(days-1)). The returned To is the end of
// today (midnight tomorrow in loc), so the window includes the current day.
func DayWindow(now time.Time, loc *time.Location, days int) (from, to time.Time, err error) {
	if err := ValidateDays(days); err != nil {
		return time.Time{}, time.Time{}, err
	}
	if loc == nil {
		loc = time.UTC
	}
	y, m, d := now.In(loc).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, loc)
	from = today.AddDate(0, 0, -(days - 1)).UTC()
	to = today.AddDate(0, 0, 1).UTC()
	return from, to, nil
}

// RFC3339 formats a time as UTC RFC3339; zero time yields "".
func RFC3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
