package meetingbook

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const captureTestID = "rec-c4a1"

// capturePutRequest is the test server's view of the flat PUT body: the usual
// RecordingUpload fields plus the internal fields its JSON omits.
type capturePutRequest struct {
	Upload recordingwire.RecordingUpload `json:"-"`
	capturePutExtras
}

func (r *capturePutRequest) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &r.Upload); err != nil {
		return err
	}
	return json.Unmarshal(data, &r.capturePutExtras)
}

type captureFake struct {
	t     *testing.T
	path  string
	token string
	ln    net.Listener
	srv   *http.Server

	mu sync.Mutex

	put        capturePutRequest
	attendance string
	pageToken  string
	card       captureCardRequest
	append     captureAppendLiveRequest
	artifact   captureArtifactUpsertRequest
	ask        captureAskRequest
	ownerAt    time.Time

	stopNotFound bool
	stopCalls    int
	methods      []string

	feedFrames []captureFeedFrame
	feedAudio  [][]byte
	feedEndAt  float64
}

func newCaptureFake(t *testing.T, token string) *captureFake {
	t.Helper()
	path := filepath.Join(t.TempDir(), "capture.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	f := &captureFake{t: t, path: path, token: token}
	mux := http.NewServeMux()
	mux.HandleFunc("/", f.serveHTTP)
	f.srv = &http.Server{Handler: mux}
	go func() { _ = f.srv.Serve(ln) }()
	t.Cleanup(func() { _ = f.srv.Close() })
	return f
}

func (f *captureFake) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		writeCaptureJSON(w, http.StatusUnauthorized, captureBridgeErrorWire{Error: "unauthorized", Message: "bad token"})
		return false
	}
	return true
}

func (f *captureFake) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !f.checkAuth(w, r) {
		return
	}
	f.mu.Lock()
	f.methods = append(f.methods, r.Method+" "+r.URL.Path)
	f.mu.Unlock()

	if strings.HasSuffix(r.URL.Path, "/feed") {
		f.serveFeed(w, r)
		return
	}
	id, action := captureFakeAction(r.URL.Path)
	if id == "" {
		if r.URL.Path != "/capture/active" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			f.t.Errorf("ActiveCaptures method = %s", r.Method)
		}
		writeCaptureJSON(w, http.StatusOK, captureActiveResponse{Active: []recordingwire.ActiveCapture{{
			ID: "active-1", Title: "Active", Attendance: "participant",
			Capture: recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: "meeting-1"},
		}}})
		return
	}

	switch action {
	case "":
		if r.Method != http.MethodPut {
			f.t.Errorf("Put method = %s", r.Method)
		}
		var req capturePutRequest
		decodeCaptureRequest(f.t, w, r, &req)
		f.mu.Lock()
		f.put = req
		f.mu.Unlock()
		writeCaptureJSON(w, http.StatusOK, capturePutResponse{
			Status: recordingwire.RecordingStored, Attendance: "participant", Revision: 7,
			Base: 3, Next: 9, Name: "Stored", Stopped: false,
		})
	case "stop":
		f.mu.Lock()
		f.stopCalls++
		notFound := f.stopNotFound
		f.mu.Unlock()
		if notFound {
			writeCaptureJSON(w, http.StatusNotFound, captureBridgeErrorWire{Error: "not_found", Message: "no recording"})
			return
		}
		writeCaptureJSON(w, http.StatusOK, captureStopResponse{State: recordingwire.CaptureStopEnded})
	case "attendance":
		var req captureAttendanceRequest
		decodeCaptureRequest(f.t, w, r, &req)
		f.mu.Lock()
		f.attendance = req.Attendance
		f.mu.Unlock()
		writeCaptureJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case "page-token":
		var req capturePageTokenRequest
		decodeCaptureRequest(f.t, w, r, &req)
		f.mu.Lock()
		f.pageToken = req.PageToken
		f.mu.Unlock()
		writeCaptureJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case "card":
		var req captureCardRequest
		decodeCaptureRequest(f.t, w, r, &req)
		f.mu.Lock()
		f.card = req
		f.mu.Unlock()
		writeCaptureJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case "live":
		var req captureAppendLiveRequest
		decodeCaptureRequest(f.t, w, r, &req)
		f.mu.Lock()
		f.append = req
		f.mu.Unlock()
		writeCaptureJSON(w, http.StatusOK, captureAppendLiveResponse{Next: req.From + len(req.Segs)})
	case "snapshot":
		writeCaptureJSON(w, http.StatusOK, captureSnapshotWire{
			Title: "Snapshot", Duration: 12.5, Complete: true, Stopped: true,
			HubTranscribed: true, TranscriptionDone: true, LiveLinesCount: 8,
			TopicsRev: 2, HighlightsRev: 3, ArtifactsRev: 4,
			Attendees:     []string{"Alice"},
			CardMessageID: "card-message", CardChatID: "card-chat", Owner: "owner-1",
		})
	case "artifacts":
		if r.Method == http.MethodPut {
			var req captureArtifactUpsertRequest
			decodeCaptureRequest(f.t, w, r, &req)
			f.mu.Lock()
			f.artifact = req
			f.mu.Unlock()
			writeCaptureJSON(w, http.StatusOK, captureArtifactUpsertResponse{
				Artifact: captureArtifactWire{
					Artifact: recordingwire.Artifact{N: 2, Title: req.Title, URL: req.URL}, OwnerShared: true,
				}, Material: true,
			})
			return
		}
		writeCaptureJSON(w, http.StatusOK, captureArtifactsResponse{Artifacts: []captureArtifactWire{{
			Artifact: recordingwire.Artifact{N: 1, Title: "One"}, OwnerShared: true,
		}}})
	case "ask-from-captions":
		var req captureAskRequest
		decodeCaptureRequest(f.t, w, r, &req)
		f.mu.Lock()
		f.ask = req
		f.mu.Unlock()
		writeCaptureJSON(w, http.StatusOK, recordingwire.LiveAsk{ID: req.AskID, State: "answered", Answer: "answer"})
	case "owner-asked":
		var req captureOwnerAskedRequest
		decodeCaptureRequest(f.t, w, r, &req)
		f.mu.Lock()
		f.ownerAt = req.At
		f.mu.Unlock()
		writeCaptureJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

func captureFakeAction(path string) (id, action string) {
	const prefix = "/capture/recordings/"
	if !strings.HasPrefix(path, prefix) {
		return "", ""
	}
	rest := strings.TrimPrefix(path, prefix)
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return rest[:i], rest[i+1:]
	}
	return rest, ""
}

