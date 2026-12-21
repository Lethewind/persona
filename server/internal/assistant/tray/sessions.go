package tray

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The session states the web reads (its AgentState): needs_you, working, unread, idle, offline and unknown.
const (
	stateNeedsYou = "needs_you"
	stateWorking  = "working"
	stateUnread   = "unread"
	stateIdle     = "idle"
	stateOffline  = "offline"
	stateUnknown  = "unknown"
)

// usageLimitGrace is how long after its reset a usage limit still holds a stopped agent (lib/usage-limit.ts GRACE_MS).
const usageLimitGrace = 10 * time.Minute

// sessionKey is a session's key, machine/session (the web's agentKey).
func sessionKey(machine, session string) string { return machine + "/" + session }

// agentKey is a zero-allocation map key for a (machine, session) pair.
type agentKey struct {
	machine string
	session string
}

// book is what one sort reads sessions and pending cards from: the web's SessionLookup with its interaction index
// (makeSessionLookup, withInteractionLookup), and whether the hub folds side sessions.
type book struct {
	now                time.Time
	sideFold           bool
	list               []*proto.Session // the sessions, in the order the caller gave them
	sessions           map[agentKey]*proto.Session
	machineBySession   map[string]string
	interactions       []proto.Interaction
	sortedInteractions []*proto.Interaction
	byID               map[string]*proto.Interaction
	runs               map[agentKey][]*proto.Interaction
	trackUpdatedAt     bool
	updatedAtSensitive map[agentKey]bool
}

func newBook(sessions []*proto.Session, interactions []proto.Interaction, now time.Time, sideFold bool) *book {
	b := &book{
		now:              now,
		sideFold:         sideFold,
		list:             sessions,
		sessions:         make(map[agentKey]*proto.Session, len(sessions)),
		machineBySession: make(map[string]string, len(sessions)),
		interactions:     interactions,
	}
	if len(interactions) > 0 {
		b.byID = make(map[string]*proto.Interaction, len(interactions))
		b.runs = make(map[agentKey][]*proto.Interaction, len(interactions))
		b.sortedInteractions = make([]*proto.Interaction, len(interactions))
	}
	for _, s := range sessions {
		b.sessions[agentKey{s.MachineID, s.SessionID}] = s
		if _, seen := b.machineBySession[s.SessionID]; !seen {
			b.machineBySession[s.SessionID] = s.MachineID
		}
	}
	for i := range interactions {
		ix := &interactions[i]
		b.sortedInteractions[i] = ix
		if _, seen := b.byID[ix.ID]; !seen {
			b.byID[ix.ID] = ix
		}
		if ix.MirrorOf != "" {
			continue
		}
		origin := agentKey{ix.MachineID, ix.SessionID}
		home := b.homeKey(ix)
		b.runs[origin] = append(b.runs[origin], ix)
		if home != origin {
			b.runs[home] = append(b.runs[home], ix)
		}
	}
	if len(b.sortedInteractions) > 1 {
		slices.SortStableFunc(b.sortedInteractions, byAsked)
	}
	return b
}

// noteUpdatedAtSensitive marks a to-do's unreleased Agents as sensitive to Session.UpdatedAt changes
// during the current round.
func (b *book) noteUpdatedAtSensitive(t *todo) {
	if !b.trackUpdatedAt || len(t.Agents) == 0 {
		return
	}
	for _, a := range t.Agents {
		if !a.ReleasedAt.IsZero() {
			continue
		}
		if b.updatedAtSensitive == nil {
			b.updatedAtSensitive = map[agentKey]bool{}
		}
		b.updatedAtSensitive[agentKey{string(a.MachineID), string(a.SessionID)}] = true
	}
}

// session is the session machine/session, nil when the list does not hold it.
func (b *book) session(machine, session string) *proto.Session {
	return b.sessions[agentKey{machine, session}]
}

