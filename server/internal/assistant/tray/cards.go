package tray

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// slot is one task row's place in a conversation (lib/task-cards.ts TaskCardMetadata, the fields the tray reads): its
// id, its to-do (none for a plan task not started yet), its plan, the moment it is anchored at and its last update.
type slot struct {
	id      string
	todo    wireids.TodoID
	plan    assistantwire.TrayPlanID
	at      time.Time
	updated time.Time
}

// feedBody is what the tray reads of a feed item's body.
type feedBody struct {
	Verdict     string `json:"verdict"`
	SentAt      string `json:"sent_at"`
	FiledAt     string `json:"filed_at"`
	DismissedAt string `json:"dismissed_at"`
}

func bodyOf(it *assistantwire.FeedItem) feedBody {
	var b feedBody
	if len(it.Body) > 0 {
		_ = json.Unmarshal(it.Body, &b) // a body that is not an object reads as an empty one, as the web reads it
	}
	return b
}

// messageWaits says a message card still waits for Send: not sent, filed or dismissed (Later stays on the device).
func messageWaits(it *assistantwire.FeedItem) bool {
	if it.Kind != "message" {
		return false
	}
	b := bodyOf(it)
	return b.SentAt == "" && b.FiledAt == "" && b.DismissedAt == ""
}

// VisitTodoConversations calls yield once for each distinct non-empty conversation ID that holds t in its tray:
// its origin, its current supervisor (in any state, #28499), its resolved effective_direction_id, and its explicit
// direction_id.
func VisitTodoConversations(t *assistantwire.TrayTodo, yield func(wireids.ConversationID)) {
	var seen [4]wireids.ConversationID
	n := 0
	emit := func(id wireids.ConversationID) {
		if id == "" {
			return
		}
		for i := range n {
			if seen[i] == id {
				return
			}
		}
		seen[n] = id
		n++
		yield(id)
	}
	emit(wireids.ConversationID(t.Origin))
	if t.Supervision != nil {
		emit(wireids.ConversationID(t.Supervision.Supervisor))
	}
	emit(t.EffectiveDirectionID)
	emit(t.DirectionID)
}

// HasTodoConversation reports whether t belongs to at least one conversation tray.
func HasTodoConversation(t *assistantwire.TrayTodo) bool {
	return t.Origin != "" ||
		(t.Supervision != nil && t.Supervision.Supervisor != "") ||
		t.EffectiveDirectionID != "" ||
		t.DirectionID != ""
}

// todoDirection returns t's owning direction conversation ID: effective_direction_id first, then explicit direction_id.
func todoDirection(t *todo) wireids.ConversationID {
	if id := wireids.ConversationID(strings.TrimSpace(string(t.EffectiveDirectionID))); id != "" {
		return id
	}
	return wireids.ConversationID(strings.TrimSpace(string(t.DirectionID)))
}

// excludedFromMainTray reports whether t belongs to another (non-main) direction and should be omitted from
// the main conversation's non-Needs-you task trays when ExcludeDirectionTasks is enabled.
func excludedFromMainTray(t *todo, main string) bool {
	dir := todoDirection(t)
	return dir != "" && string(dir) != main
}

// inConversation says a task belongs in this conversation's tray: its origin, a task it currently supervises in
// any state (a handed-over task is the supervisor's responsibility while it runs, #28499), or its direction
// (effective_direction_id / direction_id); the main conversation has every task (lib/task-cards.ts taskInConversation).
func inConversation(t *todo, conversation string, everyTodo bool) bool {
	if everyTodo {
		return true
	}
	if conversation == "" {
		return false
	}
	target := wireids.ConversationID(conversation)
	matched := false
	VisitTodoConversations(t, func(id wireids.ConversationID) {
		if id == target {
			matched = true
		}
	})
	return matched
}

