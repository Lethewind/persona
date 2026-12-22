package hub

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/todocreate"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The inbox is the manager's (internal/assistant's inbox*.go), its sources too (internal/extmgr inbox.go): the hub
// relays the apps' requests on its routes.

// inboxRoutesRelayed relays the apps' requests on the inbox's routes to the manager (http.request); while it is not
// connected they are answered 503 assistant_offline. A reply keeps its durable receipt (reply_receipts.go), except
// one refused for that (nothing went out: the same reply may go once the manager is back) or cut off on the way
// (assistant_in_doubt: it may have gone out; asked again, the manager's send id has the hub send it once:
// sendInboxOnce).
func (h *Hub) inboxRoutesRelayed(api *http.ServeMux) {
	// An item is its manager's: the request names it (the manager its list stamped on it), else the default.
	relay := func(w http.ResponseWriter, r *http.Request) { h.forwardOwned(w, r, h.byRequest) }
	for _, pattern := range assistantwire.InboxRoutes {
		// The lists are localized item by item as they are merged (forwardInboxList).
		if key, ok := mergedLists[pattern]; ok { // the list: every manager's items
			if pattern == "GET /api/v1/inbox" { // fetched again by every app at each push: reused (inbox_answers.go)
				api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { h.mergedInbox(w, r, key, h.forwardInboxList) })
				continue
			}
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { h.mergeList(w, r, key, h.forwardInboxList) })
			continue
		}
		if key, ok := pagedLists[pattern]; ok { // the done items' history: one manager's page, its items stamped
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { h.pagedList(w, r, key, h.forwardInboxList) })
			continue
		}
		if pattern == "GET /api/v1/inbox/{id}/senders" {
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
				if !userDeviceWrite(principalOf(r.Context())) {
					writeErrCode(w, http.StatusForbidden, codeMessagingWriteNeedsDevice, errMessagingWriteNeedsDevice)
					return
				}
				relay(w, r)
			})
			continue
		}
		if pattern == "POST /api/v1/inbox/{id}/reply" {
			receipt := h.withReplyReceipt("inbox_reply", func(w http.ResponseWriter, r *http.Request) {
				h.forwardSend(w, r, managerOfContext(r))
			})
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
				id, ok := h.owner(w, r, h.byRequest)
				if !ok {
					return
				}
				if answerOnly(r) {
					if !h.answerMayReply(w, r, id) {
						return
					}
				} else if !userDeviceWrite(principalOf(r.Context())) && !nonDeviceMayUseSelectedSender(w, r) {
					return
				}
				r = withManager(r, id)
				if !h.requireBusConn(w, r, id) {
					return
				}
				receipt(w, r)
			})
			continue
		}
		if pattern == "POST /api/v1/inbox/{id}/suggestion" {
			// Confirming a reply sends it: cut off on the way it is in doubt, like a reply (the manager's send id has
			// it sent once). What an answer-only device may do the manager checks (it knows the suggestion), while
			// explicit selected_sender overrides are restricted to the user's own registered full devices.
			// The item's manager, as for a reply (#5298).
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
				if !userDeviceWrite(principalOf(r.Context())) && !nonDeviceMayUseSelectedSender(w, r) {
					return
				}
				id, ok := h.owner(w, r, h.byRequest)
				if !ok {
					return
				}
				if !h.requireBusConn(w, r, id) {
					return
				}
				h.forwardSend(w, r, id)
			})
			continue
		}
		if pattern == assistantwire.RouteQueueInboxHandoff {
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
				if id, ok := h.owner(w, r, h.byRequest); ok && h.handoffImagesAllowed(w, r, id) {
					h.forwardHTTP(w, r, id)
				}
			})
			continue
		}
		if pattern == "POST /api/v1/inbox/{id}/handoff" {
			// Handing an item to the main conversation sends a message there: the item's manager, kept like a reply's
			// receipt (a body client_id), in doubt when cut off on the way.
			receipt := h.withReplyReceipt("inbox_handoff", func(w http.ResponseWriter, r *http.Request) {
				h.forwardSend(w, r, managerOfContext(r))
			})
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
				id, ok := h.owner(w, r, h.byRequest)
				if !ok {
					return
				}
				r = withManager(r, id)
				if !h.requireBusConn(w, r, id) {
					return
				}
				if !h.handoffImagesAllowed(w, r, id) {
					return
				}
				receipt(w, r)
			})
			continue
		}
		api.HandleFunc(pattern, relay)
	}
}

// answerMayReply holds an answer-only device (the watch) to replying with text, here at the hub as before the inbox
// moved (the manager checks it too): no documents' status moves, no configured agent trigger prefix (posted as the user
// it would start an agent). False when it answered 403.
func (h *Hub) answerMayReply(w http.ResponseWriter, r *http.Request, manager string) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	_ = r.Body.Close()
	if err != nil {
		writeBodyErr(w, err, err)
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var in struct {
		Text           string            `json:"text"`
		Changes        []json.RawMessage `json:"changes"`
		SelectedSender proto.SenderKey   `json:"selected_sender"`
	}
	_ = json.Unmarshal(raw, &in)
	prefixes, unreadable := h.inboxAgentPrefixes(manager)
	if len(in.Changes) > 0 || unreadable || assistantwire.AsksAgentWith(in.Text, prefixes) || string(in.SelectedSender) != "" {
		writeErr(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.reply_text_only"))
		return false
	}
	return true
}

// inboxAgentPrefixes returns the target manager's reported agent trigger prefixes for restricted inbox replies.
// When the manager reported unreadable extension settings, unreadable is true so the hub fails closed. When no
// report has been received yet (or an older manager omits the declaration), prefixes is nil (default "/agent")
// and the manager still enforces its live configuration on receipt.
func (h *Hub) inboxAgentPrefixes(manager string) ([]string, bool) {
	rep := h.extReportOf(manager)
	if rep == nil {
		return nil, false
	}
	if rep.InboxAgentPrefixesUnreadable {
		return nil, true
	}
	if !rep.InboxAgentPrefixesDeclared {
		return nil, false
	}
	return rep.InboxAgentPrefixes, false
}

// nonDeviceMayUseSelectedSender refuses any non-device credential (hub master
// token, unredeemed pairing code, extension, answer-only, or scoped device)
// when the request body specifies a non-empty selected_sender. Requests without
// selected_sender continue untouched for backward compatibility.
func nonDeviceMayUseSelectedSender(w http.ResponseWriter, r *http.Request) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	_ = r.Body.Close()
	if err != nil {
		writeBodyErr(w, err, err)
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var in struct {
		SelectedSender proto.SenderKey `json:"selected_sender"`
	}
	_ = json.Unmarshal(raw, &in)
	if string(in.SelectedSender) != "" {
		if answerOnly(r) {
			writeErr(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.reply_text_only"))
		} else {
			writeErrCode(w, http.StatusForbidden, codeMessagingWriteNeedsDevice, errMessagingWriteNeedsDevice)
		}
		return false
	}
	return true
}

func (h *Hub) handoffImagesAllowed(w http.ResponseWriter, r *http.Request, id string) bool {
	if h.busConnOf(id) == nil || h.managerCan(id, assistantwire.CapabilityHandoffImages) {
		return true
	}
	withImages, ok := todocreate.Check(w, r, proto.MessageBodyLimit)
	if !ok {
		return false
	}
	if withImages {
		apierr.WriteCode(w, http.StatusNotImplemented, "inbox_handoff_images_unsupported", i18n.Err("inbox-errors.handoff_images_unsupported"))
		return false
	}
	return true
}
