//go:build !persona_without_recording && !persona_without_voice && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/modules/voice"
	"github.com/nwverse/persona/server/internal/modules/voice/voicetest"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/transcribejob"
)

// fakeMinutesModel answers JSONMax with canned minutes JSON and records every prompt sent to it.
type fakeMinutesModel struct {
	mu      sync.Mutex
	prompts []string
	reply   string
}

func (m *fakeMinutesModel) JSONMax(_ context.Context, _, user string, _ int, out any) error {
	m.mu.Lock()
	m.prompts = append(m.prompts, user)
	reply := m.reply
	m.mu.Unlock()
	return json.Unmarshal([]byte(reply), out)
}

func (m *fakeMinutesModel) lastPrompt() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.prompts) == 0 {
		return ""
	}
	return m.prompts[len(m.prompts)-1]
}

// captureE2EHost wires recordinghost.Host to a real kb.Engine and a real voice extension httptest.Server.
type captureE2EHost struct {
	recordinghost.Host // nil for methods unused by capture/transcription/minutes

	t                 *testing.T
	runCtx            context.Context
	kbDir             string
	eng               *kb.Engine
	voiceURL          string
	model             *fakeMinutesModel
	wakeCh            chan struct{}
	infoErr           error
	mu                sync.Mutex
	readyKnown        bool
	readyOK           bool
	channelsPushedCnt int
	knobs             *recordingwire.Knobs
}

func (h *captureE2EHost) Logf(format string, args ...any) { h.t.Logf(format, args...) }
func (h *captureE2EHost) Handle(string, http.HandlerFunc) {}
func (h *captureE2EHost) RunCtx() context.Context         { return h.runCtx }
func (h *captureE2EHost) Hello(context.Context) assistantwire.Hello {
	return assistantwire.Hello{}
}
func (h *captureE2EHost) Event(context.Context, map[string]any) {}

// captureE2EKnobs are the short timings the capture/transcription e2e tests run with. finalGapWait starts at zero and
// TestLarkMeetingEndToEndAutoLeaveAloneNoAudioMinutesPromptly raises it to the real 30 minutes through the knobs.
func captureE2EKnobs() *recordingwire.Knobs {
	return recordingwire.NewKnobs(
		map[string]time.Duration{
			"audioStartWait":   2 * time.Second,
			"audioAckEvery":    30 * time.Millisecond,
			"audioPingEvery":   time.Minute,
			"audioEndWait":     5 * time.Second,
			"fallbackAfter":    300 * time.Millisecond,
			"jobRetry":         200 * time.Millisecond,
			"jobReadyWait":     3 * time.Second,
			"jobIdle":          time.Minute,
			"jobDoneWait":      5 * time.Second,
			"jobAwayIdle":      10 * time.Second,
			"echoHoldMost":     time.Minute,
			"hubSegmentsEvery": 50 * time.Millisecond,
			"hubTick":          10 * time.Millisecond,
			"interimShown":     10 * time.Second,
			"finalEvery":       time.Hour,
			"finalGapWait":     0,
			"stopGrace":        150 * time.Millisecond,
		}, map[string][]time.Duration{"finalRetries": {0, 0}, "finalUnreachableRetries": {0, 0}}, nil, nil)
}
func (h *captureE2EHost) Lang(context.Context) i18n.Lang            { return i18n.En }
func (h *captureE2EHost) AppLang(context.Context, string) i18n.Lang { return i18n.En }
func (h *captureE2EHost) Location(context.Context) *time.Location   { return time.UTC }
func (h *captureE2EHost) Owner(context.Context) string              { return "Alex" }
func (h *captureE2EHost) WebBase(context.Context) string            { return "https://example.com" }
func (h *captureE2EHost) MainSession(context.Context) (string, string) {
	return "box", "main"
}
func (h *captureE2EHost) AttendeeMachine(context.Context, string) (bool, bool) { return false, false }
func (h *captureE2EHost) MeetingPolicy(context.Context) recordingwire.MeetingPolicy {
	return recordingwire.MeetingPolicy{}
}
func (h *captureE2EHost) MeetingStore(context.Context) (recordingwire.MeetingStore, error) {
	return h.eng, nil
}
func (h *captureE2EHost) KBWake() {
	select {
	case h.wakeCh <- struct{}{}:
	default:
	}
}
func (h *captureE2EHost) KBReadOnly(context.Context) bool { return false }
func (h *captureE2EHost) KBConnected() bool               { return true }
func (h *captureE2EHost) Setting(context.Context, string, any) (bool, error) {
	return false, nil
}
func (h *captureE2EHost) PutSetting(context.Context, string, any) error { return nil }
func (h *captureE2EHost) Notify(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{OK: true, Devices: new(1)}, nil
}
func (h *captureE2EHost) NoteCard(context.Context, string, assistantwire.Notification, assistantwire.NotifyResult) {
}
func (h *captureE2EHost) ChannelsPushed(string, string, string, string) {
	h.mu.Lock()
	h.channelsPushedCnt++
	h.mu.Unlock()
}
func (h *captureE2EHost) FeishuPushKeyed(context.Context, string, string, string, string, string) error {
	return nil
}
func (h *captureE2EHost) ChannelPushTo(context.Context, string, string, string, string, string, func(string) bool) (map[string]error, error) {
	return nil, nil
}
func (h *captureE2EHost) ActionTodos(context.Context, []recordingwire.MinutesAction, []string, string, string, int, func(recordingwire.MinutesAction) string) ([]any, map[string]string, map[string]string, error) {
	return nil, nil, nil, nil
}
func (h *captureE2EHost) ActionTodo(context.Context, string) string { return "" }
func (h *captureE2EHost) MeetingAnswerModel() recordingwire.Model   { return h.model }

