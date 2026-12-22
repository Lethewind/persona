package deepseekspeech

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The connection test (docs/extensions/deepseek-speech.md "Connection test"):
// one tiny synthesis ("好", two billing characters), the cheaper of a small
// synthesis and half a second of silence sent to transcription. The last
// outcome of each service, by a test or by real use, stays on the extension's
// page and in its data directory for the settings it was for.

const (
	serviceASR = "asr"
	serviceTTS = "tts"
	sourceTest = "test"
	sourceUse  = "use"

	StatusPage = "status"
	statusFile = "status.json"
	probeText  = "好" // i18n-ignore: tiny probe sent to the TTS service, not shown
)

var (
	checkMost    = 9 * time.Second
	testInterval = 10 * time.Second
)

type serviceState struct {
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	Kind    string    `json:"kind,omitempty"`
	Latency int64     `json:"latency_ms,omitempty"`
	Source  string    `json:"source"`
}

type board struct {
	mu    sync.Mutex
	path  string
	print string
	asr   *serviceState
	tts   *serviceState
	last  time.Time
}

func fingerprint(key string, f settingsForm) string {
	h := sha256.Sum256([]byte(strings.Join([]string{strings.TrimSpace(key), f.voice()}, "\x00")))
	return hex.EncodeToString(h[:8])
}

func (b *board) load(dir, print string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.print = print
	if dir == "" {
		return
	}
	b.path = filepath.Join(dir, statusFile)
	raw, err := os.ReadFile(b.path)
	if err != nil {
		return
	}
	var kept struct {
		Print string        `json:"print"`
		ASR   *serviceState `json:"asr"`
		TTS   *serviceState `json:"tts"`
	}
	if json.Unmarshal(raw, &kept) == nil && kept.Print == print {
		b.asr, b.tts = kept.ASR, kept.TTS
	}
}

func (b *board) set(service string, err error, latency time.Duration, source string) {
	b.record(b.currentPrint(), service, err, latency, source)
}

func (b *board) currentPrint() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.print
}

func (b *board) record(print, service string, err error, latency time.Duration, source string) {
	st := &serviceState{At: time.Now().UTC(), OK: err == nil, Latency: latency.Milliseconds(), Source: source}
	if err != nil {
		st.Kind = kindOf(err)
	}
	b.put(print, service, st)
}

func (b *board) put(print, service string, st *serviceState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if print != b.print {
		b.save(print, map[string]*serviceState{service: st})
		return
	}
	if service == serviceASR {
		b.asr = st
	} else {
		b.tts = st
	}
	b.save(print, map[string]*serviceState{serviceASR: b.asr, serviceTTS: b.tts})
}

func (b *board) save(print string, states map[string]*serviceState) {
	if b.path == "" {
		return
	}
	var kept struct {
		Print string        `json:"print"`
		ASR   *serviceState `json:"asr,omitempty"`
		TTS   *serviceState `json:"tts,omitempty"`
	}
	if raw, err := os.ReadFile(b.path); err == nil {
		_ = json.Unmarshal(raw, &kept)
	}
	if kept.Print != print {
		kept.ASR, kept.TTS = nil, nil
	}
	kept.Print = print
	if st, ok := states[serviceASR]; ok {
		kept.ASR = st
	}
	if st, ok := states[serviceTTS]; ok {
		kept.TTS = st
	}
	raw, _ := json.Marshal(kept)
	tmp := b.path + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, b.path)
	}
}

func (b *board) get() (asr, tts *serviceState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.asr, b.tts
}

// probeTTS synthesizes probeText and reports latency to the first audio.
func probeTTS(ctx context.Context, client *http.Client, key, voice string) (time.Duration, error) {
	began := time.Now()
	var first time.Duration
	err := synthesize(ctx, client, deepSeekTTSURL, key, voice, probeText, func(_ int, pcm []byte) error {
		if first == 0 && len(pcm) > 0 {
			first = time.Since(began)
		}
		return nil
	})
	if err == nil && first == 0 {
		err = &failure{service: serviceTTS, kind: failFailed, msg: "no audio"}
	}
	return first, err
}

