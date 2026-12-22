package openaispeech

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
)

func makeTonePCM(d time.Duration, amp int16) []byte {
	n := int(durationToSamples(d))
	pcm := make([]byte, n*2)
	for i := 0; i < n; i++ {
		v := int16(float64(amp) * math.Sin(2*math.Pi*440*float64(i)/sampleRate))
		binary.LittleEndian.PutUint16(pcm[2*i:2*i+2], uint16(v))
	}
	return pcm
}

func makeSilencePCM(d time.Duration) []byte {
	return make([]byte, int(durationToSamples(d))*2)
}

func dialTestWS(t *testing.T, pl *Plugin) (*websocket.Conn, func()) {
	t.Helper()
	ts := httptest.NewServer(pl.Handler())
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/transcription/openai/ws"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	cancel()
	if err != nil {
		ts.Close()
		t.Fatalf("dial ws: %v", err)
	}
	return conn, func() {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		ts.Close()
	}
}

func sendFrame(t *testing.T, conn *websocket.Conn, f wire.TranscriptionFrame) {
	t.Helper()
	raw, _ := json.Marshal(f)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("write frame %s: %v", f.Type, err)
	}
}

func sendAudio(t *testing.T, conn *websocket.Conn, pcm []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageBinary, pcm); err != nil {
		t.Fatalf("write audio: %v", err)
	}
}

func readFrame(t *testing.T, conn *websocket.Conn) wire.TranscriptionFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	var f wire.TranscriptionFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("unmarshal frame %q: %v", raw, err)
	}
	return f
}

func TestTranscriptionInfo(t *testing.T) {
	plEmpty := newPlugin(settingsForm{}, "", "en", nil)
	rec := httptest.NewRecorder()
	plEmpty.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/transcription/openai/info", nil))
	var info wire.TranscriptionInfo
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	if info.Protocol != 1 || info.Setup != setupURL {
		t.Fatalf("unconfigured info=%+v", info)
	}

	plReady := newPlugin(settingsForm{STTURL: "http://127.0.0.1:8000/v1"}, "", "en", nil)
	rec = httptest.NewRecorder()
	plReady.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/transcription/openai/info", nil))
	info = wire.TranscriptionInfo{}
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	if info.Protocol != 1 || info.Setup != "" || len(info.Features) != 3 {
		t.Fatalf("ready info=%+v", info)
	}
}

func TestLiveTranscriptionVADSplitFlushAndGlossary(t *testing.T) {
	var (
		mu         sync.Mutex
		calls      int
		gotPrompts []string
		gotAuths   []string
	)
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(4 << 20)
		mu.Lock()
		calls++
		n := calls
		gotPrompts = append(gotPrompts, r.FormValue("prompt"))
		gotAuths = append(gotAuths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":     "First utterance.",
				"duration": 1.2,
				"segments": []map[string]any{{"start": 0.1, "end": 0.6, "text": "First utterance."}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":     "Second utterance.",
				"duration": 0.6,
				"segments": []map[string]any{{"start": 0.0, "end": 0.5, "text": "Second utterance."}},
			})
		}
	}))
	defer sttSrv.Close()

	pl := newPlugin(settingsForm{
		STTURL:   sttSrv.URL + "/v1",
		STTModel: "whisper-1",
		Advanced: advancedSettings{VADSilenceMS: 400, LiveWindowS: 10},
	}, "", "en", nil)

	conn, closeWS := dialTestWS(t, pl)
	defer closeWS()

	sendFrame(t, conn, wire.TranscriptionFrame{
		Type:     wire.TFStart,
		Mode:     wire.TranscriptionLive,
		Glossary: []string{"Persona", "Whisper"},
	})
	ready := readFrame(t, conn)
	if ready.Type != wire.TFReady {
		t.Fatalf("first frame=%+v, want ready", ready)
	}

	// Leading 1.0 s silence (trimmed to 0.2 s pre-roll), 0.5 s speech, 0.5 s pause -> triggers chunk 1.
	sendAudio(t, conn, makeSilencePCM(1*time.Second))
	sendAudio(t, conn, makeTonePCM(500*time.Millisecond, 2500))
	sendAudio(t, conn, makeSilencePCM(500*time.Millisecond))

	// Wait for first sentence from VAD split.
	var sentences []wire.TranscriptionFrame
	for len(sentences) < 1 {
		f := readFrame(t, conn)
		if f.Type == wire.TFSentence {
			sentences = append(sentences, f)
		}
	}
	if *sentences[0].Text != "First utterance." {
		t.Fatalf("sentence[0]=%+v", sentences[0])
	}
	// Pre-roll starts at 0.8s (1.0s silence - 0.2s pre-roll), segment offset +0.1s -> ~0.9s.
	if *sentences[0].Start < 0.85 || *sentences[0].Start > 0.95 {
		t.Fatalf("unexpected sentence[0] start=%.3f, want ~0.9", *sentences[0].Start)
	}

	// Send second speech without pause, then flush -> must emit sentence 2 BEFORE flushed.
	sendAudio(t, conn, makeTonePCM(400*time.Millisecond, 2500))
	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFFlush})

	sawFlushed := false
	for !sawFlushed {
		f := readFrame(t, conn)
		switch f.Type {
		case wire.TFSentence:
			sentences = append(sentences, f)
		case wire.TFFlushed:
			if len(sentences) < 2 {
				t.Fatalf("flushed arrived before sentence 2")
			}
			sawFlushed = true
		}
	}
	if *sentences[1].Text != "Second utterance." {
		t.Fatalf("sentence[1]=%+v", sentences[1])
	}

	// End cleanly -> usage + done.
	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})
	sawUsage, sawDone := false, false
	for !sawDone {
		f := readFrame(t, conn)
		switch f.Type {
		case wire.TFUsage:
			sawUsage = f.Sessions == 2 && f.Seconds > 0
		case wire.TFDone:
			sawDone = true
		}
	}
	if !sawUsage {
		t.Fatal("missing usage frame before done")
	}

	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("stt calls=%d, want 2", calls)
	}
	for i, p := range gotPrompts {
		if p != "Persona, Whisper" {
			t.Errorf("call %d prompt=%q, want Persona, Whisper", i, p)
		}
		if gotAuths[i] != "" {
			t.Errorf("call %d auth=%q, want empty (keyless)", i, gotAuths[i])
		}
	}
}

