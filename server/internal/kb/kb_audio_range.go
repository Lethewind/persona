package kb

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Wave C2b in-place audio range primitives (Tracking #36339).
//
// This is the Core-owned half of the binary audio seam: the extension bridge
// (internal/extmgr) and the extension's audioport client address audio by
// logical recording id and sample offset, never by host path. The bytes live in
// the exact layout the module writer owns
// (internal/modules/recording/writers/recording_audio.go):
// recordings/<id>/attachments/audio/<from>.pcm (16 kHz PCM16 LE mono, at most
// audioRangeChunkMost samples per chunk, never overlapping) plus index.json.
// The chunk file names and sizes are the truth; index.json is the same
// rate/spans/chunks document the writer writes, so an old writer and this
// primitive read each other's directories.
//
// Lock order follows the writer: audioRangeRec.mu then Store.recFilesMu.
// Reads and writes hold the range mutex and take recFilesMu for reading; a
// delete, trim or day-audio expiry takes recFilesMu for writing and marks the
// range dropped under it, so a write in flight finishes first and every later
// write is refused while every later read finds the directory gone.

const (
	audioRangeIndexFile = "index.json"
	// audioRangeFrameMost bounds one streaming Append frame: 64 KiB of PCM.
	audioRangeFrameMost = 64 << 10
	// audioRangePutMost bounds one gap backfill body: 10 MiB.
	audioRangePutMost = 10 << 20
	// audioRangeReadMost bounds one bounded range read response: 1 MiB.
	audioRangeReadMost = 1 << 20
)

// audioRangeChunkMost is how many samples one chunk file holds at most (ten
// minutes), mirroring the writer's audioChunkMost.
var audioRangeChunkMost = int64(10 * 60 * recordingwire.AudioRate)

// audioRangeMaxSamples is the first sample the store keeps no audio from.
var audioRangeMaxSamples = int64(recordingwire.MaxAudioSeconds) * recordingwire.AudioRate

// Audio-range validation errors. Lifecycle refusals reuse the recordingwire
// sentinels so callers classify final/expired/deleted with errors.Is.
var (
	ErrAudioRangeOffset     = errors.New("audio range: offset must be a non-negative whole sample")
	ErrAudioRangeAlignment  = recordingwire.ErrBadAudio
	ErrAudioRangeFrameLarge = errors.New("audio range: append frame exceeds 64 KiB")
	ErrAudioRangePutLarge   = errors.New("audio range: gap backfill exceeds 10 MiB")
	ErrAudioRangeReadLimit  = errors.New("audio range: read limit must be positive")
	ErrAudioRangeTooFar     = recordingwire.ErrAudioFull
	ErrAudioRangeFinal      = recordingwire.ErrTranscriptionFinal
	ErrAudioRangeExpired    = recordingwire.ErrTranscriptExpired
	ErrAudioRangeDeleted    = recordingwire.ErrRecordingDeleted
	ErrAudioRangeNotFound   = ErrNotFound
)

// AudioRangeState is the durable coverage of one recording's audio in samples.
// Spans are the held union, including appended bytes that have not been synced;
// Gaps are the missing sample intervals before the latest held sample;
// ConfirmedTo is the end of the latest chunk whose PCM, directory and index
// confirmation have completed.
//
// The fields stay unexported behind accessors: this is a technical IO shape in
// the application package, which the domain ratchet counts, while the wire
// document keeps its stable JSON field names via MarshalJSON.
type AudioRangeState struct {
	spans       [][2]int64
	gaps        [][2]int64
	confirmedTo int64
	final       bool
}

// Spans returns the held sample ranges as a union.
func (s AudioRangeState) Spans() [][2]int64 { return s.spans }

// Gaps returns the missing sample intervals before the latest held sample.
func (s AudioRangeState) Gaps() [][2]int64 { return s.gaps }

// ConfirmedTo returns the latest durably confirmed chunk end. Unlike Spans, it never advances for an append that has
// not completed AudioSync.
func (s AudioRangeState) ConfirmedTo() int64 { return s.confirmedTo }

// Final reports whether the recording is locked against new writes.
func (s AudioRangeState) Final() bool { return s.final }

// audioRangeStateWire is the stable JSON document for AudioRangeState.
type audioRangeStateWire struct {
	Spans       [][2]int64 `json:"spans"`
	Gaps        [][2]int64 `json:"gaps"`
	ConfirmedTo int64      `json:"confirmed_to"`
	Final       bool       `json:"final"`
}

// MarshalJSON emits the stable snake_case wire document.
func (s AudioRangeState) MarshalJSON() ([]byte, error) {
	return json.Marshal(audioRangeStateWire{
		Spans: s.spans, Gaps: s.gaps, ConfirmedTo: s.confirmedTo, Final: s.final,
	})
}

// AudioRangeRead is one bounded contiguous PCM read. PCM starts at From and
// covers [From, Next) in samples; EOF is true when no sample is held at or
// after From. A hole at From yields empty PCM with Next == From.
type AudioRangeRead struct {
	pcm  []byte
	from int64
	next int64
	eof  bool
}

// PCM returns the read bytes.
func (r AudioRangeRead) PCM() []byte { return r.pcm }

// From returns the sample offset the read starts at.
func (r AudioRangeRead) From() int64 { return r.from }

// Next returns the sample offset immediately after the returned bytes.
func (r AudioRangeRead) Next() int64 { return r.next }

// EOF reports whether no sample is held at or after From.
func (r AudioRangeRead) EOF() bool { return r.eof }

// audioChunk is one PCM16 chunk's sample interval. It is the Core-neutral twin
// of the recording module's materialalgo.AudioChunk: Core must not import the
// module, and the integer span rules below are kept byte-for-byte identical to
// that package. The "from"/"samples" tags preserve index.json's on-disk contract.
type audioChunk struct {
	From int64 `json:"from"`
	N    int64 `json:"samples"`
}

// audioSpans merges sorted, apart chunks into a union: touching or overlapping
// chunks become one span. Ported verbatim from materialalgo.AudioSpans.
func audioSpans(chunks []audioChunk) [][2]int64 {
	var out [][2]int64
	for _, c := range chunks {
		end := c.From + c.N
		if n := len(out); n > 0 && c.From <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], end)
			continue
		}
		out = append(out, [2]int64{c.From, end})
	}
	return out
}

