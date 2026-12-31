package tray

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// sortedScanStartInFlight, sortedScanTaskSlots and sortedScanPlansWaiting are the plan scans as they were when each
// sorted every plan id of the round before looking at a plan: the reference the tray's own scans must agree with.

func sortedScanStartInFlight(t *todo, plans map[string]assistantwire.TrayPlan) bool {
	if !t.DoneAt.IsZero() || startFailure(t, plans) {
		return false
	}
	if t.PlanID != "" {
		return true
	}
	for _, id := range slices.Sorted(maps.Keys(plans)) {
		p := plans[id]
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

func sortedScanPlansWaiting(in *assistantwire.TrayInput) []*row {
	conversation := string(in.Conversation)
	isMain := in.Main != "" && in.Main == in.Conversation
	var out []*row
	for _, id := range slices.Sorted(maps.Keys(in.Plans)) {
		p := in.Plans[id]
		if ((isMain && p.Space != "health") || p.Conversation == conversation) && p.State == "open" {
			out = append(out, &row{key: "plan:" + string(p.ID), createdAt: p.CreatedAt})
		}
	}
	slices.SortStableFunc(out, func(a, c *row) int {
		if d := sign(byTime(a.createdAt, c.createdAt)); d != 0 {
			return d
		}
		return localeCompare(a.key, c.key)
	})
	return out
}

func sortedScanTaskSlots(conversation string, metadata []assistantwire.TaskCard, feed []assistantwire.FeedItem,
	plans map[string]assistantwire.TrayPlan, todos []*todo, byID map[wireids.TodoID]*todo, everyTodo bool) []*slot {
	hasConvPlan := false
	for _, p := range plans {
		if p.Conversation == conversation {
			hasConvPlan = true
			break
		}
	}
	if !hasConvPlan && len(metadata) == 0 && len(feed) == 0 {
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
	order := make([]string, 0, len(todos)+len(metadata))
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
	if hasConvPlan {
		for _, pid := range slices.Sorted(maps.Keys(plans)) {
			p := plans[pid]
			if p.Conversation != conversation {
				continue
			}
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

// randomPlanInput is a small tray input made to collide: few conversations, to-dos and moments (some none, some a
// microsecond apart), to-dos held by several plans, plans filed under another key than their id, and names of to-dos
// and plans that are not there.
func randomPlanInput(r *rand.Rand, now time.Time) assistantwire.TrayInput {
	pick := func(list ...string) string { return list[r.IntN(len(list))] }
	conversation := func() string { return pick("", "main-chat", "main-chat", "conv-a", "Conv-A", "conv-b", "conv-c") }
	at := func() time.Time {
		if r.IntN(4) == 0 {
			return time.Time{}
		}
		return now.Add(-time.Duration(1+r.IntN(3))*time.Hour + time.Duration(r.IntN(2))*time.Microsecond)
	}
	todoID := func() string { return pick("t0", "t1", "t2", "t3", "t4", "T4", "t5", "t6", "t7", "t-gone") }
	planID := func() string { return pick("p0", "p1", "P1", "p2", "p3", "p-4", "p-gone") }

	in := assistantwire.TrayInput{Main: "main-chat", Now: now, SideFold: true, Plans: map[string]assistantwire.TrayPlan{}}
	for range r.IntN(12) {
		t := assistantwire.TrayTodo{ID: wireids.TodoID(todoID()), Origin: conversation(), CreatedAt: at(), UpdatedAt: at()}
		if r.IntN(2) == 0 {
			t.PlanID = assistantwire.TrayPlanID(planID())
		}
		if r.IntN(5) == 0 {
			t.DoneAt = now.Add(-time.Hour)
		}
		if r.IntN(5) == 0 {
			t.StartError = "offline"
		}
		in.Todos = append(in.Todos, t)
	}
	for range r.IntN(10) {
		p := assistantwire.TrayPlan{ID: assistantwire.TrayPlanID(planID()), Conversation: conversation(), CreatedAt: at(),
			State: assistantwire.TrayPlanState(pick("open", "open", "started", "dismissed"))}
		if r.IntN(5) == 0 {
			p.Space = "health"
		}
		for range r.IntN(4) {
			task := assistantwire.TrayPlanTask{}
			if r.IntN(4) > 0 {
				task.TodoID = wireids.TodoID(todoID())
			}
			if r.IntN(4) == 0 {
				task.Error = "no machine"
			}
			p.Tasks = append(p.Tasks, task)
		}
		key := string(p.ID)
		if r.IntN(2) == 0 {
			key = fmt.Sprintf("key-%d", r.IntN(10))
		}
		in.Plans[key] = p
	}
	if len(in.Plans) == 0 && r.IntN(2) == 0 {
		in.Plans = nil
	}
	if r.IntN(2) == 0 {
		for i := range r.IntN(6) {
			it := assistantwire.FeedItem{ID: fmt.Sprintf("f%d", i), At: at(),
				Kind: pick("plan", "plan", "task", "receipt", "review", "report", "message")}
			if it.Ref = todoID(); it.Kind == "plan" {
				it.Ref = planID()
			}
			in.Feed = append(in.Feed, it)
		}
	}
	if r.IntN(3) == 0 {
		for i := range r.IntN(4) {
			c := assistantwire.TaskCard{ID: pick(fmt.Sprintf("card-%d", i), "task:"+todoID(), fmt.Sprintf("plan:%s:%d", planID(), r.IntN(3))),
				At: at(), UpdatedAt: at()}
			if r.IntN(3) > 0 {
				c.TodoID = todoID()
			}
			if r.IntN(3) == 0 {
				c.PlanID = planID()
			}
			in.Cards = append(in.Cards, c)
		}
	}
	return in
}

// values is each element of list, nil for a nil list.
func values[T any](list []*T) []T {
	if list == nil {
		return nil
	}
	out := make([]T, len(list))
	for i, v := range list {
		out[i] = *v
	}
	return out
}

// TestPlanScansMatchTheSortedScan: filtering the round's plans before sorting them gives each conversation the slots,
// waiting plans and starts in flight that scanning every plan in id order gave, ties and nil lists included.
func TestPlanScansMatchTheSortedScan(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	planSlots, waiting, inFlight := 0, 0, 0
	for seed := range uint64(4000) {
		in := randomPlanInput(rand.New(rand.NewPCG(seed, 1)), now)
		todos := make([]*todo, len(in.Todos))
		byID := map[wireids.TodoID]*todo{}
		for i := range in.Todos {
			todos[i] = &in.Todos[i]
			byID[in.Todos[i].ID] = &in.Todos[i]
		}
		for _, td := range todos {
			want := sortedScanStartInFlight(td, in.Plans)
			if got := startInFlight(td, in.Plans); got != want {
				t.Fatalf("seed %d: startInFlight(%s) = %v, want %v", seed, td.ID, got, want)
			}
			if want && td.PlanID == "" {
				inFlight++
			}
		}
		for _, c := range []wireids.ConversationID{"main-chat", "conv-a", "Conv-A", "conv-b", "conv-c", "conv-none", ""} {
			in.Conversation = c
			isMain := c == in.Main
			got := values(taskSlots(string(c), in.Cards, in.Feed, in.Plans, todos, byID, isMain))
			want := values(sortedScanTaskSlots(string(c), in.Cards, in.Feed, in.Plans, todos, byID, isMain))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d, conversation %q: slots\n got  %+v\n want %+v", seed, c, got, want)
			}
			for _, s := range want {
				if strings.HasPrefix(s.id, "plan:") {
					planSlots++
				}
			}

			b := newBook(nil, nil, now, in.SideFold)
			var gotWaiting []row
			for _, r := range b.splitAnalysis(&in, time.UTC, Analyze(in.Todos, now)).needsYou {
				if strings.HasPrefix(r.key, "plan:") {
					gotWaiting = append(gotWaiting, *r)
				}
			}
			wantWaiting := values(sortedScanPlansWaiting(&in))
			if !reflect.DeepEqual(gotWaiting, wantWaiting) {
				t.Fatalf("seed %d, conversation %q: waiting plans\n got  %+v\n want %+v", seed, c, gotWaiting, wantWaiting)
			}
			waiting += len(wantWaiting)
		}
	}
	if planSlots == 0 || waiting == 0 || inFlight == 0 {
		t.Fatalf("the inputs reached %d plan slots, %d waiting plans and %d starts in flight, want some of each", planSlots, waiting, inFlight)
	}
}

// TestSortIgnoresPlanMapOrder: a map ranges in a new order each time, so the same input must sort to the same tray
// however often it is asked.
func TestSortIgnoresPlanMapOrder(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	for seed := range uint64(500) {
		in := randomPlanInput(rand.New(rand.NewPCG(seed, 2)), now)
		for _, c := range []wireids.ConversationID{"main-chat", "conv-a", "conv-b"} {
			in.Conversation = c
			want := Sort(in, time.UTC)
			for range 4 {
				if got := Sort(in, time.UTC); !reflect.DeepEqual(got, want) {
					t.Fatalf("seed %d, conversation %q: the tray changed between two sorts of one input\n got  %+v\n want %+v", seed, c, got, want)
				}
			}
		}
	}
}
