package docwriter

import (
	"time"
)

// Name-source vocabulary, mirroring recordingwire.NamedBy* (the values are
// part of the historical name derivation, not persisted themselves).
const (
	nameByRename   = "renamed"
	nameByTitle    = "title"
	nameByCalendar = "calendar"
	nameByModel    = "model"
)

// recordingName derives meta.name with the exact legacy precedence of
// recordingwire.Recording.NameSource + the store's recordingName fallback:
// rename -> upload title (unless it is the calendar title) -> calendar/meeting
// title -> AI title -> the all-day "全天录音 <day>" label -> a date-only
// meeting -> "录音 <start>". The zone formats the fallback clock label.
func recordingName(m *Meta, zone *time.Location) string {
	switch nameSource(m) {
	case nameByRename:
		return m.Renamed
	case nameByTitle:
		return m.Title
	case nameByCalendar:
		return calendarTitle(m)
	case nameByModel:
		return m.AITitle
	case "":
		if m.Kind == KindDay {
			return "全天录音 " + m.Day
		}
	}
	if d := dateOnly(m); d != "" {
		return d
	}
	return "录音 " + m.StartedAt.In(zone).Format("2006-01-02 15:04")
}

// nameSource mirrors Recording.NameSource.
func nameSource(m *Meta) string {
	switch {
	case m.Renamed != "":
		return nameByRename
	case m.Title != "":
		if m.Calendar != nil && m.Calendar.Title == m.Title {
			return nameByCalendar
		}
		return nameByTitle
	case m.Kind == KindDay:
		return ""
	case calendarTitle(m) != "":
		return nameByCalendar
	case m.AITitle != "":
		return nameByModel
	}
	return ""
}

// calendarTitle mirrors Recording.CalendarTitle: the phone calendar hint,
// else the matched meeting reference's name.
func calendarTitle(m *Meta) string {
	if m.Calendar != nil && m.Calendar.Title != "" {
		return m.Calendar.Title
	}
	if m.Meeting != nil {
		return m.Meeting.Name
	}
	return ""
}

// dateOnly mirrors Recording.DateOnly: an imported, zero-duration meeting at
// exactly UTC midnight with no end carries a civil date without a clock.
func dateOnly(m *Meta) string {
	if m == nil || m.Writer == nil || m.Kind != KindMeeting || m.Duration != 0 ||
		m.StartedAt.IsZero() || !m.EndedAt.IsZero() && m.EndedAt.After(m.StartedAt) {
		return ""
	}
	at := m.StartedAt.UTC()
	if !at.Equal(at.Truncate(24 * time.Hour)) {
		return ""
	}
	return at.Format(time.DateOnly)
}