// audioHeldSeconds is audioSpans in seconds, divided by the shared sample rate.
// Ported verbatim from materialalgo.AudioHeld.
func audioHeldSeconds(chunks []audioChunk) [][2]float64 {
	spans := audioSpans(chunks)
	if len(spans) == 0 {
		return nil
	}
	out := make([][2]float64, len(spans))
	for i, s := range spans {
		out[i] = [2]float64{float64(s[0]) / float64(recordingwire.AudioRate), float64(s[1]) / float64(recordingwire.AudioRate)}
	}
	return out
}

// audioHeldTo is the end sample of the last chunk (not the last merged span),
// or 0 with no chunks. Ported verbatim from materialalgo.AudioHeldTo.
func audioHeldTo(chunks []audioChunk) int64 {
	if n := len(chunks); n > 0 {
		c := chunks[n-1]
		return c.From + c.N
	}
	return 0
}

// audioMissing returns the parts of [a, b) no chunk holds; nil when whole.
// Ported verbatim from materialalgo.AudioMissing.
func audioMissing(chunks []audioChunk, a, b int64) [][2]int64 {
	var out [][2]int64
	at := a
	for _, c := range chunks {
		end := c.From + c.N
		if end <= at {
			continue
		}
		if c.From >= b {
			break
		}
		if c.From > at {
			out = append(out, [2]int64{at, c.From})
		}
		at = max(at, end)
		if at >= b {
			break
		}
	}
	if at < b {
		out = append(out, [2]int64{at, b})
	}
	return out
}

// audioRangeIndex is index.json's on-disk shape, identical to the writer's
// audioIndex so the document stays byte-compatible. Final is the Core range
// lock's durable mark (AudioMarkFinal); the module writer ignores the extra
// field.
type audioRangeIndex struct {
	Rate   int          `json:"rate"`
	Spans  [][2]float64 `json:"spans"`
	Chunks []audioChunk `json:"chunks"`
	Final  bool         `json:"final,omitempty"`
}