// pendingCards are a run's own pending cards and the ones folded under it.
func (b *book) pendingCards(machine, session string) []*proto.Interaction {
	if len(b.runs) == 0 {
		return nil
	}
	return b.runs[agentKey{machine, session}]
}

// hierarchy is s's hierarchy, never nil.
func hierarchy(s *proto.Session) *proto.SessionHierarchy {
	if s.Hierarchy == nil {
		return &proto.SessionHierarchy{}
	}
	return s.Hierarchy
}

// foldsUnder is the listed row a folded row (a session or a card) folds under: a side under its topmost parent only
// while the hub folds sides; without it a row folded through a side folds under that side (lib/side-fold.ts).
func (b *book) foldsUnder(foldedUnder, foldedAs, foldedSide string) string {
	if foldedAs == "side" {
		if b.sideFold {
			return foldedUnder
		}
		return ""
	}
	if foldedSide != "" && !b.sideFold {
		return foldedSide
	}
	return foldedUnder
}

// homeKey is the key of the session a card belongs to in lists and counts: the parent a child's card folds under
// (across machines too), else its own (lib/folded-rows.ts homeKey).
func (b *book) homeKey(ix *proto.Interaction) agentKey {
	under := b.foldsUnder(ix.FoldedUnder, ix.FoldedAs, ix.FoldedSide)
	machine := ix.MachineID
	if under != "" && under == ix.FoldedUnder && ix.FoldedUnderMachineID != "" {
		machine = ix.FoldedUnderMachineID
	}
	if under == "" {
		under = ix.SessionID
	}
	return agentKey{machine, under}
}

// hostState is a session's state from an old hub that sent only its status (lib/legacy-agent-view.ts hostState).
func hostState(s *proto.Session) string {
	if s.State != "" {
		return s.State
	}
	switch s.Status {
	case "blocked":
		return stateNeedsYou
	case "done":
		return stateUnread
	case "working", "idle", "offline":
		return s.Status
	}
	return stateUnknown
}

// inferredActivity is the activity of a session the hub sent with neither a view nor a state (inferAgentView, read
// as activityOf reads a view).
func inferredActivity(s *proto.Session) string {
	state := hostState(s)
	if s.PendingInteractions > 0 || state == stateNeedsYou {
		return stateNeedsYou
	}
	switch {
	case state == stateWorking:
		return stateWorking
	case state != stateIdle && state != stateUnread && state != stateOffline && s.Status == "interrupted":
		return stateIdle // an error phase
	case s.StartError != "" || s.StartErrorCode != "":
		return stateIdle
	case s.TurnError != "" && s.TurnErrorKind != "stopped":
		return stateIdle
	case state == stateUnread:
		return stateUnread
	case state == stateIdle:
		return stateIdle
	case state == stateOffline:
		return stateOffline
	}
	return stateUnknown
}

// activity is a session's state in the web's older vocabulary (lib/format.ts activityOf): its state when the hub sent
// no view, else what its view says.
func activity(s *proto.Session) string {
	v := hierarchy(s).View
	if v == nil {
		if s.State != "" {
			return s.State
		}
		return inferredActivity(s)
	}
	if !slices.Contains(agentviewwire.AgentPhases, v.Phase) {
		return stateUnknown
	}
	if v.Phase == agentviewwire.AgentPhaseWorking || v.Phase == agentviewwire.AgentPhaseNeedsYou {
		return string(v.Phase)
	}
	if r := v.Reason; r != nil {
		switch {
		case r.Kind == agentviewwire.AgentReasonUnseen || (r.Kind == agentviewwire.AgentReasonAsks && r.Unseen):
			return stateUnread
		case r.Kind == agentviewwire.AgentReasonNotRunning:
			return stateOffline
		case r.Kind == agentviewwire.AgentReasonHostUnknown:
			return stateUnknown
		}
	}
	return stateIdle
}

