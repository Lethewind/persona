package voice

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Initialize the extension over the SDK protocol. Exercise its app socket
// with unpaced synthetic microphone frames, a scripted provider and a loopback
// hub. Durations include socket and scheduling overhead. They exclude a real
// provider, device buffering and audible output.
func TestProgramDuplexLatencyAtAppSocket(t *testing.T) {
	var audio, clear, tool []time.Duration
	for i := 1; i <= 20; i++ {
		if !t.Run(fmt.Sprintf("call-%02d", i), func(t *testing.T) {
			firstPCM, cleared, result := measureDuplexTurn(t)
			audio = append(audio, firstPCM)
			clear = append(clear, cleared)
			tool = append(tool, result)
		}) {
			return // Never summarize a partially failed run.
		}
	}
	report := func(name string, samples []time.Duration) {
		if len(samples) == 0 {
			return // A subtest filter can select no calls.
		}
		p50, p95 := duplexPercentiles(samples)
		t.Logf("synthetic loopback %s n=%d p50=%s p95=%s", name, len(samples), p50, p95)
	}
	report("pause_to_first_audio", audio)
	report("interrupt_to_clear", clear)
	report("tool_call_round_trip", tool)
}

// Nearest rank over a nonempty sample, in place.
func duplexPercentiles(samples []time.Duration) (time.Duration, time.Duration) {
	slices.Sort(samples)
	n := len(samples)
	return samples[(50*n-1)/100], samples[(95*n-1)/100]
}

func TestProgramDuplexPercentiles(t *testing.T) {
	var samples []time.Duration
	for i := 100; i > 0; i-- {
		samples = append(samples, time.Duration(i)*time.Millisecond)
	}
	if p50, p95 := duplexPercentiles(samples); p50 != 50*time.Millisecond || p95 != 95*time.Millisecond {
		t.Fatalf("unexpected ranks %s and %s", p50, p95)
	}
	if p50, p95 := duplexPercentiles(samples[:1]); p50 != time.Millisecond || p95 != p50 {
		t.Fatalf("unexpected single sample %s and %s", p50, p95)
	}
}

func measureDuplexTurn(t *testing.T) (firstPCM, cleared, result time.Duration) {
	t.Helper()
	paused := make(chan *websocket.Conn, 1)
	silence := b64(tone(320, 0))
	up := newFakeUpstream(t, func(u *fakeUpstream, ws *websocket.Conn, f map[string]any) {
		switch f["type"] {
		case "session.start":
			u.send(ws, map[string]any{"type": "session.started", "session": map[string]any{}})
		case "session.input_audio.append":
			if f["audio"] == silence {
				select {
				case paused <- ws:
				case <-t.Context().Done():
				}
			}
		}
	})
	hub := agentHub(t)
	form := fmt.Sprintf(`{"url":%q,"dialect":"live","models":["m1"]}`, up.url())
	_, _, api := startProgram(t, form, hub.server(t).URL, "en")
	a := dialAt(t, api, boundStart("a1", map[string]any{"echo_cancellation": true}))
	if a.until(ofType("ready"))["model"] != "custom/m1" {
		t.Fatal("the call did not use the configured model")
	}
	session, _ := up.next("session.start")["session"].(map[string]any)
	tools, _ := session["tools"].([]any)
	if !slices.ContainsFunc(tools, func(raw any) bool {
		tool, _ := raw.(map[string]any)
		return tool["name"] == "list_agents"
	}) {
		t.Fatal("the bound call did not declare the read tool")
	}
	a.speak(200*time.Millisecond, true)
	pause := time.Now() // The app sends its first silent frame after speaking.
	a.speak(20*time.Millisecond, false)
	var ws *websocket.Conn
	select {
	case ws = <-paused:
	case <-time.After(3 * time.Second):
		t.Fatal("no microphone pause reached the provider")
	}
	up.send(ws, map[string]any{"type": "session.delegation.created", "delegation": map[string]any{"id": "d1", "target": "client"}})
	dispatch := time.Now() // Provider call to matching result, including the hub read.
	up.send(ws, map[string]any{"type": "response.event", "delegation_id": "d1", "event": map[string]any{
		"type": "function_call", "call_id": "tool1", "name": "list_agents", "arguments": "{}",
	}})
	f := up.next("session.commentary.append")
	result = time.Since(dispatch)
	content, _ := f["content"].(string)
	if f["delegation_id"] != "d1" || !strings.Contains(content, "[m/a1]") {
		t.Fatal("missing the requested agent on the original tool call")
	}
	pcm := tone(320, 500)
	up.send(ws, map[string]any{"type": "session.output_audio.delta", "delta": b64(pcm)})
	select {
	case got := <-a.audio:
		firstPCM = time.Since(pause)
		if !bytes.Equal(got, pcm) {
			t.Fatal("unexpected first reply audio")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no reply audio after the lookup")
	}
	voice := b64(tone(320, 3000))
	if n := up.count(func(f map[string]any) bool {
		return f["type"] == "session.input_audio.append" && f["audio"] == voice
	}); n != 10 {
		t.Fatalf("got %d of 10 synthetic speech frames", n)
	}
	for _, done := range []bool{false, true} {
		frame := a.until(ofType("tool"))
		if frame["id"] != "tool1" || frame["done"] != done {
			t.Fatal("missing or out-of-order tool progress")
		}
	}
	if a.got("clear") {
		t.Fatal("unexpected clear before interruption")
	}
	interrupt := time.Now() // Both endpoints are measured at the app socket.
	a.send(map[string]any{"type": "interrupt"})
	a.until(ofType("clear"))
	cleared = time.Since(interrupt)
	if len(hub.messages()) != 0 {
		t.Fatal("a read-only tool started work in a conversation")
	}
	if n := up.count(func(f map[string]any) bool {
		return f["type"] == "session.commentary.append" && f["delegation_id"] == "d1"
	}); n != 1 {
		t.Fatalf("got %d results for one tool call", n)
	}
	return firstPCM, cleared, result
}
