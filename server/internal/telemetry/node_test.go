package telemetry

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// The hub's send gives its call to the node a traceparent (SendTrace) once it went ahead, and the node's span of the
// send starts under it: one trace, message.node a child of message.send, with the node's phases on the way as integer
// attributes, ended by input_written. One that ends before input_written leaves failed. No parent, a malformed one or
// an unsampled one starts nothing, and a nil nodeSend records nothing.
func TestNodeSendContinuesTheHubsSend(t *testing.T) {
	quietEnv(t)
	rc, url := newReceiver(t)
	r := Start("persona-node", "v1", map[string]string{envEndpoint: url, envSampler: "parentbased_always_on"}, nil, t.Logf)
	if r == nil {
		t.Fatal("did not start")
	}
	key := new(int)
	if got := SendTrace(key); got != "" {
		t.Errorf("a send not followed has trace %q", got)
	}
	SendPhase(key, SendOrigin{}, phaseReceived, 0, true)
	if got := SendTrace(key); got != "" {
		t.Errorf("a send that did not go ahead has trace %q", got)
	}
	SendPhase(key, SendOrigin{}, phaseDispatched, 5*time.Millisecond, true)
	parent := SendTrace(key)
	if !regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`).MatchString(parent) {
		t.Fatalf("SendTrace = %q, want a sampled traceparent", parent)
	}
	ms := time.Millisecond
	t0 := time.Now()
	delivered := startNodeSend(parent, t0)
	delivered.phase("assistant_received", 0, true) // the start, not an attribute
	delivered.phase("typing_locked", 3*ms, true)
	delivered.phase("start_attempt_failed", 4*ms, false)
	delivered.phase(phaseInputWritten, 6*ms, false) // a write that failed: the attempt goes on
	delivered.phase(phaseInputWritten, 9*ms, true)
	delivered.phase("process_ready", 12*ms, true) // after the end
	delivered.end(t0.Add(20*ms), false)           // ended already
	refused := startNodeSend(parent, t0)
	refused.phase("typing_locked", ms, true)
	refused.phase("start_failed", 2*ms, false) // not one of the span's phases
	refused.end(t0.Add(2*ms), false)
	for _, p := range []string{"", "00-" + parent[3:52] + "-00", "garbage", "00-" + parent[3:35] + "-0000000000000000-01"} {
		if s := startNodeSend(p, t0); s != nil {
			t.Errorf("startNodeSend(%q) started a span", p)
		}
	}
	var none *nodeSend
	none.phase(phaseInputWritten, ms, true)
	none.end(t0, true)
	SendPhase(key, SendOrigin{}, phaseDelivered, 30*ms, true)
	r.Stop()

	rc.mu.Lock()
	defer rc.mu.Unlock()
	spans := map[string][]*tracepb.Span{}
	for _, body := range rc.bodies["/v1/traces"] {
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					spans[s.Name] = append(spans[s.Name], s)
				}
			}
		}
	}
	if len(spans[spanSend]) != 1 || len(spans[spanNode]) != 2 {
		t.Fatalf("%d message.send, %d message.node spans; want 1, 2", len(spans[spanSend]), len(spans[spanNode]))
	}
	send := spans[spanSend][0]
	if got := hex.EncodeToString(send.TraceId) + "-" + hex.EncodeToString(send.SpanId); got != parent[3:52] {
		t.Errorf("message.send is %s, the node was given %s", got, parent[3:52])
	}
	got := map[string]string{}
	for _, s := range spans[spanNode] {
		if string(s.TraceId) != string(send.TraceId) || string(s.ParentSpanId) != string(send.SpanId) {
			t.Errorf("message.node is not under message.send")
		}
		line := fmt.Sprintf("%d ms, status %v:", (s.EndTimeUnixNano-s.StartTimeUnixNano)/uint64(ms), s.Status.GetCode())
		for _, a := range s.Attributes {
			value := any(a.Value.GetIntValue())
			if v := a.Value.GetStringValue(); v != "" {
				value = v
			}
			line += fmt.Sprintf(" %s=%v", a.Key, value)
		}
		got[map[bool]string{true: "delivered", false: "refused"}[len(s.Attributes) > 2]] = line
	}
	want := map[string]string{
		"delivered": "9 ms, status STATUS_CODE_UNSET: persona.node.t.typing_locked=3 persona.node.t.start_attempt_failed=4 " +
			"persona.node.t.input_written=9 persona.send.outcome=ok",
		"refused": "2 ms, status STATUS_CODE_ERROR: persona.node.t.typing_locked=1 persona.send.outcome=failed",
	}
	for k := range want {
		if got[k] != want[k] {
			t.Errorf("%s: %s\nwant %s", k, got[k], want[k])
		}
	}
}

// A mark is the node's send_timing line as it was before the span: the send's trace id, the phase, the milliseconds
// since the node received it and ok. Without telemetry there is no span, and ending it does nothing.
func TestNodeSendTimingLogsTheSendTimingLine(t *testing.T) {
	quietEnv(t)
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	before := time.Now()
	timing := BeginNodeSend(logf, "a1b2c3d4e5f60718", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	if timing.Start().Before(before) || timing.Start().After(time.Now()) || timing.span != nil {
		t.Errorf("Start %v, span %v: want when Begin ran and no span with telemetry off", timing.Start(), timing.span)
	}
	timing.Mark("assistant_received", true)
	timing.Mark(phaseInputWritten, false)
	timing.End(errors.New("refused"))
	if len(lines) != 2 ||
		!regexp.MustCompile(`^send_timing trace=a1b2c3d4e5f60718 phase=assistant_received elapsed_ms=\d+ ok=true$`).MatchString(lines[0]) ||
		!regexp.MustCompile(`^send_timing trace=a1b2c3d4e5f60718 phase=input_written elapsed_ms=\d+ ok=false$`).MatchString(lines[1]) {
		t.Errorf("logged %q", lines)
	}
}

// A send that came through session.send carries one timing from when the node received it (WithNodeSend): the marks on
// the way, whichever way it goes, are that timing's (NodeSendOf), and assistantSend takes it instead of starting another
// (NodeSendIn) while that send is under way. Via notes the way it went in (an unlisted one is left out); Handed marks input_written once, so the
// terminal's own mark and the handler's after it make one line and one end. A context without one records nothing.
func TestNodeSendCarriedOnTheWay(t *testing.T) {
	quietEnv(t)
	rc, url := newReceiver(t)
	r := Start("persona-node", "v1", map[string]string{envEndpoint: url, envSampler: "parentbased_always_on"}, nil, t.Logf)
	if r == nil {
		t.Fatal("did not start")
	}
	key := new(int)
	SendPhase(key, SendOrigin{}, phaseDispatched, 0, true)
	parent := SendTrace(key)
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

	ctx := WithNodeSend(context.Background(), BeginNodeSend(logf, "a1b2c3d4e5f60718", parent))
	if in := NodeSendIn(ctx, logf, "other", ""); in.Start() != NodeSendOf(ctx).Start() {
		t.Error("NodeSendIn began another timing for a send that carries one")
	}
	NodeSendOf(ctx).Mark("checkpoint_waited", true)
	NodeSendOf(ctx).Mark("typing_locked", true)
	NodeSendOf(ctx).Via("terminal").Via("a-laptop").Mark("preflight_done", true)
	NodeSendOf(ctx).Mark(phaseInputWritten, true)
	if err := NodeSendOf(ctx).Handed(nil); err != nil {
		t.Fatal(err)
	}
	NodeSendOf(ctx).End(nil)

	refused := WithNodeSend(context.Background(), BeginNodeSend(logf, "b1b2c3d4e5f60718", parent))
	if err := NodeSendOf(refused).Via("codex_app").Handed(errors.New("busy")); err == nil {
		t.Fatal("Handed lost the error")
	}
	NodeSendOf(refused).End(errors.New("busy"))

	none := NodeSendOf(context.Background())
	none.Via("terminal").Mark("typing_locked", true)
	_ = none.Handed(nil)
	none.End(nil)
	if fresh := NodeSendIn(context.Background(), logf, "c1b2c3d4e5f60718", ""); fresh.state == nil {
		t.Error("NodeSendIn did not begin a timing for a send that carries none")
	}
	if again := NodeSendIn(ctx, logf, "a1b2c3d4e5f60718", ""); again.state == NodeSendOf(ctx).state {
		t.Error("NodeSendIn took a send's timing after the send ended")
	}
	SendPhase(key, SendOrigin{}, phaseDelivered, time.Millisecond, true)
	r.Stop()

	if len(lines) != 4 || !strings.Contains(lines[3], "phase=input_written") {
		t.Errorf("send_timing lines %q; want the four marks once each", lines)
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	got := []string{}
	for _, body := range rc.bodies["/v1/traces"] {
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					if s.Name != spanNode {
						continue
					}
					line := s.Status.GetCode().String() + ":"
					for _, a := range s.Attributes {
						if v := a.Value.GetStringValue(); v != "" {
							line += " " + a.Key + "=" + v
						} else {
							line += " " + a.Key
						}
					}
					got = append(got, line)
				}
			}
		}
	}
	slices.Sort(got)
	want := []string{
		"STATUS_CODE_ERROR: persona.node.route=codex_app persona.send.outcome=failed",
		"STATUS_CODE_UNSET: persona.node.t.checkpoint_waited persona.node.t.typing_locked persona.node.route=terminal " +
			"persona.node.t.preflight_done persona.node.t.input_written persona.send.outcome=ok",
	}
	if !slices.Equal(got, want) {
		t.Errorf("message.node spans:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A message typed into a terminal's Claude (Wrote(true)) keeps its span past input_written: the node answers only once its
// look at the transcript is over (#36087), and transcript_confirmed (the transcript showed it) or transcript_unconfirmed
// (the window ran out) ends the span, with how the send ended. The Handed after it and End make no second line or end.
func TestNodeSendTypedRunsOnToTheTranscript(t *testing.T) {
	quietEnv(t)
	rc, url := newReceiver(t)
	r := Start("persona-node", "v1", map[string]string{envEndpoint: url, envSampler: "parentbased_always_on"}, nil, t.Logf)
	if r == nil {
		t.Fatal("did not start")
	}
	key := new(int)
	SendPhase(key, SendOrigin{}, phaseDispatched, 0, true)
	parent := SendTrace(key)
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	for _, c := range []struct {
		seen bool
		err  error
	}{{true, nil}, {false, nil}, {false, errors.New("stuck in the box")}} {
		ctx := WithNodeSend(context.Background(), BeginNodeSend(logf, "a1b2c3d4e5f60718", parent))
		timing := NodeSendOf(ctx).Via("terminal")
		timing.Wrote(true)
		if timing.span.ended.Load() {
			t.Fatal("input_written ended the span of a send that awaits its transcript")
		}
		timing.Confirmed(c.seen, c.err)
		_ = timing.Handed(c.err)
		timing.End(c.err)
	}
	SendPhase(key, SendOrigin{}, phaseDelivered, time.Millisecond, true)
	r.Stop()

	if len(lines) != 6 || !strings.Contains(lines[0], "phase=input_written") || !strings.Contains(lines[1], "phase=transcript_confirmed ") ||
		!strings.Contains(lines[3], "phase=transcript_unconfirmed ") || !strings.Contains(lines[5], "phase=transcript_unconfirmed elapsed_ms") ||
		!strings.HasSuffix(lines[5], "ok=false") {
		t.Errorf("send_timing lines %q; want input_written and the look's end, once each", lines)
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	got := []string{}
	for _, body := range rc.bodies["/v1/traces"] {
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					if s.Name != spanNode {
						continue
					}
					line := s.Status.GetCode().String() + ":"
					for _, a := range s.Attributes {
						if v := a.Value.GetStringValue(); v != "" {
							line += " " + a.Key + "=" + v
						} else {
							line += " " + a.Key
						}
					}
					got = append(got, line)
				}
			}
		}
	}
	slices.Sort(got)
	want := []string{
		"STATUS_CODE_ERROR: persona.node.route=terminal persona.node.t.input_written persona.node.t.transcript_unconfirmed persona.send.outcome=failed",
		"STATUS_CODE_UNSET: persona.node.route=terminal persona.node.t.input_written persona.node.t.transcript_confirmed persona.send.outcome=ok",
		"STATUS_CODE_UNSET: persona.node.route=terminal persona.node.t.input_written persona.node.t.transcript_unconfirmed persona.send.outcome=ok",
	}
	if !slices.Equal(got, want) {
		t.Errorf("message.node spans:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Runtime marks runtime_called and runtime_answered around the node's call, and between them each mark the runtime gave
// in its answer, placed back from runtime_answered by how long before its ready it came and never before the call
// (#36136). A mark past ready or not one of runtimeMarks, an answer without ready or with a timing that is not numbers,
// and a failed call give none; a context without a timing still makes the call.
func TestNodeSendRuntimePlacesTheRuntimesMarks(t *testing.T) {
	quietEnv(t)
	for _, m := range runtimeMarks {
		if _, ok := nodePhaseKeys[m.phase]; !ok {
			t.Errorf("%s is not one of the span's phases", m.phase)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		var lines []string
		logf := func(format string, args ...any) {
			lines = append(lines, strings.TrimPrefix(fmt.Sprintf(format, args...), "send_timing trace=a1b2c3d4e5f60718 "))
		}
		timing := BeginNodeSend(logf, "a1b2c3d4e5f60718", "")
		var said json.RawMessage
		runtime := func(answer string, took time.Duration, err error) error {
			return timing.Runtime(&said, func() error {
				<-time.After(took)
				said = json.RawMessage(answer)
				return err
			})
		}
		<-time.After(5 * time.Millisecond)
		busy := errors.New("busy")
		for _, c := range []struct {
			answer string
			took   time.Duration
			err    error
		}{
			{`{"ok":true,"timing":{"turn":1,"credentials":2,"worker":5.5,"process":12,"session":18,"sent":25,"other":3,"ready":20}}`, 30 * time.Millisecond, nil},
			{`{"ok":true,"timing":{"turn":0,"session":990,"ready":1000}}`, 10 * time.Millisecond, nil}, // longer than the call
			{`{"ok":true,"timing":{"turn":3}}`, 0, nil},
			{`{"ok":true,"timing":{"turn":"soon","ready":4}}`, 0, nil},
			{`{"ok":true,"timing":{"turn":1,"ready":4}}`, 0, busy},
		} {
			if err := runtime(c.answer, c.took, c.err); err != c.err {
				t.Errorf("Runtime returned %v, want %v", err, c.err)
			}
		}
		want := []string{
			"phase=runtime_called elapsed_ms=5 ok=true", "phase=runtime_answered elapsed_ms=35 ok=true",
			"phase=runtime_turn elapsed_ms=16 ok=true", "phase=runtime_credentials elapsed_ms=17 ok=true",
			"phase=runtime_worker elapsed_ms=20 ok=true", "phase=runtime_process elapsed_ms=27 ok=true",
			"phase=runtime_session elapsed_ms=33 ok=true",
			"phase=runtime_called elapsed_ms=35 ok=true", "phase=runtime_answered elapsed_ms=45 ok=true",
			"phase=runtime_turn elapsed_ms=35 ok=true", "phase=runtime_session elapsed_ms=35 ok=true",
			"phase=runtime_called elapsed_ms=45 ok=true", "phase=runtime_answered elapsed_ms=45 ok=true",
			"phase=runtime_called elapsed_ms=45 ok=true", "phase=runtime_answered elapsed_ms=45 ok=true",
			"phase=runtime_called elapsed_ms=45 ok=true", "phase=runtime_answered elapsed_ms=45 ok=false",
		}
		if !slices.Equal(lines, want) {
			t.Errorf("logged\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
		}
	})
	called := false
	if err := NodeSendOf(context.Background()).Runtime(nil, func() error { called = true; return errors.New("x") }); err == nil || !called {
		t.Errorf("without a timing: called %t, err %v", called, err)
	}
}
