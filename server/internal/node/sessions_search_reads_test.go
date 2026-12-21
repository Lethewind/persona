//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// searchOpensHit checks that hit h of session id opens through session.items, as a client opens a search result.
func searchOpensHit(t *testing.T, n *Node, id string, h devicewire.SearchHit) {
	t.Helper()
	raw, err := n.handleMethod(t.Context(), "session.items", json.RawMessage(fmt.Sprintf(`{"session_id":%q}`, id)))
	if err != nil {
		t.Fatalf("session.items %s: %v", id, err)
	}
	m, _ := raw.(map[string]any)
	items, _ := m["items"].([]proto.Item)
	for _, it := range items {
		if it.ID == string(h.ItemID) && it.Seq == h.Seq {
			return
		}
	}
	t.Fatalf("hit item_id=%q seq=%d of %s does not open through session.items (items=%+v)", h.ItemID, h.Seq, id, items)
}

// appendSearchRolloutLine adds a line to a rollout and keeps its modification time.
func appendSearchRolloutLine(t *testing.T, path, line string, written time.Time) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
}

// Every search reads a session's transcript afresh, never through the node's shared transcript file, whose Refresh
// returns only the lines added since its last read: a session someone has open (session.items read it) is found, and
// so is the same session on the next search.
func TestSessionsSearchFindsAnOpenSessionAgainOnEverySearch(t *testing.T) {
	n := searchTestNode(t)
	dir := filepath.Join(n.home, ".claude", "projects", "-work-svc-r")
	const id = "11111111-2222-4333-8444-555555555591"
	writeSearchTranscript(t, dir, id, time.Hour, []string{
		searchUserLine("u1", "", "/work/svc-r", "look at the retry loop", 1),
		searchReplyLine("a1", "u1", "quokkaretry42 is set too low", 2),
		searchTurnEndLine("t1", "a1", 3),
	})
	if _, err := n.handleMethod(t.Context(), "session.items", json.RawMessage(fmt.Sprintf(`{"session_id":%q}`, id))); err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"open session", "the same search again"} {
		reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "quokkaretry42"})
		if err != nil {
			t.Fatal(err)
		}
		sess := findSearchSession(reply, id)
		if sess == nil || len(sess.Hits) != 1 {
			t.Fatalf("%s: reply = %+v, want the session's one hit", when, reply)
		}
		searchOpensHit(t, n, id, sess.Hits[0])
	}
}

// In a Codex home other than the legacy one the node lists a thread under an opaque key (codexSourceID): a hit there
// carries that session id, for an App chat with no rollout and for a rollout alike, so it opens through session.items.
func TestSessionsSearchSecondCodexHomeAnswersListedSessionIDs(t *testing.T) {
	noFakeCodexBus(t)
	n := codexTestNode(t)
	n.codices = newCodexRegistry()
	home := filepath.Join(n.home, "codex-work")
	for _, h := range []string{filepath.Join(n.home, ".codex"), home} {
		if err := os.MkdirAll(h, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	n.configureCodex(proto.CodexConfig{Homes: []string{filepath.Join(n.home, ".codex"), home}})
	project := t.TempDir()
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "App chat", time.Now().Add(-time.Hour).Truncate(time.Millisecond), 0))
	writeCodexHistory(t, home, []historyTurn{{thread: appChat, id: "turn-1", status: "completed", ordinal: 1,
		items: [][2]string{userItem("u1", "marmowave in the second home's App chat")}}})
	const rolloutThread = "01234567-89ab-47cd-8eab-0123456789ab"
	written := time.Now().Add(-2 * time.Hour)
	rollout := writeAppRollout(t, home, rolloutThread, project, written)
	appendSearchRolloutLine(t, rollout, `{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"marmowave in the second home's rollout"}]}}}`, written)

	listed := map[string]string{} // thread → the session id the node lists it under
	for _, thread := range []string{appChat, rolloutThread} {
		listed[thread] = listCodexUntil(t, n, thread)
	}
	reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "marmowave"})
	if err != nil {
		t.Fatal(err)
	}
	for _, thread := range []string{appChat, rolloutThread} {
		id := listed[thread]
		if !strings.HasPrefix(id, "c0de-") {
			t.Fatalf("thread %s is listed as %q, want an opaque key outside the legacy home", thread, id)
		}
		sess := findSearchSession(reply, id)
		if sess == nil || len(sess.Hits) == 0 {
			t.Fatalf("no hit under the listed id %s of thread %s: %+v", id, thread, reply)
		}
		searchOpensHit(t, n, id, sess.Hits[0])
	}
	if len(reply.Sessions) != 2 || len(reply.Uncovered) != 0 {
		t.Fatalf("reply = %+v, want the two sessions and nothing uncovered", reply)
	}
}

// A Codex App chat the node has not registered yet (its session list has not run since the App wrote the chat) is not
// searched, and the reply says so instead of answering as if the chat held no match.
func TestSessionsSearchReportsAnUnregisteredCodexAppChatUncovered(t *testing.T) {
	noFakeCodexBus(t)
	n := searchTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "App chat", time.Now().Add(-time.Hour).Truncate(time.Millisecond), 0))
	writeCodexHistory(t, home, []historyTurn{{thread: appChat, id: "turn-1", status: "completed", ordinal: 1,
		items: [][2]string{userItem("u1", "marmowave not registered yet")}}})

	reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "marmowave"})
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Sessions) != 0 || reply.Uncovered["codex_app"] != 1 {
		t.Fatalf("reply = %+v, want no session and the App chat uncovered", reply)
	}
}

// An App chat whose rollout is its transcript is searched once, as that rollout, and is not reported uncovered.
func TestSessionsSearchAppChatWithARolloutIsOneSession(t *testing.T) {
	noFakeCodexBus(t)
	n := searchTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	written := time.Now().Add(-time.Hour)
	rollout := writeAppRollout(t, home, appChat, project, written)
	appendSearchRolloutLine(t, rollout, `{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"zorbleword in the rollout"}]}}}`, written)
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, rollout, project, "App chat", written, 0))
	listCodexUntil(t, n, appChat)

	reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "zorbleword"})
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Sessions) != 1 || reply.Sessions[0].SessionID != appChat || reply.Sessions[0].Harness != "codex" || len(reply.Uncovered) != 0 {
		t.Fatalf("reply = %+v, want the chat once, as its rollout, and nothing uncovered", reply)
	}
}
