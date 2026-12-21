package dispatchwaitpg

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwait"
	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwaitwire"
)

// rootWakeSenderSample mirrors the root Service adapter the hub assembly writes: it receives the
// stable contract wake and resumes the waiting todo/turn, deduping on EventID.
type rootWakeSenderSample struct {
	seen map[dispatchwaitwire.EventID]int
}

func (s *rootWakeSenderSample) SendDispatchWake(_ context.Context, w dispatchwait.Wake) error {
	if s.seen == nil {
		s.seen = map[dispatchwaitwire.EventID]int{}
	}
	s.seen[w.EventID]++
	return nil
}

// TestWiringSampleCompilesAndRuns is the executable form of the wiring note's Build/Recover/
// callback sample. It compiles with the package test binary even when Postgres is absent (then it
// skips); with PERSONA_TEST_DATABASE_URL it exercises the exact constructor and hooks the hub uses.
func TestWiringSampleCompilesAndRuns(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	sender := &rootWakeSenderSample{}

	// Trusted non-background readers are supplied by the hub with authenticated clients. Here a
	// scripted FuncReader stands in for the PR/CI/deploy/batch reader.
	readers := map[string]dispatchwait.Reader{
		dispatchwait.KindPR: FuncReader(func(_ context.Context, c dispatchwait.Condition, _ string) (dispatchwait.Observation, error) {
			return dispatchwait.Observation{Condition: c, Value: "merged", Cursor: "pr-1", ReadAt: time.Now().UTC()}, nil
		}),
	}
	policy := func(_ context.Context, _ dispatchwait.Condition) error { return nil } // hub uses fail-closed policy
	svc, store, err := NewService(e.db, readers,
		dispatchwait.WithAuthorizer(dispatchwait.NewWhitelist(nil, policy)))
	if err != nil {
		t.Fatal(err)
	}
	sink := WakeSinkFunc(func(ctx context.Context, w dispatchwait.Wake) error {
		return sender.SendDispatchWake(ctx, w)
	})

	// Register a PR wait that is already satisfied by the scripted catch-up read.
	req := dispatchwait.RegisterRequest{
		TodoID: "todo-wiring", Revision: "r1", ActionKey: "ak-wiring", Generation: 1,
		Condition: dispatchwait.Condition{Kind: dispatchwait.KindPR, Reference: "owner/repo#1", Trigger: dispatchwait.TriggerMatch, Target: "merged"},
		Deadline:  time.Now().Add(time.Hour),
	}
	reg, err := svc.Register(ctx, req)
	if err != nil || reg.Wake == nil {
		t.Fatalf("register reg=%+v err=%v want immediate wake", reg, err)
	}
	if _, n, err := RecoverAndRelay(ctx, svc, store, sink, 32); err != nil || n != 1 {
		t.Fatalf("RecoverAndRelay delivered=%d err=%v want 1", n, err)
	}
	if sender.seen[reg.Wake.EventID] != 1 {
		t.Fatalf("sink deliveries for event=%d want 1", sender.seen[reg.Wake.EventID])
	}

	// The startup/tick hook is also directly callable; a second pass must not redeliver.
	if _, delivered, err := RecoverAndRelay(ctx, svc, store, sink, 32); err != nil || delivered != 0 {
		t.Fatalf("second recover delivered=%d err=%v want 0", delivered, err)
	}
}
