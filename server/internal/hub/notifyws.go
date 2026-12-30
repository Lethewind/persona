package hub

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/hub/push/headsetalert"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/webpush"
)

// pushWants is which devices' settings take a push.
type pushWants struct {
	Kind string        // "" every device | input | done
	Took time.Duration // done: how long the turn took
	Long time.Duration // done: what counts as a long one
}

func (w pushWants) fn() func(NotifyPrefs) bool {
	switch w.Kind {
	case "input":
		return func(p NotifyPrefs) bool { return p.Input }
	case "done":
		return func(p NotifyPrefs) bool { return p.wantsDone(w.Took, w.Long) }
	}
	return nil
}

// pushOutcome counts selected, reachable and buffered devices. A grading, attention or structured-dedup hold can
// create a held-push intercept. A mute or keyless cooldown records a drop without an intercept.
type pushOutcome struct {
	devices, reachable, kept int
	held                     string
	dropped                  string
	gradingBasis             string
}

func (o pushOutcome) reason() string {
	return pushburst.NotifyReason(o.devices, o.reachable)
}

// notifyDoneUnder marks the push with its collapse and recording IDs and tracks live and offline delivery.
func (h *Hub) notifyDoneUnder(owner, kind, machineID, machine, sessionID, title, text string, wants pushWants, collapseID, recordingID string, policy pushPolicy) pushOutcome {
	todoPushID := ""
	if policy.cardID == "" {
		if id, _, ok := assistantwire.TodoPushKeyParts(policy.relatedKey); ok {
			todoPushID = id
		}
	}
	build := func(l i18n.Lang) map[string]any {
		p := withInterruption(donePayloadIn(l, machineID, machine, sessionID, title, text), summaryInterruption(policy))
		if recordingID != "" {
			p["recording_id"] = recordingID
			if category := assistantwire.RecordingPushCategory(recordingID, policy.relatedKey); category != "" {
				if aps, ok := p["aps"].(map[string]any); ok {
					aps["category"] = category // a meeting reminder: the iPhone offers End on it (#22604)
				}
			}
		}
		if policy.link != "" {
			p["link"] = policy.link // the page it opens (#19126); an app that does not know it opens what it did
		}
		if policy.cardID != "" {
			// Keep both keys for clients that withdraw by interaction ID.
			p["card_id"], p["interaction_id"] = policy.cardID, policy.cardID
		} else if todoPushID != "" {
			// Older clients must not withdraw a to-do just because it is absent from the interaction list.
			p["card_id"], p["todo_id"] = assistantwire.TodoAskCardID(todoPushID), todoPushID
		}
		return p
	}
	card := policy.cardID
	if card == "" && todoPushID != "" {
		card = assistantwire.TodoAskCardID(todoPushID)
	}
	if !h.sessionHiddenFromExtensions(machineID, sessionID) { // only of a session the extensions are shown (extension_private.go)
		h.emitToExtensions(owner, "agent.finished", map[string]any{"machine_id": machineID, "machine": machine, "session_id": sessionID, "title": title})
	}
	policy.manager, policy.machineID, policy.sessionID, policy.title, policy.body = owner, machineID, sessionID, title, text
	out := h.notifyAcrossTransports(owner, kind, build, policy, collapseID, card, wants, alertScope{})
	if policy.scheduledBriefing && out.held == "" {
		out.gradingBasis = assistantwire.GradingBasisScheduledBriefing
	}
	return out
}

func (h *Hub) notifyAcrossTransports(owner, kind string, build localized, policy pushPolicy, collapse, card string, wants pushWants, to alertScope) pushOutcome {
	var sent func(Device)
	if card != "" {
		sent = func(d Device) {
			if hasFeature(d, featureWithdraw) {
				h.push.ownerCardPushedTo(card, d.DeviceID)
			}
		}
	}
	fn, quiet := wants.fn(), wants.quiet()
	selected, reachable, held, tracker, burstRes := h.push.sendFromPolicyTracked(owner, policy, pushburst.WithKind(kind, build), collapse, fn, quiet, to.push(nil), sent, true, h.pushZeroAccepted)
	return h.finishNotify(owner, kind, build, fn, quiet, selected, reachable, held, tracker, burstRes, policy.cardLog, to)
}

