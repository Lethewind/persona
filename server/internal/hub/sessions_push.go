package hub

import (
	"bytes"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The session lists the apps get (docs/protocol/protocol.md "Session deltas", docs/server/server.md "Traffic pushed to the app"). An app that asks for
// sessions_delta (?features= on the WebSocket) gets each machine's list once when it connects, then only what
// changed: the sessions that are new or different, each whole, and the ids that went. An older app gets the whole
// list each time, as before, though never the same list twice. A machine's list is ~1 KB a session and up to 150
// sessions, and one session changes at a time: the phone downloaded and decoded ~2.6 MB a minute of lists.
const featureSessionsDelta = "sessions_delta"

// wantsFeature: the app listed feature in the WebSocket URL's ?features= (comma-separated).
func wantsFeature(r *http.Request, feature string) bool {
	return urlFeatures(r)[feature]
}

// urlFeatures is everything the app listed in the WebSocket URL's ?features=.
func urlFeatures(r *http.Request) map[string]bool {
	set := map[string]bool{}
	for _, f := range strings.Split(r.URL.Query().Get("features"), ",") {
		if f != "" {
			set[f] = true
		}
	}
	return set
}

// sentSession is the root name for the encoded row shape that lives in sessioncache. The alias keeps the Hub's
// sessionsSent book and the root white-box tests naming the old type; its fields are the package's exported ones.
type sentSession = sessioncache.SentRow

// Thin lowercase forwarders keep the root call sites and white-box tests on the old names; the implementations
// live in sessioncache.
func encodeSessions(list []proto.Session) []sentSession {
	return sessioncache.EncodeSessions(list)
}

func encodeStamped(list []proto.Session, manager string) []sentSession {
	return sessioncache.EncodeStamped(list, manager)
}

// encodeKept keeps the Machine method name as the root white-box tests and call sites use it; the row book lives
// in sessioncache.
func (m *Machine) encodeKept(list []proto.Session, owner string, raws map[string]string) []sentSession {
	return m.kept.Encode(list, owner, raws)
}

// broadcastSessions sends every app a machine's session list: an older app the whole list unless it is the list
// they last got (an interaction shown, a session seen, a node pass that changed nothing the app reads), a delta app
// what changed for it. The whole-list message (~150 KB) is put together only when the list changed and an older app
// is connected, once for all of them. The lock is held until everything is queued, so what was recorded is what the
// apps got last. list is the machine's as kept (keptSessions) or as decorated: the apps get it stamped with its
// manager either way, and it is never changed.
func (h *Hub) broadcastSessions(m *Machine, list []proto.Session) {
	owner := h.machineOwner(m.cfg.ID)
	shown := h.shown(m.cfg.ID, list)
	enc := m.kept.Encode(shown, owner, m.rawsFor(list))
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	before := h.listCache.index.Revision()
	if h.listCache.machines != nil { // a paginated reader: its index reads the sessions themselves
		h.indexSessionsLocked(m.cfg.ID, stamped(shown, owner), enc)
	}
	revision := h.listCache.index.Revision()
	prev, sent := h.sessionsSent[m.cfg.ID]
	changed := !sent || !sessioncache.SameRows(prev, enc)
	if changed {
		if h.sessionsSent == nil {
			h.sessionsSent = map[string][]sentSession{}
		}
		h.sessionsSent[m.cfg.ID] = enc
		h.live.changed() // what the Fleet activity is made of
	}
	// The extensions' agent.changed, of the sessions whose state changed (agent_changed.go): under sessionsMu, so the
	// lists are compared in the order the apps get them. Nothing is sent here: the changes are queued.
	h.agentRowsChanged(owner, m, shown)
	type target struct {
		c                    *client
		listMode, delta, can bool
		have, next           map[string][]byte
		out                  []byte
	}
	var targetBuf [8]target
	targets := targetBuf[:0]
	h.mu.Lock()
	if len(h.clients) > len(targetBuf) {
		targets = make([]target, 0, len(h.clients))
	}
	for c := range h.clients {
		targets = append(targets, target{c: c, listMode: c.listMode, delta: c.delta, can: c.canonical(), have: c.have[m.cfg.ID]})
	}
	h.mu.Unlock()
	type delta struct {
		key       uintptr
		msg       []byte
		projected [2][]byte
		next      map[string][]byte
	}
	var full []byte
	var projected [2][]byte
	var deltaBuf [4]delta
	deltas := deltaBuf[:0]
	var hint *listHint
	var localized sessioncache.AttentionFrames
	for i := range targets {
		t := &targets[i]
		if t.listMode {
			if before != revision && hint == nil {
				x := h.sessionListHint(before, revision)
				hint = &x
			}
			continue
		}
		k := 0
		if t.can {
			k = 1
		}
		if t.delta {
			key := mapIdentity(t.have)
			di := slices.IndexFunc(deltas, func(d delta) bool { return d.key == key })
			if di < 0 {
				msg, next := sessioncache.Delta(m.cfg.ID, enc, t.have)
				di = len(deltas)
				deltas = append(deltas, delta{key: key, msg: msg, next: next})
			}
			d := &deltas[di]
			if d.msg != nil && d.projected[k] == nil {
				d.projected[k] = compat.ProjectJSON(d.msg, t.can)
			}
			t.next, t.out = d.next, d.projected[k]
		} else if changed {
			if full == nil {
				full = sessioncache.SessionsMessage(m.cfg.ID, enc)
			}
			if projected[k] == nil {
				projected[k] = full
				if !t.can && !sessioncache.AllAsIs(enc) {
					projected[k] = compat.ProjectJSON(full, false)
				}
			}
			t.out = projected[k]
		}
		if t.out != nil {
			t.out = localized.For(t.c.lang(), t.out)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range targets {
		t := &targets[i]
		if _, alive := h.clients[t.c]; !alive {
			continue
		}
		if t.listMode {
			if hint != nil {
				hint.send(t.c)
			}
		} else if t.delta {
			t.c.have[m.cfg.ID] = t.next
		}
		if t.out != nil {
			t.c.queueProjected(t.out)
		}
	}
	if changed {
		var working map[string]bool
		for _, s := range prev {
			if s.Status == "working" {
				if working == nil {
					working = map[string]bool{}
				}
				working[s.ID] = true
			}
		}
		if len(working) > 0 {
			for _, s := range enc {
				if working[s.ID] && (s.Status == "done" || s.Status == "idle") {
					delete(working, s.ID)
					// The node may have lost its watch: clear the retained preview and its subscribers after the row.
					delete(h.deltas, [2]string{m.cfg.ID, s.ID})
					h.toSubscribersLocked(m.cfg.ID, s.ID, "", deltaPush{Type: "delta", MachineID: m.cfg.ID, SessionID: s.ID, Text: ""})
				}
			}
		}
	}
}

// snapshotSessions orders the initial list with broadcasts. Only delta clients need a baseline.
func (h *Hub) snapshotSessions(c *client, m *Machine) {
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	kept := m.keptSessions()
	visible := h.shown(m.cfg.ID, kept)
	rows := m.kept.Encode(visible, h.machineOwner(m.cfg.ID), m.rawsFor(kept))
	var localized sessioncache.AttentionFrames
	if !c.delta {
		if visible == nil {
			c.sendJSON(proto.NewSessionsEvent(wireids.MachineID(m.cfg.ID), nil))
		} else if len(rows) == len(visible) { // sendJSON dropped the frame on any bad row
			c.queue(localized.For(c.lang(), sessioncache.SessionsMessage(m.cfg.ID, rows)))
		}
		return
	}
	// A language change can refresh a connected client after a live row became history.
	shown := sessioncache.ForDelta(rows, c.have[m.cfg.ID])
	have := make(map[string][]byte, len(shown))
	for _, s := range shown {
		have[s.ID] = s.Listed()
	}
	h.mu.Lock()
	for o := range h.clients { // another app that has this list: the same map, so that pushes work it out once for both
		if other := o.have[m.cfg.ID]; o != c && o.delta && len(other) == len(have) && maps.EqualFunc(other, have, bytes.Equal) {
			have = other
			break
		}
	}
	h.mu.Unlock()
	c.have[m.cfg.ID] = have
	c.queue(localized.For(c.lang(), sessioncache.SessionsMessage(m.cfg.ID, shown)))
}

// mapIdentity is which map have is (a map value is a pointer): the apps' maps are never changed once handed out (a
// change is a new map, sessionsDelta's next), so the same map is the same content.
func mapIdentity(have map[string][]byte) uintptr { return reflect.ValueOf(have).Pointer() }

// queue puts b on the client's way out; a client 512 messages behind is dropped (it would miss this one for good
// now that nothing is sent twice) and resyncs when it reconnects. The result reports queue admission, not delivery.
func (c *client) queue(b []byte) bool {
	return c.queueProjected(compat.ProjectJSON(b, c.canonical()))
}

// canonical: the app takes the canonical contracts, which compat.ProjectJSON leaves as they are.
func (c *client) canonical() bool {
	return c.canonicalContracts.Load() || c.urlFeatures[compat.Feature]
}

// queueProjected is queue for b already as compat.ProjectJSON leaves it for the app: a message queued to several apps
// is projected once.
func (c *client) queueProjected(b []byte) bool {
	select {
	case c.out <- b:
		return true
	default:
	}
	if c.bootstrap != nil {
		if c.makeBootstrapRoom(b) {
			return true
		}
		// The final batch may have drained the channel while we waited for it.
		select {
		case c.out <- b:
			return true
		default:
		}
	}
	c.dropSlow()
	return false
}

// dropSlow closes a client too slow to take what it is sent, in the background and once: the close waits on its stuck
// connection (up to about 10 s), and until it ends the client is still sent to, each send finding the queue full.
func (c *client) dropSlow() {
	if c.dropped.CompareAndSwap(false, true) && c.conn != nil {
		go c.conn.Close(websocket.StatusPolicyViolation, "too slow")
	}
}
