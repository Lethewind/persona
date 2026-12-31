package tray

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// row is one row of an entry: a task, an Agent opened by hand, a plan waiting for Start or a message card waiting for
// Send (lib/assistant-entries.ts NeedsYouItem, RunningItem, FinishedItem).
type row struct {
	key     string
	task    *todo          // a task's to-do (its park card dropped when the card is homed elsewhere)
	session *proto.Session // an Agent's session
	status  string
	asks    []*proto.Interaction
	// countsOpen: the To-dos page counts the task open; activity: one of its Agents has background work.
	countsOpen, activity bool
	// rank and at order the row in its entry: its status's rank and its slot's anchor.
	rank int
	at   time.Time
	// steps are the waiting steps a Needs you row carries.
	steps []*row
	// fresh and ended: a Finished row nobody has opened since it finished, and when it finished (ms).
	fresh bool
	ended int64
	// firstAsk is when the row's first card was asked, for Needs you's order.
	firstAsk time.Time
	// createdAt is a plan's, for Needs you's order of plans.
	createdAt time.Time
}

// entries are a conversation's entries, each in its order (lib/assistant-entries.ts AssistantEntries).
type entries struct {
	needsYou, verify, running, shelved, parked, review, finished []*row
	// runningRoots is each running or shelved task's top-level In progress row, by to-do id.
	runningRoots map[wireids.TodoID]wireids.TodoID
	runningCount int
}

// waitsOnYou: task states that wait on the user, an asking Agent or a turn broken off on an error.
func waitsOnYou(status string) bool { return status == statusNeedsYou || status == statusInterrupted }

// withNeeds is a task's status when some of its Agents ask under another task (own: its status from its own Agents
// alone): it does not wait on the user for them.
func withNeeds(all, own string) string {
	if all == statusNeedsYou && own != statusNeedsYou {
		if own == statusNotStarted {
			return statusWorking
		}
		return own
	}
	return all
}

// entryStatus is a task's status, failed too when only its plan says the start failed (a hub from before #1077).
func (b *book) entryStatus(t *todo, plans map[string]assistantwire.TrayPlan) string {
	st := b.status(t)
	if st == statusNotStarted && startFailure(t, plans) {
		return statusFailed
	}
	return st
}

// openSupervisorNeedsUser says an open task's supervisor escalated to needs_user and its round is not dismissed.
func openSupervisorNeedsUser(t *todo) bool {
	return t.DoneAt.IsZero() && reviewState(t) == reviewNeedsUser && !decisionHidden(t)
}

// taskAwaitsDecision says the task waits for the owner's decision: an open task's ask, or its supervisor's
// needs_user; never a finished task (lib/assistant-entries.ts taskAwaitsDecision).
func taskAwaitsDecision(t *todo) bool {
	if !t.DoneAt.IsZero() {
		return false
	}
	ask := openAsk(t)
	review := reviewState(t)
	if review == reviewUserCheck {
		return ask != nil && (len(ask.Questions) > 0 || ask.Outcome == "decide" || ask.Outcome == "cannot")
	}
	return ask != nil || review == reviewNeedsUser
}

// underReview says the task waits for its supervisor's review with nothing of it running.
func underReview(t *todo, status string) bool {
	if heldForSupervisor(t) && atRest(status) {
		return true
	}
	return t.DoneAt.IsZero() && reviewState(t) == reviewPending && awaitsReview(t, status)
}