func (h *captureE2EHost) TranscriptionTarget(context.Context) (string, string, error) {
	return "voice/" + voice.TranscriptionContribution, "voice/" + voice.TranscriptionContribution, nil
}

func (h *captureE2EHost) TranscriptionInfo(ctx context.Context, _ string) (extwire.TranscriptionInfo, error) {
	if h.infoErr != nil {
		return extwire.TranscriptionInfo{}, h.infoErr
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.voiceURL+"/transcription/"+voice.TranscriptionContribution+"/info", nil)
	if err != nil {
		return extwire.TranscriptionInfo{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return extwire.TranscriptionInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return extwire.TranscriptionInfo{}, errors.New("transcription info: " + resp.Status)
	}
	var info extwire.TranscriptionInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return extwire.TranscriptionInfo{}, err
	}
	return info, nil
}

func (h *captureE2EHost) DialJob(ctx context.Context, _ string) (*transcribejob.Conn, error) {
	wsURL := "ws" + strings.TrimPrefix(h.voiceURL, "http") + "/transcription/" + voice.TranscriptionContribution + "/ws"
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return nil, err
	}
	return transcribejob.New(c, nil), nil
}

func (h *captureE2EHost) TranscriptionReadyAwait() bool {
	info, err := h.TranscriptionInfo(context.Background(), "")
	ok := err == nil && info.Setup == "" && info.Protocol == extwire.TranscriptionProtocol &&
		slices.Contains(info.Features, extwire.TranscriptionLive)
	h.mu.Lock()
	h.readyKnown, h.readyOK = true, ok
	h.mu.Unlock()
	return ok
}

func (h *captureE2EHost) transcriptionReady() bool {
	h.mu.Lock()
	known, ok := h.readyKnown, h.readyOK
	h.mu.Unlock()
	if known {
		return ok
	}
	return h.TranscriptionReadyAwait()
}

type captureE2EEnv struct {
	host    *captureE2EHost
	layer   recordinghost.Layer
	ext     *extmgr.Manager
	cap     recordinghost.Capture
	workers sync.WaitGroup
}

