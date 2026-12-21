package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/larkagentmodel"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The root's side of an existing Lark /agent conversation following its purpose's model
// (internal/assistant/larkagentmodel): the component on each use and its Host, the two origin reads it asks for, which
// read the origin book under its lock (origins.go), and the root's names start.go and logical_calls.go call.

// larkAgentInheritedModelKey marks a send's params whose model the Lark /agent purpose's binding set (start.go and
// logical_calls.go read it).
const larkAgentInheritedModelKey = larkagentmodel.InheritedModelKey

// larkAgentModel is an existing Lark /agent conversation following its purpose's model
// (internal/assistant/larkagentmodel). It holds no state (its batches are the conversation switch book's), so each use
// makes it on the Service, a Service a test builds as a literal too, and the Service gains no field.
func (s *Service) larkAgentModel() *larkagentmodel.Component {
	return larkagentmodel.New(larkagentmodelHost{s, s})
}

// larkAgentFollowsCurrentModel is the first step of a send's model (start.go); the step needs no language.
func (s *Service) larkAgentFollowsCurrentModel(ctx context.Context, machine, sid string, params map[string]any, _ i18n.Lang) (bool, error) {
	return s.larkAgentModel().FollowsCurrentModel(ctx, machine, sid, params)
}

// larkAgentOverrideSaved reports whether the Lark /agent purpose has a binding of its own (start.go).
func (s *Service) larkAgentOverrideSaved(ctx context.Context) bool {
	return s.larkAgentModel().OverrideSaved(ctx)
}

// larkAgentChannelOrigin distinguishes the unified larkx channel's ordinary origin from the older explicit
// lark_agent origin, whose existing follow-the-purpose behavior must stay active even with an empty override.
func (s *Service) larkAgentChannelOrigin(ctx context.Context, machine, sid string) bool {
	origin, ref, _, _, ok, err := s.conversationOriginOf(ctx, machine, sid)
	return err == nil && ok && origin == OriginChannel && ref == "larkx"
}

func (s *Service) larkAgentConversation(ctx context.Context, machine, sid string) bool {
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	o := b.m[sid]
	if o == nil || o.MachineID != "" && o.MachineID != machine {
		return false
	}
	// The unified larkx channel keeps its ordinary origin "channel" and records the channel id as ref. Accept both
	// it and the older explicit lark_agent origin, including conversations started before this purpose was wired.
	return o.Origin == OriginLarkAgent || o.Origin == OriginChannel && o.Ref == "larkx"
}

// larkagentmodelHost is the component's Host: the Service it forwards to, held in a field (platform_host.go says why).
type larkagentmodelHost struct {
	platform.Base
	s *Service
}

var _ larkagentmodel.Host = larkagentmodelHost{}

func (h larkagentmodelHost) ConversationExecutionNow(machine string, row proto.Session, c *db.LogicalConversation) models.ConversationExecution {
	return models.ExecutionNow(machine, row, c)
}

func (h larkagentmodelHost) ConversationSwitchResolver(defaultMachine string) convswitch.Resolver {
	return h.s.conversationSwitchResolver(defaultMachine)
}

func (h larkagentmodelHost) Convswitch() *convswitch.Component { return h.s.convswitch() }

func (h larkagentmodelHost) HistoryWake() { h.s.historyWake() }

func (h larkagentmodelHost) LarkAgentConversation(ctx context.Context, machine string, sid string) bool {
	return h.s.larkAgentConversation(ctx, machine, sid)
}

func (h larkagentmodelHost) LarkxChannelOrigin(ctx context.Context, machine string, sid string) bool {
	return h.s.larkAgentChannelOrigin(ctx, machine, sid)
}

func (h larkagentmodelHost) LogicalChanged() { h.s.logicalHistory().LogicalChanged() }

// LogicalEngine is the execution identity the node resolves for launcher on machine (logicalTarget); ok when the
// launcher is registered there and prepares a segment.
func (h larkagentmodelHost) LogicalEngine(ctx context.Context, machine string, launcher string) (string, bool, error) {
	target, err := h.s.logicalTarget(ctx, machine, launcher)
	if err != nil {
		return "", false, err
	}
	return target.Engine, target.Registered && target.Prepare, nil
}

func (h larkagentmodelHost) LogicalSendModel(ctx context.Context, machine string, session string, p map[string]any) (bool, error) {
	return h.s.logicalSendModel(ctx, machine, session, p)
}

func (h larkagentmodelHost) Models() *models.Component { return h.s.models() }

func (h larkagentmodelHost) SegmentsEnabled(ctx context.Context) bool {
	return h.s.segmentsEnabled(ctx)
}

func (h larkagentmodelHost) SessionEngineAgent(row proto.Session) string {
	return sessionEngineAgent(row)
}
