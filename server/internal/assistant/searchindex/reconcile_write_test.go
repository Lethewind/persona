package searchindex

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func reconcileWriteRig(t *testing.T) (*Component, *memIndexStore, proto.Session, []proto.Item) {
	t.Helper()
	c, _, feed, st := indexRig(t, "chat")
	source := []proto.Item{
		tmsg(1, "user", "kept searchable text"),
		{ID: "tool2#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool2"},
	}
	feed.history["chat"] = "h1"
	feed.items["chat"] = source
	runSweeps(t, c, func() bool {
		cur, ok := st.cursor(true, "chat")
		return ok && cur.History == "h1" && cur.AfterSeq == 2
	})
	st.mu.Lock()
	st.puts = nil
	st.mu.Unlock()
	return c, st, proto.Session{MachineID: "server", SessionID: "chat"}, source
}

func requireReconciledWrite(t *testing.T, st *memIndexStore, history string, afterSeq int) {
	t.Helper()
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.puts) != 1 || st.puts[0].history != history || st.puts[0].afterSeq != afterSeq || st.puts[0].rows != 0 {
		t.Fatalf("puts = %+v, want one empty write at %s/%d", st.puts, history, afterSeq)
	}
	cur := st.activeCur[searchKey{machine: "server", session: "chat"}]
	if cur.History != history || cur.AfterSeq != afterSeq {
		t.Fatalf("persisted cursor = %+v, want history %s after_seq %d", cur, history, afterSeq)
	}
}

func TestReconciledCursorWritesAfterSourceChange(t *testing.T) {
	c, st, session, source := reconcileWriteRig(t)
	pages := []searchPage{
		{History: "h2"},
		{History: "h3", Items: source[:1]},
		{History: "h3"},
	}
	fetches := 0
	c.search.fetch = func(context.Context, string, string, int) (searchPage, error) {
		if fetches >= len(pages) {
			t.Fatalf("unexpected fetch %d", fetches+1)
		}
		page := pages[fetches]
		fetches++
		return page, nil
	}

	cur, done, err := c.searchReadCursor(context.Background(), st, session, searchCursor{history: "h1", afterSeq: 2}, false, true)
	if err != nil || !done || cur.history != "h3" || cur.afterSeq != 1 {
		t.Fatalf("read: cursor=%+v done=%v err=%v", cur, done, err)
	}
	if fetches != len(pages) {
		t.Fatalf("fetches = %d, want %d", fetches, len(pages))
	}
	requireReconciledWrite(t, st, "h3", 1)
}

func TestReconciledCursorWritesAfterFailedWriteRetry(t *testing.T) {
	c, st, session, source := reconcileWriteRig(t)
	pages := []searchPage{
		{History: "h2"},
		{History: "h2", Items: source[:1]},
		{History: "h2"},
	}
	fetches := 0
	c.search.fetch = func(context.Context, string, string, int) (searchPage, error) {
		if fetches >= len(pages) {
			t.Fatalf("unexpected fetch %d", fetches+1)
		}
		page := pages[fetches]
		fetches++
		return page, nil
	}
	st.failPut = errors.New("injected page write failure")

	cur, done, err := c.searchReadCursor(context.Background(), st, session, searchCursor{history: "h1", afterSeq: 2}, false, true)
	if err == nil || done || cur.history != "h2" || cur.afterSeq != 1 {
		t.Fatalf("first read: cursor=%+v done=%v err=%v", cur, done, err)
	}
	persisted, _ := st.cursor(true, "chat")
	if persisted.History != "h1" || persisted.AfterSeq != 2 {
		t.Fatalf("failed write changed persisted cursor to %+v", persisted)
	}

	st.failPut = nil
	cur, done, err = c.searchReadCursor(context.Background(), st, session, cur, false, true)
	if err != nil || !done || cur.history != "h2" || cur.afterSeq != 1 {
		t.Fatalf("retry: cursor=%+v done=%v err=%v", cur, done, err)
	}
	if fetches != len(pages) {
		t.Fatalf("fetches = %d, want %d", fetches, len(pages))
	}
	requireReconciledWrite(t, st, "h2", 1)
}
