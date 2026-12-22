package main

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRunTextsForPicksTheHubLanguage(t *testing.T) {
	cases := map[string]string{
		"":           "zh-Hans", // the hub's initialize: empty means zh-Hans
		"zh-Hans":    "zh-Hans",
		"zh-Hans-CN": "zh-Hans",
		"zh_CN":      "zh-Hans",
		"en":         "en",
		"en-US":      "en",
		"ja":         "ja",
		"ja-JP":      "ja",
		"fr-FR":      "en",
	}
	for locale, want := range cases {
		if got := runTextsFor(locale); got != runLocales[want] {
			t.Errorf("runTextsFor(%q) is not %s", locale, want)
		}
	}
}

func TestRunTextsAreCompleteInEveryLanguage(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		txt := runLocales[lang]
		if txt == nil {
			t.Fatalf("no run texts for %s", lang)
		}
		v, en := reflect.ValueOf(*txt), reflect.ValueOf(*runLocales["en"])
		for i := 0; i < v.NumField(); i++ {
			name, s := v.Type().Field(i).Name, v.Field(i).String()
			if strings.TrimSpace(s) == "" {
				t.Errorf("%s: %s is empty", lang, name)
			}
			if strings.Count(s, "%") != strings.Count(en.Field(i).String(), "%") {
				t.Errorf("%s: %s has other format verbs than en: %q", lang, name, s)
			}
		}
	}
}

// phoneTextRecorder is a fake phone that records what the task shows in its status capsule.
type phoneTextRecorder struct {
	mu         sync.Mutex
	summaries  []string
	narrations []string
}

func (p *phoneTextRecorder) all() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(append(slices.Clone(p.summaries), p.narrations...), "\n")
}

func runTaskWithHubLocale(t *testing.T, locale string, stop bool, model string) (*app, string, *phoneTextRecorder) {
	t.Helper()
	dev := sampleDevice("dev_lang", "ExamplePhone Lang", "Example L1", true, true)
	hub := newFakeDeviceRelayHub(dev)
	rec := &phoneTextRecorder{}
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			rec.mu.Lock()
			rec.narrations = append(rec.narrations, req.Narration)
			rec.mu.Unlock()
			return okCallResult(p, screenObserveResponse{
				SnapshotID:     "snap_lang",
				TopPackage:     "com.example.notes",
				Width:          1080,
				Height:         2400,
				Elements:       []screenElement{{Ref: "@e1", Role: "Button", Name: "OK", Clickable: true, CenterX: 540, CenterY: 1200, Bounds: []int{400, 1100, 680, 1300}}},
				VisibleTexts:   []string{"OK"},
				OverlayControl: overlayControlState{StopRequested: stop},
			}), nil
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.Summary != "" {
				rec.mu.Lock()
				rec.summaries = append(rec.summaries, req.Summary)
				rec.mu.Unlock()
			}
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}
	hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		return wire.ModelCompleteResult{Text: model, JSON: json.RawMessage(model), Model: "hub-default-model", StopReason: "end_turn"}, nil
	}
	in := testInitPayload(t, "", map[string]any{"require_confirmation": false})
	in.Hub.Locale = locale
	a := newApp()
	if _, err := a.initWithHub(context.Background(), in, hub); err != nil {
		t.Fatal(err)
	}
	started, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":"open the notes app"}`))
	if err != nil {
		t.Fatal(err)
	}
	return a, extractStartedTaskID(t, started), rec
}

// waitForSummary waits until the phone was shown want: the final session goes out after the task turns terminal.
func waitForSummary(t *testing.T, rec *phoneTextRecorder, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rec.mu.Lock()
		found := false
		for _, s := range rec.summaries {
			if s == want {
				found = true
			}
		}
		rec.mu.Unlock()
		if found {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the phone was never shown %q; it was shown:\n%s", want, rec.all())
}

func TestPhoneCapsuleTextsFollowTheHubLanguage(t *testing.T) {
	for _, lang := range []string{"en", "ja"} {
		t.Run(lang, func(t *testing.T) {
			txt := runLocales[lang]

			// A finished task: the start, the screen reading and the final summary are in the user's language.
			a, id, rec := runTaskWithHubLocale(t, lang, false, `{"action":"finish","verified":true}`)
			out := waitUntilContains(t, a, id, "[done]")
			if !strings.Contains(out, txt.done) {
				t.Errorf("progress is not %q:\n%s", txt.done, out)
			}
			waitForSummary(t, rec, txt.connected)
			waitForSummary(t, rec, txt.taskDone)
			rec.mu.Lock()
			narration := strings.Join(rec.narrations, "|")
			rec.mu.Unlock()
			if !strings.Contains(narration, txt.readingScreen) {
				t.Errorf("observe narration is not %q: %s", txt.readingScreen, narration)
			}

			// A task stopped from the phone overlay: the cancel reason is in the user's language too.
			a2, id2, rec2 := runTaskWithHubLocale(t, lang, true, `{"action":"finish","verified":true}`)
			out2 := waitUntilContains(t, a2, id2, "[cancelled]")
			if !strings.Contains(out2, txt.stoppedFromOverlay) {
				t.Errorf("cancel reason is not %q:\n%s", txt.stoppedFromOverlay, out2)
			}
			waitForSummary(t, rec2, txt.stoppedFromOverlay)

			if lang == "en" {
				for _, shown := range []string{rec.all(), rec2.all()} {
					for _, r := range shown {
						if r >= 0x4E00 && r <= 0x9FFF {
							t.Fatalf("the phone was shown Chinese under en:\n%s", shown)
						}
					}
				}
			}
		})
	}
}

func TestDeviceFailureReasonsFollowTheTaskLanguage(t *testing.T) {
	kind, msg := formatDeviceFailureReason(runLocales["en"], "action", errDeviceDisconnected)
	if kind != "device_unavailable" || !strings.Contains(msg, "dropped its Hub connection during action") {
		t.Fatalf("en disconnect: %s %q", kind, msg)
	}
	kind, msg = formatDeviceFailureReason(runLocales["ja"], "observe", errTimeout)
	if kind != "timeout" || !strings.Contains(msg, "タイムアウト") {
		t.Fatalf("ja timeout: %s %q", kind, msg)
	}
	if _, msg = formatDeviceFailureReason(runTextsFor(""), "observe", errControlDisabled); !strings.Contains(msg, "远程屏幕操控") {
		t.Fatalf("default zh-Hans: %q", msg)
	}
}
