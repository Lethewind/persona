package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/checkpointfork"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The checkpoint list and worktree fork routes live in internal/assistant/checkpointfork (Labs:
// workspace_checkpoint_rewind); *Service supplies its thin Host.
type checkpointForkHost struct{ *Service }

func (h checkpointForkHost) CheckStopLossStart(ctx context.Context, todoID, machine, launcher, model string) error {
	return checkStopLossStart(h.Service, ctx, todoID, machine, launcher, model)
}

func (s *Service) sessionCheckpointRoutes() { checkpointfork.Routes(s.handle, checkpointForkHost{s}) }
func (s *Service) checkpointFork() *checkpointfork.Component {
	return checkpointfork.Shared(checkpointForkHost{s})
}
func (s *Service) LabsOn(ctx context.Context) (rewind, roles bool) {
	v, _ := s.settingsLastGood(ctx)
	return v.workspaceCheckpointRewindOn(), v.collaborationRolesOn()
}
func (s *Service) ResolveRoleLaunch(ctx context.Context, machine, role string) (checkpointfork.RoleLaunch, error) {
	pick, err := s.models().PickTierCandidate(ctx, role, models.TierFacts{Machine: machine, TaskDispatch: true})
	if err != nil {
		return checkpointfork.RoleLaunch{}, err
	}
	t := pick.Tier
	return checkpointfork.RoleLaunch{Launcher: t.Launcher, Runtime: t.Runtime, Channel: t.Channel, Model: t.Model, Effort: t.Effort, Orchestrator: t.Orchestrator, ReadOnly: t.Readonly}, nil
}
func (s *Service) LinkTodoAgent(ctx context.Context, todoID, machine, session, title, cwd, agent string) error {
	return s.linkTodoAgent(ctx, todoID, machine, session, title, cwd, agent)
}
func (s *Service) CanonicalMachine(machine string) string { return s.canonical(machine) }
func (s *Service) Forks(ctx context.Context, machine, session string) (bool, bool) {
	role, ok := s.toolVisibilityRole(ctx, machine, session)
	return ok && (role == assistantwire.ToolRoleMain || role == assistantwire.ToolRoleLeader), s.visitor(ctx, machine, session) == ""
}
