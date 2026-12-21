package kb

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestImportedMinutesPrecision(t *testing.T) {
	for _, name := range []string{"America/Los_Angeles", "Asia/Shanghai", "UTC"} {
		t.Run(name, func(t *testing.T) {
			zone, err := time.LoadLocation(name)
			if err != nil {
				t.Fatal(err)
			}
			e := goldenEngine(t, nil)
			if _, err := e.Store.Rezone(zone); err != nil {
				t.Fatal(err)
			}
			const id = "55555555-5555-4555-8555-555555555555"
			const day = "2026-12-10"
			at := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
			now := at.Add(36 * time.Hour)
			start, end, _ := recordingwire.DayStart(day, zone)
			for _, key := range []string{"linked", "other"} {
				if err := e.Store.PutItem(&Item{Kind: KindMeeting, ID: key, Title: "Weekly sync", At: at}); err != nil {
					t.Fatal(err)
				}
			}
			w := extMinutesWrite(id, at, "# Weekly sync")
			w.EndedAt = time.Time{}
			w.Meeting = &recordingwire.RecordingWriteMeeting{Kind: recordingwire.CalendarMeetings, ID: "linked"}
			if _, err := e.PutExtensionRecording(w, "notes", now); err != nil {
				t.Fatal(err)
			}
			r, ok := e.Store.Recording(id)
			if !ok || r.DateOnly() != day || r.ListTime(zone) != day+" (time unknown)" {
				t.Fatalf("unexpected recording: %+v", r)
			}
			if recordingwire.InMatchWindow(r, at) || len(e.RecordingsAt(KindMeeting, "other")) != 0 || len(e.RecordingsAt(KindMeeting, "linked")) != 1 {
				t.Fatal("expected only the explicit link")
			}
			checkRank := func(want time.Time) {
				t.Helper()
				report := e.searchTieredScoped("weekly", KindRecording, false, 10, nil)
				if len(report.Hits) == 0 {
					t.Fatal("missing recording search hits")
				}
				for _, hit := range report.Hits {
					if !hit.Recency.Equal(want) {
						t.Errorf("search rank for %s = %v, want %v", hit.Path, hit.Recency, want)
					}
				}
			}
			checkRank(start)
			tierWrite(t, e.Store.Dir, "chats/example/messages/"+day+".md", "- 10:00 Weekly sync")
			tierWrite(t, e.Store.Dir, "chats/example/messages/2026-12-09.md", "- 16:00 Weekly sync")
			chats := e.searchTieredScoped("weekly", KindChat, true, 1, nil)
			if len(chats.Hits) != 1 || !chats.Hits[0].Recency.Equal(start) {
				t.Fatalf("chat and recording ranked on different days: %+v", chats.Hits)
			}
			en := recordingEntry(r)
			if !e.EntryInRange(en, false, start, end) || e.EntryInRange(en, false, start.AddDate(0, 0, -1), start) ||
				e.EntryInRange(en, false, at, at.Add(27*time.Minute)) || e.EntryInRange(en, false, start, start.Add(time.Hour)) ||
				!e.EntryInRange(en, true, now, now.Add(time.Minute)) {
				t.Fatal("incorrect day, clock or modification range")
			}
			m, err := e.Store.storedMinutes(id)
			if err != nil || m.When != day || !m.Start.IsZero() || !m.End.IsZero() {
				t.Fatalf("new minutes: %+v, %v", m, err)
			}

			e.Store.recordingReadWait = func() { t.Error("normalized minutes triggered a metadata read") }
			normalized, err := e.Store.ReadMinutes(id)
			e.Store.recordingReadWait = nil
			if err != nil || normalized.When != day {
				t.Fatalf("normalized minutes: %+v, %v", normalized, err)
			}

			// Simulate the span a previous writer persisted, including an unknown field.
			path := e.Store.path(KindRecording, id, "minutes.json")
			legacy := []byte(`{"version":1,"when":"old","start":"2026-12-10T00:00:00Z","end":"2026-12-10T00:01:00Z","future":true}`)
			if err := os.WriteFile(path, legacy, 0600); err != nil {
				t.Fatal(err)
			}
			m, err = e.Store.ReadMinutes(id)
			if err != nil || m.When != day || !m.Start.IsZero() || !m.End.IsZero() {
				t.Fatalf("legacy minutes: %+v, %v", m, err)
			}
			if err := os.WriteFile(e.Store.path(KindRecording, id, "transcript.md"), []byte("old clock"), 0600); err != nil {
				t.Fatal(err)
			}
			d, err := e.Get(KindRecording, id, 1000)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(d.Recent, day) || strings.Contains(d.Recent, "old clock") {
				t.Fatalf("legacy header: %s", d.Recent)
			}
			for _, query := range []string{"old clock", "started_at"} {
				if hits := e.SearchKind(query, KindRecording, false, 10); len(hits) != 0 {
					t.Fatalf("search exposed a placeholder for %q: %+v", query, hits)
				}
				if matches := e.Matches(KindRecording, id, query, 10); len(matches) != 0 {
					t.Fatalf("matching lines exposed a placeholder for %q: %+v", query, matches)
				}
			}
			if matches := e.Matches(KindRecording, id, "date_only", 10); len(matches) == 0 {
				t.Fatal("missing searchable calendar date")
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(d.Minutes, &fields); err != nil || fields["start"] != nil || fields["end"] != nil ||
				string(fields["future"]) != "true" || string(fields["when"]) != `"2026-12-10"` {
				t.Fatalf("legacy detail: %s, %v", d.Minutes, err)
			}
			prompt := string(PromptMeta(KindRecording, d.Meta))
			if strings.Contains(prompt, "started_at") || !strings.Contains(prompt, `"date_only": "2026-12-10"`) || !strings.Contains(string(d.Meta), "started_at") {
				t.Fatalf("prompt: %s, detail: %s", prompt, d.Meta)
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != string(legacy) {
				t.Fatal("reading changed stored minutes")
			}

			// A corrected write with real timing must restore clock matching.
			for _, offset := range []time.Duration{0, 13 * time.Hour} {
				w.StartedAt, w.EndedAt = at.Add(offset), time.Time{}
				if offset == 0 {
					w.EndedAt = at.Add(27 * time.Minute)
				}
				if _, err := e.PutExtensionRecording(w, "notes", now); err != nil {
					t.Fatal(err)
				}
				r, ok := e.Store.Recording(id)
				if !ok || r.DateOnly() != "" || !recordingwire.InMatchWindow(r, w.StartedAt) ||
					!e.EntryInRange(recordingEntry(r), false, w.StartedAt, w.StartedAt.Add(time.Minute)) {
					t.Fatalf("lost precise start: %+v", r)
				}
				checkRank(w.StartedAt)
				m, err := e.Store.ReadMinutes(id)
				if err != nil || !m.Start.Equal(w.StartedAt) || !strings.HasPrefix(m.When, w.StartedAt.In(zone).Format("2006-01-02 15:04")) {
					t.Fatalf("timed minutes: %+v, %v", m, err)
				}
			}
		})
	}
}

func TestRecordingDateDSTBoundaries(t *testing.T) {
	zone, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	e := goldenEngine(t, nil)
	if _, err := e.Store.Rezone(zone); err != nil {
		t.Fatal(err)
	}
	for day, length := range map[string]time.Duration{"2026-03-08": 23 * time.Hour, "2026-11-01": 25 * time.Hour} {
		t.Run(day, func(t *testing.T) {
			start, end, ok := recordingwire.DayStart(day, zone)
			if !ok || end.Sub(start) != length || start.Hour() != 0 || end.Hour() != 0 {
				t.Fatalf("unexpected local day %v to %v", start, end)
			}
			entry := Entry{Kind: KindRecording, RecordingDate: day}
			if !e.EntryInRange(entry, false, start.UTC(), end.UTC()) ||
				e.EntryInRange(entry, false, start.Add(time.Nanosecond), end) ||
				e.EntryInRange(entry, false, start, end.Add(-time.Nanosecond)) ||
				e.EntryInRange(entry, false, start.AddDate(0, 0, -1), start) {
				t.Fatalf("expected only the full %v calendar day to match", length)
			}
		})
	}
}

func TestRecordingDurationUsesLatestSegmentEnd(t *testing.T) {
	e := goldenEngine(t, nil)
	at := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	w := extMinutesWrite("55555555-5555-4555-8555-555555555555", at, "Example")
	w.EndedAt = time.Time{}
	w.Transcript = []RecordingSegment{
		{Start: 0, End: 75, Text: "Opening"},
		{Start: 0, End: 0, Text: "Marker"},
	}
	if _, err := e.PutExtensionRecording(w, "notes", at); err != nil {
		t.Fatal(err)
	}
	r, ok := e.Store.Recording(string(w.ID))
	if !ok || r.Duration != 75 || !r.HasClock() || !recordingwire.InMatchWindow(r, at.Add(74*time.Second)) {
		t.Fatalf("lost timed midnight recording: %+v", r)
	}
}
