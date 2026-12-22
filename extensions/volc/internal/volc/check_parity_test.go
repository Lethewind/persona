package volc

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/volc/internal/volctest"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCheckSettingsPreservesActiveBoardAndSpeakBodyValidation(t *testing.T) {
	fast(t)
	fv := fake(t)
	dir := t.TempDir()

	// Seed a working configuration on disk for "good-key".
	active := testPlugin(t, Form{}, "good-key")
	active.board.load(dir, fingerprint(active.cred, active.form))
	if r := active.checkSettings(context.Background(), Form{}, "good-key", active.client); !r.Ok {
		t.Fatalf("initial checkSettings: %+v", r)
	}

	// 1a. A rejected replacement key in settings.check must not overwrite active status.json.
	fv.Set(func(s *volctest.Script) {
		s.RefuseASR, s.RefuseBody = 401, `{"code":45000010,"message":"invalid api key"}`
		s.TTSStatus, s.TTSBody = 401, `{"code":45000010,"message":"invalid api key"}`
	})
	if r := active.checkSettings(context.Background(), Form{}, "wrong-key", active.client); r.Ok {
		t.Fatalf("expected wrong-key checkSettings to fail: %+v", r)
	}
	reloaded := testPlugin(t, Form{}, "good-key")
	reloaded.board.load(dir, fingerprint(reloaded.cred, reloaded.form))
	if asr, tts := reloaded.board.get(); asr == nil || !asr.OK || tts == nil || !tts.OK {
		t.Fatalf("rejected key check wiped active status.json: asr=%+v tts=%+v", asr, tts)
	}

	// 1b. A rejected voice change on the same key must also preserve active status.json.
	fv.Set(func(s *volctest.Script) {
		s.RefuseASR, s.TTSStatus = 0, 0
		s.TTSLineCode, s.TTSLineMessage = 45000000, "speaker permission denied"
	})
	if r := active.checkSettings(context.Background(), Form{Voice: Voices[2]}, "good-key", active.client); r.Ok {
		t.Fatalf("expected disallowed voice checkSettings to fail: %+v", r)
	}
	reloaded2 := testPlugin(t, Form{}, "good-key")
	reloaded2.board.load(dir, fingerprint(reloaded2.cred, reloaded2.form))
	if asr, tts := reloaded2.board.get(); asr == nil || !asr.OK || tts == nil || !tts.OK {
		t.Fatalf("rejected voice check wiped active status.json: asr=%+v tts=%+v", asr, tts)
	}
	fv.Set(func(s *volctest.Script) { s.TTSLineCode, s.TTSLineMessage = 0, "" })

	// 2. An already-cancelled statusAction request must not consume the testInterval cooldown.
	fresh := testPlugin(t, Form{}, "good-key")
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	uiReq := &ext.UIRequest{UIParams: wire.UIParams{Contribution: StatusPage, Action: "test", Locale: "en"}}
	before := fv.Count()
	_, _ = fresh.statusAction(cancelledCtx, uiReq)
	if fv.Count() != before {
		t.Fatalf("cancelled statusAction probed upstream: got %d, want %d", fv.Count(), before)
	}
	if _, err := fresh.statusAction(context.Background(), uiReq); err != nil {
		t.Fatalf("follow-up statusAction error: %v", err)
	}
	if fv.Count() != before+1 {
		t.Fatalf("cancelled statusAction burned testInterval cooldown: sessions=%d, want %d", fv.Count(), before+1)
	}

	// 3. serveSpeak: >64 KiB -> 413 payload_too_large; trailing JSON -> 400 bad_request; optional model field -> 200.
	oversized := `{"text":"hello","lang":"` + strings.Repeat("a", 65<<10) + `"}`
	if res := speak(t, fresh, oversized, "full"); res.StatusCode != http.StatusRequestEntityTooLarge || errCode(t, res) != "payload_too_large" {
		t.Fatalf("oversized speak: status=%d", res.StatusCode)
	}
	if res := speak(t, fresh, `{"text":"hello"}{"text":"extra"}`, "full"); res.StatusCode != http.StatusBadRequest || errCode(t, res) != "bad_request" {
		t.Fatalf("trailing JSON speak: status=%d", res.StatusCode)
	}
	if res := speak(t, fresh, `{"text":"hello","model":"openai/gpt-realtime"}`, "full"); res.StatusCode != http.StatusOK {
		t.Fatalf("optional model field speak: status=%d", res.StatusCode)
	}
}

