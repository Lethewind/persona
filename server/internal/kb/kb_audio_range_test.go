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
	if len(state.Spans()) != 1 || state.Spans()[0] != [2]int64{0, 100} || state.ConfirmedTo() != 100 {
		t.Fatalf("state before sync = %+v", state)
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
	if _, err := st.AudioSync(id); !errors.Is(err, dirFault) {
		t.Fatalf("Sync with dir fault: %v, want %v", err, dirFault)
	}
	st.audioRangeSyncDir = nil
	if _, err := st.AudioSync(id); err != nil {
		t.Fatalf("retry Sync after dir fault: %v", err)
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