// startFailure says the to-do's start failed, by its own start_error or, from a hub before #1077, its plan's.
func startFailure(t *todo, plans map[string]assistantwire.TrayPlan) bool {
	if t.StartError != "" {
		return true
	}
	if !t.DoneAt.IsZero() || cancelled(t) || len(t.Agents) > 0 || t.PlanID == "" {
		return false
	}
	p, ok := plans[string(t.PlanID)]
	if !ok {
		return false
	}
	for _, task := range p.Tasks {
		if task.TodoID == t.ID {
			return task.Error != ""
		}
	}
	return false
}

// startInFlight says an Agent is being started for a to-do with none up yet: a plan made it, or a plan not dismissed
// holds it, and that start has not failed (lib/feed.ts startInFlight).
func startInFlight(t *todo, plans map[string]assistantwire.TrayPlan) bool {
	if !t.DoneAt.IsZero() || startFailure(t, plans) {
		return false
	}
	if t.PlanID != "" {
		return true
	}
	if len(plans) == 0 {
		return false
	}
	for _, p := range plans { // in any order: one plan that holds it is enough
		if p.State == "dismissed" {
			continue
		}
		for _, task := range p.Tasks {
			if task.TodoID == t.ID && task.Error == "" {
				return true
			}
		}
	}
	return false
}

// later says a is after b, false when either time is none (the web compares Date.parse values, NaN for none).
func later(a, b time.Time) bool { return !a.IsZero() && !b.IsZero() && ms(a) > ms(b) }

