package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"slices"
	"strings"
)

// switchAllConversation tells Switch all models sid's title, role and default purpose.
func switchAllConversation(s *Service, ctx context.Context, machine, sid string) (string, assistantwire.ModelConversationRole, string) {
	cfg := s.settings(ctx)
	role, title := assistantwire.ModelConversationRoleOther, ""
	switch {
	case cfg.Main != "" && sid == cfg.Main:
		role, title = assistantwire.ModelConversationRoleMain, mainTitle
	case s.isLeader(ctx, sid):
		role = assistantwire.ModelConversationRoleSupervisor
		if n := s.leaderNames(ctx, []string{sid})[sid]; n != sid {
			title = n
		}
	default:
		if titles, ok := s.titles.Snapshot(); ok {
			title = strings.TrimSpace(titles[sid].Title())
		}
	}
	if title == "" {
		if c, ok := s.session(ctx, s.conversationMachine(ctx, sid, machine), sid); ok {
			title = usableChatTitle(c)
		}
	}
	return title, role, s.conversationModelPurpose(ctx, machine, sid)
}

// directionLeads lists the saved leader ids without the main conversation, in order. It reuses the registered
// task-workspace settings projection rather than reading Leaders again.
func directionLeads(s *Service, ctx context.Context) []string {
	cfg := s.settings(ctx)
	_, leaders := cfg.hasTaskWorkspaceSettings()
	var out []string
	for _, id := range leaders {
		if id != "" && id != cfg.Main && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// taskPinDirection is the direction lead plan task t follows, or "" for neither.
func (s *Service) taskPinDirection(ctx context.Context, t *PlanTask) string {
	if id := strings.TrimSpace(t.DirectionID); id != "" {
		return id
	}
	if id := s.taskDirection(ctx, t); s.isLeader(ctx, id) {
		return id
	}
	return ""
}

// callerDirection is the direction lead an Agent started by conversation self is for: self, when it is a lead.
func (s *Service) callerDirection(ctx context.Context, self string) string {
	if s.isLeader(ctx, self) {
		return self
	}
	return ""
}

// leadPinPick is a direction lead's pin when it has no model of its own and runs the same kind of agent in place.
func (s *Service) leadPinPick(ctx context.Context, machine, sid string) (models.ModelPick, bool) {
	if !s.isLeader(ctx, sid) {
		return models.ModelPick{}, false
	}
	l, model, effort, ok := s.models().DirectionPinLauncher(ctx, sid)
	if !ok {
		return models.ModelPick{}, false
	}
	if _, own, err := s.models().ReadModelPick(ctx, machine, sid); err != nil || own {
		return models.ModelPick{}, false
	}
	row, known := s.session(ctx, machine, sid)
	return convswitch.PlanLeadPin(machine, s.logicalExecutionMachine(ctx, machine, sid), row, known, l, model, effort,
		func(on, name string) string {
			return s.models().LauncherAgent(models.WithUnhidden(ctx, name), on, name)
		},
		func() bool { return s.logicalHistory().LogicalAdapterPick(ctx, machine, row, l) == nil }, s.models().LauncherLeavesProfile(ctx))
}

func (s *Service) logicalLeadPinPick(ctx context.Context, machine, sid, execMachine, curLauncher, curEngine, curModel string) (models.ModelPick, bool) {
	if !s.isLeader(ctx, sid) {
		return models.ModelPick{}, false
	}
	l, model, effort, ok := s.models().DirectionPinLauncher(ctx, sid)
	if !ok {
		return models.ModelPick{}, false
	}
	return convswitch.PlanLogicalLeadPin(machine, execMachine, curLauncher, curEngine, curModel, l, model, effort,
		func(on, name string) string {
			return s.models().LauncherAgent(models.WithUnhidden(ctx, name), on, name)
		},
		func(on, name string) (string, error) {
			return s.segmentEngine(ctx, on)(name)
		}, s.models().LauncherLeavesProfile(ctx))
}