// sideRollup is a parent's side sessions: how many work, need the user or are unread.
type sideRollup struct{ sides, working, needsYou, unread int }

// hubSides is the side rollup the hub sent on a parent's row, nil without side folding or a side.
func (b *book) hubSides(s *proto.Session) *sideRollup {
	c := hierarchy(s).Children
	if !b.sideFold || c == nil || c.Sides == 0 {
		return nil
	}
	return &sideRollup{sides: c.Sides, working: c.SidesWorking, needsYou: c.SidesNeedsYou, unread: c.SidesUnread}
}

// foldedStateWith is the state a parent shows and is counted under (lib/side-fold.ts foldedStateWith): it needs you
// if it or a folded row does; else it works if a folded row works, unless its own reply is unread or awaits the
// user's; else it is unread if it or a side is and it does not work itself; else its own. local is the rollup of the
// side rows the caller holds, which stands in for the hub's.
func (b *book) foldedStateWith(s *proto.Session, local *sideRollup) string {
	own := activity(s)
	h := hierarchy(s)
	if h.View != nil {
		return own
	}
	hub := b.hubSides(s)
	if !b.sideFold {
		local = nil
	}
	var needs, working int
	if c := h.Children; c != nil {
		needs, working = c.NeedsYou, c.Working
	}
	if local != nil {
		if hub != nil {
			needs, working = needs-hub.needsYou, working-hub.working
		}
		needs, working = needs+local.needsYou, working+local.working
	}
	if own == stateNeedsYou || needs > 0 {
		return stateNeedsYou
	}
	if working > 0 && own != stateUnread && !(own == stateIdle && s.AwaitsReply) {
		return stateWorking
	}
	sides := hub
	if local != nil {
		sides = local
	}
	if own == stateUnread || (own != stateWorking && sides != nil && sides.unread > 0) {
		return stateUnread
	}
	return own
}

// foldedState is a session's state with its folded children's (lib/child-sessions.ts foldedState).
func (b *book) foldedState(s *proto.Session) string { return b.foldedStateWith(s, nil) }

// shownRow is a row of a list as the web shows and counts it (lib/folded-rows.ts foldRows): nil for a subagent row or
// a row folded under one the list holds, else the row's state with its children's.
type shownRow struct {
	session *proto.Session
	state   string
}

// foldRows is the list without its subagents and folded children, each parent in its folded state.
func (b *book) foldRows(rows []*proto.Session) []shownRow {
	listed := make(map[agentKey]bool, len(rows))
	for _, s := range rows {
		listed[agentKey{s.MachineID, s.SessionID}] = true
	}
	foldsIn := func(s *proto.Session) (agentKey, bool) {
		h := hierarchy(s)
		under := b.foldsUnder(h.FoldedUnder, h.FoldedAs, h.FoldedSide)
		if under == "" {
			return agentKey{}, false
		}
		machine := s.MachineID
		if under == h.FoldedUnder && h.FoldedUnderMachineID != "" {
			machine = h.FoldedUnderMachineID
		}
		key := agentKey{machine, under}
		return key, listed[key]
	}
	var sides map[agentKey]*sideRollup
	for _, s := range rows {
		h := hierarchy(s)
		if !(b.sideFold && h.FoldedAs == "side" && h.FoldedUnder != "") {
			continue
		}
		key, in := foldsIn(s)
		if !in {
			continue
		}
		if sides == nil {
			sides = map[agentKey]*sideRollup{}
		}
		r := sides[key]
		if r == nil {
			r = &sideRollup{}
			sides[key] = r
		}
		r.sides++
		switch activity(s) {
		case stateWorking:
			r.working++
		case stateNeedsYou:
			r.needsYou++
		case stateUnread:
			r.unread++
		}
	}
	out := make([]shownRow, 0, len(rows))
	for _, s := range rows {
		h := hierarchy(s)
		counted := h.View != nil && h.View.Counted
		if _, in := foldsIn(s); !counted && (s.IsSubagent || in) {
			continue
		}
		state := activity(s)
		if h.View == nil && h.Children != nil {
			var mine *sideRollup
			if h.Children.Sides > 0 && sides != nil {
				mine = sides[agentKey{s.MachineID, s.SessionID}]
			}
			state = b.foldedStateWith(s, mine)
		}
		out = append(out, shownRow{session: s, state: state})
	}
	return out
}

