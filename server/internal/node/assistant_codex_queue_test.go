//go:build !node_shard || node_assistant

package node

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// newAssistantCodexQueueProcIn has turn running, "" none.
func newAssistantCodexQueueProcIn(t *testing.T, turn string, texts ...string) (*Node, *nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer, *codexapptest.Queue) {
	t.Helper()
	n := codexTestNode(t)
	p, c, f := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: testThread, Turn: turn}, func(s *procNow) { s.ID = testThread })
	n.processes.Register(testThread, "", p)
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: p.StartedWith().Cwd, OriginKnown: true})
	q := codexapptest.NewQueue(texts...)
	f.onCall = q.Handler(testThread)
	return n, p, c, f, q
}

func codexAssistantRow(t *testing.T, n *Node) proto.Session {
	t.Helper()
	for _, s := range n.assistantSessionsIn(nil) {
		if s.SessionID == testThread {
			return s
		}
	}
	t.Fatal("codex assistant session missing from list")
	return proto.Session{}
}

func TestAssistantCodexQueueLongTurn(t *testing.T) {
	n, _, c, _, q := newAssistantCodexQueueProcIn(t, "turn-1", "still waiting")
	c.RememberQueue(t.Context(), testThread)
	row := codexAssistantRow(t, n)
	revision := row.Capabilities.QueueRevision
	for range 3 {
		c.RememberQueueSnapshot(row.Queued, revision, time.Now().Add(-codexQueueCacheTTL-time.Second))
		got := codexAssistantRow(t, n)
		if !reflect.DeepEqual(got.Queued, []string{"still waiting"}) || revision == "" || got.Capabilities.QueueRevision != revision ||
			got.Capabilities.QueueSendNow == nil || !*got.Capabilities.QueueSendNow {
			t.Fatalf("lost queue or controls during refresh: %v %+v", got.Queued, got.Capabilities)
		}
		waitFor(t, "renewed projection", func() bool { return c.QueueRefreshDone() == nil })
	}
	if err := n.assistantSendNow(context.WithValue(t.Context(), queueRevisionKey{}, revision), testThread); err != nil {
		t.Fatal(err)
	}
	if _, deleted, _, steers, _ := q.Snapshot(); len(deleted) != 1 || len(steers) != 1 || len(codexAssistantRow(t, n).Queued) != 0 {
		t.Fatalf("delete=%v steers=%v", deleted, steers)
	}
}
