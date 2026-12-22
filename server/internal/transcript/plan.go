package transcript

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The agent's plan (docs/integrations/agent-goal.md "Plan"): Claude Code keeps a task list, the TodoWrite list (each call writes
// the whole list) or, with the newer task tools, items TaskCreate adds and TaskUpdate edits by id (TaskList reads
// them all back). Meta.Plan counts the latest list. The list is rebuilt from the calls' successful results the way
// the transcript view folds them (foldTaskSnapshots), so a call that failed changes nothing.

const claudeDesktopPlan = "mcp__ccd_turn__update_plan"
const claudeDesktopWrapUp = "mcp__ccd_turn__wrap_up"

// planTools are the tools whose results change the plan.
var planTools = map[string]bool{claudeDesktopPlan: true, "TodoWrite": true, "TaskCreate": true, "TaskUpdate": true, "TaskList": true}

var seedCodexPlanMarkers = [][]byte{[]byte(`update_plan"`), []byte(`plan_update"`)}

// PlanMarkers are the bytes a line calling a plan tool contains, for readers that skip the other lines. A call's
// result line does not name its tool: such readers also take the lines holding Meta.PlanPending's ids.
// `update_plan"` matches Claude Desktop's mcp__ccd_turn__update_plan as well as Codex's update_plan and
// functions.update_plan without expanding the node's Aho-Corasick marker table. The window scan finds the same calls
// with its own markers (seedPlanMarkers).
var PlanMarkers = slices.Concat([][]byte{[]byte(`"name":"TodoWrite"`), []byte(`"name":"TaskCreate"`),
	[]byte(`"name":"TaskUpdate"`), []byte(`"name":"TaskList"`)}, seedCodexPlanMarkers)

// planCurrentLen (runes): the step in progress is one line on a task card and in the snapshot.
const planCurrentLen = proto.PlanCurrentMaxRunes

// planItem is one item of the plan; activeForm is what the agent says while it works on it ("Running the tests").
type planItem struct {
	id, subject, activeForm, status string
}

// trackPlan follows one parsed item: a plan tool's call waits for its result, which applies it. It returns the plan as
// that result left it (Item.PlanSnapshot), nil for any other item and for a result that changed nothing.
func (m *Meta) trackPlan(it proto.Item) *proto.PlanSnapshot {
	if m.Codex || it.ToolUseID == "" {
		return nil
	}
	switch {
	case it.Kind == proto.KindToolUse && planTools[it.ToolName]:
		if m.planUses == nil {
			m.planUses = map[string]proto.Item{}
		}
		if len(m.planUses) >= planPendingMax { // calls whose results never came (an interrupted turn)
			clear(m.planUses)
		}
		m.planUses[it.ToolUseID] = it
		m.pendingIDs()
	case it.Kind == proto.KindToolResult:
		use, ok := m.planUses[it.ToolUseID]
		if !ok {
			return nil
		}
		delete(m.planUses, it.ToolUseID)
		m.pendingIDs()
		at := it.TS
		if at.IsZero() {
			at = use.TS
		}
		if text := strings.TrimSpace(it.Text); use.ToolName == "TaskUpdate" && strings.HasPrefix(text, "Task #") && strings.HasSuffix(text, " not found") {
			return nil // Claude Code answers an unknown id with text, not an error: nothing changed
		}
		if use.ToolName == claudeDesktopPlan && !it.IsError && strings.HasPrefix(strings.TrimSpace(it.Text), "Plan updated") {
			if slices.Contains(m.desktopPlanDeltas, it.ToolUseID) {
				return nil
			}
			if m.applyDesktopPlanDelta(use.ToolInput) {
				m.desktopPlanDeltas = append(slices.Clone(m.desktopPlanDeltas), it.ToolUseID)
				return m.planChanged(at)
			}
		}
		if !it.IsError { // a failed call changed nothing
			input := taskObject(use.ToolInput) // once, for the snapshot and the activeForm
			if snap, ok := taskSnapshot(use, it, input); ok {
				var activeForm string
				if use.ToolName == "TaskCreate" || use.ToolName == "TaskUpdate" {
					if s := input.str("activeForm"); s != nil {
						activeForm = *s
					}
				}
				m.applyPlan(snap, activeForm)
				return m.planChanged(at)
			}
		}
		if !m.planSeeding {
			m.countPlan(at)
		}
	}
	return nil
}

// planChanged counts the list a result at `at` changed and returns its snapshot (Item.PlanSnapshot); planSeed's Meta
// only notes the time (planSeeding).
func (m *Meta) planChanged(at time.Time) *proto.PlanSnapshot {
	if m.planSeeding {
		m.planAt = at
		return nil
	}
	m.countPlan(at)
	return m.planSnapshot()
}

// planSeedLookahead is how many lines past the latest plan call planSeed reads for the results still waiting. A plan
// tool answers at once; a result further on than that (or none: an interrupted turn) leaves its call unanswered.
const planSeedLookahead = 2000

