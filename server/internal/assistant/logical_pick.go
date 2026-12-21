package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
)

type logicalPickStore interface {
	logicalhistory.LogicalConversationStore
	SetConversationPick(context.Context, string, string, int64, db.ConversationPick) error
}

func (s *Service) logicalExecutionMachine(ctx context.Context, machine, session string) string {
	return convswitch.ExecutionMachine(ctx, s.store(), machine, session)
}
func (s *Service) logicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	return convswitch.PickConversation(ctx, s.store(), machine, session)
}
func (s *Service) logicalUpdatePick(ctx context.Context, session string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) (bool, error) {
	st, ok := s.store().(logicalPickStore)
	if !ok {
		return false, nil
	}
	rows, err := convswitch.PickRows(ctx, st, session)
	if err != nil {
		return true, err
	}
	for _, c := range rows {
		if c.SessionID != session {
			continue
		}
		a, ok := c.Active()
		if !ok || a.Ordinal == 1 {
			return false, nil
		}
		route := c.Route(a.ID)
		old := models.ModelPick{MachineID: c.MachineID, Launcher: a.Launcher, Model: a.Model, Effort: a.Effort, Runtime: route.Runtime, Channel: route.Channel}
		next, changed := change(old, true)
		if !changed {
			return true, nil
		}
		picked := next != nil
		if next == nil {
			cfg := s.settings(ctx)
			follows := cfg.Main != "" && session == cfg.Main && cfg.mainRouteMachine() == c.MachineID || s.supervisionRoleOf(ctx, session).IsLeader() || s.isBackground(ctx, session) || s.isTaskConversation(ctx, c.MachineID, session) || s.startedByTask(session) || s.models().FollowsDefaults(ctx, c.MachineID, session) || models.FollowDefaultsReset(ctx)
			r := s.models().ResetLogicalPick(ctx, s.conversationModelPurpose(ctx, c.MachineID, session), follows, c.MachineID, a.MachineID, a.Launcher, a.Engine, route.Runtime, route.Channel, func(l string) (string, error) {
				t, err := s.logicalTarget(ctx, a.MachineID, l)
				return t.Engine, err
			})
			next = &r
		}
		if next.MachineID != c.MachineID {
			return true, db.ErrConversationEpoch
		}
		if picked || next.Launcher != a.Launcher {
			target, err := s.logicalTarget(ctx, a.MachineID, next.Launcher)
			if err != nil {
				return true, err
			}
			if target.Engine != a.Engine || s.models().LeavesPrivateProfile(ctx, old, *next) {
				return true, logicalRefusal(ctx, "explicit_switch_required") // a handoff, never a pick every send refuses
			}
		}
		if err = st.SetConversationPick(ctx, c.MachineID, session, c.Epoch, db.ConversationPick{Switch: models.SwitchPick(ctx), Launcher: next.Launcher, Runtime: next.Runtime, Channel: next.Channel, Model: next.Model, Effort: next.Effort}); err != nil {
			return true, err
		}
		if picked {
			s.models().DropFollowMark(ctx, session) // a model picked again: it no longer follows the defaults
		}
		s.logicalHistory().LogicalChanged()
		s.publish(ctx)
		s.resumeSetupRelays(ctx, "", session, true)
		return true, nil
	}
	return false, nil
}
