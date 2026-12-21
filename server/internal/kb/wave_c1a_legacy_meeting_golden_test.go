package kb

// Wave C1a history-read goldens for the legacy meeting.json contract. Wave C moves the recording workflows into an
// extension but Core keeps reading old meetings. These tests freeze how a frozen, older-format
// meeting.json is tolerated and projected into detail.meta, so a cutover that re-homes the parser cannot silently
// change what history clients receive.

import (
	"encoding/json"
	"os"
	"testing"
)

// legacyMeetingJSON is an old-manager meeting.json: a room with the historical attendance inside the room block, a
// private mark, a follow-up, hub transcription and a future/unknown key that older code never wrote. The reader must
// ignore the unknown key and still decode the known shape.
const legacyMeetingJSON = `{
  "room": {"state":"ready","started":true,"machine_id":"machine-old","session_id":"session-old","attendance":"host","told":"host","told_n":1},
  "private": true,
  "followup": {"machine_id":"machine-old","session_id":"session-old"},
  "transcription": {"mode":"hub","state":"ready"},
  "speakers": {"state":"ready","people":[]},
  "legacy_future_only": {"keep":"ignored by this build"}
}`

func writeLegacyMeeting(t *testing.T, id, raw string) *Store {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(st.path(KindRecording, id), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.path(KindRecording, id, meetingFile), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return st
}

// The old document decodes: known fields survive, unknown keys are dropped by encoding/json rather than failing.
func TestWaveC1aLegacyMeetingJSONReadToleratesOldShape(t *testing.T) {
	st := writeLegacyMeeting(t, "rec-legacy-1", legacyMeetingJSON)
	m, err := st.readMeeting("rec-legacy-1")
	if err != nil {
		t.Fatalf("read old meeting.json: %v", err)
	}
	if m == nil {
		t.Fatal("meeting nil")
	}
	if m.Room == nil || m.Room.State != RoomReady || m.Room.MachineID != "machine-old" || m.Room.Attendance != "host" {
		t.Fatalf("room not decoded from the legacy block: %+v", m.Room)
	}
	if m.Private == nil || !*m.Private {
		t.Fatalf("private not decoded: %+v", m.Private)
	}
	if m.Followup == nil || m.Followup.SessionID != "session-old" {
		t.Fatalf("followup not decoded: %+v", m.Followup)
	}
	if m.Transcription == nil || m.Transcription.Mode != "hub" {
		t.Fatalf("transcription not decoded: %+v", m.Transcription)
	}
	if m.Speakers == nil || m.Speakers.State != "ready" {
		t.Fatalf("speakers not decoded from legacy shape: %+v", m.Speakers)
	}
}

// metaWithMeeting is the wire projection detail.meta carries. For a room it replaces the legacy meta attendance /
// attending_session with the room view and re-adds the room attendance only while the record is not trimmed. This is
// the exact golden for an untrimmed legacy room record.
func TestWaveC1aLegacyRoomMetaProjectionGolden(t *testing.T) {
	st := writeLegacyMeeting(t, "rec-legacy-2", legacyMeetingJSON)
	m, err := st.readMeeting("rec-legacy-2")
	if err != nil {
		t.Fatal(err)
	}
	// meta.json as an old manager wrote it: it carries the deprecated attending_session and its own attendance.
	meta := []byte(`{"id":"rec-legacy-2","name":"Legacy room","attending_session":"stale-session","attendance":"listener","kind":"meeting"}`)
	out := metaWithMeeting(meta, m)

	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("projected meta is not JSON: %v\n%s", err, out)
	}
	if _, ok := got["attending_session"]; ok {
		t.Fatalf("legacy attending_session must be removed for a room: %s", out)
	}
	if got["attendance"] != "host" {
		t.Fatalf("room attendance should win and be re-added for an untrimmed record: %s", out)
	}
	room, ok := got["room"].(map[string]any)
	if !ok {
		t.Fatalf("room view missing: %s", out)
	}
	if room["state"] != "ready" || room["machine_id"] != "machine-old" || room["session_id"] != "session-old" {
		t.Fatalf("room view projected wrong: %v", room)
	}
	if _, leaked := room["attendance"]; leaked {
		t.Fatalf("the internal attendance must not be inside room view: %v", room)
	}
	if got["private"] != true {
		t.Fatalf("private projection wrong: %s", out)
	}
	if got["kind"] != "meeting" || got["name"] != "Legacy room" {
		t.Fatalf("original meta fields must survive: %s", out)
	}

	// Exact byte golden: encoding/json sorts map keys. This freezes the external shape Wave C must preserve when the
	// parser and read side move into the extension/Core split. The deprecated attending_session and the meta's stale
	// attendance are gone; the room's own attendance is re-added at top level; transcription gaps normalize to [].
	const want = `{"attendance":"host","followup":{"machine_id":"machine-old","session_id":"session-old"},"id":"rec-legacy-2","kind":"meeting","name":"Legacy room","private":true,"room":{"state":"ready","machine_id":"machine-old","session_id":"session-old"},"transcription":{"mode":"hub","state":"ready","gaps":[]}}`
	if string(out) != want {
		t.Fatalf("legacy room meta projection bytes changed:\n got: %s\nwant: %s", out, want)
	}
}

// A trimmed room record (trimmed_at is JSON null in meta is the pre-trim marker; a set timestamp means trimmed) must
// drop the re-added attendance but keep the room view and the rest of the meta.
func TestWaveC1aTrimmedRoomMetaDropsAttendanceButKeepsRoom(t *testing.T) {
	st := writeLegacyMeeting(t, "rec-legacy-3", legacyMeetingJSON)
	m, err := st.readMeeting("rec-legacy-3")
	if err != nil {
		t.Fatal(err)
	}
	meta := []byte(`{"id":"rec-legacy-3","trimmed_at":"2026-12-01T00:00:00Z","attendance":"listener"}`)
	out := metaWithMeeting(meta, m)
	var got map[string]any
	_ = json.Unmarshal(out, &got)
	if _, ok := got["attendance"]; ok {
		t.Fatalf("a trimmed room must not re-add attendance: %s", out)
	}
	if got["room"] == nil || got["trimmed_at"] == nil {
		t.Fatalf("room and trimmed_at must survive: %s", out)
	}
}

// Missing meeting.json is the normal Core-only state and reads as nil without error; corrupt JSON is a hard error so a
// damaged history file is visible rather than silently treated as absent.
func TestWaveC1aMeetingReadMissingAndCorrupt(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if m, err := st.readMeeting("rec-absent"); err != nil || m != nil {
		t.Fatalf("missing meeting: m=%v err=%v, want nil/nil", m, err)
	}
	bad := writeLegacyMeeting(t, "rec-corrupt", `{not json`)
	if _, err := bad.readMeeting("rec-corrupt"); err == nil {
		t.Fatal("corrupt meeting.json must return an error")
	}
}
