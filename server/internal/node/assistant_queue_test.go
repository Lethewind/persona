//go:build !node_shard || node_assistant

package node

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func queuedNow(p *nodeassistant.Process) []string {
	return nodeassistant.QueueTexts(p.Queued())
}

func waitForPushedQueue(t *testing.T, fh *fakeHub, want []string) {
	t.Helper()
	waitFor(t, "pushed queue update", func() bool {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		s, ok := fh.pushedSessions[queueTestID]
		return ok && slices.Equal(s.Queued, want)
	})
}

// If rewriting a cancelled message fails on an idle process, p.busy must not stay stuck true and the session update
// must still be published.
func TestAssistantEditQueueRewriteErrorRestoresIdleBusyAndNotifies(t *testing.T) {
	n, p, f := queueTestProc(t, "a", "b")
	fh := withFakeHub(t, n)
	n.notifySessions()
	waitForPushedQueue(t, fh, []string{"a", "b"})

	ids := []string{}
	for _, l := range f.userLines() {
		ids = append(ids, l.id)
	}
	f.mu.Lock()
	f.onControl = func(req map[string]any) {
		if req["message_uuid"] == ids[1] {
			p.ReleaseTurn()
			f.mu.Lock()
			f.failUsers = errors.New("broken pipe")
			f.mu.Unlock()
		}
	}
	f.mu.Unlock()

	_, err := n.assistantEditQueue(context.Background(), queueTestID, []int{1, 0}, nil)
	if err == nil || !strings.Contains(err.Error(), "broken pipe") {
		t.Fatalf("edit error = %v, want broken pipe", err)
	}
	busy := nowOf(p).Busy
	if busy {
		t.Fatal("p.busy stayed true after writeQueuedAgain failed on an idle process")
	}
	waitFor(t, "finished session update with empty queue", func() bool {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		s, ok := fh.pushedSessions[queueTestID]
		return ok && s.Status == proto.StatusDone && len(s.Queued) == 0
	})
}
