package assistant

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/topics"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The conversation topics component's side of the root package (internal/assistant/topics): the component on first
// use, its Host, what the topics read of the settings and the conversations' spaces, which errors of a history read
// say the history is not ready yet, and the names profile.go keeps. The topics' reads of the to-do and direction state
// are the conversation_topics_todo_*.go files.
func (s *Service) topics() *topics.Component {
	if c := s.topicsComponent.Load(); c != nil {
		return c
	}
	s.topicsComponent.CompareAndSwap(nil, topics.New(topicsHost{s, s, s}, topics.WithExtensionSource(func() any { return s.ext }), topics.WithSpaceHidden(s.extensionHides), topics.WithSpaceDomain(func(ctx context.Context, space string) string { return s.spaceProfile(ctx, space).Domain }), topics.WithOutwardReader(s.outwardReader)))
	return s.topicsComponent.Load()
}

// topicsHost is the topics component's Host: the Service it forwards to, held in a field (platform_host.go says why).
type topicsHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ topics.Host = topicsHost{}

func (h topicsHost) ConversationLink(session, machine string) string {
	return h.s.logicalHistory().ConversationLink(session, machine, h.s.id)
}

func (h topicsHost) AutoOn(ctx context.Context) bool { return h.s.conversationTopicsAutoOn(ctx) }

func (h topicsHost) ContextOn(ctx context.Context) bool { return h.s.conversationTopicsContextOn(ctx) }

func (h topicsHost) ConversationEvent(ctx context.Context, conversation string, ev any) {
	h.s.conversationEvent(ctx, conversation, ev)
}

func (h topicsHost) HistoryEligible(ctx context.Context, machine string, sid string) bool {
	return h.s.historyEligible(ctx, machine, sid)
}

func (h topicsHost) HistorySession(ctx context.Context, machine string, sid string) (proto.Session, bool) {
	return h.s.historySession(ctx, machine, sid)
}

func (h topicsHost) IsBackgroundSession(ctx context.Context, id string) bool {
	return h.s.isBackgroundSession(ctx, id)
}

func (h topicsHost) IsGuest(ctx context.Context, machine string, session string) bool {
	return h.s.isGuest(ctx, machine, session)
}

func (h topicsHost) KnowledgeModel() topics.JSONModel { return h.s.models().PurposeModel("kb") }

func (h topicsHost) LogicalChanged() { h.s.logicalHistory().LogicalChanged() }

func (h topicsHost) LogicalConversationSpace(ctx context.Context, c *db.LogicalConversation) (string, bool) {
	return h.s.logicalHistory().LogicalConversationSpace(ctx, c)
}

func (h topicsHost) LogicalFullItem(ctx context.Context, c *db.LogicalConversation, method string, p historyParams) (json.RawMessage, error) {
	return h.s.logicalFullItem(ctx, c, method, p)
}

func (h topicsHost) LogicalHistoryPage(ctx context.Context, st topics.LogicalStore, c *db.LogicalConversation, p historyParams) (historyPage, error) {
	return h.s.logicalHistoryPage(ctx, st, c, p)
}

func (h topicsHost) NoteSpace(ctx context.Context, machine string, id string, row proto.Session, listed bool) bool {
	return h.s.conversationTopicNoteSpace(ctx, machine, id, row, listed)
}

func (h topicsHost) Persistent(ctx context.Context, machine string, id string) bool {
	return h.s.conversationTopicBoardPersistent(ctx, machine, id)
}

func (h topicsHost) PhysicalAliases(machine string) []string { return h.s.physicalAliases(machine) }

func (h topicsHost) PhysicalHistoryCall(ctx context.Context, machine string, method string, p any, out any) error {
	return h.s.physicalHistoryCall(ctx, machine, method, p, out)
}

func (h topicsHost) PhysicalSameMachine(a string, b string) bool {
	return h.s.physicalSameMachine(a, b)
}

func (h topicsHost) RecoverySpace(ctx context.Context, p ContextParams) (string, bool) {
	return h.s.conversationTopicsRecoverySpace(ctx, p)
}

func (h topicsHost) RequestMachine(ctx context.Context, id string) string {
	return h.s.conversationTopicRequestMachine(ctx, id)
}

func (h topicsHost) SourceExecutionIdentity(ctx context.Context, machine string, row proto.Session, listed bool) string {
	if agent := sessionEngineAgent(row); listed && models.AssistantKind(agent) != "" {
		if id := proto.AssistantExecutionIdentity(agent, row.SourceKind, row.SourceInstanceID, row.Launcher); id != "" {
			return id
		}
	}
	launcher := h.s.settings(ctx).Launcher
	agent := h.s.models().LauncherAgent(ctx, machine, launcher)
	return proto.AssistantExecutionIdentity(cmp.Or(models.AssistantKind(agent), "claude"), "", "", launcher)
}

func (h topicsHost) SpaceConversationOnMachine(ctx context.Context, machine string, id string, in *string) (proto.Session, error) {
	return h.s.spaceConversationOnMachine(ctx, machine, id, in)
}

func (h topicsHost) TodoJourney(ctx context.Context, todoID string) (topicprogress.JourneyInput, error) {
	return h.s.conversationTopicTodoJourney(ctx, todoID)
}

func (h topicsHost) TodoOpen(ctx context.Context, todoID string) bool {
	return h.s.conversationTopicTodoOpen(ctx, todoID)
}

func (h topicsHost) TodoViews(ctx context.Context, rows []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection {
	return h.s.conversationTopicTodoViews(ctx, rows)
}

func (h topicsHost) WithRequestDeviceMemo(ctx context.Context) context.Context {
	return withRequestDeviceMemo(ctx)
}

// conversationTopicNoteSpace notes the space machine's conversation id runs in: an assistant conversation's run space,
// from its row as its machine lists it (listed), or the main conversation's. False when it is neither, and nothing
// was noted.
func (s *Service) conversationTopicNoteSpace(ctx context.Context, machine, id string, row proto.Session, listed bool) bool {
	if listed && !row.LogicalPlaceholder && s.isAssistantRow(row) {
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: runSpace(row)}})
		return true
	}
	cfg := s.settings(ctx)
	if id == cfg.Main && machine == cfg.mainRouteMachine() {
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: ""}})
		return true
	}
	return false
}
