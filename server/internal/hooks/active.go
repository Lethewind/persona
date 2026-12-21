package hooks

import (
	"context"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// ActiveAsks tracks live approvals by session. Withdrawal takes effect when
// the caller cancels, even while the interaction RPC is still unwinding.
type ActiveAsks struct {
	mu      sync.Mutex
	waiting map[string][]*activeAsk
}

type activeAsk struct {
	ctx       context.Context
	question  bool
	toolUseID string
}

func (a *ActiveAsks) Enter(ctx context.Context, ix proto.Interaction) (firstForSession bool, leave func() bool) {
	id := ix.SessionID
	w := &activeAsk{ctx, ix.Kind == proto.IxQuestion || ix.ToolName == "AskUserQuestion", ix.ToolUseID}
	a.mu.Lock()
	firstForSession = !a.active(id)
	a.waiting = addHookWaiter(a.waiting, id, w)
	a.mu.Unlock()
	return firstForSession, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if !slices.Contains(a.waiting[id], w) {
			return false
		}
		a.waiting = removeHookWaiter(a.waiting, id, w)
		return len(a.waiting[id]) == 0
	}
}

func (a *ActiveAsks) active(id string) bool {
	return slices.ContainsFunc(a.waiting[id], func(w *activeAsk) bool { return w.ctx.Err() == nil })
}

func (a *ActiveAsks) Active(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.active(id)
}

// CoversAsk suppresses a transcript card only for the same live question.
// An older hook with no tool ID cannot distinguish questions in its session.
func (a *ActiveAsks) CoversAsk(id, toolUseID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.ContainsFunc(a.waiting[id], func(w *activeAsk) bool {
		return w.question && (w.toolUseID == "" || w.toolUseID == toolUseID) && w.ctx.Err() == nil
	})
}

// PendingToolUseIDs returns the distinct tool-use ids of the session's live asks, for O(1) background-fold safety.
func (a *ActiveAsks) PendingToolUseIDs(id string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, w := range a.waiting[id] {
		if w.ctx.Err() != nil || w.toolUseID == "" || slices.Contains(out, w.toolUseID) {
			continue
		}
		out = append(out, w.toolUseID)
	}
	return out
}