func (h *Hub) finishNotify(owner, kind string, build localized, fn func(NotifyPrefs) bool, quiet quietRule, selected, reachable int, held string, tracker *pushDeliveryTracker, burstRes pushburst.Reservation, log pushapp.CardLog, to alertScope, features ...string) pushOutcome {
	var ws wsReach
	if held == "" {
		ws = h.notifyWSLogged(owner, kind, build, fn, quiet, log, to, features...)
		h.push.settleDelivery(tracker, burstRes, ws.liveDelivered, selected+ws.selected > 0)
	}
	return pushOutcome{devices: selected + ws.selected, reachable: reachable + ws.reachable, kept: ws.kept, held: held}
}

func (h *Hub) notifyReplyFor(owner, notificationID, machineID, machine, sessionID, title, text, key string) pushOutcome {
	build := func(l i18n.Lang) map[string]any { return donePayloadIn(l, machineID, machine, sessionID, title, text) }
	wants := pushWants{Kind: "input"}
	policy := pushPolicy{kind: assistantwire.NotifyReply, level: assistantwire.LevelP0, relatedKey: pushburst.ReplyKey(sessionID, text, key), notificationID: notificationID, title: title, body: text, gateClass: assistantwire.PushGateUrgent}
	return h.notifyAcrossTransports(owner, "reply", build, policy, "", "", wants, alertScope{})
}

func (h *Hub) notifyDecideFor(owner, notificationID, machineID, machine, sessionID, title, text string, todo assistantwire.NotifyTodo, relatedKey string) (out pushOutcome) {
	key := strings.TrimSpace(relatedKey)
	if _, id, _, ok := structuredPushKeyParts(key); !ok || id != todo.ID {
		// One key a round: the same decision does not ring twice in 12 hours, but a new round of it (asked again) does.
		key = "todo:" + todo.ID + "@" + todo.AskedAt.UTC().Format(time.RFC3339Nano)
	}
	todoReservation, ok := h.push.reserveTodoPush(key)
	if !ok {
		return pushOutcome{held: interceptReasonDedup} // the same to-do's decision rang and still waits on the owner
	}
	defer func() {
		h.push.settleTodoPush(todoReservation, out.held == "")
	}()
	// To-do withdrawals use their own card ID so older apps keep them through interaction refreshes.
	card := ""
	if todo.ID != "" {
		card = assistantwire.TodoAskCardID(todo.ID)
	}
	build := func(i18n.Lang) map[string]any {
		p := decidePayloadIn(owner, machineID, machine, sessionID, title, text, todo)
		if card != "" {
			p["card_id"] = card
		}
		return p
	}
	wants := pushWants{Kind: "input"}
	sum := sha256.Sum256([]byte("todo_decide\x00" + todo.ID))
	policy := pushPolicy{kind: assistantwire.NotifyDecide, level: assistantwire.LevelP0, relatedKey: key, notificationID: notificationID, title: title, body: text, gateClass: assistantwire.PushGateDecision}
	return h.headsetFirst(owner, "assistant", cmp.Or(card, notificationID, key), time.Time{}, time.Time{}, build, policy, wants.fn(), wants.quiet(), nil, func(to alertScope) pushOutcome {
		return h.notifyAcrossTransports(owner, "assistant", build, policy, "td_"+hex.EncodeToString(sum[:12]), card, wants, to)
	})
}

