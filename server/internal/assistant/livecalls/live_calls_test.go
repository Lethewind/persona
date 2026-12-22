package livecalls

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// fakeHost is the calls' Host in their tests: the platform's fake (its routes, and its app calls, which answer the
// hub's devices.describe) and the live_calls messages the calls had it send.
type fakeHost struct {
	*platformtest.FakeBase
	lmu  sync.Mutex
	msgs []assistantwire.LiveCallsChanged
}

var _ Host = (*fakeHost)(nil)

func (h *fakeHost) BroadcastLiveCalls(_ context.Context, end ...assistantwire.LiveCallID) {
	h.lmu.Lock()
	h.msgs = append(h.msgs, assistantwire.LiveCallsChanged{Type: assistantwire.LiveCallsMessageTypeLiveCalls, End: end})
	h.lmu.Unlock()
}

func (h *fakeHost) told() []assistantwire.LiveCallsChanged {
	h.lmu.Lock()
	defer h.lmu.Unlock()
	return slices.Clone(h.msgs)
}

// liveTest is the calls on a fake Host; s serves the routes they served, as the assistant's mux does.
type liveTest struct {
	s     *http.ServeMux
	calls *Calls
}

// newLiveTest is the calls on a fake Host whose hub names device dev_phone "iPhone" (a phone) and knows no other.
func newLiveTest(t *testing.T) (*liveTest, *fakeHost) {
	t.Helper()
	h := &fakeHost{FakeBase: platformtest.NewBase(t)}
	h.SetDevices(assistantwire.Device{ID: "mac"})
	h.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "conv"})
	h.HandleAppCalls(func(_ context.Context, app, method string, params any) (any, error) {
		if app != assistantwire.AppDevices || method != assistantwire.DevicesDescribeMethod {
			return nil, fmt.Errorf("no app call %s %s", app, method)
		}
		raw, _ := json.Marshal(params)
		var req assistantwire.DevicesDescribe
		_ = json.Unmarshal(raw, &req)
		out := assistantwire.DevicesDescribed{Devices: []assistantwire.OwnerDevice{}}
		if slices.Contains(req.Ids, "dev_phone") {
			out.Devices = append(out.Devices, assistantwire.OwnerDevice{ID: "dev_phone", Name: "iPhone", Kind: assistantwire.OwnerDeviceKindPhone})
		}
		return out, nil
	})
	calls := &Calls{}
	New(h, calls).Routes()
	mux := http.NewServeMux()
	for _, p := range h.Patterns() {
		mux.HandleFunc(p, h.Route(p))
	}
	t.Cleanup(func() {
		calls.mu.Lock()
		if calls.sweep != nil {
			calls.sweep.Stop()
		}
		calls.mu.Unlock()
	})
	return &liveTest{s: mux, calls: calls}, h
}

