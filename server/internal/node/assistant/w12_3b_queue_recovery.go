package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// QueueRecovery belongs to one live Codex connection. Refreshes can race
// queue notifications, so use a fresh list under the same lock as cleanup.
type QueueRecovery struct {
	action sync.Mutex
	mu     sync.Mutex
	moves  []*QueueMove
}

// Begin serializes background repair with edits and steering. The session
// write lock alone does not cover queue/changed notifications.
func (r *QueueRecovery) Begin() func() {
	r.action.Lock()
	return r.action.Unlock
}

func (r *QueueRecovery) Track(m *QueueMove) {
	if m == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moves = append(r.moves, m)
}

// Once a delete may be in flight, never issue a delete against the
// opposite member of the pair. An explicit request to remove both is the
// exception. A rejected withdrawal does not pin its target.
const (
	rollbackMove uint8 = iota
	removeOriginal
	removeCopy
)

func (m *QueueMove) manualTarget() string {
	if m.target == removeCopy {
		return m.copyID
	}
	return m.original
}

// An append receipt can be lost before the first list sees the new row.
// Only a unique client ID from this move can bind a late replacement.
func (m *QueueMove) bind(entries []CodexQueueEntry) bool {
	if m.copyID != "" {
		return true
	}
	var id string
	for _, e := range entries {
		if e.ClientUserMessageID() != m.client {
			continue
		}
		if id != "" || e.ID() == "" || e.ID() == m.original {
			return false
		}
		id = e.ID()
	}
	m.copyID = id
	return id != ""
}

// editPairs runs after snapshot validation, under the same action lock as
// refresh. Do not create another replacement for an unresolved pair.
func (r *QueueRecovery) editPairs(thread string, entries []CodexQueueEntry, drop, again []int) (map[int]*QueueMove, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var pairs map[int]*QueueMove
	for _, m := range r.moves {
		if m.thread != thread || !m.bind(entries) || !codexQueueHasID(entries, m.original) || !codexQueueHasID(entries, m.copyID) {
			continue
		}
		member := func(i int) bool { return entries[i].ID() == m.original || entries[i].ID() == m.copyID }
		for _, i := range again {
			if member(i) {
				return nil, i
			}
		}
		first := -1
		for _, i := range drop {
			if !member(i) {
				continue
			}
			if first >= 0 { // Both explicitly omitted.
				first = -1
				break
			}
			first = i
		}
		if first >= 0 {
			if pairs == nil {
				pairs = make(map[int]*QueueMove)
			}
			pairs[first] = m
		}
	}
	return pairs, -1
}

func (r *QueueRecovery) retire(thread, id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moves = slices.DeleteFunc(r.moves, func(m *QueueMove) bool {
		return m.thread == thread && m.copyID != "" && (m.original == id || m.copyID == id)
	})
}

func (m *QueueMove) reconcile(ctx context.Context, call CodexQueueCallFunc, entries []CodexQueueEntry) bool {
	if !m.bind(entries) {
		return false
	}
	if !codexQueueHasID(entries, m.copyID) {
		return true
	}
	id := m.copyID
	if m.target == removeOriginal {
		// The old delete may already have committed. The copy is the survivor.
		if !codexQueueHasID(entries, m.original) {
			return true
		}
		id = m.original
	}
	// Otherwise the original was never deleted by us (no attempt, rejected
	// or explicitly taken). Its absence means the copy must be withdrawn.
	_, err := deleteQueueEntry(ctx, call, m.thread, id)
	var denied *nodekit.CodexError
	if err != nil && m.target == rollbackMove && !errors.As(err, &denied) {
		m.target = removeCopy
	}
	return err == nil
}

func (r *QueueRecovery) snapshot(ctx context.Context, call CodexQueueCallFunc, thread string) ([]string, []string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, codexqueue.ListTimeout)
	defer cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, err := ListCodexQueue(ctx, call, thread)
	if err != nil {
		return nil, nil, "", err
	}
	for i := 0; i < len(r.moves); {
		m := r.moves[i]
		if m.thread != thread {
			i++
			continue
		}
		if m.reconcile(ctx, call, entries) {
			r.moves = slices.Delete(r.moves, i, i+1)
		} else {
			i++
		}
		// Even a failed write may have changed the next pair's snapshot.
		entries, err = ListCodexQueue(ctx, call, thread)
		if err != nil {
			return nil, nil, "", err
		}
	}
	return ListedCodexQueueTexts(entries), nil, CodexQueueRevision(thread, entries), nil
}

