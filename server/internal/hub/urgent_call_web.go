package hub

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/relayproto"
	"github.com/nwverse/persona/server/internal/webpush"
)

// Urgent calls on the computers (docs/assistant/urgent-call.md "Who rings"): when the manager says the computers ring
// too (the owner's Ring computers too, on by default), a ring reaches, besides the phones, every Persona page open now
// that rings for calls (it shows the incoming call when the manager tells the apps the call rings: the urgent_call
// event) and every browser with Web Push and no page open that rings for calls (a push of kind call). Each declares
// it with urgentCallRingFeature: a page in its client_hello, a browser in its push subscription. One that does not (an
// older page) is not counted, so a call is never taken as rung where nothing shows it. The first device to answer has
// the call (POST /api/v1/assistant/calls/{id}/state); the others stop on the urgent_call event, or on the next page
// load for a browser's notification.

// urgentCallRingFeature is what a page or a browser declares when it rings for an urgent call.
const urgentCallRingFeature = "urgent_call_ring"

// ringCall rings the phones and, when call.Computers, the computers that ring; Devices counts both (a browser's open
// pages once). The reason stays the phones' only when no computer rang either.
func (h *Hub) ringCall(ctx context.Context, manager string, call assistantwire.CallRing) assistantwire.CallRingResult {
	if h.drQuarantined() {
		return assistantwire.CallRingResult{Reason: assistantwire.CallNoPhone}
	}
	computers := 0
	if call.Computers {
		computers = h.ringComputers(call)
	}
	res := h.push.ringCall(ctx, manager, call)
	if computers > 0 {
		res.Devices += computers
		res.Reason = ""
	}
	return res
}

// ringComputers counts the full-role pages open now that ring for calls (by the browser each belongs to), and pushes
// the call to each subscribed browser that rings for calls and has no page open; it answers how many browsers that is.
func (h *Hub) ringComputers(call assistantwire.CallRing) int {
	if h.drQuarantined() {
		return 0
	}
	h.mu.Lock()
	pages := map[string]bool{}
	for c := range h.clients {
		if c.role == roleFull && c.wants(urgentCallRingFeature) {
			pages[cmp.Or(c.helloDevice(), credentialKey(c.device))] = true
		}
	}
	open := h.openWebDevicesLocked()
	h.mu.Unlock()
	rang := len(pages)
	w := h.push.webPusher()
	if w == nil {
		return rang
	}
	for _, s := range w.list() {
		if open[s.Device] || s.Credential != "" && open[credentialKey(s.Credential)] || !slices.Contains(s.Features, urgentCallRingFeature) {
			continue
		}
		plain, err := fitWebPush(callPushMessage(call, webPushLang(s, h.userLang)))
		if err != nil {
			h.logf("urgent call %s: web push %s: %v", call.ID, cmp.Or(s.Browser, s.Device), err)
			continue
		}
		w.dispatch(s, plain, webpush.Message{TTL: time.Duration(relayproto.ClampVoIPTTL(call.TTL)) * time.Second, Urgency: webpush.UrgencyHigh, Topic: webpush.TopicFor(webPushTag(map[string]any{"kind": "call", "id": call.ID.String()}))})
		rang++
	}
	return rang
}

// callPushMessage is what the service worker is given for a ring (web lib/sw-push.ts): kind call, the call's id and
// conversation, a title by what the call is about and the matter's few words, in the browser's language.
func callPushMessage(call assistantwire.CallRing, l i18n.Lang) map[string]any {
	title := i18n.T(l, "hub-webpush.call_urgent")
	kind := string(cmp.Or(call.Kind, assistantwire.UrgentCallKindUrgent))
	if call.Kind == assistantwire.UrgentCallKindReview {
		title = i18n.T(l, "hub-webpush.call_review")
	}
	return map[string]any{"v": 1, "kind": "call", "id": call.ID.String(), "call_kind": kind, "conversation_id": string(call.ConversationID),
		"attempt": call.Attempt, "title": title, "body": call.Title, "link": "/persona/" + string(call.ConversationID)}
}