func TestCheckSettingsVoiceChangeWhileReadAnswersOffDoesNotReuseOldTTS(t *testing.T) {
	fast(t)
	fv := fake(t)
	dir := t.TempDir()

	// Active run has working ASR and TTS for Voices[0].
	active := testPlugin(t, Form{Voice: Voices[0]}, "good-key")
	active.board.load(dir, fingerprint(active.cred, active.form))
	if r := active.checkSettings(context.Background(), Form{Voice: Voices[0]}, "good-key", active.client); !r.Ok {
		t.Fatalf("initial checkSettings: %+v", r)
	}

	// Change voice to Voices[2] while turning read_answers off: neither service is probed,
	// so ASR carries over to the new fingerprint while TTS must stay untested for Voices[2].
	off := false
	nextForm := Form{Voice: Voices[2], ReadAnswers: &off}
	if r := active.checkSettings(context.Background(), nextForm, "good-key", active.client); !r.Ok {
		t.Fatalf("voice change with read_answers=false: %+v", r)
	}

	restarted := testPlugin(t, nextForm, "good-key")
	restarted.board.load(dir, fingerprint(restarted.cred, restarted.form))
	asr, tts := restarted.board.get()
	if asr == nil || !asr.OK {
		t.Fatalf("expected ASR status to carry over, got %+v", asr)
	}
	if tts != nil {
		t.Fatalf("stale TTS status from %s leaked onto untested voice %s: %+v", Voices[0], Voices[2], tts)
	}

	// Later turning read_answers back on for Voices[2] must actually probe Voices[2] and reject it if disallowed.
	fv.Set(func(s *volctest.Script) {
		s.TTSLineCode, s.TTSLineMessage = 45000000, "speaker permission denied"
	})
	on := true
	reEnable := Form{Voice: Voices[2], ReadAnswers: &on}
	if r := restarted.checkSettings(context.Background(), reEnable, "good-key", restarted.client); r.Ok {
		t.Fatalf("re-enabling read_answers skipped TTS probe for untested voice %s: %+v", Voices[2], r)
	}
}