// taskSlots are the conversation's task rows: one per plan task, task card and task feed item, and one per to-do the
// conversation holds (everyTodo: every to-do, the main conversation's) that none of those binds, each to-do in its
// current plan's row only, by their anchor time (lib/task-cards.ts taskCardSlots).
func taskSlots(conversation string, metadata []assistantwire.TaskCard, feed []assistantwire.FeedItem,
	plans map[string]assistantwire.TrayPlan, todos []*todo, byID map[wireids.TodoID]*todo, everyTodo bool) []*slot {
	// plans has every conversation's plans in a live round: pick this one's before sorting.
	var planIDs []string
	for id, p := range plans {
		if p.Conversation == conversation {
			planIDs = append(planIDs, id)
		}
	}
	if len(planIDs) == 0 && len(metadata) == 0 && len(feed) == 0 {
		seen := make(map[wireids.TodoID]struct{}, len(todos))
		out := make([]*slot, 0, len(todos))
		for _, t := range todos {
			if !inConversation(t, conversation, everyTodo) {
				continue
			}
			if _, ok := seen[t.ID]; ok {
				continue
			}
			seen[t.ID] = struct{}{}
			out = append(out, &slot{id: "task:" + string(t.ID), todo: t.ID, plan: t.PlanID, at: t.CreatedAt, updated: t.UpdatedAt})
		}
		sort.SliceStable(out, func(i, j int) bool { return slotBefore(out[i], out[j]) })
		return out
	}
	slots := make(map[string]*slot, len(todos)+len(metadata))
	order := make([]string, 0, len(todos)+len(metadata)) // insertion order, which the web's Map keeps
	put := func(s *slot) {
		if _, ok := slots[s.id]; !ok {
			order = append(order, s.id)
		}
		slots[s.id] = s
	}
	linked := map[wireids.TodoID]string{}
	var linkOrder []wireids.TodoID
	authoritative := map[string]bool{}
	for _, c := range metadata {
		authoritative[c.ID] = true
	}
	prefer := func(candidate, previous *slot) bool {
		if t := byID[candidate.todo]; candidate.todo != "" && t != nil && t.PlanID != "" {
			cur, prev := candidate.plan == t.PlanID, previous.plan == t.PlanID
			if cur != prev {
				return cur
			}
		}
		return later(candidate.updated, previous.updated)
	}
	bind := func(todoID wireids.TodoID, id string) {
		previous, ok := linked[todoID]
		if !ok {
			linkOrder = append(linkOrder, todoID)
		}
		if !ok || prefer(slots[id], slots[previous]) {
			linked[todoID] = id
		}
	}
	slices.Sort(planIDs)
	for _, pid := range planIDs {
		p := plans[pid]
		at := p.CreatedAt
		if at.IsZero() {
			for i := range feed {
				if feed[i].Kind == "plan" && feed[i].Ref == string(p.ID) {
					at = feed[i].At
					break
				}
			}
		}
		for index, task := range p.Tasks {
			id := fmt.Sprintf("plan:%s:%d", p.ID, index)
			put(&slot{id: id, plan: p.ID, todo: task.TodoID, at: at, updated: at})
			if task.TodoID != "" {
				bind(task.TodoID, id)
			}
		}
	}
	for _, c := range metadata {
		s := &slot{}
		if old := slots[c.ID]; old != nil {
			*s = *old
		}
		s.id, s.at, s.updated = c.ID, c.At, c.UpdatedAt
		if c.TodoID != "" {
			s.todo = wireids.TodoID(c.TodoID)
		}
		if c.PlanID != "" {
			s.plan = assistantwire.TrayPlanID(c.PlanID)
		}
		put(s)
		if c.TodoID != "" {
			bind(wireids.TodoID(c.TodoID), c.ID)
		}
	}
	for i := range feed {
		it := &feed[i]
		if (it.Kind != "task" && it.Kind != "receipt" && it.Kind != "review" && it.Kind != "report") || it.Ref == "" {
			continue
		}
		ref := wireids.TodoID(it.Ref)
		id, ok := linked[ref]
		if !ok {
			id = "task:" + it.Ref
		}
		old := slots[id]
		t := byID[ref]
		s := &slot{id: id, todo: ref, updated: it.At}
		if t != nil {
			s.plan = t.PlanID
		}
		if old != nil {
			*s = *old
		}
		switch {
		case old != nil && !old.at.IsZero():
			s.at = old.at
		case t != nil && !t.CreatedAt.IsZero():
			s.at = t.CreatedAt
		default:
			s.at = it.At
		}
		if !(old != nil && (later(old.updated, it.At) || (authoritative[id] && old.updated.Equal(it.At)))) {
			s.updated = it.At
		}
		put(s)
	}
	for _, t := range todos {
		if _, ok := linked[t.ID]; ok || !inConversation(t, conversation, everyTodo) {
			continue
		}
		id := "task:" + string(t.ID)
		if slots[id] == nil {
			put(&slot{id: id, todo: t.ID, plan: t.PlanID, at: t.CreatedAt, updated: t.UpdatedAt})
		}
	}
	for _, todoID := range linkOrder {
		if id := linked[todoID]; id != "task:"+string(todoID) {
			delete(slots, "task:"+string(todoID))
		}
	}
	selected := map[wireids.TodoID]*slot{}
	var out []*slot
	for _, id := range order {
		s := slots[id]
		if s == nil {
			continue
		}
		out = append(out, s)
		if s.todo == "" {
			continue
		}
		if prev := selected[s.todo]; prev == nil || prefer(s, prev) {
			selected[s.todo] = s
		}
	}
	out = slices.DeleteFunc(out, func(s *slot) bool { return s.todo != "" && selected[s.todo] != s })
	sort.SliceStable(out, func(i, j int) bool { return slotBefore(out[i], out[j]) })
	return out
}

// slotBefore is the slots' order: the earlier anchor first, then by id; a slot with no anchor is ordered by id alone,
// as the web's NaN difference falls through to its id comparison.
func slotBefore(a, b *slot) bool {
	if !a.at.IsZero() && !b.at.IsZero() {
		if d := ms(a.at) - ms(b.at); d != 0 {
			return d < 0
		}
	}
	return localeCompare(a.id, b.id) < 0
}

// cardBucket is where a task row stands (lib/task-cards.ts cardBucket): its to-do's bucket, closed for a to-do the
// hub no longer sends, start for a plan task whose plan waits for Start.
func (b *book) cardBucket(s *slot, t *todo, plans map[string]assistantwire.TrayPlan, now int64, loc *time.Location, superseded bool) string {
	if s.todo != "" {
		if t == nil {
			return bucketClosed
		}
		return bucket(t, b.triage(t, now, loc, superseded))
	}
	if p, ok := plans[string(s.plan)]; ok && s.plan != "" && p.State == "open" {
		return bucketStart
	}
	return bucketClosed
}
