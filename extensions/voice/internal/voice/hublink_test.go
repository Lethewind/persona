package voice

import (
	"encoding/json"
	"io"
	"log"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
)

// The link never waits on a listener: one whose events are full is marked dirty (its next check reads everything
// again), and the rest still get theirs.
func TestHubLinkDispatchNeverBlocks(t *testing.T) {
	h := newHubLink(log.New(io.Discard, "", 0).Printf)
	slow, quick := h.listen(), h.listen()
	defer slow.close()
	defer quick.close()
	k := linkKey{"m", "s"}
	slow.watch(k, 0)
	quick.watch(k, 0)
	ended := json.RawMessage(`{"machine_id":"m","session_id":"s","ended":true}`)
	done := make(chan struct{})
	go func() {
		for range listenerEvents + 10 {
			h.agentChanged(ended)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("an event waited on a full listener")
	}
	if !slow.dirty.Load() {
		t.Fatal("the full listener was not marked dirty")
	}
	if ev := <-quick.events; ev.key != k || !ev.ended {
		t.Fatalf("%+v", ev)
	}
	// Only the listeners watching a conversation hear of it.
	other := h.listen()
	defer other.close()
	h.dispatch(linkEvent{key: k})
	select {
	case ev := <-other.events:
		t.Fatalf("an unwatched conversation's event: %+v", ev)
	default:
	}
}

// What the hub's agent.changed says goes to the listeners of its conversation: that it changed, and ended when its turn
// ended. One of a conversation nobody watches, one that names none, one that does not read, and one of a conversation
// unwatched since are dropped.
func TestHubLinkTakesAgentChanged(t *testing.T) {
	h := newHubLink(log.New(io.Discard, "", 0).Printf)
	l := h.listen()
	defer l.close()
	k := linkKey{"m", "a1"}
	l.watch(k, 7)
	l.watch(k, 7) // two runs of the call follow it
	for _, raw := range []string{
		`{"machine_id":"m","session_id":"other"}`,
		`{"machine_id":"other","session_id":"a1"}`,
		`{"session_id":"a1"}`,
		`not json`,
	} {
		h.agentChanged(json.RawMessage(raw))
	}
	h.agentChanged(json.RawMessage(`{"machine_id":"m","session_id":"a1"}`))
	h.agentChanged(json.RawMessage(`{"machine_id":"m","session_id":"a1","ended":true}`))
	if ev := <-l.events; ev != (linkEvent{key: k}) {
		t.Fatalf("first %+v", ev)
	}
	if ev := <-l.events; ev != (linkEvent{key: k, ended: true}) {
		t.Fatalf("second %+v", ev)
	}
	select {
	case ev := <-l.events:
		t.Fatalf("an event of what nobody watches: %+v", ev)
	default:
	}
	l.unwatch(k)
	if !h.watched(k) {
		t.Fatal("one run still follows it")
	}
	l.unwatch(k)
	l.unwatch(k) // once more than it watched: nothing
	if h.watched(k) {
		t.Fatal("still watched")
	}
	h.agentChanged(json.RawMessage(`{"machine_id":"m","session_id":"a1","ended":true}`))
	select {
	case ev := <-l.events:
		t.Fatalf("an event after the last unwatch: %+v", ev)
	default:
	}
	// A closed listener's watches go with it; a watch after close is none.
	l.watch(k, 0)
	l.close()
	l.watch(k, 0)
	if h.watched(k) {
		t.Fatal("a closed listener's watch")
	}
}

// The owner's language is initialize's hub.locale (the built-in read the socket's hello): unset until it says one, any
// tag resolved to the hub's languages.
func TestHubLinkLanguageIsInitializesLocale(t *testing.T) {
	h := newHubLink(log.New(io.Discard, "", 0).Printf)
	if l := h.language(); l != "" {
		t.Fatalf("before initialize: %q", l)
	}
	for tag, want := range map[string]i18n.Lang{"en-GB": i18n.En, "ja": i18n.Ja, "zh-Hans": i18n.ZhHans, "": ""} {
		h.setLanguage(tag)
		if l := h.language(); l != want {
			t.Errorf("%q: %q, want %q", tag, l, want)
		}
	}
}