// liveRequest is a request as the hub relays it: headers by name (X-Persona-*).
func liveRequest(s http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

var (
	voiceExtension = map[string]string{assistantwire.RoleHeader: roleFull} // the hub's own token: the built-in voice extension
	phoneDevice    = map[string]string{assistantwire.RoleHeader: roleFull, extwire.HeaderDevice: "dev_phone"}
	webDevice      = map[string]string{assistantwire.RoleHeader: roleFull, extwire.HeaderDevice: "dev_web"}
)

func liveList(t *testing.T, s http.Handler) []assistantwire.LiveCall {
	t.Helper()
	w := liveRequest(s, "GET", "/api/v1/assistant/live-calls", "", webDevice)
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	var out assistantwire.LiveCalls
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Calls == nil {
		t.Fatalf("list: %v %s", err, w.Body)
	}
	return out.Calls
}

func reportVoice(t *testing.T, s http.Handler, id, device, session string, who map[string]string) assistantwire.LiveCallReported {
	t.Helper()
	body, _ := json.Marshal(assistantwire.LiveCallReport{DeviceID: wireids.DeviceID(device), MachineID: "mac", SessionID: wireids.SessionID(session),
		StartedAt: time.Now().Add(-time.Minute)})
	w := liveRequest(s, "PUT", "/api/v1/assistant/live-calls/"+id, string(body), who)
	if w.Code != http.StatusOK {
		t.Fatalf("report %s: %d %s", id, w.Code, w.Body)
	}
	var out assistantwire.LiveCallReported
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

// TestLiveVoiceCall: the voice extension's first report puts the call, named as the hub names its device, and tells
// the apps once; its heartbeat tells nobody; another device ends it (the message names it, the next report says so);
// the extension's end takes it out.
func TestLiveVoiceCall(t *testing.T) {
	ct, h := newLiveTest(t)
	s := ct.s
	if got := liveList(t, s); len(got) != 0 {
		t.Fatalf("calls before any: %+v", got)
	}
	reportVoice(t, s, "voice-a1", "dev_phone", "conv", voiceExtension)
	calls := liveList(t, s)
	if len(calls) != 1 || calls[0].ID != "voice-a1" || calls[0].Kind != assistantwire.LiveCallKindVoice || calls[0].SessionID != "conv" ||
		calls[0].Device != (assistantwire.OwnerDevice{ID: "dev_phone", Name: "iPhone", Kind: assistantwire.OwnerDeviceKindPhone}) {
		t.Fatalf("calls = %+v", calls)
	}
	if n := len(h.told()); n != 1 {
		t.Fatalf("live_calls told %d times after the first report, want 1", n)
	}
	if out := reportVoice(t, s, "voice-a1", "dev_phone", "conv", voiceExtension); out.Ending {
		t.Fatal("a heartbeat says ending with nobody asking")
	}
	if n := len(h.told()); n != 1 {
		t.Fatalf("a heartbeat told the apps (%d messages)", n)
	}

	// A device the hub does not name goes by its id.
	reportVoice(t, s, "voice-b2", "dev_gone", "conv2", voiceExtension)
	if calls := liveList(t, s); len(calls) != 2 || calls[1].Device != (assistantwire.OwnerDevice{ID: "dev_gone"}) || calls[0].Here || calls[1].Here {
		t.Fatalf("calls = %+v", calls)
	}
	// The device a call is on reads it as here; another device does not (liveList asks as dev_web).
	w := liveRequest(s, "GET", "/api/v1/assistant/live-calls", "", phoneDevice)
	var mine assistantwire.LiveCalls
	if json.Unmarshal(w.Body.Bytes(), &mine) != nil || len(mine.Calls) != 2 || !mine.Calls[0].Here || mine.Calls[1].Here {
		t.Fatalf("the phone's list = %s", w.Body)
	}

	if w := liveRequest(s, "POST", "/api/v1/assistant/live-calls/voice-a1/end", "", webDevice); w.Code != http.StatusNoContent {
		t.Fatalf("end: %d %s", w.Code, w.Body)
	}
	told := h.told()
	if last := told[len(told)-1]; !slices.Equal(last.End, []assistantwire.LiveCallID{"voice-a1"}) {
		t.Fatalf("the end's message = %+v", last)
	}
	if calls := liveList(t, s); !calls[0].Ending || calls[1].Ending {
		t.Fatalf("calls after the end = %+v", calls)
	}
	if out := reportVoice(t, s, "voice-a1", "dev_phone", "conv", voiceExtension); !out.Ending {
		t.Fatal("the next report does not say ending")
	}

	if w := liveRequest(s, "DELETE", "/api/v1/assistant/live-calls/voice-a1", "", voiceExtension); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if calls := liveList(t, s); len(calls) != 1 || calls[0].ID != "voice-b2" {
		t.Fatalf("calls after the delete = %+v", calls)
	}
	if w := liveRequest(s, "POST", "/api/v1/assistant/live-calls/voice-a1/end", "", webDevice); w.Code != http.StatusNotFound {
		t.Fatalf("ending a call that ended: %d", w.Code)
	}
}

// TestLiveCallsCallers: the hub's own token (the built-in voice extension on the hub's manager) or an extension's
// token reported here by the hub for a route its scopes open (agents.control) reports calls; a device or
// answer-only credential does not. Only one of the owner's own signed-in devices ends one: not a pairing token, an
// extension or the master token.
func TestLiveCallsCallers(t *testing.T) {
	ct, _ := newLiveTest(t)
	s := ct.s
	body := `{"device_id":"dev_phone","machine_id":"mac","session_id":"conv","started_at":"2026-12-03T09:00:00Z"}`
	for name, who := range map[string]map[string]string{
		"a device":                        phoneDevice,
		"a read-only one":                 {assistantwire.RoleHeader: "answer"},
		"an extension without its header": {assistantwire.RoleHeader: roleExtension},
	} {
		if w := liveRequest(s, "PUT", "/api/v1/assistant/live-calls/voice-x", body, who); w.Code != http.StatusForbidden {
			t.Errorf("%s reported a call: %d", name, w.Code)
		}
		if w := liveRequest(s, "DELETE", "/api/v1/assistant/live-calls/voice-x", "", who); w.Code != http.StatusForbidden {
			t.Errorf("%s ended a report: %d", name, w.Code)
		}
	}
	for name, who := range map[string]map[string]string{
		"the voice extension":      {assistantwire.RoleHeader: roleExtension, extwire.HeaderExtension: "voice"},
		"another scoped extension": {assistantwire.RoleHeader: roleExtension, extwire.HeaderExtension: "notes"},
	} {
		reportVoice(t, s, "voice-ext", "dev_phone", "conv", who)
		if w := liveRequest(s, "DELETE", "/api/v1/assistant/live-calls/voice-ext", "", who); w.Code != http.StatusNoContent {
			t.Errorf("%s ended a report: %d", name, w.Code)
		}
	}
	for name, b := range map[string]string{
		"no device":  `{"machine_id":"mac","session_id":"conv","started_at":"2026-12-03T09:00:00Z"}`,
		"no session": `{"device_id":"dev_phone","machine_id":"mac","started_at":"2026-12-03T09:00:00Z"}`,
		"no start":   `{"device_id":"dev_phone","machine_id":"mac","session_id":"conv"}`,
	} {
		if w := liveRequest(s, "PUT", "/api/v1/assistant/live-calls/voice-x", b, voiceExtension); w.Code != http.StatusBadRequest {
			t.Errorf("a report with %s: %d", name, w.Code)
		}
	}
	if w := liveRequest(s, "PUT", "/api/v1/assistant/live-calls/"+strings.Repeat("x", 65), body, voiceExtension); w.Code != http.StatusBadRequest {
		t.Errorf("a long id: %d", w.Code)
	}
	reportVoice(t, s, "voice-x", "dev_phone", "conv", voiceExtension)
	for name, who := range map[string]map[string]string{
		"a pairing token":  {assistantwire.RoleHeader: roleFull, extwire.HeaderDevice: "pair_abc", extwire.HeaderPaired: "1"},
		"an extension":     {assistantwire.RoleHeader: roleExtension, extwire.HeaderExtension: "voice"},
		"the master token": voiceExtension,
		"a read-only one":  {assistantwire.RoleHeader: "answer", extwire.HeaderDevice: "dev_watch"},
	} {
		if w := liveRequest(s, "POST", "/api/v1/assistant/live-calls/voice-x/end", "", who); w.Code != http.StatusForbidden {
			t.Errorf("%s ended a call: %d", name, w.Code)
		}
	}
	if calls := liveList(t, s); len(calls) != 1 || calls[0].Ending {
		t.Fatalf("calls = %+v", calls)
	}
}

// TestLiveCallsExtensionOwnership: an extension's report names its own manager's machine and session
// (docs/assistant/managers.md "Ownership"); another manager's machine or session gets 403 other_manager and lists
// no call.
func TestLiveCallsExtensionOwnership(t *testing.T) {
	ct, _ := newLiveTest(t)
	s := ct.s
	who := map[string]string{assistantwire.RoleHeader: roleExtension, extwire.HeaderExtension: "voice"}
	for _, c := range []struct {
		name, machine, session, id string
		code                       int
	}{
		{"own machine and session", "mac", "conv", "voice-own", http.StatusOK},
		{"another manager's machine", "other-mac", "conv", "voice-other-machine", http.StatusForbidden},
		{"another manager's session", "mac", "other-conv", "voice-other-session", http.StatusForbidden},
	} {
		body := `{"device_id":"dev_phone","machine_id":"` + c.machine + `","session_id":"` + c.session + `","started_at":"2026-12-03T09:00:00Z"}`
		w := liveRequest(s, "PUT", "/api/v1/assistant/live-calls/"+c.id, body, who)
		if w.Code != c.code {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.code)
			continue
		}
		if c.code == http.StatusForbidden && !strings.Contains(w.Body.String(), `"code":"other_manager"`) {
			t.Errorf("%s: body %s, want code other_manager", c.name, w.Body)
		}
	}
	if calls := liveList(t, s); len(calls) != 1 || calls[0].ID != "voice-own" {
		t.Fatalf("calls = %+v", calls)
	}
}

// TestLiveCallsOver: a voice call not reported for a minute is over, and the apps hear of it; a full registry takes no
// more.
func TestLiveCallsOver(t *testing.T) {
	var l Calls
	now := time.Now()
	call := func(id string) assistantwire.LiveCall {
		return assistantwire.LiveCall{ID: assistantwire.LiveCallID(id), Kind: assistantwire.LiveCallKindVoice, Device: assistantwire.OwnerDevice{ID: "dev_phone"},
			MachineID: "mac", SessionID: "conv", StartedAt: now}
	}
	if changed, _, _ := l.put(call("a"), now.Add(liveVoiceStale), now); !changed {
		t.Fatal("a new call is no change")
	}
	if changed, _, _ := l.put(call("a"), now.Add(20*time.Second+liveVoiceStale), now.Add(20*time.Second)); changed {
		t.Fatal("a heartbeat is a change")
	}
	moved := call("a")
	moved.SessionID = "conv2"
	if changed, _, _ := l.put(moved, now.Add(25*time.Second+liveVoiceStale), now.Add(25*time.Second)); !changed {
		t.Fatal("a call that moved to another conversation is no change")
	}
	if got := l.nextOver(); !got.Equal(now.Add(25*time.Second + liveVoiceStale)) {
		t.Fatalf("next over = %v", got)
	}
	if calls, dropped := l.list(now.Add(80 * time.Second)); dropped || len(calls) != 1 {
		t.Fatalf("at 80 s: %+v %v", calls, dropped)
	}
	if calls, dropped := l.list(now.Add(86 * time.Second)); !dropped || len(calls) != 0 {
		t.Fatalf("at 86 s: %+v %v", calls, dropped)
	}
	for i := range liveCallsMost {
		if _, _, full := l.put(call(strings.Repeat("c", i+1)), now.Add(time.Hour), now); full {
			t.Fatalf("full at %d", i)
		}
	}
	if _, _, full := l.put(call("one-more"), now.Add(time.Hour), now); !full {
		t.Fatal("a full registry took one more")
	}
}

func TestLiveCallsD3AdmissionClosedDuringHandover(t *testing.T) {
	ct, _ := newLiveTest(t)
	s := ct.s

	// Start an active call before handover freeze.
	reportVoice(t, s, "voice-active", "dev_phone", "conv", voiceExtension)
	if got := ct.calls.ActiveCount(time.Now()); got != 1 {
		t.Fatalf("ActiveCount = %d, want 1", got)
	}

	// Close D3 admission (handover freeze): heartbeat for EXISTING call MUST still succeed (200),
	// while a BRAND-NEW call MUST be rejected with 503 + Retry-After: 5.
	admit := false
	ct.calls.SetD3Admit(func() bool { return admit })

	reportVoice(t, s, "voice-active", "dev_phone", "conv", voiceExtension)

	body := `{"device_id":"dev_phone","machine_id":"mac","session_id":"conv","started_at":"2026-12-03T09:00:00Z"}`
	w := liveRequest(s, "PUT", "/api/v1/assistant/live-calls/voice-new-during-freeze", body, voiceExtension)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("new call during D3 freeze = %d %s, want 503", w.Code, w.Body)
	}
	if ra := w.Header().Get("Retry-After"); ra != "5" {
		t.Fatalf("Retry-After = %q, want \"5\"", ra)
	}
	if got := ct.calls.ActiveCount(time.Now()); got != 1 {
		t.Fatalf("ActiveCount after rejected new call = %d, want 1", got)
	}

	// Re-open D3 admission -> new call succeeds again.
	admit = true
	reportVoice(t, s, "voice-new-during-freeze", "dev_phone", "conv", voiceExtension)
	if got := ct.calls.ActiveCount(time.Now()); got != 2 {
		t.Fatalf("ActiveCount after reopen = %d, want 2", got)
	}
}

