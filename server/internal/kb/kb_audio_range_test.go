package kb

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

const audioRangeTestID = "11111111-1111-4111-8111-111111111111"

func newAudioRangeTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	// A recording meta.json is the marker that the directory is a live recording
	// the range primitive may create chunks in (the same file trim writes).
	recDir := st.path(KindRecording, audioRangeTestID)
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, "meta.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return st
}

// audioPCM builds n whole samples whose value is the global sample index, so a
// byte compares uniquely identify every sample and its offset.
func audioPCM(from, n int64) []byte {
	b := make([]byte, n*2)
	for i := int64(0); i < n; i++ {
		binary.LittleEndian.PutUint16(b[i*2:], uint16(from+i))
	}
	return b
}

func checkAudioPCM(t *testing.T, got []byte, from, n int64) {
	t.Helper()
	if int64(len(got)) != n*2 {
		t.Fatalf("PCM length = %d bytes, want %d", len(got), n*2)
	}
	for i := int64(0); i < n; i++ {
		want := uint16(from + i)
		if v := binary.LittleEndian.Uint16(got[i*2:]); v != want {
			t.Fatalf("sample %d = %d, want %d", from+i, v, want)
		}
	}
}

func audioIndexOnDisk(t *testing.T, st *Store) audioRangeIndex {
	t.Helper()
	raw, err := os.ReadFile(st.audioRangePath(audioRangeTestID, audioRangeIndexFile))
	if err != nil {
		t.Fatalf("read index.json: %v", err)
	}
	var idx audioRangeIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		t.Fatalf("unmarshal index.json: %v\n%s", err, raw)
	}
	return idx
}

