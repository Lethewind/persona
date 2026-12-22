// Package extsocket is the hub's side of an extension's socket (GET /api/v1/ws with an extension's token): the
// commands it takes, the frames it receives, the projection of those frames to its own manager's computers,
// conversations and cards, and the cards it remembers forwarding. The hub supplies the lookups it needs.
// It lives under extterminal because internal/hub's direct child package count is capped
// (TestAssistantHubFlatPackagesOnlyShrink).
//
//persona:layer library
package extsocket

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// SessionSpace says whether computer machine lists conversation sid and, when it does, whether it runs in a space.
type SessionSpace func(machine, sid string) (listed, inSpace bool)

// State is one extension socket's projection state: its manager and scopes, whether its manager's spaces are hidden
// from it, the cards it forwarded and the lookups into the hub.
type State struct {
	manager      string
	scopes       []string
	spacesHidden bool
	machineOwner func(machine string) string
	sessionSpace SessionSpace
	subscribed   func(machine, sid string) bool
	seen         map[string]struct{}
	order        []string
}

// New is the state of an extension's socket for manager and its scopes, with spacesHidden saying whether its
// manager's spaces are hidden from it. machineOwner, sessionSpace and subscribed are the hub's lookups.
func New(manager string, scopes []string, spacesHidden bool, machineOwner func(machine string) string,
	sessionSpace SessionSpace, subscribed func(machine, sid string) bool) State {
	return State{manager: manager, scopes: scopes, spacesHidden: spacesHidden,
		machineOwner: machineOwner, sessionSpace: sessionSpace, subscribed: subscribed}
}

// Command reports whether an extension's socket accepts command: its link subscribes, unsubscribes and pings,
// nothing else.
func Command(command string) bool {
	switch command {
	case "subscribe", "unsubscribe", "ping":
		return true
	default:
		return false
	}
}

// event reports whether an extension's socket may receive a frame of type typ, before its own filtering: the events
// a scoped agents.read socket may see, plus what the voice link reads (the machines' hub ids, hook events,
// interaction events and the live_calls message).
func event(typ string) bool {
	switch typ {
	case "hello", "pong", "machines", "sessions", "interaction", "interaction_resolved",
		"items", "delta", "live", "screen", "hook_event", "live_calls":
		return true
	default:
		return false
	}
}

// SessionVisible says whether conversation sid on computer machine is one the extension may see: its manager's
// machine and a listed conversation, not one in a space when spaces are hidden from it.
func (s *State) SessionVisible(machine, sid string) bool {
	if machine == "" || sid == "" {
		return false
	}
	if s.manager != "" && s.machineOwner(machine) != s.manager {
		return false
	}
	listed, inSpace := s.sessionSpace(machine, sid)
	return listed && !(s.spacesHidden && inSpace)
}

// HiddenFromExtensions reports whether an extension's token is not shown card ix: a private one (a Just me turn's),
// one of a space (its directory or its conversation's), or one whose space cannot be told (no directory, a
// conversation the hub does not list).
func HiddenFromExtensions(ix proto.Interaction, sessionSpace SessionSpace) bool {
	if ix.Private || identity.InSpace(ix.Cwd) {
		return true
	}
	if listed, inSpace := sessionSpace(ix.MachineID, ix.SessionID); listed {
		return inSpace
	}
	return ix.Cwd == ""
}

// ActionCardHidden is the definitive "an extension must not act on this card" rule, with no cannot-tell branch: a
// private card, a card whose directory is in a space, or one whose listed session is a space's conversation.
func ActionCardHidden(ix proto.Interaction, sessionSpace SessionSpace) bool {
	if ix.Private || identity.InSpace(ix.Cwd) {
		return true
	}
	if listed, inSpace := sessionSpace(ix.MachineID, ix.SessionID); listed {
		return inSpace
	}
	return false
}

// SessionHiddenFromExtensions reports whether the extensions are not told of session sid of computer machine
// (agent.finished): one of a space, or one the hub does not list, whose space cannot be told. A push about no
// session is the manager's own.
func SessionHiddenFromExtensions(machine, sid string, sessionSpace SessionSpace) bool {
	if sid == "" {
		return false
	}
	listed, inSpace := sessionSpace(machine, sid)
	return !listed || inSpace
}

// extensionSeenInteractionsMost bounds the card ids one extension's socket remembers as forwarded: a resolution of
// a card older than the bound is dropped, as an extension that old cannot still be waiting on it.
const extensionSeenInteractionsMost = 256

// noteInteraction remembers that card id was forwarded to the extension, dropping the oldest when the bound is
// reached (Frame runs on the connection's own goroutine).
func (s *State) noteInteraction(id string) {
	if id == "" {
		return
	}
	if s.seen == nil {
		s.seen = map[string]struct{}{}
	}
	if _, ok := s.seen[id]; ok {
		return
	}
	s.seen[id] = struct{}{}
	s.order = append(s.order, id)
	if len(s.order) > extensionSeenInteractionsMost {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.seen, oldest)
	}
}

