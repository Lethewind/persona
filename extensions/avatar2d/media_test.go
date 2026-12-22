package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	lk "github.com/livekit/server-sdk-go/v2"
	"golang.org/x/time/rate"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/listen"
)

func TestSessionControlsAndClear(t *testing.T) {
	svc := testService(t)
	ch := svc.active.Load()
	v, err := ch.view(160, 240)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &session{ctx: ctx, cancel: cancel, stats: &svc.stats, started: time.Now(), onVariant: svc.variantChanged, limiter: rate.NewLimiter(10, 10)}
	s.current.Store(v)
	sender := "speaker"
	s.agent.Store(&sender)
	var events []string
	p := newPlayer(s, func(method, payload string) { events = append(events, method+payload) })
	s.queue = []*segment{{pcm: make([]int16, samples*3), changed: time.Now(), end: true}}
	p.frame()
	if !p.active || p.played != samples {
		t.Fatal("playback did not begin")
	}
	if _, err := s.interrupt(lk.RpcInvocationData{CallerIdentity: "other"}); err == nil {
		t.Fatal("cleared by another participant")
	}
	rpc := func(who, payload string, variant bool) Doc {
		t.Helper()
		answer, e := s.rpc(variant)(lk.RpcInvocationData{CallerIdentity: who, Payload: payload})
		var reply Doc
		if e != nil || json.Unmarshal([]byte(answer), &reply) != nil {
			t.Fatal("RPC response", e)
		}
		return reply
	}
	if rpc("other", `{"name":"smile"}`, false)["ok"] != false {
		t.Fatal("unauthorized expression")
	}
	if rpc(sender, `{"name":"missing"}`, false)["error"] != "unknown_expression" {
		t.Fatal("unknown expression")
	}
	// A stream trailer can arrive just before the clear RPC, with all
	// currently available PCM already played.
	s.queue[0].pcm = s.queue[0].pcm[:samples]
	s.queue[0].closedAt = time.Now()
	p.frame()
	if len(events) != 1 {
		t.Fatal("trailer preempted the interruption", events)
	}
	if _, err = s.interrupt(lk.RpcInvocationData{CallerIdentity: sender}); err != nil {
		t.Fatal(err)
	}
	p.frame()
	if p.active || len(events) != 2 || !strings.Contains(events[1], `"interrupted":true`) {
		t.Fatal(events)
	}
	result := rpc(sender, `{"variant":"night","transition_ms":400}`, true)
	if result["poster"] != v.poster(1).etag || ch.variant.Load() != 1 {
		t.Fatal(result)
	}
	for range 13 {
		p.frame()
	}
	if p.anim.VariantAtEnd() != 1 {
		t.Fatal("variant not applied")
	}
	svc.readHistory()
	svc.record(s.report("ended"))
	other := &service{app: svc.app}
	other.readHistory()
	hist := other.history(2)
	if len(hist) != 1 || hist[0]["variant_rpc"] != 1. || hist[0]["clears"] != 1. || hist[0]["speech_frames"] != 1. {
		t.Fatalf("missing call stats: %v", hist)
	}
}
func TestProxyLaunchValidation(t *testing.T) {
	s := testService(t)
	mux := s.app.routes(true)
	for _, tc := range []struct {
		role, body string
		code       int
	}{{"read", `{}`, 403}, {"full", `{"room_name":"room","url":"ws://127.0.0.1:1"}`, 400}, {"full", `{"room_name":"room","url":"ws://127.0.0.1:1","token":"test-only","avatar_id":"absent"}`, 404}} {
		r := httptest.NewRequest("POST", "/launch?token=test-only", strings.NewReader(tc.body))
		r.Header.Set("X-Persona-Role", tc.role)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatal(w.Code, tc.code)
		}
	}
}
func TestMotionRPC(t *testing.T) {
	svc := testService(t)
	v, err := svc.active.Load().view(160, 240)
	if err != nil {
		t.Fatal(err)
	}
	// The placeholder has no listen object: quiet.
	if v.listen != (listen.Rules{React: .5, IntensityMax: .45}) {
		t.Fatalf("placeholder temperament %+v", v.listen)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &session{ctx: ctx, cancel: cancel, stats: &svc.stats, started: time.Now(), onVariant: svc.variantChanged, limiter: rate.NewLimiter(10, 10)}
	s.current.Store(v)
	sender := "speaker"
	s.agent.Store(&sender)
	draws := []float64{0}
	s.listener.Rand = func() float64 { x := draws[0]; draws = draws[1:]; return x }
	call := func(who, payload string) string {
		t.Helper()
		answer, e := s.motion(lk.RpcInvocationData{CallerIdentity: who, Payload: payload})
		if e != nil {
			t.Fatal(e)
		}
		return answer
	}
	for _, tc := range []struct{ who, payload, want string }{
		{"other", `{"channel":"head","action":"nod"}`, `{"ok":false,"error":"not_allowed"}`},
		{"", `{"channel":"head","action":"nod"}`, `{"ok":false,"error":"not_allowed"}`},
		{sender, `{"channel":"head"}`, `{"error":"bad_request","ok":false}`},
		{sender, `not json`, `{"error":"bad_request","ok":false}`},
		{sender, `{"channel":"face","action":"dance"}`, `{"error":"unknown_motion","ok":false}`},
	} {
		if got := call(tc.who, tc.payload); got != tc.want {
			t.Errorf("%s %s: %s, want %s", tc.who, tc.payload, got, tc.want)
		}
	}
	if len(s.pending) != 0 {
		t.Fatal("a refused motion was queued", s.pending)
	}
	// A reply is arriving: the motion still goes to the next frame, not to
	// the reply's timeline.
	s.queue = []*segment{{pcm: make([]int16, samples*3), changed: time.Now()}}
	got := call(sender, `{"channel":"face","action":"nod","intensity":1,"source":"listener"}`)
	if got != `{"action":"nod","channel":"head","ok":true,"shown":true}` {
		t.Fatal(got)
	}
	if len(s.pending) != 1 || len(s.queue[0].controls) != 0 {
		t.Fatalf("pending %+v, reply controls %+v", s.pending, s.queue[0].controls)
	}
	if c := s.pending[0]; c.Name != "nod" || c.Intensity != .45 || c.Duration != -1 || c.Offset != 0 || c.anchor != 0 {
		t.Fatalf("queued %+v", c)
	}
	p := newPlayer(s, func(string, string) {})
	p.frame()
	if len(s.pending) != 0 || p.anim.TopExpression != "nod" {
		t.Fatalf("the nod did not reach the animator: %q", p.anim.TopExpression)
	}
	// Filtered motions, at explicit times.
	now := time.Now()
	nod := []byte(`{"channel":"head","action":"nod"}`)
	s.listener.Commit(listen.Motion{Channel: "head", Action: "nod"}, now)
	answer := func(payload []byte, at time.Time) string {
		b, _ := json.Marshal(s.react(payload, at))
		return string(b)
	}
	if got = answer(nod, now.Add(3900*time.Millisecond)); got != `{"ok":true,"reason":"cooldown","shown":false}` {
		t.Fatal(got)
	}
	draws = []float64{.9, .1}
	if got = answer(nod, now.Add(4*time.Second)); got != `{"ok":true,"reason":"gated","shown":false}` {
		t.Fatal(got)
	}
	if got = answer([]byte(`{"channel":"gaze","action":"center"}`), now); got != `{"ok":true,"reason":"unsupported","shown":false}` {
		t.Fatal(got)
	}
	if got = answer([]byte(`{"channel":"head","action":"double_nod"}`), now); got != `{"action":"double_nod","channel":"head","ok":true,"shown":true}` {
		t.Fatal(got)
	}
	if len(s.pending) != 2 || s.pending[1].Offset != 400 {
		t.Fatalf("double nod %+v", s.pending)
	}
	// A full queue refuses the motion and starts no cooldown.
	s.pending = make([]command, 128)
	tilt := []byte(`{"channel":"head","action":"tilt_left"}`)
	draws = []float64{0, 0}
	if got = answer(tilt, now); got != `{"error":"busy","ok":false}` {
		t.Fatal(got)
	}
	s.pending = nil
	if got = answer(tilt, now); got != `{"action":"tilt_left","channel":"head","ok":true,"shown":true}` {
		t.Fatal(got)
	}
	if c := s.pending[0]; c.Name != "tilt" || c.Direction != "left" {
		t.Fatalf("tilt %+v", c)
	}
	s.limiter = rate.NewLimiter(0, 0)
	if got = call(sender, `{"channel":"head","action":"nod"}`); got != `{"ok":false,"error":"busy"}` {
		t.Fatal(got)
	}
	m := s.report("ended")["motions"].(Doc)
	if m["shown"] != int64(3) || m["cooldown"] != int64(1) || m["gated"] != int64(1) || m["unsupported"] != int64(1) {
		t.Fatalf("motion stats %v", m)
	}
}
func TestControlsDeclareListen(t *testing.T) {
	svc := testService(t)
	v, err := svc.active.Load().view(160, 240)
	if err != nil {
		t.Fatal(err)
	}
	const want = `"extensions":["listen.v1"]`
	b, _ := json.Marshal(v.controls(0))
	if !strings.Contains(string(b), want) || !strings.Contains(string(b), `"version":1`) {
		t.Fatalf("launch controls %s", b)
	}
	w := httptest.NewRecorder()
	svc.app.routes(false).ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
	var health struct{ Controls json.RawMessage }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &health) != nil || !strings.Contains(string(health.Controls), want) {
		t.Fatalf("/health %d %s", w.Code, w.Body)
	}
}
