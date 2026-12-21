package recording

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestMeetingDateLabels(t *testing.T) {
	zone, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	r := recordingwire.Recording{
		Kind:      recordingwire.RecordingMeeting,
		StartedAt: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		Writer:    &recordingwire.RecordingWriter{By: "ext:notes"},
	}
	if feedMeetingName(r, zone) != "2026-12-10" || r.StartLabelWithZone(zone) != "2026-12-10" {
		t.Fatal("a date-only meeting acquired a local time")
	}
	r.Duration = 60
	if feedMeetingName(r, zone) != "2026-12-09 16:00" || r.StartLabelWithZone(zone) != "2026-12-09 16:00 PST" {
		t.Fatal("a timed midnight meeting lost its local time")
	}
}