func TestLiveMaxUtteranceWindowAndAuthError(t *testing.T) {
	t.Run("max window splits continuous speech", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"continuous speech"}`))
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{
			STTURL:   srv.URL + "/v1",
			Advanced: advancedSettings{LiveWindowS: 3},
		}, "", "en", nil)

		conn, closeWS := dialTestWS(t, pl)
		defer closeWS()

		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
		if f := readFrame(t, conn); f.Type != wire.TFReady {
			t.Fatalf("expected ready, got %+v", f)
		}
		// 3.5 seconds of continuous speech without silence triggers max window at 3s and remainder on end.
		sendAudio(t, conn, makeTonePCM(3500*time.Millisecond, 2500))
		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})

		count := 0
		for {
			f := readFrame(t, conn)
			if f.Type == wire.TFSentence {
				count++
			}
			if f.Type == wire.TFDone {
				break
			}
		}
		if count != 2 || calls.Load() != 2 {
			t.Fatalf("sentences=%d calls=%d, want 2 each", count, calls.Load())
		}
	})

	t.Run("401 produces fatal upstream_forbidden", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{STTURL: srv.URL + "/v1"}, "bad-key", "en", nil)
		conn, closeWS := dialTestWS(t, pl)
		defer closeWS()

		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
		_ = readFrame(t, conn) // ready
		sendAudio(t, conn, makeTonePCM(500*time.Millisecond, 2500))
		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})

		f := readFrame(t, conn)
		if f.Type != wire.TFError || !f.Fatal || f.Code != wire.TEUpstreamForbidden {
			t.Fatalf("got %+v, want fatal upstream_forbidden", f)
		}
	})

	t.Run("missing stt_url produces fatal no_upstream", func(t *testing.T) {
		pl := newPlugin(settingsForm{}, "", "en", nil)
		conn, closeWS := dialTestWS(t, pl)
		defer closeWS()

		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
		f := readFrame(t, conn)
		if f.Type != wire.TFError || !f.Fatal || f.Code != wire.TENoUpstream {
			t.Fatalf("got %+v, want fatal no_upstream", f)
		}
	})
}

func TestReplayModeWindowsKeptAndRetries(t *testing.T) {
	origWin, origMost, origPause, origDelays := replayWindow, replayWindowMost, replayPause, retryDelays
	replayWindow = 1 * time.Second
	replayWindowMost = 1500 * time.Millisecond
	replayPause = 200 * time.Millisecond
	retryDelays = []time.Duration{0, 0, 0}
	t.Cleanup(func() {
		replayWindow, replayWindowMost, replayPause, retryDelays = origWin, origMost, origPause, origDelays
	})

	t.Run("windows with reference kept fallback and seek", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				// Return empty text on window 1 so reference keeps live transcript.
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":     "After seek.",
				"duration": 1.0,
				"segments": []map[string]any{{"start": 0.1, "end": 0.8, "text": "After seek."}},
			})
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{STTURL: srv.URL + "/v1"}, "", "en", nil)
		conn, closeWS := dialTestWS(t, pl)
		defer closeWS()

		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionReplay, Speed: 4})
		if f := readFrame(t, conn); f.Type != wire.TFReady {
			t.Fatalf("got %+v, want ready", f)
		}
		// Live transcript of record covering [0, 1.2s).
		sendFrame(t, conn, wire.TranscriptionFrame{
			Type: wire.TFReference,
			From: wire.F(0.0),
			To:   wire.F(1.2),
			Text: wire.F("Existing live transcript line"),
		})
		sendAudio(t, conn, makeTonePCM(1*time.Second, 2500))
		sendAudio(t, conn, makeSilencePCM(200*time.Millisecond))
		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFSeek, At: wire.F(10.0)})
		sendAudio(t, conn, makeTonePCM(800*time.Millisecond, 2500))
		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})

		var windows []wire.TranscriptionFrame
		var sentences []wire.TranscriptionFrame
		for {
			f := readFrame(t, conn)
			switch f.Type {
			case wire.TFWindow:
				windows = append(windows, f)
			case wire.TFSentence:
				sentences = append(sentences, f)
			case wire.TFDone:
				goto done
			}
		}
	done:
		if len(windows) != 2 {
			t.Fatalf("windows=%+v, want 2", windows)
		}
		if !windows[0].Kept {
			t.Fatalf("window[0] should have kept=true when reference had text and STT returned empty: %+v", windows[0])
		}
		if windows[1].Kept || *windows[1].From != 10.0 {
			t.Fatalf("window[1]=%+v", windows[1])
		}
		if len(sentences) != 1 || *sentences[0].Text != "After seek." || *sentences[0].Start != 10.1 {
			t.Fatalf("sentences=%+v", sentences)
		}
	})

	t.Run("transient 503 retries and recovers", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`busy`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"Recovered line"}`))
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{STTURL: srv.URL + "/v1"}, "", "en", nil)
		conn, closeWS := dialTestWS(t, pl)
		defer closeWS()

		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionReplay, Speed: 4})
		_ = readFrame(t, conn) // ready
		sendAudio(t, conn, makeTonePCM(600*time.Millisecond, 2500))
		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})

		var gotText string
		for {
			f := readFrame(t, conn)
			if f.Type == wire.TFSentence && f.Text != nil {
				gotText = *f.Text
			}
			if f.Type == wire.TFDone {
				break
			}
		}
		if gotText != "Recovered line" || attempts.Load() != 2 {
			t.Fatalf("text=%q attempts=%d, want Recovered line after 2 attempts", gotText, attempts.Load())
		}
	})
}

