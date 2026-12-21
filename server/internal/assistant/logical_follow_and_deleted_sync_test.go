//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type followTargetCall struct {
	machine string
	session string
	on      bool
}

type followTargetDevs struct {
	mu    sync.Mutex
	calls []followTargetCall
}

func (d *followTargetDevs) Follow(_ context.Context, machine, session string, on bool) error {
	d.mu.Lock()
	d.calls = append(d.calls, followTargetCall{machine: machine, session: session, on: on})
	d.mu.Unlock()
	return nil
}

func TestLogicalSessionFollowRoutesThroughFleetFollow(t *testing.T) {
	s, f, d, _ := logicalPair(t, "codex")
	activatePair(t, d)

	raw, devs := &followTargetDevs{}, overDevs(newFleetDevs())
	devs.follow = raw.Follow
	devs.add("server", "Server")
	devs.setSessions("server", []proto.Session{
		{SessionID: "side-chat", Assistant: true, Agent: "claude", Rev: 100},
		{SessionID: "target-chat", Assistant: true, Agent: "codex", Rev: 100},
	})
	s.devs = logicalTestDevices(devs, s)
	s.logicalChanged()

	for _, m := range []string{DeviceSessionFollow, DeviceSessionUnfollow} {
		method := m
		f.answerNode(method, func(string, json.RawMessage) (any, error) {
			t.Fatalf("unexpected raw node RPC %s", method)
			return nil, nil
		})
	}

	ctx := t.Context()
	if err := s.call(ctx, "server", DeviceSessionFollow, map[string]any{"session_id": "side-chat"}, nil); err != nil {
		t.Fatalf("follow: %v", err)
	}
	if err := s.call(ctx, "server", DeviceSessionUnfollow, map[string]any{"session_id": "side-chat"}, nil); err != nil {
		t.Fatalf("unfollow: %v", err)
	}

	raw.mu.Lock()
	calls := append([]followTargetCall(nil), raw.calls...)
	raw.mu.Unlock()
	if len(calls) != 2 ||
		calls[0] != (followTargetCall{machine: "server", session: "target-chat", on: true}) ||
		calls[1] != (followTargetCall{machine: "server", session: "target-chat", on: false}) {
		t.Fatalf("follow calls = %+v, want follow+unfollow on active segment target-chat", calls)
	}
}

func TestHistorySweepSkipsSoftDeletedPhysicalSessionsSilently(t *testing.T) {
	var mu sync.Mutex
	var logs []string
	capture := func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}

	s, _, database, rt := historyFixture(t, capture)
	ctx := t.Context()

	deletedSess := proto.Session{
		SessionID: "deleted-chat",
		Cwd:       "/home/u/.persona/assistant",
		Assistant: true,
		Agent:     "claude",
		Rev:       10,
	}
	physical := newFleetDevs()
	physical.add("server", "Server")
	physical.setSessions("server", []proto.Session{deletedSess})
	s.devs = logicalTestDevices(physical, s)
	s.logicalChanged()

	if err := database.PutSetting(ctx, deletedConversationsKey, map[string]deletedConversation{
		runtimeListID("server", "deleted-chat"): {Machine: "server", ID: "deleted-chat", At: time.Now()},
	}); err != nil {
		t.Fatalf("PutSetting: %v", err)
	}

	m, ok := s.fleetMachine("server")
	if !ok || !m.isAssistant(deletedSess) {
		t.Fatalf("precondition failed: deleted-chat must qualify as assistant session (ok=%v)", ok)
	}
	if err := s.conversationAvailable(ctx, "server", "deleted-chat"); !isConversationDeletedErr(err) {
		t.Fatalf("precondition failed: expected conversation_deleted error, got %v", err)
	}

	s.historySweep(ctx, database)

	rt.mu.Lock()
	reads := rt.reads
	rt.mu.Unlock()
	if reads != 0 {
		t.Fatalf("unexpected node history reads (%d) for deleted session", reads)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, line := range logs {
		if strings.Contains(line, "synchronize durable conversation") {
			t.Fatalf("unexpected durable sync error log for deleted session: %q", line)
		}
	}
}