// planSeedLineMax: planSeed skips a longer line while it looks for results, as node's bgScan does (a plan tool's result
// is short; a long line is some other tool's output).
const planSeedLineMax = 64 << 10

// planSeed is the plan a full read has when it reaches line b, for a window that starts there (window.go seeded), so
// the plan its results carry (Item.PlanSnapshot) is the whole transcript's, not the window's: the plan calls before b
// (calls, from the scan) and the lines after each that hold a waiting call's id are parsed in order into a Meta of
// their own. read and size give a line's bytes (nil when it cannot be read) and length.
func planSeed(calls []int, b int, sidechain, codex bool, read func(int) []byte, size func(int) int64) (m Meta) {
	m = Meta{Sidechain: sidechain, Codex: codex, planSeeding: true}
	defer func() { // count Plan once, for the list as it stands at line b
		m.planSeeding = false
		m.countPlan(m.planAt)
	}()
	next, until := 0, 0 // next: the call in calls still to read; until: the last line read for a waiting result
	for n := 1; n < b; n++ {
		call := next < len(calls) && calls[next] == n
		switch {
		case call:
			next++
			until = n + planSeedLookahead
		case len(m.PlanPending()) == 0 || n > until:
			if len(m.PlanPending()) > 0 { // unanswered within the lookahead, as an interrupted turn's calls
				m.planUses, m.codexPlanCalls = nil, nil
				m.pendingIDs()
			}
			if next == len(calls) || calls[next] >= b {
				return m
			}
			n = calls[next] - 1 // on to the next call
			continue
		case size(n) > planSeedLineMax:
			continue
		}
		line := read(n)
		if line == nil {
			continue
		}
		if !call {
			waits := false
			for _, id := range m.PlanPending() {
				if bytes.Contains(line, id) {
					waits = true
					break
				}
			}
			if !waits {
				continue
			}
		}
		ParseLine(n, line, &m)
	}
	return m
}

// Claude Desktop numbers steps from one. A successful incremental receipt edits the
// previous checklist; a turn ending does not itself complete any steps.
func (m *Meta) applyDesktopPlanDelta(raw json.RawMessage) bool {
	var delta struct {
		Items   json.RawMessage
		Advance json.RawMessage
		Done    []int
		Start   *int
	}
	if json.Unmarshal(raw, &delta) != nil || delta.Items != nil {
		return false
	}
	advance := string(delta.Advance) == "true" || string(delta.Advance) == `"true"`
	if !advance && len(delta.Done) == 0 && delta.Start == nil {
		return false
	}
	// Other task tools can share the session; the indices apply only to the desktop list.
	var indices []int
	for i, step := range m.planItems {
		if strings.HasPrefix(step.id, "todo:") {
			indices = append(indices, i)
		}
	}
	for _, n := range delta.Done {
		if n < 1 || n > len(indices) {
			return true
		}
	}
	if delta.Start != nil && (*delta.Start < 1 || *delta.Start > len(indices)) {
		return true
	}
	m.planItems = slices.Clone(m.planItems)
	for _, n := range delta.Done {
		m.planItems[indices[n-1]].status = "completed"
	}
	if delta.Start != nil {
		m.planItems[indices[*delta.Start-1]].status = "in_progress"
	}
	if advance {
		next := 0
		for i, idx := range indices {
			if m.planItems[idx].status == "in_progress" {
				m.planItems[idx].status = "completed"
				next = i + 1
				break
			}
		}
		for i := range indices {
			idx := indices[(next+i)%len(indices)]
			if m.planItems[idx].status == "pending" {
				m.planItems[idx].status = "in_progress"
				break
			}
		}
	}
	return true
}

// PlanPending is the ids of plan tool calls still waiting for their result (nil when none is), for readers that skip
// lines: the result line holds its call's id. Callers must not change it.
func (m *Meta) PlanPending() [][]byte { return m.planPending }

// planPendingMax bounds the calls waiting for a result.
const planPendingMax = 16

func (m *Meta) pendingIDs() {
	m.planPending = nil // a new slice: a copy of the Meta may hold the old one
	for id := range m.planUses {
		m.planPending = append(m.planPending, []byte(id))
	}
	for _, call := range m.codexPlanCalls {
		m.planPending = append(m.planPending, []byte(call.id))
	}
}

