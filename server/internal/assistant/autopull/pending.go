package autopull

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// PendingSnapshot tracks sessions, to-dos, and interaction cards currently awaiting an owner response during an
// autopull sweep.
type PendingSnapshot struct {
	sessions map[string]bool
	todos    map[string]bool
	cards    []proto.Interaction
}

// NewPendingSnapshot returns an initialized PendingSnapshot ready to record pending cards and owner waits.
func NewPendingSnapshot() PendingSnapshot {
	return PendingSnapshot{
		sessions: map[string]bool{},
		todos:    map[string]bool{},
	}
}

// AddInteraction records a live interaction card and marks its requesting session as held.
func (p *PendingSnapshot) AddInteraction(ix proto.Interaction) {
	p.cards = append(p.cards, ix)
	if ix.TodoID != "" {
		p.todos[string(ix.TodoID)] = true
	}
	if ix.SessionID != "" {
		p.sessions[ix.SessionID] = true
	}
}

// AddOwnerWait records an expired owner-only card wait. A wait tied to one to-do holds back that to-do and the session
// that asked, not the supervisor's whole direction: the supervisor is paused only when the wait is its own (no to-do).
func (p *PendingSnapshot) AddOwnerWait(sessionID, supervisor, todoID string) {
	if sessionID != "" {
		p.sessions[sessionID] = true
	}
	if supervisor != "" && todoID == "" {
		p.sessions[supervisor] = true
	}
	if todoID != "" {
		p.todos[todoID] = true
	}
}

// HasSession reports whether sessionID has a pending interaction or owner wait that holds it back.
func (p PendingSnapshot) HasSession(sessionID string) bool { return p.sessions[sessionID] }

// HasTodo reports whether todoID is directly held by an owner wait.
func (p PendingSnapshot) HasTodo(todoID string) bool { return p.todos[todoID] }

// HasTodoCard reports whether todoID or planID matches a held to-do wait or a pending interaction's tool input.
func (p PendingSnapshot) HasTodoCard(todoID, planID string) bool {
	if p.todos[todoID] {
		return true
	}
	for _, ix := range p.cards {
		if len(ix.ToolInput) == 0 {
			continue
		}
		raw := string(ix.ToolInput)
		if (todoID != "" && strings.Contains(raw, todoID)) || (planID != "" && strings.Contains(raw, planID)) {
			return true
		}
	}
	return false
}
