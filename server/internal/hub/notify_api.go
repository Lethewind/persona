package hub

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/scriptnotify"
)

// POST /api/v1/notify lets extensions with the notify scope, full credentials and peer components alert the user's
// devices. The caller decides what deserves a nudge and the Hub handles delivery.

type notifyRequest = extwire.NotifyRequest

const (
	levelActive        = extwire.LevelActive
	levelTimeSensitive = extwire.LevelTimeSensitive
	notifyTitleMost    = extwire.NotifyTitleMost
	notifyBodyMost     = extwire.NotifyBodyMost
	notifyIDMost       = extwire.NotifyIDMost
	notifyRefMost      = extwire.NotifyRefMost
	// notifyPayloadMost keeps the whole push under APNs' 4 KB with room for hub_id; the relay shortens alerts
	// itself (sealFor), a direct push would be refused.
	notifyPayloadMost = 3500
	// notifyCollapse keeps a caller's ids apart from the hub's own (interaction ids).
	notifyCollapse = "notify:"
	// extensionCollapse keeps an extension's (extensionNotifyIDs) apart from every other caller's.
	extensionCollapse = "notify-ext:"
	// kindAlert is the WebSocket notify event's kind for these (docs/protocol/protocol.md "Notifications over the persistent connection (ws_notify)").
	kindAlert = "alert"
)

// actionIDsHash computes an 8-hex hash of the action IDs for the category identifier (ext.<extension>.<hash>).
func actionIDsHash(actions []wire.NotifyAction) string {
	ids := make([]string, len(actions))
	for i, a := range actions {
		ids[i] = a.ID
	}
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:4])
}

// notifyPayload is the APNs alert for a caller's notification. Like the interaction alerts it threads by session and
// carries machine_id / session_id, so a tap opens the session. For extension callers (extID != ""), missing session threads
// by extension.<extID>, actions set aps.category (ext.<extID>.<hash>), and extension_notification carries the action spec.
func notifyPayload(r notifyRequest, machine, extID string) map[string]any {
	alert := map[string]any{"title": r.Title, "body": r.Body}
	if machine != "" {
		alert["subtitle"] = machine
	}
	aps := map[string]any{"alert": alert, "sound": "default", "interruption-level": r.Level}
	if r.Silent {
		delete(aps, "sound")
	}
	if r.SessionID != "" {
		aps["thread-id"] = r.SessionID.String()
	} else if extID != "" {
		aps["thread-id"] = "extension." + extID
	}
	if extID != "" && len(r.Actions) > 0 {
		aps["category"] = "ext." + extID + "." + actionIDsHash(r.Actions)
		// Register a new category before delivery even when the app is in the background.
		aps["mutable-content"] = 1
	}
	payload := map[string]any{"aps": aps, "machine_id": r.MachineID.String(), "session_id": r.SessionID.String()}
	if r.Link != "" {
		payload["link"] = r.Link
	}
	if r.Route != "" {
		payload["route"] = r.Route
	}
	if extID != "" {
		extNotif := map[string]any{"extension": extID}
		if r.Category != "" {
			// The category id lets clients route the alert to its per-category channel (Android) and group it in
			// notification settings; older clients ignore the unknown field.
			extNotif["category"] = r.Category
		}
		if r.UI != "" {
			extNotif["ui"] = r.UI
		}
		if r.State != "" {
			extNotif["state"] = string(r.State)
		}
		if len(r.Actions) > 0 {
			extNotif["actions"] = r.Actions
		}
		payload["extension_notification"] = extNotif
	}
	return payload
}

// extensionOf is the extension a caller is, "" for any other credential.
func extensionOf(p principal) string {
	if p.Role == roleExtension {
		return p.Extension
	}
	return ""
}

// machineNameFor is the name shown under a notification that opens a session: its machine's.
func (h *Hub) machineNameFor(in notifyRequest) string {
	if in.SessionID == "" {
		return ""
	}
	return h.machineName(in.MachineID.String())
}

// extensionNotifyIDs are what an extension's notification with id goes out under: ws on the WebSocket, collapse on the
// push. The same id from the same extension of the same manager still replaces its earlier alert, but another
// extension's, another manager's or any other caller's does not: ws is longer than a caller's own id may be
// (notifyIDMost), and collapse is not under notifyCollapse.
func extensionNotifyIDs(manager, extension, id string) (ws, collapse string) {
	sum := sha256.New()
	sum.Write([]byte("notify\x00"))
	for _, s := range []string{manager, extension} {
		sum.Write(binary.AppendUvarint(nil, uint64(len(s))))
		sum.Write([]byte(s))
	}
	sum.Write([]byte(id))
	h := hex.EncodeToString(sum.Sum(nil))
	return "ext:" + h, extensionCollapse + h[:32]
}

