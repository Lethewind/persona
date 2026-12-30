package assembly

import (
	"context"
	"encoding/json"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/externalsources"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// ExternalSourcesPorts are the direction, settings, to-do, track, approval and tool questions the external sources
// ask. The exported alias names an unexported constructor record, keeping the composition API explicit without
// adding an exported-field record to the domain ratchet.
type ExternalSourcesPorts = externalSourcesPorts

type externalSourcesPorts struct {
	AuditFleetAutonomy            func(ctx context.Context, machine, session, toolName, op, setting, summary string, before, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, class proto.DecisionClass, save func(context.Context) error) error
	CardWait                      func() time.Duration
	Direction                     func(ctx context.Context, id string) (name string, exists, loaded bool)
	DispatchScheduleGuard         func(ctx context.Context, machine, self string) error
	EnsureTodosLoaded             func(ctx context.Context) error
	InternalFleetAutonomyCallerOK func(ctx context.Context, machine, session string) bool
	IsGuest                       func(ctx context.Context, machine, session string) bool
	IsPageRoutineConversation     func(ctx context.Context, machine, session string) bool
	KnownSpace                    func(ctx context.Context, self string) (string, error)
	SavedLeaders                  func(ctx context.Context) ([]string, bool)
	MainOn                        func(ctx context.Context, machine, session string) bool
	OwnerTurnTexts                func(ctx context.Context, machine, session string) ([]string, bool)
	TodoTitle                     func(id string) (string, bool)
	TodosChanged                  func(ctx context.Context)
	ToolsNamed                    func(ctx context.Context, names ...string) []proto.Tool
	TrackTitle                    func(ctx context.Context, slug string) (string, bool)
	WaitPreparedCard              func(ctx context.Context, ix proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error)
	WatchesChanged                func(ctx context.Context)
	SourceRequiresChosenSender    func(source string) bool
}

// NewExternalSources constructs the external sources component on the root's narrow ports.
func NewExternalSources(base platform.Base, request platform.Request, p ExternalSourcesPorts) *externalsources.Component {
	requirePorts("NewExternalSources",
		portCheck{"Base", base != nil},
		portCheck{"Request", request != nil},
		portCheck{"AuditFleetAutonomy", p.AuditFleetAutonomy != nil},
		portCheck{"CardWait", p.CardWait != nil},
		portCheck{"Direction", p.Direction != nil},
		portCheck{"DispatchScheduleGuard", p.DispatchScheduleGuard != nil},
		portCheck{"EnsureTodosLoaded", p.EnsureTodosLoaded != nil},
		portCheck{"InternalFleetAutonomyCallerOK", p.InternalFleetAutonomyCallerOK != nil},
		portCheck{"IsGuest", p.IsGuest != nil},
		portCheck{"IsPageRoutineConversation", p.IsPageRoutineConversation != nil},
		portCheck{"KnownSpace", p.KnownSpace != nil},
		portCheck{"SavedLeaders", p.SavedLeaders != nil},
		portCheck{"MainOn", p.MainOn != nil},
		portCheck{"OwnerTurnTexts", p.OwnerTurnTexts != nil},
		portCheck{"TodoTitle", p.TodoTitle != nil},
		portCheck{"TodosChanged", p.TodosChanged != nil},
		portCheck{"ToolsNamed", p.ToolsNamed != nil},
		portCheck{"TrackTitle", p.TrackTitle != nil},
		portCheck{"WaitPreparedCard", p.WaitPreparedCard != nil},
		portCheck{"WatchesChanged", p.WatchesChanged != nil},
		portCheck{"SourceRequiresChosenSender", p.SourceRequiresChosenSender != nil},
	)
	c := externalsources.New(externalSourcesHost{Base: base, Request: request, externalSourcesPorts: p})
	return c.WithSourceSenderIdentity(p.SourceRequiresChosenSender)
}

type externalSourcesHost struct {
	platform.Base
	platform.Request
	externalSourcesPorts
}

var _ externalsources.Host = externalSourcesHost{}

func (h externalSourcesHost) AuditFleetAutonomy(ctx context.Context, machine, session, toolName, op, setting, summary string, before, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, class proto.DecisionClass, save func(context.Context) error) error {
	return h.externalSourcesPorts.AuditFleetAutonomy(ctx, machine, session, toolName, op, setting, summary, before, after, restoreTool, restoreArgs, class, save)
}

func (h externalSourcesHost) CardWait() time.Duration { return h.externalSourcesPorts.CardWait() }

func (h externalSourcesHost) Direction(ctx context.Context, id string) (name string, exists, loaded bool) {
	return h.externalSourcesPorts.Direction(ctx, id)
}

func (h externalSourcesHost) DispatchScheduleGuard(ctx context.Context, machine, self string) error {
	return h.externalSourcesPorts.DispatchScheduleGuard(ctx, machine, self)
}

func (h externalSourcesHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.externalSourcesPorts.EnsureTodosLoaded(ctx)
}

func (h externalSourcesHost) InternalFleetAutonomyCallerOK(ctx context.Context, machine, session string) bool {
	return h.externalSourcesPorts.InternalFleetAutonomyCallerOK(ctx, machine, session)
}

func (h externalSourcesHost) IsGuest(ctx context.Context, machine, session string) bool {
	return h.externalSourcesPorts.IsGuest(ctx, machine, session)
}

func (h externalSourcesHost) IsPageRoutineConversation(ctx context.Context, machine, session string) bool {
	return h.externalSourcesPorts.IsPageRoutineConversation(ctx, machine, session)
}

func (h externalSourcesHost) KnownSpace(ctx context.Context, self string) (string, error) {
	return h.externalSourcesPorts.KnownSpace(ctx, self)
}

func (h externalSourcesHost) Leaders(ctx context.Context) ([]string, bool) {
	return h.externalSourcesPorts.SavedLeaders(ctx)
}

func (h externalSourcesHost) MainOn(ctx context.Context, machine, session string) bool {
	return h.externalSourcesPorts.MainOn(ctx, machine, session)
}

func (h externalSourcesHost) OwnerTurnTexts(ctx context.Context, machine, session string) ([]string, bool) {
	return h.externalSourcesPorts.OwnerTurnTexts(ctx, machine, session)
}

func (h externalSourcesHost) TodoTitle(id string) (string, bool) {
	return h.externalSourcesPorts.TodoTitle(id)
}

func (h externalSourcesHost) TodosChanged(ctx context.Context) {
	h.externalSourcesPorts.TodosChanged(ctx)
}

func (h externalSourcesHost) ToolsNamed(ctx context.Context, names ...string) []proto.Tool {
	return h.externalSourcesPorts.ToolsNamed(ctx, names...)
}

func (h externalSourcesHost) TrackTitle(ctx context.Context, slug string) (string, bool) {
	return h.externalSourcesPorts.TrackTitle(ctx, slug)
}

func (h externalSourcesHost) WaitPreparedCard(ctx context.Context, ix proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error) {
	return h.externalSourcesPorts.WaitPreparedCard(ctx, ix, op)
}

func (h externalSourcesHost) WatchesChanged(ctx context.Context) {
	h.externalSourcesPorts.WatchesChanged(ctx)
}

// RegisterExternalSources registers the source-binding and watch route modules through the kernel.
func RegisterExternalSources(reg *seam.Registry, component *externalsources.Component) {
	reg.Register(component.SourceRoutes())
	reg.Register(component.WatchRoutes())
}
