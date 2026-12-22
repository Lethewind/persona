package volc

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/volc/volctest"
)

func TestProgramManifestAndLocales(t *testing.T) {
	program := Program()
	var manifest struct{ ID, Version string }
	if err := json.Unmarshal(program.Manifest, &manifest); err != nil || manifest.ID != program.ID || manifest.Version != program.Version {
		t.Fatalf("program and manifest disagree: %v", err)
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if !json.Valid(Locales[lang]) || len(messages[lang]) != len(messages["en"]) {
			t.Fatalf("incomplete locale %s", lang)
		}
		for key := range messages["en"] {
			if message(lang, key) == "" {
				t.Errorf("missing %s/%s", lang, key)
			}
		}
	}
}

func speak(t *testing.T, pl *Plugin, body, role string) *http.Response {
	t.Helper()
	srv := httptest.NewServer(pl.Handler())
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/speech/volc/speak", strings.NewReader(body))
	if role != "" {
		req.Header.Set(wire.HeaderRole, role)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func errCode(t *testing.T, res *http.Response) string {
	t.Helper()
	var v struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(res.Body).Decode(&v)
	return v.Code
}

// Read-aloud: the voice extension's contract (audio/pcm, its rate, the audio as it comes) in the voice set in the
// settings; a refusal is an error status before any audio.
func TestSpeak(t *testing.T) {
	fv := fake(t)
	pl := testPlugin(t, settingsForm{Voice: "zh_male_m191_uranus_bigtts"}, "test-key")
	res := speak(t, pl, `{"text":"  会议在周五。 ","lang":"zh-CN"}`, "full") // i18n-ignore: test data
	audio, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "audio/pcm" || res.Header.Get("X-Persona-Audio-Rate") != "24000" ||
		res.Header.Get("Cache-Control") != "no-store" || len(audio) != 6*480 {
		t.Errorf("speak: %d %v, %d bytes", res.StatusCode, res.Header, len(audio))
	}
	got := fv.Syntheses()[0]
	if got.Text != "会议在周五。" || got.Speaker != "zh_male_m191_uranus_bigtts" || got.Format != "pcm" || got.Rate != 24000 || // i18n-ignore: test data
		got.Header.Get("X-Api-Key") != "test-key" || got.Header.Get("X-Api-Resource-Id") != "seed-tts-2.0" {
		t.Errorf("request %+v", got)
	}
	// A voice the device picked for another extension is not ours: the settings' voice.
	speak(t, pl, `{"text":"好","voice":"alloy"}`, "full") // i18n-ignore: test data
	if v := fv.Syntheses()[1].Speaker; v != "zh_male_m191_uranus_bigtts" {
		t.Errorf("voice %s", v)
	}

	for _, c := range []struct {
		name, body, role string
		form             settingsForm
		key              string
		status           int
		code             string
	}{
		{"answer-only", `{"text":"x"}`, "answer", settingsForm{}, "k", 403, "forbidden"},
		{"no text", `{"text":"  "}`, "full", settingsForm{}, "k", 400, "bad_request"},
		{"too long", `{"text":"` + strings.Repeat("长", 1001) + `"}`, "full", settingsForm{}, "k", 400, "bad_request"}, // i18n-ignore: test data
		{"no key", `{"text":"x"}`, "full", settingsForm{}, "", 503, "no_upstream"},
		{"off", `{"text":"x"}`, "full", settingsForm{ReadAnswers: new(bool)}, "k", 503, "off"},
	} {
		res := speak(t, testPlugin(t, c.form, c.key), c.body, c.role)
		if code := errCode(t, res); res.StatusCode != c.status || code != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.name, res.StatusCode, code, c.status, c.code)
		}
	}

	fv.Set(func(s *volctest.Script) {
		s.TTSStatus, s.TTSBody = 401, `{"code":45000010,"message":"invalid api key"}`
	})
	if res := speak(t, pl, `{"text":"x"}`, ""); res.StatusCode != 502 || errCode(t, res) != "upstream_forbidden" {
		t.Errorf("refused key: %d", res.StatusCode)
	}
	fv.Set(func(s *volctest.Script) {
		s.TTSStatus, s.TTSLineCode, s.TTSLineMessage = 0, 45000000, "quota exceeded for types: concurrency"
	})
	if res := speak(t, pl, `{"text":"x"}`, ""); res.StatusCode != 503 || errCode(t, res) != "upstream_unavailable" {
		t.Errorf("busy: %d", res.StatusCode)
	}
	if asr, tts := pl.board.get(); asr != nil || tts == nil || tts.OK || tts.Kind != failBusy {
		t.Errorf("board after a failed read-aloud: %+v %+v", asr, tts)
	}
}

