package convworkapply

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convwork"
	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// recentWindow is how long a finished todo, workflow or subagent stays in done_recent.
const recentWindow = 24 * time.Hour

// TodoYield is one todo fact: id, origin, completion/start evidence, phase and wait, cancellation and supervision.
type TodoYield func(id, origin string, doneAt *time.Time, startError string, waitState *assistantwire.TaskWaitState,
	doneBy string, cancelledAt *time.Time, phase assistantwire.TaskPhase, supervision string)

// TodoSource calls yield once for each todo while the caller holds its lock.
type TodoSource func(TodoYield)

// Cache memoizes todo-origin totals keyed by todo mutation generation and recent-window validity.
// A zero generation bypasses caching so direct in-memory fixtures remain immediately visible.
type Cache struct {
	mu         sync.RWMutex
	valid      bool
	gen        uint64
	computedAt time.Time // wall clock only, so a system clock rollback cannot hide behind a monotonic reading
	validUntil time.Time // earliest doneAt+recentWindow among counted done todos; zero when none
	byOrigin   map[string]convwork.Totals
}

func (c *Cache) validLocked(now time.Time, gen uint64) bool {
	return c.valid && gen != 0 && c.gen == gen && !now.Before(c.computedAt) && (c.validUntil.IsZero() || !now.After(c.validUntil))
}

func (c *Cache) lookup(now time.Time, gen uint64) (map[string]convwork.Totals, bool) {
	if c == nil || gen == 0 {
		return nil, false
	}
	c.mu.RLock()
	if c.validLocked(now, gen) {
		out := c.byOrigin
		c.mu.RUnlock()
		return out, true
	}
	c.mu.RUnlock()
	return nil, false
}