// deliverNotify sends a validated notification to the devices that take them: the reply is {"sent":true} when a
// recipient is selected, {"sent":false,"held":true,"reason":...} when push grading holds it, or
// {"sent":false,"reason":"muted"|"no_device"|"filtered"}. An error is the caller's
// (a payload too large for APNs). machine is the subtitle:
// the machine's name, "" for none. manager is whose it is (an extension's manager, a computer's for its
// `personad notify` or for a request naming that computer): devices that turned that manager's pushes off skip it;
// "" (no extension and no computer of this hub named) is the hub's own, which no device mutes.
func (h *Hub) deliverNotify(in notifyRequest, machine, extID, manager string) (wire.NotifyResult, error) {
	return h.deliverNotifyLocalized(in, machine, extID, manager, nil)
}

func (h *Hub) deliverNotifyLocalized(in notifyRequest, machine, extID, manager string, localize scriptnotify.Localizer) (wire.NotifyResult, error) {
	// A switched-off alert category takes the same muted answer as a muted session: no payload build, push, WebSocket
	// event or intercept. categoryOff is set by the handler's alertCategory resolution (#13402).
	if in.CategoryOff || (in.SessionID != "" && h.muted(in.MachineID.String(), in.SessionID.String())) {
		return wire.NotifyResult{Reason: "muted"}, nil
	}
	defaultIn := scriptnotify.RenderFor(in, machine, h.userLang(), localize, fitBody)
	payload := notifyPayload(defaultIn, machine, extID)
	if raw, _ := json.Marshal(payload); len(raw) > notifyPayloadMost {
		return wire.NotifyResult{}, errors.New("notification is too large")
	}
	id, collapse := string(in.ID), ""
	switch {
	case id != "" && extID != "":
		id, collapse = extensionNotifyIDs(manager, extID, id)
	case id != "":
		collapse = notifyCollapse + id
	}
	// Something that needs you: devices that turned off "Needs you" (prefs.input) get none of these either.
	wants := pushWants{Kind: "input"}.fn()
	build := func(lang i18n.Lang) map[string]any {
		if localize == nil {
			return payload
		}
		return notifyPayload(scriptnotify.RenderFor(in, machine, lang, localize, fitBody), machine, extID)
	}
	extSubject := extID
	if extID != "" && in.Category != "" {
		extSubject = extID + ":" + in.Category
	}
	policy := pushPolicy{kind: kindAlert, level: in.PushLevel, machineID: in.MachineID.String(), sessionID: in.SessionID.String(), title: defaultIn.Title, body: defaultIn.Body, extension: extSubject}
	if in.ID != "" { // the caller's own id, apart from every other manager's and extension's same id
		policy.relatedKey = "notify:" + manager + "/" + extID + "/" + string(in.ID)
	}
	quiet := quietNone
	if in.Destination != nil || in.OccurrenceKey != "" {
		quiet, policy.link = quietHush, in.Link
	}
	pushSelected, pushReachable, heldReason, tracker, burstRes := h.push.sendFromPolicyTracked(manager, policy, build, collapse, wants, quiet, nil, nil, true, h.pushZeroAccepted)
	if heldReason != "" {
		return wire.NotifyResult{Held: true, Reason: heldReason}, nil
	}
	ws := build
	if id != "" {
		// The WebSocket event carries the id itself (not the push), so an Android phone replaces the earlier alert too.
		ws = func(lang i18n.Lang) map[string]any {
			withID := maps.Clone(build(lang))
			withID["id"] = id
			return withID
		}
	}
	wsr := h.notifyWSFrom(manager, kindAlert, ws, wants, quiet)
	tracker.setLiveDelivered(wsr.liveDelivered)
	h.push.settleBurst(burstRes, pushSelected+wsr.selected > 0)
	if reason := (pushOutcome{devices: pushSelected + wsr.selected, reachable: pushReachable + wsr.reachable}).reason(); reason != "" {
		return wire.NotifyResult{Reason: reason}, nil
	}
	return wire.NotifyResult{Sent: true}, nil
}