func TestTTSPieces(t *testing.T) {
	long := strings.Repeat("这是一句话。", 120) // 720 characters // i18n-ignore: test data
	pieces := ttsPieces(long)
	if len(pieces) != 3 || strings.Join(pieces, "") != long {
		t.Fatalf("%d pieces", len(pieces))
	}
	for _, p := range pieces {
		if n := len([]rune(p)); n > ttsChunkRunes || !strings.HasSuffix(p, "。") { // i18n-ignore: test data
			t.Errorf("a piece of %d ending %q", n, p[len(p)-3:])
		}
	}
	if p := ttsPieces(strings.Repeat("a", 650)); len(p) != 3 || len(p[0]) != ttsChunkRunes {
		t.Errorf("no breaks: %d pieces", len(p))
	}
	if ttsResource("zh_female_cancan_mars_bigtts") != "seed-tts-1.0" || ttsResource("zh_female_vv_uranus_bigtts") != "seed-tts-2.0" {
		t.Error("resource by voice")
	}
}

// settings.check: nothing to try without a key; a refused key, or a model not turned on, refuses the save with what
// to do next; synthesis is tried only while answers are read aloud.
func TestSettingsCheck(t *testing.T) {
	fast(t)
	fv := fake(t)
	pl := testPlugin(t, settingsForm{}, "")
	check := func(f settingsForm, key string) wire.SettingsCheckResult {
		t.Helper()
		params, _ := json.Marshal(wire.SettingsCheckParams{Config: mustJSON(f), Secrets: map[string]string{SecretKey: key}})
		out, err := pl.settings(context.Background(), "check", params)
		if err != nil {
			t.Fatal(err)
		}
		return out.(wire.SettingsCheckResult)
	}
	if r := check(settingsForm{}, ""); !r.Ok || fv.Count() != 0 {
		t.Errorf("no key: %+v, %d sessions", r, fv.Count())
	}
	if r := check(settingsForm{}, "good-key"); !r.Ok || fv.Count() != 1 || len(fv.Syntheses()) != 1 {
		t.Errorf("good key: %+v, %d sessions, %d syntheses", r, fv.Count(), len(fv.Syntheses()))
	}
	if s := fv.Session(0); s.Packets != probeAudio+1 || !s.Last {
		t.Errorf("the probe sent %d packets", s.Packets)
	}
	off := false
	if r := check(settingsForm{ReadAnswers: &off}, "good-key"); !r.Ok || len(fv.Syntheses()) != 1 {
		t.Errorf("reading off: %+v, %d syntheses", r, len(fv.Syntheses()))
	}

	fv.Set(func(s *volctest.Script) {
		s.RefuseASR, s.RefuseBody = 401, `{"code":45000010,"message":"invalid api key"}`
		s.TTSStatus, s.TTSBody = 401, `{"code":45000010,"message":"invalid api key"}`
	})
	r := check(settingsForm{}, "wrong-key-123456")
	if r.Ok || r.Error != message("zh-Hans", "why_forbidden") || strings.Contains(r.Error, "wrong-key") {
		t.Errorf("refused key: %+v", r)
	}

	fv.Set(func(s *volctest.Script) {
		s.RefuseASR, s.TTSStatus, s.RefuseRequest, s.RefuseMessage = 0, 0, 45000030, "requested resource not granted"
	})
	r = check(settingsForm{}, "k")
	if r.Ok || !strings.Contains(r.Error, message("zh-Hans", "model_asr2")) || !strings.Contains(r.Error, message("zh-Hans", "asr")) {
		t.Errorf("recognition not turned on: %+v", r)
	}
	fv.Set(func(s *volctest.Script) {
		s.RefuseRequest, s.TTSLineCode, s.TTSLineMessage = 0, 45000000, "speaker permission denied"
	})
	r = check(settingsForm{Voice: Voices[2]}, "k")
	if r.Ok || r.Error != message("zh-Hans", "failed_with", arguments{"service": message("zh-Hans", "tts"), "why": message("zh-Hans", "why_voice")}) {
		t.Errorf("voice not allowed: %+v", r)
	}
	fv.Set(func(s *volctest.Script) { s.TTSLineCode = 0 })

	// An all-silent probe the service calls empty audio still passes.
	fv.Set(func(s *volctest.Script) { s.EmptyAudio = true })
	if r := check(settingsForm{}, "k"); !r.Ok {
		t.Errorf("empty audio: %+v", r)
	}

	// The run's own key, with both services known good: another voice tries synthesis only; the meetings switch
	// (or turning reading off) tries nothing.
	run := testPlugin(t, settingsForm{}, "k")
	run.board.set(serviceASR, nil, 0, sourceTest)
	run.board.set(serviceTTS, nil, 0, sourceTest)
	sessions, syntheses := fv.Count(), len(fv.Syntheses())
	if r := run.checkSettings(context.Background(), settingsForm{Voice: Voices[3]}, "k", run.client); !r.Ok || fv.Count() != sessions || len(fv.Syntheses()) != syntheses+1 {
		t.Errorf("another voice: %+v, %d sessions, %d syntheses", r, fv.Count()-sessions, len(fv.Syntheses())-syntheses)
	}
	if r := run.checkSettings(context.Background(), settingsForm{ReadAnswers: &off}, "k", run.client); !r.Ok || fv.Count() != sessions || len(fv.Syntheses()) != syntheses+1 {
		t.Errorf("the switches: %+v, %d sessions, %d syntheses", r, fv.Count()-sessions, len(fv.Syntheses())-syntheses)
	}
	if r := run.checkSettings(context.Background(), settingsForm{}, "another-key", run.client); !r.Ok || fv.Count() != sessions+1 {
		t.Errorf("another key: %+v, %d sessions", r, fv.Count()-sessions)
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// The page: without a key, how to get one; with one, each service's last outcome and Test Connection, which tries the
// saved settings and says how it went. A check's outcome is kept for the settings it tried, for the run that has them.
func TestStatusPage(t *testing.T) {
	fast(t)
	fv := fake(t)
	dir := t.TempDir()
	render := func(pl *Plugin, action string) (*wire.View, string) {
		t.Helper()
		r := &ext.UIRequest{UIParams: wire.UIParams{Contribution: StatusPage, Action: action, Locale: "en"}}
		if action == "" {
			v, err := pl.renderStatus(context.Background(), r)
			if err != nil {
				t.Fatal(err)
			}
			return v, ""
		}
		res, err := pl.statusAction(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		return res.View, res.Toast
	}
	none := testPlugin(t, settingsForm{}, "")
	v, _ := render(none, "")
	if items := v.Sections[0].Items; items[0].Text != message("en", "need_key") || items[2].URL != consoleURL {
		t.Errorf("without a key: %+v", items)
	}

	// The check that saves a key keeps its outcome for the run with that key.
	old := testPlugin(t, settingsForm{}, "")
	old.board.load(dir, fingerprint(old.cred, old.form))
	if r := old.checkSettings(context.Background(), settingsForm{}, "new-key", old.client); !r.Ok {
		t.Fatalf("check %+v", r)
	}
	pl := testPlugin(t, settingsForm{}, "new-key")
	pl.board.load(dir, fingerprint(pl.cred, pl.form))
	v, _ = render(pl, "")
	rows := v.Sections[0].Items
	if rows[0].Badge == nil || rows[0].Badge.Tone != "positive" || rows[1].Badge == nil || rows[2].Action == nil || rows[2].Action.ID != "test" {
		t.Errorf("after the check: %+v", rows)
	}
	for _, row := range rows[:2] {
		if row.Badge != nil && strings.Contains(row.Value, row.Badge.Text) {
			t.Errorf("%s says its state twice: %q and the badge %q", row.Key, row.Value, row.Badge.Text)
		}
	}
	other := testPlugin(t, settingsForm{}, "another-key")
	other.board.load(dir, fingerprint(other.cred, other.form))
	if v, _ := render(other, ""); v.Sections[0].Items[0].Value != message("en", "untested") {
		t.Errorf("another key shows the old outcome: %+v", v.Sections[0].Items[0])
	}

	// Test Connection.
	fv.Set(func(s *volctest.Script) { s.TTSStatus, s.TTSBody = 403, `{"message":"requested resource not granted"}` })
	v, toast := render(other, "test")
	if !strings.Contains(toast, message("en", "model_tts2")) || v.Sections[0].Items[1].Badge.Tone != "danger" || v.Sections[0].Items[0].Badge.Tone != "positive" {
		t.Errorf("test: %q %+v", toast, v.Sections[0].Items)
	}
	if !bytes.Contains(mustRead(t, dir), []byte(fingerprint(other.cred, other.form))) {
		t.Error("the outcome was not kept")
	}
	before := fv.Count()
	render(other, "test") // within testInterval: not tried again
	if fv.Count() != before {
		t.Error("a second test within the interval")
	}
}

func mustRead(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, statusFile))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCheckSettingsPreservesActiveBoardAndSpeakBodyValidation(t *testing.T) {
	fast(t)
	fv := fake(t)
	dir := t.TempDir()

	// Seed a working configuration on disk for "good-key".
	active := testPlugin(t, settingsForm{}, "good-key")
	active.board.load(dir, fingerprint(active.cred, active.form))
	if r := active.checkSettings(context.Background(), settingsForm{}, "good-key", active.client); !r.Ok {
		t.Fatalf("initial checkSettings: %+v", r)
	}

	// 1a. A rejected replacement key in settings.check must not overwrite active status.json.
	fv.Set(func(s *volctest.Script) {
		s.RefuseASR, s.RefuseBody = 401, `{"code":45000010,"message":"invalid api key"}`
		s.TTSStatus, s.TTSBody = 401, `{"code":45000010,"message":"invalid api key"}`
	})
	if r := active.checkSettings(context.Background(), settingsForm{}, "wrong-key", active.client); r.Ok {
		t.Fatalf("expected wrong-key checkSettings to fail: %+v", r)
	}
	reloaded := testPlugin(t, settingsForm{}, "good-key")
	reloaded.board.load(dir, fingerprint(reloaded.cred, reloaded.form))
	if asr, tts := reloaded.board.get(); asr == nil || !asr.OK || tts == nil || !tts.OK {
		t.Fatalf("rejected key check wiped active status.json: asr=%+v tts=%+v", asr, tts)
	}

	// 1b. A rejected voice change on the same key must also preserve active status.json.
	fv.Set(func(s *volctest.Script) {
		s.RefuseASR, s.TTSStatus = 0, 0
		s.TTSLineCode, s.TTSLineMessage = 45000000, "speaker permission denied"
	})
	if r := active.checkSettings(context.Background(), settingsForm{Voice: Voices[2]}, "good-key", active.client); r.Ok {
		t.Fatalf("expected disallowed voice checkSettings to fail: %+v", r)
	}
	reloaded2 := testPlugin(t, settingsForm{}, "good-key")
	reloaded2.board.load(dir, fingerprint(reloaded2.cred, reloaded2.form))
	if asr, tts := reloaded2.board.get(); asr == nil || !asr.OK || tts == nil || !tts.OK {
		t.Fatalf("rejected voice check wiped active status.json: asr=%+v tts=%+v", asr, tts)
	}
	fv.Set(func(s *volctest.Script) { s.TTSLineCode, s.TTSLineMessage = 0, "" })

	// 2. An already-cancelled statusAction request must not consume the testInterval cooldown.
	fresh := testPlugin(t, settingsForm{}, "good-key")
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
	active := testPlugin(t, settingsForm{Voice: Voices[0]}, "good-key")
	active.board.load(dir, fingerprint(active.cred, active.form))
	if r := active.checkSettings(context.Background(), settingsForm{Voice: Voices[0]}, "good-key", active.client); !r.Ok {
		t.Fatalf("initial checkSettings: %+v", r)
	}

	// Change voice to Voices[2] while turning read_answers off: neither service is probed,
	// so ASR carries over to the new fingerprint while TTS must stay untested for Voices[2].
	off := false
	nextForm := settingsForm{Voice: Voices[2], ReadAnswers: &off}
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
	reEnable := settingsForm{Voice: Voices[2], ReadAnswers: &on}
	if r := restarted.checkSettings(context.Background(), reEnable, "good-key", restarted.client); r.Ok {
		t.Fatalf("re-enabling read_answers skipped TTS probe for untested voice %s: %+v", Voices[2], r)
	}
}

func TestMidflightCancelPreservesStatusBoardAndCooldown(t *testing.T) {
	t.Run("statusAction canceled mid-probe preserves board and cooldown", func(t *testing.T) {
		fast(t)
		fv := fake(t)
		dir := t.TempDir()

		pl := testPlugin(t, settingsForm{}, "good-key")
		pl.board.load(dir, fingerprint(pl.cred, pl.form))
		if r := pl.checkSettings(context.Background(), settingsForm{}, "good-key", pl.client); !r.Ok {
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
		reloaded := testPlugin(t, settingsForm{}, "good-key")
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
		pl := testPlugin(t, settingsForm{ReadAnswers: &off}, "good-key")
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
			done <- pl.checkSettings(ctx, settingsForm{ReadAnswers: &on}, "good-key", pl.client)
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
		reloaded := testPlugin(t, settingsForm{ReadAnswers: &off}, "good-key")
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

		pl := testPlugin(t, settingsForm{}, "good-key")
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