func (h *Hub) notifyInteractionFor(owner, notificationID string, ix proto.Interaction, machine string, linkCovered bool, level, key, depth, track string, gateClass assistantwire.PushGateClass) (out pushOutcome) {
	switch level {
	case assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2:
	default:
		level = assistantwire.LevelP0 // none, or one this hub does not know: a card interrupts
	}
	if key = strings.TrimSpace(key); key == "" {
		key = "ix:" + ix.ID
	}
	todoReservation, ok := h.push.reserveTodoPushCard(key, ix.ID)
	if !ok {
		return pushOutcome{held: interceptReasonDedup}
	}
	defer func() {
		h.push.settleTodoPush(todoReservation, out.held == "")
	}()
	build := func(l i18n.Lang) map[string]any { return interactionPayloadAt(l, ix, machine, level) }
	summary := ix.Summary
	if ix.Private { // a Just me turn's card: what it asks stays in the app
		summary = ""
	}
	if !h.hiddenFromExtensions(ix) { // only of a card the extensions are shown (extension_private.go)
		h.emitToExtensions(owner, "agent.needs_you", map[string]any{"machine_id": ix.MachineID, "machine": machine, "session_id": ix.SessionID,
			"interaction_id": ix.ID, "kind": ix.Kind, "summary": summary})
	}
	wants := pushWants{Kind: "input"}
	fn, quiet := wants.fn(), wants.quiet()
	var only func(Device) bool
	var features []string
	if ix.Kind == proto.IxElicitation {
		only, features = takesElicitation, []string{"elicitation"}
	} else {
		fn = alertWanted(fn, linkCovered && h.linkDesktopOnline(owner))
	}
	if h.push != nil {
		settle, ring := h.push.burst.ReserveSecret(h.push.now(), owner, ix, level)
		if !ring {
			return pushOutcome{held: "secret_batch"}
		}
		if settle != nil {
			defer func() { settle(out.devices > 0) }()
		}
	}
	var claim pushburst.ScreenReservation
	if h.push != nil && pushburst.SynthesizedScreen(ix) {
		var ring bool
		claim, ring = h.push.burst.ReserveScreen(h.push.now(), owner, ix, level)
		only = func(Device) bool {
			current, ok := h.reported.cards.Find(ix.ID)
			return ring && ok && current.CreatedAt.Equal(ix.CreatedAt)
		}
	}
	policy := pushPolicy{cardLog: h.cardLog(owner, assistantwire.InteractionOccurrence(ix.ID, ix.CreatedAt)), kind: assistantwire.NotifyInput, level: level, relatedKey: key, notificationID: notificationID, title: summary, depth: depth, track: track, gateClass: gateClass}
	return h.headsetFirst(owner, "interaction", ix.ID, ix.CreatedAt, ix.ExpiresAt, build, policy, fn, quiet, features, func(to alertScope) pushOutcome {
		selected, reachable, held, tracker, burstRes := h.push.sendCardTracked(owner, policy, build, ix.ID, fn, quiet, to.push(only), true, h.pushZeroAccepted)
		claim.Settle(selected > 0)
		return h.finishNotify(owner, "interaction", build, fn, quiet, selected, reachable, held, tracker, burstRes, policy.cardLog, to, features...)
	})
}

// alertScope narrows an alert to the worn headset, or to everything but it. The zero value is everyone, a headset nobody
// wears excepted.
type alertScope struct{ only, without *client }

func (to alertScope) socket(c, worn *client) bool {
	switch {
	case to.only != nil:
		return c == to.only
	case c.isHeadset():
		return c == worn && to.without == nil
	}
	return to.without == nil || c.device == "" || c.device != to.without.device
}

// device reports whether the alert may go to a device without its socket, which ids name.
func (to alertScope) device(ids ...string) bool {
	return to.only == nil && (to.without == nil || !slices.ContainsFunc(ids, func(id string) bool {
		return id != "" && (id == to.without.device || id == to.without.pushDevice)
	}))
}

func (to alertScope) push(only func(Device) bool) func(Device) bool {
	if to.without == nil {
		return only
	}
	return func(d Device) bool {
		return (only == nil || only(d)) && to.device(d.Credential, d.CredentialID, d.DeviceID)
	}
}

// headsetFirst offers a card to the headset the owner wears (hub/push/headsetalert). ring is the ordinary alert: now when no
// headset takes the card, and to everything but the headset when it does not show the card in time or is taken off.
func (h *Hub) headsetFirst(owner, kind, id string, createdAt, expiresAt time.Time, build localized, policy pushPolicy, fn func(NotifyPrefs) bool, quiet quietRule, features []string, ring func(alertScope) pushOutcome) pushOutcome {
	var ws wsReach
	show := func(worn *client) bool {
		ws = h.notifyWSLogged(owner, kind, build, fn, quiet, policy.cardLog, alertScope{only: worn}, features...)
		return ws.selected > 0
	}
	if h.reported.headsets.Offer(id, createdAt, expiresAt, show, h.tellAlertLease, func(worn *client) { ring(alertScope{without: worn}) }) {
		return pushOutcome{devices: ws.selected, reachable: ws.reachable}
	}
	return ring(alertScope{})
}

