package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Keep the latest verified owner message per linked session and whether a later Persona assignment covered it.
// The supervisor reviews outstanding instructions alongside the task's other evidence.
const ownerInstructionExcerptMax = 200

// ownerInstruction is the short, verified excerpt of an owner's message to one Agent session.
type ownerInstruction struct {
	At          time.Time `json:"at"`     // display only; never ordered against an assignment
	Source      string    `json:"source"` // app or terminal
	ClientMsgID string    `json:"client_msg_id,omitempty"`
	Excerpt     string    `json:"excerpt"`
	// NeedsReport is an explicit causal marker: a later Persona assignment clears it, while a later owner message sets
	// it again. It deliberately does not compare clocks from the hub and the linked node.
	NeedsReport bool `json:"needs_report,omitempty"`
}

// ownerSessionWork keeps the latest instruction and Persona assignment for one linked session.
type ownerSessionWork struct {
	MachineID   string            `json:"machine_id"`
	SessionID   string            `json:"session_id"`
	AssignedAt  time.Time         `json:"assigned_at,omitzero"`
	Instruction *ownerInstruction `json:"instruction,omitempty"`
}

func (v *Supervision) ownerSessionWork(machine, session string) *ownerSessionWork {
	for i := range v.OwnerWork {
		if v.OwnerWork[i].MachineID == machine && v.OwnerWork[i].SessionID == session {
			return &v.OwnerWork[i]
		}
	}
	return nil
}

func (v *Supervision) recordOwnerInstruction(machine, session, source, clientMsgID, text string, at time.Time) bool {
	excerpt := clip(oneLine(strings.TrimSpace(text)), ownerInstructionExcerptMax)
	if machine == "" || session == "" || excerpt == "" || at.IsZero() {
		return false
	}
	// Only the owner's own app proves they wrote it. The Agent-message route is open to every full device, so what
	// comes through it is usually another Agent's message; an older hub's "terminal" says only that it came through
	// that route, which cannot be told from an Agent's either (#22055).
	if source != assistantwire.OwnerInputApp {
		return false
	}
	at = at.UTC()
	work := v.ownerSessionWork(machine, session)
	if work == nil {
		v.OwnerWork = append(v.OwnerWork, ownerSessionWork{MachineID: machine, SessionID: session})
		work = &v.OwnerWork[len(v.OwnerWork)-1]
	}
	// A stable message id proves a redelivery; without one, the exact same timestamp and content do. This dedupe never
	// orders an instruction against an assignment.
	if work.Instruction != nil && work.Instruction.Source == source && work.Instruction.ClientMsgID == clientMsgID &&
		work.Instruction.Excerpt == excerpt && (clientMsgID != "" || work.Instruction.At.Equal(at)) {
		return false
	}
	work.Instruction = &ownerInstruction{At: at, Source: source, ClientMsgID: clientMsgID, Excerpt: excerpt, NeedsReport: true}
	return true
}

func (v *Supervision) recordAssignment(machine, session string, at time.Time) bool {
	if machine == "" || session == "" || at.IsZero() {
		return false
	}
	at = at.UTC()
	work := v.ownerSessionWork(machine, session)
	if work == nil {
		v.OwnerWork = append(v.OwnerWork, ownerSessionWork{MachineID: machine, SessionID: session, AssignedAt: at})
		return true
	}
	if !work.AssignedAt.IsZero() && !at.After(work.AssignedAt) {
		return false
	}
	work.AssignedAt = at
	if work.Instruction != nil {
		work.Instruction.NeedsReport = false
	}
	return true
}

func (v *Supervision) recordAssignments(agents []TodoAgent, at time.Time) bool {
	changed := false
	for _, a := range agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		changed = v.recordAssignment(a.MachineID, a.SessionID, at) || changed
	}
	return changed
}

// updateOwnerWork writes only the private owner-work evidence. It deliberately leaves Supervision.UpdatedAt and the
// pending-review clock alone: an owner's message or a delivered assignment is not a review.
func (s *Service) updateOwnerWork(ctx context.Context, id string, change func(*Supervision) bool) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	// Only the ledger lock: this writes the private owner-work evidence, not a to-do row (as noteTaskFollowup).
	b := &s.supervise
	b.writeMu.Lock()
	defer b.writeMu.Unlock()

	if err := s.todos.warm(ctx, id); err != nil {
		return err
	}
	t, ok := s.todoNow(id)
	if !ok || t.Supervision == nil {
		return nil
	}
	v := t.Supervision.clone()
	if !change(v) {
		return nil
	}
	if st := s.supervisionDB(); st != nil && s.todoDB() != nil {
		if err := st.PutTodoSupervision(ctx, v.row(id)); err != nil {
			return err
		}
	}
	s.todos.mu.Lock()
	if cur := s.todos.todos[id]; cur != nil {
		next := v.clone()
		if cur.Supervision != nil {
			next.Progress = cur.Supervision.clone().Progress
		}
		cur.Supervision = next
	}
	s.todos.unlockMutated()
	s.todosChanged(ctx)
	return nil
}

func (s *Service) noteOwnerInstruction(ctx context.Context, ref SessionRef, text, source, clientMsgID string, at time.Time) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	t, ok := s.taskOf(ctx, ref.MachineID, ref.SessionID)
	if !ok || t.Supervision == nil {
		return
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if err := s.updateOwnerWork(ctx, t.ID, func(v *Supervision) bool {
		return v.recordOwnerInstruction(ref.MachineID, ref.SessionID, source, clientMsgID, text, at)
	}); err != nil {
		s.logf("task %s: owner instruction: %v", t.ID, err)
	}
}

func (s *Service) notePersonaAssignment(ctx context.Context, machine, session string, at time.Time) {
	t, ok := s.taskOf(ctx, machine, session)
	if !ok || t.Supervision == nil {
		return
	}
	if err := s.updateOwnerWork(ctx, t.ID, func(v *Supervision) bool {
		return v.recordAssignment(machine, session, at)
	}); err != nil {
		s.logf("task %s: Persona assignment: %v", t.ID, err)
	}
}

// unconfirmedOwnerInstructions counts linked sessions with an instruction outside the last assignment.
func (v *Supervision) unconfirmedOwnerInstructions(agents []TodoAgent) int {
	if v == nil {
		return 0
	}
	count := 0
	for _, a := range agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		work := v.ownerSessionWork(a.MachineID, a.SessionID)
		if work != nil && work.Instruction != nil && work.Instruction.NeedsReport {
			count++
		}
	}
	return count
}