// scriptNotify is a node's `personad notify` (node/scriptcli.go), attributed to the machine's manager (machineOwner).
func (m *Machine) scriptNotify(params json.RawMessage) (any, error) {
	in, loc, err := scriptnotify.DecodeScript(params, m.cfg.ID, m.name(), fitBody)
	if err != nil {
		return nil, err
	}
	return m.hub.deliverNotifyLocalized(in, m.name(), "", m.hub.machineOwner(m.cfg.ID), loc)
}

func fitBody(in notifyRequest, machine string) string {
	return scriptnotify.FitBody(in, machine, notifyPayloadMost, notifyPayload)
}

type notifyOccurrenceStore interface {
	AcceptNotifyOccurrence(context.Context, string, string, wire.NotifyOccurrenceKey) (bool, error)
}

func (h *Hub) notifyRoutes(api *http.ServeMux) {
	api.HandleFunc("POST /api/v1/notify", func(w http.ResponseWriter, r *http.Request) {
		p := principalOf(r.Context())
		var in notifyRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		if p.Role == roleExtension {
			decoder.DisallowUnknownFields()
		}
		if err := decoder.Decode(&in); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if (in.Destination != nil || in.OccurrenceKey != "") && (p.Role != roleExtension || p.notifyInstallation == "") {
			writeErr(w, http.StatusForbidden, errors.New("requires an installed extension with explicit notify permission"))
			return
		}
		if p.Role == bus.RoleComponent {
			// Only the component alert fields contribute to the notification. In particular a component
			// cannot target a session or replace an alert sent by another credential.
			in = notifyRequest{Title: in.Title, Body: in.Body, Route: in.Route}
		}
		// Whether the caller named push_level before validate() fills its P1 default: a category's priority is the
		// default only when the request did not name a level (#13402 design 6.4 case 6).
		explicitLevel := in.PushLevel != ""
		if p.Role != roleExtension && in.Category != "" {
			writeErr(w, http.StatusBadRequest, errors.New("category is only accepted for extension callers"))
			return
		}
		if p.Role != roleExtension && (len(in.Actions) > 0 || in.UI != "" || in.State != "") {
			writeErr(w, http.StatusBadRequest, errors.New("actions, ui and state are only accepted for extension callers"))
			return
		}
		if err := in.Validate(); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if p.Role == roleExtension {
			// Resolve the category against this extension's own manager report (the token pins p.Manager): the two
			// 400 codes, the muted flag and the category's default priority (notify_categories.go).
			priority, off, code := h.alertCategory(p.Manager, p.Extension, in.Category)
			if code != "" {
				writeErrCode(w, http.StatusBadRequest, code, errors.New(categoryCodeMessage(code)))
				return
			}
			in.CategoryOff = off
			if !explicitLevel && priority != "" {
				in.PushLevel = priority
			}
		}
		// An extension's notification names only its own manager's machine and session (ownership.go ownsRef).
		if p.Role == roleExtension && p.Manager != "" && !h.ownsRef(p.Manager, in.MachineID.String(), in.SessionID.String()) {
			writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
			return
		}
		// Whose it is, for the devices that muted a manager: an extension's is its manager's; any other credential's that
		// names a computer of this hub is that computer's manager's, as `personad notify` there (scriptNotify); else
		// (no machine, or an id this hub has no computer for) the hub's own, as before.
		manager := ""
		switch {
		case p.Role == roleExtension:
			manager = p.Manager
		case h.machineByID(in.MachineID.String()) != nil:
			manager = h.machineOwner(in.MachineID.String())
		}
		machine := h.machineNameFor(in)
		if in.OccurrenceKey != "" {
			if raw, _ := json.Marshal(notifyPayload(in, machine, p.Extension)); len(raw) > notifyPayloadMost {
				writeErr(w, http.StatusBadRequest, errors.New("notification is too large"))
				return
			}
			store, ok := h.store.(notifyOccurrenceStore)
			if !ok {
				writeErr(w, http.StatusServiceUnavailable, errors.New("notification receipts unavailable"))
				return
			}
			accepted, err := store.AcceptNotifyOccurrence(r.Context(), manager, p.notifyInstallation, in.OccurrenceKey)
			if err != nil {
				writeErr(w, http.StatusServiceUnavailable, errors.New("notification acceptance failed"))
				return
			}
			if !accepted {
				writeJSON(w, wire.NotifyResult{Duplicate: true, Reason: "already_accepted"})
				return
			}
		}
		res, err := h.deliverNotify(in, machine, extensionOf(p), manager)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, res)
	})
}
