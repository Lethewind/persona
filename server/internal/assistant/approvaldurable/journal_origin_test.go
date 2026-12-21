package approvaldurable

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestJournalResultOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, machine, session, status string
		deliveries                     int
	}{
		{"no conversation", "", "", "resolved", 0},
		{"missing machine", "", "s1", "resolved", 0},
		{"missing session", "mac", "", "denied", 0},
		{"blank session", "mac", "  ", "cancelled", 0},
		{"blank machine", "  ", "s1", "approved", 0},
		{"uncertain execution", "", "", "failed", 0},
		{"known conversation", "mac", "s1", "approved", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newHandoverPort(t, nil, false)
			entry := JournalEntry{ID: "ix_origin", MachineID: tc.machine, SessionID: tc.session,
				Kind: proto.IxPermission, Status: tc.status, Result: "Owner decision", Finalized: true, UpdatedAt: time.Now().UTC()}
			if err := p.Store().PutSetting(t.Context(), JournalSetting, []JournalEntry{entry}); err != nil {
				t.Fatal(err)
			}
			// Restart twice against the same store, including a retry pass.
			for range 2 {
				var flow JournalFlow
				flow.DeliverResults(p)
				flow.DeliverResults(p)
				if got := len(p.deliveries()); got != tc.deliveries || flow.Retry {
					t.Fatalf("got %d deliveries, retry=%v, want %d and no retry", got, flow.Retry, tc.deliveries)
				}
				got, found, err := flow.Find(p, t.Context(), func(a JournalEntry) bool { return a.ID == entry.ID })
				if err != nil || found != (tc.status == "failed") || (found && !got.SameResult(entry)) {
					t.Fatalf("journal after delivery: found=%v, entry=%+v, err=%v", found, got, err)
				}
			}
		})
	}
}

type retryOriginPort struct {
	*handoverPort
	flow                 JournalFlow
	history, revocations atomic.Int32
}

func (p *retryOriginPort) FinishRecovered(entry JournalEntry) error {
	if p.history.Add(1) == 1 {
		return errors.New("history unavailable")
	}
	return p.flow.Finalized(p, context.Background(), entry)
}

func (p *retryOriginPort) RevokeDetachedGrant(context.Context, JournalEntry) error {
	if p.revocations.Add(1) == 1 {
		return errors.New("grant store unavailable")
	}
	return nil
}

func TestJournalWithoutOriginRetriesOnlyUnfinishedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &retryOriginPort{handoverPort: newHandoverPort(t, nil, false)}
		entry := JournalEntry{ID: "ix_web", Kind: proto.IxPermission, Status: "denied",
			Result: "Owner declined", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
		if err := p.Store().PutSetting(t.Context(), JournalSetting, []JournalEntry{entry}); err != nil {
			t.Fatal(err)
		}
		p.flow.DeliverResults(p)
		check := func(history, revocations int32, pending bool) {
			t.Helper()
			synctest.Wait()
			p.flow.Mu.Lock()
			retry := p.flow.Retry
			p.flow.Mu.Unlock()
			finished, revoked := p.history.Load(), p.revocations.Load()
			got, found, err := p.flow.Find(p, t.Context(), func(a JournalEntry) bool { return a.ID == entry.ID })
			if err != nil || found != pending || (found && got.Finalized != (history == 2)) ||
				finished != history || revoked != revocations || retry != pending || len(p.deliveries()) != 0 {
				t.Fatalf("found=%v finalized=%v history=%d revocations=%d retry=%v deliveries=%d err=%v",
					found, got.Finalized, finished, revoked, retry, len(p.deliveries()), err)
			}
		}
		// Observe the journal at successive retry boundaries on the fake clock.
		ticks := time.NewTicker(resultRetryDelay)
		defer ticks.Stop()
		check(1, 0, true)
		<-ticks.C
		check(2, 1, true)
		<-ticks.C
		check(2, 2, false)
		<-ticks.C
		check(2, 2, false)
	})
}
