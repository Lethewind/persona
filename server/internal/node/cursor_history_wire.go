package node

import (
	"context"

	"encoding/json"

	"strings"

	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

func (n *Node) setCursorHistory(on bool) {
	c := &n.cursor
	if c.on.Swap(on) == on {
		return
	}
	if !on {
		c.mu.Lock()
		c.root, c.at, c.titles, c.order, c.byID = "", time.Time{}, nil, nil, nil
		c.mu.Unlock()
		c.smu.Lock()
		c.snaps, c.lru = nil, nil
		c.smu.Unlock()
		c.wmu.Lock()
		for id, w := range c.watches {
			if w.stored { // a pane's watch is the pane's, even when its session id is cursor-cli-<uuid> (cursor_pane.go)
				w.cancel()
				delete(c.watches, id)
			}
		}
		c.wmu.Unlock()
	} else {
		n.ensureCursorHooksAsync()
	}
	n.notifySessionsSoon()
}

func (n *Node) cursorChats() []cursor.ECursorChat {
	c := &n.cursor
	if !c.on.Load() {
		return nil
	}
	root := cursor.ECursorRoot(n.home)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.root == root && time.Since(c.at) < cursor.ECursorScanEvery {
		return c.order
	}
	if c.root != root {
		c.titles = nil
	}
	c.order, c.titles = cursor.EScanCursor(root, c.titles)
	c.byID = make(map[string]cursor.ECursorChat, len(c.order))
	for _, ch := range c.order {
		c.byID[ch.ID] = ch
	}
	c.root, c.at = root, time.Now()
	return c.order
}

func (n *Node) cursorChat(id string) (cursor.ECursorChat, bool) {
	if !strings.HasPrefix(id, cursor.ECursorIDPrefix) || !n.cursor.on.Load() {
		return cursor.ECursorChat{}, false
	}
	n.cursorChats()
	c := &n.cursor
	c.mu.Lock()
	ch, ok := c.byID[id]
	c.mu.Unlock()
	return ch, ok
}

func (n *Node) cursorSnapshot(id string) (*cursor.ECursorSnapshot, error) {
	ch, ok := n.cursorChat(id)
	if !ok {
		return nil, &rpc.Error{Code: codeNotFound, Message: "Cursor CLI session not found"}
	}
	return n.cursorSnapshotAt(id, ch.ID, ch.Path)
}

func (n *Node) cursorSnapshotAt(key, native, path string) (*cursor.ECursorSnapshot, error) {
	id := key
	c := &n.cursor
	c.smu.Lock()
	prev := c.snaps[id]
	c.smu.Unlock()
	s, err := cursor.EReadCursorSnapshot(native, path, prev)
	if err != nil {
		return nil, err
	}
	c.smu.Lock()
	defer c.smu.Unlock()
	if c.snaps == nil {
		c.snaps = map[string]*cursor.ECursorSnapshot{}
	}
	if _, had := c.snaps[id]; had {
		for i, k := range c.lru {
			if k == id {
				c.lru = append(c.lru[:i], c.lru[i+1:]...)
				break
			}
		}
	}
	c.snaps[id] = s
	c.lru = append(c.lru, id)
	for len(c.lru) > cursor.ECursorSnapshotsMax {
		delete(c.snaps, c.lru[0])
		c.lru = c.lru[1:]
	}
	return s, nil
}

func (n *Node) cursorOfflineRows(seen map[string]bool) []proto.Session {
	var out []proto.Session
	since := time.Now().Add(-cursor.ECursorRecentDays * 24 * time.Hour)
	for _, ch := range n.cursorChats() {
		if len(out) >= cursor.ECursorRecentMax || ch.Modified.Before(since) {
			break // newest first
		}
		if seen[ch.ID] {
			continue
		}
		out = append(out, cursor.ECursorRow(ch))
	}
	return out
}

func (n *Node) cursorHistory(q historywire.Query, ownedOnly bool, runtimeIDs map[string]bool) []sessionhistory.Item[historywire.Row] {
	if ownedOnly {
		return nil
	}
	keep := n.keptSessions()
	linked := n.cursorPanes.linkedIDs()
	var out []sessionhistory.Item[historywire.Row]
	for _, ch := range n.cursorChats() {
		if runtimeIDs[ch.ID] || linked[ch.ID] || !q.In(ch.Modified) || !n.sessionScopeAllows(ch.Cwd) || n.restBlocked(ch.ID, ch.Cwd, keep) {
			continue
		}
		var r historywire.Row
		r.Session = cursor.ECursorRow(ch)
		r.Source = historySourceCursor
		r.ActiveAt = ch.Modified
		out = append(out, n.historyItem(r))
	}
	return sessionhistory.Sorted(out)
}

func (n *Node) cursorStored(method, id string) bool {
	if !strings.HasPrefix(method, "session.") || method == "session.start" {
		return false
	}
	if _, live := n.agent(id); live {
		return false
	}
	_, ok := n.cursorChat(id)
	return ok
}

func (n *Node) cursorItems(id string, raw json.RawMessage) (map[string]any, error) {
	s, err := n.cursorSnapshot(id)
	if err != nil {
		return nil, err
	}
	return cursor.ECursorItemsOf(s, raw), nil
}

func (n *Node) cursorOfflineCalls(ctx context.Context, method, id string, params json.RawMessage) (any, error) {
	snap := func() (*cursor.ECursorSnapshot, error) { return n.cursorSnapshot(id) }
	info := func() map[string]any {
		ch, _ := n.cursorChat(id)
		return map[string]any{"session_id": id, "agent": cursorAgent, "cwd": ch.Cwd, "transcript_path": "",
			"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0, "usage_unknown": true}
	}
	if res, err, handled := n.cursorReadCalls(ctx, method, id, params, snap, info, true); handled {
		return res, err
	}
	return nil, errRuntimeUnsupported(cursor.ECursorLabel, "这个操作（只读）")
}

func (n *Node) cursorReadCalls(ctx context.Context, method, id string, params json.RawMessage,
	snap func() (*cursor.ECursorSnapshot, error), info func() map[string]any, stored bool) (any, error, bool) {
	read := func(q any) (json.RawMessage, error) {
		b, err := json.Marshal(q)
		if err != nil {
			return nil, err
		}
		s, err := snap()
		if err != nil {
			return nil, err
		}
		return json.Marshal(cursor.ECursorItemsOf(s, b))
	}
	var p cursor.ECursorItemsParams
	_ = json.Unmarshal(params, &p)
	switch method {
	case "session.items":
		if p.UserInputs {
			if p.Highlights {
				res, err := n.runtimeUserInputsWithHighlights(ctx, id, p.BeforeSeq, p.MetaOnly, p.PendingToolUseIDs, p.StarredItemIDs, read)
				return res, err, true
			}
			res, err := n.runtimeUserInputs(ctx, id, p.BeforeSeq, p.MetaOnly, read)
			return res, err, true
		}
		s, err := snap()
		if err != nil {
			return nil, err, true
		}
		return cursor.ECursorItemsOf(s, params), nil, true
	case proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
		res, err := serveSessionNavigation(ctx, runtimeNavigation{node: n, read: read}, method, params)
		return res, err, true
	case "session.item":
		s, err := snap()
		if err != nil {
			return nil, err, true
		}
		want := textfmt.FirstNonEmpty(p.ItemID, p.ID)
		for _, it := range s.Items() {
			if it.ID == want {
				return it, nil, true
			}
		}
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true
	case "session.image", "session.visualization":
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true
	case "session.info":
		return info(), nil, true
	case "session.watch":
		n.cursorWatchWith(rpc.ConnContext(ctx), id, snap, stored)
		return okResult(nil), nil, true
	case "session.unwatch":
		n.cursorUnwatch(id)
		return okResult(nil), nil, true
	case "session.seen":
		return okResult(nil), nil, true
	}
	return nil, nil, false
}

func (n *Node) cursorWatch(parent context.Context, id string) {
	n.cursorWatchWith(parent, id, func() (*cursor.ECursorSnapshot, error) { return n.cursorSnapshot(id) }, true)
}

func (n *Node) cursorWatchWith(parent context.Context, id string, snap func() (*cursor.ECursorSnapshot, error), stored bool) {
	c := &n.cursor
	c.wmu.Lock()
	if c.watches == nil {
		c.watches = map[string]*cursorWatchHandle{}
	}
	if w, ok := c.watches[id]; ok {
		w.cancel()
	}
	ctx, cancel := context.WithCancel(parent)
	handle := &cursorWatchHandle{cancel: cancel, stored: stored}
	c.watches[id] = handle
	c.wmu.Unlock()
	before, _ := snap()
	go func() {
		defer func() {
			c.wmu.Lock()
			if c.watches[id] == handle {
				delete(c.watches, id)
			}
			c.wmu.Unlock()
			cancel()
		}()
		t := time.NewTicker(cursor.WatchInterval())
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			now, err := snap()
			if err != nil {
				if rpcCode(err) == codeNotFound && stored {
					return
				}
				continue
			}
			if now != before {
				n.pushCursorItems(id, before, now)
			}
			before = now
		}
	}()
}

func (n *Node) cursorUnwatch(id string) {
	c := &n.cursor
	c.wmu.Lock()
	if w, ok := c.watches[id]; ok {
		w.cancel()
		delete(c.watches, id)
	}
	c.wmu.Unlock()
}

func (n *Node) pushCursorItems(id string, before, now *cursor.ECursorSnapshot) {
	if n.peer == nil || before != nil && now.ToSeq() == before.ToSeq() && now.History() == before.History() {
		return
	}
	if before == nil || now.History() != before.History() {
		_ = n.peer.NotifyBulk(context.Background(), "session.items",
			withSpan(map[string]any{"session_id": id, "items": []proto.Item{}}, transcript.Span{History: now.History(), To: now.ToSeq()}, false))
		return
	}
	var fresh []proto.Item
	for _, it := range now.Items() {
		if it.Seq > before.ToSeq() {
			fresh = append(fresh, it)
		}
	}
	_ = n.peer.NotifyBulk(context.Background(), "session.items",
		withSpan(map[string]any{"session_id": id, "items": nonNil(fresh)}, transcript.Span{History: now.History(), From: before.ToSeq(), To: now.ToSeq()}, true))
}
