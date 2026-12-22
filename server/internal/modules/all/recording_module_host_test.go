//go:build !persona_without_recording && !persona_core_only

package all

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modules/recording"
	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Wave A PR-A5 (#34532): the module's and the core seam's Host must stay the same wide interface, segmented into the
// same domain ports. These bidirectional compile-time assertions fail the build if a port gains, loses or changes a
// method on only one side.
var (
	_ recordinghost.Host = recording.Host(nil)
	_ recording.Host     = recordinghost.Host(nil)

	_ recordinghost.RuntimePort       = recording.RuntimePort(nil)
	_ recording.RuntimePort           = recordinghost.RuntimePort(nil)
	_ recordinghost.ContextPort       = recording.ContextPort(nil)
	_ recording.ContextPort           = recordinghost.ContextPort(nil)
	_ recordinghost.KBPort            = recording.KBPort(nil)
	_ recording.KBPort                = recordinghost.KBPort(nil)
	_ recordinghost.SettingsPort      = recording.SettingsPort(nil)
	_ recording.SettingsPort          = recordinghost.SettingsPort(nil)
	_ recordinghost.NotifyPort        = recording.NotifyPort(nil)
	_ recording.NotifyPort            = recordinghost.NotifyPort(nil)
	_ recordinghost.TodoPort          = recording.TodoPort(nil)
	_ recording.TodoPort              = recordinghost.TodoPort(nil)
	_ recordinghost.ModelPort         = recording.ModelPort(nil)
	_ recording.ModelPort             = recordinghost.ModelPort(nil)
	_ recordinghost.FleetPort         = recording.FleetPort(nil)
	_ recording.FleetPort             = recordinghost.FleetPort(nil)
	_ recordinghost.OriginPort        = recording.OriginPort(nil)
	_ recording.OriginPort            = recordinghost.OriginPort(nil)
	_ recordinghost.SessionPort       = recording.SessionPort(nil)
	_ recording.SessionPort           = recordinghost.SessionPort(nil)
	_ recordinghost.TranscriptionPort = recording.TranscriptionPort(nil)
	_ recording.TranscriptionPort     = recordinghost.TranscriptionPort(nil)
	_ recordinghost.SpacePort         = recording.SpacePort(nil)
	_ recording.SpacePort             = recordinghost.SpacePort(nil)
)

const (
	moduleMeetingID = "33333333-3333-4333-8333-333333333333"
	moduleOtherID   = "44444444-4444-4444-8444-444444444444"
)

// recordingModule serves the registered layer over a real store. Background
// events can still be reading the old engine when a test reopens the store.
type recordingModule struct {
	recordinghost.Host
	t                            *testing.T
	ctx                          context.Context
	dir                          string
	mux                          *http.ServeMux
	layer                        recordinghost.Layer
	current                      atomic.Pointer[kb.Engine]
	tr                           *recordingReplay
	owner, track, reply          string
	modelErr                     error
	pushes                       []assistantwire.Notification
	channels                     int
	speakerTurnsImport, readOnly bool
	mu                           sync.Mutex
	liveEvents                   []map[string]any
	feedTimers                   atomic.Int32
}

func newRecordingModule(t *testing.T) *recordingModule {
	t.Helper()
	return openRecordingModule(t, t.TempDir())
}

// recordingModuleKnobs are the short timings and counting timer the module tests run with.
func recordingModuleKnobs(m *recordingModule) *recordingwire.Knobs {
	return recordingwire.NewKnobs(
		map[string]time.Duration{
			"replayAhead": time.Second, "audioAckEvery": 30 * time.Millisecond, "liveEvery": time.Millisecond,
			"finalEvery": 10 * time.Millisecond, "finalGapWait": 0, "hubTick": 10 * time.Millisecond, "fallbackAfter": 300 * time.Millisecond,
		}, map[string][]time.Duration{"finalRetries": {0, 0}},
		time.Now, func(time.Duration, func()) func() bool {
			m.feedTimers.Add(1)
			return func() bool { return true }
		})
}

func openRecordingModule(t *testing.T, dir string) *recordingModule {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	m := &recordingModule{t: t, ctx: ctx, dir: dir, mux: http.NewServeMux()}
	layer, ok := recordinghost.New(moduleswitch.Set{}, m, recordingModuleKnobs(m))
	if !ok {
		t.Fatal("recording module missing")
	}
	m.layer = layer
	m.reopen(false)
	layer.Routes(func(http.ResponseWriter, *http.Request) recordingwire.SyncStore { return m.engine() })
	t.Cleanup(func() {
		stop()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := layer.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	return m
}

func (m *recordingModule) reopen(ro bool) {
	m.t.Helper()
	open := kb.NewStore
	if ro {
		open = kb.OpenReadOnly
	}
	st, err := open(m.dir)
	if err != nil {
		m.t.Fatal(err)
	}
	e := &kb.Engine{Store: st}
	if !ro {
		e.TranscriptionReady = m.TranscriptionReadyAwait
		e.Model = m
		e.HookRecording(m.layer.Hook)
		e.ObserveChanges()
	}
	m.current.Store(e)
}

func (m *recordingModule) engine() *kb.Engine { return m.current.Load() }
func (m *recordingModule) writers() *writers.Writers {
	return writers.Of(m.engine().RecordingProvider())
}

func (m *recordingModule) JSONMax(_ context.Context, _, _ string, _ int, out any) error {
	if m.modelErr != nil {
		return m.modelErr
	}
	return json.Unmarshal([]byte(m.reply), out)
}

func (m *recordingModule) Handle(pattern string, fn http.HandlerFunc) { m.mux.HandleFunc(pattern, fn) }
func (m *recordingModule) RunCtx() context.Context                    { return m.ctx }
func (m *recordingModule) Logf(f string, a ...any)                    { m.t.Logf(f, a...) }
func (m *recordingModule) MeetingStore(context.Context) (recordingwire.MeetingStore, error) {
	return m.engine(), nil
}

func (m *recordingModule) KBWake()                         {}
func (m *recordingModule) KBConnected() bool               { return true }
func (m *recordingModule) KBReadOnly(context.Context) bool { return m.readOnly }
func (m *recordingModule) MeetingPolicy(context.Context) recordingwire.MeetingPolicy {
	return recordingwire.MeetingPolicy{SpeakerTurnsImport: m.speakerTurnsImport}
}
func (m *recordingModule) InSpaceRecording(_ context.Context, id string) bool { return m.track == id }
func (m *recordingModule) SpaceRecordingStates(context.Context) ([]recordingwire.RecordingState, []string) {
	return nil, nil
}

func (m *recordingModule) DeleteSpaceRecording(http.ResponseWriter, *http.Request, string) bool {
	return false
}

func (m *recordingModule) TranscriptionReadyAwait() bool { return true }

func (m *recordingModule) MainSession(context.Context) (string, string) { return "server", "main" }
func (m *recordingModule) WebBase(context.Context) string               { return "" }
func (m *recordingModule) Owner(context.Context) string                 { return m.owner }
func (m *recordingModule) Location(context.Context) *time.Location      { return time.UTC }
func (m *recordingModule) Lang(context.Context) i18n.Lang               { return i18n.En }
func (m *recordingModule) AppLang(_ context.Context, lang string) i18n.Lang {
	return i18n.Lang(lang).Or(i18n.En)
}

func (m *recordingModule) Hello(context.Context) assistantwire.Hello                { return assistantwire.Hello{} }
func (m *recordingModule) OriginsOf(context.Context, string) []recordinghost.Origin { return nil }
func (m *recordingModule) Notify(_ context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error) {
	m.pushes = append(m.pushes, n)
	return assistantwire.NotifyResult{OK: true, Devices: new(1)}, nil
}

func (m *recordingModule) NoteCard(context.Context, string, assistantwire.Notification, assistantwire.NotifyResult) {
}
func (m *recordingModule) ChannelsPushed(string, string, string, string) { m.channels++ }
func (m *recordingModule) Event(_ context.Context, ev map[string]any) {
	if ev["type"] != "meeting_live" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.liveEvents = append(m.liveEvents, ev)
}

func (m *recordingModule) request(method, path, role string, data []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	req.Header.Set("Accept-Language", "ja")
	w := httptest.NewRecorder()
	m.mux.ServeHTTP(w, req)
	return w
}

func (m *recordingModule) do(method, path, role string, body any, want int) map[string]any {
	m.t.Helper()
	var raw []byte
	switch b := body.(type) {
	case nil:
	case string:
		raw = []byte(b) // Send malformed JSON verbatim, as in the module fixture.
	default:
		var err error
		raw, err = json.Marshal(b)
		if err != nil {
			m.t.Fatal(err)
		}
	}
	w := m.request(method, path, role, raw)
	if w.Code != want {
		m.t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		m.t.Fatal(err)
	}
	return out
}

func (m *recordingModule) upload(id string, rev int, fields map[string]any) map[string]any {
	m.t.Helper()
	body := map[string]any{"revision": rev, "started_at": time.Now().Add(-time.Hour).UTC(), "device": "phone",
		"kind": "meeting", "language": "en-US", "segments": []any{}, "complete": false}
	maps.Copy(body, fields)
	return m.do("PUT", "/api/v1/recordings/"+id, "", body, http.StatusOK)
}

func (m *recordingModule) roomUp(id, role string) {
	m.t.Helper()
	out := m.upload(id, 1, map[string]any{"room": map[string]any{"attendance": role}, "title": "Design review", "private": false})
	if room, _ := out["room"].(map[string]any); room["state"] != "none" || out["attendance"] != role {
		m.t.Fatalf("upload: %v", out)
	}
	if _, err := m.writers().MeetingUpdate(id, func(v *recordingwire.Meeting, _ recordingwire.Recording) error {
		v.Room.State = recordingwire.RoomReady
		v.Room.SessionID = "room"
		v.Room.MachineID = "server"
		return nil
	}); err != nil {
		m.t.Fatal(err)
	}
}

func meetingLivePath(id string) string { return "/api/v1/recordings/" + id + "/live" }
func wantRecordingCode(t *testing.T, body map[string]any, code string) {
	t.Helper()
	if body["code"] != code {
		t.Fatalf("code %v, want %s: %v", body["code"], code, body)
	}
}

func waitForRecording(t *testing.T, what string, ready func() bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(5 * time.Second)
	for !ready() {
		select {
		case <-tick.C:
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestRecordingHooksFollowWritableReopens(t *testing.T) {
	m := newRecordingModule(t)
	for _, ro := range []bool{false, true, false} {
		m.reopen(ro)
		e := m.engine()
		if ro {
			if err := writers.New(e.RecordingCore(), nil).AskMinutes(moduleMeetingID); !errors.Is(err, kb.ErrReadOnly) {
				t.Fatalf("read-only minutes request: %v", err)
			}
			if _, off := e.RecordingProvider().(recordingwire.NoProvider); !off || e.MeetingChanged != nil || e.DayRecordingName != nil {
				t.Fatal("read-only request installed recording hooks")
			}
			continue
		}
		if w := m.writers(); w == nil || e.RecordingProvider() != w || e.RecordingCore().Provider() != w || e.MeetingChanged == nil || e.DayRecordingName == nil {
			t.Fatal("writable engine and store did not receive the recording hooks")
		}
		const day = "2026-11-11"
		if got := e.DayRecordingName(day); got != i18n.T(m.Lang(t.Context()), "assistant-day-recap.name", i18n.Args{"date": day}) {
			t.Fatalf("day name %q", got)
		}
	}
}

// A fresh layer must schedule the attended meeting from the saved live log.
func TestRecordingMeetingFeedResumesAfterReopen(t *testing.T) {
	first := newRecordingModule(t)
	first.upload(moduleMeetingID, 1, map[string]any{"attendance": "listener"})
	if _, _, err := first.writers().LiveAppend(moduleMeetingID, 0, []recordingwire.LiveSegment{{Start: 1, End: 2, Text: "Ada: hello."}}); err != nil {
		t.Fatal(err)
	}
	next := openRecordingModule(t, first.dir)
	next.layer.AttendResume(next.engine().RecordingProvider())
	live, _, err := next.writers().LiveRead(moduleMeetingID)
	if err != nil || len(live.Segments) != 1 || live.Segments[0].Text != "Ada: hello." || live.Fed != 0 || next.feedTimers.Load() != 1 {
		t.Fatalf("resumed feed: %+v, timers %d, err %v", live, next.feedTimers.Load(), err)
	}
}
