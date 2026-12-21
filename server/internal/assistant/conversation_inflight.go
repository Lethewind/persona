package assistant

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// conversationWriteGuard is the global conversation write barrier plus the registry of writes out on a node
// (#18578). The barrier is global, not per conversation: one chat's lock cannot cover cross-session batch writes and
// search-index rebuilds. Read holds cover only a check and registry entry, never the node call; a deletion drains
// with no lock, takes the exclusive side, then refuses a conversation the registry still counts.
type conversationWriteGuard struct {
	barrier  sync.RWMutex
	mu       sync.Mutex
	n        map[string]int
	changed  chan struct{} // closed and replaced when a write leaves
	rotation *conversationRotation
}

// HoldRead/HoldExclusive take the read/deletion side and return its release; ReadLocker is the index fence seam.
func (g *conversationWriteGuard) HoldRead() func()        { g.barrier.RLock(); return g.barrier.RUnlock }
func (g *conversationWriteGuard) HoldExclusive() func()   { g.barrier.Lock(); return g.barrier.Unlock }
func (g *conversationWriteGuard) ReadLocker() sync.Locker { return g.barrier.RLocker() }

// TryExclusive takes the exclusive side only when free; on success the returned release unlocks it.
func (g *conversationWriteGuard) TryExclusive() (func(), bool) {
	if !g.barrier.TryLock() {
		return nil, false
	}
	return g.barrier.Unlock, true
}

// conversationRotation lets writes win while the background job reads history; only its short commit refuses writes, and only to its conversation.
type conversationRotation struct {
	id                    string
	interrupted, reserved bool
}

func (g *conversationWriteGuard) watchRotation(id string) *conversationRotation {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.rotation != nil || g.n[id] > 0 {
		return nil
	}
	g.rotation = &conversationRotation{id: id}
	return g.rotation
}
func (g *conversationWriteGuard) reserveRotation(r *conversationRotation) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.rotation != r || r.interrupted || g.n[r.id] > 0 {
		return false
	}
	r.reserved = true
	return true
}

func (g *conversationWriteGuard) endRotation(r *conversationRotation) {
	g.mu.Lock()
	if g.rotation == r {
		g.rotation = nil
	}
	g.mu.Unlock()
}

// conversationDeleteDrain is how long a deletion waits, holding no lock, for the writes out on its conversation to
// come back before it takes the lock and checks again.
var conversationDeleteDrain = 2 * time.Second // a var so tests compress the drain without sleeping

// enter counts a write out on ids; the func it returns ends it (once).
func (g *conversationWriteGuard) enter(ids [3]string) (func(), bool) {
	g.mu.Lock()
	if r := g.rotation; r != nil && (r.id == ids[0] || r.id == ids[1] || r.id == ids[2]) {
		if r.reserved {
			g.mu.Unlock()
			return nil, false
		}
		r.interrupted = true
	}
	if g.n == nil {
		g.n = map[string]int{}
	}
	for _, id := range ids {
		if id != "" {
			g.n[id]++
		}
	}
	g.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			for _, id := range ids {
				if id == "" {
					continue
				}
				if g.n[id]--; g.n[id] <= 0 {
					delete(g.n, id)
				}
			}
			if g.changed != nil {
				close(g.changed)
				g.changed = nil
			}
			g.mu.Unlock()
		})
	}, true
}

// busy says whether a write is out on id.
func (g *conversationWriteGuard) busy(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.n[id] > 0
}

// drain waits, at most d or until ctx ends, for no write to be out on id.
func (g *conversationWriteGuard) drain(ctx context.Context, id string, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		g.mu.Lock()
		if g.n[id] <= 0 {
			g.mu.Unlock()
			return
		}
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		wait := g.changed
		g.mu.Unlock()
		select {
		case <-wait:
		case <-t.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// admitConversationWrite checks a write under the read side and counts it out; the read hold ends on return, never spanning the node call.
func (s *Service) admitConversationWrite(ctx context.Context, params any, check func() error) (func(), error) {
	defer s.conversationGuard.HoldRead()()
	leave, ok := s.conversationGuard.enter(assistantwire.ConversationParamIDs(params))
	if !ok {
		return nil, &rpc.Error{Code: "busy", Message: i18n.T(s.lang(ctx), "assistant-start.main_busy"),
			Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}
	}
	if check != nil {
		if err := check(); err != nil {
			leave()
			return nil, err
		}
	}
	return leave, nil
}
