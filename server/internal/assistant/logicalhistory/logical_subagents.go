package logicalhistory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"maps"
	"slices"
	"strings"
	"time"
)

// A node names a subagent "<session>@<agent>" (proto.Subagent.SessionID). In a logical conversation the session is a
// physical segment, which clients may not name, so the public id is "<root>@<agent>": rows are projected to it, and
// reads, watches, follows and events are routed between it and the visible segment that has the subagent (#22419).
const subagentSep = "@"

// subagentBinding is the physical session a public subagent id's watch or follow is bound to on its node.
type subagentBinding struct {
	machine, session string
	params           json.RawMessage // the client's session.watch params, replayed when the active segment changes
}

func (b subagentBinding) same(o subagentBinding) bool {
	return b.machine == o.machine && b.session == o.session
}

func splitSubagent(id string) (parent, agent string, ok bool) {
	parent, agent, ok = strings.Cut(id, subagentSep)
	if !ok || parent == "" || agent == "" || strings.ContainsAny(agent, `/.\`) {
		return "", "", false
	}
	return parent, agent, true
}

func subagentAgent(sub proto.Subagent) string {
	if _, agent, ok := splitSubagent(sub.SessionID); ok {
		return agent
	}
	return sub.ID
}

func listsSubagent(devs interface {
	Session(machine, session string) (proto.Session, bool)
}, seg logwire.Segment, agent string) bool {
	row, ok := devs.Session(seg.MachineID, seg.SessionID)
	return ok && slices.ContainsFunc(row.Subagents, func(sub proto.Subagent) bool { return subagentAgent(sub) == agent })
}

// projectSubagents lists the subagents of c's visible segments under their public ids. The newest segment that lists
// an agent wins; abandoned, preparing and pre-clear segments stay out. It never writes to the devices' own slices.
func (d *logicalDevices) projectSubagents(c *db.LogicalConversation, active []proto.Subagent) []proto.Subagent {
	segs := HistorySegments(c, false)
	var out []proto.Subagent
	seen := map[string]bool{}
	for _, seg := range slices.Backward(segs) {
		subs := active
		if seg.State != "active" {
			row, _ := d.Devices.Session(seg.MachineID, seg.SessionID)
			subs = row.Subagents
		}
		for _, sub := range subs {
			agent := subagentAgent(sub)
			if agent == "" || seen[agent] {
				continue
			}
			seen[agent] = true
			sub.SessionID, sub.ToolUseID = c.SessionID+subagentSep+agent, seg.ItemID(sub.ToolUseID)
			out = append(out, sub)
		}
	}
	if len(segs) > 1 { // one segment keeps its node's order
		slices.SortStableFunc(out, func(a, b proto.Subagent) int {
			if a.Running != b.Running {
				if a.Running {
					return -1
				}
				return 1
			}
			return b.StartedAt.Compare(a.StartedAt)
		})
	}
	return out
}

// subagentSegments are c's visible segments a public subagent id may live on, newest first, after the one that lists it.
func (s *Component) subagentSegments(c *db.LogicalConversation, agent string) []logwire.Segment {
	segs := HistorySegments(c, false)
	slices.Reverse(segs)
	if physical := s.PhysicalDevices(); physical != nil {
		if i := slices.IndexFunc(segs, func(seg logwire.Segment) bool { return listsSubagent(physical, seg, agent) }); i > 0 {
			seg := segs[i]
			segs = slices.Insert(slices.Delete(segs, i, i+1), 0, seg)
		}
	}
	return segs
}

func subagentNotFound(err error) bool {
	if IsMissingTranscriptErr(err) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "subagent ") && strings.Contains(msg, " not found")
}

func (s *Component) subagentPhysical(ctx context.Context, b subagentBinding, method, agent string, p map[string]any) (json.RawMessage, error) {
	p = maps.Clone(p)
	if p == nil {
		p = map[string]any{}
	}
	p["session_id"] = b.session + subagentSep + agent
	return s.devices.PhysicalCall(ctx, PhysicalReadOnly, 0, nil, b.machine, method, p)
}

// bindSubagent records b for key and returns the binding it superseded, which the caller releases on its node.
func (s *Component) bindSubagent(m *map[[2]string]subagentBinding, key [2]string, b subagentBinding) (subagentBinding, bool) {
	s.logical.mu.Lock()
	defer s.logical.mu.Unlock()
	if *m == nil {
		*m = map[[2]string]subagentBinding{}
	}
	prev, had := (*m)[key]
	(*m)[key] = b
	return prev, had && !prev.same(b)
}

func (s *Component) unbindSubagent(m *map[[2]string]subagentBinding, key [2]string) (subagentBinding, bool) {
	s.logical.mu.Lock()
	defer s.logical.mu.Unlock()
	b, had := (*m)[key]
	delete(*m, key)
	return b, had
}

// subagentRoot is the conversation a public subagent id names on machine: nil for an ordinary session's subagent, a
// private_segment refusal for an id that names a physical segment.
func (s *Component) subagentRoot(ctx context.Context, st LogicalConversationStore, machine, parent string) (*db.LogicalConversation, error) {
	c, err := s.host.LogicalConversation(ctx, st, machine, parent)
	if err != nil || c == nil {
		return nil, err
	}
	if c.Deleted {
		return nil, db.ErrConversationDeleted
	}
	if c.SessionID != parent || s.RootMachine(c, machine, parent) != c.MachineID {
		return nil, s.host.Refusal(ctx, "private_segment")
	}
	return c, nil
}

// logicalCall answers a node call that names a logical conversation or one of its subagents; false leaves it to the
// device layer. A history reader's own calls, and the lookups and follows no node implements, name no subagent here.
func (s *Component) logicalCall(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	st, ok := s.host.Store().(LogicalConversationStore)
	if ok && ctx.Value(histguard.LogicalSourceKey{}) == nil && ctx.Value(histguard.SourceKey{}) == nil &&
		method != assistantwire.DeviceSessionGet && method != assistantwire.DeviceSessionFollow && method != assistantwire.DeviceSessionUnfollow {
		var p struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(raw, &p) == nil {
			if out, handled, err := s.SubagentCall(ctx, st, machine, method, p.SessionID, raw); handled {
				return out, true, err
			}
		}
	}
	return s.devices.LogicalCall(ctx, machine, method, raw)
}

// SubagentCall answers a node call that names a logical conversation's subagent from the segment that has it; false
// when id is not one. A subagent is only read: every other method is refused.
func (s *Component) SubagentCall(ctx context.Context, st LogicalConversationStore, machine, method, id string, raw json.RawMessage) (json.RawMessage, bool, error) {
	parent, agent, ok := splitSubagent(id)
	if !ok {
		return nil, false, nil
	}
	c, err := s.subagentRoot(ctx, st, machine, parent)
	if err != nil || c == nil {
		return nil, err != nil, err
	}
	var p map[string]any
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, true, err
	}
	segs := s.subagentSegments(c, agent)
	if len(segs) == 0 {
		return nil, true, s.host.Refusal(ctx, "unavailable")
	}
	key := [2]string{c.MachineID, c.SessionID + subagentSep + agent}
	switch method {
	case "session.unwatch":
		b, had := s.unbindSubagent(&s.logical.subagentWatches, key)
		if !had {
			b = subagentBinding{machine: segs[0].MachineID, session: segs[0].SessionID}
		}
		out, err := s.subagentPhysical(ctx, b, method, agent, p)
		if err != nil {
			return nil, true, err
		}
		return publicSubagentReply(out, key), true, nil
	case "session.items", "session.item", "session.image", "session.visualization", "session.watch",
		proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
	default:
		return nil, true, s.host.Refusal(ctx, "unavailable")
	}
	var first error
	for _, seg := range segs {
		b := subagentBinding{machine: seg.MachineID, session: seg.SessionID, params: bytes.Clone(raw)}
		out, err := s.subagentPhysical(ctx, b, method, agent, p)
		if err == nil {
			if method == "session.watch" {
				if prev, superseded := s.bindSubagent(&s.logical.subagentWatches, key, b); superseded {
					_, _ = s.subagentPhysical(ctx, prev, "session.unwatch", agent, nil)
				}
			}
			return publicSubagentReply(out, key), true, nil
		}
		if !subagentNotFound(err) {
			return nil, true, err
		}
		first = cmp.Or(first, err)
	}
	return nil, true, first
}

// publicSubagentReply names the public ids in a reply that names the physical ones.
func publicSubagentReply(raw json.RawMessage, key [2]string) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj["session_id"] == nil {
		return raw
	}
	out, err := histguard.RewriteSessionIdentity(obj, key[0], key[1])
	if err != nil {
		return raw
	}
	return out
}

func (d *logicalDevices) followSubagent(ctx context.Context, st LogicalConversationStore, machine, session, parent, agent string, on bool) error {
	s := d.s
	c, err := s.subagentRoot(ctx, st, machine, parent)
	if err != nil {
		return err
	}
	if c == nil {
		return d.Devices.Follow(ctx, machine, session, on)
	}
	segs := s.subagentSegments(c, agent)
	if len(segs) == 0 {
		return s.host.Refusal(ctx, "unavailable")
	}
	key := [2]string{c.MachineID, c.SessionID + subagentSep + agent}
	if !on {
		b, had := s.unbindSubagent(&s.logical.subagentFollows, key)
		if !had {
			b = subagentBinding{machine: segs[0].MachineID, session: segs[0].SessionID}
		}
		return d.Devices.Follow(ctx, b.machine, b.session+subagentSep+agent, false)
	}
	var first error
	for _, seg := range segs {
		b := subagentBinding{machine: seg.MachineID, session: seg.SessionID}
		err := d.Devices.Follow(ctx, b.machine, b.session+subagentSep+agent, true)
		if err == nil {
			if prev, superseded := s.bindSubagent(&s.logical.subagentFollows, key, b); superseded {
				_ = d.Devices.Follow(ctx, prev.machine, prev.session+subagentSep+agent, false)
			}
			return nil
		}
		if !subagentNotFound(err) {
			return err
		}
		first = cmp.Or(first, err)
	}
	return first
}

// subagentEvent forwards a physical subagent's event under its public id. The session its watch or follow is bound to
// speaks for the agent; without one, the newest visible segment that lists it.
func (s *Component) subagentEvent(st LogicalConversationStore, machine, event string, raw json.RawMessage, parent, agent string, p map[string]json.RawMessage) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := s.host.LogicalConversation(ctx, st, machine, parent)
	if err != nil {
		return false
	}
	if c == nil {
		return s.devices.NodeEvent(machine, event, raw)
	}
	from := func(m, session string) bool { return session == parent && s.devices.PhysicalSameMachine(m, machine) }
	segs := HistorySegments(c, false)
	at := slices.IndexFunc(segs, func(seg logwire.Segment) bool { return from(seg.MachineID, seg.SessionID) })
	if c.Deleted || at < 0 {
		return false
	}
	key := [2]string{c.MachineID, c.SessionID + subagentSep + agent}
	s.logical.mu.Lock()
	b, bound := s.logical.subagentWatches[key]
	if !bound {
		b, bound = s.logical.subagentFollows[key]
	}
	s.logical.mu.Unlock()
	if bound && !from(b.machine, b.session) {
		return false
	}
	if physical := s.PhysicalDevices(); !bound && physical != nil &&
		slices.ContainsFunc(segs[at+1:], func(seg logwire.Segment) bool { return listsSubagent(physical, seg, agent) }) {
		return false
	}
	projected, err := histguard.RewriteSessionIdentity(p, key[0], key[1])
	if err != nil {
		return false
	}
	if s.devices.NodeEvent(c.MachineID, event, projected) {
		s.host.Hub().Tell(devicewire.EventNode, devicewire.NodeEvent{MachineID: c.MachineID, Event: event, Params: projected})
	}
	return false
}

// rebindSubagents moves c's subagent watches and follows to its new active segment, as LogicalRebind does for the
// conversation's own. One the active segment does not have is dropped, so events go by the rows again.
func (s *Component) rebindSubagents(ctx context.Context, c *db.LogicalConversation, active logwire.Segment) {
	next := subagentBinding{machine: active.MachineID, session: active.SessionID}
	move := func(m *map[[2]string]subagentBinding, call func(b subagentBinding, agent string, on bool) error) {
		stale := map[[2]string]subagentBinding{}
		s.logical.mu.Lock()
		for key, b := range *m {
			if key[0] == c.MachineID && strings.HasPrefix(key[1], c.SessionID+subagentSep) && !b.same(next) {
				stale[key] = b
			}
		}
		s.logical.mu.Unlock()
		for key, old := range stale {
			agent := strings.TrimPrefix(key[1], c.SessionID+subagentSep)
			_ = call(old, agent, false)
			to := next
			to.params = old.params
			err := call(to, agent, true)
			releaseNew := false
			s.logical.mu.Lock()
			if cur, ok := (*m)[key]; ok && cur.same(old) { // else the client watched it again meanwhile
				if (*m)[key] = to; err != nil {
					delete(*m, key)
				}
			} else if err == nil && (!ok || !cur.same(to)) {
				releaseNew = true
			}
			s.logical.mu.Unlock()
			if releaseNew {
				_ = call(to, agent, false)
			}
		}
	}
	move(&s.logical.subagentWatches, func(b subagentBinding, agent string, on bool) error {
		method, p := "session.unwatch", map[string]any(nil)
		if on {
			method, p = "session.watch", histguard.RewriteWatchParams(b.params, "", "")
			delete(p, "history") // the subagent's own history on the new segment is not known yet
		}
		_, err := s.subagentPhysical(ctx, b, method, agent, p)
		return err
	})
	if physical := s.PhysicalDevices(); physical != nil {
		move(&s.logical.subagentFollows, func(b subagentBinding, agent string, on bool) error {
			return physical.Follow(ctx, b.machine, b.session+subagentSep+agent, on)
		})
	}
}
