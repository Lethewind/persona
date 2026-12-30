package hub

import (
	"crypto/rand"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Devices without a push route keep their selected notifications until a legacy socket takes them or a replay-capable
// device acknowledges them. The ring is in memory and bounded by device count, age and number of subsequent deliveries.
const (
	notifyRingMax     = 50               // events kept per device; the oldest goes first
	notifyRingMaxAge  = 30 * time.Minute // an older one is news no more: its card is in the lists
	notifyRingDevices = 32               // devices remembered; the one whose last client_hello is oldest goes first
)

// notifyRings are the devices whose last client_hello declared ws_notify, by device credential, with what is kept for
// each. Hub.mu serializes negotiation, live queue admission, retention, replay and acknowledgment.
type notifyRings struct {
	devices map[string]*notifyRing
	now     func() time.Time // tests; nil is time.Now
}

// notifyRing is one device: what its last client_hello said (the language its events are written in, its
// capabilities), and the events kept for it, oldest first.
type notifyRing struct {
	lang     i18n.Lang
	features map[string]bool
	seen     time.Time // its last client_hello
	events   []ringedNotify
	serial   uint64
}

type ringedNotify struct {
	serial     uint64
	deliveryID string
	required   string
	at         time.Time
	card       string // the interaction it is about ("": none), skipped once that card is resolved
	occurrence string // its exact created_at; empty from an older payload keeps ID-only replay
	msg        []byte // the notify event as it would have gone to the socket, quiet hours applied
}

func (r *notifyRings) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// remember records device's client_hello and returns its ring, making room for it among notifyRingDevices.
func (r *notifyRings) remember(device string, lang i18n.Lang, features map[string]bool, now time.Time) *notifyRing {
	d := r.devices[device]
	if d == nil {
		if r.devices == nil {
			r.devices = map[string]*notifyRing{}
		}
		for len(r.devices) >= notifyRingDevices {
			delete(r.devices, r.oldest())
		}
		d = &notifyRing{}
		r.devices[device] = d
	}
	d.lang, d.features, d.seen = lang, features, now
	return d
}

// oldest is the device whose last client_hello is the oldest.
func (r *notifyRings) oldest() string {
	var out string
	for id, d := range r.devices {
		if out == "" || d.seen.Before(r.devices[out].seen) {
			out = id
		}
	}
	return out
}

// add keeps e, dropping what is past notifyRingMaxAge and the oldest beyond notifyRingMax.
func (d *notifyRing) add(e ringedNotify) {
	d.serial++
	e.serial = d.serial
	d.events = append(dropStale(d.events, e.at), e)
	for len(d.events) > 0 && e.serial-d.events[0].serial >= notifyRingMax {
		d.events = slices.Delete(d.events, 0, 1)
	}
}

// dropStale drops the events past notifyRingMaxAge at now (they are kept oldest first).
func dropStale(events []ringedNotify, now time.Time) []ringedNotify {
	i := 0
	for i < len(events) && now.Sub(events[i].at) >= notifyRingMaxAge {
		i++
	}
	return slices.Delete(events, 0, i)
}

// ringable: a connection whose credential names one device. The hub's main token names none, and a pairing token is
// traded for a device credential within seconds.
func ringable(device string) bool {
	return device != "" && !strings.HasPrefix(device, "pair_")
}

func (h *Hub) rememberNotify(c *client, features map[string]bool) *notifyRing {
	if !ringable(c.device) || c.role == roleScoped || c.role == roleReadOnly {
		return nil
	}
	r := &h.rings
	if !features["ws_notify"] {
		if !h.hasNotifySocket(c.device, c) {
			delete(r.devices, c.device)
		}
		return nil
	}
	return r.remember(c.device, c.lang(), features, r.clock())
}

func (h *Hub) replayNotifyRing(c *client, d *notifyRing, features map[string]bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c.mu.Lock()
	held := c.meta.notifyHold
	c.meta.notifyHold = nil
	c.mu.Unlock()
	defer held.Drain(c.queue)
	if d == nil || h.rings.devices[c.device] != d {
		return
	}
	now := h.rings.clock()
	kept := dropStale(d.events, now)
	d.events = nil
	replay := features[proto.FeatureNotifyReplay]
	for _, e := range kept {
		if e.deliveryID != "" && (!replay || (e.required != "" && !features[e.required])) && h.hasNotifyReplaySocket(c.device, e.required) {
			d.events = append(d.events, e)
			continue
		}
		if e.required != "" && !features[e.required] {
			continue
		}
		if e.card != "" {
			ix, open := h.reported.cards.Find(e.card)
			if !open {
				continue
			}
			if e.occurrence != "" {
				at, err := time.Parse(time.RFC3339Nano, e.occurrence)
				if err != nil || !ix.CreatedAt.Equal(at) {
					continue // a retained alert must never acquire a same-ID replacement's buttons
				}
			}
		}
		msg := e.msg
		if replay {
			if e.deliveryID == "" {
				e.deliveryID = rand.Text()
			}
			msg = pushburst.DeliveryFrame(e.deliveryID, msg, true)
		}
		accepted := c.queue(msg)
		if !accepted || replay {
			d.events = append(d.events, e)
		}
	}
}

func (h *Hub) hasNotifySocket(device string, exclude *client) bool {
	for c := range h.clients {
		if c != exclude && c.device == device && c.takesNotify("") {
			return true
		}
	}
	return false
}

func (h *Hub) hasNotifyReplaySocket(device, required string) bool {
	for c := range h.clients {
		if c.device == device && c.has(proto.FeatureNotifyReplay) && c.takesNotify(required) {
			return true
		}
	}
	return false
}

func (h *Hub) ackNotify(c *client, deliveryID string) {
	if deliveryID == "" || !c.has("ws_notify") || !c.has(proto.FeatureNotifyReplay) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if d := h.rings.devices[c.device]; d != nil {
		d.events = slices.DeleteFunc(d.events, func(e ringedNotify) bool { return e.deliveryID == deliveryID })
	}
}

func (h *Hub) notifyRingCandidates(capability string, replaySockets map[string]bool) map[string]ringedNotify {
	r := &h.rings
	pending := make(map[string]ringedNotify, len(r.devices))
	now := r.clock()
	var routed map[string]bool
	for device, d := range r.devices {
		if capability != "" && !d.features[capability] && !replaySockets[device] {
			continue
		}
		if p := h.push; p != nil && routed == nil {
			routed = make(map[string]bool)
			p.mu.Lock()
			for _, route := range p.devices {
				if p.reachable(route) {
					routed[route.DeviceID], routed[route.CredentialID] = true, true
				}
			}
			p.mu.Unlock()
		}
		if device != "" && routed[device] {
			continue
		}
		var deliveryID string
		if d.features[proto.FeatureNotifyReplay] || replaySockets[device] {
			deliveryID = rand.Text()
		}
		pending[device] = ringedNotify{at: now, deliveryID: deliveryID, required: capability}
	}
	return pending
}
