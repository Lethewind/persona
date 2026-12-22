package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var agentKnowledgeToolNames = []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead}

// NotesEnabled reports whether dispatched Agents get the owner's working rules; unset is off.
func (v Settings) NotesEnabled() bool { return settings.BoolOn(v.AgentNotesDispatch) }

// NotesBudget is the full-text budget for those rules; unset or out of range is 8 KiB.
func (v Settings) NotesBudget() int {
	return settings.AgentNotesDispatchBudget(v.AgentNotesDispatchBytes)
}

func isPrivateKnowledgeTool(name string) bool {
	return knowledge.IsFolderTool(name) || slices.Contains(agentKnowledgeToolNames, name)
}

// Discovery and direct calls both require a manager-tracked task link. Work machines
// and guests are refused earlier by the node MCP entry points. A logical
// conversation can run on a different physical computer from its task link.
func (s *Service) agentKnowledgeAllowed(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" || !s.knowledge.On(ctx) {
		return false
	}
	_, linked := s.taskOf(ctx, s.canonical(machine), session)
	return linked
}

func (s *Service) agentKnowledgeDestination(ctx context.Context, machine string) bool {
	// Current hubs have one fleet. Older peers can still name legacy work destinations.
	return machine != "" && s.knowledge.On(ctx) && !s.machinePending(ctx, machine) &&
		!slices.ContainsFunc(s.hello(ctx).Assistant.WorkMachines, func(work string) bool { return s.sameMachine(machine, work) })
}

func (s *Service) withAgentNotes(ctx context.Context, m Device, cwd, todoID string, named []string, prompt string) string {
	if todo, _ := s.todoNow(todoID); s.agentKnowledgeDestination(ctx, m.ID) && s.visitorTodo(ctx, todoID) == "" { // its project's note counts as named; a visitor's Agent gets none
		return s.knowledge.AppendAgentNotes(ctx, m, cwd, todo.Project, named, s.settings(ctx).NotesBudget(), repoLookup, prompt)
	}
	return prompt
}
