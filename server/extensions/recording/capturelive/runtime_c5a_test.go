package capturelive

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

// TestStalePutKeepsAcceptedProjection reproduces the stale-upload defect: a
// high-revision ended PUT is followed by a delayed low-revision PUT without
// ended_at. The stale verdict must not clear the accepted end/completion,
// title or live lines, and an authoritative stopped outcome must still close
// the active projection.
func TestStalePutKeepsAcceptedProjection(t *testing.T) {
	s, _, docs := newTestService(t)
	h := s.Handler()
	const id = "rec-stale-put"
	release, err := s.admit(KindLark, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ended := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	putRecording(t, h, id, putRequest{
		Revision: 2, Title: "accepted", Complete: true, EndedAt: &ended,
		Segments: []segmentWire{{Start: 0, End: 1, Text: "accepted line"}},
	})

	docs.mu.Lock()
	docs.putHook = func(docwriter.PutRecordingRequest) (*docwriter.WriteOutcome, error) {
		return &docwriter.WriteOutcome{
			Status: docwriter.StatusStale, Revision: 2, Complete: true,
		}, nil
	}
	docs.mu.Unlock()

	rec := doJSON(t, h, http.MethodPut, "/capture/recordings/"+id, testToken, putRequest{
		Revision: 1, Title: "delayed old", Complete: false,
		Segments: []segmentWire{{Start: 1, End: 2, Text: "stale line"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("stale PUT status %d body=%s", rec.Code, rec.Body.String())
	}
	var resp putResponse
	decodeBody(t, rec, &resp)
	if resp.Status != string(docwriter.StatusStale) {
		t.Fatalf("response status = %q, want stale", resp.Status)
	}

	s.recMu.RLock()
	st := s.recs[id]
	gotEnded := st.endedAt
	gotComplete := st.complete
	gotTitle := st.title
	gotLines := len(st.live)
	s.recMu.RUnlock()
	if !gotEnded.Equal(ended) || !gotComplete || gotTitle != "accepted" || gotLines != 1 {
		t.Fatalf("stale PUT changed projection: ended=%v complete=%v title=%q lines=%d",
			gotEnded, gotComplete, gotTitle, gotLines)
	}
}

func TestStaleStoppedOutcomeClosesActiveProjection(t *testing.T) {
	s, _, docs := newTestService(t)
	h := s.Handler()
	const id = "rec-stale-stopped"
	release, err := s.admit(KindLark, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	docs.mu.Lock()
	docs.putHook = func(docwriter.PutRecordingRequest) (*docwriter.WriteOutcome, error) {
		return &docwriter.WriteOutcome{
			Status: docwriter.StatusStale, Stopped: true, Complete: true,
		}, nil
	}
	docs.mu.Unlock()

	putRecording(t, h, id, putRequest{Revision: 1, Title: "old"})
	if ids := s.SnapshotActive(KindLark); len(ids) != 0 {
		t.Fatalf("active after authoritative stopped stale outcome = %v, want none", ids)
	}
}

func TestFailedPutKeepsPriorProjection(t *testing.T) {
	s, _, docs := newTestService(t)
	h := s.Handler()
	const id = "rec-failed-put"
	release, err := s.admit(KindLark, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ended := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	putRecording(t, h, id, putRequest{Title: "before", Complete: true, EndedAt: &ended})

	docs.mu.Lock()
	docs.putErr = errors.New("commit unavailable")
	docs.mu.Unlock()

	rec := doJSON(t, h, http.MethodPut, "/capture/recordings/"+id, testToken, putRequest{
		Title: "must not publish", Complete: false,
	})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("failed PUT status = %d, want 500 (body=%s)", rec.Code, rec.Body.String())
	}
	s.recMu.RLock()
	st := s.recs[id]
	gotEnded, gotComplete, gotTitle := st.endedAt, st.complete, st.title
	s.recMu.RUnlock()
	if !gotEnded.Equal(ended) || !gotComplete || gotTitle != "before" {
		t.Fatalf("failed PUT changed projection: ended=%v complete=%v title=%q",
			gotEnded, gotComplete, gotTitle)
	}
}

// heldSession stays readable until Close, so two Start calls can be asserted
// to share one healthy upstream run without a race against read-loop exit.
type heldSession struct {
	mu        sync.Mutex
	audio     [][]byte
	closed    chan struct{}
	closeOnce sync.Once
}

func newHeldSession() *heldSession { return &heldSession{closed: make(chan struct{})} }

func (s *heldSession) Send(context.Context, wire.TranscriptionFrame) error { return nil }

func (s *heldSession) SendAudio(_ context.Context, pcm []byte) error {
	s.mu.Lock()
	s.audio = append(s.audio, append([]byte(nil), pcm...))
	s.mu.Unlock()
	return nil
}

func (s *heldSession) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	select {
	case <-s.closed:
		return wire.TranscriptionFrame{}, errors.New("closed")
	case <-ctx.Done():
		return wire.TranscriptionFrame{}, ctx.Err()
	}
}

func (s *heldSession) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

func (s *heldSession) audioFrames() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.audio)
}

func TestLiveTranscriptionRunSharedPerRecording(t *testing.T) {
	s, _, _ := newTestService(t)
	sess := newHeldSession()
	tr := &fakeTranscriber{session: sess}
	s.transcriber = tr
	ctx := context.Background()

	first, err := s.StartLiveTranscription(ctx, "rec-shared")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.StartLiveTranscription(ctx, "rec-shared")
	if err != nil {
		t.Fatal(err)
	}
	if first != second || tr.dials != 1 {
		t.Fatalf("shared run mismatch: same=%v dials=%d, want same/1", first == second, tr.dials)
	}
	other, err := s.StartLiveTranscription(ctx, "rec-other")
	if err != nil {
		t.Fatal(err)
	}
	if other == first || tr.dials != 2 {
		t.Fatalf("other recording reused run: same=%v dials=%d", other == first, tr.dials)
	}

	s.writeLiveAudio(ctx, "rec-shared", []byte{1, 0})
	s.writeLiveAudio(ctx, "rec-shared", []byte{2, 0})
	if got := sess.audioFrames(); got != 2 {
		t.Fatalf("forwarded audio frames = %d, want 2", got)
	}

	drainCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.CloseLiveTranscription(drainCtx, "rec-shared"); err != nil {
		t.Fatalf("close shared run: %v", err)
	}
	if err := s.CloseLiveTranscription(drainCtx, "rec-other"); err != nil {
		t.Fatalf("close other run: %v", err)
	}
}

func TestAudioWSEndDoesNotFinalizeAndGapCanStillBeWritten(t *testing.T) {
	s, audio, _ := newTestService(t)
	c := dialWS(t, s, "/capture/audio/rec-no-final")
	c.writeText(`{"type":"start"}`)
	_, _ = c.readRaw()
	c.writeBinary([]byte{1, 0, 2, 0})
	if _, raw := c.readRaw(); !containsAck(raw) {
		t.Fatalf("expected durable ack, got %s", raw)
	}
	c.writeText(`{"type":"end","at":1}`)
	frames, status := c.collectUntilClose()
	if status != websocket.StatusNormalClosure {
		t.Fatalf("end close status = %v frames=%v", status, frames)
	}
	if got := audio.finals; got != 0 {
		t.Fatalf("MarkFinal calls after phone end = %d, want 0", got)
	}

	// A reconnect/gap fill is still writable before authoritative finalization.
	q := dialWS(t, s, "/capture/audio/rec-no-final")
	q.writeText(`{"type":"start"}`)
	_, raw := q.readRaw()
	if !containsReady(raw) {
		t.Fatalf("reconnect did not send ready: %s", raw)
	}
	q.writeBinary([]byte{3, 0, 4, 0})
	if _, raw := q.readRaw(); !containsAck(raw) {
		t.Fatalf("gap/backfill audio was not acknowledged: %s", raw)
	}
	q.writeText(`{"type":"end","at":2}`)
	_, _ = q.collectUntilClose()
	if got := audio.finals; got != 0 {
		t.Fatalf("MarkFinal calls before final pass = %d, want 0", got)
	}

	if err := s.FinalizeAudio(context.Background(), "rec-no-final"); err != nil {
		t.Fatalf("FinalizeAudio: %v", err)
	}
	if got := audio.finals; got != 1 {
		t.Fatalf("MarkFinal calls after FinalizeAudio = %d, want 1", got)
	}
}

type offsetRunner struct {
	mu      sync.Mutex
	from    []int64
	pcmSize []int
}

func (r *offsetRunner) RunAt(_ context.Context, _ string, from int64, pcm []byte) ([]livealgo.FinalWindow, error) {
	r.mu.Lock()
	r.from = append(r.from, from)
	r.pcmSize = append(r.pcmSize, len(pcm))
	r.mu.Unlock()
	return nil, nil
}

func TestFinalPassJumpsHolesWithAbsoluteOffsets(t *testing.T) {
	s, audio, _ := newTestService(t)
	const id = "rec-holes"
	audio.data[id] = map[int64][]byte{
		0:   make([]byte, 4), // samples [0,2)
		100: make([]byte, 6), // samples [100,103), after a 98-sample hole
		200: make([]byte, 2), // another held span after a second hole
	}
	runner := &offsetRunner{}
	if _, err := s.RunFinalPass(context.Background(), id, runner); err != nil {
		t.Fatalf("RunFinalPass: %v", err)
	}
	want := []int64{0, 100, 200}
	if len(runner.from) != len(want) {
		t.Fatalf("runner offsets = %v, want %v", runner.from, want)
	}
	for i := range want {
		if runner.from[i] != want[i] {
			t.Fatalf("runner offsets = %v, want %v", runner.from, want)
		}
	}
	if runner.pcmSize[1] != 6 || runner.pcmSize[2] != 2 {
		t.Fatalf("runner PCM sizes = %v, want [4 6 2]", runner.pcmSize)
	}
}

func TestAudioReadySyncFailureFailsClosed(t *testing.T) {
	s, audio, _ := newTestService(t)
	audio.syncErr = errors.New("directory sync failed")
	c := dialWS(t, s, "/capture/audio/rec-ready-fail")
	c.writeText(`{"type":"start"}`)
	_, raw := c.readRaw()
	if containsReady(raw) {
		t.Fatalf("ready advertised despite sync failure: %s", raw)
	}
	if !containsError(raw, codeUnavailable) {
		t.Fatalf("first frame = %s, want unavailable error", raw)
	}
	if _, _, _, err := s.feedReadyState(context.Background(), "rec-ready-fail"); err == nil {
		t.Fatal("feed ready state swallowed the sync error")
	}
}

func TestDrainGateResumeAndStatus(t *testing.T) {
	s, _, _ := newTestService(t)
	s.BeginQuiesce()
	if !s.Quiescing() {
		t.Fatal("BeginQuiesce did not close gate")
	}
	if _, err := s.admit(KindLark, "blocked"); err != ErrQuiescing {
		t.Fatalf("admit while quiescing = %v, want ErrQuiescing", err)
	}
	s.Resume()
	release, err := s.admit(KindLark, "inflight")
	if err != nil {
		t.Fatalf("admit after Resume: %v", err)
	}
	st := s.Status()
	if st.Quiescing || st.Active != 1 {
		t.Fatalf("status = %+v, want open/1", st)
	}

	s.BeginQuiesce()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Drain(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Drain with active work = %v, want context.Canceled", err)
	}
	release()
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer drainCancel()
	if err := s.Drain(drainCtx); err != nil {
		t.Fatalf("Drain after release: %v", err)
	}
	st = s.Status()
	if !st.Quiescing || st.Active != 0 {
		t.Fatalf("status after drain = %+v, want quiescing/0", st)
	}
	s.Resume()
	reopened, err := s.admit(KindLark, "reopened")
	if err != nil {
		t.Fatalf("admit after final Resume: %v", err)
	}
	reopened()
}

func TestAdmitCheckAndRegistrationStayAtomic(t *testing.T) {
	s, _, _ := newTestService(t)
	releasedEarly := false
	release, err := s.admitWithCheckpoint(KindLark, "atomic", func() {
		// No other goroutine holds activeMu in this test. A successful TryLock
		// therefore means admit released the gate between its quiesce decision
		// and registration, reopening the drain race.
		if s.activeMu.TryLock() {
			releasedEarly = true
			s.activeMu.Unlock()
		}
	})
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	if releasedEarly {
		release()
		t.Fatal("admit released activeMu between the quiesce check and registration")
	}
	release()
	if got := s.Status().Active; got != 0 {
		t.Fatalf("active after release = %d, want 0", got)
	}
}

func TestCommandProjectionWaitsForPersistence(t *testing.T) {
	t.Run("attendance page token and card", func(t *testing.T) {
		s, _, docs := newTestService(t)
		h := s.Handler()
		const id = "rec-command-docs"
		putRecording(t, h, id, putRequest{Title: "meeting", Attendance: "listener"})

		docs.mu.Lock()
		docs.cmdErr = errors.New("meeting commit failed")
		docs.mu.Unlock()

		rec := doJSON(t, h, http.MethodPut, "/capture/recordings/"+id+"/attendance", testToken,
			attendanceRequest{Attendance: "participant"})
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("attendance failed write status = %d body=%s", rec.Code, rec.Body.String())
		}
		rec = doJSON(t, h, http.MethodPut, "/capture/recordings/"+id+"/page-token", testToken,
			pageTokenRequest{PageToken: "pt_new"})
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("page token failed write status = %d", rec.Code)
		}
		rec = doJSON(t, h, http.MethodPut, "/capture/recordings/"+id+"/card", testToken,
			cardRequest{MessageID: "m_new", ChatID: "c_new"})
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("card failed write status = %d", rec.Code)
		}

		s.recMu.RLock()
		st := s.recs[id]
		attendance, pageToken := st.attendance, st.capture.PageToken
		messageID, chatID := st.cardMessageID, st.cardChatID
		s.recMu.RUnlock()
		if attendance != "listener" || pageToken != "" || messageID != "" || chatID != "" {
			t.Fatalf("failed commands published memory state: attendance=%q page=%q card=%q/%q",
				attendance, pageToken, messageID, chatID)
		}

		docs.mu.Lock()
		docs.cmdErr = nil
		docs.mu.Unlock()
		rec = doJSON(t, h, http.MethodPut, "/capture/recordings/"+id+"/attendance", testToken,
			attendanceRequest{Attendance: "participant"})
		if rec.Code != http.StatusOK {
			t.Fatalf("attendance retry status = %d", rec.Code)
		}
		rec = doJSON(t, h, http.MethodPut, "/capture/recordings/"+id+"/page-token", testToken,
			pageTokenRequest{PageToken: "pt_new"})
		if rec.Code != http.StatusOK {
			t.Fatalf("page token retry status = %d", rec.Code)
		}
		rec = doJSON(t, h, http.MethodPut, "/capture/recordings/"+id+"/card", testToken,
			cardRequest{MessageID: "m_new", ChatID: "c_new"})
		if rec.Code != http.StatusOK {
			t.Fatalf("card retry status = %d", rec.Code)
		}
		if docs.attendance[id] != "participant" || docs.pageTokens[id] != "pt_new" ||
			docs.cards[id] != [2]string{"m_new", "c_new"} {
			t.Fatalf("persisted commands = %q %q %v", docs.attendance[id], docs.pageTokens[id], docs.cards[id])
		}
	})

	t.Run("live log", func(t *testing.T) {
		s, _, docs := newTestService(t)
		h := s.Handler()
		const id = "rec-live-docs"
		first := doJSON(t, h, http.MethodPost, "/capture/recordings/"+id+"/live", testToken,
			appendLiveRequest{From: 0, Segs: []liveSegment{{Text: "one"}}})
		if first.Code != http.StatusOK {
			t.Fatalf("first live status = %d body=%s", first.Code, first.Body.String())
		}

		docs.mu.Lock()
		docs.cmdErr = errors.New("live book unavailable")
		docs.mu.Unlock()
		failed := doJSON(t, h, http.MethodPost, "/capture/recordings/"+id+"/live", testToken,
			appendLiveRequest{From: 1, Segs: []liveSegment{{Text: "two"}}})
		if failed.Code != http.StatusInternalServerError {
			t.Fatalf("failed live status = %d body=%s", failed.Code, failed.Body.String())
		}
		s.recMu.RLock()
		gotMemory := len(s.recs[id].live)
		s.recMu.RUnlock()
		docs.mu.Lock()
		gotPersisted := len(docs.live[id])
		docs.mu.Unlock()
		if gotMemory != 1 || gotPersisted != 1 {
			t.Fatalf("after failed live append memory=%d persisted=%d, want 1/1", gotMemory, gotPersisted)
		}

		docs.mu.Lock()
		docs.cmdErr = nil
		docs.mu.Unlock()
		ok := doJSON(t, h, http.MethodPost, "/capture/recordings/"+id+"/live", testToken,
			appendLiveRequest{From: 1, Segs: []liveSegment{{Text: "two"}}})
		if ok.Code != http.StatusOK {
			t.Fatalf("live retry status = %d", ok.Code)
		}
		s.recMu.RLock()
		gotMemory = len(s.recs[id].live)
		s.recMu.RUnlock()
		if gotMemory != 2 {
			t.Fatalf("memory live lines = %d, want 2", gotMemory)
		}
	})

	t.Run("stop", func(t *testing.T) {
		s, _, docs := newTestService(t)
		h := s.Handler()
		const id = "rec-stop-docs"
		putRecording(t, h, id, putRequest{Title: "active"})

		docs.mu.Lock()
		docs.stopErr = errors.New("stop commit failed")
		docs.mu.Unlock()
		failed := doJSON(t, h, http.MethodPost, "/capture/recordings/"+id+"/stop", testToken, nil)
		if failed.Code != http.StatusInternalServerError {
			t.Fatalf("failed stop status = %d body=%s", failed.Code, failed.Body.String())
		}
		s.recMu.RLock()
		st := s.recs[id]
		stopped, complete := st.stopped, st.complete
		s.recMu.RUnlock()
		if stopped || complete {
			t.Fatalf("failed stop published terminal state stopped=%v complete=%v", stopped, complete)
		}

		docs.mu.Lock()
		docs.stopErr = nil
		docs.mu.Unlock()
		ok := doJSON(t, h, http.MethodPost, "/capture/recordings/"+id+"/stop", testToken, nil)
		if ok.Code != http.StatusOK {
			t.Fatalf("stop retry status = %d body=%s", ok.Code, ok.Body.String())
		}
		s.recMu.RLock()
		st = s.recs[id]
		stopped, complete = st.stopped, st.complete
		s.recMu.RUnlock()
		if !stopped || !complete {
			t.Fatalf("successful stop state stopped=%v complete=%v", stopped, complete)
		}
	})
}

func containsAck(raw []byte) bool   { return containsJSONType(raw, "ack") }
func containsReady(raw []byte) bool { return containsJSONType(raw, "ready") }

func containsError(raw []byte, code string) bool {
	var ev audioErrorWire
	if err := json.Unmarshal(raw, &ev); err != nil {
		return false
	}
	return ev.Type == "error" && ev.Code == code
}

func containsJSONType(raw []byte, typ string) bool {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return false
	}
	return head.Type == typ
}
