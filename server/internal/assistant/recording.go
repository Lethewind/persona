package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordinghost"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The meeting recording module (internal/modules/recording, docs/architecture/core-and-modules.md "Recording"): the
// recordings' routes, meetings attended and transcribed on the hub, their asks, photos, rooms and follow-ups, minutes
// and day recaps. The core reaches it only through internal/recordinghost; s.rec is nil when the module is left out of
// the build (persona_without_recording, persona_core_only) or switched off (the modules row), and then the core
// serves no recording route, announces no meeting capability, offers no meeting tool and runs none of its jobs. The
// methods below keep the names the core called before, with what the core does without the module.
type recordingLayer = recordinghost.Layer

// loadRecording makes the module's layer when the build has the module and the modules row does not switch it off
// (the port asks the switch, moduleswitch, as every provider seam does), before the kernel loads, since the module's
// routes are registered with the knowledge base's (kbRoutes).
func (s *Service) loadRecording() {
	host := recordingHost{s: s, Port: meetingbook.NewPort(s.meetingSession, s.defaultRoomTools)}
	if rec, ok := recordinghost.New(s.moduleSwitch, host, s.recOpts); ok {
		s.rec = rec
	}
}

// recordingWait waits, at most d, for the module's background work to end (the service stops).
func (s *Service) recordingWait(d time.Duration) {
	if s.rec == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := s.rec.Wait(ctx); err != nil {
		s.logf("recording: background work still running at the end: %v", err)
	}
}

var recordingCapabilities = spacework.RecordingCapabilities

func withRecording(caps []string, svc *Service) []string {
	on := recordinghost.InBuild(moduleswitch.Set{})
	if svc != nil {
		on = svc.recordingOn()
	}
	return spacework.FilterRecordingCapabilities(caps, on)
}

// recordingOn says whether the module is loaded.
func (s *Service) recordingOn() bool { return s.rec != nil }

// Model purposes of meetings (models.go lists them).
const (
	purposeMeetingAnswer  = recordingwire.PurposeMeetingAnswer
	purposeMeetingMinutes = recordingwire.PurposeMeetingMinutes
	purposeMeetingRoom    = recordingwire.PurposeMeetingRoom
)

// Origins of a meeting's conversations (proto.Session.Origin): the room, and the follow-up made after the meeting.
// The module writes them (its meeting_room.go names them the same).
const (
	OriginMeeting         = "meeting"
	OriginMeetingFollowup = "meeting_followup"
)

// justMeMsgPrefix starts the client message id of a Just me message (the module's meeting_justme.go sends them).
const justMeMsgPrefix = "just-me-"

// promptSourceUser is a prompt the user typed (a meeting turn's prompt_source).
const promptSourceUser = "user"

// justMeNotice is what a tool that would notify the owner during a Just me turn says instead.
func justMeNotice(l i18n.Lang) string { return i18n.T(l, "assistant-meeting.just_me_notify") }

// meetingSource: send params p carry a message whose source is a meeting.
func meetingSource(p map[string]any) bool {
	src, _ := p["message_source"].(*proto.MessageSource)
	return src != nil && src.Kind == proto.SourceMeeting
}

// recordingAudioSocket is the phone's audio socket; 404 without the module, as an unknown route.
func (s *Service) recordingAudioSocket(w http.ResponseWriter, r *http.Request) {
	if s.rec == nil {
		http.NotFound(w, r)
		return
	}
	s.rec.AudioSocket(w, r)
}

// RecordingCapture is the server-internal meeting capture port; nil without the module.
func (s *Service) RecordingCapture() recordinghost.Capture {
	if s == nil {
		return nil
	}
	return meetingbook.ProjectCaptureWithBridge(recordinghost.CaptureOf(s.rec), s.meetingSession, s.knowledge, s.runCtx, s.defaultRoomTools, s.transcriptionTarget, s.trans, s.writerLease.EnterAudioStream)
}

// RecordingBridge is the independent host-Ports provider for the Manager's UDS bridges; RecordingCapture keeps its
// old nil meaning for callers that ask for the writer.
func (s *Service) RecordingBridge() any {
	if s == nil {
		return nil
	}
	ports := meetingbook.NewRecordingBridgeProvider(s.meetingSession, s.knowledge, s.runCtx, s.defaultRoomTools, s.transcriptionTarget, s.trans, s.writerLease.EnterAudioStream)
	mark := func(machine, session string) (func(), error) { return s.meetingSession().JustMeMarkE(machine, session) }
	return ports.WithC5c2Assistant(meetingbook.NewC5c2Assistant(recordingHost{s: s, Port: meetingbook.NewPort(s.meetingSession, s.defaultRoomTools)}, meetingbook.C5c2Deps{
		Models: s.models, JustMeMarkE: mark,
		EnsureTodo: lifecycle.RecordingSourceTodoEnsurer(func() lifecycle.SettingsReader { return s.store() }), PublishTodo: s.publishSourceTodo,
		ReadTurn: s.readTurn,
	}))
}