// TestAudioRangeAppendSyncReadRoundTrip covers frame append, durable sync, the
// exact chunk/index layout and byte-exact bounded reads.
func TestAudioRangeAppendSyncReadRoundTrip(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID

	// Two frames at one offset: the second lands in the same chunk.
	if _, err := st.AudioAppend(id, 0, audioPCM(0, 60)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AudioAppend(id, 60, audioPCM(60, 40)); err != nil {
		t.Fatal(err)
	}
	// Append is not durable until Sync; the in-memory state already sees it.
	state, err := st.AudioState(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Spans()) != 1 || state.Spans()[0] != [2]int64{0, 100} || state.ConfirmedTo() != 0 {
		t.Fatalf("state before sync = %+v, want held bytes but no confirmation", state)
	}
	if state.Final() || len(state.Gaps()) != 0 {
		t.Fatalf("state before sync = %+v, want no gaps and not final", state)
	}

	state, err = st.AudioSync(id)
	if err != nil {
		t.Fatal(err)
	}
	if state.ConfirmedTo() != 100 || len(state.Spans()) != 1 {
		t.Fatalf("sync state = %+v", state)
	}

	// The chunk file is exactly the PCM bytes named by its first sample.
	raw, err := os.ReadFile(filepath.Join(st.audioRangeDir(id), "0.pcm"))
	if err != nil {
		t.Fatal(err)
	}
	checkAudioPCM(t, raw, 0, 100)

	idx := audioIndexOnDisk(t, st)
	if idx.Rate != recordingwire.AudioRate {
		t.Fatalf("index rate = %d, want %d", idx.Rate, recordingwire.AudioRate)
	}
	if len(idx.Chunks) != 1 || idx.Chunks[0].From != 0 || idx.Chunks[0].N != 100 {
		t.Fatalf("index chunks = %+v", idx.Chunks)
	}
	if len(idx.Spans) != 1 || idx.Spans[0] != [2]float64{0, 100.0 / 16000.0} {
		t.Fatalf("index spans = %+v", idx.Spans)
	}

	read, err := st.AudioReadRange(id, 0, 400)
	if err != nil {
		t.Fatal(err)
	}
	if read.EOF() || read.Next() != 100 || read.From() != 0 {
		t.Fatalf("read meta = %+v", read)
	}
	checkAudioPCM(t, read.PCM(), 0, 100)

	// A bounded read in the middle returns exactly the requested slice.
	read, err = st.AudioReadRange(id, 30, 20)
	if err != nil {
		t.Fatal(err)
	}
	if read.Next() != 40 || len(read.PCM()) != 20 {
		t.Fatalf("middle read = %+v", read)
	}
	checkAudioPCM(t, read.PCM(), 30, 10)

	// Past the end is EOF with no bytes.
	read, err = st.AudioReadRange(id, 500, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !read.EOF() || read.Next() != 500 || len(read.PCM()) != 0 {
		t.Fatalf("past-end read = %+v", read)
	}
}

// TestAudioRangeGapsAndPutRange verifies gap creation, gap-only backfill and
// that PutRange never overwrites bytes the chunks already hold.
func TestAudioRangeGapsAndPutRange(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID

	mustPut := func(from, n int64) {
		t.Helper()
		if _, err := st.AudioPutRange(id, from, audioPCM(from, n)); err != nil {
			t.Fatalf("PutRange(%d,%d): %v", from, n, err)
		}
	}
	mustPut(0, 100)
	mustPut(200, 100)

	state, err := st.AudioState(id)
	if err != nil {
		t.Fatal(err)
	}
	wantSpans := [][2]int64{{0, 100}, {200, 300}}
	if !bytes.Equal(mustJSON(state.Spans()), mustJSON(wantSpans)) {
		t.Fatalf("spans = %v, want %v", state.Spans(), wantSpans)
	}
	wantGaps := [][2]int64{{100, 200}}
	if !bytes.Equal(mustJSON(state.Gaps()), mustJSON(wantGaps)) {
		t.Fatalf("gaps = %v, want %v", state.Gaps(), wantGaps)
	}
	if state.ConfirmedTo() != 300 {
		t.Fatalf("confirmed_to = %d, want 300", state.ConfirmedTo())
	}

	// A read crossing the hole stops at the hole and reports the next sample.
	read, err := st.AudioReadRange(id, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if read.Next() != 100 || len(read.PCM()) != 200 {
		t.Fatalf("read across gap = from %d next %d bytes %d", read.From(), read.Next(), len(read.PCM()))
	}
	checkAudioPCM(t, read.PCM(), 0, 100)

	// Read starting inside the hole: empty, not EOF because audio follows.
	read, err = st.AudioReadRange(id, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(read.PCM()) != 0 || read.Next() != 100 || read.EOF() {
		t.Fatalf("hole read = %+v", read)
	}

	// Backfill the gap with distinct bytes.
	mustPut(100, 100)
	state, err = st.AudioState(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Gaps()) != 0 || len(state.Spans()) != 1 || state.Spans()[0] != [2]int64{0, 300} {
		t.Fatalf("after backfill state = %+v", state)
	}

	// The full range is now byte-exact and the gap fill landed in the 0.pcm
	// chunk that ends at 100 (one contiguous file, no 100.pcm).
	read, err = st.AudioReadRange(id, 0, 600)
	if err != nil {
		t.Fatal(err)
	}
	checkAudioPCM(t, read.PCM(), 0, 300)
	if _, err := os.Stat(filepath.Join(st.audioRangeDir(id), "100.pcm")); !os.IsNotExist(err) {
		t.Fatalf("gap fill must extend 0.pcm, 100.pcm exists: %v", err)
	}

	// Re-Putting a covering range with different bytes writes nothing: held
	// bytes keep their original sample values.
	overwrite := make([]byte, 600)
	for i := range overwrite {
		overwrite[i] = 0xFF
	}
	if _, err := st.AudioPutRange(id, 0, overwrite); err != nil {
		t.Fatal(err)
	}
	read, err = st.AudioReadRange(id, 0, 600)
	if err != nil {
		t.Fatal(err)
	}
	checkAudioPCM(t, read.PCM(), 0, 300)
}

// TestAudioRangeChunkBoundaryAndRestart forces short chunks, then reopens the
// store and rebuilds spans/gaps from the chunk file names and sizes.
func TestAudioRangeChunkBoundaryAndRestart(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID

	oldMost := audioRangeChunkMost
	audioRangeChunkMost = 30
	t.Cleanup(func() { audioRangeChunkMost = oldMost })

	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 100)); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(st.audioRangeDir(id))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".pcm") {
			names = append(names, e.Name())
		}
	}
	wantNames := []string{"0.pcm", "30.pcm", "60.pcm", "90.pcm"}
	if !bytes.Equal(mustJSON(names), mustJSON(wantNames)) {
		t.Fatalf("chunk files = %v, want %v", names, wantNames)
	}

	// A crash-cut odd tail is truncated to whole samples on load.
	chunk := filepath.Join(st.audioRangeDir(id), "90.pcm")
	if err := os.WriteFile(chunk, append(audioPCM(90, 10), 0x00), 0o600); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	state, err := reopened.AudioState(id)
	if err != nil {
		t.Fatal(err)
	}
	if state.ConfirmedTo() != 100 || len(state.Spans()) != 1 || state.Spans()[0] != [2]int64{0, 100} {
		t.Fatalf("rebuilt state = %+v", state)
	}
	info, err := os.Stat(chunk)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size()%2 != 0 || info.Size() != 20 {
		t.Fatalf("odd tail not repaired: size %d", info.Size())
	}
	read, err := reopened.AudioReadRange(id, 90, 20)
	if err != nil {
		t.Fatal(err)
	}
	checkAudioPCM(t, read.PCM(), 90, 10) // the repaired 90.pcm holds samples 90..99

	// An old-writer layout (hand-written index.json in the documented shape) is
	// read identically: chunks are the truth, the index is a tool document.
	oldID := "22222222-2222-4222-8222-222222222222"
	oldDir := reopened.path(KindRecording, oldID, photosDir, recordingwire.DirAudio)
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reopened.path(KindRecording, oldID, "meta.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "0.pcm"), audioPCM(0, 80), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "160.pcm"), audioPCM(160, 40), 0o600); err != nil {
		t.Fatal(err)
	}
	oldIndex := `{
  "rate": 16000,
  "spans": [[0, 0.005], [0.01, 0.0125]],
  "chunks": [{"from": 0, "samples": 80}, {"from": 160, "samples": 40}]
}
`
	if err := os.WriteFile(filepath.Join(oldDir, "index.json"), []byte(oldIndex), 0o600); err != nil {
		t.Fatal(err)
	}
	oldState, err := reopened.AudioState(oldID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustJSON(oldState.Spans()), mustJSON([][2]int64{{0, 80}, {160, 200}})) {
		t.Fatalf("old layout spans = %v", oldState.Spans())
	}
	if !bytes.Equal(mustJSON(oldState.Gaps()), mustJSON([][2]int64{{80, 160}})) {
		t.Fatalf("old layout gaps = %v", oldState.Gaps())
	}
	oldRead, err := reopened.AudioReadRange(oldID, 160, 80)
	if err != nil {
		t.Fatal(err)
	}
	checkAudioPCM(t, oldRead.PCM(), 160, 40)
}

// TestAudioRangeValidation exercises every input bound and sentinel mapping.
func TestAudioRangeValidation(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID

	if _, err := st.AudioAppend(id, -1, nil); !errors.Is(err, ErrAudioRangeOffset) {
		t.Fatalf("negative offset: %v", err)
	}
	if _, err := st.AudioAppend(id, 0, []byte{0}); !errors.Is(err, recordingwire.ErrBadAudio) {
		t.Fatalf("odd PCM: %v", err)
	}
	if _, err := st.AudioAppend(id, 0, make([]byte, audioRangeFrameMost+2)); !errors.Is(err, ErrAudioRangeFrameLarge) {
		t.Fatalf("frame too large: %v", err)
	}
	if _, err := st.AudioPutRange(id, 0, make([]byte, audioRangePutMost+2)); !errors.Is(err, ErrAudioRangePutLarge) {
		t.Fatalf("put too large: %v", err)
	}
	if _, err := st.AudioReadRange(id, 0, 0); !errors.Is(err, ErrAudioRangeReadLimit) {
		t.Fatalf("zero read limit: %v", err)
	}
	if _, err := st.AudioReadRange(id, -2, 10); !errors.Is(err, ErrAudioRangeOffset) {
		t.Fatalf("negative read offset: %v", err)
	}
	most := audioRangeMaxSamples
	if _, err := st.AudioAppend(id, most-1, audioPCM(most-1, 2)); !errors.Is(err, recordingwire.ErrAudioFull) {
		t.Fatalf("past MaxAudioSeconds: %v", err)
	}
}