func TestMidflightCancelPreservesStatusBoardAndCooldown(t *testing.T) {
	t.Run("statusAction canceled mid-probe preserves board and cooldown", func(t *testing.T) {
		fast(t)
		fv := fake(t)
		dir := t.TempDir()

		pl := testPlugin(t, Form{}, "good-key")
		pl.board.load(dir, fingerprint(pl.cred, pl.form))
		if r := pl.checkSettings(context.Background(), Form{}, "good-key", pl.client); !r.Ok {
			t.Fatalf("seed checkSettings: %+v", r)
		}

		// Block the next ASR dial and TTS request until canceled.
		origDial := asrDial
		entered := make(chan struct{})
		var enterOnce sync.Once
		block := true
		var blockMu sync.Mutex
		asrDial = func(ctx context.Context, url string, h http.Header) (*websocket.Conn, *http.Response, error) {
			blockMu.Lock()
			b := block
			blockMu.Unlock()
			if b {
				enterOnce.Do(func() { close(entered) })
				<-ctx.Done()
				return nil, nil, ctx.Err()
			}
			return origDial(ctx, url, h)
		}
		t.Cleanup(func() { asrDial = origDial })

		origTTS := ttsURL
		ttsQuit := make(chan struct{})
		hangTTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-ttsQuit:
			}
		}))
		t.Cleanup(func() {
			ttsURL = origTTS
			close(ttsQuit)
			hangTTS.Close()
		})
		ttsURL = hangTTS.URL

		ctx, cancel := context.WithCancel(context.Background())
		uiReq := &ext.UIRequest{UIParams: wire.UIParams{Contribution: StatusPage, Action: "test", Locale: "en"}}
		done := make(chan error, 1)
		go func() {
			_, err := pl.statusAction(ctx, uiReq)
			done <- err
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatal("probe did not start ASR dial")
		}
		cancel()

		if err := <-done; err != context.Canceled {
			t.Fatalf("statusAction err = %v, want context.Canceled", err)
		}

		// Both in-memory board and persisted status.json must retain healthy ASR and TTS.
		if asr, tts := pl.board.get(); asr == nil || !asr.OK || tts == nil || !tts.OK {
			t.Fatalf("in-memory board poisoned by mid-flight cancel: asr=%+v tts=%+v", asr, tts)
		}
		reloaded := testPlugin(t, Form{}, "good-key")
		reloaded.board.load(dir, fingerprint(reloaded.cred, reloaded.form))
		if asr, tts := reloaded.board.get(); asr == nil || !asr.OK || tts == nil || !tts.OK {
			t.Fatalf("status.json poisoned by mid-flight cancel: asr=%+v tts=%+v", asr, tts)
		}

		// Unblock upstream and verify the canceled test did not burn testInterval cooldown.
		blockMu.Lock()
		block = false
		blockMu.Unlock()
		ttsURL = origTTS
		before := fv.Count()
		if _, err := pl.statusAction(context.Background(), uiReq); err != nil {
			t.Fatalf("follow-up statusAction: %v", err)
		}
		if fv.Count() != before+1 {
			t.Fatalf("mid-flight canceled statusAction burned testInterval cooldown: sessions=%d, want %d", fv.Count(), before+1)
		}
	})

	t.Run("checkSettings canceled mid-probe does not poison active board", func(t *testing.T) {
		fast(t)
		_ = fake(t)
		dir := t.TempDir()

		off := false
		pl := testPlugin(t, Form{ReadAnswers: &off}, "good-key")
		pl.board.load(dir, fingerprint(pl.cred, pl.form))
		pl.board.set(serviceASR, nil, 0, sourceTest)

		entered := make(chan struct{})
		var enterOnce sync.Once
		origTTS := ttsURL
		ttsQuit := make(chan struct{})
		hangTTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enterOnce.Do(func() { close(entered) })
			select {
			case <-r.Context().Done():
			case <-ttsQuit:
			}
		}))
		t.Cleanup(func() {
			ttsURL = origTTS
			close(ttsQuit)
			hangTTS.Close()
		})
		ttsURL = hangTTS.URL

		ctx, cancel := context.WithCancel(context.Background())
		on := true
		done := make(chan wire.SettingsCheckResult, 1)
		go func() {
			done <- pl.checkSettings(ctx, Form{ReadAnswers: &on}, "good-key", pl.client)
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatal("checkSettings did not start TTS probe")
		}
		cancel()
		<-done

		if asr, tts := pl.board.get(); asr == nil || !asr.OK || tts != nil {
			t.Fatalf("active board poisoned by canceled checkSettings: asr=%+v tts=%+v", asr, tts)
		}
		reloaded := testPlugin(t, Form{ReadAnswers: &off}, "good-key")
		reloaded.board.load(dir, fingerprint(reloaded.cred, reloaded.form))
		if asr, tts := reloaded.board.get(); asr == nil || !asr.OK || tts != nil {
			t.Fatalf("status.json poisoned by canceled checkSettings: asr=%+v tts=%+v", asr, tts)
		}
	})

	t.Run("statusAction upstream timeout still records failure", func(t *testing.T) {
		fast(t)
		_ = fake(t)
		oldCheckMost := checkMost
		checkMost = 60 * time.Millisecond
		t.Cleanup(func() { checkMost = oldCheckMost })

		origDial := asrDial
		asrDial = func(ctx context.Context, url string, h http.Header) (*websocket.Conn, *http.Response, error) {
			<-ctx.Done()
			return nil, nil, ctx.Err()
		}
		t.Cleanup(func() { asrDial = origDial })

		origTTS := ttsURL
		ttsQuit := make(chan struct{})
		hangTTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-ttsQuit:
			}
		}))
		t.Cleanup(func() {
			ttsURL = origTTS
			close(ttsQuit)
			hangTTS.Close()
		})
		ttsURL = hangTTS.URL

		pl := testPlugin(t, Form{}, "good-key")
		uiReq := &ext.UIRequest{UIParams: wire.UIParams{Contribution: StatusPage, Action: "test", Locale: "en"}}
		res, err := pl.statusAction(context.Background(), uiReq)
		if err != nil {
			t.Fatalf("timeout statusAction returned error: %v", err)
		}
		if res == nil || res.View == nil {
			t.Fatalf("expected status view on timeout, got %+v", res)
		}
		if asr, tts := pl.board.get(); asr == nil || asr.OK || asr.Kind != failNetwork || tts == nil || tts.OK || tts.Kind != failNetwork {
			t.Fatalf("expected failNetwork recorded on upstream timeout, got asr=%+v tts=%+v", asr, tts)
		}
	})
}