func TestPutLiveCallBroadcastsDroppedExpiredCallOn503(t *testing.T) {
	ct, h := newLiveTest(t)
	now := time.Now()

	// Seed an already-expired voice call (e.g. reporter disconnected without DELETE).
	expired := assistantwire.LiveCall{
		ID:        "voice-expired",
		Kind:      assistantwire.LiveCallKindVoice,
		Device:    assistantwire.OwnerDevice{ID: "dev_phone", Name: "iPhone", Kind: assistantwire.OwnerDeviceKindPhone},
		MachineID: "mac",
		SessionID: "conv",
		StartedAt: now.Add(-2 * time.Minute),
	}
	ct.calls.put(expired, now.Add(-time.Second), now.Add(-2*time.Minute))

	// Close D3 admission (manager handover freeze) so a new call report receives 503.
	ct.calls.SetD3Admit(func() bool { return false })

	body := `{"device_id":"dev_phone","machine_id":"mac","session_id":"conv","started_at":"2026-12-03T09:00:00Z"}`
	w := liveRequest(ct.s, "PUT", "/api/v1/assistant/live-calls/voice-new", body, voiceExtension)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d %s, want 503", w.Code, w.Body)
	}
	if ra := w.Header().Get("Retry-After"); ra != "5" {
		t.Fatalf("Retry-After = %q, want \"5\"", ra)
	}
	if got := ct.calls.ActiveCount(time.Now()); got != 0 {
		t.Fatalf("ActiveCount = %d, want 0 (expired call dropped)", got)
	}
	if got := len(h.told()); got != 1 {
		t.Fatalf("live_calls broadcasts = %d, want 1 so apps clear the dropped expired call", got)
	}
}