func newCaptureE2EEnv(t *testing.T, voiceCfg voice.Config, minutesJSON string) *captureE2EEnv {
	t.Helper()
	voicePl := voice.New(voiceCfg, "http://127.0.0.1:1", "test-token", log.New(io.Discard, "", 0))
	voiceSrv := httptest.NewServer(voicePl.Handler())
	t.Cleanup(voiceSrv.Close)

	runCtx, cancelRun := context.WithCancel(context.Background())
	kbDir := filepath.Join(t.TempDir(), "kb")
	st, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatalf("kb.NewStore: %v", err)
	}
	model := &fakeMinutesModel{reply: minutesJSON}
	host := &captureE2EHost{
		t:        t,
		runCtx:   runCtx,
		kbDir:    kbDir,
		voiceURL: voiceSrv.URL,
		model:    model,
		wakeCh:   make(chan struct{}, 16),
		knobs:    captureE2EKnobs(),
	}
	layer, ok := recordinghost.New(moduleswitch.Set{}, host, host.knobs)
	if !ok {
		t.Fatal("recordinghost.New returned false with recording module built in")
	}
	eng := &kb.Engine{
		Store:              st,
		Logf:               t.Logf,
		TranscriptionReady: host.transcriptionReady,
		ModelFor:           func(string) kb.Model { return model },
	}
	host.eng = eng
	eng.HookRecording(layer.Hook)
	eng.ObserveChanges()

	// Wire through extmgr exactly as assistant/main.go does, verifying core/extmgr callers obtain Capture cleanly.
	ext := extmgr.New(extmgr.Options{
		Dir:              t.TempDir(),
		Config:           &extmgr.Config{},
		RecordingCapture: layer.Capture,
		Logf:             t.Logf,
	})
	cap := ext.RecordingCapture()
	if cap == nil {
		t.Fatal("extmgr.Manager.RecordingCapture() returned nil")
	}

	env := &captureE2EEnv{host: host, layer: layer, ext: ext, cap: cap}
	t.Cleanup(func() {
		cancelRun()
		env.workers.Wait()
		wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := layer.Wait(wctx); err != nil {
			t.Errorf("recording layer Wait: %v", err)
		}
	})
	return env
}

// TestRecordingCaptureDecoratorPreservesOptionalCapabilities wraps the real recording capturePort through the
// meetingbook projection decorator exactly as the assistant composition does, and verifies the two optional methods
// the Lark meeting bot type-asserts (captions_ask.go captionAsker, owner_identity.go ownerMarker) survive the wrap.
// PR #35095's decorator embedded only the base interface and hid both, disabling caption questions and owner-asked
// persistence.
func TestRecordingCaptureDecoratorPreservesOptionalCapabilities(t *testing.T) {
	env := newCaptureE2EEnv(t, voice.Config{}, `{}`)
	raw := env.layer.Capture()
	if raw == nil {
		t.Fatal("layer.Capture() returned nil")
	}
	wrapped := meetingbook.ProjectCapture(raw, func() *meetingsessionapp.Service {
		return meetingsessionapp.NewService(nil)
	})

	type captionAsker interface {
		AskFromCaptions(context.Context, string, string, float64) (recordingwire.LiveAsk, error)
	}
	type ownerMarker interface {
		MarkCaptureOwnerAsked(context.Context, string, time.Time) error
	}
	if _, ok := wrapped.(captionAsker); !ok {
		t.Fatalf("wrapped real capture %T loses AskFromCaptions", wrapped)
	}
	if _, ok := wrapped.(ownerMarker); !ok {
		t.Fatalf("wrapped real capture %T loses MarkCaptureOwnerAsked", wrapped)
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-tick.C
	}
}