// TestAudioRangeSyncFaultInjection proves a failed PCM or directory sync is a
// real failure (no false confirmation) and that retrying after the fault
// clears durably succeeds.
func TestAudioRangeSyncFaultInjection(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID

	pcmFault := errors.New("injected pcm sync fault")
	st.audioRangeSyncPCM = func(*os.File) error { return pcmFault }
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 50)); !errors.Is(err, pcmFault) {
		t.Fatalf("PutRange with PCM sync fault: %v, want %v", err, pcmFault)
	}
	if _, err := os.Stat(st.audioRangePath(id, audioRangeIndexFile)); !os.IsNotExist(err) {
		t.Fatalf("index.json must not be confirmed after a failed PCM sync: %v", err)
	}

	// Clear the fault: the same open chunk is synced and the index lands.
	st.audioRangeSyncPCM = nil
	state, err := st.AudioSync(id)
	if err != nil {
		t.Fatalf("retry Sync after PCM fault: %v", err)
	}
	if state.ConfirmedTo() != 50 {
		t.Fatalf("state after retry = %+v", state)
	}
	checkAudioPCM(t, mustReadRange(t, st, id, 0, 100), 0, 50)

	// A directory sync failure on a freshly created chunk propagates too.
	dirFault := errors.New("injected dir sync fault")
	st.audioRangeSyncDir = func(string) error { return dirFault }
	if _, err := st.AudioAppend(id, 100, audioPCM(100, 20)); err != nil {
		t.Fatal(err)
	}
	beforeDirFailure, err := st.AudioState(id)
	if err != nil {
		t.Fatal(err)
	}
	if beforeDirFailure.ConfirmedTo() != 50 {
		t.Fatalf("unsynced append advanced confirmation: %+v", beforeDirFailure)
	}
	if failed, err := st.AudioSync(id); !errors.Is(err, dirFault) || failed.ConfirmedTo() != 50 {
		t.Fatalf("Sync with dir fault: state=%+v err=%v, want confirmed_to=50 and %v", failed, err, dirFault)
	}
	st.audioRangeSyncDir = nil
	synced, err := st.AudioSync(id)
	if err != nil {
		t.Fatalf("retry Sync after dir fault: %v", err)
	}
	if synced.ConfirmedTo() != 120 {
		t.Fatalf("retry Sync confirmed_to = %d, want 120", synced.ConfirmedTo())
	}
	checkAudioPCM(t, mustReadRange(t, st, id, 0, 100), 0, 50)
	checkAudioPCM(t, mustReadRange(t, st, id, 100, 40), 100, 20)
}

func mustReadRange(t *testing.T, st *Store, id string, from, bytes int64) []byte {
	t.Helper()
	r, err := st.AudioReadRange(id, from, bytes)
	if err != nil {
		t.Fatal(err)
	}
	return r.PCM()
}

// TestAudioRangeFinalBlocksWritesKeepsReads verifies MarkFinal is a write gate
// but never blocks final playback.
func TestAudioRangeFinalBlocksWritesKeepsReads(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
		t.Fatal(err)
	}
	if err := st.AudioMarkFinal(id); err != nil {
		t.Fatal(err)
	}
	if err := st.AudioMarkFinal(id); err != nil { // idempotent
		t.Fatal(err)
	}
	if _, err := st.AudioAppend(id, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
		t.Fatalf("append after final: %v", err)
	}
	if _, err := st.AudioPutRange(id, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
		t.Fatalf("put after final: %v", err)
	}
	state, err := st.AudioState(id)
	if err != nil || !state.Final() {
		t.Fatalf("state after final = %+v err=%v", state, err)
	}
	read, err := st.AudioReadRange(id, 0, 80)
	if err != nil {
		t.Fatalf("read after final: %v", err)
	}
	checkAudioPCM(t, read.PCM(), 0, 40)
}

// TestAudioRangeDelete drops state and never lets a later write resurrect the
// directory.
func TestAudioRangeDelete(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
		t.Fatal(err)
	}
	if err := st.AudioDelete(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(st.audioRangeDir(id)); !os.IsNotExist(err) {
		t.Fatalf("audio dir left after delete: %v", err)
	}
	if _, err := st.AudioAppend(id, 0, audioPCM(0, 10)); !errors.Is(err, ErrAudioRangeDeleted) {
		t.Fatalf("append after delete: %v", err)
	}
	if _, err := st.AudioReadRange(id, 0, 20); !errors.Is(err, ErrAudioRangeDeleted) {
		t.Fatalf("read after delete: %v", err)
	}
	if _, err := st.AudioState(id); !errors.Is(err, ErrAudioRangeDeleted) {
		t.Fatalf("state after delete: %v", err)
	}
	if _, err := os.Stat(st.audioRangeDir(id)); !os.IsNotExist(err) {
		t.Fatalf("write resurrected the audio dir: %v", err)
	}
}