// applyPlan applies one result to the list, as the clients rebuild a folded run's tasks: TodoWrite replaces the todo
// items, TaskList the task items; a field a result leaves out keeps its earlier value; a deleted task goes.
func (m *Meta) applyPlan(snap proto.FoldTaskSnapshot, activeForm string) {
	m.planItems = slices.Clone(m.planItems) // a copy of the Meta may hold the old list
	switch snap.Replace {
	case "todo":
		m.desktopPlanDeltas = nil
		m.planItems = dropItems(m.planItems, func(p planItem) bool { return strings.HasPrefix(p.id, "todo:") })
	case "task":
		keep := map[string]bool{}
		for _, e := range snap.Entries {
			keep[e.ID] = true
		}
		m.planItems = dropItems(m.planItems, func(p planItem) bool { return strings.HasPrefix(p.id, "task:") && !keep[p.id] })
	}
	for _, e := range snap.Entries {
		i := -1
		for j, p := range m.planItems {
			if p.id == e.ID {
				i = j
				break
			}
		}
		if e.Status != nil && *e.Status == "deleted" {
			if i >= 0 {
				m.planItems = append(m.planItems[:i], m.planItems[i+1:]...)
			}
			continue
		}
		var next planItem
		if i >= 0 {
			next = m.planItems[i]
		}
		next.id = e.ID
		// TaskList's text lines add the owner and blockers after the subject: an item already known keeps its own.
		if e.Subject != nil && (snap.Replace != "task" || i < 0) {
			next.subject = *e.Subject
		}
		switch {
		case strings.HasPrefix(e.ID, "todo:"): // a todo's description is its activeForm
			next.activeForm = ""
			if e.Description != nil {
				next.activeForm = *e.Description
			}
		case activeForm != "":
			next.activeForm = activeForm
		}
		switch {
		case e.Status != nil:
			next.status = *e.Status
		case i < 0:
			next.status = snap.FallbackStatus
		}
		if i >= 0 {
			m.planItems[i] = next
		} else {
			m.planItems = append(m.planItems, next)
		}
	}
}

func dropItems(items []planItem, drop func(planItem) bool) []planItem {
	out := items[:0]
	for _, p := range items {
		if !drop(p) {
			out = append(out, p)
		}
	}
	return out
}

// countPlan sets Meta.Plan from the list: nil when it is empty, and a new At only when what it shows changes.
func (m *Meta) countPlan(at time.Time) {
	if len(m.planItems) == 0 {
		m.Plan = nil
		return
	}
	next := proto.PlanInfo{Total: len(m.planItems)}
	next.Done, next.Current = planCounts(m.planItems)
	steps := make([]proto.PlanStep, 0, len(m.planItems))
	for _, p := range m.planItems {
		if text := planStepText(p); text != "" {
			steps = append(steps, proto.PlanStep{Text: text, Status: planStepStatus(p.status)})
		}
	}
	next.Items = proto.SanitizePlanSteps(steps)
	if was := m.Plan; was != nil && was.Done == next.Done && was.Total == next.Total && was.Current == next.Current && slices.Equal(was.Items, next.Items) {
		return
	}
	next.At = at
	m.Plan = &next
}

// planCounts is how far along items are: how many are completed, and the first one in progress on one line ("" when
// none is). Meta.Plan and every Item.PlanSnapshot count with it, so the chat's card and pill say what Session.plan
// says.
func planCounts(items []planItem) (done int, current string) {
	for _, p := range items {
		switch p.status {
		case "completed":
			done++
		case "in_progress":
			if current == "" {
				current = planLine(p)
			}
		}
	}
	return done, current
}

// planSnapshot is the whole list as it stands, for the result of the call that just changed it (Item.PlanSnapshot,
// #29553): its items in order, at most proto.PlanSnapshotItemsMax, with the counts Meta.Plan has.
func (m *Meta) planSnapshot() *proto.PlanSnapshot {
	items := m.planItems[:min(len(m.planItems), proto.PlanSnapshotItemsMax)]
	out := &proto.PlanSnapshot{Items: make([]proto.PlanSnapshotItem, 0, len(items)), Total: len(m.planItems)}
	out.Done, out.Current = planCounts(m.planItems)
	for _, p := range items {
		out.Items = append(out.Items, proto.PlanSnapshotItem{ID: proto.PlanSnapshotItemID(p.id), Subject: proto.ClipPlanSnapshotText(p.subject),
			Status: planSnapshotStatus(p.status), ActiveForm: proto.ClipPlanSnapshotText(p.activeForm)})
	}
	return out
}

// planSnapshotStatus is an item's status as planCounts reads it: any but completed and in progress counts as pending.
func planSnapshotStatus(status string) proto.PlanSnapshotItemStatus {
	switch status {
	case "completed":
		return proto.PlanSnapshotItemStatusCompleted
	case "in_progress":
		return proto.PlanSnapshotItemStatusInProgress
	default:
		return proto.PlanSnapshotItemStatusPending
	}
}

func planStepStatus(status string) proto.PlanStepStatus {
	switch status {
	case "completed", "done":
		return proto.PlanStepDone
	case "in_progress":
		return proto.PlanStepInProgress
	case "skipped":
		return proto.PlanStepSkipped
	case "failed":
		return proto.PlanStepFailed
	default:
		return proto.PlanStepPending
	}
}

// planStepText is one checklist item on one line: its subject, else its activeForm.
func planStepText(p planItem) string {
	s := strings.TrimSpace(p.subject)
	if s == "" {
		s = strings.TrimSpace(p.activeForm)
	}
	return proto.ClipPlanLine(s)
}

// planLine is an item in progress on one line: its activeForm, else its subject.
func planLine(p planItem) string {
	s := strings.TrimSpace(p.activeForm)
	if s == "" {
		s = strings.TrimSpace(p.subject)
	}
	return proto.ClipPlanLine(s)
}