// unmetPrerequisites are the open to-dos blocking t (lib/assistant-entries.ts unmetPrerequisiteIds).
func unmetPrerequisites(t *todo, byID map[wireids.TodoID]*todo) []string {
	if closed(t) {
		return nil
	}
	strict := t.PrerequisiteBlockers != nil
	raw := t.PrerequisiteBlockers
	if !strict {
		raw = t.After
	}
	var ids []string
	seen := map[string]bool{}
	for _, r := range raw {
		id := strings.TrimSpace(r)
		if id == "" || seen[id] {
			continue
		}
		if dep := byID[wireids.TodoID(id)]; dep != nil {
			if closed(dep) {
				continue
			}
		} else if !strict {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

// notStartedTask says an In progress task row is one nobody started: listed, never counted
// (lib/assistant-entries.ts isNotStartedTask).
func notStartedTask(r *row, byID map[wireids.TodoID]*todo, plans map[string]assistantwire.TrayPlan) bool {
	t := byID[r.task.ID]
	if t == nil {
		t = r.task
	}
	if r.status != statusNotStarted || r.activity || closed(t) || (t.View == nil && agentTask(t)) {
		return false
	}
	if t.Kind == "concern" || t.ItemType == "concern" || (t.View != nil && t.View.Reason != assistantwire.TodoReasonRest) {
		return false
	}
	if t.Wait != nil || t.PrimaryWait != nil || t.ResultReport != nil || t.Check != nil ||
		(t.Supervision != nil && t.Supervision.Parked != nil) || reviewState(t) != "" {
		return false
	}
	if t.RepoGate != nil || t.PRStatus != nil || len(t.OtherPRs) > 0 {
		return false
	}
	for _, a := range t.Agents {
		if a.ReleasedAt.IsZero() && a.DismissedAt.IsZero() {
			return false
		}
	}
	return len(t.ActiveBlockers) == 0 && len(unmetPrerequisites(t, byID)) == 0 && (t.View != nil || !startInFlight(t, plans))
}

// internalPrerequisiteHandoff says the to-do's projected todo_handoff wait is a hold on an actual unmet prerequisite,
// not a supervisor's park or an unrelated hold (lib/assistant-entries.ts isInternalPrerequisiteHandoff).
func internalPrerequisiteHandoff(t *todo, byID map[wireids.TodoID]*todo) bool {
	if closed(t) || t.Wait == nil || t.Wait.Kind != assistantwire.TodoWaitKindTodoHandoff {
		return false
	}
	if sup := t.Supervision; sup != nil && (sup.State == reviewParked || sup.Parked != nil) {
		return false
	}
	if t.View != nil && t.View.Section == assistantwire.TodoListSectionCanWait {
		return false
	}
	if (t.PRStatus != nil && t.PRStatus.State == "open") || slices.ContainsFunc(t.OtherPRs, func(p assistantwire.TrayPR) bool { return p.State == "open" }) {
		return false
	}
	unmet := unmetPrerequisites(t, byID)
	if len(unmet) == 0 {
		return false
	}
	if target := strings.TrimSpace(string(t.Wait.HandoffTodoID)); target != "" {
		return slices.Contains(unmet, target)
	}
	return true
}

// parkedAncestor is the open ancestor of t (through part_of, cycle-safe) filed under Parked, "" for none; a closed
// ancestor ends the walk.
func parkedAncestor(t *todo, byID map[wireids.TodoID]*todo, parkedIDs map[wireids.TodoID]bool) wireids.TodoID {
	if len(parkedIDs) == 0 {
		return ""
	}
	seen := map[wireids.TodoID]bool{t.ID: true}
	parentID := wireids.TodoID(strings.TrimSpace(string(t.PartOf)))
	for parentID != "" && !seen[parentID] {
		seen[parentID] = true
		parent := byID[parentID]
		if parent == nil || closed(parent) {
			return ""
		}
		if parkedIDs[parent.ID] {
			return parent.ID
		}
		parentID = wireids.TodoID(strings.TrimSpace(string(parent.PartOf)))
	}
	return ""
}

// runsLive says something of the open task runs: an Agent works or waits between rounds, or background work runs.
func (b *book) runsLive(t *todo, status string) bool {
	return !closed(t) && (status == statusWorking || status == statusWaiting || b.taskBackgroundWork(t))
}

// visibleWaitingParent is the parent that carries a waiting step, "" when none: a visible parent carries its steps
// even when another conversation dispatched them.
func visibleWaitingParent(step *todo, slotIDs map[wireids.TodoID]bool, byID map[wireids.TodoID]*todo, open func(wireids.TodoID) bool) wireids.TodoID {
	id := step.PartOf
	if id == "" || id == step.ID || !slotIDs[id] || step.View == nil || step.View.Section != assistantwire.TodoListSectionNeedsYou ||
		strings.HasPrefix(string(step.ID), "todo_od_") {
		return ""
	}
	parent := byID[id]
	if parent == nil || parent.View == nil || parent.View.Steps == nil {
		return ""
	}
	if needs, _ := hubNeedsYou(parent, open); needs {
		return id
	}
	return ""
}

// byAsked orders cards oldest first, then by id.
func byAsked(a, b *proto.Interaction) int {
	if d := sign(byTime(a.CreatedAt, b.CreatedAt)); d != 0 {
		return d
	}
	return localeCompare(a.ID, b.ID)
}

// routing is where each pending card is homed: one task per card (lib/assistant-entries.ts taskRequestRouting).
type routing struct {
	b       *book
	listing map[agentKey][]wireids.TodoID
	asksOf  map[agentKey][]*proto.Interaction
	// askOrder is asksOf's keys in the order their first card came, as the web's Map keeps them.
	askOrder []agentKey
}

// request is one task's cards: its to-do (its park card dropped when homed elsewhere), its active Agents, those whose
// cards it homes (own), its linked park card, the cards routed to it, those not held by its supervisor, and its asks.
type request struct {
	todo                  *todo
	active, own           []assistantwire.TrayAgent
	linked                *proto.Interaction
	routed, ownAsks, asks []*proto.Interaction
}

func (b *book) taskRequestRouting(todos []*todo, conversation, conversationMachine string) *routing {
	r := &routing{b: b, listing: make(map[agentKey][]wireids.TodoID, len(todos))}
	for _, t := range todos {
		if !t.DoneAt.IsZero() {
			continue
		}
		linked := b.linkedParkInteraction(t)
		for _, a := range t.Agents {
			if !a.ReleasedAt.IsZero() && (linked == nil || string(a.MachineID) != linked.MachineID || string(a.SessionID) != linked.SessionID) {
				continue
			}
			k := agentKey{string(a.MachineID), string(a.SessionID)}
			if !slices.Contains(r.listing[k], t.ID) {
				r.listing[k] = append(r.listing[k], t.ID)
			}
		}
	}
	if len(b.sortedInteractions) == 0 {
		return r
	}
	r.asksOf = make(map[agentKey][]*proto.Interaction, len(b.sortedInteractions))
	hasConversationKey := conversationMachine != ""
	conversationKey := agentKey{conversationMachine, conversation}
	for _, ix := range b.sortedInteractions {
		home := b.homeKey(ix)
		origin := agentKey{ix.MachineID, ix.SessionID}
		key := home
		_, homeListed := r.listing[home]
		_, originListed := r.listing[origin]
		if hasConversationKey && home == conversationKey && origin != conversationKey && !homeListed && originListed {
			key = origin
		}
		if _, ok := r.asksOf[key]; !ok {
			r.askOrder = append(r.askOrder, key)
		}
		r.asksOf[key] = append(r.asksOf[key], ix)
	}
	return r
}

// homeOf is the task an Agent's cards are homed under: the task the hub ties its session to when it lists it, else
// the first that lists it; "" for none.
func (r *routing) homeOf(machine, session string) wireids.TodoID {
	ids := r.listing[agentKey{machine, session}]
	if s := r.b.session(machine, session); s != nil && s.Todo != nil && slices.Contains(ids, wireids.TodoID(s.Todo.ID)) {
		return wireids.TodoID(s.Todo.ID)
	}
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

func (r *routing) requestsFor(source *todo) request {
	t := source
	if candidate := r.b.linkedParkInteraction(source); candidate != nil {
		if home := r.homeOf(candidate.MachineID, candidate.SessionID); home != "" && home != source.ID {
			t = withoutParkInteraction(source)
		}
	}
	q := request{todo: t}
	if t.DoneAt.IsZero() {
		q.active = active(t)
	}
	for _, a := range q.active {
		if r.homeOf(string(a.MachineID), string(a.SessionID)) == t.ID {
			q.own = append(q.own, a)
		}
	}
	q.linked = r.b.linkedParkInteraction(t)
	if len(r.asksOf) > 0 {
		for _, a := range q.own {
			q.routed = append(q.routed, r.asksOf[agentKey{string(a.MachineID), string(a.SessionID)}]...)
		}
	}
	for _, ix := range q.routed {
		if !ix.Delegating {
			q.ownAsks = append(q.ownAsks, ix)
		}
	}
	q.asks = q.ownAsks
	if q.linked != nil && !slices.ContainsFunc(q.ownAsks, func(ix *proto.Interaction) bool { return ix.ID == q.linked.ID }) {
		q.asks = append(slices.Clone(q.ownAsks), q.linked)
		slices.SortStableFunc(q.asks, byAsked)
	}
	return q
}

// newest orders rows by rank, then the latest anchor first.
func newest(a, b *row) int {
	if a.rank != b.rank {
		return a.rank - b.rank
	}
	return sign(byTime(b.at, a.at))
}

// byAnchor orders rows the web keeps without a rank (Shelved, Parked): the latest anchor first.
func byAnchor(a, b *row) int { return sign(byTime(b.at, a.at)) }

// dockRow is an Agent opened by hand the main conversation lists: asking or working.
type dockRow struct {
	session *proto.Session
	state   string
}

// dockAgents are the Agents going on that no task stands for, in the main conversation only: asking first, then the
// newest in its state (lib/todos.ts dockAgents).
func (b *book) dockAgents(sessions []*proto.Session, todos []*todo, manual map[string]bool, taskAgents map[agentKey]bool, conversation, main string) []dockRow {
	if main == "" || conversation != main {
		return nil
	}
	if manual == nil || taskAgents == nil {
		taskAgents = map[agentKey]bool{}
		manual = map[string]bool{}
		for _, t := range todos {
			if t.Origin == "" {
				manual[string(t.ID)] = true
			} else if t.DoneAt.IsZero() {
				for _, a := range t.Agents {
					if a.ReleasedAt.IsZero() {
						taskAgents[agentKey{string(a.MachineID), string(a.SessionID)}] = true
					}
				}
			}
		}
	}
	var out []dockRow
	for _, shown := range b.foldRows(sessions) {
		s := shown.session
		if s.Assistant || (shown.state != stateNeedsYou && shown.state != stateWorking) {
			continue
		}
		if taskAgents[agentKey{s.MachineID, s.SessionID}] {
			continue
		}
		if s.Todo != nil && !manual[s.Todo.ID] {
			continue
		}
		out = append(out, dockRow{session: s, state: shown.state})
	}
	slices.SortStableFunc(out, func(a, c dockRow) int {
		if (a.state == stateNeedsYou) != (c.state == stateNeedsYou) {
			if a.state == stateNeedsYou {
				return -1
			}
			return 1
		}
		if d := sign(byTime(c.session.StateSince, a.session.StateSince)); d != 0 {
			return d
		}
		return localeCompare(sessionKey(a.session.MachineID, a.session.SessionID), sessionKey(c.session.MachineID, c.session.SessionID))
	})
	return out
}

// taskRootsByID assigns each task row across slices a and b to its highest ancestor among the rows, through ancestors
// the rows do not hold; the members of a part_of cycle stay their own, and a tail joins the first member it reaches
// (lib/parked-task-roots.ts trayTaskRoots).
func taskRootsByID(a, b []*row, byID map[wireids.TodoID]*todo) map[wireids.TodoID]wireids.TodoID {
	roots := make(map[wireids.TodoID]wireids.TodoID, len(a)+len(b))
	order := make([]wireids.TodoID, 0, len(a)+len(b))
	add := func(items []*row) {
		for _, it := range items {
			if it.task == nil {
				continue
			}
			if _, ok := roots[it.task.ID]; !ok {
				order = append(order, it.task.ID)
			}
			roots[it.task.ID] = it.task.ID
		}
	}
	add(a)
	add(b)
	if len(roots) < 2 {
		return roots
	}
	var fallback map[wireids.TodoID]wireids.TodoID
	collectFallback := func(items []*row) {
		for _, it := range items {
			if it.task != nil && byID[it.task.ID] == nil {
				if fallback == nil {
					fallback = map[wireids.TodoID]wireids.TodoID{}
				}
				fallback[it.task.ID] = wireids.TodoID(strings.TrimSpace(string(it.task.PartOf)))
			}
		}
	}
	collectFallback(a)
	collectFallback(b)
	parentOf := func(id wireids.TodoID) wireids.TodoID {
		if t := byID[id]; t != nil {
			return wireids.TodoID(strings.TrimSpace(string(t.PartOf)))
		}
		if fallback != nil {
			return fallback[id]
		}
		return ""
	}
	path := make([]wireids.TodoID, 0, 8)
	for _, id := range order {
		path = append(path[:0], id)
		root := id
		parent := parentOf(id)
		for parent != "" {
			if cycle := slices.Index(path, parent); cycle >= 0 {
				if cycle == 0 {
					root = id
				} else if i := slices.IndexFunc(path[cycle:], func(k wireids.TodoID) bool { _, ok := roots[k]; return ok }); i >= 0 {
					root = path[cycle+i]
				}
				break
			}
			path = append(path, parent)
			if _, ok := roots[parent]; ok {
				root = parent
			}
			parent = parentOf(parent)
		}
		roots[id] = root
	}
	return roots
}

// splitAnalysis sorts one conversation's entries (lib/assistant-entries.ts assistantEntries) with the round's
// shared list-wide analysis.
func (b *book) splitAnalysis(in *assistantwire.TrayInput, loc *time.Location, analysis *Analysis) entries {
	conversation, main := string(in.Conversation), string(in.Main)
	backgroundSupervisor := string(in.BackgroundSupervisor)
	now := ms(in.Now)
	conversationMachine := string(in.ConversationMachine)
	if conversationMachine == "" {
		conversationMachine = b.machineBySession[conversation]
	}
	isMain := main != "" && main == conversation
	excludeDirections := isMain && in.ExcludeDirectionTasks
	indexed := analysis.matches(in.Todos)
	var todos []*todo
	var byID map[wireids.TodoID]*todo
	if indexed {
		todos, byID = analysis.ptrs, analysis.byID
	} else {
		todos = make([]*todo, len(in.Todos))
		byID = make(map[wireids.TodoID]*todo, len(in.Todos))
		for i := range in.Todos {
			t := &in.Todos[i]
			todos[i] = t
			byID[t.ID] = t // the last of an id, as the web's Map keeps it
		}
	}
	superseded := analysis.superseded
	var asking, deciding, verify, open, shelved, parked, review, finished []*row
	idle := map[wireids.TodoID]bool{}
	folded := map[agentKey]bool{}
	slotSource := todos
	if indexed && analysis.canPruneAt(now) {
		if isMain || conversation == "" {
			slotSource = analysis.candidates
		} else {
			slotSource = analysis.byConv[conversation]
		}
	}
	slots := taskSlots(conversation, in.Cards, in.Feed, in.Plans, slotSource, byID, isMain)
	openOf := openByView(byID)
	// The hub counts a parent once: its waiting steps are its rows, even from another conversation.
	carried := map[wireids.TodoID]wireids.TodoID{}
	stepRows := map[wireids.TodoID][]*row{}
	var stepOrder []wireids.TodoID
	slotIDs := make(map[wireids.TodoID]bool, len(slots))
	for _, s := range slots {
		slotIDs[s.todo] = true
	}
	if indexed {
		for _, step := range analysis.waitingSteps {
			parent := step.PartOf
			if !slotIDs[parent] {
				continue
			}
			if _, ok := stepRows[parent]; !ok {
				stepRows[parent] = nil
				stepOrder = append(stepOrder, parent)
			}
			carried[step.ID] = parent
			if !slotIDs[step.ID] {
				slots = append(slots, &slot{id: "task:" + string(step.ID), todo: step.ID, at: step.CreatedAt, updated: step.UpdatedAt})
			}
		}
	} else {
		for _, step := range todos {
			parent := visibleWaitingParent(step, slotIDs, byID, openOf)
			if parent == "" {
				continue
			}
			if _, ok := stepRows[parent]; !ok {
				stepRows[parent] = nil
				stepOrder = append(stepOrder, parent)
			}
			carried[step.ID] = parent
			if !slotIDs[step.ID] {
				slots = append(slots, &slot{id: "task:" + string(step.ID), todo: step.ID, at: step.CreatedAt, updated: step.UpdatedAt})
			}
		}
	}
	slotTodos := make([]*todo, 0, len(slots))
	for _, s := range slots {
		if t := byID[s.todo]; s.todo != "" && t != nil {
			slotTodos = append(slotTodos, t)
		}
	}
	route := b.taskRequestRouting(slotTodos, conversation, conversationMachine)
	for _, card := range slots {
		source := byID[card.todo]
		if card.todo == "" || source == nil {
			continue // a plan task with no to-do yet is its plan's row; a to-do the hub no longer sends is finished
		}
		q := route.requestsFor(source)
		t := q.todo
		status := b.entryStatus(t, in.Plans)
		if len(q.own) < len(q.active) {
			status = withNeeds(status, b.status(withAgents(t, q.own)))
		}
		if status == statusNotStarted && t.DoneAt.IsZero() {
			var rolled string
			if indexed {
				rolled = b.activeSubtaskStatusOf(analysis.activeSubtasks[t.ID])
			} else {
				rolled = b.activeSubtaskStatus(t.ID, todos)
			}
			if rolled != "" {
				status = rolled
			}
		}
		// A decision held for the briefing stays in To-dos and the briefing; a live Agent card or
		// running work still keeps its conversation entry.
		d := heldDelivery(t)
		heldBriefing := heldForBriefing(t) && len(q.asks) == 0 && (d == nil || d.Unblock != "user")
		if heldBriefing && !b.runsLive(t, status) {
			for _, a := range q.active {
				folded[agentKey{string(a.MachineID), string(a.SessionID)}] = true
			}
			if q.linked != nil {
				folded[agentKey{q.linked.MachineID, q.linked.SessionID}] = true
			}
			continue
		}
		key := "task:" + string(t.ID)
		isSuperseded := superseded[t.ID] || supersededByView(t)
		tr, usedLast := b.triageDetail(t, now, loc, isSuperseded)
		if usedLast {
			b.noteUpdatedAtSensitive(t)
		}
		bkt := bucket(t, tr)
		if bkt == bucketShelved && status == statusWorking {
			bkt = bucketOpen // a parent's own time can be stale while a child works
		}
		countsOpen := bkt == bucketOpen
		supervised := t.Supervision != nil && t.Supervision.Supervisor != ""
		held := len(q.routed) > 0 && len(q.ownAsks) == 0
		supervisedInterrupted := status == statusInterrupted && supervised
		var waits bool
		if status == statusFailed {
			waits = bkt == bucketOpen && !supervised
		} else {
			waits = t.DoneAt.IsZero() && waitsOnYou(status) && !supervisedInterrupted && !held
		}
		decision := taskAwaitsDecision(t) && !heldBriefing
		deliveryApproval := d != nil && d.Unblock == "user"
		userCheck := t.DoneAt.IsZero() && reviewState(t) == reviewUserCheck
		supervisesHere := t.Supervision != nil && t.Supervision.Supervisor == conversation
		supervisedElsewhere := t.Supervision != nil && t.Supervision.Supervisor != "" && !supervisesHere
		ownsHere := isMain || supervisesHere || (!supervisedElsewhere && inConversation(t, conversation, false))
		quietOwnerAskHere := t.Quiet && ownsHere && (reviewState(t) == reviewUserCheck || openSupervisorNeedsUser(t))
		viewed := t
		if quietOwnerAskHere {
			c := *t
			c.Quiet = false
			viewed = &c
		}
		_, isCarried := carried[t.ID]
		hub, hubKnown := hubNeedsYou(viewed, func(id wireids.TodoID) bool { return isCarried && openOf(id) })
		if heldBriefing {
			hub, hubKnown = false, true
		}
		item := &row{key: key, task: t, status: status, asks: q.asks, countsOpen: countsOpen, rank: todoRank(t, status), at: card.at}
		if len(q.asks) > 0 {
			item.firstAsk = q.asks[0].CreatedAt
		}
		hiddenDecision := !deliveryApproval && status != statusNeedsYou && (decision || userCheck) && decisionHidden(t)
		reviewNow := reviewState(t)
		excludeDirection := excludeDirections && excludedFromMainTray(t, main)
		switch parent, isStep := carried[t.ID]; {
		case isStep:
			if len(q.asks) > 0 || (!hiddenDecision && (waits || decision || deliveryApproval || userCheck)) {
				stepRows[parent] = append(stepRows[parent], item)
			}
		case len(q.asks) > 0 && !closedForHistory(t):
			asking = append(asking, item)
		case (hubKnown && hub) || (!hubKnown && (waits || decision || deliveryApproval)):
			if !hiddenDecision {
				deciding = append(deciding, item)
			}
		case excludeDirection:
			// Display-only filter: hide tasks owned by resident directions from Main's non-Needs-you trays
			// while keeping their active Agents folded below so they never leak as standalone dock Agents.
		case userCheck && t.DecisionLater == nil:
			verify = append(verify, item)
		case t.ResultReport != nil && t.ResultReport.State != "delivered":
			open = append(open, item)
		case underReview(t, status):
			review = append(review, item)
		case reviewNow != reviewPending && !internalPrerequisiteHandoff(t, byID) && tr.section == sectionParked:
			parked = append(parked, item)
		case bkt == bucketOpen || reviewNow == reviewPending:
			item.activity = b.taskBackgroundWork(t)
			if bkt == bucketOpen && reviewNow != reviewPending && !item.activity && !b.runsLive(t, status) {
				idle[t.ID] = true
			}
			open = append(open, item)
		case bkt == bucketShelved:
			item.countsOpen = false
			shelved = append(shelved, item)
		default:
			// finished work the conversation handed out, for a day after it finished, seen or not (#10922)
			ended := finishedAt(t, tr)
			seenAt := ms(t.SeenAt)
			if (tr.section == sectionJustDone || tr.section == sectionDone) && status != statusFailed && t.Origin != "" && ended > 0 &&
				now-ended < justDone.Milliseconds() {
				item.ended = ended
				item.fresh = t.SeenAt.IsZero() || seenAt < ended
				finished = append(finished, item)
			}
			continue
		}
		for _, a := range q.active {
			folded[agentKey{string(a.MachineID), string(a.SessionID)}] = true
		}
		if q.linked != nil {
			folded[agentKey{q.linked.MachineID, q.linked.SessionID}] = true
		}
	}

	// A parked task's idle open subtasks wait with it: filed under Parked, where they fold under that ancestor.
	if len(parked) > 0 && len(idle) > 0 {
		parkedIDs := make(map[wireids.TodoID]bool, len(parked))
		for _, it := range parked {
			parkedIDs[it.task.ID] = true
		}
		var childrenOf map[wireids.TodoID][]*todo
		if indexed {
			childrenOf = analysis.openChildren
		} else {
			childrenOf = map[wireids.TodoID][]*todo{}
			for _, t := range todos {
				parent := wireids.TodoID(strings.TrimSpace(string(t.PartOf)))
				if parent == "" || closed(t) {
					continue
				}
				childrenOf[parent] = append(childrenOf[parent], t)
			}
		}
		live := map[wireids.TodoID]bool{}
		liveOf := func(t *todo) bool {
			known, ok := live[t.ID]
			if !ok {
				known = b.runsLive(t, b.status(t))
				live[t.ID] = known
			}
			return known
		}
		var subtreeRuns func(wireids.TodoID, map[wireids.TodoID]bool) bool
		subtreeRuns = func(id wireids.TodoID, seen map[wireids.TodoID]bool) bool {
			for _, child := range childrenOf[id] {
				if seen[child.ID] {
					continue
				}
				seen[child.ID] = true
				if liveOf(child) || subtreeRuns(child.ID, seen) {
					return true
				}
			}
			return false
		}
		for i := len(open) - 1; i >= 0; i-- {
			it := open[i]
			if it.task == nil || !idle[it.task.ID] {
				continue
			}
			if parkedAncestor(it.task, byID, parkedIDs) == "" || subtreeRuns(it.task.ID, map[wireids.TodoID]bool{it.task.ID: true}) {
				continue
			}
			open = slices.Delete(open, i, i+1)
			parked = append(parked, it)
		}
	}

	// A pending step needs its own row when its parent has no visible Needs you row.
	if len(stepOrder) > 0 {
		visible := map[wireids.TodoID]bool{}
		for _, it := range asking {
			visible[it.task.ID] = true
		}
		for _, it := range deciding {
			visible[it.task.ID] = true
		}
		for _, parent := range stepOrder {
			if visible[parent] {
				continue
			}
			for _, step := range stepRows[parent] {
				if len(step.asks) > 0 {
					asking = append(asking, step)
				} else {
					deciding = append(deciding, step)
				}
			}
		}
	}

	// Agents that belong to no task, the main conversation's only: asking ones wait on the user, working ones run.
	var agentsAsking, agentsRunning []*row
	var manualIDs map[string]bool
	var taskAgents map[agentKey]bool
	if indexed {
		manualIDs, taskAgents = analysis.manualIDs, analysis.taskAgents
	}
	for _, dock := range b.dockAgents(b.list, todos, manualIDs, taskAgents, conversation, main) {
		s := dock.session
		ak := agentKey{s.MachineID, s.SessionID}
		if folded[ak] || s.SessionID == backgroundSupervisor {
			continue
		}
		agentAsks := route.asksOf[ak]
		var userAsks []*proto.Interaction
		for _, ix := range agentAsks {
			if !ix.Delegating {
				userAsks = append(userAsks, ix)
			}
		}
		it := &row{key: "agent:" + sessionKey(s.MachineID, s.SessionID), session: s, asks: userAsks}
		if dock.state == stateNeedsYou && (len(agentAsks) == 0 || len(userAsks) > 0) {
			if len(userAsks) > 0 {
				it.firstAsk = userAsks[0].CreatedAt
			}
			agentsAsking = append(agentsAsking, it)
		} else {
			agentsRunning = append(agentsRunning, it)
		}
	}
	if isMain && backgroundSupervisor != "" && backgroundSupervisor != conversation {
		for _, ak := range route.askOrder {
			if folded[ak] {
				continue
			}
			var asks []*proto.Interaction
			for _, ix := range route.asksOf[ak] {
				if !ix.Delegating && ix.SessionID == backgroundSupervisor && (agentKey{ix.MachineID, ix.SessionID}) == ak {
					asks = append(asks, ix)
				}
			}
			if len(asks) > 0 {
				agentsAsking = append(agentsAsking, &row{key: "agent:" + sessionKey(ak.machine, ak.session), asks: asks, firstAsk: asks[0].CreatedAt})
			}
		}
	}

	var plansWaiting []*row
	if len(in.Plans) > 0 {
		var ids []string
		for id, p := range in.Plans {
			if ((isMain && p.Space != "health") || p.Conversation == conversation) && p.State == "open" {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		for _, id := range ids {
			p := in.Plans[id]
			plansWaiting = append(plansWaiting, &row{key: "plan:" + string(p.ID), createdAt: p.CreatedAt})
		}
		slices.SortStableFunc(plansWaiting, func(a, c *row) int {
			if d := sign(byTime(a.createdAt, c.createdAt)); d != 0 {
				return d
			}
			return localeCompare(a.key, c.key)
		})
	}
	var messages []*row
	for i := range in.Feed {
		if messageWaits(&in.Feed[i]) {
			messages = append(messages, &row{key: "message:" + in.Feed[i].ID})
		}
	}

	askingAll := append(slices.Clone(asking), agentsAsking...)
	slices.SortStableFunc(askingAll, func(a, c *row) int { return sign(byTime(a.firstAsk, c.firstAsk)) })
	slices.SortStableFunc(deciding, newest)
	var needsYou []*row
	for _, it := range slices.Concat(askingAll, plansWaiting, deciding, messages) {
		if it.task != nil {
			if steps, ok := stepRows[it.task.ID]; ok {
				it.steps = steps
				d := heldDelivery(it.task)
				if !(len(steps) > 0 || len(it.asks) > 0 || taskAwaitsDecision(it.task) && !heldForBriefing(it.task) || (d != nil && d.Unblock == "user") || waitsOnYou(it.status)) {
					continue
				}
			}
		}
		needsYou = append(needsYou, it)
	}

	slices.SortStableFunc(open, newest)
	running := append(open, agentsRunning...)
	slices.SortStableFunc(shelved, byAnchor)
	runningRoots := taskRootsByID(running, shelved, byID)
	counted := map[wireids.TodoID]bool{}
	for _, it := range running {
		if it.task != nil && it.countsOpen && !notStartedTask(it, byID, in.Plans) {
			root, ok := runningRoots[it.task.ID]
			if !ok {
				root = it.task.ID
			}
			counted[root] = true
		}
	}
	slices.SortStableFunc(verify, newest)
	slices.SortStableFunc(parked, byAnchor)
	slices.SortStableFunc(review, newest)
	sort.SliceStable(finished, func(i, j int) bool {
		if finished[i].ended != finished[j].ended {
			return finished[i].ended > finished[j].ended
		}
		return finished[i].task.ID < finished[j].task.ID
	})
	return entries{needsYou: needsYou, verify: verify, running: running, shelved: shelved, parked: parked, review: review,
		finished: finished, runningRoots: runningRoots, runningCount: len(counted) + len(agentsRunning)}
}