func TestArmLiveSweepConcurrentUpdatesKeepTimerArmed(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t)}
	calls := &Calls{}
	comp := New(h, calls)
	t.Cleanup(func() {
		calls.mu.Lock()
		if calls.sweep != nil {
			calls.sweep.Stop()
		}
		calls.mu.Unlock()
	})

	callA := assistantwire.LiveCall{
		ID: "voice-a", Kind: assistantwire.LiveCallKindVoice,
		Device: assistantwire.OwnerDevice{ID: "dev_phone"}, MachineID: "mac", SessionID: "conv",
	}
	callB := assistantwire.LiveCall{
		ID: "voice-b", Kind: assistantwire.LiveCallKindVoice,
		Device: assistantwire.OwnerDevice{ID: "dev_phone"}, MachineID: "mac", SessionID: "conv",
	}

	for i := range 200 {
		now := time.Now()
		calls.remove(callB.ID)
		calls.put(callA, now.Add(time.Hour), now)
		comp.armLiveSweep()

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			calls.remove(callA.ID)
			comp.armLiveSweep()
		}()
		go func() {
			defer wg.Done()
			<-start
			calls.put(callB, now.Add(time.Hour), now)
			comp.armLiveSweep()
		}()
		close(start)
		wg.Wait()

		calls.mu.Lock()
		active := len(calls.calls)
		armed := calls.sweep != nil
		calls.mu.Unlock()
		if active != 1 || !armed {
			t.Fatalf("round %d: active=%d armed=%v, want active=1 with sweep timer armed", i, active, armed)
		}
	}
}