// QueueCall keeps the original JSON (including attachments) intact.
func QueueCall(call func(context.Context, string, any, any) error) CodexQueueCallFunc {
	return func(ctx context.Context, method string, raw json.RawMessage, out any) error {
		return call(ctx, method, raw, out)
	}
}

// The process table retires exactly the outgoing connection, even when
// detach precedes process exit. Its replacement starts with a new cache.
func (p *Process) retireQueue() {
	if p != nil && p.cx != nil {
		p.cx.queueCache.Retire()
	}
}

func (c *CodexConn) RememberQueue(ctx context.Context, thread string) {
	texts, _, revision, err := c.queueRecovery.snapshot(ctx, QueueCall(c.Call), thread)
	if err == nil {
		c.RememberQueueSnapshot(texts, revision, time.Now())
	}
}

// RefreshQueue serializes notification-driven edit recovery with user actions.
func (c *CodexConn) RefreshQueue(thread string, notify func()) {
	c.queueCache.RefreshRevision(string(c.p.Identity().ID), c, func(c *CodexConn, _ string) ([]string, []string, string, error) {
		defer c.queueRecovery.Begin()()
		if current, _, open := c.Usable(); !open || current != thread || !c.p.Attributable() || c.p.Stopped() {
			return nil, nil, "", context.Canceled
		}
		return c.queueRecovery.snapshot(context.Background(), QueueCall(c.Call), thread)
	}, func(*CodexConn, []string, bool) { notify() })
}

// ProjectCodexQueue keeps the full text and submission revision together until
// display. A list pass can verify a quiet queue, but must never repair an edit.
func (c *CodexConn) ProjectCodexQueue(session, thread string, ttl time.Duration, notify func()) ([]string, string, bool) {
	p := c.Process()
	live := func() bool {
		current, _, open := c.Usable()
		return open && current == thread && p.Attributable() && !p.Stopped() && string(p.Identity().ID) == session
	}
	if !live() {
		return nil, "", false
	}
	texts, revision, unknown := c.queueCache.Project(session, ttl, false, func() ([]string, []string, string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), codexqueue.ListTimeout)
		defer cancel()
		defer c.queueRecovery.Begin()()
		if ctx.Err() != nil || !live() {
			return nil, nil, "", context.Canceled
		}
		entries, err := ListCodexQueue(ctx, QueueCall(c.Call), thread)
		if err != nil {
			return nil, nil, "", err
		}
		if ctx.Err() != nil || !live() {
			return nil, nil, "", context.Canceled
		}
		return ListedCodexQueueTexts(entries), nil, CodexQueueRevision(thread, entries), nil
	}, func([]string, bool) { notify() })
	return codexqueue.DisplayTexts(texts), revision, unknown
}

// prepareSend runs under Begin. A pending delete can still land after
// steering, so never steer one row and leave its peer for normal drain.
func (r *QueueRecovery) prepareSend(ctx context.Context, call CodexQueueCallFunc, d CodexSendNowDeps, thread string, entries []CodexQueueEntry) (CodexQueueEntry, error) {
	head := entries[0]
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, m := range r.moves {
		if m.thread != thread || !m.bind(entries) || (head.ID() != m.original && head.ID() != m.copyID) {
			continue
		}
		drop, keep := m.copyID, m.original
		if m.target == removeOriginal {
			drop, keep = keep, drop
		}
		refuse := func() (CodexQueueEntry, error) {
			return CodexQueueEntry{}, queueRefusal("queue_edit_in_doubt", "Check the queue before sending this message.", map[string]any{"position": "1"})
		}
		if !codexQueueHasID(entries, keep) {
			// The head may itself be awaiting withdrawal after consumption.
			return refuse()
		}
		if codexQueueHasID(entries, drop) {
			// Pin this direction even when the delete reply is lost.
			if m.target == rollbackMove {
				m.target = removeCopy
			}
			if deleted, err := deleteQueueEntry(ctx, call, thread, drop); err != nil || !deleted {
				return refuse()
			}
			after, err := ListCodexQueue(ctx, call, thread)
			if err != nil || codexQueueHasID(after, drop) || CodexQueueRevision(thread, after) == "" {
				return refuse()
			}
			rememberCodexQueueTexts(d, thread, after)
			entries = after
		}
		for _, entry := range entries {
			if entry.ID() == keep {
				r.moves = slices.Delete(r.moves, i, i+1)
				return entry, nil
			}
		}
		return refuse()
	}
	return head, nil
}
