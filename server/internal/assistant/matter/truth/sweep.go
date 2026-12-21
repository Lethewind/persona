package truth

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type MatterWriter interface {
	ReconcileMatters(context.Context, []string, []string, bool, time.Time, bool) ([]db.MatterTransition, error)
}

// Sweep keeps positive facts even when another source is unavailable.
// The store joins jobs at write time and checks the full open tree.
type Sweep struct {
	waits      Projection
	now        time.Time
	scheduled  map[string]bool
	satisfied  map[string]bool
	roots      map[string]string
	seen, live []string
}

func NewSweep(waits Projection, now time.Time, satisfied ...map[string]bool) *Sweep {
	var closed map[string]bool
	if len(satisfied) > 0 {
		closed = satisfied[0]
	}
	return &Sweep{waits: waits, now: now, scheduled: make(map[string]bool), satisfied: closed}
}

// WithMatterRoots supplies the root Matter id for every known to-do. It lets
// dependency suppression distinguish a cross-Matter external prerequisite
// from a step in the same tree whose death must remain visible.
func (s *Sweep) WithMatterRoots(roots map[string]string) *Sweep {
	s.roots = roots
	return s
}

// MatterRoots resolves each to-do's top-level Matter root from PartOf edges.
// Missing parents terminate at the last known id; callers can therefore tell
// a deleted dependency (absent from parents) from a known open to-do.
func MatterRoots(parents map[string]string) map[string]string {
	roots := make(map[string]string, len(parents))
	var resolve func(string, map[string]bool) string
	resolve = func(id string, trail map[string]bool) string {
		if root, ok := roots[id]; ok {
			return root
		}
		parent := parents[id]
		if parent == "" || parent == id || trail[id] {
			roots[id] = id
			return id
		}
		trail[id] = true
		root := resolve(parent, trail)
		delete(trail, id)
		roots[id] = root
		return root
	}
	for id := range parents {
		resolve(id, map[string]bool{})
	}
	return roots
}
func (s *Sweep) Follow(id string, at time.Time) {
	if id != "" && at.After(s.now) {
		s.scheduled[id] = true
	}
}
func (s *Sweep) Observe(id string, working bool, until time.Time, w *assistantwire.TaskWaitState, after ...[]string) {
	if !s.waits.unreachable[id] {
		s.seen = append(s.seen, id)
	}
	bounded := w != nil && w.WaitingOn.Valid() && w.WaitingOn != assistantwire.WaitUser && w.Until.After(s.now) && w.Target.Ref != ""
	var dependencies []string
	if len(after) > 0 {
		dependencies = after[0]
	}
	if working || until.After(s.now) || bounded || s.scheduled[id] || s.waits.ids[id] ||
		dependencyBlocked(id, dependencies, w, s.satisfied, s.roots) {
		s.live = append(s.live, id)
	}
}

// DependencyBlocked retains the original pure helper for callers that do not
// have Matter-tree topology. Known ids are treated as external there.
func DependencyBlocked(after []string, w *assistantwire.TaskWaitState, satisfied map[string]bool) bool {
	return dependencyBlocked("", after, w, satisfied, nil)
}

func dependencyBlocked(taskID string, after []string, w *assistantwire.TaskWaitState, satisfied map[string]bool, roots map[string]string) bool {
	sameTreeOpen := false
	externalOpen := false
	for _, raw := range after {
		id := strings.TrimSpace(raw)
		if id == "" || satisfied[id] {
			continue
		}
		if roots != nil {
			if _, known := roots[id]; !known {
				// A deleted/unloaded edge must not silence this tree forever.
				continue
			}
			if sameMatterTree(taskID, id, roots) {
				sameTreeOpen = true
				continue
			}
		}
		externalOpen = true
	}
	if sameTreeOpen {
		// A successor's wait is not independent evidence: ReconcileMatters
		// ORs live ids across the tree, so suppressing this task would hide
		// the dead prerequisite. The prerequisite's own observation decides.
		return false
	}
	if externalOpen {
		return true
	}
	if w == nil || w.WaitingOn != assistantwire.WaitDependency {
		return false
	}
	ref := strings.TrimSpace(w.Target.Ref)
	if ref == "" {
		return false
	}
	isTodo := w.Target.Kind == assistantwire.WaitTargetTodo ||
		w.Target.Kind == "" && strings.HasPrefix(ref, "todo_")
	if !isTodo || satisfied[ref] {
		// Non-to-do external targets need their own bounded until/watch.
		return false
	}
	if roots != nil {
		if _, known := roots[ref]; !known {
			return false
		}
		if sameMatterTree(taskID, ref, roots) {
			return false
		}
	}
	return true
}

func sameMatterTree(taskID, dependencyID string, roots map[string]string) bool {
	if taskID == "" {
		return false
	}
	taskRoot, taskKnown := roots[taskID]
	depRoot, depKnown := roots[dependencyID]
	return taskKnown && depKnown && taskRoot != "" && taskRoot == depRoot
}
func (s *Sweep) Apply(ctx context.Context, st MatterWriter, main string, emit func(id, kind, key, to string)) error {
	// An unreachable worker only makes its own tree inconclusive. Other
	// missing sources (including an unscoped node error) affect every tree.
	complete := s.waits.Complete() || s.waits.scanned && len(s.waits.unreachable) > 0 && len(s.waits.missing) == 1 && s.waits.missing[0] == "agents"
	changes, err := st.ReconcileMatters(ctx, s.seen, s.live, complete, s.now, main != "")
	if err != nil {
		return err
	}
	var escalation string
	for _, change := range changes {
		key := change.At.UTC().Format(time.RFC3339Nano)
		switch change.State {
		case "violation":
			emit(change.ID, Unattended, key, change.Supervisor)
		case "escalated":
			escalation = key
		}
	}
	if escalation != "" && main != "" {
		emit("", Escalated, escalation, main)
	}
	return nil
}

// ParkDueActive reports whether a parked task still has a pending or in-window parked_due wake.
// Parks that never emit parked_due (handoff parks, todo-wait parks, or exhausted resends) return
// false once past Until so unattended-matter sweeps report them as gaps.
func ParkDueActive(dueSignal bool, dueAt, until, deliveredAt time.Time, dueResends, maxResends int, resendAfter time.Duration, now time.Time) bool {
	if dueSignal {
		return true
	}
	if dueAt.IsZero() || !deliveredAt.IsZero() {
		return false
	}
	later := dueAt
	if until.After(later) {
		later = until
	}
	if dueResends >= maxResends && !now.Before(later.Add(resendAfter)) {
		return false
	}
	return now.Before(later.Add(resendAfter))
}
