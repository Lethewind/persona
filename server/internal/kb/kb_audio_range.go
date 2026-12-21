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

	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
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
// Spans are the held union; Gaps are the missing sample intervals before the
// latest held sample; ConfirmedTo is the end sample of the latest chunk.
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

// ConfirmedTo returns the end sample of the latest chunk.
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

// audioRangeIndex is index.json's on-disk shape, identical to the writer's
// audioIndex so the document stays byte-compatible.
type audioRangeIndex struct {
	Rate   int                       `json:"rate"`
	Spans  [][2]float64              `json:"spans"`
	Chunks []materialalgo.AudioChunk `json:"chunks"`
}

// audioRangeRec is one recording's range state for this process.
type audioRangeRec struct {
	mu      sync.Mutex
	loaded  bool
	chunks  []materialalgo.AudioChunk // sorted, apart
	f       *os.File                  // chunk file appended to last, open for writing
	fFrom   int64
	newFile bool // a chunk file was made since the last sync (the directory is synced too)
	dirty   bool // index.json lags behind the chunks
	dropped atomic.Pointer[error]
	final   atomic.Bool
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
		r.chunks, r.loaded = nil, true
		return nil
	}
	if err != nil {
		return err
	}
	var chunks []materialalgo.AudioChunk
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
			chunks = append(chunks, materialalgo.AudioChunk{From: from, N: n})
		}
	}
	slices.SortFunc(chunks, func(a, b materialalgo.AudioChunk) int { return cmp.Compare(a.From, b.From) })
	// Damaged overlapping chunks: the earlier one counts only up to the next.
	for i := 1; i < len(chunks); i++ {
		if prev := &chunks[i-1]; prev.From+prev.N > chunks[i].From {
			prev.N = chunks[i].From - prev.From
		}
	}
	r.chunks = slices.DeleteFunc(chunks, func(c materialalgo.AudioChunk) bool { return c.N <= 0 })
	r.loaded = true
	return nil
}

func (r *audioRangeRec) stateLocked() AudioRangeState {
	heldTo := materialalgo.AudioHeldTo(r.chunks)
	return AudioRangeState{
		spans:       materialalgo.AudioSpans(r.chunks),
		gaps:        materialalgo.AudioMissing(r.chunks, 0, heldTo),
		confirmedTo: heldTo,
		final:       r.final.Load(),
	}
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

// closeFileLocked syncs and closes the open chunk file, if any.
func (r *audioRangeRec) closeFileLocked(s *Store) error {
	if r.f == nil {
		return nil
	}
	err := errors.Join(s.syncAudioRangePCM(r.f), r.f.Close())
	r.f = nil
	return err
}

// newChunkAllowedLocked keeps a write from resurrecting a deleted or trimmed
// recording's directory after a restart: the recording meta must still be here
// and must not carry trimmed_at. The caller holds recFilesMu.
func (s *Store) newAudioChunkAllowedLocked(id string) error {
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
	if json.Unmarshal(raw, &meta) == nil && meta.TrimmedAt != nil {
		return recordingwire.ErrTranscriptExpired
	}
	return nil
}

// putLocked stores pcm from sample a, a span no chunk holds: appended to the
// chunk ending at a while it has room, else in new chunk files. It mirrors the
// writer's putLocked. The caller holds r.mu and recFilesMu.
func (r *audioRangeRec) putLocked(s *Store, id string, a int64, pcm []byte) error {
	for len(pcm) > 0 {
		n := int64(len(pcm) / 2)
		i := slices.IndexFunc(r.chunks, func(c materialalgo.AudioChunk) bool { return c.From+c.N == a })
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
			if err := s.newAudioChunkAllowedLocked(id); err != nil {
				return err
			}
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
			at, _ := slices.BinarySearchFunc(r.chunks, a, func(c materialalgo.AudioChunk, t int64) int { return cmp.Compare(c.From, t) })
			r.chunks = slices.Insert(r.chunks, at, materialalgo.AudioChunk{From: a, N: k})
			r.newFile = true
		}
		r.dirty = true
		a += k
		pcm = pcm[k*2:]
	}
	return nil
}

// syncLocked makes the range durable: the open PCM file, the directory when a
// chunk was created (propagating sync errors), and the atomic index.json.
func (r *audioRangeRec) syncLocked(s *Store, id string) error {
	if r.f != nil {
		if err := s.syncAudioRangePCM(r.f); err != nil {
			return err
		}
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
	if !r.dirty || len(r.chunks) == 0 {
		return nil
	}
	raw, err := json.MarshalIndent(audioRangeIndex{
		Rate:   recordingwire.AudioRate,
		Spans:  materialalgo.AudioHeld(r.chunks),
		Chunks: r.chunks,
	}, "", "  ")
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
	if rec.final.Load() {
		return AudioRangeState{}, recordingwire.ErrTranscriptionFinal
	}
	if s.readOnly {
		return AudioRangeState{}, ErrReadOnly
	}
	if err := rec.loadLocked(s, id); err != nil {
		return AudioRangeState{}, err
	}
	n := int64(len(pcm) / 2)
	if from > audioRangeMaxSamples || from+n > audioRangeMaxSamples {
		return rec.stateLocked(), recordingwire.ErrAudioFull
	}
	for _, m := range materialalgo.AudioMissing(rec.chunks, from, from+n) {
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
	if err := rec.syncLocked(s, id); err != nil {
		return rec.stateLocked(), err
	}
	return rec.stateLocked(), nil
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
	if materialalgo.AudioHeldTo(rec.chunks) <= from {
		return AudioRangeRead{from: from, next: from, eof: true}, nil
	}
	want := maxBytes / 2
	buf := make([]byte, maxBytes)
	read, at := int64(0), from
	for read < want {
		i := slices.IndexFunc(rec.chunks, func(c materialalgo.AudioChunk) bool { return c.From <= at && at < c.From+c.N })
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
	return rec.stateLocked(), nil
}

// AudioMarkFinal locks the range against new writes; reads and the final
// playback stay allowed. It is idempotent.
func (s *Store) AudioMarkFinal(id string) error {
	s.audioRangeRec(id).final.Store(true)
	return nil
}

// AudioDelete removes the audio directory and marks the range deleted so later
// writes fail and reads report the deletion. It is the audio-only delete; the
// recording's full delete/trim/expiry paths signal the same state via
// audioRangeDropped.
func (s *Store) AudioDelete(id string) error {
	rec := s.audioRangeRec(id)
	rec.mu.Lock()
	s.recFilesMu.Lock()
	_ = rec.closeFileLocked(s)
	err := os.RemoveAll(s.audioRangeDir(id))
	if err == nil {
		deleted := ErrAudioRangeDeleted
		rec.dropped.Store(&deleted)
		rec.chunks, rec.loaded, rec.dirty, rec.newFile = nil, true, false, false
	}
	s.recFilesMu.Unlock()
	rec.mu.Unlock()
	return err
}