// audioRangeRec is one recording's range state for this process.
type audioRangeRec struct {
	mu          sync.Mutex
	loaded      bool
	chunks      []audioChunk // sorted, apart
	confirmedTo int64        // latest chunk end covered by a completed sync/index confirmation
	f           *os.File     // chunk file appended to last, open for writing
	fFrom       int64
	newFile     bool               // a chunk file was made since the last sync (the directory is synced too)
	dirty       bool               // index.json lags behind the chunks
	pendingSync map[int64]struct{} // chunk starts whose last PCM sync was not confirmed
	dropped     atomic.Pointer[error]
	final       atomic.Bool
}

func (s *Store) audioRangeRec(id string) *audioRangeRec {
	s.audioRangeMapMu.Lock()
	defer s.audioRangeMapMu.Unlock()
	if s.audioRanges == nil {
		s.audioRanges = map[string]*audioRangeRec{}
	}
	r := s.audioRanges[id]
	if r == nil {
		r = &audioRangeRec{}
		s.audioRanges[id] = r
	}
	return r
}

// audioRangeDropped marks id's range state dead because its directory is being
// removed (delete, trim or day-audio expiry). The caller holds recFilesMu for
// writing; this never takes the range mutex, so the lock order stays
// range mutex -> recFilesMu and a writer in flight has already finished.
func (s *Store) audioRangeDropped(id string, why error) {
	s.audioRangeMapMu.Lock()
	r := s.audioRanges[id]
	s.audioRangeMapMu.Unlock()
	if r != nil {
		r.dropped.Store(&why)
	}
}

// audioRangeClosed closes the open chunk handle after the directory was removed
// or the operation finished. The caller holds no recFilesMu.
func (s *Store) audioRangeClosed(id string) {
	s.audioRangeMapMu.Lock()
	r := s.audioRanges[id]
	s.audioRangeMapMu.Unlock()
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.closeFileLocked(s)
}

func (s *Store) audioRangeDir(id string) string {
	return s.path(KindRecording, id, photosDir, recordingwire.DirAudio)
}

func (r *audioRangeRec) gone() error {
	if p := r.dropped.Load(); p != nil {
		return *p
	}
	return nil
}

// loadLocked reads chunks from the directory once. A truncated odd-size tail
// (a crash cut a write short) is cut back to whole samples, mirroring the
// writer. The caller holds r.mu and recFilesMu.
func (r *audioRangeRec) loadLocked(s *Store, id string) error {
	if r.loaded {
		return nil
	}
	entries, err := os.ReadDir(s.audioRangeDir(id))
	if os.IsNotExist(err) {
		r.chunks, r.confirmedTo, r.loaded = nil, 0, true
		return nil
	}
	if err != nil {
		return err
	}
	var chunks []audioChunk
	for _, ent := range entries {
		from, ok := recordingwire.AudioChunkFrom(ent.Name())
		if !ok || !ent.Type().IsRegular() {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			return err
		}
		n := info.Size() / 2
		if info.Size()%2 != 0 && !s.readOnly {
			if err := os.Truncate(filepath.Join(s.audioRangeDir(id), ent.Name()), n*2); err != nil {
				return err
			}
		}
		if n > 0 {
			chunks = append(chunks, audioChunk{From: from, N: n})
		}
	}
	slices.SortFunc(chunks, func(a, b audioChunk) int { return cmp.Compare(a.From, b.From) })
	// Damaged overlapping chunks: the earlier one counts only up to the next.
	for i := 1; i < len(chunks); i++ {
		if prev := &chunks[i-1]; prev.From+prev.N > chunks[i].From {
			prev.N = chunks[i].From - prev.From
		}
	}
	r.chunks = slices.DeleteFunc(chunks, func(c audioChunk) bool { return c.N <= 0 })
	// Files recovered from disk are the previous process's durable chunk set. Bytes appended after this load are not
	// included until their own AudioSync succeeds.
	r.confirmedTo = audioHeldTo(r.chunks)
	// Recover the durable Core range-final mark. The chunk files remain the
	// coverage truth; an unreadable index simply leaves the mark unset (the
	// authoritative meeting transcription check still closes writes).
	if raw, err := os.ReadFile(s.audioRangePath(id, audioRangeIndexFile)); err == nil {
		var idx audioRangeIndex
		if json.Unmarshal(raw, &idx) == nil && idx.Final {
			r.final.Store(true)
		}
	}
	r.loaded = true
	return nil
}

