package voice

import (
	"strings"
	"testing"

	"github.com/coder/websocket"
)

// A caption can precede every audio frame. An explicit cut before the first
// frame must not tell a reconnecting model that the answer was heard.
func TestInterruptBeforeAudioExcludesCaptionOnReconnect(t *testing.T) {
	hub := newFakeHub(t)
	first := make(chan *websocket.Conn, 1)
	n := 0
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] != "session.start" {
			return
		}
		u.mu.Lock()
		n++
		initial := n == 1
		u.mu.Unlock()
		u.send(c, map[string]any{"type": "session.started", "session": map[string]any{}})
		if initial {
			first <- c
			u.send(c, map[string]any{"type": "session.input_transcript.delta", "delta": "keep-user-marker"})
			u.send(c, map[string]any{"type": "session.output_transcript.delta", "delta": "unheard-marker"})
		}
	})
	a := dialApp(t, testPlugin(t, liveProvider(up), hub.server(t)), map[string]any{"type": "start"})
	a.until(ofType("ready"))
	a.until(func(f map[string]any) bool { return f["type"] == "transcript" && f["text"] == "unheard-marker" })
	a.send(map[string]any{"type": "interrupt"})
	a.until(ofType("clear"))
	_ = (<-first).Close(websocket.StatusGoingAway, "reconnect")
	a.until(func(f map[string]any) bool { return f["type"] == "tool" && f["id"] == "reconnect" && f["done"] == true })
	up.next("session.start")
	instructions := up.next("session.start")["session"].(map[string]any)["instructions"].(string)
	if !strings.Contains(instructions, "keep-user-marker") {
		t.Fatal("lost user line")
	}
	if strings.Contains(instructions, "unheard-marker") {
		t.Fatal("reconnected with an unplayed caption")
	}
}