// tellAlertLease queues an alert_lease for the desktops, which mute their banner by it, and the clients that know it.
func (h *Hub) tellAlertLease(b []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if c.desktop || c.has(headsetalert.Feature) {
			queue(c, b)
		}
	}
}

// notifyWSFrom applies per-device preferences to sockets, offline rings and Web Push.
func (h *Hub) notifyWSFrom(manager, kind string, build localized, wants func(NotifyPrefs) bool, rule quietRule, required ...string) wsReach {
	return h.notifyWSLogged(manager, kind, build, wants, rule, pushapp.CardLog{}, alertScope{}, required...)
}

func (h *Hub) cardLog(owner, key string) pushapp.CardLog {
	if h.push == nil {
		return pushapp.CardLog{}
	}
	return h.push.cardWrites.Log(owner, key)
}

func (h *Hub) notifyWSLogged(manager, kind string, build localized, wants func(NotifyPrefs) bool, rule quietRule, log pushapp.CardLog, to alertScope, required ...string) wsReach {
	msgIn, msgFor := pushburst.Messages(kind, build)
	// Read desktop state before acquiring the socket registry lock.
	wants = alertWanted(wants, h.desktopOnline())
	// Read before h.mu as well: the user's time zone asks the assistant's profile.
	now, loc := time.Now(), (*time.Location)(nil)
	if rule != quietNone && h.push != nil {
		now, loc = h.push.now(), h.userLocation()
	}
	hushAll := rule == quietHushAll || h.push.attentionHushes() // the stricter of quiet mode and quiet hours
	wantsOn := func(device, credential string) (ok, quiet bool) {
		prefs := defaultPrefs()
		if h.push != nil {
			prefs = h.push.notifyPrefs(device, credential)
		}
		if prefs.mutes(manager) || wants != nil && !wants(prefs) {
			return false, false
		}
		quiet = rule != quietNone && prefs.Quiet.activeAt(now, loc)
		return !(quiet && rule == quietSkip), quiet || hushAll
	}
	var reach wsReach
	socket := log.Sockets()
	defer socket.Save()
	web := h.push.webPusher()
	worn := h.reported.headsets.Worn()
	h.mu.Lock()
	defer h.mu.Unlock()
	capability := ""
	if len(required) > 0 {
		capability = required[0]
	}
	replaySockets := map[string]bool{}
	for c := range h.clients {
		if c.takesNotify(capability) && c.has(proto.FeatureNotifyReplay) && to.socket(c, worn) {
			replaySockets[c.device] = true
		}
	}
	pending := h.notifyRingCandidates(capability, replaySockets)
	maps.DeleteFunc(pending, func(device string, _ ringedNotify) bool { return !to.device(device) })
	live := map[string]bool{} // devices whose ws_notify socket accepted this event
	for c := range h.clients {
		if !c.takesNotify(capability) || !to.socket(c, worn) {
			continue
		}
		event, retained := pending[c.device]
		if (retained && c.meta.notifyHold != nil) ||
			(event.deliveryID != "" && replaySockets[c.device] && !c.has(proto.FeatureNotifyReplay)) {
			continue
		}
		reach.reachable++
		ok, quiet := wantsOn(cmp.Or(c.pushDevice, c.helloDevice()), c.device)
		if !ok {
			continue
		}
		if b := msgFor(c.lang(), quiet); b != nil {
			b = pushburst.DeliveryFrame(event.deliveryID, b, c.has(proto.FeatureNotifyReplay))
			if socket.Queued(c.meta.notifyHold.Send(b, c.queue)) {
				live[c.device] = true
			}
		}
		reach.selected++
	}
	for device, event := range pending {
		if live[device] && (event.deliveryID == "" || !replaySockets[device]) {
			continue
		}
		ok, quiet := wantsOn("", device)
		if !ok {
			continue
		}
		ring := h.rings.devices[device]
		event.msg = msgFor(ring.lang, quiet)
		if event.msg == nil {
			continue
		}
		payload := msgIn(ring.lang)
		event.card, _ = payload["interaction_id"].(string)
		event.occurrence, _ = payload["interaction_created_at"].(string)
		ring.add(event)
		if !live[device] {
			reach.kept++
			socket.Buffered()
		}
	}
	browsers := web.List()
	var open map[string]bool
	if len(browsers) != 0 {
		open = h.openWebDevicesLocked()
	}
	reach.liveDelivered = len(live) != 0
	for _, s := range browsers {
		if open[s.Device] || s.Credential != "" && open[credentialKey(s.Credential)] || !webSubHasFeatures(s.Features, required) || !to.device(s.Device, s.Credential) {
			continue
		}
		reach.reachable++
		ok, quiet := wantsOn(s.Device, s.Credential)
		if !ok {
			continue
		}
		msg := webPushMessage(kind, msgIn(webPushLang(s, h.userLang)), quiet)
		plain, err := fitWebPush(msg)
		if err != nil {
			h.logf("web push %s: %v", cmp.Or(s.Browser, s.Device), err)
			continue
		}
		if !web.DispatchCard(log, s, plain, webpush.Message{TTL: webPushTTL, Urgency: webPushUrgency(kind), Topic: webpush.TopicFor(webPushTag(msg))}) {
			continue
		}
		reach.selected++
		reach.liveDelivered = true
	}
	return reach
}