// End-to-end in-process capture with the real voice module's fake transcription dialect (PERSONA_VOICE_FAKE_TRANSCRIPT):
// drives PCM through recordinghost.Capture (obtained via extmgr), asserts live captions & sentences, End,
// the replay final pass, minutes generation and post-minutes audio cleanup.
func TestCapturePortEndToEndFakeTranscriptionDialect(t *testing.T) {
	script := []voicetest.Line{
		{Start: 0.5, End: 2.5, Text: "We keep the capture port inside the server."},
		{Start: 3.5, End: 5.5, Text: "Alice owns the Lark session recovery."},
	}
	scriptJSON, err := json.Marshal([]map[string]any{
		{"start": script[0].Start, "end": script[0].End, "text": script[0].Text},
		{"start": script[1].Start, "end": script[1].End, "text": script[1].Text},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_VOICE_FAKE_TRANSCRIPT", string(scriptJSON))

	env := newCaptureE2EEnv(t,
		voice.Config{Providers: []voice.Provider{{ID: "dev", Dialect: voice.DialectFake}}},
		`{"title":"Capture port review","decisions":[{"text":"Keep the capture port inside the server","line":1}],"actions":[{"who":"Alice","what":"Build session recovery","line":2}]}`)

	// Start the real FinalPasses background loop and a minutes worker woken by KBWake.
	env.workers.Go(func() { env.layer.FinalPasses(env.host.runCtx) })
	env.workers.Go(func() {
		for {
			select {
			case <-env.host.runCtx.Done():
				return
			case <-env.host.wakeCh:
				env.host.eng.RecordingProvider().WriteMinutes(env.host.runCtx, 10)
			}
		}
	})

	ctx := context.Background()
	id := "a1a1a1a1-a1a1-4a1a-8a1a-a1a1a1a1a1a1"
	started := time.Now().UTC().Add(-time.Minute)

	u1 := recordingwire.RecordingUpload{
		Revision:      1,
		StartedAt:     started,
		Duration:      0,
		Language:      "en-US",
		Device:        recordingwire.DeviceLark,
		Title:         "Capture port review",
		Kind:          recordingwire.RecordingMeeting,
		Calendar:      &recordingwire.RecordingCalendar{Title: "Capture port review", Attendees: []string{"Alice", "Bo"}},
		Segments:      []kbwire.RecordingSegment{},
		Transcription: recordingwire.TranscriptionHub,
		Capture: &recordingwire.MeetingCapture{
			Kind:      recordingwire.CaptureKindLark,
			MeetingID: "789012",
			MeetingNo: "456789012",
			BotOpenID: "ou_bot_e2e",
			PageToken: "page_1",
			JoinedAt:  started,
		},
	}
	u1.SetRoom(recordingwire.AttendanceListener)

	put, err := env.cap.Put(ctx, id, u1)
	if err != nil || put.Status != recordingwire.RecordingStored || put.Transcription != recordingwire.TranscriptionHub {
		t.Fatalf("Capture.Put initial: %+v %v", put, err)
	}
	if err := env.cap.UpdateCapturePageToken(ctx, id, "page_2"); err != nil {
		t.Fatalf("UpdateCapturePageToken: %v", err)
	}
	active, err := env.cap.ActiveCaptures(ctx, recordingwire.CaptureKindLark)
	if err != nil || len(active) != 1 || active[0].Capture.PageToken != "page_2" {
		t.Fatalf("ActiveCaptures before end: %+v %v", active, err)
	}

	var mu sync.Mutex
	var gotReady bool
	var gotAcks []float64
	var gotInterims []string
	var gotLines []recordingwire.CaptureLine

	feed, err := env.cap.OpenFeed(ctx, id, recordinghost.CaptureCallbacks{
		OnReady: func(recordinghost.CaptureReady) {
			mu.Lock()
			gotReady = true
			mu.Unlock()
		},
		OnAck: func(at float64) {
			mu.Lock()
			gotAcks = append(gotAcks, at)
			mu.Unlock()
		},
		OnInterim: func(_ float64, text string) {
			mu.Lock()
			gotInterims = append(gotInterims, text)
			mu.Unlock()
		},
		OnLine: func(l recordinghost.CaptureLine) {
			mu.Lock()
			gotLines = append(gotLines, l)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("OpenFeed: %v", err)
	}
	if err := feed.Start(nil); err != nil {
		t.Fatalf("feed.Start: %v", err)
	}
	waitUntil(t, "OnReady callback", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return gotReady
	})

	// Stream 16.5 seconds of 16 kHz mono PCM16 (covering both scripted sentences plus silence so the fake
	// dialect's 15 s live window closes immediately and emits live sentences before End).
	pcm := voicetest.PCM(voicetest.Script{Sentences: script}, 16.5)
	const chunk = 3200 // 100 ms
	for off := 0; off < len(pcm); off += chunk {
		if err := feed.Audio(pcm[off:min(off+chunk, len(pcm))]); err != nil {
			t.Fatalf("feed.Audio: %v", err)
		}
	}

	waitUntil(t, "live lines and interims from fake dialect", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(gotLines) == 2 && len(gotInterims) > 0
	})
	mu.Lock()
	liveTexts := []string{gotLines[0].Text, gotLines[1].Text}
	mu.Unlock()
	if !slices.Equal(liveTexts, []string{script[0].Text, script[1].Text}) {
		t.Fatalf("live lines = %q, want %q", liveTexts, []string{script[0].Text, script[1].Text})
	}

	if err := feed.End(recordingwire.CaptureEndAtCursor); err != nil {
		t.Fatalf("feed.End: %v", err)
	}
	<-feed.Done()
	mu.Lock()
	acksCount := len(gotAcks)
	mu.Unlock()
	if acksCount == 0 {
		t.Fatal("expected at least one OnAck callback")
	}

	// Upload complete state (with Lark captions as device fallback/reference segments).
	endTime := started.Add(16500 * time.Millisecond)
	u2 := u1
	u2.Revision = 2
	u2.Duration = 16.5
	u2.Complete = true
	u2.EndedAt = &endTime
	u2.Capture = nil
	u2.Segments = []kbwire.RecordingSegment{
		{Start: 0.5, End: 2.5, Text: "We keep capture port in server."},
		{Start: 3.5, End: 5.5, Text: "Alice owns Lark recovery."},
	}
	if put, err := env.cap.Put(ctx, id, u2); err != nil || put.Status != recordingwire.RecordingStored {
		t.Fatalf("Capture.Put complete: %+v %v", put, err)
	}
	if active, err := env.cap.ActiveCaptures(ctx, recordingwire.CaptureKindLark); err != nil || len(active) != 0 {
		t.Fatalf("ActiveCaptures after complete: %+v %v", active, err)
	}

	// MinutesReady is published before the writer removes the audio and records AudioGoneAt.
	waitUntil(t, "final pass, minutes and audio cleanup", func() bool {
		r, ok := env.host.eng.Store.Recording(id)
		if !ok || r.Conv == nil || r.Conv.Transcription == nil {
			return false
		}
		return r.Conv.Transcription.State == recordingwire.TranscriptionFinal &&
			r.MinutesState == recordingwire.MinutesReady && !r.Conv.Transcription.AudioGoneAt.IsZero()
	})

	// Verify final transcript, minutes prompt input, persisted capture block, and audio cleanup.
	ht, err := env.host.eng.HubTranscript(id)
	if err != nil || ht.Pass != recordingwire.HubPassFinal || len(ht.Segments) != 2 {
		t.Fatalf("final hub transcript: %+v %v", ht, err)
	}
	if got := []string{ht.Segments[0].Text, ht.Segments[1].Text}; !slices.Equal(got, []string{script[0].Text, script[1].Text}) {
		t.Fatalf("final transcript texts = %q", got)
	}
	prompt := env.host.model.lastPrompt()
	if !strings.Contains(prompt, script[0].Text) || !strings.Contains(prompt, script[1].Text) {
		t.Fatalf("minutes prompt did not contain final transcript lines:\n%s", prompt)
	}
	rec, ok := env.host.eng.Store.Recording(id)
	if !ok || rec.Device != recordingwire.DeviceLark || rec.Conv == nil || rec.Conv.Capture == nil || rec.Conv.Capture.PageToken != "page_2" {
		t.Fatalf("recording metadata after final minutes: %+v", rec)
	}
	audioDir := filepath.Join(env.host.kbDir, recordingwire.KindRecording, id, "attachments", "audio")
	if _, err := os.Stat(audioDir); !os.IsNotExist(err) {
		t.Fatalf("expected audio directory removed after final minutes, stat err = %v", err)
	}
}

// Device fallback when hub transcription is not ready (voice server has no configured provider) and Stop flows.
func TestCapturePortEndToEndFallbackAndStop(t *testing.T) {
	t.Run("device fallback when hub transcription not ready", func(t *testing.T) {
		env := newCaptureE2EEnv(t,
			voice.Config{}, // no providers -> Setup non-empty -> hub transcription unavailable
			`{"title":"Fallback meeting","decisions":[{"text":"Proceed with captions","line":1}]}`)

		ctx := context.Background()
		id := "b2b2b2b2-b2b2-4b2b-8b2b-b2b2b2b2b2b2"
		started := time.Now().UTC().Add(-time.Minute)

		u := recordingwire.RecordingUpload{
			Revision:      1,
			StartedAt:     started,
			Duration:      10,
			Language:      "en-US",
			Device:        recordingwire.DeviceLark,
			Title:         "Fallback meeting",
			Kind:          recordingwire.RecordingMeeting,
			Segments:      []kbwire.RecordingSegment{{Start: 1, End: 3, Text: "Caption text from Lark."}},
			Transcription: recordingwire.TranscriptionHub,
			Capture: &recordingwire.MeetingCapture{
				Kind:      recordingwire.CaptureKindLark,
				MeetingID: "789013",
				MeetingNo: "456789013",
				BotOpenID: "ou_bot_e2e",
				JoinedAt:  started,
			},
		}
		u.SetRoom(recordingwire.AttendanceListener)

		put, err := env.cap.Put(ctx, id, u)
		if err != nil {
			t.Fatalf("Put: %v", err)
		}
		if put.Transcription != recordingwire.TranscriptionDevice || put.TranscriptionProblem != recordingwire.TranscriptionUnavailable {
			t.Fatalf("expected device fallback, got %+v", put)
		}
		if _, err := env.cap.OpenFeed(ctx, id, recordinghost.CaptureCallbacks{}); !errors.Is(err, recordingwire.ErrNotHub) {
			t.Fatalf("OpenFeed in device mode: %v, want ErrNotHub", err)
		}

		endTime := started.Add(10 * time.Second)
		u.Revision = 2
		u.Complete = true
		u.EndedAt = &endTime
		u.Capture = nil
		if _, err := env.cap.Put(ctx, id, u); err != nil {
			t.Fatalf("complete Put: %v", err)
		}
		if n := env.host.eng.RecordingProvider().WriteMinutes(ctx, 10); n != 1 {
			t.Fatalf("WriteMinutes = %d, want 1", n)
		}
		if !strings.Contains(env.host.model.lastPrompt(), "Caption text from Lark.") {
			t.Fatalf("minutes prompt missing fallback captions:\n%s", env.host.model.lastPrompt())
		}
	})

	t.Run("stop tells active feed and ends inactive recording", func(t *testing.T) {
		t.Setenv("PERSONA_VOICE_FAKE_TRANSCRIPT", `[{"start":0.5,"end":2.0,"text":"Stopping soon."}]`)
		env := newCaptureE2EEnv(t,
			voice.Config{Providers: []voice.Provider{{ID: "dev", Dialect: voice.DialectFake}}},
			`{"title":"Stopped meeting","decisions":[]}`)

		ctx := context.Background()
		id := "c3c3c3c3-c3c3-4c3c-8c3c-c3c3c3c3c3c3"
		started := time.Now().UTC().Add(-time.Minute)
		u := recordingwire.RecordingUpload{
			Revision:      1,
			StartedAt:     started,
			Language:      "en-US",
			Device:        recordingwire.DeviceLark,
			Title:         "Stopped meeting",
			Kind:          recordingwire.RecordingMeeting,
			Segments:      []kbwire.RecordingSegment{},
			Transcription: recordingwire.TranscriptionHub,
			Capture: &recordingwire.MeetingCapture{
				Kind:      recordingwire.CaptureKindLark,
				MeetingID: "789014",
				MeetingNo: "456789014",
				BotOpenID: "ou_bot_e2e",
				JoinedAt:  started,
			},
		}
		u.SetRoom(recordingwire.AttendanceListener)
		if _, err := env.cap.Put(ctx, id, u); err != nil {
			t.Fatalf("Put: %v", err)
		}

		readyCh := make(chan struct{}, 1)
		stopCh := make(chan struct{}, 1)
		feed, err := env.cap.OpenFeed(ctx, id, recordinghost.CaptureCallbacks{
			OnReady: func(recordinghost.CaptureReady) {
				select {
				case readyCh <- struct{}{}:
				default:
				}
			},
			OnStop: func() {
				select {
				case stopCh <- struct{}{}:
				default:
				}
			},
		})
		if err != nil {
			t.Fatalf("OpenFeed: %v", err)
		}
		if err := feed.Start(nil); err != nil {
			t.Fatalf("Start: %v", err)
		}
		select {
		case <-readyCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for OnReady")
		}
		if err := feed.Audio(make([]byte, 3200)); err != nil {
			t.Fatalf("Audio: %v", err)
		}

		state, err := env.cap.Stop(ctx, id)
		if err != nil || state != recordingwire.CaptureStopStopping {
			t.Fatalf("Stop with active feed: state=%q err=%v", state, err)
		}
		select {
		case <-stopCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for OnStop")
		}
		if err := feed.End(recordingwire.CaptureEndAtCursor); err != nil {
			t.Fatalf("End after OnStop: %v", err)
		}
		endTime := started.Add(time.Second)
		u.Revision = 2
		u.Duration = 1
		u.Complete = true
		u.EndedAt = &endTime
		u.Capture = nil
		if _, err := env.cap.Put(ctx, id, u); err != nil {
			t.Fatalf("Put complete: %v", err)
		}
		if state, err := env.cap.Stop(ctx, id); err != nil || state != recordingwire.CaptureStopEnded {
			t.Fatalf("Stop after complete: state=%q err=%v", state, err)
		}

		// Without an open feed, Stop ends immediately.
		id2 := "d4d4d4d4-d4d4-4d4d-8d4d-d4d4d4d4d4d4"
		u2 := u
		u2.Revision = 1
		u2.Complete = false
		u2.EndedAt = nil
		u2.Capture = &recordingwire.MeetingCapture{
			Kind:      recordingwire.CaptureKindLark,
			MeetingID: "789015",
			MeetingNo: "456789015",
			BotOpenID: "ou_bot_e2e",
			JoinedAt:  started,
		}
		if _, err := env.cap.Put(ctx, id2, u2); err != nil {
			t.Fatalf("Put id2: %v", err)
		}
		if state, err := env.cap.Stop(ctx, id2); err != nil || state != recordingwire.CaptureStopEnded {
			t.Fatalf("Stop without feed: state=%q err=%v", state, err)
		}
		if active, err := env.cap.ActiveCaptures(ctx, recordingwire.CaptureKindLark); err != nil || len(active) != 0 {
			t.Fatalf("ActiveCaptures after stops: %+v %v", active, err)
		}
	})
}