// Dictation (the hub's dictation socket, a held mic on the iPhone): an app's start language is a hint the service never
// locks to, so mixed-language speech keeps Whisper's automatic detection, and speech cut off by the end with no pause
// after it is still transcribed before done. Only the owner's own language setting sends one.
func TestLiveDictationKeepsAutomaticLanguageDetection(t *testing.T) {
	for _, tc := range []struct {
		name, setting, startLang, want string
	}{
		{"no hint", "", "", ""},
		{"app hint is not a lock", "", "zh-CN", ""},
		{"owner setting", "zh", "", "zh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu    sync.Mutex
				langs []string
				had   []bool
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseMultipartForm(4 << 20)
				_, ok := r.MultipartForm.Value["language"]
				mu.Lock()
				langs = append(langs, r.FormValue("language"))
				had = append(had, ok)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":"帮我 review 一下这个 PR"}`)) // i18n-ignore: mixed-language speech
			}))
			defer srv.Close()

			pl := newPlugin(settingsForm{STTURL: srv.URL + "/v1", Advanced: advancedSettings{Language: tc.setting}}, "", "en", nil)
			conn, closeWS := dialTestWS(t, pl)
			defer closeWS()

			sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive, Language: tc.startLang})
			if f := readFrame(t, conn); f.Type != wire.TFReady {
				t.Fatalf("expected ready, got %+v", f)
			}
			sendAudio(t, conn, makeTonePCM(800*time.Millisecond, 2500))
			sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})

			var got []string
			for {
				f := readFrame(t, conn)
				if f.Type == wire.TFSentence {
					got = append(got, *f.Text)
				}
				if f.Type == wire.TFDone {
					break
				}
			}
			if len(got) != 1 || got[0] != "帮我 review 一下这个 PR" { // i18n-ignore
				t.Fatalf("sentences %q", got)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(langs) != 1 || langs[0] != tc.want || had[0] != (tc.want != "") {
				t.Fatalf("language fields %q (sent %v), want %q", langs, had, tc.want)
			}
		})
	}
}

