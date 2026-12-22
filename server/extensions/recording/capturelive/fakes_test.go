package capturelive

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// fakeAudio is a deterministic in-memory AudioStore with sample-addressed PCM
// and injectable failures.
type fakeAudio struct {
	mu sync.Mutex

	// ranges holds PCM keyed by logical id and sample offset.
	data map[string]map[int64][]byte
	// final marks.
	final map[string]bool
	// calls records operations for assertions.
	appends []audioCall
	syncs   int
	finals  int
	reads   int

	appendErr error
	syncErr   error
	readErr   error
	stateErr  error
	finalErr  error
}

type audioCall struct {
	id   string
	from int64
	pcm  []byte
}

func newFakeAudio() *fakeAudio {
	return &fakeAudio{data: map[string]map[int64][]byte{}, final: map[string]bool{}}
}

func (f *fakeAudio) Append(_ context.Context, id string, from int64, pcm []byte) (audioState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.appendErr != nil {
		return audioState{}, f.appendErr
	}
	if f.data[id] == nil {
		f.data[id] = map[int64][]byte{}
	}
	cp := append([]byte(nil), pcm...)
	f.data[id][from] = cp
	f.appends = append(f.appends, audioCall{id: id, from: from, pcm: cp})
	return f.stateLocked(id), nil
}

func (f *fakeAudio) Sync(_ context.Context, id string) (audioState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncs++
	if f.syncErr != nil {
		return audioState{}, f.syncErr
	}
	return f.stateLocked(id), nil
}

func (f *fakeAudio) ReadRange(_ context.Context, id string, from, maxBytes int64) (audioRange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.readErr != nil {
		return audioRange{}, f.readErr
	}
	chunks := f.data[id]
	offsets := make([]int64, 0, len(chunks))
	for off := range chunks {
		offsets = append(offsets, off)
	}
	sort.Slice(offsets, func(i, j int) bool { return offsets[i] < offsets[j] })

	// Read only the contiguous chunk chain beginning at from. A hole returns
	// no progress, matching the host AudioReadRange contract.
	at := from
	want := maxBytes / 2
	var pcm []byte
	for read := int64(0); read < want; {
		var found int64 = -1
		for _, off := range offsets {
			end := off + int64(len(chunks[off])/2)
			if off <= at && at < end {
				found = off
				break
			}
		}
		if found < 0 {
			break
		}
		chunk := chunks[found]
		chunkEnd := found + int64(len(chunk)/2)
		k := min(want-read, chunkEnd-at)
		start := (at - found) * 2
		pcm = append(pcm, chunk[start:start+k*2]...)
		read += k
		at += k
	}
	return audioRange{pcm: pcm, from: from, next: at, eof: at >= f.heldToLocked(id)}, nil
}

func (f *fakeAudio) State(_ context.Context, id string) (audioState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stateErr != nil {
		return audioState{}, f.stateErr
	}
	return f.stateLocked(id), nil
}

func (f *fakeAudio) MarkFinal(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finals++
	if f.finalErr != nil {
		return f.finalErr
	}
	f.final[id] = true
	return nil
}

func (f *fakeAudio) heldToLocked(id string) int64 {
	var heldTo int64
	for off, pcm := range f.data[id] {
		if end := off + int64(len(pcm)/2); end > heldTo {
			heldTo = end
		}
	}
	return heldTo
}

func (f *fakeAudio) stateLocked(id string) audioState {
	chunks := f.data[id]
	offsets := make([]int64, 0, len(chunks))
	for off := range chunks {
		offsets = append(offsets, off)
	}
	sort.Slice(offsets, func(i, j int) bool { return offsets[i] < offsets[j] })

	var spans [][2]int64
	for _, off := range offsets {
		end := off + int64(len(chunks[off])/2)
		if end <= off {
			continue
		}
		if len(spans) > 0 && off <= spans[len(spans)-1][1] {
			if end > spans[len(spans)-1][1] {
				spans[len(spans)-1][1] = end
			}
			continue
		}
		spans = append(spans, [2]int64{off, end})
	}
	var gaps [][2]int64
	cursor := int64(0)
	for _, span := range spans {
		if span[0] > cursor {
			gaps = append(gaps, [2]int64{cursor, span[0]})
		}
		if span[1] > cursor {
			cursor = span[1]
		}
	}
	return audioState{
		spans:       spans,
		gaps:        gaps,
		confirmedTo: f.heldToLocked(id),
		final:       f.final[id],
	}
}

func (f *fakeAudio) lenBytes(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, pcm := range f.data[id] {
		n += len(pcm)
	}
	return n
}

// lastAppend returns the most recent Append call for id under the fake's
// lock, so tests can assert the exact sample offset without racing the server.
func (f *fakeAudio) lastAppend(id string) (audioCall, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.appends) - 1; i >= 0; i-- {
		if f.appends[i].id == id {
			return f.appends[i], true
		}
	}
	return audioCall{}, false
}

// fakeDocs is a recording DocWriter.
type fakeDocs struct {
	mu        sync.Mutex
	puts      []docwriter.PutRecordingRequest
	artifacts []docwriter.ArtifactInput
	putErr    error
	artErr    error
	out       *docwriter.WriteOutcome
	stops     []docwriter.StopRequest
	stopErr   error
	stopOut   *docwriter.WriteOutcome

	attendance map[string]string
	pageTokens map[string]string
	cards      map[string][2]string
	live       map[string][]docwriter.Segment
	cmdErr     error
	// putHook, when set, overrides the default outcome after the request has
	// been recorded. Tests use it for stale verdicts and channel barriers.
	putHook func(docwriter.PutRecordingRequest) (*docwriter.WriteOutcome, error)
}

