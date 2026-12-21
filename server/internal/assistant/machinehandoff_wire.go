package assistant

import (
	"context"
	"errors"
	"net/http"
	"time"

	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/machinehandoff"
	"github.com/nwverse/persona/server/internal/proto"
)

// machineHandoff moves the owner's agents to another computer as one background job (#7891,
// internal/assistant/machinehandoff). It holds no state, so the root makes one on each use; the forwarders below keep
// New's route list (service.go) and the loop's start (service_run.go) unchanged, and profile.go's assertion reads
// machineHandoffStore. The to-do book, the main conversation and the to-do handoff stay here, behind its Host.
func (s *Service) machineHandoff() *machinehandoff.Component {
	return machinehandoff.New(machineHandoffHost{s})
}

func (s *Service) machineHandoffRoutes() { s.machineHandoff().Routes() }

func (s *Service) machineHandoffsLoop(ctx context.Context) { s.machineHandoff().Loop(ctx) }

type machineHandoffStore = machinehandoff.Store

// machineHandoffHost is the machine handoff's Host: the Service it forwards to, held in a field so that the compiler
// writes the adapter no wrapper for each of the Service's methods.
type machineHandoffHost struct{ s *Service }

var _ machinehandoff.Host = machineHandoffHost{}

func (h machineHandoffHost) Store() Store                    { return h.s.store() }
func (h machineHandoffHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h machineHandoffHost) Device(ctx context.Context, id string) (Device, bool) {
	return h.s.device(ctx, id)
}
func (h machineHandoffHost) DeviceList(ctx context.Context) []Device    { return h.s.devices(ctx) }
func (h machineHandoffHost) SameMachine(a string, b string) bool        { return h.s.sameMachine(a, b) }
func (h machineHandoffHost) Handle(pattern string, fn http.HandlerFunc) { h.s.handle(pattern, fn) }
func (h machineHandoffHost) Wake() chan struct{}                        { return h.s.machineHandoffWake }
func (h machineHandoffHost) FeedItem(ctx context.Context, id string) (*FeedItem, error) {
	return h.s.feedItem(ctx, id)
}
func (h machineHandoffHost) DecoratedSession(machine string, sid string) (proto.Session, bool) {
	return h.s.decoratedSession(machine, sid)
}

func (h machineHandoffHost) AppendFeedItem(ctx context.Context, id string, once bool, conversation string, kind string, ref string, body any, at time.Time) (FeedItem, bool, error) {
	return h.s.appendFeedItem(ctx, id, once, conversation, kind, ref, body, at)
}

func (h machineHandoffHost) BroadcastFeedItem(ctx context.Context, conversation string, item FeedItem) {
	s := h.s
	s.broadcastFeedItem(ctx, conversation, item)
}

func (h machineHandoffHost) EnsureTodosLoaded(ctx context.Context) error {
	if err := h.s.ensureTodosLoaded(ctx); err != nil {
		return errTodosUnavailable
	}
	return nil
}

func (h machineHandoffHost) HandoffTodo(machine string, session string) (id string, title string, ok bool) {
	t, ok := h.s.openTodoOfAgent(machine, session)
	if !ok || !machineHandoffOwnsAgent(t, machine, session) {
		return "", "", false
	}
	return t.ID, t.Title, true
}

func (h machineHandoffHost) HandoffByOp(ctx context.Context, todoID string, operationID string) (*TodoContextHandoff, error) {
	return h.s.getTodoContextHandoffByOp(ctx, todoID, operationID)
}

func (h machineHandoffHost) ExecuteHandoff(ctx context.Context, todoID string, opID string, target string, source SessionRef) (*TodoContextHandoff, string, error) {
	hd, _, code, err := h.s.executeOwnerTodoHandoff(ownerStart(ctx), todoID, todoHandoffPostRequest{
		OperationID: opID, Machine: target, expectedSource: source,
	})
	return hd, code, err
}

func (h machineHandoffHost) Main(ctx context.Context) (string, error) { return h.s.handoffMain(ctx) }

// handoffMain keeps its name in the root: archguard's start paths opt it out by that name.
func (s *Service) handoffMain(ctx context.Context) (string, error) {
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	s.main.mu.Lock()
	defer s.main.mu.Unlock()
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	// Reserve the main chat on a fresh installation without sending a turn to its model.
	if _, err := s.startMainLocked(ctx, StartParams{}); err != nil {
		return "", err
	}
	if main := s.settings(ctx).Main; main != "" {
		return main, nil
	}
	return "", errors.New("main conversation was not saved")
}

// The single-Agent handoff stops every active predecessor of a to-do. A batch selection authorizes moving only
// the Agent named by that row, so a missing, closed or newly shared binding requires a fresh choice.
func machineHandoffOwnsAgent(todo Todo, machine, session string) bool {
	return dc.OwnsAgent(todo.DoneAt != nil, settledTodoView(todo).Agents(), machine, session)
}
