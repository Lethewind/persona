package urgentcall

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
)

type casRejectStore struct {
	CallStore
	stored  db.UrgentCall
	ok      bool
	err     error
	updates int
}

func (s *casRejectStore) UrgentCall(context.Context, string) (db.UrgentCall, bool, error) {
	return s.stored, true, nil
}

func (s *casRejectStore) UpdateUrgentCall(_ context.Context, c db.UrgentCall) (bool, error) {
	s.updates++
	if s.err != nil {
		return false, s.err
	}
	if !s.ok {
		return false, nil
	}
	s.stored = c
	return true, nil
}

func TestUrgentBroadcastRequiresSavedCAS(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	t.Run("urgentMissed_does_not_broadcast_when_cas_loses_or_errors", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			call db.UrgentCall
			err  error
		}{
			{name: "non_policy_cas_conflict", call: db.UrgentCall{ID: "c1", Why: WhyTest, State: CallRinging, Attempt: 1}},
			{name: "attempt1_cas_conflict", call: db.UrgentCall{ID: "c2", Why: WhyRule, State: CallRinging, Attempt: 1}},
			{name: "attempt2_cas_conflict", call: db.UrgentCall{ID: "c3", Why: WhyRule, State: CallRinging, Attempt: 2}},
			{name: "attempt1_store_error", call: db.UrgentCall{ID: "c4", Why: WhyRule, State: CallRinging, Attempt: 1}, err: errors.New("db write failed")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				base := platformtest.NewBase(t)
				host := &meetingHost{fakeHost: fakeHost{base}}
				c := New(host)
				st := &casRejectStore{stored: tc.call, ok: false, err: tc.err}
				c.urgentMissed(t.Context(), st, tc.call, now)
				if st.updates != 1 {
					t.Fatalf("updates = %d, want 1", st.updates)
				}
				if got := base.Events(); len(got) != 0 {
					t.Fatalf("urgentMissed broadcast %d event(s) despite failed CAS/save: %+v", len(got), got)
				}
				if host.pushes != 0 {
					t.Fatalf("urgentMissed pushed %d time(s) despite failed CAS/save", host.pushes)
				}
			})
		}
	})

	t.Run("urgentRetry_card_settled_does_not_broadcast_when_cas_loses_or_errors", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{name: "cas_conflict"},
			{name: "store_error", err: errors.New("db write failed")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				base := platformtest.NewBase(t)
				c := New(fakeHost{base})
				call := db.UrgentCall{ID: "c-retry", Why: WhyRule, State: CallMissed, Step: StepRetry, InteractionID: "ix-done"}
				st := &casRejectStore{stored: call, ok: false, err: tc.err}
				c.urgentRetry(t.Context(), st, call, now)
				if st.updates != 1 {
					t.Fatalf("updates = %d, want 1", st.updates)
				}
				if got := base.Events(); len(got) != 0 {
					t.Fatalf("urgentRetry broadcast %d event(s) despite failed CAS/save: %+v", len(got), got)
				}
			})
		}
	})

	t.Run("reportCall_missed_does_not_broadcast_when_call_already_answered", func(t *testing.T) {
		base := platformtest.NewBase(t)
		c := New(fakeHost{base})
		ringing := db.UrgentCall{ID: "c-race", Why: WhyRule, State: CallRinging, Attempt: 1, Version: 1}
		answered := ringing
		answered.State, answered.Version = CallAnswered, 2
		reads := 0
		st := &casRejectStore{stored: ringing, ok: false}
		// Simulate first read seeing ringing, then another phone answering before UpdateUrgentCall runs.
		raceStore := &raceCallStore{
			casRejectStore: st,
			onRead: func() db.UrgentCall {
				reads++
				if reads == 1 {
					return ringing
				}
				return answered
			},
		}
		got, err := c.reportCall(t.Context(), raceStore, ringing.ID, callReport{state: CallMissed}, now)
		if err != nil {
			t.Fatalf("reportCall(CallMissed) err = %v", err)
		}
		if got.State != CallAnswered {
			t.Fatalf("reportCall returned state %q, want %q", got.State, CallAnswered)
		}
		if evs := base.Events(); len(evs) != 0 {
			t.Fatalf("reportCall(CallMissed) broadcast %d event(s) after losing CAS to answer: %+v", len(evs), evs)
		}
	})

	t.Run("successful_cas_still_broadcasts", func(t *testing.T) {
		base := platformtest.NewBase(t)
		c := New(fakeHost{base})
		call := db.UrgentCall{ID: "c-ok-miss", Why: WhyRule, State: CallRinging, Attempt: 1}
		st := &casRejectStore{stored: call, ok: true}
		c.urgentMissed(t.Context(), st, call, now)
		if evs := base.Events(); len(evs) != 1 || evs[0]["state"] != CallMissed {
			t.Fatalf("urgentMissed events = %+v, want one missed event", evs)
		}

		base2 := platformtest.NewBase(t)
		c2 := New(fakeHost{base2})
		retryCall := db.UrgentCall{ID: "c-ok-cancel", Why: WhyRule, State: CallMissed, Step: StepRetry, InteractionID: "ix-done"}
		st2 := &casRejectStore{stored: retryCall, ok: true}
		c2.urgentRetry(t.Context(), st2, retryCall, now)
		if evs := base2.Events(); len(evs) != 1 || evs[0]["state"] != CallCancelled {
			t.Fatalf("urgentRetry events = %+v, want one cancelled event", evs)
		}
	})
}

type raceCallStore struct {
	*casRejectStore
	onRead func() db.UrgentCall
}

func (s *raceCallStore) UrgentCall(context.Context, string) (db.UrgentCall, bool, error) {
	return s.onRead(), true, nil
}
