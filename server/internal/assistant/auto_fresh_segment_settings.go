package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autofresh"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// autoFresh is the idle rotation. It holds no state of its own: its book is the conversation switch book's Rotations,
// so each use can make it, also on a Service a test builds as a literal.
func (s *Service) autoFresh() *autofresh.Component {
	return assembly.NewAutoFresh(s, assembly.AutoFreshPorts{
		ConversationSwitchBusy: s.logicalHistory().ConversationSwitchBusy,
		Convswitch:             s.convswitch,
		HasPendingMainInteraction: func(machine, sid string) bool {
			return s.autoCompact().HasPendingInteraction(machine, sid)
		},
		HistoryTimeout:  func() time.Duration { return historyTimeout },
		IsGuest:         s.isGuest,
		IsStopping:      s.isStopping,
		LogicalHistory:  s.logicalHistory,
		MainAutoCompact: &s.mainAutoCompact,
		MeetingTurnNow:  s.meetingHooks().TurnNow,
		Models:          s.models,
		Policy:          s.autoFreshSegmentPolicy,
		QueuedFor:       s.queuedFor,
		Roles:           s.autoFreshRoles,
		Rotates:         s.autoFreshRotates,
		SegmentsEnabled: s.segmentsEnabled,
		TargetMachine:   s.autoFreshTargetMachine,
	})
}

func readAutoFreshSegmentConfig(file string) (segmentrotate.Config, error) {
	if file == "" {
		return segmentrotate.Config{}, nil
	}
	c, err := ownconfig.Read(file, maxSupervisionBatchMinutes)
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
	policy, err := s.autoFreshSegmentPolicyFor(v.FreshSegment)
	if err != nil {
		if book.NoteConfigWarning(err.Error()) {
			s.logf("assistant: auto_fresh_segment disabled due to invalid config: %v", err)
		}
		return segmentrotate.Policy{}
	}
	book.NoteConfigWarning("")
	return policy
}

// autoFreshRoles reads the main conversation, its route's machine and the leaders from the settings.
func (s *Service) autoFreshRoles(ctx context.Context) autofresh.Roles {
	cfg := s.settings(ctx)
	return autofresh.NewRoles(cfg.Main, cfg.mainRouteMachine(), s.supervisors(ctx).ActiveIDs(ctx))
}

// autoFreshRotates reads the policy from the settings as they are now, without the tests' override
// autoFreshSegmentPolicy honours, as the receipt always has.
func (s *Service) autoFreshRotates(ctx context.Context, machine string, sid string) bool {
	v := s.settings(ctx)
	policy, err := s.autoFreshSegmentPolicyFor(v.FreshSegment)
	return err == nil && policy.Enabled() && policy.AllowsSession(sid, isMainSession(v, machine, sid), s.supervisionRoleOf(ctx, sid).IsLeader())
}

// autoFreshTargetMachine leaves out an outside or ended direction, else asks directionMachine, which
// answers the main conversation's route machine for the main conversation.
func (s *Service) autoFreshTargetMachine(ctx context.Context, sid string) string {
	if d := s.directions().Of(sid); d != nil && (d.Outside != nil || d.EndedAt != nil) {
		return ""
	}
	return s.directionMachineNow(ctx, sid)
}

func (s *Service) autoFreshSegmentPolicyFor(saved segmentrotate.Settings) (segmentrotate.Policy, error) {
	file, err := readAutoFreshSegmentConfig(s.repositoryConfig)
	if err != nil {
		return segmentrotate.Policy{}, err
	}
	return saved.Policy(file)
}

func (s *Service) autoFreshSegmentView(saved segmentrotate.Settings) *assistantwire.AutoFreshSegmentSettings {
	p, err := s.autoFreshSegmentPolicyFor(saved)
	if err != nil {
		return nil
	}
	return segmentrotate.FreshSegmentSettings(p)
}

func (s *Service) applyAutoFreshSegment(v *Settings, patch assistantwire.AutoFreshSegmentPatch) (segmentrotate.Policy, error) {
	file, err := readAutoFreshSegmentConfig(s.repositoryConfig)
	if err != nil {
		return segmentrotate.Policy{}, fmt.Errorf("%w: %v", segmentrotate.ErrAutoFreshSegmentPatch, err)
	}
	return v.FreshSegment.Apply(file, patch)
}

func (s *Service) autoFreshSegmentSetting(actions []string) ownSetting {
	return ownSetting{
		Setting:   settings.ManagerEntry(settings.AutoFreshSegmentKey, actions),
		cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_auto_fresh_segment") },
		get: func(ctx context.Context) (string, error) {
			p, err := s.autoFreshSegmentPolicyFor(s.settings(ctx).FreshSegment)
			return string(reversibleSettingJSON(segmentrotate.FreshSegmentValues(p))), err
		},
		set: s.setAutoFreshSegment,
	}
}

func (s *Service) setAutoFreshSegment(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	patch, err := segmentrotate.DecodeAutoFreshSegmentPatch(raw)
	if err != nil {
		return nil, err
	}
	v := s.settings(ctx)
	before, err := s.autoFreshSegmentPolicyFor(v.FreshSegment)
	if err != nil {
		return nil, err
	}
	after, err := s.applyAutoFreshSegment(&v, patch)
	if err != nil {
		return nil, err
	}
	describe := func(l i18n.Lang, p segmentrotate.Policy) string {
		return i18n.T(l, "assistant-settings_tool.describe_auto_fresh_segment", i18n.Args{
			"state":   i18n.T(l, map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}[p.Enabled()]),
			"minutes": p.IdleMinutes(), "count": p.MinCompactions(),
			"items": p.MaxItems(), "tokens": p.MaxTokens(),
		})
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return idleRotationChangeText(l, "auto_fresh_segment", describe(l, before), describe(l, after))
		},
		apply: func(ctx context.Context) (string, error) {
			_, err := s.updateSettings(ctx, func(v *Settings) error {
				current, err := s.autoFreshSegmentPolicyFor(v.FreshSegment)
				if err != nil {
					return err
				}
				if segmentrotate.FreshSegmentValues(current) != segmentrotate.FreshSegmentValues(before) {
					return i18n.Err("assistant-settings_tool.auto_fresh_segment_changed")
				}
				_, err = s.applyAutoFreshSegment(v, patch)
				return err
			})
			if err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return i18n.T(s.lang(ctx), "assistant-settings_tool.auto_fresh_segment_saved"), nil
		},
	}, nil
}
