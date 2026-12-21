package assistant

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/db"
)

// followAcrossAgents: assistant.follow_defaults_across_agents is on.
func (s *Service) followAcrossAgents(ctx context.Context) bool {
	v := s.settings(ctx).FollowDefaultsAcrossAgents
	return v != nil && *v
}

// followHandoffOn: a conversation on another kind of agent can be handed off to its defaults' launcher, which takes
// both the setting and conversation segments (a handoff is a segment switch). Switch all models and followHandoff ask
// the same question, so a conversation is never made to follow defaults it could not be handed off to (#30176 review).
func (s *Service) followHandoffOn(ctx context.Context) bool {
	return s.followAcrossAgents(ctx) && s.segmentsEnabled(ctx)
}

// FollowAcrossAgents tells Switch all models whether a conversation on another kind of agent can follow the defaults.
func (h modelsHost) FollowAcrossAgents(ctx context.Context) bool { return h.s.followHandoffOn(ctx) }

// followHandoff hands conversation sid on machine off to its defaults' launcher when they run another kind of agent.
func (s *Service) followHandoff(ctx context.Context, machine, sid string, p map[string]any) bool {
	if !s.followHandoffOn(ctx) {
		return false
	}
	var c *db.LogicalConversation
	if st, ok := s.store().(logicalhistory.LogicalConversationStore); ok {
		var err error
		if c, err = st.LogicalConversation(ctx, machine, sid); err != nil {
			return false
		}
	}
	binding, err := s.models().ReadBinding(ctx, s.conversationModelPurpose(ctx, machine, sid))
	if err != nil {
		return false
	}
	row, known := s.session(ctx, machine, sid)
	text, _ := p["text"].(string)
	now := time.Now()
	handoffs := s.logicalHistory().FollowHandoffs()
	req, ok := convswitch.PlanFollowHandoffWithSource(machine, sid, row, known, c, binding.Effective(), sharedelegation.HasOwnerMessageContent(text, p["images"]), now, handoffs,
		func(on, l string) string { return s.models().LauncherAgent(models.WithUnhidden(ctx, l), on, l) },
		func(on, l string) string { return s.models().LauncherRuntimeSource(models.WithUnhidden(ctx, l), on, l) })
	if !ok {
		return false
	}
	switch _, err = s.beginLogicalSwitchWithBinding(ctx, machine, sid, req, &binding); {
	case isLogicalRefusal(err, "busy") || errors.Is(err, db.ErrConversationSwitchBusy):
		s.logf("[%s] %s: busy, handing it off to %s on a later message", machine, short(sid), req.Launcher)
		return false
	case err != nil:
		handoffs.Note(sid, req.Launcher, now, true)
		s.logf("assistant: %s keeps its agent: handing it off to %s failed: %v", short(sid), req.Launcher, err)
		return false
	}
	handoffs.Note(sid, req.Launcher, now, false)
	s.logf("[%s] %s follows the defaults onto %s: handed off with this message", machine, short(sid), req.Launcher)
	return true
}

func (s *Service) followHandoffEnded(c *db.LogicalConversation, op *db.ConversationSwitch, reason string) {
	if c == nil {
		return
	}
	if target, ok := convswitch.FollowHandoffEndedTarget(op); ok {
		s.logicalHistory().FollowHandoffs().Note(c.SessionID, target, time.Now(), true)
		s.logf("assistant: %s keeps its agent: handing it off to %s ended: %s", short(c.SessionID), target, strings.TrimSpace(reason))
	}
}
