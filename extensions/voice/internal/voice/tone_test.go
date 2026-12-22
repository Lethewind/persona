package voice

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const toneBlock = "<tone-card name=\"calm\">\nTONE-SENTINEL short and warm\n</tone-card>"

// An ordinary call's session is told the voice surface's tone card and the assistant's name, read from the hub as the
// socket connects: the card before the owner's notes, the name in the identity line. The hub is asked for the voice
// surface with the owner in the call's language.
func TestCallSpeaksWithItsToneCard(t *testing.T) {
	hub := newFakeHub(t)
	hub.style = &toneStyle{Revision: 1, Block: toneBlock, AssistantName: "Nova"}
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] == "session.start" {
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{"audio": map[string]any{"format": map[string]any{"type": "audio/pcm", "rate": 16000}}}})
		}
	})
	pl := testPlugin(t, Config{Owner: "Alex", Notes: "NOTES-LAST", Providers: []Provider{{ID: "rt", URL: up.url(), Key: "k", Tools: new(false)}}}, hub.server(t))
	a := dialApp(t, pl, map[string]any{"type": "start", "model": "rt/m1"}, english)
	a.until(ofType("ready"))
	instructions, _ := up.next("session.start")["session"].(map[string]any)["instructions"].(string)
	if !strings.Contains(instructions, "You are Nova, Alex's personal assistant") || !strings.Contains(instructions, toneBlock+"\n\nNOTES-LAST") {
		t.Fatalf("instructions:\n%s", instructions)
	}
	hub.mu.Lock()
	reads := hub.styleReads
	hub.mu.Unlock()
	if len(reads) != 1 || reads[0] != "audience=owner&channel=voice&lang=en&surface=voice" {
		t.Fatalf("style reads: %v", reads)
	}
}

// A session after a failed read keeps what the call's last one read; a meeting call takes only the name (the room hears
// it), dictation nothing; a bound call names its conversation.
func TestToneKeepsTheLastGoodRead(t *testing.T) {
	hub := newFakeHub(t)
	pl := testPlugin(t, Config{Providers: []Provider{{ID: "rt", URL: "wss://upstream.example/v1", Key: "k"}}}, hub.server(t))
	ctx := context.Background()
	c := &conversation{pl: pl, lang: "ja", toneConv: "main1"}
	if got := c.tone(ctx)(); got != (toneStyle{}) {
		t.Fatalf("an older hub (404) gave %+v", got)
	}
	set := func(style *toneStyle, status int) {
		hub.mu.Lock()
		hub.style, hub.styleStatus = style, status
		hub.mu.Unlock()
	}
	set(&toneStyle{Revision: 1, Block: toneBlock, AssistantName: "Nova"}, 0)
	if got := c.tone(ctx)(); got != (toneStyle{Revision: 1, Block: toneBlock, AssistantName: "Nova"}) {
		t.Fatalf("read %+v", got)
	}
	set(nil, 503)
	if got := c.tone(ctx)(); got != (toneStyle{Revision: 1, Block: toneBlock, AssistantName: "Nova"}) {
		t.Fatalf("a failed read lost the last good one: %+v", got)
	}
	set(&toneStyle{Revision: 1, Block: toneBlock, AssistantName: "Nova"}, 0)
	c.meeting = &meetingCall{}
	if got := c.tone(ctx)(); got != (toneStyle{Revision: 1, AssistantName: "Nova"}) {
		t.Fatalf("a meeting call read %+v", got)
	}
	c.meeting, c.dictation = nil, true
	if got := c.tone(ctx)(); got != (toneStyle{}) {
		t.Fatalf("dictation read %+v", got)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.styleReads) != 4 || hub.styleReads[0] != "audience=owner&channel=voice&conversation=main1&lang=ja&surface=voice" {
		t.Fatalf("style reads: %v", hub.styleReads)
	}
}

// While the hub last said no tone card was ever saved, a session does not wait for its read: it starts with no card
// and the name it last heard, and the read lands for the next one. A read-aloud names the assistant as the hub says,
// read once when nothing was heard yet.
func TestNoCardNoWait(t *testing.T) {
	hub := newFakeHub(t)
	hub.style = &toneStyle{AssistantName: "Nova"}
	pl := testPlugin(t, Config{Providers: []Provider{{ID: "rt", URL: "wss://upstream.example/v1", Key: "k"}}}, hub.server(t))
	ctx := context.Background()
	if got := pl.assistantName(ctx, "en"); got != "Nova" {
		t.Fatalf("read-aloud's name before any call: %q", got)
	}
	c := &conversation{pl: pl, lang: "en"}
	hub.mu.Lock()
	hub.styleHold = make(chan struct{})
	hub.style = &toneStyle{Revision: 1, Block: toneBlock, AssistantName: "Nova"}
	hub.mu.Unlock()
	began := time.Now()
	if got := c.tone(ctx)(); got != (toneStyle{AssistantName: "Nova"}) || time.Since(began) > snapshotWait/2 {
		t.Fatalf("with no card saved the session waited %v for %+v", time.Since(began), got)
	}
	hub.mu.Lock()
	close(hub.styleHold)
	hub.styleHold = nil
	hub.mu.Unlock()
	waitFor(t, "the read to land", func() bool { h := pl.heard.Load(); return h != nil && h.style.Revision == 1 })
	if got := c.tone(ctx)(); got.Block != toneBlock {
		t.Fatalf("the next session after the first card was saved: %+v", got)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.styleReads) != 3 || hub.styleReads[0] != "audience=owner&channel=voice&lang=en&surface=voice" {
		t.Fatalf("style reads: %v", hub.styleReads)
	}
}
