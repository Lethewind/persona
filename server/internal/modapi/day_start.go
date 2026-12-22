package modapi

import "time"

// DayStart is the first instant of t's calendar day in t's location. Where the clocks jump forward at midnight
// (America/Havana, America/Santiago, America/Asuncion), that midnight does not exist and time.Date answers 23:00 the
// evening before; the day then begins at the jump, 01:00.
func DayStart(t time.Time) time.Time {
	y, m, d := t.Date()
	return DayStartOf(y, m, d, t.Location())
}

// DayStartOf is the first instant of calendar date year-month-day in loc. Out-of-range values such as day+1 are
// normalized in UTC first so the zone's own jumps do not move the calendar date; where midnight does not exist,
// ZoneBounds resolves the transition instant that begins the day.
func DayStartOf(year int, month time.Month, day int, loc *time.Location) time.Time {
	y, m, d := time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if t.Year() != y || t.Month() != m || t.Day() != d {
		_, end := t.ZoneBounds()
		if !end.IsZero() {
			return end.In(loc)
		}
	}
	return t
}