func (f *captureFake) serveFeed(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := r.Context()
	for {
		typ, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageBinary {
			f.mu.Lock()
			f.feedAudio = append(f.feedAudio, append([]byte(nil), raw...))
			f.mu.Unlock()
			_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"line","n":1,"start":0,"end":1,"text":"hello"}`))
			continue
		}
		var frame captureFeedFrame
		if json.Unmarshal(raw, &frame) != nil {
			return
		}
		f.mu.Lock()
		f.feedFrames = append(f.feedFrames, frame)
		if frame.Type == "end" && frame.At != nil {
			f.feedEndAt = *frame.At
		}
		f.mu.Unlock()
		switch frame.Type {
		case "start":
			id, _ := captureFakeAction(r.URL.Path)
			switch id {
			case "rec-abnormal":
				_ = conn.Close(websocket.StatusInternalError, "boom")
				return
			case "rec-cancel":
				// Keep the feed open until the client cancels its context.
			default:
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"ready","from":1.5,"gaps":[],"next":2}`))
			}
		case "end":
			_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"line","n":2,"start":1,"end":2,"text":"final"}`))
			_ = conn.Close(websocket.StatusNormalClosure, "done")
			return
		}
	}
}

func decodeCaptureRequest(t *testing.T, w http.ResponseWriter, r *http.Request, dst any) {
	t.Helper()
	r.Body = http.MaxBytesReader(w, r.Body, captureBridgePutMost+1)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		t.Errorf("decode %s: %v", r.URL.Path, err)
	}
}

func writeCaptureJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (f *captureFake) snapshot() (capturePutRequest, string, string, captureCardRequest, captureAppendLiveRequest, captureArtifactUpsertRequest, captureAskRequest, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.put, f.attendance, f.pageToken, f.card, f.append, f.artifact, f.ask, f.ownerAt
}

func newTestCaptureBridge(t *testing.T, fake *captureFake, opts ...CaptureBridgeOption) CaptureBridgePort {
	t.Helper()
	opts = append(opts, WithCaptureFeedEndWait(5*time.Second))
	c, err := NewCaptureBridge(fake.path, fake.token, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCaptureBridgeHTTPMethodsAndOptionalCapabilities(t *testing.T) {
	fake := newCaptureFake(t, "capture-token")
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	c := newTestCaptureBridge(t, fake, WithCaptureAskFromCaptions(), WithCaptureMarkOwnerAsked())
	ctx := context.Background()

	asker, hasAsk := c.(interface {
		AskFromCaptions(context.Context, string, string, float64) (recordingwire.LiveAsk, error)
	})
	marker, hasMark := c.(interface {
		MarkCaptureOwnerAsked(context.Context, string, time.Time) error
	})
	if !hasAsk || !hasMark {
		t.Fatalf("optional capabilities missing: ask=%v mark=%v", hasAsk, hasMark)
	}

	u := recordingwire.RecordingUpload{
		Title: "Meeting", Kind: recordingwire.RecordingMeeting,
		Capture:       &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark, MeetingID: "meeting-1"},
		Room:          &recordingwire.RoomUpload{Attendance: "participant"},
		Transcription: recordingwire.TranscriptionHub,
		Next:          4,
	}
	put, err := c.Put(ctx, captureTestID, u)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if put.Status != recordingwire.RecordingStored || put.Attendance != "participant" || put.Revision != 7 || put.Next != 9 {
		t.Fatalf("Put result = %+v", put)
	}
	if _, err := c.Stop(ctx, captureTestID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := c.SetAttendance(ctx, captureTestID, "listener"); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateCapturePageToken(ctx, captureTestID, "page-2"); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateCaptureCard(ctx, captureTestID, "message-1", "chat-1"); err != nil {
		t.Fatal(err)
	}
	active, err := c.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil || len(active) != 1 || active[0].ID != "active-1" {
		t.Fatalf("ActiveCaptures = %+v, %v", active, err)
	}
	next, err := c.AppendLive(ctx, captureTestID, 3, []recordingwire.LiveSegment{{Start: 1, End: 2, Text: "hi"}})
	if err != nil || next != 4 {
		t.Fatalf("AppendLive = %d, %v", next, err)
	}
	snap, err := c.LiveSnapshot(ctx, captureTestID)
	if err != nil || snap.Title != "Snapshot" || !snap.Complete || snap.LiveLinesCount != 8 ||
		snap.CardMessageID != "card-message" || snap.Owner != "owner-1" {
		t.Fatalf("LiveSnapshot = %+v, %v", snap, err)
	}
	art, material, err := c.UpsertArtifact(ctx, captureTestID, recordingwire.ArtifactUpsert{
		ID: "artifact-1", Kind: recordingwire.ArtifactDoc, Source: recordingwire.ArtifactSourceMagicShare,
		Title: "Shared", URL: "https://example.test/doc", ImageData: []byte{1, 2, 3},
	})
	if err != nil || !material || art.N != 2 || art.Title != "Shared" || !art.OwnerShared {
		t.Fatalf("UpsertArtifact = %+v, %v, %v", art, material, err)
	}
	list, err := c.Artifacts(ctx, captureTestID)
	if err != nil || len(list) != 1 || list[0].N != 1 || !list[0].OwnerShared {
		t.Fatalf("Artifacts = %+v, %v", list, err)
	}
	ask, err := asker.AskFromCaptions(ctx, captureTestID, "ask-1", 4.5)
	if err != nil || ask.ID != "ask-1" || ask.Answer != "answer" {
		t.Fatalf("AskFromCaptions = %+v, %v", ask, err)
	}
	if err := marker.MarkCaptureOwnerAsked(ctx, captureTestID, at); err != nil {
		t.Fatal(err)
	}

	putReq, attendance, pageToken, card, appendReq, artifactReq, askReq, ownerAt := fake.snapshot()
	if putReq.Upload.Title != "Meeting" || putReq.Upload.Kind != recordingwire.RecordingMeeting ||
		putReq.Capture == nil || putReq.Capture.MeetingID != "meeting-1" || putReq.Room == nil ||
		putReq.Room.Attendance != "participant" || putReq.Transcription != recordingwire.TranscriptionHub || putReq.Next != 4 {
		t.Fatalf("Put wire extras lost: %+v", putReq)
	}
	if attendance != "listener" || pageToken != "page-2" || card.MessageID != "message-1" || card.ChatID != "chat-1" {
		t.Fatalf("simple command wire values lost: %q %q %+v", attendance, pageToken, card)
	}
	if appendReq.From != 3 || len(appendReq.Segs) != 1 || appendReq.Segs[0].Text != "hi" {
		t.Fatalf("AppendLive request = %+v", appendReq)
	}
	if artifactReq.ID != "artifact-1" || string(artifactReq.ImageData) != "\x01\x02\x03" || artifactReq.UsedOwnerToken {
		t.Fatalf("UpsertArtifact request = %+v", artifactReq)
	}
	if askReq.AskID != "ask-1" || askReq.At != 4.5 || !ownerAt.Equal(at) {
		t.Fatalf("optional request values lost: ask=%+v owner=%v", askReq, ownerAt)
	}

	plain := newTestCaptureBridge(t, fake)
	if _, ok := plain.(interface {
		AskFromCaptions(context.Context, string, string, float64) (recordingwire.LiveAsk, error)
	}); ok {
		t.Fatal("plain bridge faked AskFromCaptions support")
	}
	if _, ok := plain.(interface {
		MarkCaptureOwnerAsked(context.Context, string, time.Time) error
	}); ok {
		t.Fatal("plain bridge faked MarkCaptureOwnerAsked support")
	}
}

func TestCaptureBridgeStopWaitStopperFallback(t *testing.T) {
	fake := newCaptureFake(t, "token")
	fake.stopNotFound = true
	c := newTestCaptureBridge(t, fake)
	ctx := context.Background()
	called := 0
	c.RegisterWaitStopper(recordingwire.CaptureKindLark, func(context.Context, string) bool {
		called++
		return true
	})
	state, err := c.Stop(ctx, captureTestID)
	if err != nil || state != recordingwire.CaptureStopEnded || called != 1 {
		t.Fatalf("Stop fallback = %q, %v called=%d", state, err, called)
	}

	other := newCaptureFake(t, "token")
	other.stopNotFound = true
	plain := newTestCaptureBridge(t, other)
	plain.RegisterWaitStopper(recordingwire.CaptureKindLark, func(context.Context, string) bool { return false })
	if _, err := plain.Stop(ctx, captureTestID); !errors.Is(err, kbwire.ErrNotFound) {
		t.Fatalf("Stop without a winning stopper err = %v, want not found", err)
	}
}

func TestCaptureBridgeOpenFeedFramesAndClose(t *testing.T) {
	fake := newCaptureFake(t, "token")
	c := newTestCaptureBridge(t, fake)
	ctx := context.Background()
	readyCh := make(chan recordingwire.CaptureReady, 1)
	lineCh := make(chan recordingwire.CaptureLine, 4)
	errCh := make(chan string, 1)
	feed, err := c.OpenFeed(ctx, captureTestID, recordingwire.CaptureCallbacks{
		OnReady: func(ready recordingwire.CaptureReady) { readyCh <- ready },
		OnLine:  func(line recordingwire.CaptureLine) { lineCh <- line },
		OnError: func(code string, fatal bool) { errCh <- code },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.Start(nil); err != nil {
		t.Fatal(err)
	}
	select {
	case ready := <-readyCh:
		if ready.From != 1.5 || ready.Next != 2 {
			t.Fatalf("ready = %+v", ready)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ready callback timeout")
	}
	pcm := []byte{1, 0, 2, 0}
	if err := feed.Audio(pcm); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-lineCh:
		if line.Text != "hello" {
			t.Fatalf("line = %+v", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("line callback timeout")
	}
	if err := feed.Seek(3.5); err != nil {
		t.Fatal(err)
	}
	if err := feed.Role(4, "participant"); err != nil {
		t.Fatal(err)
	}
	if err := feed.Speaking(true, 5, "answer"); err != nil {
		t.Fatal(err)
	}
	feed.SetCanSpeak(true)
	feed.SetSpeakUnavailable(recordingwire.SpeakRealtimeRefused)
	if err := feed.End(recordingwire.CaptureEndAtCursor); err != nil {
		t.Fatalf("End: %v", err)
	}
	select {
	case <-feed.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("feed did not close after End")
	}
	if err := feed.Audio([]byte{1, 0}); err == nil {
		t.Fatal("Audio after End succeeded")
	}
	_ = feed.Close() // idempotent

	fake.mu.Lock()
	frames := append([]captureFeedFrame(nil), fake.feedFrames...)
	audio := append([][]byte(nil), fake.feedAudio...)
	endAt := fake.feedEndAt
	fake.mu.Unlock()
	if len(audio) != 1 || string(audio[0]) != string(pcm) {
		t.Fatalf("audio frames = %d", len(audio))
	}
	types := map[string]bool{}
	for _, frame := range frames {
		types[frame.Type] = true
	}
	for _, want := range []string{"start", "seek", "role", "speaking", "can_speak", "speak_unavailable", "end"} {
		if !types[want] {
			t.Fatalf("missing control frame %q in %+v", want, types)
		}
	}
	if endAt < 3.5 {
		t.Fatalf("End(-1) at = %v, want current cursor after seek", endAt)
	}
}

func TestCaptureBridgeFeedAbnormalCloseAndContextCancel(t *testing.T) {
	fake := newCaptureFake(t, "token")
	c := newTestCaptureBridge(t, fake)

	t.Run("abnormal close", func(t *testing.T) {
		ctx := context.Background()
		errCh := make(chan string, 1)
		feed, err := c.OpenFeed(ctx, "rec-abnormal", recordingwire.CaptureCallbacks{
			OnError: func(code string, fatal bool) { errCh <- code },
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := feed.Start(nil); err != nil {
			t.Fatal(err)
		}
		select {
		case code := <-errCh:
			if code == "" {
				t.Fatal("empty error code")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("error callback timeout")
		}
		select {
		case <-feed.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("feed done timeout")
		}
	})

	t.Run("context cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		feed, err := c.OpenFeed(ctx, "rec-cancel", recordingwire.CaptureCallbacks{})
		if err != nil {
			t.Fatal(err)
		}
		if err := feed.Start(nil); err != nil {
			t.Fatal(err)
		}
		cancel()
		select {
		case <-feed.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("feed did not stop after context cancellation")
		}
	})
}

func TestCaptureBridgeMeetingbookProjectionAndOptionalCapabilities(t *testing.T) {
	fake := newCaptureFake(t, "token")
	svc := meetingsessionapp.NewService(nil)
	raw := newTestCaptureBridge(t, fake, WithCaptureAskFromCaptions(), WithCaptureMarkOwnerAsked())
	wrapped := ProjectCapture(raw, func() *meetingsessionapp.Service { return svc })
	ctx := context.Background()

	if _, ok := wrapped.(interface {
		AskFromCaptions(context.Context, string, string, float64) (recordingwire.LiveAsk, error)
	}); !ok {
		t.Fatal("meetingbook wrapper lost AskFromCaptions")
	}
	if _, ok := wrapped.(interface {
		MarkCaptureOwnerAsked(context.Context, string, time.Time) error
	}); !ok {
		t.Fatal("meetingbook wrapper lost MarkCaptureOwnerAsked")
	}

	_, err := wrapped.Put(ctx, captureTestID, recordingwire.RecordingUpload{
		Title: "Projected",
		Capture: &recordingwire.MeetingCapture{
			Kind: recordingwire.CaptureKindLark, MeetingID: "external-1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	projection, ok := svc.CaptureOf(meetingsessionwire.DomainID(captureTestID))
	if !ok || projection.Title != "Projected" || projection.ExternalID != "external-1" {
		t.Fatalf("projection = %+v, ok=%v", projection, ok)
	}
	if state, err := wrapped.Stop(ctx, captureTestID); err != nil || state != recordingwire.CaptureStopEnded {
		t.Fatalf("wrapped Stop = %q, %v", state, err)
	}
	if _, ok := svc.CaptureOf(meetingsessionwire.DomainID(captureTestID)); ok {
		t.Fatal("Stop(ended) did not end the resident projection")
	}
	if _, err := wrapped.Put(ctx, captureTestID, recordingwire.RecordingUpload{
		Title:   "Projected",
		Capture: &recordingwire.MeetingCapture{Kind: recordingwire.CaptureKindLark},
	}); err != nil {
		t.Fatal(err)
	}

	// Closing the transport cannot affect the resident read model: these are
	// direct in-process reads with no bridge hop.
	if err := raw.(interface{ Close() error }).Close(); err != nil {
		t.Fatal(err)
	}
	if active := svc.ActiveCaptures(meetingsessionwire.CaptureSource(recordingwire.CaptureKindLark)); len(active) != 1 {
		t.Fatalf("active after bridge close = %+v", active)
	}
	svc.ProjectCaptureEnd(meetingsessionwire.DomainID(captureTestID))
	if _, ok := svc.CaptureOf(meetingsessionwire.DomainID(captureTestID)); ok {
		t.Fatal("direct projection end did not remove capture")
	}
}

func TestCaptureBridgeLocalCallbackRegistry(t *testing.T) {
	b, _, err := newCaptureBridge("unused.sock", "token")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx := context.Background()
	kind := recordingwire.CaptureKindLark
	rec := recordingwire.Recording{ID: recordingwire.ID(captureTestID)}
	minutes := recordingwire.Minutes{Title: "Minutes"}

	called := 0
	b.RegisterMinutesHandler(kind, func(_ context.Context, gotRec recordingwire.Recording, gotMinutes recordingwire.Minutes) bool {
		called++
		if gotRec.ID != rec.ID || gotMinutes.Title != minutes.Title {
			t.Fatalf("minutes callback = %+v %+v", gotRec, gotMinutes)
		}
		return true
	})
	if !b.DispatchMinutes(ctx, kind, rec, minutes) || called != 1 {
		t.Fatalf("matching minutes handler: handled=%v calls=%d", true, called)
	}
	if b.DispatchMinutes(ctx, recordingwire.CaptureKind("other"), rec, minutes) || called != 1 {
		t.Fatal("minutes handler leaked to another kind")
	}

	b.RegisterDocReader(kind, func(_ context.Context, in recordingwire.CaptureDocRead) (recordingwire.CaptureDoc, bool, error) {
		if in.URL != "https://example.test/doc" {
			t.Fatalf("doc read URL = %q", in.URL)
		}
		return recordingwire.CaptureDoc{Title: "Doc", Content: "body"}, true, nil
	})
	doc, ok, err := b.ReadCaptureDoc(ctx, kind, recordingwire.CaptureDocRead{URL: "https://example.test/doc"})
	if err != nil || !ok || doc.Title != "Doc" || doc.Content != "body" {
		t.Fatalf("readCaptureDoc = %+v, %v, %v", doc, ok, err)
	}
	if _, ok, err := b.ReadCaptureDoc(ctx, "other", recordingwire.CaptureDocRead{}); err != nil || ok {
		t.Fatalf("missing reader: ok=%v err=%v", ok, err)
	}

	b.RegisterMinutesHandler(kind, nil)
	b.RegisterDocReader(kind, nil)
	if b.DispatchMinutes(ctx, kind, rec, minutes) {
		t.Fatal("nil minutes handler did not remove registration")
	}
	if _, ok, err := b.ReadCaptureDoc(ctx, kind, recordingwire.CaptureDocRead{}); err != nil || ok {
		t.Fatalf("nil doc reader did not remove registration: ok=%v err=%v", ok, err)
	}
}

func TestCaptureBridgeWrongTokenIsClassified(t *testing.T) {
	fake := newCaptureFake(t, "right-token")
	c, err := NewCaptureBridge(fake.path, "wrong-token")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ActiveCaptures(context.Background(), "")
	var bridgeErr *CaptureBridgeError
	if !errors.As(err, &bridgeErr) {
		t.Fatalf("wrong-token error = %T %v", err, err)
	}
	if bridgeErr.Status() != http.StatusUnauthorized || bridgeErr.Code() != "unauthorized" {
		t.Fatalf("wrong-token classification = status %d code %q", bridgeErr.Status(), bridgeErr.Code())
	}
}
