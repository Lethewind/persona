package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A manager may publish only its own event types and references. Nested objects are checked before recipient selection.

// managerMessageTypes lists the built-in manager events.
var managerMessageTypes = map[string]bool{
	// the assistant
	"saved_agent_searches": true, "assistant_feed": true, "assistant_saved_prompts": true, "assistant_starred": true, "assistant_schedule": true, "assistant_view": true, "assistant_view_action": true,
	"assistant_view_block": true, "agents.triage": true, "direction_offer": true, "directions": true, "interaction_reanswered": true, "kb_selection": true, "launcher_health": true,
	"model_profile": true, "navigation": true, "task_plan": true, "todos": true, "workspace_board": true, "workspace_board_settings": true, "conversation_topics": true,
	"resources": true, "meeting_live": true, "urgent_call": true, "health_intake": true, "health_strength": true,
	"health_items": true, "assistant_pages": true, "assistant_labs_seen": true, "assistant_settings": true, "assistant_notifications": true, "assistant_watches": true,
	"timeline_highlights": true, "ui_placements_changed": true,
	"assistant_tray":        true, // a conversation's tray changed (assistant conversation_tray.go, #25810)
	"live_calls":            true, // the calls going on now changed (assistant live_calls.go, #21320)
	"spending_cap_exceeded": true, // the assistant's spending-cap limiter crossed a threshold (models/spending_cap.go)
	// its extensions' manager
	"agents": true, "agents.prefs": true, "inbox": true, "mail_accounts": true, "messaging": true,
	"extension_auth": true, "extension_operation": true, "extension_ui": true, "plugin_ui": true,
	"extension_upgrade": true, "plugin_upgrade": true, "subscription": true,
	"text_lookup_changed":       true,
	"code_intelligence_changed": true,
	// its devices
	"file_transfer":          true,
	"held_start":             true,
	"persona_session_filter": true, // the Persona-only session filter changed (devices persona_session_filter.go)
}

// hubMessageTypes reserves hub-owned events even when an extension declares the same name.
var hubMessageTypes = map[string]bool{
	"hello": true, "client_hello_ack": true, "pong": true, "notify": true, "push_grading": true, "lock_test": true, "error": true,
	"interaction": true, "interaction_resolved": true,
	"counts":   true, // a manager's counts view as it told it (counts_view.go): only the hub relays it
	"machines": true, "sessions": true, "sessions_delta": true, "sessions_list": true, "items": true, "revs": true,
	"conversation_deleted": true,
	"delta":                true, "live": true, proto.FeatureMessageSendState: true, proto.FeatureTodoSendState: true,
	"screen": true, "tool_call": true, "hook_event": true, "fs_changed": true, "desktops": true, "endpoints": true,
	"terminal": true, "terminal_control": true, "herdr_state": true, "herdr_focus": true, "herdr_end": true, "herdr_data": true,
	"terminal_output_auth": true, "terminal_replay": true, // same-machine terminal output (terminal_output.go, terminal_replay.go)
	"fleet": true, "liveactivity": true, "look": true, "personas": true, "managers": true, "hub_update": true,
	"mutes": true, "pins": true,
	"hub_restarting":                           true,
	"read_settings":                            true, // Manual mark as read (#7356): the hub's own switch (read_settings.go)
	"extension_ui_stream":                      true, // reserved targeted transport; never a manager broadcast
	"device_relay_call":                        true, // reserved targeted transport; never a manager broadcast
	"device_relay_cancel":                      true, // reserved targeted transport; never a manager broadcast
	"assistant_surface_stream":                 true, // hub-validated stream protocol 2 relay (surface_stream.go)
	string(extwire.EventWebBundleGrantRevoked): true,
	string(proto.BroadcastResyncEventType):     true,
}

type managerBroadcast struct {
	typ  string
	data []byte
}

func (h *Hub) relayBroadcastFrom(from string, message json.RawMessage) error {
	typ, out, err := h.rewriteManagerMessage(from, message)
	if err == nil {
		h.deliverManagerBroadcast(context.Background(), from, managerBroadcast{typ: typ, data: out})
	}
	return err
}