func newFakeDocs() *fakeDocs { return &fakeDocs{} }

func (d *fakeDocs) PutRecording(_ context.Context, req docwriter.PutRecordingRequest) (*docwriter.WriteOutcome, error) {
	d.mu.Lock()
	putErr := d.putErr
	hook := d.putHook
	out := d.out
	d.puts = append(d.puts, req)
	d.mu.Unlock()
	if putErr != nil {
		return nil, putErr
	}
	if hook != nil {
		return hook(req)
	}
	if out != nil {
		return out, nil
	}
	return &docwriter.WriteOutcome{Status: "stored", Revision: 1, Changed: true, Next: req.Upload.Next}, nil
}

func (d *fakeDocs) Stop(_ context.Context, req docwriter.StopRequest) (*docwriter.WriteOutcome, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stops = append(d.stops, req)
	if d.stopErr != nil {
		return nil, d.stopErr
	}
	if d.stopOut != nil {
		return d.stopOut, nil
	}
	for _, put := range d.puts {
		if put.ID == req.ID {
			return &docwriter.WriteOutcome{
				Status: docwriter.StatusStored, Changed: true, Stopped: true, Complete: true,
			}, nil
		}
	}
	return nil, docwriter.ErrNotFound
}

func (d *fakeDocs) SetAttendance(_ context.Context, id, attendance string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cmdErr != nil {
		return d.cmdErr
	}
	if d.attendance == nil {
		d.attendance = map[string]string{}
	}
	d.attendance[id] = attendance
	return nil
}

func (d *fakeDocs) UpdateCapturePageToken(_ context.Context, id, pageToken string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cmdErr != nil {
		return d.cmdErr
	}
	if d.pageTokens == nil {
		d.pageTokens = map[string]string{}
	}
	d.pageTokens[id] = pageToken
	return nil
}

func (d *fakeDocs) UpdateCaptureCard(_ context.Context, id, messageID, chatID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cmdErr != nil {
		return d.cmdErr
	}
	if d.cards == nil {
		d.cards = map[string][2]string{}
	}
	cur := d.cards[id]
	if messageID != "" {
		cur[0] = messageID
	}
	if chatID != "" {
		cur[1] = chatID
	}
	d.cards[id] = cur
	return nil
}

func (d *fakeDocs) SaveLiveProjection(_ context.Context, id string, segs []docwriter.Segment) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cmdErr != nil {
		return d.cmdErr
	}
	if d.live == nil {
		d.live = map[string][]docwriter.Segment{}
	}
	d.live[id] = append([]docwriter.Segment(nil), segs...)
	return nil
}

func (d *fakeDocs) AddArtifact(_ context.Context, id string, in docwriter.ArtifactInput) (*docwriter.ArtifactOutcome, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.artErr != nil {
		return nil, d.artErr
	}
	d.artifacts = append(d.artifacts, in)
	return &docwriter.ArtifactOutcome{
		N: 1, Created: true, Material: true,
		Artifact: materialalgo.Artifact{
			N: 1, ID: in.ID, Kind: in.Kind, Source: in.Source, At: in.At,
			Title: in.Title, URL: in.URL, HasImage: len(in.ImageData) > 0,
			Mime: in.Mime, Width: in.Width, Height: in.Height,
			AddedAt: time.Now().UTC(), OwnerShared: in.OwnerShared,
		},
	}, nil
}

// fakeTranscriber opens scripted sessions.
type fakeTranscriber struct {
	session TranscriptionSession
	dialErr error
	dials   int
}

func (t *fakeTranscriber) Dial(context.Context) (TranscriptionSession, error) {
	t.dials++
	if t.dialErr != nil {
		return nil, t.dialErr
	}
	return t.session, nil
}

// scriptedSession replays queued frames and records sent audio.
type scriptedSession struct {
	mu        sync.Mutex
	frames    []wire.TranscriptionFrame
	idx       int
	sentAudio [][]byte
	sent      []wire.TranscriptionFrame
	closed    bool
}

func (s *scriptedSession) Send(_ context.Context, f wire.TranscriptionFrame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, f)
	return nil
}

func (s *scriptedSession) SendAudio(_ context.Context, pcm []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sentAudio = append(s.sentAudio, append([]byte(nil), pcm...))
	return nil
}

func (s *scriptedSession) Read(_ context.Context) (wire.TranscriptionFrame, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idx >= len(s.frames) {
		// Block forever is undesirable in tests; return a closed error via a
		// channel-free sentinel. Tests drive a finite frame list.
		return wire.TranscriptionFrame{}, context.Canceled
	}
	f := s.frames[s.idx]
	s.idx++
	return f, nil
}

func (s *scriptedSession) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

// fakeFinalRunner returns scripted windows.
type fakeFinalRunner struct {
	windows []livealgo.FinalWindow
	err     error
	calls   int
}

func (r *fakeFinalRunner) Run(_ context.Context, _ string, pcm []byte) ([]livealgo.FinalWindow, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	_ = len(pcm)
	return r.windows, nil
}

// newTestService builds a Service with fakes and a fixed token.
func newTestService(t *testing.T, opts ...Option) (*Service, *fakeAudio, *fakeDocs) {
	t.Helper()
	audio := newFakeAudio()
	docs := newFakeDocs()
	all := []Option{WithToken("test-token-123"), WithAudioStore(audio), WithDocWriter(docs)}
	all = append(all, opts...)
	s, err := New(all...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s, audio, docs
}

// withTimeout returns a context with a bounded deadline for test operations.
func withTimeout(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), 10*time.Second)
}
