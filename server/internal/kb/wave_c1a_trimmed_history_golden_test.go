package kb

// Wave C1a history goldens for a recording whose transcript text was trimmed but whose minutes and speaker
// annotations survive. Core keeps meeting.json and minutes across the retention trim, and speakers_read.go must still
// project the people (with trimmed:true and no time spans) even after segments.json/transcript.md are gone. This is the
// read-side contract the extension cutover must preserve.

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestWaveC1aTrimmedRecordingKeepsMinutesAndSpeakers(t *testing.T) {
	on, off, _, now := moduleOffFixture(t)

	// Attach a legacy speaker projection to the meeting before trimming: people and stats live in meeting.json, which
	// the trim keep-list retains; the span/turn files are not retained and must not be required.
	meeting := Meeting{
		Transcription: &recordingwire.MeetingTranscription{Mode: recordingwire.TranscriptionHub, State: recordingwire.TranscriptionFinal},
		Speakers: &recordingwire.MeetingSpeakers{
			State:   recordingwire.SpeakerStateReady,
			Since:   now,
			Tries:   1,
			Quality: recordingwire.SpeakerQualityOk,
			Next:    3,
			People: []recordingwire.SpeakerPerson{
				{ID: "s1", Name: "Ada"},
				{ID: "s2", Name: "Grace", Me: true},
			},
			Stats: map[recordingwire.SpeakerID]recordingwire.SpeakerStat{
				"s1": {Seconds: 120, Lines: 3},
				"s2": {Seconds: 96, Lines: 2},
			},
		},
		Revs: map[string]int64{PartSpeakers: 2},
	}
	raw, err := json.MarshalIndent(meeting, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(on.Store.Path(KindRecording, recID, meetingFile), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	// Advance past the text retention window: recID has minutes so it is trimmed, the minutes-less second recording is
	// removed by the same sweep (already covered elsewhere).
	later := now.AddDate(0, 0, DefaultRecordingDays+1)
	if n := off.PruneRecordings(later); n < 1 {
		t.Fatalf("PruneRecordings removed %d, want at least the trimmed fixture recording", n)
	}
	r, ok := off.Store.Recording(recID)
	if !ok || !r.Trimmed() {
		t.Fatalf("recording present=%v trimmed=%v", ok, ok && r.Trimmed())
	}
	if _, err := os.Stat(off.Store.Path(KindRecording, recID, "transcript.md")); !os.IsNotExist(err) {
		t.Fatalf("transcript.md should be removed by the trim: %v", err)
	}
	if mm, err := off.Store.ReadMinutes(recID); err != nil || mm.Title == "" {
		t.Fatalf("minutes must survive the trim: mm=%+v err=%v", mm, err)
	}

	d, err := off.Get(KindRecording, recID, 20000)
	if err != nil {
		t.Fatalf("Get trimmed detail: %v", err)
	}
	// The transcript body is gone: no segments and no recent excerpt; the minutes remain; a trimmed record never gets
	// the module_off pause (the trim itself is terminal).
	if len(d.Segments) != 0 {
		t.Fatalf("trimmed detail should have no segments, got %d", len(d.Segments))
	}
	if d.Recent != "" {
		t.Fatalf("trimmed detail recent should be empty, got %q", d.Recent)
	}
	if len(d.Minutes) == 0 {
		t.Fatal("trimmed detail must still carry minutes")
	}
	if d.Paused != "" {
		t.Fatalf("trimmed detail must not be paused module_off, got %q", d.Paused)
	}
	if d.Speakers == nil {
		t.Fatal("speakers must still project for a trimmed recording")
	}
	if d.Speakers.Trimmed != true {
		t.Fatalf("speakers projection must mark trimmed, got %+v", d.Speakers)
	}
	if d.Speakers.State != recordingwire.SpeakerStateReady || len(d.Speakers.People) != 2 {
		t.Fatalf("speaker people must survive: %+v", d.Speakers)
	}
	if d.Speakers.People[0].Name != "Ada" || d.Speakers.People[1].Name != "Grace" || !d.Speakers.People[1].Me {
		t.Fatalf("speaker names/me wrong: %+v", d.Speakers.People)
	}
	if len(d.Speakers.Spans) != 0 || len(d.Speakers.Covered) != 0 {
		t.Fatalf("trimmed speakers must drop spans/coverage, got spans=%v covered=%v", d.Speakers.Spans, d.Speakers.Covered)
	}

	// Exact byte golden for the derived speaker projection after trimming. This is the shape the history UI renders and
	// Wave C must keep producing from Core. The fixture clock and candidate sources are fixed; encoding/json sorts map
	// keys. People and stats survive, while spans/coverage are empty because the trim removed the turn files.
	sp, err := json.Marshal(d.Speakers)
	if err != nil {
		t.Fatal(err)
	}
	const wantSpeakers = `{"rev":2,"state":"ready","reason":"","quality":"ok","source":"hub","people":[{"id":"s1","name":"Ada","seconds":120,"lines":3},{"id":"s2","name":"Grace","me":true,"seconds":96,"lines":2}],"candidates":["示例用户","Ada","Bo"],"spans":[],"covered":[],"trimmed":true}`
	if string(sp) != wantSpeakers {
		t.Fatalf("trimmed speakers projection changed:\n got: %s\nwant: %s", string(sp), wantSpeakers)
	}
}