// takeInteraction reports whether card id was forwarded to the extension and forgets it.
func (s *State) takeInteraction(id string) bool {
	if _, ok := s.seen[id]; !ok {
		return false
	}
	delete(s.seen, id)
	for i, seen := range s.order {
		if seen == id {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	return true
}

// interactionVisible says whether card ix is one the extension may see: its own manager's, never a private one, and
// not one of a space when spaces are hidden from it (as GET /api/v1/interactions filters them).
func (s *State) interactionVisible(ix proto.Interaction) bool {
	if ix.Private {
		return false
	}
	if s.manager != "" && cmp.Or(ix.Manager, assistantwire.AssistantID) != s.manager {
		return false
	}
	return !(s.spacesHidden && HiddenFromExtensions(ix, s.sessionSpace))
}

// Frame filters one outbound frame for an extension's socket; nil drops it. It mirrors the scoped socket's
// projection for the events it shares and keeps what the voice link needs, filtered to what agents.read (and
// machines.read for the machine list) would show the extension over HTTP.
func (s *State) Frame(data []byte) []byte {
	var frame map[string]json.RawMessage
	if json.Unmarshal(data, &frame) != nil {
		return nil
	}
	var kind string
	if json.Unmarshal(frame["type"], &kind) != nil || !event(kind) {
		return nil
	}
	switch kind {
	case "hello":
		out := map[string]json.RawMessage{"type": frame["type"]}
		for _, key := range []string{"server_version", "protocol", "client_id", "locale", "hub_id"} {
			if v, ok := frame[key]; ok {
				out[key] = v
			}
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil
		}
		return b
	case "pong":
		out := map[string]json.RawMessage{"type": frame["type"]}
		if v, ok := frame["id"]; ok {
			out["id"] = v
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil
		}
		return b
	case "machines":
		if !slices.Contains(s.scopes, extwire.ScopeMachinesRead) {
			return nil
		}
		var list []proto.Machine
		if json.Unmarshal(frame["machines"], &list) != nil {
			return nil
		}
		shown := make([]proto.Machine, 0, len(list))
		for _, m := range list {
			if s.manager == "" || cmp.Or(m.Manager, s.machineOwner(m.ID)) == s.manager {
				shown = append(shown, m)
			}
		}
		raw, err := json.Marshal(shown)
		if err != nil {
			return nil
		}
		frame["machines"] = raw
		b, err := json.Marshal(frame)
		if err != nil {
			return nil
		}
		return b
	case "sessions":
		var mid string
		_ = json.Unmarshal(frame["machine_id"], &mid)
		if mid != "" && s.manager != "" && s.machineOwner(mid) != s.manager {
			return nil
		}
		var rows []proto.Session
		if json.Unmarshal(frame["sessions"], &rows) != nil {
			return nil
		}
		shown := make([]proto.Session, 0, len(rows))
		for _, row := range rows {
			if s.manager != "" && cmp.Or(row.Manager, s.machineOwner(cmp.Or(row.MachineID, mid))) != s.manager {
				continue
			}
			if s.spacesHidden && sessionlist.SpaceSession(&row) {
				continue
			}
			shown = append(shown, row)
		}
		if len(shown) == len(rows) {
			return data
		}
		raw, err := json.Marshal(shown)
		if err != nil {
			return nil
		}
		frame["sessions"] = raw
		b, err := json.Marshal(frame)
		if err != nil {
			return nil
		}
		return b
	case "interaction":
		var ev proto.InteractionEvent
		if json.Unmarshal(data, &ev) != nil || !s.interactionVisible(ev.Interaction) {
			return nil
		}
		s.noteInteraction(ev.Interaction.ID)
		return data
	case "interaction_resolved":
		// Only a card this socket saw may be withdrawn, and only its type, id and created_at: the answers, reason
		// and answerer belong to the card's own conversation, not the extension (the voice link reads only the id).
		var ev struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(data, &ev) != nil || !s.takeInteraction(ev.ID) {
			return nil
		}
		out := map[string]json.RawMessage{"type": frame["type"], "id": frame["id"]}
		if v, ok := frame["created_at"]; ok {
			out["created_at"] = v
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil
		}
		return b
	case "live_calls":
		if !slices.Contains(s.scopes, extwire.ScopeAgentsControl) {
			return nil
		}
		return data
	case "items", "delta", "live", "screen", "hook_event":
		var mid, sid string
		if json.Unmarshal(frame["machine_id"], &mid) != nil || json.Unmarshal(frame["session_id"], &sid) != nil ||
			!s.SessionVisible(mid, sid) || !s.subscribed(mid, sid) {
			return nil
		}
		return data
	}
	return nil
}
