package kb

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func extMinutesWrite(id string, at time.Time, markdown string) RecordingWrite {
	return RecordingWrite{ID: recordingwire.ID(id), Title: "Weekly sync", StartedAt: at, EndedAt: at.Add(45 * time.Minute), Language: "en",
		Minutes: &recordingwire.RecordingWriteMinutes{Markdown: markdown, Attendees: []string{"A", "B"},
			Points:  []recordingwire.MinutesPoint{{Text: "Shipped the importer"}},
			Actions: []recordingwire.MinutesAction{{ID: "a1", What: "Write the release notes"}}}}
}

// An extension creates its recording with minutes, the same write again changes nothing, and a changed one is the
// next revision with the next minutes version; the to-do made of an action stays on it.
func TestPutExtensionRecordingCreatesAndUpdates(t *testing.T) {
	e := goldenEngine(t, nil)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	id := "55555555-5555-4555-8555-555555555555"
	if err := e.Store.PutProject(&Project{Slug: "alpha", Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutItem(&Item{Kind: KindEvent, ID: "ev-1", Title: "Weekly sync", At: now.Add(-2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	w := extMinutesWrite(id, now.Add(-2*time.Hour), "# Weekly sync\n\n- Shipped the importer")
	w.Projects = []string{"alpha"}
	w.Meeting = &recordingwire.RecordingWriteMeeting{Kind: recordingwire.CalendarEvents, ID: recordingwire.ItemID("ev-1")}
	res, err := e.PutExtensionRecording(w, "minutes-ext", now)
	if err != nil || !res.Created || res.Revision != 1 || res.MinutesVersion != 1 {
		t.Fatalf("create: %+v %v", res, err)
	}
	r, ok := e.Store.Recording(id)
	if !ok || r.Writer == nil || r.Writer.By != "ext:minutes-ext" || r.Kind != RecordingMeeting || !r.Complete {
		t.Fatalf("stored %+v", r)
	}
	if r.MinutesState != MinutesReady || r.MinutesRev != r.Revision || r.Meeting == nil || r.Meeting.ID != "ev-1" ||
		!slices.Contains(r.Projects, "alpha") || !slices.Contains(r.Items, "events/ev-1") {
		t.Fatalf("minutes state %q rev %d meeting %+v projects %v items %v", r.MinutesState, r.MinutesRev, r.Meeting, r.Projects, r.Items)
	}
	if p, _ := e.Store.Project("alpha"); !slices.Contains(p.Items, "recordings/"+id) {
		t.Fatalf("project items %v", p.Items)
	}
	m, err := e.Store.ReadMinutes(id)
	if err != nil || m.Version != 1 || m.Revision != 1 || len(m.Actions) != 1 || m.Start.IsZero() {
		t.Fatalf("minutes %+v %v", m, err)
	}
	if md, _ := os.ReadFile(e.Store.path(KindRecording, id, "minutes.md")); !strings.Contains(string(md), "Shipped the importer") {
		t.Fatalf("minutes.md %q", md)
	}
	if hits := e.Find("importer", 10); len(hits) == 0 {
		t.Fatal("the minutes are not found by a search")
	}

	again, err := e.PutExtensionRecording(w, "minutes-ext", now.Add(time.Minute))
	if err != nil || !again.Unchanged || again.Revision != 1 {
		t.Fatalf("the same write again: %+v %v", again, err)
	}

	// The user made a to-do of the action; the next write keeps it.
	m.Actions[0].TodoID = "todo-1"
	putMeetingMinutes(t, e, id, *m)
	w2 := extMinutesWrite(id, now.Add(-2*time.Hour), "# Weekly sync\n\n- Shipped the importer\n- Planned the next release")
	upd, err := e.PutExtensionRecording(w2, "minutes-ext", now.Add(2*time.Minute))
	if err != nil || upd.Created || upd.Unchanged || upd.Revision != 2 || upd.MinutesVersion != 2 {
		t.Fatalf("update: %+v %v", upd, err)
	}
	m2, _ := e.Store.ReadMinutes(id)
	if m2.Version != 2 || m2.Actions[0].TodoID != "todo-1" {
		t.Fatalf("updated minutes %+v", m2)
	}
	if r, _ := e.Store.Recording(id); !slices.Contains(r.Projects, "alpha") {
		t.Fatalf("a later write without projects took the link away: %v", r.Projects)
	}
}

// Another extension cannot write it, no extension can write a recording the phone uploaded, and one the user deleted
// is not made again.
func TestPutExtensionRecordingRefusesOthers(t *testing.T) {
	e := goldenEngine(t, nil)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	own := "66666666-6666-4666-8666-666666666666"
	if _, err := e.PutExtensionRecording(extMinutesWrite(own, now.Add(-time.Hour), "# Mine"), "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PutExtensionRecording(extMinutesWrite(own, now.Add(-time.Hour), "# Theirs"), "other-ext", now); !errors.Is(err, ErrNotRecordingWriter) {
		t.Fatalf("another extension's write: %v", err)
	}
	if m, _ := e.Store.ReadMinutes(own); m.Markdown != "# Mine" {
		t.Fatalf("minutes after the refused write: %q", m.Markdown)
	}

	phone := "77777777-7777-4777-8777-777777777777"
	if _, err := e.PutRecording(phone, recUpload(1, now.Add(-3*time.Hour), true, "the user's meeting"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PutExtensionRecording(extMinutesWrite(phone, now.Add(-3*time.Hour), "# Over it"), "minutes-ext", now); !errors.Is(err, ErrNotRecordingWriter) {
		t.Fatalf("a write over the phone's recording: %v", err)
	}
	if _, err := e.Store.ReadMinutes(phone); err == nil {
		t.Fatal("minutes were written into the phone's recording")
	}

	if _, err := e.DeleteRecording(own, now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PutExtensionRecording(extMinutesWrite(own, now.Add(-time.Hour), "# Mine"), "minutes-ext", now); !errors.Is(err, ErrRecordingDeleted) {
		t.Fatalf("a write of a deleted recording: %v", err)
	}
}

// Past recording_days an extension's recording with minutes is trimmed and kept with them; one with only a
// transcript goes.
func TestPutExtensionRecordingKeptPastRetention(t *testing.T) {
	e := goldenEngine(t, nil)
	e.RecordingDaysFunc = func() int { return 14 }
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	withMinutes, without := "88888888-8888-4888-8888-888888888888", "99999999-9999-4999-8999-999999999999"
	w := extMinutesWrite(withMinutes, now.AddDate(0, 0, -100), "# An old meeting")
	w.Transcript = []RecordingSegment{{Start: 0, End: 4, Text: "hello there"}}
	if _, err := e.PutExtensionRecording(w, "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PutExtensionRecording(RecordingWrite{ID: recordingwire.ID(without), StartedAt: now.AddDate(0, 0, -100),
		Transcript: []RecordingSegment{{Start: 0, End: 2, Text: "no minutes"}}}, "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	if n := e.PruneRecordings(now); n != 1 {
		t.Fatalf("pruned %d, want 1", n)
	}
	r, ok := e.Store.Recording(withMinutes)
	if !ok || !r.Trimmed() || r.MinutesState != MinutesReady {
		t.Fatalf("the recording with minutes: %+v %v", r, ok)
	}
	if m, err := e.Store.ReadMinutes(withMinutes); err != nil || m.Markdown != "# An old meeting" {
		t.Fatalf("minutes past the retention: %+v %v", m, err)
	}
	if _, ok := e.Store.Recording(without); ok {
		t.Fatal("the recording without minutes was kept")
	}
	if n := e.PruneRecordings(now.AddDate(1, 0, 0)); n != 0 {
		t.Fatalf("a year later pruned %d", n)
	}
	if _, ok := e.Store.Recording(withMinutes); !ok {
		t.Fatal("the minutes went a year later")
	}
}

func TestPutExtensionRecordingChecksTheWrite(t *testing.T) {
	e := goldenEngine(t, nil)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	at := now.Add(-time.Hour)
	for name, w := range map[string]RecordingWrite{
		"not a uuid":        extMinutesWrite("meeting-1", at, "# x"),
		"no start":          {ID: recordingwire.ID(id), Minutes: &recordingwire.RecordingWriteMinutes{Markdown: "# x"}},
		"ends before":       {ID: recordingwire.ID(id), StartedAt: at, EndedAt: at.Add(-time.Minute), Minutes: &recordingwire.RecordingWriteMinutes{Markdown: "# x"}},
		"nothing":           {ID: recordingwire.ID(id), StartedAt: at},
		"empty markdown":    {ID: recordingwire.ID(id), StartedAt: at, Minutes: &recordingwire.RecordingWriteMinutes{Markdown: "  "}},
		"no project":        {ID: recordingwire.ID(id), StartedAt: at, Projects: []string{"nope"}, Minutes: &recordingwire.RecordingWriteMinutes{Markdown: "# x"}},
		"no meeting":        {ID: recordingwire.ID(id), StartedAt: at, Meeting: &recordingwire.RecordingWriteMeeting{Kind: recordingwire.CalendarEvents, ID: "nope"}, Minutes: &recordingwire.RecordingWriteMinutes{Markdown: "# x"}},
		"meeting not event": {ID: recordingwire.ID(id), StartedAt: at, Meeting: &recordingwire.RecordingWriteMeeting{Kind: recordingwire.CalendarKind(KindChat), ID: "c"}, Minutes: &recordingwire.RecordingWriteMinutes{Markdown: "# x"}},
		"action without id": {ID: recordingwire.ID(id), StartedAt: at, Minutes: &recordingwire.RecordingWriteMinutes{Markdown: "# x", Actions: []recordingwire.MinutesAction{{What: "w"}}}},
	} {
		if _, err := e.PutExtensionRecording(w, "minutes-ext", now); !errors.Is(err, ErrBadRecording) {
			t.Errorf("%s: %v, want a bad recording", name, err)
		}
	}
	if _, ok := e.Store.Recording(id); ok {
		t.Fatal("a refused write stored a recording")
	}
}

// Extension writes drop hub-owned segment fields including speaker and speaker_unsure (#17674).
func TestPutExtensionRecordingDropsSpeakerFields(t *testing.T) {
	e := goldenEngine(t, nil)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	id := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	w := RecordingWrite{
		ID:        recordingwire.ID(id),
		StartedAt: now.Add(-time.Hour),
		Transcript: []RecordingSegment{
			{Start: 0, End: 5, Text: "Hello everyone", N: 9, Source: "hub", Echo: true, Speaker: "s1", SpeakerUnsure: true},
		},
	}
	if _, err := e.PutExtensionRecording(w, "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	d, err := e.Get(KindRecording, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Segments) != 1 {
		t.Fatalf("got %d segments, want 1", len(d.Segments))
	}
	sg := d.Segments[0]
	if sg.N != 0 || sg.Source != "" || sg.Echo || sg.Speaker != "" || sg.SpeakerUnsure {
		t.Fatalf("hub-owned segment fields were not dropped: %+v", sg)
	}
}

// Restoring a previously trimmed extension recording with a valid transcript clears trimmed_at so
// subsequent PruneRecordings runs under recording_text_days=0 (forever) keep transcript.md and
// segments.json, refresh the search index, and leave meta.json without trimmed_at.
func TestPutExtensionRecordingRestoresTrimmedTranscriptForever(t *testing.T) {
	e := goldenEngine(t, nil)
	days := 14
	e.RecordingDaysFunc = func() int { return days }
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	start := now.AddDate(0, 0, -100)
	id := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"

	initial := extMinutesWrite(id, start, "# Old summary\n\n- oldminutesword")
	initial.Transcript = []RecordingSegment{{Start: 0, End: 5, Text: "initialword spoken earlier"}}
	if _, err := e.PutExtensionRecording(initial, "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := e.PruneRecordings(now); n != 0 {
		t.Fatalf("prune trimmed recording: got %d deleted, want 0", n)
	}
	r, ok := e.Store.Recording(id)
	if !ok || !r.Trimmed() {
		t.Fatalf("expected trimmed recording before restore: ok=%v r=%+v", ok, r)
	}
	for _, name := range []string{"transcript.md", "segments.json"} {
		if _, err := os.Stat(e.Store.path(KindRecording, id, name)); !os.IsNotExist(err) {
			t.Fatalf("trimmed recording still has %s: %v", name, err)
		}
	}

	// Switch to forever retention (recording_text_days=0) and restore transcript + regenerated minutes.
	days = 0
	restored := extMinutesWrite(id, start, "# Regenerated summary\n\n- freshminutesword")
	restored.Transcript = []RecordingSegment{
		{Start: 0, End: 4, Text: "restoredword first sentence"},
		{Start: 4, End: 9, Text: "second restored sentence"},
	}
	res, err := e.PutExtensionRecording(restored, "minutes-ext", now.Add(5*time.Minute))
	if err != nil || res.Unchanged || res.Revision != 2 || res.MinutesVersion != 2 {
		t.Fatalf("restore write: %+v %v", res, err)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Run PruneRecordings after restore (both soon after and a year later): restored files must survive.
	for _, sweep := range []time.Time{now.Add(10 * time.Minute), now.AddDate(1, 0, 0)} {
		if n := e.PruneRecordings(sweep); n != 0 {
			t.Fatalf("prune at %v deleted %d", sweep, n)
		}
	}

	r, ok = e.Store.Recording(id)
	if !ok || r.Trimmed() || r.Segments != 2 || r.Chars == 0 || r.MinutesState != MinutesReady {
		t.Fatalf("recording after restore and prune: ok=%v r=%+v", ok, r)
	}
	rawMeta, err := os.ReadFile(e.Store.path(KindRecording, id, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var metaFields map[string]any
	if err := json.Unmarshal(rawMeta, &metaFields); err != nil {
		t.Fatal(err)
	}
	if _, hasTrimmedAt := metaFields["trimmed_at"]; hasTrimmedAt {
		t.Fatalf("meta.json still contains trimmed_at: %s", rawMeta)
	}
	for _, name := range []string{"transcript.md", "segments.json", "minutes.md", "minutes.json"} {
		raw, err := os.ReadFile(e.Store.path(KindRecording, id, name))
		if err != nil || len(raw) == 0 {
			t.Fatalf("expected non-empty %s after prune: len=%d err=%v", name, len(raw), err)
		}
	}
	d, err := e.Get(KindRecording, id, 12000)
	if err != nil || len(d.Segments) != 2 || !strings.Contains(d.Recent, "restoredword") {
		t.Fatalf("detail after restore and prune: segs=%d recent=%q err=%v", len(d.Segments), d.Recent, err)
	}
	if hits := e.Find("restoredword", 10); len(hits) != 1 || hits[0].Entry.ID != id {
		t.Fatalf("restored transcript not searchable: %+v", hits)
	}
	if hits := e.Find("freshminutesword", 10); len(hits) != 1 || hits[0].Entry.ID != id {
		t.Fatalf("updated minutes not searchable: %+v", hits)
	}
	if hits := e.Find("oldminutesword", 10); len(hits) != 0 {
		t.Fatalf("stale minutes still searchable after SearchIndexPurge: %+v", hits)
	}
}

// Replaying the exact same write on a trimmed recording stays Unchanged while past retention
// (avoiding rewrite/retrim churn), and restores the transcript once retention allows keeping it.
func TestPutExtensionRecordingRestoresTrimmedSameWriteWhenKept(t *testing.T) {
	e := goldenEngine(t, nil)
	days := 14
	e.RecordingDaysFunc = func() int { return days }
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	start := now.AddDate(0, 0, -100)
	id := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"

	w := extMinutesWrite(id, start, "# Same minutes")
	w.Transcript = []RecordingSegment{{Start: 0, End: 5, Text: "replayword transcript"}}
	if _, err := e.PutExtensionRecording(w, "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	if n := e.PruneRecordings(now); n != 0 {
		t.Fatalf("prune: %d", n)
	}
	if r, ok := e.Store.Recording(id); !ok || !r.Trimmed() {
		t.Fatalf("expected trimmed: ok=%v r=%+v", ok, r)
	}

	// Still past retention: replaying the exact same write stays Unchanged and keeps it trimmed.
	again, err := e.PutExtensionRecording(w, "minutes-ext", now.Add(time.Minute))
	if err != nil || !again.Unchanged || again.Revision != 1 {
		t.Fatalf("same write past retention: %+v %v", again, err)
	}
	if r, ok := e.Store.Recording(id); !ok || !r.Trimmed() {
		t.Fatalf("still trimmed past retention: ok=%v r=%+v", ok, r)
	}

	// Forever retention: replaying the exact same write restores transcript.md and clears trimmed_at.
	days = 0
	restored, err := e.PutExtensionRecording(w, "minutes-ext", now.Add(2*time.Minute))
	if err != nil || restored.Unchanged || restored.Revision != 2 {
		t.Fatalf("same write under forever retention: %+v %v", restored, err)
	}
	if n := e.PruneRecordings(now.Add(5 * time.Minute)); n != 0 {
		t.Fatalf("prune after replay restore: %d", n)
	}
	if r, ok := e.Store.Recording(id); !ok || r.Trimmed() {
		t.Fatalf("expected untrimmed after replay restore: ok=%v r=%+v", ok, r)
	}
	if raw, err := os.ReadFile(e.Store.path(KindRecording, id, "transcript.md")); err != nil || !strings.Contains(string(raw), "replayword") {
		t.Fatalf("transcript.md after replay restore: %q %v", raw, err)
	}

	// Once restored, another identical write is Unchanged again.
	idempotent, err := e.PutExtensionRecording(w, "minutes-ext", now.Add(6*time.Minute))
	if err != nil || !idempotent.Unchanged || idempotent.Revision != 2 {
		t.Fatalf("idempotent after restore: %+v %v", idempotent, err)
	}
}

// Restoring a previously trimmed recording that now falls within a lengthened finite retention
// window keeps transcript.md and segments.json across PruneRecordings.
func TestPutExtensionRecordingRestoresTrimmedWithinWindow(t *testing.T) {
	e := goldenEngine(t, nil)
	days := 14
	e.RecordingDaysFunc = func() int { return days }
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	start := now.AddDate(0, 0, -20)
	id := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"

	w := extMinutesWrite(id, start, "# Window meeting")
	w.Transcript = []RecordingSegment{{Start: 0, End: 4, Text: "beforetrim line"}}
	if _, err := e.PutExtensionRecording(w, "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	if n := e.PruneRecordings(now); n != 0 {
		t.Fatalf("initial prune: %d", n)
	}
	if r, ok := e.Store.Recording(id); !ok || !r.Trimmed() {
		t.Fatalf("expected trimmed: ok=%v r=%+v", ok, r)
	}

	// Lengthen finite retention window so start (-20d) is back inside the 30d window.
	days = 30
	w2 := extMinutesWrite(id, start, "# Window meeting v2")
	w2.Transcript = []RecordingSegment{{Start: 0, End: 5, Text: "windowrestored line"}}
	if _, err := e.PutExtensionRecording(w2, "minutes-ext", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := e.PruneRecordings(now.Add(10 * time.Minute)); n != 0 {
		t.Fatalf("prune within window: %d", n)
	}
	r, ok := e.Store.Recording(id)
	if !ok || r.Trimmed() || r.Segments != 1 || r.Chars == 0 {
		t.Fatalf("expected untrimmed within window: ok=%v r=%+v", ok, r)
	}
	for _, name := range []string{"transcript.md", "segments.json"} {
		if _, err := os.Stat(e.Store.path(KindRecording, id, name)); err != nil {
			t.Fatalf("expected %s to survive within window: %v", name, err)
		}
	}
}

// Writing a new transcript to an extension recording that is still past a finite retention window
// clears the old trimmed_at on write, and the next PruneRecordings trims it cleanly again.
func TestPutExtensionRecordingRestoresTrimmedPastRetentionStillTrims(t *testing.T) {
	e := goldenEngine(t, nil)
	e.RecordingDaysFunc = func() int { return 14 }
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	start := now.AddDate(0, 0, -100)
	id := "12121212-1212-4121-8121-121212121212"

	w := extMinutesWrite(id, start, "# Old meeting v1")
	w.Transcript = []RecordingSegment{{Start: 0, End: 4, Text: "first pass"}}
	if _, err := e.PutExtensionRecording(w, "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	if n := e.PruneRecordings(now); n != 0 {
		t.Fatalf("first prune: %d", n)
	}
	firstTrim := now.UTC().Truncate(time.Second)
	if r, ok := e.Store.Recording(id); !ok || !r.Trimmed() || !r.TrimmedAt.Equal(firstTrim) {
		t.Fatalf("after first prune: ok=%v r=%+v", ok, r)
	}

	later := now.Add(2 * time.Hour)
	w2 := extMinutesWrite(id, start, "# Old meeting v2")
	w2.Transcript = []RecordingSegment{{Start: 0, End: 6, Text: "second pass transcript"}}
	if _, err := e.PutExtensionRecording(w2, "minutes-ext", later); err != nil {
		t.Fatal(err)
	}
	if r, ok := e.Store.Recording(id); !ok || r.Trimmed() {
		t.Fatalf("expected trimmed_at cleared right after transcript write: ok=%v r=%+v", ok, r)
	}

	pruneAt := later.Add(time.Minute)
	if n := e.PruneRecordings(pruneAt); n != 0 {
		t.Fatalf("second prune deleted %d, want 0 (trimmed)", n)
	}
	r, ok := e.Store.Recording(id)
	if !ok || !r.Trimmed() || !r.TrimmedAt.Equal(pruneAt.UTC().Truncate(time.Second)) {
		t.Fatalf("expected re-trimmed at %v: ok=%v r=%+v", pruneAt, ok, r)
	}
	for _, name := range []string{"transcript.md", "segments.json"} {
		if _, err := os.Stat(e.Store.path(KindRecording, id, name)); !os.IsNotExist(err) {
			t.Fatalf("past-retention recording still has %s after prune: %v", name, err)
		}
	}
	if m, err := e.Store.ReadMinutes(id); err != nil || m.Markdown != "# Old meeting v2" {
		t.Fatalf("minutes after re-trim: %+v %v", m, err)
	}
}

// Updating only minutes (no transcript, or only whitespace segments) on a previously trimmed
// recording must preserve trimmed_at and must not recreate transcript.md or segments.json.
func TestPutExtensionRecordingMinutesOnlyKeepsTrimmedAt(t *testing.T) {
	e := goldenEngine(t, nil)
	days := 14
	e.RecordingDaysFunc = func() int { return days }
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	start := now.AddDate(0, 0, -100)
	id := "34343434-3434-4343-8343-343434343434"

	w := extMinutesWrite(id, start, "# Minutes v1")
	w.Transcript = []RecordingSegment{{Start: 0, End: 4, Text: "original transcript"}}
	if _, err := e.PutExtensionRecording(w, "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	if n := e.PruneRecordings(now); n != 0 {
		t.Fatalf("prune: %d", n)
	}
	origTrimmedAt := now.UTC().Truncate(time.Second)
	if r, ok := e.Store.Recording(id); !ok || !r.Trimmed() || !r.TrimmedAt.Equal(origTrimmedAt) {
		t.Fatalf("after prune: ok=%v r=%+v", ok, r)
	}

	// Switch to forever retention and update minutes without restoring a transcript.
	days = 0
	for i, tc := range []struct {
		name       string
		markdown   string
		transcript []RecordingSegment
	}{
		{name: "no transcript", markdown: "# Minutes v2\n\n- minutesonlyv2"},
		{name: "whitespace transcript", markdown: "# Minutes v3\n\n- minutesonlyv3", transcript: []RecordingSegment{{Start: 0, End: 2, Text: "   \t\n  "}}},
	} {
		upd := extMinutesWrite(id, start, tc.markdown)
		upd.Transcript = tc.transcript
		res, err := e.PutExtensionRecording(upd, "minutes-ext", now.Add(time.Duration(i+1)*time.Minute))
		if err != nil || res.Unchanged {
			t.Fatalf("%s: write %+v %v", tc.name, res, err)
		}
		r, ok := e.Store.Recording(id)
		if !ok || !r.Trimmed() || !r.TrimmedAt.Equal(origTrimmedAt) || r.MinutesState != MinutesReady {
			t.Fatalf("%s: trimmed_at must stay %v: ok=%v r=%+v", tc.name, origTrimmedAt, ok, r)
		}
		for _, name := range []string{"transcript.md", "segments.json"} {
			if _, err := os.Stat(e.Store.path(KindRecording, id, name)); !os.IsNotExist(err) {
				t.Fatalf("%s: %s was recreated on a trimmed recording: %v", tc.name, name, err)
			}
		}
		d, err := e.Get(KindRecording, id, 12000)
		if err != nil || len(d.Segments) != 0 || d.Recent != "" {
			t.Fatalf("%s: detail should have no transcript: segs=%d recent=%q err=%v", tc.name, len(d.Segments), d.Recent, err)
		}
		if n := e.PruneRecordings(now.Add(time.Duration(i+10) * time.Minute)); n != 0 {
			t.Fatalf("%s: prune deleted %d", tc.name, n)
		}
		if r, ok := e.Store.Recording(id); !ok || !r.Trimmed() || !r.TrimmedAt.Equal(origTrimmedAt) {
			t.Fatalf("%s: after prune trimmed_at changed: ok=%v r=%+v", tc.name, ok, r)
		}
	}
	if hits := e.Find("minutesonlyv3", 10); len(hits) != 1 || hits[0].Entry.ID != id {
		t.Fatalf("latest minutes not searchable: %+v", hits)
	}
}

// Restoring only a transcript (without minutes) on a previously trimmed recording under forever
// retention clears trimmed_at and plans minutes as pending again.
func TestPutExtensionRecordingTranscriptOnlyRestorePlansMinutesPending(t *testing.T) {
	e := goldenEngine(t, nil)
	days := 14
	e.RecordingDaysFunc = func() int { return days }
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	start := now.AddDate(0, 0, -100)
	id := "56565656-5656-4565-8565-565656565656"

	w := extMinutesWrite(id, start, "# Initial minutes")
	w.Transcript = []RecordingSegment{{Start: 0, End: 4, Text: "initial words"}}
	if _, err := e.PutExtensionRecording(w, "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	if n := e.PruneRecordings(now); n != 0 {
		t.Fatalf("prune: %d", n)
	}

	days = 0
	restoreOnly := RecordingWrite{
		ID:         recordingwire.ID(id),
		Title:      "Weekly sync",
		StartedAt:  start,
		EndedAt:    start.Add(45 * time.Minute),
		Language:   "en",
		Transcript: []RecordingSegment{{Start: 0, End: 6, Text: "transcriptonlyword restored"}},
	}
	if _, err := e.PutExtensionRecording(restoreOnly, "minutes-ext", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := e.PruneRecordings(now.Add(10 * time.Minute)); n != 0 {
		t.Fatalf("prune after transcript-only restore: %d", n)
	}
	r, ok := e.Store.Recording(id)
	if !ok || r.Trimmed() || r.MinutesState != MinutesPending || r.Segments != 1 || r.Chars == 0 {
		t.Fatalf("after transcript-only restore: ok=%v r=%+v", ok, r)
	}
	if raw, err := os.ReadFile(e.Store.path(KindRecording, id, "transcript.md")); err != nil || !strings.Contains(string(raw), "transcriptonlyword") {
		t.Fatalf("transcript.md missing after prune: %q %v", raw, err)
	}
}

func TestPutExtensionRecordingDecisionAttribution(t *testing.T) {
	e := goldenEngine(t, nil)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	const id = "55555555-5555-4555-8555-555555555555"
	w := extMinutesWrite(id, now.Add(-time.Hour), "# Supplied minutes")
	w.Minutes.Decisions = []MinutesPoint{{Text: "Ship", At: 12}}
	for i, who := range []string{"", "  Ada  ", strings.Repeat("A", 256), "  "} {
		w.Minutes.Points[0].Who = who
		w.Minutes.Decisions[0].Who = who
		res, err := e.PutExtensionRecording(w, "minutes-ext", now.Add(time.Duration(i)*time.Minute))
		if err != nil || res.Unchanged {
			t.Fatalf("write %d: %+v %v", i, res, err)
		}
		m, err := e.Store.ReadMinutes(id)
		if err != nil || !slices.Equal(m.Decisions, w.Minutes.Decisions) || len(m.Points) != 1 ||
			m.Points[0].Who != who || m.Decisions[0].Who != who || m.Markdown != w.Minutes.Markdown {
			t.Fatalf("read %d: %+v %v", i, m, err)
		}
	}
}

// Removing a referenced meeting item after checkRecordingWrite validates it and before
// PutExtensionRecording acquires recMu must return ErrBadRecording instead of panicking
// on a nil *Item dereference, and must leave any prior recording state untouched.
func TestPutExtensionRecordingConcurrentMeetingRemovalReturnsBadRecording(t *testing.T) {
	e := goldenEngine(t, nil)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, goldenZone)
	const id = "57575757-5757-4575-8575-575757575757"

	// Seed an initial event and recording so we also verify an existing recording is not corrupted.
	if err := e.Store.PutItem(&Item{Kind: KindEvent, ID: "ev-keep", Title: "Initial sync", At: now.Add(-2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	initial := extMinutesWrite(id, now.Add(-2*time.Hour), "# Initial minutes")
	initial.Meeting = &recordingwire.RecordingWriteMeeting{Kind: recordingwire.CalendarEvents, ID: recordingwire.ItemID("ev-keep")}
	if _, err := e.PutExtensionRecording(initial, "minutes-ext", now); err != nil {
		t.Fatalf("seed recording: %v", err)
	}

	// Seed a second event that will be removed between checkRecordingWrite and recMu acquisition.
	if err := e.Store.PutItem(&Item{Kind: KindEvent, ID: "ev-vanish", Title: "Vanishing sync", At: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	update := extMinutesWrite(id, now.Add(-time.Hour), "# Updated minutes")
	update.Meeting = &recordingwire.RecordingWriteMeeting{Kind: recordingwire.CalendarEvents, ID: recordingwire.ItemID("ev-vanish")}

	beforeReads := e.Store.itemFullReads.Load()
	e.Store.recMu.Lock()

	type outcome struct {
		err      error
		panicked any
	}
	done := make(chan outcome, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- outcome{panicked: p}
			}
		}()
		_, err := e.PutExtensionRecording(update, "minutes-ext", now.Add(time.Minute))
		done <- outcome{err: err}
	}()

	// Wait until checkRecordingWrite has validated ev-vanish via Store.Item and is blocked on recMu.
	for e.Store.itemFullReads.Load() == beforeReads {
		runtime.Gosched()
	}

	// Simulate concurrent item deletion (retention/forget/sync) before PutExtensionRecording enters recMu.
	if err := os.Remove(filepath.Join(e.Store.Dir, KindEvent, SafeID("ev-vanish")+".json")); err != nil {
		e.Store.recMu.Unlock()
		t.Fatalf("remove event item: %v", err)
	}
	e.Store.recMu.Unlock()

	got := <-done
	if got.panicked != nil {
		t.Fatalf("PutExtensionRecording panicked when meeting item vanished concurrently: %v", got.panicked)
	}
	if !errors.Is(got.err, ErrBadRecording) {
		t.Fatalf("PutExtensionRecording error = %v, want ErrBadRecording", got.err)
	}

	// Prior recording state and meeting link must remain intact.
	r, ok := e.Store.Recording(id)
	if !ok || r.Revision != 1 || r.Meeting == nil || r.Meeting.ID != "ev-keep" || !slices.Contains(r.Items, "events/ev-keep") {
		t.Fatalf("existing recording mutated after failed write: ok=%v r=%+v", ok, r)
	}
}