func (c *client) takesNotify(required string) bool {
	return c.role != roleReadOnly && c.role != roleScoped && c.has("ws_notify") && (required == "" || c.has(required))
}

type wsReach struct {
	selected, reachable, kept int
	liveDelivered             bool
}

// notifyWSForCredentials delivers a security notification across live WebSocket
// clients, offline notify rings, and Web Push strictly to enrolled credentials in allowed.
func (h *Hub) notifyWSForCredentials(kind string, build localized, allowed map[string]bool) wsReach {
	if len(allowed) == 0 {
		return wsReach{}
	}
	msgIn, encode := pushburst.Messages(kind, build)
	msgFor := func(l i18n.Lang) []byte { return encode(l, false) }
	var reach wsReach
	web := h.push.webPusher()
	h.mu.Lock()
	defer h.mu.Unlock()
	replaySockets := map[string]bool{}
	for c := range h.clients {
		if c.takesNotify("") && allowed[c.device] && c.has(proto.FeatureNotifyReplay) {
			replaySockets[c.device] = true
		}
	}
	pending := h.notifyRingCandidates("", replaySockets)
	live := map[string]bool{}
	for c := range h.clients {
		if !c.takesNotify("") || !allowed[c.device] {
			continue
		}
		event, retained := pending[c.device]
		if (retained && c.meta.notifyHold != nil) ||
			(event.deliveryID != "" && replaySockets[c.device] && !c.has(proto.FeatureNotifyReplay)) {
			continue
		}
		reach.reachable++
		if b := msgFor(c.lang()); b != nil {
			b = pushburst.DeliveryFrame(event.deliveryID, b, c.has(proto.FeatureNotifyReplay))
			if c.meta.notifyHold.Send(b, c.queue) {
				live[c.device] = true
			}
		}
		reach.selected++
	}
	for device, event := range pending {
		if !allowed[device] {
			continue
		}
		if live[device] && (event.deliveryID == "" || !replaySockets[device]) {
			continue
		}
		ring := h.rings.devices[device]
		event.msg = msgFor(ring.lang)
		if event.msg == nil {
			continue
		}
		ring.add(event)
		if !live[device] {
			reach.kept++
		}
	}
	if web == nil {
		reach.liveDelivered = len(live) != 0
		return reach
	}
	browsers := web.List()
	var open map[string]bool
	if len(browsers) != 0 {
		open = h.openWebDevicesLocked()
	}
	reach.liveDelivered = len(live) != 0
	for _, s := range browsers {
		if s.Credential == "" || !allowed[s.Credential] {
			continue
		}
		if open[s.Device] || open[credentialKey(s.Credential)] {
			continue
		}
		reach.reachable++
		msg := webPushMessage(kind, msgIn(webPushLang(s, h.userLang)), false)
		plain, err := fitWebPush(msg)
		if err != nil {
			h.logf("web push %s: %v", cmp.Or(s.Browser, s.Device), err)
			continue
		}
		if !web.DispatchCurrent(s, plain, webpush.Message{TTL: webPushTTL, Urgency: webPushUrgency(kind), Topic: webpush.TopicFor(webPushTag(msg))}) {
			continue
		}
		reach.selected++
		reach.liveDelivered = true
	}
	return reach
}
