package openaispeech

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSettingsCheckAndStatusPage(t *testing.T) {
	t.Run("keyless local server with both STT and TTS passes", func(t *testing.T) {
		var sawSTT, sawTTS bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("unexpected Authorization header on keyless check: %q", r.Header.Get("Authorization"))
			}
			switch r.URL.Path {
			case "/v1/audio/transcriptions":
				sawSTT = true
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
			case "/v1/audio/speech":
				sawTTS = true
				w.Header().Set("Content-Type", "audio/pcm")
				_, _ = w.Write([]byte{1, 2, 3, 4})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{}, "", "en", nil)
		res := pl.checkSettings(t.Context(), settingsForm{STTURL: srv.URL + "/v1"}, "", srv.Client())
		if !res.Ok || res.Error != "" {
			t.Fatalf("checkSettings failed: %+v", res)
		}
		if !sawSTT || !sawTTS {
			t.Fatalf("expected both probes: sawSTT=%v sawTTS=%v", sawSTT, sawTTS)
		}
	})

	t.Run("STT-only server with 404 on derived TTS still passes check and records TTS state", func(t *testing.T) {
		var sttCalls, ttsCalls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/audio/transcriptions" {
				sttCalls++
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			ttsCalls++
			http.NotFound(w, r)
		}))
		defer srv.Close()

		dataDir := t.TempDir()
		pl := newPlugin(settingsForm{STTURL: srv.URL + "/v1"}, "", "en", nil)
		pl.board.load(dataDir, fingerprint("", pl.form))
		res := pl.checkSettings(t.Context(), pl.form, "", srv.Client())
		if !res.Ok {
			t.Fatalf("STT-only server should pass with derived TTS 404, got: %+v", res)
		}
		asr, tts := pl.board.get()
		if asr == nil || !asr.OK || tts == nil || tts.OK || tts.Kind != failNotFound {
			t.Fatalf("unexpected board state: asr=%+v tts=%+v", asr, tts)
		}

		// Subsequent save changing a non-STT setting skips ASR (already OK) and re-probes
		// derived TTS (still 404); it must continue to pass and preserve ASR state.
		next := pl.form
		next.Advanced.Language = "en"
		next.TTSVoice = "nova"
		res2 := pl.checkSettings(t.Context(), next, "", srv.Client())
		if !res2.Ok {
			t.Fatalf("subsequent save on STT-only server should pass when ASR is already verified, got: %+v", res2)
		}
		if sttCalls != 1 || ttsCalls != 2 {
			t.Fatalf("expected sttCalls=1 ttsCalls=2, got sttCalls=%d ttsCalls=%d", sttCalls, ttsCalls)
		}
		var reloaded board
		reloaded.load(dataDir, fingerprint("", next))
		asr2, tts2 := reloaded.get()
		if asr2 == nil || !asr2.OK || tts2 == nil || tts2.OK || tts2.Kind != failNotFound {
			t.Fatalf("unexpected reloaded board state after subsequent save: asr=%+v tts=%+v", asr2, tts2)
		}
	})

	t.Run("explicit tts_url returning 404 fails check", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/audio/transcriptions" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{}, "", "en", nil)
		res := pl.checkSettings(t.Context(), settingsForm{
			STTURL: srv.URL + "/v1",
			TTSURL: srv.URL + "/v1/audio/speech",
		}, "", srv.Client())
		if res.Ok || !strings.Contains(res.Error, "404") {
			t.Fatalf("expected 404 refusal for explicit tts_url, got: %+v", res)
		}
	})

	t.Run("401 refusal returns localized message in en, zh-Hans and ja", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid key"}}`))
		}))
		defer srv.Close()

		for _, tc := range []struct {
			lang string
			want string
		}{
			{"en", "refused authentication"},
			{"zh-Hans", "拒绝了鉴权"},
			{"ja", "認証が拒否"},
		} {
			pl := newPlugin(settingsForm{}, "", tc.lang, nil)
			res := pl.checkSettings(t.Context(), settingsForm{STTURL: srv.URL + "/v1"}, "bad-key", srv.Client())
			if res.Ok || !strings.Contains(res.Error, tc.want) {
				t.Errorf("lang %s: got %+v, want substring %q", tc.lang, res, tc.want)
			}
		}
	})

	t.Run("empty config passes check without network calls", func(t *testing.T) {
		pl := newPlugin(settingsForm{}, "", "en", nil)
		res := pl.checkSettings(t.Context(), settingsForm{}, "", &http.Client{})
		if !res.Ok {
			t.Fatalf("empty config should pass: %+v", res)
		}
	})

	t.Run("invalid URL rejected before network", func(t *testing.T) {
		pl := newPlugin(settingsForm{}, "", "en", nil)
		res := pl.checkSettings(t.Context(), settingsForm{STTURL: "ftp://invalid"}, "", &http.Client{})
		if res.Ok || res.Error == "" {
			t.Fatalf("invalid URL should fail: %+v", res)
		}
	})

	t.Run("status page renders unconfigured and tested states and rate-limits test button", func(t *testing.T) {
		origInterval := testInterval
		testInterval = time.Hour
		t.Cleanup(func() { testInterval = origInterval })

		unconfigured := newPlugin(settingsForm{}, "", "en", nil)
		v, err := unconfigured.renderStatus(t.Context(), &ext.UIRequest{Locale: "en"})
		if err != nil || len(v.Sections) != 1 || v.Sections[0].Items[0].Key != "need_url" {
			t.Fatalf("unconfigured view=%+v err=%v", v, err)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/audio/transcriptions" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{STTURL: srv.URL + "/v1"}, "", "en", nil)
		pl.client = srv.Client()
		pl.board.load(t.TempDir(), fingerprint("", pl.form))

		act, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if act.Toast != message("en", "toast_ok") || pl.tests.Load() != 1 {
			t.Fatalf("first test action: toast=%q tests=%d", act.Toast, pl.tests.Load())
		}
		if len(act.View.Sections) != 1 || act.View.Sections[0].Items[0].Badge == nil || act.View.Sections[0].Items[0].Badge.Tone != "positive" {
			t.Fatalf("unexpected connected view: %+v", act.View)
		}

		// Immediate second press is rate-limited (no extra probe).
		act2, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil || pl.tests.Load() != 1 || act2.Toast != "" {
			t.Fatalf("rate-limited press: tests=%d toast=%q err=%v", pl.tests.Load(), act2.Toast, err)
		}

		// Verify settings RPC handler handles settings.check.
		rawParams, _ := json.Marshal(wire.SettingsCheckParams{
			Config: json.RawMessage(`{"stt_url":"` + srv.URL + `/v1"}`),
		})
		rpcRes, err := pl.settings(t.Context(), "check", rawParams)
		if err != nil {
			t.Fatal(err)
		}
		checkRes, ok := rpcRes.(wire.SettingsCheckResult)
		if !ok || !checkRes.Ok {
			t.Fatalf("rpc check result=%+v", rpcRes)
		}
	})
}
