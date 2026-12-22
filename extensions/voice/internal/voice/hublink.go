package voice

import (
	"encoding/json"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
)

// What the conversations hear of the hub between their 5 s looks (docs/assistant/voice.md "Extension calls to hub"):
// the extension event agent.changed {machine_id, session_id, ended?} (contributes.events "runs", scope agents.read,
// nwverse/persona#17894), which the hub sends when a conversation's state changes, a card of it comes or goes, or its
// turn ends (ended). It carries no content: a run's check reads everything again through the REST routes, as on its
// look. The built-in had the apps' socket (/api/v1/ws) for this, which no extension token opens (#17851).
//
// The link is what that socket was to the runs (listen, watch, unwatch, a listener's events and dirty), so they are the
// built-in's as they are: each conversation is a listener of the (machine, session) pairs it watches, counted per
// listener. Events come in whatever goroutine the SDK hands them in, and never wait on anyone: each listener gets
// its events on a bounded channel, and one that is full is marked dirty instead; a run's check reads everything again,
// so a lost event loses nothing. The hub sends events of its own manager's computers only, and none of a conversation
// or card that extensions are not shown: a run on another manager's computer is followed by its 5 s look alone.
//
// The owner's language, which the socket's hello said, is initialize's hub.locale (setLanguage).

type linkKey struct{ machine, session string }

// linkEvent is what a listener is told: something about key changed (zero key: anything may have); ended: a turn
// ended there.
type linkEvent struct {
	key   linkKey
	ended bool
}

// linkListener is one conversation's end of the link.
type linkListener struct {
	link   *hubLink
	events chan linkEvent
	dirty  atomic.Bool     // events were dropped: check everything
	keys   map[linkKey]int // under link.mu
	closed bool            // under link.mu: a watch after close is none
}

const listenerEvents = 64

// eventAgentChanged is the hub's event of a conversation's change (the manifest's contributes.events "runs").
const eventAgentChanged = "agent.changed"

type hubLink struct {
	logf func(string, ...any)

	mu        sync.Mutex
	listeners map[*linkListener]struct{}
	subs      map[linkKey]int // listeners' watches
	lang      i18n.Lang
	heard     bool // an agent.changed came (logged once)
}

func newHubLink(logf func(string, ...any)) *hubLink {
	return &hubLink{logf: logf, listeners: map[*linkListener]struct{}{}, subs: map[linkKey]int{}}
}

// language is the user's language as initialize said ("" before it did, or when it said none).
func (h *hubLink) language() i18n.Lang {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lang
}

// setLanguage takes the user's language from initialize's hub.locale (a tag; "" leaves it unsaid).
func (h *hubLink) setLanguage(locale string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lang = i18n.Resolve(locale)
}

// listen adds a listener.
func (h *hubLink) listen() *linkListener {
	l := &linkListener{link: h, events: make(chan linkEvent, listenerEvents), keys: map[linkKey]int{}}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.listeners[l] = struct{}{}
	return l
}

// close drops the listener and its watches.
func (l *linkListener) close() {
	h := l.link
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := l.keys
	l.keys, l.closed = map[linkKey]int{}, true
	for k, n := range keys {
		for range n {
			h.unwatchLocked(k)
		}
	}
	delete(h.listeners, l)
}

// watch follows a conversation for this listener until unwatch. since is where the built-in's socket subscription
// caught up from; an event names no lines, so it is not needed here.
func (l *linkListener) watch(k linkKey, since int) {
	h := l.link
	h.mu.Lock()
	defer h.mu.Unlock()
	if l.closed {
		return
	}
	l.keys[k]++
	h.subs[k]++
}

func (l *linkListener) unwatch(k linkKey) {
	h := l.link
	h.mu.Lock()
	defer h.mu.Unlock()
	if l.keys[k] == 0 {
		return
	}
	if l.keys[k]--; l.keys[k] == 0 {
		delete(l.keys, k)
	}
	h.unwatchLocked(k)
}

// unwatchLocked drops one watch of k (mu held).
func (h *hubLink) unwatchLocked(k linkKey) {
	if h.subs[k]--; h.subs[k] <= 0 {
		delete(h.subs, k)
	}
}

// agentChanged takes one agent.changed event's params: the listeners watching its conversation are told, ended when
// its turn ended. An event of a conversation nobody watches, or one that does not read, is dropped.
func (h *hubLink) agentChanged(params json.RawMessage) {
	var ev struct {
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
		Ended     bool   `json:"ended"`
	}
	if json.Unmarshal(params, &ev) != nil || ev.MachineID == "" || ev.SessionID == "" {
		return
	}
	h.mu.Lock()
	first := !h.heard
	h.heard = true
	h.mu.Unlock()
	if first {
		h.logf("hub link: %s events come: the runs hear of changes at once, and look every 5 s besides", eventAgentChanged)
	}
	k := linkKey{ev.MachineID, ev.SessionID}
	if h.watched(k) {
		h.dispatch(linkEvent{key: k, ended: ev.Ended})
	}
}

func (h *hubLink) watched(k linkKey) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.subs[k] > 0
}

// dispatch hands ev to the listeners it concerns without waiting: a full one is marked dirty.
func (h *hubLink) dispatch(ev linkEvent) {
	h.mu.Lock()
	var to []*linkListener
	for l := range h.listeners {
		if ev.key == (linkKey{}) || l.keys[ev.key] > 0 {
			to = append(to, l)
		}
	}
	h.mu.Unlock()
	for _, l := range to {
		select {
		case l.events <- ev:
		default:
			l.dirty.Store(true)
		}
	}
}