// busEvent checks the connection at admission. A replacement cannot withdraw
// an event the old connection already handed to its worker.
func (h *Hub) deliverManagerBroadcast(parent context.Context, from string, event managerBroadcast) {
	typ, out := event.typ, event.data
	switch typ {
	case assistantwire.UIPlacementChangedType:
		h.toFullWanting(assistantwire.CapabilityUIPlacementsV1, out)
		return
	case extensionOperationEvent:
		h.toWanting(extensionOperationsFeature, out)
		return
	case proto.FileTransferEvent:
		h.toFullWanting(proto.FileTransferEvent, out)
		return
	case proto.HeldStartEventType:
		h.toFullWanting(proto.FeatureAgentStartHold, out)
		return
	case "inbox": // before the apps hear it: the list they ask for then is fetched afresh (inbox_answers.go)
		h.inboxAnswers.changed(from)
	}
	var intake uint64 // the widget revision this event carries to the open apps (widget_wake.go)
	if (typ == "health_intake" || typ == "health_items") && h.live != nil {
		if owner, ok := h.defaultOwnerForBroadcast(parent); ok && from == owner {
			intake = h.live.intakeChanged()
		}
	}
	h.broadcastRaw(typ, out)
	if intake != 0 {
		h.live.intakeSent(intake)
	}
}

// deliverBroadcastGap rotates the event log so reconnecting apps never resume across dropped
// frames, preserves inbox/health side effects, sends broadcast_resync, and silently closes
// real sockets with StatusGoingAway (1001) outside all locks so N/N-1 clients resync cleanly.
func (h *Hub) deliverBroadcastGap(parent context.Context, from string, dropped int64, inboxInv, healthInv bool) {
	if h.bus.broadcastGapLog.Allow(time.Now()) {
		h.logf("bus: [%s] ws.broadcast queue overflowed: dropped=%d; rotating event stream for resync", from, dropped)
	}
	if inboxInv {
		h.inboxAnswers.changed(from)
	}
	if healthInv && h.live != nil {
		if owner, ok := h.defaultOwnerForBroadcast(parent); ok && from == owner {
			h.live.intakeChanged()
		}
	}
	raw, err := json.Marshal(proto.NewBroadcastResyncEvent(from, dropped, "bus_broadcast_overflow"))
	if err != nil {
		return
	}
	var toClose []*client
	h.bus.audience.broadcast.Lock()
	h.mu.Lock()
	h.events = newEventLog()
	targets := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		targets = append(targets, c)
	}
	h.mu.Unlock()
	var legacy []byte
	for _, c := range targets {
		c.mu.Lock()
		if c.role != roleScoped {
			frame := raw
			if !c.canonical() {
				if legacy == nil {
					legacy = compat.ProjectJSON(raw, false)
				}
				frame = legacy
			}
			c.queueProjected(frame)
			if c.conn != nil {
				toClose = append(toClose, c)
			}
		}
		c.mu.Unlock()
	}
	h.bus.audience.broadcast.Unlock()
	for _, c := range toClose {
		if c.dropped.CompareAndSwap(false, true) {
			go c.conn.Close(websocket.StatusGoingAway, "broadcast resync")
		}
	}
}

// managerMaySend enforces declared extension events while accepting older reports without declarations.
func (h *Hub) managerMaySend(from, typ string) bool {
	if hubMessageTypes[typ] {
		return false
	}
	h.bus.mu.Lock()
	c := h.bus.current[from]
	h.bus.mu.Unlock()
	if c != nil && c.ident.Role == bus.RoleComponent {
		return h.componentMaySend(c, typ)
	}
	if managerMessageTypes[typ] {
		return true
	}
	if r := h.extReportOf(from); r != nil {
		if !r.EventsDeclared {
			return true
		}
		for _, a := range r.APIs {
			if slices.Contains(a.Events, typ) {
				return true
			}
		}
	}
	return false
}

func (h *Hub) componentMaySend(c *busConn, typ string) bool {
	if c == nil || hubMessageTypes[typ] || managerMessageTypes[typ] {
		return false
	}
	h.bus.mu.Lock()
	info := c.presence.component
	h.bus.mu.Unlock()
	return info != nil && slices.Contains(info.WSEvents, typ)
}

type managerMessageDecoder struct {
	refs      [][3]string
	refErr    error
	from, typ string
	in        *jsontext.Decoder
	out       *jsontext.Encoder
}

func (h *Hub) rewriteManagerMessage(from string, raw []byte) (string, []byte, error) {
	return h.rewriteMessageWith(from, raw, func(typ string) bool { return h.managerMaySend(from, typ) })
}

func (h *Hub) rewriteBusMessage(c *busConn, raw []byte) (string, []byte, error) {
	from := c.managerID()
	if c.ident.Role == bus.RoleComponent {
		return h.rewriteMessageWith(from, raw, func(typ string) bool { return h.componentMaySend(c, typ) })
	}
	return h.rewriteMessageWith(from, raw, func(typ string) bool { return h.managerMaySend(from, typ) })
}

