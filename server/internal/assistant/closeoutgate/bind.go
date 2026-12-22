package closeoutgate

import (
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// BindPlan is the neutral repair set for one explicit follow-up target of a
// finding during the supervisor findings review. Fields stay unexported with
// accessors so the package adds no exported-field record.
type BindPlan struct {
	setPartOf bool
	note      string
}

// SetPartOf reports whether the target must be linked to the parent task.
func (p BindPlan) SetPartOf() bool { return p.setPartOf }

// Note is the exact suffix to append to the target's notes ("" when none).
func (p BindPlan) Note() string { return p.note }

// BindPlanFor derives the structural auto-bind repairs from the live FollowUp fact. Unlike
// coverage predicates it does not apply the concern/cancelled/start-error
// usability gate: auto-binding repairs any open supervised target the
// supervisor explicitly named.
func (f FollowUp) BindPlanFor(next string) BindPlan {
	if f.doneAt != nil || !f.supervised {
		return BindPlan{}
	}
	// A successor waiting for the request must stay independent. Making it
	// a piece would require the request to finish both before and after it.
	root := f.bindRoot()
	p := BindPlan{setPartOf: f.id != root && f.partOf != root && !containsString(f.after, root)}
	if !taskapp.FindingDoneWhenHas(f.doneWhen, next) {
		p.note = BoundNote(f.notes, next)
	}
	return p
}
