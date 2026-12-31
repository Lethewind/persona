package assistant

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/healthtell"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistant/workouts"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/healthhost"
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// healthTell constructs Tell Health lazily, including for services built as test literals.
func (s *Service) healthTell() *healthtell.Component {
	if c := s.healthTells.Load(); c != nil {
		return c
	}
	s.healthTells.CompareAndSwap(nil, assembly.NewHealthTell(s, s, assembly.HealthTellPorts{
		HealthDisabled: func() bool { return !s.healthOn() },
		MachineID:      func(ctx context.Context) string { return s.settings(ctx).MachineID },
		NoteReportTurn: func(session string) { s.fleet.done.NoteReportTurn(session, time.Now()) },
		SendText: func(ctx context.Context, ref SessionRef, text, clientMsgID string) error {
			params, err := s.SendParams(ctx, SendParams{MachineID: ref.MachineID, SessionID: ref.SessionID,
				Params: map[string]any{"session_id": ref.SessionID, "text": text, "client_msg_id": clientMsgID}})
			if err != nil {
				return rpc.NotSent(err)
			}
			return s.sendOnce(ctx, ref.MachineID, params)
		},
		StartUserSignedIn: func(ctx context.Context, p StartParams) (proto.Session, error) {
			return s.startUserWith(ctx, p, s.startSignedIn)
		},
		TrainingChatOpen: s.healthTrainingChatOpen,
		UserSpoke:        s.UserSpoke,
	}))
	return s.healthTells.Load()
}

// workouts makes the stateless workout-upload component on each use; its ports read the current Health layer and
// schedule.
func (s *Service) workouts() *workouts.Component {
	return assembly.NewWorkouts(s, s, assembly.WorkoutsPorts{
		HealthWorkoutReport:   s.healthTell().WorkoutReport,
		HealthClaimed:         s.healthClaimed,
		HealthWorkoutsBlocked: func(ctx context.Context) bool { return healthhost.WorkoutsBlocked(s.healthProjection(ctx, false)) },
		HealthExtensions:      func() any { return healthhost.NewClaimedWorkouts(s.ext, s.workouts(), s.schedule()) },
		LockedSchedule:        func(ctx context.Context) (*schedule.Schedule, error) { return s.schedule().LockedSchedule(ctx) },
		SaveLocked:            func(sc *schedule.Schedule, tasks []schedule.Task) error { return s.schedule().SaveLocked(sc, tasks) },
	})
}

// healthBridge builds the CLAIMED plugin's host-action bridge on demand; it owns no Service field.
func (s *Service) healthBridge() *healthtell.Bridge {
	return healthtell.NewBridge(s.healthTell(), s.workouts(), func(ctx context.Context) assistantwire.HealthStateResult {
		hello := s.hello(ctx)
		return assistantwire.HealthStateResult{
			Enabled: s.healthOn(), Claimed: s.healthClaimed(ctx), Standby: hello.Assistant.Standby,
			Quiet: hello.QuietPush, Timezone: s.settings(ctx).Zone.Name(),
			LegacyOngoingChat: s.healthTell().LegacyOngoingChat(ctx),
		}
	})
}

// HealthBridgeForTest exposes the CLAIMED plugin host-action bridge to external integration tests.
func (s *Service) HealthBridgeForTest() *healthtell.Bridge { return s.healthBridge() }

func (s *Service) healthTrainingChatOpen(ctx context.Context, machine, session string, ongoing bool) bool {
	if s.conversationAvailable(ctx, machine, session) != nil {
		return false
	}
	if ongoing {
		row, ok := s.session(ctx, machine, session)
		target := cmp.Or(string(row.ExecutionMachineID()), machine)
		_, installed := s.device(ctx, target)
		archived, err := s.archive().Snapshot(ctx)
		return ok && installed && err == nil && !archived.Has(session) &&
			row.Assistant && row.Space == SpaceHealth && !row.Archived && !row.IsDeleted()
	}
	_, ok := s.schedule().TaskSourceCwd(ctx, schedule.Task{Space: SpaceHealth, MachineID: machine, SessionID: session})
	return ok
}

// The health space (docs/assistant/health.md, #2691): conversations about health run in a directory of their own so
// their instructions, memory, and default privacy categories stay scoped to the space.

// SpaceHealth is the health space's name (Session.Space, StartParams.Space, ?space=).
const SpaceHealth = identity.SpaceHealth

// healthRel is this manager's health space directory on a machine, relative to its home (node assistant.prepare):
// health for the built-in manager, health-<id> for another (identity.HealthDirName), in the state directory, spelled as
// assistantRel is.
func (s *Service) healthRel() string { return path.Join(compat.StateDir, identity.HealthDirName(s.id)) }

// healthCwd is this manager's health space directory on d, or "" while d has not reported its home.
func (s *Service) healthCwd(d Device) string {
	return identity.StateDirOn(d.Home, d.DataDir, identity.HealthDirName(s.id))
}

// healthPrompt is what the health space's CLAUDE.md for machine here is rendered from (prompts/assistant/health_claude_md.md).
func (s *Service) healthPrompt(ctx context.Context, here string) prompts.AssistantHealthClaudeMD {
	hello := s.hello(ctx)
	d := prompts.AssistantHealthClaudeMD{AutoCompact: s.automaticCompactPolicy(ctx), Owner: strings.TrimSpace(hello.Owner), Assistant: hello.AssistantName, Notes: s.notes(ctx), Language: answerLanguage(hello.Locale)}
	if name := identity.HealthDirName(s.id); name != identity.SpaceHealth {
		d.HealthDir = name // another manager's own space (the built-in's is the template's default)
	}
	devices := s.devices(ctx)
	if i := slices.IndexFunc(devices, func(d Device) bool { return d.ID == here }); i >= 0 {
		if cwd := s.assistantCwd(devices[i]); cwd != "" {
			d.StateDir = path.Dir(cwd)
		}
	}
	return d
}

// spaceNotice is what a push or a channel says for a conversation of the health space: that there is news, not the
// news.
func spaceNotice(l i18n.Lang) (title, body string) {
	return i18n.T(l, "assistant-health.notice_title"), i18n.T(l, "assistant-health.notice_body")
}

func (s *Service) Claimed(ctx context.Context) bool { return s.healthClaimed(ctx) }
func (s *Service) ClaimSpaceKnown(ctx context.Context, m, n string) (string, bool) {
	return s.callerSpaceKnown(ctx, m, n, false)
}
func (s *Service) ClaimGuest(ctx context.Context, m, n string) (bool, error) {
	_, g, e := s.guestOf(ctx, m, n)
	return g, e
}
func (s *Service) ClaimVisitor(ctx context.Context, m, n string) string { return s.visitor(ctx, m, n) }
func (s *Service) ClaimViewStore() views.ViewStore                      { st, _ := s.store().(views.ViewStore); return st }
func (s *Service) ClaimToolSource() any                                 { return s.ext }
func (s *Service) ClaimConversationEvent(ctx context.Context, c string, ev assistantwire.AssistantViewEvent) {
	s.conversationEvent(ctx, c, ev)
}
func (s *Service) ClaimCardShown(ctx context.Context, card assistantwire.StrengthCard) {
	s.healthCardShown(ctx, card)
}