func (pl *Plugin) checkSettings(ctx context.Context, f settingsForm, key string, client *http.Client) wire.SettingsCheckResult {
	key = strings.TrimSpace(key)
	if key == "" {
		return wire.SettingsCheckResult{Ok: true}
	}
	asr, tts := pl.board.get()
	sameKey := key == pl.key
	needTTS := !(sameKey && f.voice() == pl.form.voice() && tts != nil && tts.OK)
	print := fingerprint(key, f)
	if !needTTS {
		pl.board.put(print, serviceTTS, tts)
		return wire.SettingsCheckResult{Ok: true}
	}

	ctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	lat, err := probeTTS(ctx, client, key, f.voice())
	if err == nil || print == pl.board.currentPrint() {
		if err == nil && sameKey && asr != nil && print != pl.board.currentPrint() {
			pl.board.put(print, serviceASR, asr)
		}
		pl.board.record(print, serviceTTS, err, lat, sourceTest)
	}
	pl.logf("settings check: synthesis %s", outcomeOf(err, lat))
	if err != nil {
		return wire.SettingsCheckResult{Ok: false, Error: pl.failureText(pl.lang, err)}
	}
	return wire.SettingsCheckResult{Ok: true}
}

func outcomeOf(err error, lat time.Duration) string {
	if err != nil {
		return "failed (" + err.Error() + ")"
	}
	return "ok in " + lat.Round(time.Millisecond).String()
}

func (pl *Plugin) failureText(l string, err error) string {
	if err == nil {
		return ""
	}
	return message(l, "failed_with", arguments{
		"service": message(l, "tts"),
		"why":     whyText(l, serviceTTS, err),
	})
}

func whyText(l string, service string, err error) string {
	switch kindOf(err) {
	case failForbidden:
		return message(l, "why_forbidden")
	case failNotFound:
		return message(l, "why_not_found")
	case failBusy:
		return message(l, "why_busy")
	case failNetwork:
		return message(l, "why_network")
	}
	return message(l, "why_failed")
}

func (pl *Plugin) renderStatus(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	return pl.statusView(pl.uiLang(r)), nil
}

func (pl *Plugin) uiLang(r *ext.UIRequest) string {
	return language(r.Locale, pl.lang)
}

func (pl *Plugin) statusView(l string) *wire.View {
	t := func(key string, args ...arguments) string { return message(l, key, args...) }
	v := &wire.View{}
	if strings.TrimSpace(pl.key) == "" {
		v.Sections = []wire.Section{{Items: []wire.Component{
			{Type: "text", Key: "need_key", Text: t("need_key")},
			{Type: "text", Key: "steps", Text: t("steps"), Style: "secondary"},
		}}}
		return v
	}
	asr, tts := pl.board.get()
	rows := []wire.Component{
		pl.stateRow(l, "asr", serviceASR, asr),
		pl.stateRow(l, "tts", serviceTTS, tts),
		{Type: "button", Key: "test", Title: t("test"), Action: &wire.Action{ID: "test"}},
	}
	v.Sections = []wire.Section{
		{Key: "connection", Title: t("section_connection"), Footer: t("footer"), Items: rows},
	}
	return v
}

func (pl *Plugin) stateRow(l string, key, service string, st *serviceState) wire.Component {
	t := func(label string, args ...arguments) string { return message(l, label, args...) }
	row := wire.Component{Type: "row", Key: key, Title: t(service)}
	switch {
	case st == nil:
		row.Value = t("untested")
	case st.OK:
		if st.Latency > 0 {
			row.Value = t("latency", arguments{"ms": st.Latency})
		}
		row.Badge = &wire.Badge{Text: t("ok"), Tone: "positive"}
	default:
		row.Subtitle = whyText(l, service, &failure{kind: st.Kind})
		row.Badge = &wire.Badge{Text: t("failed"), Tone: "danger"}
	}
	return row
}

func (pl *Plugin) statusAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	l := pl.uiLang(r)
	if r.Action != "test" || strings.TrimSpace(pl.key) == "" {
		return &wire.ActionResult{View: pl.statusView(l)}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pl.board.mu.Lock()
	recent := time.Since(pl.board.last) < testInterval
	if !recent {
		pl.board.last = time.Now()
	}
	pl.board.mu.Unlock()
	if recent {
		return &wire.ActionResult{View: pl.statusView(l)}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	lat, err := probeTTS(ctx, pl.client, pl.key, pl.form.voice())
	n := pl.tests.Add(1)
	pl.board.set(serviceTTS, err, lat, sourceTest)
	pl.logf("test %d: synthesis %s", n, outcomeOf(err, lat))

	toast := message(l, "toast_ok")
	if err != nil {
		toast = message(l, "toast_failed", arguments{"why": pl.failureText(l, err)})
	}
	return &wire.ActionResult{View: pl.statusView(l), Toast: toast}, nil
}
