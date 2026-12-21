package recordingwire

import (
	"strconv"
	"time"
)

// DateOnly returns the source civil date for imported minutes without a clock.
// The extension contract requires a timestamp, so a zero-length meeting at
// exactly UTC midnight carries a date. Native captures can start at midnight
// before the first audio arrives. A positive end also counts as timing evidence.
func (r *Recording) DateOnly() string {
	if r == nil || r.Writer == nil || r.Kind != RecordingMeeting || r.Duration != 0 ||
		r.StartedAt.IsZero() || r.EndedAt != nil && r.EndedAt.After(r.StartedAt) {
		return ""
	}
	at := r.StartedAt.UTC()
	if !at.Equal(at.Truncate(24 * time.Hour)) {
		return ""
	}
	return at.Format(time.DateOnly)
}

// StartLabel keeps a civil date independent of the reader's zone.
func (r *Recording) StartLabel(zone *time.Location) string {
	return r.startLabel(zone, "2006-01-02 15:04")
}

// StartLabelWithZone qualifies timed starts in handoffs and follow-ups.
func (r *Recording) StartLabelWithZone(zone *time.Location) string {
	return r.startLabel(zone, "2006-01-02 15:04 MST")
}

func (r *Recording) startLabel(zone *time.Location, layout string) string {
	if date := r.DateOnly(); date != "" {
		return date
	}
	return r.StartedAt.In(zone).Format(layout)
}

// ListTime describes the available timing evidence in a recording list.
func (r *Recording) ListTime(zone *time.Location) string {
	if date := r.DateOnly(); date != "" {
		return date + " (time unknown)"
	}
	return r.StartLabel(zone) + " " + strconv.Itoa(int(r.Duration/60)) + "min"
}

// UseRecordingDate clears synthetic spans in legacy minutes without rewriting the archive.
func (m *Minutes) UseRecordingDate(r *Recording) bool {
	date := r.DateOnly()
	if m == nil || date == "" {
		return false
	}
	m.When, m.Start, m.End = date, time.Time{}, time.Time{}
	return true
}

// ApplyRecordingSpan fills missing spans on timed minutes and corrects
// previously inferred spans on date-only minutes.
func (m *Minutes) ApplyRecordingSpan(r *Recording, zone *time.Location) {
	if m != nil && r != nil && !r.StartedAt.IsZero() && !m.UseRecordingDate(r) && m.Start.IsZero() {
		m.Start, m.End = MinutesSpan(r, zone)
	}
}

// HasClock reports whether the start can participate in a time window.
func (r *Recording) HasClock() bool {
	return r != nil && !r.StartedAt.IsZero() && r.DateOnly() == ""
}

// CanMatchCalendar applies both when collecting work and after taking the
// recording lock, since a newer import may have replaced the candidate.
func (r *Recording) CanMatchCalendar() bool {
	return r.HasClock() && r.Complete && !r.Trimmed() && r.Kind != RecordingDay
}
