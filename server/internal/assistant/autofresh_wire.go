package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autofresh"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Idle rotation and failed compactions share the switch book's Rotations.
// The component can be rebuilt on each use, even on a Service created by a test.
func (s *Service) autoFresh() *autofresh.Component { return autofresh.New(autofreshHost{s, s}) }

// autoFreshSegmentLoop is the rotation's minute loop, which service_run.go starts.
func (s *Service) autoFreshSegmentLoop(ctx context.Context) { s.autoFresh().Loop(ctx) }

func readAutoFreshSegmentConfig(file string) (segmentrotate.Config, error) {
	if file == "" {
		return segmentrotate.Config{}, nil
	}
	c, err := readOwnConfig(file)
	if err != nil {
		return segmentrotate.Config{}, err
	}
	if c.Assistant == nil || c.Assistant.AutoFreshSegment == nil {
		return segmentrotate.Config{}, nil
	}
	return *c.Assistant.AutoFreshSegment, nil
}

func (s *Service) autoFreshSegmentPolicy() segmentrotate.Policy {
	book := s.convswitch().Rotations()
	if override, ok := book.OverridePolicy(); ok {
		return override
	}
	v, ok := s.savedSettings(s.runCtx())
	if !ok {
		return segmentrotate.Policy{}
	}
	policy, err := s.autoFreshSegmentPolicyFor(v.AutoFreshSegment)
	if err != nil {
		if book.NoteConfigWarning(err.Error()) {
			s.logf("assistant: auto_fresh_segment disabled due to invalid config: %v", err)
		}
		return segmentrotate.Policy{}
	}
	book.NoteConfigWarning("")
	return policy
}

// autofreshHost is the rotation's Host: the Service it forwards to, held in a field (platform_host.go says why).
type autofreshHost struct {
	platform.Base
	s *Service
}

var _ autofresh.Host = autofreshHost{}

func (h autofreshHost) ConversationSwitchBusy(machine string, id string, row proto.Session) bool {
	return h.s.conversationSwitchBusy(machine, id, row)
}

func (h autofreshHost) Convswitch() *convswitch.Component { return h.s.convswitch() }

func (h autofreshHost) ExecutionNow(machine string, row proto.Session, c *db.LogicalConversation) models.ConversationExecution {
	return models.ExecutionNow(machine, row, c)
}

func (h autofreshHost) HasPendingMainInteraction(machine string, sid string) bool {
	return h.s.autoCompact().HasPendingInteraction(machine, sid)
}

func (autofreshHost) HistoryTimeout() time.Duration { return historyTimeout }

func (h autofreshHost) IsGuest(ctx context.Context, machine string, session string) bool {
	return h.s.isGuest(ctx, machine, session)
}

func (h autofreshHost) IsStopping() bool { return h.s.isStopping() }

func (h autofreshHost) IsZeroTurnPreparedSegment(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	return h.s.logicalHistory().IsZeroTurnPreparedSegment(ctx, c, seg)
}

func (h autofreshHost) LogicalHistory() *logicalhistory.Component { return h.s.logicalHistory() }

func (h autofreshHost) MainAutoCompact() *maincompact.Book { return &h.s.mainAutoCompact }

func (h autofreshHost) MeetingTurnNow(machine string, session string) bool {
	return h.s.meetingTurnNow(machine, session)
}

func (h autofreshHost) Models() *models.Component { return h.s.models() }

func (h autofreshHost) Policy() segmentrotate.Policy { return h.s.autoFreshSegmentPolicy() }

func (h autofreshHost) QueuedFor(id string) int { return h.s.queuedFor(id) }

// Roles reads the main conversation, its route's machine and the leaders from the settings.
func (h autofreshHost) Roles(ctx context.Context) autofresh.Roles {
	cfg := h.s.settings(ctx)
	return autofresh.NewRoles(cfg.Main, cfg.mainRouteMachine(), h.s.supervisors(ctx).ActiveIDs(ctx))
}

// Rotates reads the policy from the settings as they are now, without the tests' override autoFreshSegmentPolicy
// honours, as the receipt always has.
func (h autofreshHost) Rotates(ctx context.Context, machine string, sid string) bool {
	v := h.s.settings(ctx)
	policy, err := h.s.autoFreshSegmentPolicyFor(v.AutoFreshSegment)
	return err == nil && policy.Enabled() && policy.AllowsSession(sid, isMainSession(v, machine, sid), h.s.supervisionRoleOf(ctx, sid).IsLeader())
}

func (h autofreshHost) SegmentsEnabled(ctx context.Context) bool { return h.s.segmentsEnabled(ctx) }

// TargetMachine leaves out an outside or ended direction (directionOf), else asks directionMachine, which answers the
// main conversation's route machine for the main conversation.
func (h autofreshHost) TargetMachine(ctx context.Context, sid string) string {
	if d := h.s.directionOf(sid); d != nil && (d.Outside != nil || d.EndedAt != nil) {
		return ""
	}
	return h.s.directionMachineNow(ctx, sid)
}