func TestTranscriptionDisconnectCancelsInFlightAndQueuedWork(t *testing.T) {
	origDelays := retryDelays
	retryDelays = []time.Duration{0, 0, 0}
	t.Cleanup(func() {
		retryDelays = origDelays
	})

	reqStarted := make(chan struct{})
	reqCanceled := make(chan struct{})
	releaseServer := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseServer) }) }
	var calls atomic.Int32

	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			close(reqStarted)
			select {
			case <-r.Context().Done():
				close(reqCanceled)
			case <-releaseServer:
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"late"}`))
	}))
	defer func() {
		release()
		sttSrv.Close()
	}()

	pl := newPlugin(settingsForm{
		STTURL:   sttSrv.URL + "/v1",
		Advanced: advancedSettings{LiveWindowS: 3},
	}, "", "en", nil)

	handlerDone := make(chan struct{})
	baseHandler := pl.Handler()
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		baseHandler.ServeHTTP(w, r)
	}))
	defer wsSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http") + "/transcription/openai/ws"
	dialCtx, dialCancel := context.WithTimeout(t.Context(), 5*time.Second)
	conn, _, err := websocket.Dial(dialCtx, wsURL, nil)
	dialCancel()
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.CloseNow()

	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
	if f := readFrame(t, conn); f.Type != wire.TFReady {
		t.Fatalf("expected ready, got %+v", f)
	}

	// 3.5 s of continuous speech queues chunk 1 (3.0 s) immediately and leaves 0.5 s buffered.
	sendAudio(t, conn, makeTonePCM(3500*time.Millisecond, 2500))
	select {
	case <-reqStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first STT request did not start")
	}

	// TFEnd queues chunk 2 (0.5 s) and workEnd, moving run() onto <-j.workDone.
	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})
	// Drop the client connection while chunk 1 is still in flight and chunk 2 is queued.
	_ = conn.CloseNow()

	select {
	case <-reqCanceled:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("in-flight STT request was not canceled after WebSocket disconnect")
	}
	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("transcription handler did not exit after WebSocket disconnect")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream STT calls = %d, want 1 (queued chunk must not run after disconnect)", got)
	}
	pl.board.mu.Lock()
	asrState := pl.board.asr
	pl.board.mu.Unlock()
	if asrState != nil {
		t.Fatalf("disconnect should not record an ASR failure on status board, got %+v", asrState)
	}
}

func TestLiveTransientNoiseBlipDiscardedWithoutSTTUpload(t *testing.T) {
	var calls atomic.Int32
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text":     "Real speech after blip.",
			"duration": 0.7,
			"segments": []map[string]any{{"start": 0.0, "end": 0.5, "text": "Real speech after blip."}},
		})
	}))
	defer sttSrv.Close()

	pl := newPlugin(settingsForm{
		STTURL:   sttSrv.URL + "/v1",
		STTModel: "whisper-1",
		Advanced: advancedSettings{VADSilenceMS: 400, LiveWindowS: 3},
	}, "", "en", nil)

	conn, closeWS := dialTestWS(t, pl)
	defer closeWS()

	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
	if f := readFrame(t, conn); f.Type != wire.TFReady {
		t.Fatalf("expected ready, got %+v", f)
	}

	// 60 ms non-speech transient (< minLiveSpeech 160 ms) followed by 5.5 s of silence
	// (longer than LiveWindowS=3s and ackEverySamples=5s).
	sendAudio(t, conn, makeTonePCM(60*time.Millisecond, 2500))
	sendAudio(t, conn, makeSilencePCM(5500*time.Millisecond))
	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFFlush})

	maxAck := 0.0
	for {
		f := readFrame(t, conn)
		if f.Type == wire.TFAck && f.At != nil && *f.At > maxAck {
			maxAck = *f.At
		}
		if f.Type == wire.TFFlushed {
			break
		}
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("STT calls after transient noise blip + silence = %d, want 0", got)
	}
	if maxAck < 5.0 {
		t.Fatalf("max live ack during post-blip silence = %.2f s, want >= 5.0 s", maxAck)
	}

	// Real speech arriving after the discarded blip must still transcribe normally with pre-roll.
	sendAudio(t, conn, makeSilencePCM(500*time.Millisecond))
	sendAudio(t, conn, makeTonePCM(500*time.Millisecond, 2500))
	sendAudio(t, conn, makeSilencePCM(500*time.Millisecond))
	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})

	var sentences []wire.TranscriptionFrame
	for {
		f := readFrame(t, conn)
		if f.Type == wire.TFSentence {
			sentences = append(sentences, f)
		}
		if f.Type == wire.TFDone {
			break
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("total STT calls = %d, want 1", got)
	}
	if len(sentences) != 1 || sentences[0].Text == nil || *sentences[0].Text != "Real speech after blip." {
		t.Fatalf("sentences = %+v, want 1 real speech sentence", sentences)
	}
	if sentences[0].Start == nil || *sentences[0].Start < 5.7 || *sentences[0].Start > 6.0 {
		t.Fatalf("sentence start = %v, want ~5.86s (with 0.2s pre-roll)", sentences[0].Start)
	}
}