func (c *Cache) compute(now time.Time, gen uint64, todos TodoSource) map[string]convwork.Totals {
	if c == nil || gen == 0 {
		byOrigin, _ := streamOriginTotals(now, todos)
		return byOrigin
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.validLocked(now, gen) {
		return c.byOrigin
	}
	byOrigin, validUntil := streamOriginTotals(now, todos)
	c.valid = true
	c.gen = gen
	c.computedAt = now.Round(0)
	c.validUntil = validUntil
	c.byOrigin = byOrigin
	return byOrigin
}

func (c *Cache) totals(now time.Time, gen uint64, todos TodoSource) map[string]convwork.Totals {
	if byOrigin, ok := c.lookup(now, gen); ok {
		return byOrigin
	}
	return c.compute(now, gen, todos)
}

func (c *Cache) totalsCached(now time.Time, gen uint64, withSource func(func(uint64, TodoSource))) map[string]convwork.Totals {
	if byOrigin, ok := c.lookup(now, gen); ok {
		return byOrigin
	}
	var byOrigin map[string]convwork.Totals
	if withSource != nil {
		withSource(func(curGen uint64, todos TodoSource) {
			byOrigin = c.compute(now, curGen, todos)
		})
	}
	return byOrigin
}

// DecorateAt fills sessions using cached origin totals for gen when still within the recent window,
// or streams todos once to populate the cache.
func (c *Cache) DecorateAt(sessions []proto.Session, now time.Time, gen uint64, todos TodoSource, dedup map[string]proto.SessionChildren) {
	decorateWithTotals(sessions, now, c.totals(now, gen, todos), dedup)
}

// DecorateCached fills sessions using cached origin totals when gen is valid at now, invoking withSource
// only on a cache miss so steady-state callers avoid taking the todo lock and scanning historical todos.
func (c *Cache) DecorateCached(sessions []proto.Session, now time.Time, gen uint64,
	withSource func(func(uint64, TodoSource)), dedup map[string]proto.SessionChildren) {
	decorateWithTotals(sessions, now, c.totalsCached(now, gen, withSource), dedup)
}

// TodoWorkAt summarizes each origin conversation's todos using the cache when gen is valid at now.
func (c *Cache) TodoWorkAt(now time.Time, gen uint64, todos TodoSource) map[string]proto.WorkState {
	return workMap(c.totals(now, gen, todos))
}

// TodoWorkCached summarizes each origin conversation's todos, invoking withSource only on a cache miss.
func (c *Cache) TodoWorkCached(now time.Time, gen uint64, withSource func(func(uint64, TodoSource))) map[string]proto.WorkState {
	return workMap(c.totalsCached(now, gen, withSource))
}

// Decorate fills the rows at the manager's current time.
func Decorate(sessions []proto.Session, todos TodoSource, dedup map[string]proto.SessionChildren) {
	DecorateAt(sessions, time.Now(), todos, dedup)
}

// DecorateAt is Decorate with an explicit clock for tests and deterministic callers. dedup holds child counts that
// are already represented by an origin todo for the same parent, so a dispatched agent is not counted twice.
func DecorateAt(sessions []proto.Session, now time.Time, todos TodoSource, dedup map[string]proto.SessionChildren) {
	byOrigin, _ := streamOriginTotals(now, todos)
	decorateWithTotals(sessions, now, byOrigin, dedup)
}

// decorateWithTotals applies precomputed origin totals to sessions.
func decorateWithTotals(sessions []proto.Session, now time.Time, byOrigin map[string]convwork.Totals, dedup map[string]proto.SessionChildren) {
	var wire convworkadapt.Work
	var zeroTotals convwork.Totals
	for i := range sessions {
		s := &sessions[i]
		totals := byOrigin[s.SessionID]
		for _, agent := range s.Subagents {
			if b, ok := subagentBucket(agent, now); ok {
				totals = totals.Add(b)
			}
		}
		for _, flow := range s.Workflows {
			if b, ok := workflowBucket(flow, now); ok {
				totals = totals.Add(b)
			}
		}
		for task := range s.BlockingBackground() {
			if b, ok := backgroundBucket(task, s); ok {
				totals = totals.Add(b)
			}
		}
		var children proto.SessionChildren
		if s.Hierarchy != nil && s.Hierarchy.Children != nil {
			children = *s.Hierarchy.Children
		}
		children.Working = max(0, children.Working-dedup[s.SessionID].Working)
		children.NeedsYou = max(0, children.NeedsYou-dedup[s.SessionID].NeedsYou)
		totals = addChildren(totals, children)
		if s.Work == nil && totals == zeroTotals {
			continue
		}
		totals.Accept(&wire)
		counts := wire.Counts()
		if s.Work == nil && counts.Running == 0 && counts.NeedsYou == 0 && counts.Failed == 0 && counts.DoneRecent == 0 {
			continue
		}
		next := proto.WorkState{}
		if s.Work != nil {
			next = *s.Work
		}
		next.Running, next.NeedsYou, next.Failed, next.DoneRecent = counts.Running, counts.NeedsYou, counts.Failed, counts.DoneRecent
		s.Work = &next
	}
}

func workMap(byOrigin map[string]convwork.Totals) map[string]proto.WorkState {
	out := make(map[string]proto.WorkState, len(byOrigin))
	var wire convworkadapt.Work
	for origin, totals := range byOrigin {
		totals.Accept(&wire)
		out[origin] = wire.Counts()
	}
	return out
}

// TodoWork summarizes each origin conversation's todos for snapshot change detection. Origins with no counted units
// are omitted; the caller compares maps to decide which conversation hosts to refresh.
func TodoWork(now time.Time, todos TodoSource) map[string]proto.WorkState {
	byOrigin, _ := streamOriginTotals(now, todos)
	return workMap(byOrigin)
}

// streamOriginTotals classifies todos in a single pass without allocating an intermediate fact slice.
// It returns the per-origin totals and the earliest time at which any counted done todo leaves recentWindow.
func streamOriginTotals(now time.Time, todos TodoSource) (map[string]convwork.Totals, time.Time) {
	if todos == nil {
		return nil, time.Time{}
	}
	var byOrigin map[string]convwork.Totals
	var validUntil time.Time
	todos(func(id, origin string, doneAt *time.Time, startError string, waitState *assistantwire.TaskWaitState,
		doneBy string, cancelledAt *time.Time, phase assistantwire.TaskPhase, supervision string) {
		if origin == "" {
			return
		}
		b, ok := todoBucket(doneAt, startError, waitState, doneBy, cancelledAt, phase, supervision, now)
		if !ok {
			return
		}
		if byOrigin == nil {
			byOrigin = map[string]convwork.Totals{}
		}
		byOrigin[origin] = byOrigin[origin].Add(b)
		if doneAt != nil && !doneAt.IsZero() {
			exp := doneAt.Add(recentWindow)
			if validUntil.IsZero() || exp.Before(validUntil) {
				validUntil = exp
			}
		}
	})
	return byOrigin, validUntil
}

// noBucket reports a unit the summary leaves out.
func noBucket() (convwork.Bucket, bool) {
	var b convwork.Bucket
	return b, false
}

// todoBucket classifies one todo, or returns false for work that contributes no count (cancelled, parked externally
// or older than the recent window).
func todoBucket(doneAt *time.Time, startError string, waitState *assistantwire.TaskWaitState,
	doneBy string, cancelledAt *time.Time, phase assistantwire.TaskPhase, supervision string, now time.Time) (convwork.Bucket, bool) {
	if cancelledAt != nil || doneBy == "cancelled" || supervision == "cancelled" {
		return noBucket()
	}
	if doneAt != nil {
		if !recent(*doneAt, now) {
			return noBucket()
		}
		if startError != "" {
			return convwork.BucketFailed(), true
		}
		return convwork.BucketDoneRecent(), true
	}
	if startError != "" {
		return convwork.BucketFailed(), true
	}
	switch supervision {
	case "needs_user", "user_check":
		return convwork.BucketNeedsYou(), true
	case "parked":
		return noBucket()
	}
	// A retained wait state still describes the task only while its phase is waiting.
	if phase == assistantwire.TaskPhaseWaiting && waitState != nil {
		if waitState.WaitingOn == assistantwire.WaitUser {
			return convwork.BucketNeedsYou(), true
		}
		return noBucket() // external, dependency or date wait
	}
	return convwork.BucketRunning(), true
}

// subagentBucket counts a running agent or one that finished inside the recent window. The node already drops stale
// and long-finished agents from the list.
func subagentBucket(a proto.Subagent, now time.Time) (convwork.Bucket, bool) {
	if a.Running {
		return convwork.BucketRunning(), true
	}
	at := a.UpdatedAt
	if at.IsZero() {
		at = a.StartedAt
	}
	if !recent(at, now) {
		return noBucket()
	}
	return convwork.BucketDoneRecent(), true
}

// workflowBucket counts a running workflow and a failed or completed run inside the recent window.
func workflowBucket(w proto.Workflow, now time.Time) (convwork.Bucket, bool) {
	if w.Running || w.Status == proto.WorkflowRunning {
		return convwork.BucketRunning(), true
	}
	at := w.EndedAt
	if at.IsZero() {
		at = w.UpdatedAt
	}
	if at.IsZero() {
		at = w.StartedAt
	}
	if !recent(at, now) {
		return noBucket()
	}
	switch w.Status {
	case proto.WorkflowFailed, proto.WorkflowKilled:
		return convwork.BucketFailed(), true
	case proto.WorkflowCompleted:
		return convwork.BucketDoneRecent(), true
	default:
		return noBucket()
	}
}

// backgroundBucket covers live fallback agent/workflow entries and background shells/monitors. A typed list suppresses
// only a fallback for a currently running unit; finished history must not hide a newly started live task.
func backgroundBucket(t proto.BackgroundTask, s *proto.Session) (convwork.Bucket, bool) {
	switch t.Kind {
	case proto.BackgroundTaskKindAgent:
		if runningSubagent(s.Subagents) {
			return noBucket()
		}
	case proto.BackgroundTaskKindWorkflow:
		if runningWorkflow(s.Workflows) {
			return noBucket()
		}
	}
	return convwork.BucketRunning(), true
}

func runningSubagent(agents []proto.Subagent) bool {
	for _, a := range agents {
		if a.Running {
			return true
		}
	}
	return false
}

func runningWorkflow(flows []proto.Workflow) bool {
	for _, w := range flows {
		if w.Running || w.Status == proto.WorkflowRunning {
			return true
		}
	}
	return false
}

// addChildren adds the manager's folded child rollup after todo-linked duplicates were removed.
func addChildren(totals convwork.Totals, c proto.SessionChildren) convwork.Totals {
	for range c.Working {
		totals = totals.Add(convwork.BucketRunning())
	}
	for range c.NeedsYou {
		totals = totals.Add(convwork.BucketNeedsYou())
	}
	return totals
}

// recent reports whether at is inside the trailing window. A zero timestamp is not evidence of recent completion; a
// timestamp slightly in the future (clock skew) is accepted until the window has passed.
func recent(at, now time.Time) bool {
	if at.IsZero() {
		return false
	}
	return now.Sub(at) <= recentWindow
}