// agentWaits says an agent ended its turn yet something brings it back (lib/todos.ts agentWaits): only its background
// work runs, or the hub waits out another agent, an external event or a moment's model failure for it.
func agentWaits(s *proto.Session) bool {
	st := activity(s)
	if st == stateWorking {
		return s.BackgroundWorking
	}
	w := s.Work
	return st != stateNeedsYou && st != stateUnread && w != nil && w.Phase == "blocked" &&
		(w.On == "agent" || w.On == "external" || w.On == "transient")
}

// stoppedForLimit says a session stopped the way a usage-limited turn does (lib/usage-limit.ts stopped).
func stoppedForLimit(s *proto.Session) bool {
	if s.State == stateUnread || s.State == stateIdle {
		return true
	}
	if s.State != "" {
		return false
	}
	return !(s.Status == "working" || s.Status == "offline" || s.Status == "blocked" || s.PendingInteractions > 0)
}

// usageLimitAgent says the agent stopped on a usage limit that has not reset yet, or reset less than the grace ago
// (lib/usage-limit.ts usageLimitAgent).
func (b *book) usageLimitAgent(s *proto.Session) bool {
	if s == nil || s.TurnError == "" || s.TurnErrorKind != "usage_limit" || !stoppedForLimit(s) {
		return false
	}
	var reset time.Time
	if s.TurnErrorResetsAt != nil && !s.TurnErrorResetsAt.IsZero() {
		reset = *s.TurnErrorResetsAt
	} else if s.Work != nil {
		reset = s.Work.ResetsAt
	}
	if reset.IsZero() {
		return true
	}
	return ms(b.now) <= ms(reset.Add(usageLimitGrace))
}

// interruptedAgent says the agent stopped on a model error, cut off rather than finished (lib/todos.ts
// interruptedAgent).
func (b *book) interruptedAgent(s *proto.Session) bool {
	if s == nil || s.TurnError == "" || (s.Work != nil && s.Work.Deferred) || b.usageLimitAgent(s) {
		return false
	}
	st := activity(s)
	return st == stateUnread || st == stateIdle
}

// unrecoverableError says a turn error is the sealed-compaction one no Continue can help (lib/api-errors.ts).
func unrecoverableError(text string) bool {
	s := strings.ToLower(text)
	return strings.Contains(s, "compacted natively") && strings.Contains(s, "compaction is sealed") &&
		strings.Contains(s, "to that account")
}

// hasBackgroundWork says a session has live background work (lib/background-work.ts backgroundWork is not undefined):
// commands, subagents (its working children among them) or workflows, or the hub's background_working.
func hasBackgroundWork(s *proto.Session) bool {
	if s == nil {
		return false
	}
	if s.BackgroundWorking {
		return true
	}
	if c := hierarchy(s).Children; c != nil && c.Working > 0 {
		return true
	}
	for _, w := range s.Workflows {
		if w.Running {
			return true
		}
	}
	if s.Workflows == nil {
		for t := range s.BlockingBackground() {
			if t.Kind == "workflow" {
				return true
			}
		}
	}
	for _, a := range s.Subagents {
		if a.Running {
			return true
		}
	}
	if s.Subagents == nil {
		for t := range s.BlockingBackground() {
			if t.Kind == "agent" {
				return true
			}
		}
	}
	for t := range s.BlockingBackground() {
		if t.Kind != "workflow" && t.Kind != "agent" {
			return true
		}
	}
	return false
}