// TestAudioRangeDayExpiryBlocksWrites exercises the real expireDayAudio path:
// an expired day window removes chunks and marks the range final/dropped.
func TestAudioRangeDayExpiryBlocksWrites(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := recordingwire.ID(audioRangeTestID)
	if _, err := st.AudioPutRange(string(id), 0, audioPCM(0, 40)); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(st.dayAudioDir(id), recordingwire.DayAudioDeadlineFile)
	if err := os.WriteFile(marker, []byte(time.Now().Add(-time.Hour).Format(time.RFC3339Nano)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.expireDayAudio(id, time.Now()); err != nil {
		t.Fatalf("expireDayAudio: %v", err)
	}
	if _, err := st.AudioAppend(string(id), 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
		t.Fatalf("append after day expiry: %v", err)
	}
	if _, err := st.AudioReadRange(string(id), 0, 80); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
		t.Fatalf("read after day expiry: %v", err)
	}
	if _, err := os.Stat(filepath.Join(st.audioRangeDir(string(id)), "0.pcm")); !os.IsNotExist(err) {
		t.Fatalf("chunk survived expiry: %v", err)
	}

	// A future deadline is not expired and keeps writes working.
	id2 := "33333333-3333-4333-8333-333333333333"
	st2 := newAudioRangeTestStore(t)
	// newAudioRangeTestStore only made the fixed id; make id2's meta too.
	if err := os.MkdirAll(st2.path(KindRecording, id2), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st2.path(KindRecording, id2, "meta.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st2.AudioPutRange(id2, 0, audioPCM(0, 10)); err != nil {
		t.Fatal(err)
	}
	marker2 := filepath.Join(st2.dayAudioDir(recordingwire.ID(id2)), recordingwire.DayAudioDeadlineFile)
	if err := os.WriteFile(marker2, []byte(time.Now().Add(time.Hour).Format(time.RFC3339Nano)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st2.expireDayAudio(recordingwire.ID(id2), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := st2.AudioAppend(id2, 10, audioPCM(10, 5)); err != nil {
		t.Fatalf("write before deadline rejected: %v", err)
	}
}

// TestAudioRangeDeleteRecordingIntegration runs the Engine delete path and
// proves the range is dropped with the recording.
func TestAudioRangeDeleteRecordingIntegration(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 30)); err != nil {
		t.Fatal(err)
	}
	r := &Recording{ID: recordingwire.ID(id), Name: "audio range delete"}
	if err := st.putEntity(KindRecording, id, r, &r.Tagging, false); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	if ok, err := e.DeleteRecording(id, time.Now()); !ok || err != nil {
		t.Fatalf("DeleteRecording = %v, %v", ok, err)
	}
	if _, err := st.AudioAppend(id, 30, audioPCM(30, 5)); !errors.Is(err, recordingwire.ErrRecordingDeleted) {
		t.Fatalf("append after DeleteRecording: %v", err)
	}
	if _, err := os.Stat(st.path(KindRecording, id)); !os.IsNotExist(err) {
		t.Fatalf("recording directory survived delete: %v", err)
	}
}

// TestAudioRangeTrimIntegration runs trimRecording and proves the range is
// dropped with ErrTranscriptExpired and writes are refused.
func TestAudioRangeTrimIntegration(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 30)); err != nil {
		t.Fatal(err)
	}
	r := &Recording{ID: recordingwire.ID(id)}
	if _, _, _, err := st.trimRecording(r, time.Now()); err != nil {
		t.Fatalf("trimRecording: %v", err)
	}
	if _, err := st.AudioAppend(id, 30, audioPCM(30, 5)); !errors.Is(err, recordingwire.ErrTranscriptExpired) {
		t.Fatalf("append after trim: %v", err)
	}
}

// TestAudioRangeConcurrentWritesAndDelete hammers append/sync from many
// goroutines while delete runs concurrently. Under -race this must be clean,
// and after delete returns no write may resurrect the directory.
func TestAudioRangeConcurrentWritesAndDelete(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID

	const writers = 8
	var wg sync.WaitGroup
	start := make(chan struct{})
	for g := 0; g < writers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			<-start
			base := int64(g * 10000)
			for i := 0; i < 30; i++ {
				from := base + int64(i*10)
				if _, err := st.AudioAppend(id, from, audioPCM(from, 10)); err != nil {
					return // deleted/expired: expected
				}
				if _, err := st.AudioSync(id); err != nil {
					return
				}
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		_ = st.AudioDelete(id)
	}()
	close(start)
	wg.Wait()

	if err := st.AudioDelete(id); err != nil { // idempotent second delete
		t.Fatal(err)
	}
	if _, err := os.Stat(st.audioRangeDir(id)); !os.IsNotExist(err) {
		t.Fatalf("audio dir exists after concurrent delete: %v", err)
	}
	if _, err := st.AudioAppend(id, 0, audioPCM(0, 1)); !errors.Is(err, ErrAudioRangeDeleted) {
		t.Fatalf("post-delete append err = %v, want deleted", err)
	}
	if _, err := os.Stat(st.audioRangeDir(id)); !os.IsNotExist(err) {
		t.Fatalf("post-delete write resurrected audio dir: %v", err)
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// newAudioRangeTestStoreFor creates a store with a meta.json for an arbitrary id.
func newAudioRangeTestStoreFor(t *testing.T, id string) *Store {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	recDir := st.path(KindRecording, id)
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, "meta.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return st
}

func audioChunkBytes(t *testing.T, st *Store, id string, from int64) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(st.audioRangeDir(id), recordingwire.AudioChunkName(from)))
	if err != nil {
		t.Fatalf("read chunk %d: %v", from, err)
	}
	return raw
}

// TestAudioRangeDeleteReadOnlyStore is P1-1: AudioDelete on an OpenReadOnly
// store returns ErrReadOnly before touching the directory or PCM.
func TestAudioRangeDeleteReadOnlyStore(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
		t.Fatal(err)
	}
	chunk := filepath.Join(st.audioRangeDir(id), recordingwire.AudioChunkName(0))
	before, err := os.ReadFile(chunk)
	if err != nil {
		t.Fatal(err)
	}

	ro, err := OpenReadOnly(st.Dir)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	if !ro.ReadOnly() {
		t.Fatal("OpenReadOnly store must report read-only")
	}
	if err := ro.AudioDelete(id); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("AudioDelete on read-only store = %v, want ErrReadOnly", err)
	}
	info, err := os.Stat(st.audioRangeDir(id))
	if err != nil || !info.IsDir() {
		t.Fatalf("audio directory must survive a refused delete: %v", err)
	}
	after, err := os.ReadFile(chunk)
	if err != nil {
		t.Fatalf("PCM must survive a refused delete: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("PCM bytes changed after a refused read-only delete")
	}
}