func (h *Hub) rewriteMessageWith(from string, raw []byte, allow func(string) bool) (string, []byte, error) {
	var buf bytes.Buffer
	buf.Grow(len(raw))
	// Match the previous Go decoder's replacement of invalid Unicode.
	opt := jsontext.AllowInvalidUTF8(true)
	d := managerMessageDecoder{from: from, in: jsontext.NewDecoder(bytes.NewBuffer(raw), opt), out: jsontext.NewEncoder(&buf, opt)}
	invalidType := errors.New("a message is a JSON object with a type")
	if d.in.PeekKind() != '{' {
		return "", nil, invalidType
	}
	if err := d.value(true, true); err != nil {
		var syntax *jsontext.SyntacticError
		if errors.As(err, &syntax) && errors.Is(err, jsontext.ErrDuplicateName) {
			err = fmt.Errorf("key %q twice in an object", clip(syntax.JSONPointer.LastToken(), 64))
		}
		return "", nil, fmt.Errorf("dropped: %w", err)
	}
	if _, err := d.in.ReadToken(); err != io.EOF {
		return "", nil, errors.New("dropped: more than one JSON value")
	}
	if d.typ == "" {
		return "", nil, invalidType
	}
	if !allow(d.typ) {
		return "", nil, fmt.Errorf("%q is not a manager's message: dropped", clip(d.typ, 64))
	}
	if d.typ == assistantwire.UIPlacementChangedType {
		if err := h.checkUIPlacementInvalidation(from, buf.Bytes()); err != nil {
			return "", nil, err
		}
	}
	for _, ref := range d.refs {
		if !h.ownsRef(from, ref[0], ref[1]) || !h.ownsRef(from, "", ref[2]) {
			d.refErr = errors.New("about another manager's machine, session or conversation")
			break
		}
	}
	if d.refErr != nil {
		return "", nil, fmt.Errorf("%q: %w: dropped", clip(d.typ, 64), d.refErr)
	}
	return d.typ, bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func (d *managerMessageDecoder) value(emit, root bool) error {
	t, err := d.token(emit)
	if err != nil {
		return err
	}
	switch t.Kind() {
	case '[':
		for d.in.PeekKind() != ']' {
			if err := d.value(emit, false); err != nil {
				return err
			}
		}
	case '{':
		var mid, sid, conv string
		for d.in.PeekKind() != '}' {
			key, err := d.in.ReadToken()
			if err != nil {
				return err
			}
			name := key.String()
			for _, canonical := range [...]string{"type", "machine_id", "session_id", "conversation", ManagerQuery} {
				if (canonical != ManagerQuery || root) && name != canonical && strings.EqualFold(name, canonical) {
					return fmt.Errorf("key %q is %q in another case", clip(name, 64), canonical)
				}
			}
			keep := emit && !(root && (name == ManagerQuery || name == "event_seq"))
			if keep {
				if err := d.out.WriteToken(key); err != nil {
					return err
				}
			}
			var ref *string
			switch name {
			case "machine_id":
				ref = &mid
			case "session_id":
				ref = &sid
			case "conversation":
				ref = &conv
			case "type":
				if root {
					ref = &d.typ
				}
			}
			if ref != nil && d.in.PeekKind() != '"' && d.in.PeekKind() != 'n' {
				if name != "type" && d.refErr == nil {
					d.refErr = fmt.Errorf("%s is not a string", name)
				}
				ref = nil
			}
			if ref == nil {
				if err := d.value(keep, false); err != nil {
					return err
				}
				continue
			}
			v, err := d.token(keep)
			if err != nil {
				return err
			}
			if v.Kind() == '"' {
				*ref = v.String()
			}
		}
		if mid != "" || sid != "" || conv != "" {
			d.refs = append(d.refs, [3]string{mid, sid, conv})
		}
		if root && (d.from != assistantwire.AssistantID || d.typ == string(assistantwire.SettingsChangedEventType)) {
			if err := d.out.WriteToken(jsontext.String(ManagerQuery)); err != nil {
				return err
			}
			if err := d.out.WriteToken(jsontext.String(d.from)); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = d.token(emit)
	return err
}

func (d *managerMessageDecoder) token(emit bool) (jsontext.Token, error) {
	t, err := d.in.ReadToken()
	if err == nil && emit {
		err = d.out.WriteToken(t)
	}
	return t, err
}