func (r *audioRangeRec) stateLocked() AudioRangeState {
	heldTo := audioHeldTo(r.chunks)
	return AudioRangeState{
		spans:       audioSpans(r.chunks),
		gaps:        audioMissing(r.chunks, 0, heldTo),
		confirmedTo: r.confirmedTo,
		final:       r.final.Load(),
	}
}

// stateWithAuthorityLocked projects the same persistent final state that
// refuses writes. An expired day window stays hidden as empty EOF; a closed
// meeting reports final without hiding audio that is still present.
func (s *Store) stateWithAuthorityLocked(r *audioRangeRec, id string) (AudioRangeState, error) {
	expired, err := s.audioDayDeadlineExpiredLocked(id, time.Now().UTC())
	if err != nil {
		return AudioRangeState{}, err
	}
	if expired {
		return AudioRangeState{final: true}, nil
	}
	closed, err := s.audioMeetingClosedLocked(id)
	if err != nil {
		return AudioRangeState{}, err
	}
	state := r.stateLocked()
	if closed {
		state.final = true
	}
	return state, nil
}

// fileLocked returns the chunk file from (created/truncated when create), open
// for writing; the one open before is synced and closed first.
func (r *audioRangeRec) fileLocked(s *Store, id string, from int64, create bool) (*os.File, error) {
	if r.f != nil && r.fFrom == from && !create {
		return r.f, nil
	}
	if err := r.closeFileLocked(s); err != nil {
		return nil, err
	}
	flags := os.O_WRONLY
	if create {
		flags |= os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(filepath.Join(s.audioRangeDir(id), recordingwire.AudioChunkName(from)), flags, 0o600)
	if err != nil {
		return nil, err
	}
	r.f, r.fFrom = f, from
	return f, nil
}

// closeFileLocked syncs and closes the open chunk file, if any. A sync or close
// failure records the chunk start in pendingSync: the handle is gone, so a later
// AudioSync must reopen and re-sync that file before confirming index.json.
func (r *audioRangeRec) closeFileLocked(s *Store) error {
	if r.f == nil {
		return nil
	}
	from := r.fFrom
	syncErr := s.syncAudioRangePCM(r.f)
	closeErr := r.f.Close()
	r.f = nil
	if syncErr != nil || closeErr != nil {
		r.addPendingSync(from)
	} else {
		r.removePendingSync(from)
	}
	return errors.Join(syncErr, closeErr)
}

func (r *audioRangeRec) addPendingSync(from int64) {
	if r.pendingSync == nil {
		r.pendingSync = map[int64]struct{}{}
	}
	r.pendingSync[from] = struct{}{}
}

func (r *audioRangeRec) removePendingSync(from int64) { delete(r.pendingSync, from) }

// audioWriteAuthorityLocked applies the persistent, restart-safe write
// refusals the old writer's audioFor enforced. It runs before every write,
// including writes that extend an already-open or crash-residue chunk, so a
// tombstone or trimmed_at cannot be bypassed through the existing-chunk branch.
// The caller holds recFilesMu (read or write) and rec.mu.
func (s *Store) audioWriteAuthorityLocked(id string) error {
	if _, gone := s.tombstones()[id]; gone {
		return recordingwire.ErrRecordingDeleted
	}
	raw, err := os.ReadFile(s.path(KindRecording, id, "meta.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return ErrNotFound
		}
		return err
	}
	var meta struct {
		TrimmedAt *time.Time `json:"trimmed_at"`
	}
	// A damaged meta keeps the historical tolerant read: only a persisted
	// trimmed_at refuses writes.
	if json.Unmarshal(raw, &meta) == nil && meta.TrimmedAt != nil {
		return recordingwire.ErrTranscriptExpired
	}
	closed, err := s.audioMeetingClosedLocked(id)
	if err != nil {
		return err
	}
	if closed {
		return recordingwire.ErrTranscriptionFinal
	}
	expired, err := s.audioDayDeadlineExpiredLocked(id, time.Now().UTC())
	if err != nil {
		return err
	}
	if expired {
		// Align with PutDayAudio: a lapsed day.until window refuses late writes
		// with the final sentinel before the background prune runs.
		return recordingwire.ErrTranscriptionFinal
	}
	return nil
}

// audioMeetingClosedLocked reports whether meeting.json's final-pass state
// refuses new audio. The caller holds recFilesMu.
func (s *Store) audioMeetingClosedLocked(id string) (bool, error) {
	m, err := s.readMeeting(id)
	if err != nil {
		return false, err
	}
	return m != nil && m.Transcription != nil && m.Transcription.AudioClosed(), nil
}

// audioDayDeadlineExpiredLocked reports whether an explicit day.until marker
// has passed or been closed. The marker is the day-window signal: ordinary
// meeting audio has no marker even when it holds chunks, so the deadline's
// "files without a marker" crash heuristic must not classify it as expired.
// The caller holds recFilesMu.
func (s *Store) audioDayDeadlineExpiredLocked(id string, now time.Time) (bool, error) {
	marker := filepath.Join(s.dayAudioDir(recordingwire.ID(id)), recordingwire.DayAudioDeadlineFile)
	if _, err := os.Lstat(marker); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	due, err := s.dayAudioDeadlineLocked(recordingwire.ID(id))
	if err != nil {
		return false, err
	}
	// A present but closed/damaged marker parses to the epoch, which is past.
	return !now.Before(due), nil
}

// putLocked stores pcm from sample a, a span no chunk holds: appended to the
// chunk ending at a while it has room, else in new chunk files. It mirrors the
// writer's putLocked. The caller holds r.mu and recFilesMu.
func (r *audioRangeRec) putLocked(s *Store, id string, a int64, pcm []byte) error {
	for len(pcm) > 0 {
		n := int64(len(pcm) / 2)
		i := slices.IndexFunc(r.chunks, func(c audioChunk) bool { return c.From+c.N == a })
		var k int64
		if i >= 0 && r.chunks[i].N < audioRangeChunkMost {
			c := &r.chunks[i]
			k = min(n, audioRangeChunkMost-c.N)
			f, err := r.fileLocked(s, id, c.From, false)
			if err != nil {
				return err
			}
			if _, err := f.WriteAt(pcm[:k*2], c.N*2); err != nil {
				_ = f.Truncate(c.N * 2)
				return err
			}
			c.N += k
		} else {
			if err := os.MkdirAll(s.audioRangeDir(id), 0o700); err != nil {
				return err
			}
			k = min(n, audioRangeChunkMost)
			f, err := r.fileLocked(s, id, a, true)
			if err != nil {
				return err
			}
			if _, err := f.WriteAt(pcm[:k*2], 0); err != nil {
				_ = f.Truncate(0)
				return err
			}
			at, _ := slices.BinarySearchFunc(r.chunks, a, func(c audioChunk, t int64) int { return cmp.Compare(c.From, t) })
			r.chunks = slices.Insert(r.chunks, at, audioChunk{From: a, N: k})
			r.newFile = true
		}
		r.dirty = true
		a += k
		pcm = pcm[k*2:]
	}
	return nil
}

// syncLocked makes the range durable: every unconfirmed PCM chunk (the open
// handle and any chunk whose close/sync earlier failed), the directory when a
// chunk was created (propagating sync errors), and the atomic index.json. A
// failure leaves the chunk in the pending set, so no index confirmation is
// written until every chunk syncs.
func (r *audioRangeRec) syncLocked(s *Store, id string) error {
	if err := r.syncPendingLocked(s, id); err != nil {
		return err
	}
	if r.newFile {
		// A new chunk adds an entry to audio/; creating audio/ itself adds an
		// entry to attachments/. Both directories must be synced, and a sync
		// failure is a real durability failure, not a best-effort note.
		if err := s.syncAudioRangeDir(s.audioRangeDir(id)); err != nil {
			return err
		}
		if err := s.syncAudioRangeDir(s.path(KindRecording, id, photosDir)); err != nil {
			return err
		}
		r.newFile = false
	}
	if !r.dirty {
		return nil
	}
	if err := r.writeIndexLocked(s, id); err != nil {
		return err
	}
	r.confirmedTo = audioHeldTo(r.chunks)
	return nil
}

// syncPendingLocked fsyncs the open handle and re-syncs every chunk recorded
// in pendingSync by reopening its file. The caller holds r.mu and recFilesMu.
func (r *audioRangeRec) syncPendingLocked(s *Store, id string) error {
	if r.f != nil {
		from := r.fFrom
		if err := s.syncAudioRangePCM(r.f); err != nil {
			r.addPendingSync(from)
			return err
		}
		r.removePendingSync(from)
	}
	for from := range r.pendingSync {
		if r.f != nil && r.fFrom == from {
			continue // the open handle above already confirmed this chunk
		}
		f, err := os.Open(s.audioRangePath(id, recordingwire.AudioChunkName(from)))
		if err != nil {
			return err // stays pending for the next retry
		}
		syncErr := s.syncAudioRangePCM(f)
		closeErr := f.Close()
		if syncErr != nil {
			return errors.Join(syncErr, closeErr) // stays pending
		}
		if closeErr != nil {
			return closeErr // stays pending
		}
		delete(r.pendingSync, from)
	}
	return nil
}

// audioRangeCoverageChanged reports whether the held chunks differ from the
// chunks already recorded in index.json. The comparison is semantic (same
// from/samples pairs), so a final-mark-only rewrite keeps the day-audio seal.
// An unreadable chunks value cannot prove coverage unchanged and reopens it.
func audioRangeCoverageChanged(fields map[string]json.RawMessage, chunks []audioChunk) bool {
	raw, ok := fields["chunks"]
	if !ok {
		return len(chunks) > 0
	}
	var previous []audioChunk
	if err := json.Unmarshal(raw, &previous); err != nil {
		return true
	}
	return !slices.Equal(previous, chunks)
}

// writeIndexLocked atomically writes index.json with the current chunks and
// final mark and syncs its directory. Fields owned by other audio workflows
// are preserved unless this write changes the held coverage: a day recording's
// upload_complete/sealed_at describe the sealed snapshot, so a late chunk must
// reopen it. A final-mark-only update leaves those fields untouched.
func (r *audioRangeRec) writeIndexLocked(s *Store, id string) error {
	fields := map[string]json.RawMessage{}
	if raw, err := os.ReadFile(s.audioRangePath(id, audioRangeIndexFile)); err == nil {
		var existing map[string]json.RawMessage
		if json.Unmarshal(raw, &existing) == nil && existing != nil {
			fields = existing
		}
	}
	coverageChanged := audioRangeCoverageChanged(fields, r.chunks)
	raw, err := json.Marshal(audioRangeIndex{
		Rate:   recordingwire.AudioRate,
		Spans:  audioHeldSeconds(r.chunks),
		Chunks: r.chunks,
		Final:  r.final.Load(),
	})
	if err != nil {
		return err
	}
	var updates map[string]json.RawMessage
	if err := json.Unmarshal(raw, &updates); err != nil {
		return err
	}
	for key, value := range updates {
		fields[key] = value
	}
	if !r.final.Load() {
		delete(fields, "final")
	}
	if coverageChanged {
		delete(fields, "upload_complete")
		delete(fields, "sealed_at")
	}
	raw, err = json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	if err := s.writeAudioRangeFile(s.audioRangePath(id, audioRangeIndexFile), append(raw, '\n')); err != nil {
		return err
	}
	r.dirty = false
	return nil
}

func (s *Store) audioRangePath(id, name string) string {
	return filepath.Join(s.audioRangeDir(id), name)
}

// writeAudioRangeFile atomically writes a file and syncs its directory,
// propagating every sync error.
func (s *Store) writeAudioRangeFile(path string, data []byte) error {
	f, err := os.OpenFile(path+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	return s.syncAudioRangeDir(filepath.Dir(path))
}

func (s *Store) syncAudioRangePCM(f *os.File) error {
	if s.audioRangeSyncPCM != nil {
		return s.audioRangeSyncPCM(f)
	}
	return f.Sync()
}

func (s *Store) syncAudioRangeDir(dir string) error {
	if s.audioRangeSyncDir != nil {
		return s.audioRangeSyncDir(dir)
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	return errors.Join(syncErr, closeErr)
}

// audioWriteRange stores only the not-yet-held parts of pcm at sample from.
func (s *Store) audioWriteRange(id string, from int64, pcm []byte) (AudioRangeState, error) {
	rec := s.audioRangeRec(id)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	s.recFilesMu.RLock()
	defer s.recFilesMu.RUnlock()

	if err := rec.gone(); err != nil {
		return AudioRangeState{}, err
	}
	if s.readOnly {
		return AudioRangeState{}, ErrReadOnly
	}
	if err := rec.loadLocked(s, id); err != nil {
		return AudioRangeState{}, err
	}
	if rec.final.Load() {
		return AudioRangeState{}, recordingwire.ErrTranscriptionFinal
	}
	if err := s.audioWriteAuthorityLocked(id); err != nil {
		return AudioRangeState{}, err
	}
	n := int64(len(pcm) / 2)
	if from > audioRangeMaxSamples || from+n > audioRangeMaxSamples {
		return rec.stateLocked(), recordingwire.ErrAudioFull
	}
	for _, m := range audioMissing(rec.chunks, from, from+n) {
		if err := rec.putLocked(s, id, m[0], pcm[(m[0]-from)*2:(m[1]-from)*2]); err != nil {
			return rec.stateLocked(), err
		}
	}
	return rec.stateLocked(), nil
}

// AudioAppend streams one bounded PCM16 frame at sample from. It validates the
// frame alignment and 64 KiB limit, stores only missing ranges, and does not
// sync; call AudioSync for the durable confirmation.
func (s *Store) AudioAppend(id string, from int64, pcm []byte) (AudioRangeState, error) {
	if from < 0 {
		return AudioRangeState{}, ErrAudioRangeOffset
	}
	if len(pcm)%2 != 0 {
		return AudioRangeState{}, recordingwire.ErrBadAudio
	}
	if len(pcm) > audioRangeFrameMost {
		return AudioRangeState{}, ErrAudioRangeFrameLarge
	}
	return s.audioWriteRange(id, from, pcm)
}

// AudioPutRange backfills a gap with up to 10 MiB of PCM16 at sample from.
// It stores only ranges not held and durably syncs PCM, directories and index
// before returning the updated coverage.
func (s *Store) AudioPutRange(id string, from int64, pcm []byte) (AudioRangeState, error) {
	if from < 0 {
		return AudioRangeState{}, ErrAudioRangeOffset
	}
	if len(pcm)%2 != 0 {
		return AudioRangeState{}, recordingwire.ErrBadAudio
	}
	if len(pcm) > audioRangePutMost {
		return AudioRangeState{}, ErrAudioRangePutLarge
	}
	st, err := s.audioWriteRange(id, from, pcm)
	if err != nil {
		return st, err
	}
	return s.AudioSync(id)
}

// AudioSync durably persists appended PCM and the index, returning the latest
// held spans and gaps. A PCM or directory sync failure is returned (never a
// false confirmation) and a retry after the fault clears succeeds.
func (s *Store) AudioSync(id string) (AudioRangeState, error) {
	rec := s.audioRangeRec(id)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	s.recFilesMu.RLock()
	defer s.recFilesMu.RUnlock()

	if err := rec.gone(); err != nil {
		return AudioRangeState{}, err
	}
	if err := rec.loadLocked(s, id); err != nil {
		return AudioRangeState{}, err
	}
	if s.ReadOnly() {
		return s.stateWithAuthorityLocked(rec, id)
	}
	if err := rec.syncLocked(s, id); err != nil {
		return rec.stateLocked(), err
	}
	return s.stateWithAuthorityLocked(rec, id)
}

// AudioReadRange reads up to maxBytes of contiguous held PCM16 from sample
// from. It never crosses a hole: the returned range ends at the first missing
// sample. Reads stay allowed after MarkFinal; a dropped range is reported.
func (s *Store) AudioReadRange(id string, from, maxBytes int64) (AudioRangeRead, error) {
	if from < 0 {
		return AudioRangeRead{}, ErrAudioRangeOffset
	}
	if maxBytes <= 0 {
		return AudioRangeRead{}, ErrAudioRangeReadLimit
	}
	if maxBytes > audioRangeReadMost {
		maxBytes = audioRangeReadMost
	}
	rec := s.audioRangeRec(id)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	s.recFilesMu.RLock()
	defer s.recFilesMu.RUnlock()

	if err := rec.gone(); err != nil {
		return AudioRangeRead{}, err
	}
	if err := rec.loadLocked(s, id); err != nil {
		return AudioRangeRead{}, err
	}
	// A lapsed day window is hidden immediately, before expireDayAudio runs,
	// matching AudioRead's EOF for an inactive day recording.
	expired, err := s.audioDayDeadlineExpiredLocked(id, time.Now().UTC())
	if err != nil {
		return AudioRangeRead{}, err
	}
	if expired {
		return AudioRangeRead{from: from, next: from, eof: true}, nil
	}
	if audioHeldTo(rec.chunks) <= from {
		return AudioRangeRead{from: from, next: from, eof: true}, nil
	}
	want := maxBytes / 2
	buf := make([]byte, maxBytes)
	read, at := int64(0), from
	for read < want {
		i := slices.IndexFunc(rec.chunks, func(c audioChunk) bool { return c.From <= at && at < c.From+c.N })
		if i < 0 {
			break
		}
		c := rec.chunks[i]
		k := min(want-read, c.From+c.N-at)
		f, err := os.Open(filepath.Join(s.audioRangeDir(id), recordingwire.AudioChunkName(c.From)))
		if err != nil {
			return AudioRangeRead{from: from, next: from + read}, err
		}
		_, err = f.ReadAt(buf[read*2:(read+k)*2], (at-c.From)*2)
		_ = f.Close()
		if err != nil {
			return AudioRangeRead{from: from, next: from + read}, err
		}
		read, at = read+k, at+k
	}
	return AudioRangeRead{pcm: buf[:read*2], from: from, next: from + read}, nil
}

// AudioState returns the held spans, gaps and final flag without writing.
func (s *Store) AudioState(id string) (AudioRangeState, error) {
	rec := s.audioRangeRec(id)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	s.recFilesMu.RLock()
	defer s.recFilesMu.RUnlock()

	if err := rec.gone(); err != nil {
		return AudioRangeState{}, err
	}
	if err := rec.loadLocked(s, id); err != nil {
		return AudioRangeState{}, err
	}
	return s.stateWithAuthorityLocked(rec, id)
}

// AudioMarkFinal locks the range against new writes; reads and the final
// playback stay allowed. It is idempotent and persists the mark in index.json so
// a restart still refuses writes. A recording that is already gone, trimmed or
// finalized is not resurrected when its audio directory is absent.
func (s *Store) AudioMarkFinal(id string) error {
	rec := s.audioRangeRec(id)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	s.recFilesMu.RLock()
	defer s.recFilesMu.RUnlock()

	if err := rec.gone(); err != nil {
		return err
	}
	if s.readOnly {
		return ErrReadOnly
	}
	if err := rec.loadLocked(s, id); err != nil {
		return err
	}
	_, statErr := os.Stat(s.audioRangeDir(id))
	dirMissing := os.IsNotExist(statErr)
	if statErr != nil && !dirMissing {
		return statErr
	}
	if err := s.audioWriteAuthorityLocked(id); err != nil {
		if errors.Is(err, recordingwire.ErrTranscriptionFinal) {
			// The persistent meeting/deadline state already closes writes. Flush
			// any earlier PCM/index changes when the directory still exists, but
			// never recreate a removed directory just to store the Core mark.
			rec.final.Store(true)
			if dirMissing {
				rec.dirty = false
				return nil
			}
			return rec.syncLocked(s, id)
		}
		if dirMissing && (errors.Is(err, ErrNotFound) ||
			errors.Is(err, recordingwire.ErrRecordingDeleted) ||
			errors.Is(err, recordingwire.ErrTranscriptExpired)) {
			rec.final.Store(true)
			rec.dirty = false
			return nil
		}
		return err
	}
	if dirMissing {
		if err := os.MkdirAll(s.audioRangeDir(id), 0o700); err != nil {
			return err
		}
		rec.newFile = true
	}
	rec.final.Store(true)
	rec.dirty = true
	return rec.syncLocked(s, id)
}

// AudioDelete removes the audio directory and marks the range deleted so later
// writes fail and reads report the deletion. It is the audio-only delete; the
// recording's full delete/trim/expiry paths signal the same state via
// audioRangeDropped. A read-only store refuses before any handle or directory
// is touched.
func (s *Store) AudioDelete(id string) error {
	if s.ReadOnly() {
		return ErrReadOnly
	}
	rec := s.audioRangeRec(id)
	rec.mu.Lock()
	s.recFilesMu.Lock()
	_ = rec.closeFileLocked(s)
	err := os.RemoveAll(s.audioRangeDir(id))
	if err == nil {
		deleted := ErrAudioRangeDeleted
		rec.dropped.Store(&deleted)
		rec.chunks, rec.confirmedTo, rec.loaded, rec.dirty, rec.newFile = nil, 0, true, false, false
	}
	s.recFilesMu.Unlock()
	rec.mu.Unlock()
	return err
}