// TestAudioRangePersistentFinalStateRestart is P1-2: the old writer's
// authoritative terminal state in meeting.json (or the durable MarkFinal
// mark) keeps writes refused after a full NewStore reopen, while pre-final
// audio stays readable when AudioGoneAt is unset.
func TestAudioRangePersistentFinalStateRestart(t *testing.T) {
	cases := []struct {
		name    string
		meeting string
	}{
		{"final_from", `{"transcription":{"mode":"hub","state":"finishing","final_from":"2026-12-20T10:00:00Z"}}`},
		{"done", `{"transcription":{"mode":"hub","state":"final","final_at":"2026-12-20T10:05:00Z"}}`},
		{"audio_gone_at", `{"transcription":{"mode":"hub","state":"final","audio_gone_at":"2026-12-20T11:00:00Z"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newAudioRangeTestStore(t)
			id := audioRangeTestID
			if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
				t.Fatal(err)
			}
			chunk := filepath.Join(st.audioRangeDir(id), recordingwire.AudioChunkName(0))
			before, err := os.ReadFile(chunk)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(st.path(KindRecording, id, meetingFile), []byte(tc.meeting), 0o600); err != nil {
				t.Fatal(err)
			}

			reopened, err := NewStore(st.Dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reopened.AudioAppend(id, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
				t.Fatalf("Append after persistent %s = %v, want ErrTranscriptionFinal", tc.name, err)
			}
			if _, err := reopened.AudioPutRange(id, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
				t.Fatalf("PutRange after persistent %s = %v, want ErrTranscriptionFinal", tc.name, err)
			}
			after, err := os.ReadFile(chunk)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("chunk bytes modified by rejected writes under %s", tc.name)
			}

			// FinalFrom/Done without AudioGoneAt retain pre-final audio reads.
			if tc.name == "audio_gone_at" {
				return
			}
			read, err := reopened.AudioReadRange(id, 0, 80)
			if err != nil {
				t.Fatalf("read after final: %v", err)
			}
			checkAudioPCM(t, read.PCM(), 0, 40)
		})
	}

	// AudioMarkFinal persists its own lock and survives reopen too.
	t.Run("mark_final_persisted", func(t *testing.T) {
		st := newAudioRangeTestStore(t)
		id := audioRangeTestID
		if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
			t.Fatal(err)
		}
		if err := st.AudioMarkFinal(id); err != nil {
			t.Fatal(err)
		}
		reopened, err := NewStore(st.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reopened.AudioAppend(id, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
			t.Fatalf("Append after reopened MarkFinal = %v, want ErrTranscriptionFinal", err)
		}
		if _, err := reopened.AudioPutRange(id, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
			t.Fatalf("PutRange after reopened MarkFinal = %v, want ErrTranscriptionFinal", err)
		}
		read, err := reopened.AudioReadRange(id, 0, 80)
		if err != nil {
			t.Fatal(err)
		}
		checkAudioPCM(t, read.PCM(), 0, 40)
	})
}

// TestAudioRangeFailedChunkCloseKeepsPending is P2-3: a PCM sync failure while
// closing a chunk records that chunk as pending. AudioSync keeps failing while
// the fault persists and only confirms index.json after the old chunk is really
// reopened and re-synced once the fault clears.
func TestAudioRangeFailedChunkCloseKeepsPending(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID

	oldMost := audioRangeChunkMost
	audioRangeChunkMost = 10
	t.Cleanup(func() { audioRangeChunkMost = oldMost })

	pcmFault := errors.New("injected chunk-close sync fault")
	fail := true
	var syncs []string
	st.audioRangeSyncPCM = func(f *os.File) error {
		name := filepath.Base(f.Name())
		syncs = append(syncs, name)
		if fail {
			return pcmFault
		}
		return f.Sync()
	}

	// 25 samples cross the 10-sample chunk boundary: switching to chunk 10
	// closes chunk 0 and its injected sync failure aborts the write.
	if _, err := st.AudioAppend(id, 0, audioPCM(0, 25)); !errors.Is(err, pcmFault) {
		t.Fatalf("boundary append = %v, want %v", err, pcmFault)
	}
	if _, err := os.Stat(st.audioRangePath(id, audioRangeIndexFile)); !os.IsNotExist(err) {
		t.Fatalf("index.json must not be confirmed after a failed chunk close: %v", err)
	}

	// Retry while the fault is still active: reopening chunk 0 fails again.
	if _, err := st.AudioSync(id); !errors.Is(err, pcmFault) {
		t.Fatalf("AudioSync with fault active = %v, want %v", err, pcmFault)
	}
	if _, err := os.Stat(st.audioRangePath(id, audioRangeIndexFile)); !os.IsNotExist(err) {
		t.Fatalf("index.json confirmed despite an unresolved pending chunk: %v", err)
	}
	beforeClear := len(syncs)

	// Clear the fault: the pending old chunk is reopened and truly re-synced.
	fail = false
	if _, err := st.AudioSync(id); err != nil {
		t.Fatalf("AudioSync after fault cleared: %v", err)
	}
	reSyncedOld := false
	for _, name := range syncs[beforeClear:] {
		if name == recordingwire.AudioChunkName(0) {
			reSyncedOld = true
		}
	}
	if !reSyncedOld {
		t.Fatalf("retry did not re-sync the old chunk 0; sync calls: %v", syncs)
	}
	if _, err := os.Stat(st.audioRangePath(id, audioRangeIndexFile)); err != nil {
		t.Fatalf("index.json missing after successful recovery: %v", err)
	}
	read, err := st.AudioReadRange(id, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	checkAudioPCM(t, read.PCM(), 0, 10)
}

// TestAudioRangeExpiredDayDeadlineRealTime is P2-4: an expired day.until whose
// expiry pass has not run still refuses writes and hides the audio on read and
// state, without waiting for the background cleanup window.
func TestAudioRangeExpiredDayDeadlineRealTime(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
		t.Fatal(err)
	}
	chunk := filepath.Join(st.audioRangeDir(id), recordingwire.AudioChunkName(0))
	before, err := os.ReadFile(chunk)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(st.dayAudioDir(recordingwire.ID(id)), recordingwire.DayAudioDeadlineFile)
	expired := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(marker, []byte(expired), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := st.AudioAppend(id, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
		t.Fatalf("Append past day deadline = %v, want ErrTranscriptionFinal", err)
	}
	if _, err := st.AudioPutRange(id, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
		t.Fatalf("PutRange past day deadline = %v, want ErrTranscriptionFinal", err)
	}
	after, err := os.ReadFile(chunk)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("chunk modified by writes rejected past the day deadline")
	}

	read, err := st.AudioReadRange(id, 0, 80)
	if err != nil {
		t.Fatalf("read past deadline: %v", err)
	}
	if len(read.PCM()) != 0 || !read.EOF() || read.Next() != 0 {
		t.Fatalf("expired day audio must be hidden as empty EOF, got %+v", read)
	}
	state, err := st.AudioState(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Spans()) != 0 || state.ConfirmedTo() != 0 {
		t.Fatalf("state must hide expired day audio, got %+v", state)
	}

	// A closed marker is expired too.
	closedStore := newAudioRangeTestStoreFor(t, "55555555-5555-4555-8555-555555555555")
	cid := "55555555-5555-4555-8555-555555555555"
	if _, err := closedStore.AudioPutRange(cid, 0, audioPCM(0, 10)); err != nil {
		t.Fatal(err)
	}
	closedMarker := filepath.Join(closedStore.dayAudioDir(recordingwire.ID(cid)), recordingwire.DayAudioDeadlineFile)
	if err := os.WriteFile(closedMarker, []byte("closed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := closedStore.AudioAppend(cid, 10, audioPCM(10, 5)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
		t.Fatalf("append after closed marker = %v, want final", err)
	}
}

// TestAudioRangeTombstoneAndTrimBeforeExistingChunkWrite is P2-5: the
// tombstone and trimmed_at checks run before every write, including a write
// extending a chunk file that already exists (a crash-residue old chunk).
func TestAudioRangeTombstoneAndTrimBeforeExistingChunkWrite(t *testing.T) {
	// Tombstone with an existing chunk.
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
		t.Fatal(err)
	}
	chunk := filepath.Join(st.audioRangeDir(id), recordingwire.AudioChunkName(0))
	before, err := os.ReadFile(chunk)
	if err != nil {
		t.Fatal(err)
	}
	tombstones := map[string]time.Time{id: time.Now().UTC()}
	raw, _ := json.Marshal(tombstones)
	if err := os.WriteFile(st.tombstonesPath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AudioAppend(id, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrRecordingDeleted) {
		t.Fatalf("Append to tombstoned existing chunk = %v, want ErrRecordingDeleted", err)
	}
	if _, err := st.AudioPutRange(id, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrRecordingDeleted) {
		t.Fatalf("PutRange to tombstoned existing chunk = %v, want ErrRecordingDeleted", err)
	}
	if after := audioChunkBytes(t, st, id, 0); !bytes.Equal(before, after) {
		t.Fatal("tombstoned chunk bytes changed")
	}

	// trimmed_at with an existing chunk, on a fresh recording.
	tid := "66666666-6666-4666-8666-666666666666"
	trimmed := newAudioRangeTestStoreFor(t, tid)
	if _, err := trimmed.AudioPutRange(tid, 0, audioPCM(0, 40)); err != nil {
		t.Fatal(err)
	}
	trimChunk := filepath.Join(trimmed.audioRangeDir(tid), recordingwire.AudioChunkName(0))
	trimBefore, err := os.ReadFile(trimChunk)
	if err != nil {
		t.Fatal(err)
	}
	meta := map[string]any{"trimmed_at": time.Now().UTC().Format(time.RFC3339Nano)}
	metaRaw, _ := json.Marshal(meta)
	if err := os.WriteFile(trimmed.path(KindRecording, tid, "meta.json"), metaRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := trimmed.AudioAppend(tid, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptExpired) {
		t.Fatalf("Append to trimmed existing chunk = %v, want ErrTranscriptExpired", err)
	}
	if _, err := trimmed.AudioPutRange(tid, 40, audioPCM(40, 10)); !errors.Is(err, recordingwire.ErrTranscriptExpired) {
		t.Fatalf("PutRange to trimmed existing chunk = %v, want ErrTranscriptExpired", err)
	}
	if after, err := os.ReadFile(trimChunk); err != nil || !bytes.Equal(trimBefore, after) {
		t.Fatalf("trimmed chunk bytes changed: %v", err)
	}
}

// TestAudioRangeMarkFinalPreservesDayAudioSeal covers P1: the range writer
// shares index.json with day-audio sealing and must keep its upload fields.
func TestAudioRangeMarkFinalPreservesDayAudioSeal(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	marker := filepath.Join(st.dayAudioDir(recordingwire.ID(id)), recordingwire.DayAudioDeadlineFile)
	if err := os.WriteFile(marker, []byte(now.Add(time.Hour).Format(time.RFC3339Nano)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, sealed, changed, err := st.sealDayAudioState(recordingwire.ID(id), now)
	if err != nil || !changed || !sealed.UploadComplete {
		t.Fatalf("sealDayAudioState = %+v changed=%v err=%v", sealed, changed, err)
	}

	indexPath := st.audioRangePath(id, audioRangeIndexFile)
	beforeRaw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	var before map[string]json.RawMessage
	if err := json.Unmarshal(beforeRaw, &before); err != nil {
		t.Fatal(err)
	}
	sealedBefore := string(before["sealed_at"])
	if string(before["upload_complete"]) != "true" || sealedBefore == "" {
		t.Fatalf("seal fields missing before MarkFinal: %s", beforeRaw)
	}

	if err := st.AudioMarkFinal(id); err != nil {
		t.Fatalf("AudioMarkFinal after seal: %v", err)
	}
	afterRaw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	var after map[string]json.RawMessage
	if err := json.Unmarshal(afterRaw, &after); err != nil {
		t.Fatal(err)
	}
	if string(after["upload_complete"]) != "true" {
		t.Fatalf("upload_complete lost: %s", afterRaw)
	}
	if string(after["sealed_at"]) != sealedBefore {
		t.Fatalf("sealed_at changed from %s to %s", sealedBefore, after["sealed_at"])
	}
	var idx audioRangeIndex
	if err := json.Unmarshal(afterRaw, &idx); err != nil || !idx.Final {
		t.Fatalf("Core final mark missing: idx=%+v err=%v", idx, err)
	}
	staging, err := st.readDayAudioState(recordingwire.ID(id), now)
	if err != nil {
		t.Fatal(err)
	}
	if !staging.UploadComplete || !staging.SealedAt.Equal(sealed.SealedAt) {
		t.Fatalf("AudioStaging after MarkFinal = %+v, want complete at %v", staging, sealed.SealedAt)
	}
}

// TestAudioRangeLateChunkReopensDayAudioSeal covers the residual P2: after a
// day recording is sealed, a late appended chunk changes the held coverage and
// must clear upload_complete/sealed_at so AudioStaging reopens and sealing can
// report changed=true again.
func TestAudioRangeLateChunkReopensDayAudioSeal(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	marker := filepath.Join(st.dayAudioDir(recordingwire.ID(id)), recordingwire.DayAudioDeadlineFile)
	if err := os.WriteFile(marker, []byte(now.Add(time.Hour).Format(time.RFC3339Nano)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, changed, err := st.sealDayAudioState(recordingwire.ID(id), now); err != nil || !changed {
		t.Fatalf("first seal changed=%v err=%v", changed, err)
	}

	if _, err := st.AudioAppend(id, 40, audioPCM(40, 10)); err != nil {
		t.Fatalf("late append: %v", err)
	}
	if _, err := st.AudioSync(id); err != nil {
		t.Fatalf("sync late chunk: %v", err)
	}
	indexPath := st.audioRangePath(id, audioRangeIndexFile)
	raw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["upload_complete"]; ok {
		t.Fatalf("upload_complete survived late coverage: %s", raw)
	}
	if _, ok := fields["sealed_at"]; ok {
		t.Fatalf("sealed_at survived late coverage: %s", raw)
	}
	staging, err := st.readDayAudioState(recordingwire.ID(id), now)
	if err != nil {
		t.Fatal(err)
	}
	if staging.UploadComplete || !staging.SealedAt.IsZero() {
		t.Fatalf("AudioStaging did not reopen: %+v", staging)
	}

	resealAt := now.Add(time.Minute)
	_, resealed, changed, err := st.sealDayAudioState(recordingwire.ID(id), resealAt)
	if err != nil || !changed || !resealed.UploadComplete || !resealed.SealedAt.Equal(resealAt) {
		t.Fatalf("reseal = %+v changed=%v err=%v", resealed, changed, err)
	}
	_, again, changed, err := st.sealDayAudioState(recordingwire.ID(id), resealAt)
	if err != nil || changed || !again.SealedAt.Equal(resealAt) {
		t.Fatalf("idempotent reseal = %+v changed=%v err=%v", again, changed, err)
	}
}

// TestAudioRangeReadOnlySyncDoesNotRewriteFinalIndex covers P2: a read-only
// sync never creates a temporary file, replaces index.json or fsyncs a directory,
// even when the in-memory dirty flag is set.
func TestAudioRangeReadOnlySyncDoesNotRewriteFinalIndex(t *testing.T) {
	st := newAudioRangeTestStore(t)
	id := audioRangeTestID
	if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
		t.Fatal(err)
	}
	if err := st.AudioMarkFinal(id); err != nil {
		t.Fatal(err)
	}
	indexPath := st.audioRangePath(id, audioRangeIndexFile)
	beforeInfo, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeRaw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	audioDir := st.audioRangeDir(id)
	if err := os.Chmod(audioDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(audioDir, 0o700); err != nil {
			t.Errorf("restore audio directory permissions: %v", err)
		}
	})

	ro, err := OpenReadOnly(st.Dir)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	dirSyncs := 0
	ro.audioRangeSyncDir = func(string) error {
		dirSyncs++
		return nil
	}
	rec := ro.audioRangeRec(id)
	rec.mu.Lock()
	rec.final.Store(true)
	rec.dirty = true
	rec.mu.Unlock()

	state, err := ro.AudioSync(id)
	if err != nil {
		t.Fatalf("read-only AudioSync: %v", err)
	}
	if !state.Final() {
		t.Fatal("read-only AudioSync did not report final")
	}
	if dirSyncs != 0 {
		t.Fatalf("read-only AudioSync synced %d directories", dirSyncs)
	}
	afterInfo, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("read-only AudioSync replaced index.json")
	}
	afterRaw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeRaw, afterRaw) {
		t.Fatal("read-only AudioSync changed index.json bytes")
	}
	entries, err := os.ReadDir(audioDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("temporary index left behind: %s", entry.Name())
		}
	}
}

// TestAudioRangeMarkFinalZeroOrRemovedAudio covers P2: a live recording with no
// chunks gets a durable final index, while absent directories belonging to gone
// recordings are never recreated.
func TestAudioRangeMarkFinalZeroOrRemovedAudio(t *testing.T) {
	t.Run("live_zero_chunks", func(t *testing.T) {
		st := newAudioRangeTestStore(t)
		id := audioRangeTestID
		if _, err := os.Stat(st.audioRangeDir(id)); !os.IsNotExist(err) {
			t.Fatalf("audio directory exists before first chunk: %v", err)
		}
		if err := st.AudioMarkFinal(id); err != nil {
			t.Fatalf("MarkFinal with zero chunks: %v", err)
		}
		if err := st.AudioMarkFinal(id); err != nil {
			t.Fatalf("idempotent MarkFinal with zero chunks: %v", err)
		}
		idx := audioIndexOnDisk(t, st)
		if !idx.Final || len(idx.Chunks) != 0 {
			t.Fatalf("zero-chunk index = %+v, want final with no chunks", idx)
		}
		reopened, err := NewStore(st.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reopened.AudioAppend(id, 0, audioPCM(0, 1)); !errors.Is(err, recordingwire.ErrTranscriptionFinal) {
			t.Fatalf("append after reopened zero-chunk final = %v", err)
		}
	})

	t.Run("audio_gone_at", func(t *testing.T) {
		st := newAudioRangeTestStore(t)
		id := audioRangeTestID
		if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
			t.Fatal(err)
		}
		meeting := `{"transcription":{"mode":"hub","state":"final","audio_gone_at":"2026-12-20T11:00:00Z"}}`
		if err := os.WriteFile(st.path(KindRecording, id, meetingFile), []byte(meeting), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := st.AudioDelete(id); err != nil {
			t.Fatal(err)
		}
		reopened, err := NewStore(st.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := reopened.AudioMarkFinal(id); err != nil {
			t.Fatalf("MarkFinal after audio gone: %v", err)
		}
		if _, err := os.Stat(reopened.audioRangeDir(id)); !os.IsNotExist(err) {
			t.Fatalf("MarkFinal recreated removed audio directory: %v", err)
		}
	})

	t.Run("audio_delete_after_terminal_meeting", func(t *testing.T) {
		st := newAudioRangeTestStore(t)
		id := audioRangeTestID
		if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
			t.Fatal(err)
		}
		meeting := `{"transcription":{"mode":"hub","state":"final","final_at":"2026-12-20T10:05:00Z"}}`
		if err := os.WriteFile(st.path(KindRecording, id, meetingFile), []byte(meeting), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := st.AudioDelete(id); err != nil {
			t.Fatal(err)
		}
		reopened, err := NewStore(st.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := reopened.AudioMarkFinal(id); err != nil {
			t.Fatalf("MarkFinal after AudioDelete: %v", err)
		}
		if _, err := os.Stat(reopened.audioRangeDir(id)); !os.IsNotExist(err) {
			t.Fatalf("MarkFinal recreated deleted audio directory: %v", err)
		}
	})

	t.Run("missing_recording", func(t *testing.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := st.AudioMarkFinal(audioRangeTestID); err != nil {
			t.Fatalf("MarkFinal for a missing recording: %v", err)
		}
		if _, err := os.Stat(st.path(KindRecording, audioRangeTestID)); !os.IsNotExist(err) {
			t.Fatalf("MarkFinal recreated a missing recording: %v", err)
		}
	})
}

// TestAudioStateReflectsPersistentFinalAuthority covers P2: state and sync
// report the same closed-meeting/expired-day authority that refuses writes,
// even when index.json has no Core final mark.
func TestAudioStateReflectsPersistentFinalAuthority(t *testing.T) {
	cases := []struct {
		name    string
		meeting string
	}{
		{"final_from", `{"transcription":{"mode":"hub","state":"finishing","final_from":"2026-12-20T10:00:00Z"}}`},
		{"done", `{"transcription":{"mode":"hub","state":"final","final_at":"2026-12-20T10:05:00Z"}}`},
		{"audio_gone_at", `{"transcription":{"mode":"hub","state":"final","audio_gone_at":"2026-12-20T11:00:00Z"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newAudioRangeTestStore(t)
			id := audioRangeTestID
			if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(st.path(KindRecording, id, meetingFile), []byte(tc.meeting), 0o600); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewStore(st.Dir)
			if err != nil {
				t.Fatal(err)
			}
			state, err := reopened.AudioState(id)
			if err != nil || !state.Final() {
				t.Fatalf("AudioState = final=%v err=%v, want authoritative final", state.Final(), err)
			}
			synced, err := reopened.AudioSync(id)
			if err != nil || !synced.Final() {
				t.Fatalf("AudioSync = final=%v err=%v, want authoritative final", synced.Final(), err)
			}
			raw, err := os.ReadFile(reopened.audioRangePath(id, audioRangeIndexFile))
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["final"]; ok {
				t.Fatalf("test setup unexpectedly persisted a Core final mark: %s", raw)
			}
		})
	}

	t.Run("expired_day", func(t *testing.T) {
		st := newAudioRangeTestStore(t)
		id := audioRangeTestID
		if _, err := st.AudioPutRange(id, 0, audioPCM(0, 40)); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(st.dayAudioDir(recordingwire.ID(id)), recordingwire.DayAudioDeadlineFile)
		expired := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
		if err := os.WriteFile(marker, []byte(expired), 0o600); err != nil {
			t.Fatal(err)
		}
		reopened, err := NewStore(st.Dir)
		if err != nil {
			t.Fatal(err)
		}
		state, err := reopened.AudioState(id)
		if err != nil || !state.Final() || len(state.Spans()) != 0 {
			t.Fatalf("expired AudioState = %+v err=%v, want hidden final state", state, err)
		}
		synced, err := reopened.AudioSync(id)
		if err != nil || !synced.Final() || len(synced.Spans()) != 0 {
			t.Fatalf("expired AudioSync = %+v err=%v, want hidden final state", synced, err)
		}
	})
}