func (s *Service) finalPasses(ctx context.Context) {
	if s.rec != nil {
		s.rec.FinalPasses(ctx)
	}
}

// meetingSession is the one resident book, built on first use so a literal Service test works; the module reaches it via SessionPort.
func (s *Service) meetingSession() *meetingsessionapp.Service {
	return meetingbook.LazyService(&s.backgroundComponents.meetingSession, meetingbook.NewDeps(
		recordingHost{s: s}, meetingbook.NowFunc(s.recOpts),
		meetingbook.CanonicalMachine(s.devs), s.sameMachine,
		meetingbook.SaveError(s.logf)))
}

func (s *Service) meetingHooks() meetingbook.Hooks {
	return meetingbook.NewHooks(s.recordingOn, s.meetingSession)
}

// The wrappers keep the pre-domain answer while the module is absent; the guard and no-module error live in Hooks.
func (s *Service) justMeNow(machine, session string) bool {
	return s.meetingHooks().JustMeNow(machine, session)
}
func (s *Service) justMeSent(machine, session string) { s.meetingHooks().JustMeSent(machine, session) }
func (s *Service) justMeStarted(machine, session string, newTurn, woken bool) {
	s.meetingHooks().JustMeStarted(machine, session, newTurn, woken)
}
func (s *Service) justMeEnded(machine, session string, held bool) {
	s.meetingHooks().JustMeEnded(machine, session, held)
}
func (s *Service) meetingTurnNow(machine, session string) bool {
	return s.meetingHooks().TurnNow(machine, session)
}
func (s *Service) meetingTurnStarted(machine, session string, newTurn bool) bool {
	return s.meetingHooks().TurnStarted(machine, session, newTurn)
}
func (s *Service) meetingTurnEnded(machine, session string) bool {
	return s.meetingHooks().TurnEnded(machine, session)
}
func (s *Service) meetingTurnStopped(machine, session string, row proto.Session, restarted bool) bool {
	return s.meetingHooks().TurnStopped(machine, session, row, restarted)
}
func (s *Service) meetingTurnPrompt(machine, session string, p map[string]any) {
	s.meetingHooks().Prompt(machine, session, p)
}
func (s *Service) meetingTurnRunning(ctx context.Context, machine, session string) (bool, error) {
	return s.meetingHooks().TurnRunning(ctx, machine, session)
}
func (s *Service) meetingTurnAgentRunning(ctx context.Context, machine string) (bool, error) {
	return s.meetingHooks().TurnAgentRunning(ctx, machine)
}
func (s *Service) meetingTurnUserSpoke(machine, session string) {
	s.meetingHooks().TurnUserSpoke(machine, session)
}

func (s *Service) meetingRefuses(ctx context.Context, machine, session, name string, assistant bool) (proto.ToolResult, bool) {
	if s.rec == nil {
		return proto.ToolResult{}, false
	}
	return s.rec.MeetingRefuses(ctx, machine, session, name, assistant)
}

func (s *Service) roomRefusesSend(ctx context.Context, machine, session, lang string) error {
	if s.rec == nil {
		return nil
	}
	return s.rec.RoomRefusesSend(ctx, machine, session, lang)
}

func (s *Service) roomToolCall(ctx context.Context, recording, name string, args json.RawMessage) proto.ToolResult {
	if s.rec == nil {
		return proto.TextResult("this meeting is not available now", true)
	}
	return s.rec.RoomToolCall(ctx, recording, name, args)
}

// meetingRoomTools are the meeting rooms' tools; none without the module.
func (s *Service) meetingRoomTools() []proto.Tool {
	if s.rec == nil {
		return nil
	}
	return s.rec.RoomTools()
}

// meetingRoomToolNames are their names; none without the module.
func (s *Service) meetingRoomToolNames() []string {
	if s.rec == nil {
		return nil
	}
	return s.rec.RoomToolNames()
}

// meetingTurnSent marks a meeting batch sent to the session book; without the module it answers the old error.
func (s *Service) meetingTurnSent(machine, session, recording string, persona bool) (time.Time, error) {
	return s.meetingHooks().TurnSent(context.Background(), machine, session, recording, persona)
}
