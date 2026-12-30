package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

func TestQueueInputRequiresReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		queued         bool
	}{
		{"accepted", `{"result":{"queuedSubmission":{"id":"submission"}}}`, true},
		{"missing ID", `{"result":{"queuedSubmission":{}}}`, false},
		{"refused", `{"error":{"code":-1,"message":"refused"}}`, false},
		{"disconnected", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var conn *CodexConn
			conn = NewCodexWire(nil, func(frame []byte) error {
				if tc.response == "" {
					return context.Canceled
				}
				var req, reply agentexec.CodexMessage
				if json.Unmarshal(frame, &req) != nil || req.Method != "thread/queue/add" || json.Unmarshal([]byte(tc.response), &reply) != nil {
					t.Fatal("invalid request or reply")
				}
				reply.ID = req.ID
				conn.Receive(reply)
				return nil
			}, nil)
			ctx, receipt := sessionexec.WithQueueReceipt(t.Context())
			err := conn.QueueInput(ctx, "thread", "client", nil)
			if (err == nil) != tc.queued || receipt.Queued() != tc.queued || receipt.Durable() {
				t.Fatalf("queued=%v durable=%v err=%v", receipt.Queued(), receipt.Durable(), err)
			}
		})
	}
}

func TestQueueRenewalChecksConnection(t *testing.T) {
	for _, event := range []string{"lost", "renamed", "exited", "expired", "handed over"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const ttl = 30 * time.Second
				stdin := &ledgerInput{}
				p := newProcess(agentexec.ProcessStart{ID: "s", Stdin: stdin})
				p.WatchedOn(nil, nil, false)
				c := NewCodexConn(p, agentexec.CodexLink{Thread: "thread"}, nil)
				cache := &c.queueCache
				cache.Remember("s", []string{"old"}, time.Now().Add(-ttl))
				got, _, _ := c.ProjectCodexQueue("s", "thread", ttl, func() {})
				if !slices.Equal(got, []string{"old"}) {
					t.Fatal(got)
				}
				synctest.Wait()
				var req agentexec.CodexMessage
				if json.Unmarshal(stdin.Bytes(), &req) != nil || req.Method != "thread/queue/list" {
					t.Fatal("renewal must only list")
				}
				switch event {
				case "lost":
					c.Lost()
				case "handed over":
					c.HandedOver()
				case "renamed":
					p.Named("replacement")
				case "exited":
					p.Ended()
				case "expired":
					time.Sleep(codexqueue.ListTimeout + time.Second) // sleep-ok: advance synctest past the wire deadline
				}
				c.Receive(agentexec.CodexMessage{ID: req.ID, Result: agentexec.CodexPayload(`{"data":[{"id":"a","input":[{"type":"text","text":"late"}]}]}`)})
				synctest.Wait()
				if texts, _, fresh := cache.Displayed("s", ttl); fresh || len(texts) > 0 {
					t.Fatalf("revived queue: %v", texts)
				}
			})
		})
	}
}

func TestQueueRestartRetiresOldProcess(t *testing.T) {
	var owner Owner
	start := func() *CodexConn {
		p := newProcess(agentexec.ProcessStart{ID: "s"})
		p.WatchedOn(nil, nil, false)
		c := NewCodexConn(p, agentexec.CodexLink{Thread: "thread"}, nil)
		owner.Register("s", "", p)
		return c
	}
	old := start()
	old.queueCache.Remember("s", []string{"old"}, time.Now())
	if !owner.DetachForRestart(old.Process(), nil, false) {
		t.Fatal("detach")
	}
	current := start()
	if got, _, _ := current.ProjectCodexQueue("s", "thread", time.Minute, func() {}); len(got) > 0 {
		t.Fatal(got)
	}
	current.queueCache.Remember("s", []string{"new"}, time.Now())
	old.queueCache.Remember("s", []string{"late"}, time.Now())
	old.Exited()
	owner.Forget("s", "", old.Process())
	if got, ok := old.queueCache.Cached("s", time.Now(), time.Minute); ok {
		t.Fatal(got)
	}
	if got, _, _ := current.ProjectCodexQueue("s", "thread", time.Minute, func() {}); !slices.Equal(got, []string{"new"}) {
		t.Fatal(got)
	}
}
