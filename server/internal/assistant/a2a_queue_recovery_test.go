//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestA2AQueuedRequestDeliversOnNextIdleAfterRestart(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusWorking)
	task, err := s.a2aStart(t.Context(), st, cfg, parent, child, "busy-request", "", "Queued work.", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	if len(h.sentCalls()) != 0 || task.State != a2aSubmitted || task.Events[0].Delivery != a2aQueued || task.Events[0].WaitingSince.IsZero() {
		t.Fatalf("busy recipient did not retain queued input: %+v", task)
	}
	// Even an old request gets its next idle opportunity before timing out.
	task.Events[0].WaitingSince = time.Now().Add(-a2aConfirmFor - time.Minute)
	if err := s.a2aSave(t.Context(), st, task); err != nil {
		t.Fatal(err)
	}
	restarted := New(Options{Hub: h, Store: func() Store { return st }})
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusDone)
	task = a2aProcessOne(t, restarted, st, cfg, task.ID)
	a2aProcessOne(t, restarted, st, cfg, task.ID)
	calls := h.sentCalls()
	if len(calls) != 1 || task.State != a2aWorking || task.Events[0].Delivery != a2aDelivered ||
		!strings.Contains(string(calls[0].Params), a2aDeliveryID(task.ID, 1)) {
		t.Fatalf("queued request did not deliver exactly once on idle: %+v, %+v", task, calls)
	}
}

func TestA2ARecipientClearsUndeliveredRequests(t *testing.T) {
	for _, state := range []string{a2aFailed, a2aComplete} {
		for _, queued := range []bool{false, true} {
			t.Run(state+"/queued="+map[bool]string{false: "false", true: "true"}[queued], func(t *testing.T) {
				s, h, st, cfg, parent, child := a2aFixture(t)
				ctx := t.Context()
				first, err := s.a2aStart(ctx, st, cfg, parent, child, "first", "", "First work.", true, nil)
				if err != nil {
					t.Fatal(err)
				}
				second, err := s.a2aStart(ctx, st, cfg, a2aCaller{Owner: "device:second-sender"}, child, "second", "", "Second work.", false, nil)
				if err != nil || second.State != a2aQueued {
					t.Fatalf("another sender was refused: %+v %v", second, err)
				}
				target := first
				if queued {
					target = second
				}
				args, _ := json.Marshal(a2aToolArgs{Task: target.ID, ID: "clear", State: "progress", Text: "Cannot receive this request."})
				result := s.a2aTool(ctx, child, "a2a_report", args)
				if !result.IsError || !strings.Contains(resultText(result), "report failed or completed to clear it") {
					t.Fatalf("queued progress lacks actionable error: %s", resultText(result))
				}
				args, _ = json.Marshal(a2aToolArgs{Task: target.ID, ID: "clear", State: state, Text: "Cleared by the recipient."})
				for range 2 {
					result = s.a2aTool(ctx, child, "a2a_report", args)
					if result.IsError {
						t.Fatalf("recipient cannot clear queued work idempotently: %s", resultText(result))
					}
				}
				got := a2aProcessOne(t, s, st, cfg, target.ID)
				if got.State != state || got.Events[0].Delivery != a2aDiscarded || len(h.sentCalls()) != 0 {
					t.Fatalf("cleared request was delivered or falsely receipted: %+v", got)
				}
				if queued {
					first, err = decodeA2A(st.A2AGet(ctx, first.ID))
					if err != nil || first.State != a2aSubmitted {
						t.Fatalf("clearing FIFO tail disturbed the head: %+v %v", first, err)
					}
				} else {
					second = a2aProcessOne(t, s, st, cfg, second.ID)
					if second.State != a2aWorking || len(h.sentCalls()) != 1 {
						t.Fatalf("recipient cleanup did not drain another sender: %+v", second)
					}
				}
			})
		}
	}
}

func TestA2ARepeatedBusyRequeuesFailAndReleaseNextSender(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	ctx := t.Context()
	first, err := s.a2aStart(ctx, st, cfg, parent, child, "stuck", "", "Stuck work.", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.sendErr = &rpc.Error{Code: "a2a_session_busy", Message: "private node output must not be persisted"}
	first = a2aProcessOne(t, s, st, cfg, first.ID)
	if first.Events[0].Delivery != a2aQueued || first.Events[0].DeliveryReason == "" {
		t.Fatalf("definite refusal lost its reason: %+v", first)
	}
	since := first.Events[0].WaitingSince
	first = a2aProcessOne(t, s, st, cfg, first.ID)
	if !first.Events[0].WaitingSince.Equal(since) {
		t.Fatal("busy retry reset the delivery deadline")
	}
	first.Events[0].WaitingSince = time.Now().Add(-a2aConfirmFor - time.Minute)
	first.Events[0].At = first.Events[0].WaitingSince
	if err := s.a2aSave(ctx, st, first); err != nil {
		t.Fatal(err)
	}
	view := first.View()
	meta := a2aTaskWire(first, nil, false).Metadata
	if view.WaitingSeconds < 600 || view.WaitingReason == "" || (meta["personaWaitingSeconds"].(int64) < view.WaitingSeconds || meta["personaWaitingSeconds"].(int64) > view.WaitingSeconds+1) || meta["personaWaitingReason"] != view.WaitingReason {
		t.Fatalf("sender lacks waiting age/reason: %+v, %+v", view, meta)
	}
	second, err := s.a2aStart(ctx, st, cfg, a2aCaller{Owner: "device:another-sender"}, child, "next", "", "Next work.", false, nil)
	if err != nil || second.State != a2aQueued {
		t.Fatalf("another sender was refused by the stuck task: %+v %v", second, err)
	}
	restarted := New(Options{Hub: h, Store: func() Store { return st }})
	first = a2aProcessOne(t, restarted, st, cfg, first.ID)
	last := first.Events[len(first.Events)-1]
	if first.State != a2aFailed || first.Events[0].Delivery != a2aDiscarded || last.Delivery != a2aQueued ||
		!strings.Contains(last.Text, "ten minutes") || !strings.Contains(last.Text, "node could not accept") || strings.Contains(last.Text, "private") {
		t.Fatalf("busy requeue did not fail with a safe, durable reason: %+v", first)
	}
	h.sendErr = nil
	second = a2aProcessOne(t, restarted, st, cfg, second.ID)
	if second.State != a2aWorking || second.Events[0].Delivery != a2aDelivered {
		t.Fatalf("failed head did not release next sender: %+v", second)
	}
	setStatus(h.fakeHub, parent.Ref.Machine, parent.Ref.Session, proto.StatusDone)
	first = a2aProcessOne(t, restarted, st, cfg, first.ID)
	if first.Events[len(first.Events)-1].Delivery != a2aDelivered {
		t.Fatal("failure reason did not reach the sending session")
	}
}

func TestA2AQueuedDeliveryTimesOutWhileRecipientRemainsBusy(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusWorking)
	task, err := s.a2aStart(t.Context(), st, cfg, parent, child, "busy", "", "Work.", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	task.Events[0].WaitingSince = time.Now().Add(-a2aConfirmFor - time.Minute)
	if err := s.a2aSave(t.Context(), st, task); err != nil {
		t.Fatal(err)
	}
	task = a2aProcessOne(t, s, st, cfg, task.ID)
	if task.State != a2aFailed || len(h.sentCalls()) != 0 || !strings.Contains(task.Events[len(task.Events)-1].Text, "live and idle") {
		t.Fatalf("busy recipient left a queued task stuck forever: %+v", task)
	}
}

func TestA2AQueuedResultSenderPresence(t *testing.T) {
	for _, tc := range []struct {
		name           string
		unlisted, aged bool
	}{{"offline", false, false}, {"unlisted_fresh_and_recovers", true, false}, {"unlisted_aged", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, h, st, cfg, parent, child := a2aFixture(t)
			ctx := t.Context()
			task, err := s.a2aStart(ctx, st, cfg, parent, child, "request", "", "Work.", true, nil)
			if err != nil {
				t.Fatal(err)
			}
			task = a2aProcessOne(t, s, st, cfg, task.ID)
			task, err = s.a2aMutate(ctx, st, cfg, a2aSessionCaller(child), task.ID, func(task *a2aTask) (bool, error) {
				return a2aReport(task, child, "done", a2aComplete, "Result must survive sender absence.")
			})
			if err != nil {
				t.Fatal(err)
			}
			i := len(task.Events) - 1
			task.Events[i].At = time.Now().Add(-time.Hour)
			if tc.aged {
				task.Events[i].WaitingSince = time.Now().Add(-a2aConfirmFor - time.Minute)
			}
			if err := s.a2aSave(ctx, st, task); err != nil {
				t.Fatal(err)
			}
			var parentRow proto.Session
			h.mu.Lock()
			rows := h.sessions[parent.Ref.Machine]
			kept := rows[:0]
			for _, row := range rows {
				if row.SessionID == parent.Ref.Session {
					parentRow = row
				} else {
					kept = append(kept, row)
				}
			}
			if tc.unlisted {
				h.sessions[parent.Ref.Machine] = kept
			}
			h.mu.Unlock()
			if !tc.unlisted {
				setStatus(h.fakeHub, parent.Ref.Machine, parent.Ref.Session, proto.StatusOffline)
			}
			task = a2aProcessOne(t, s, st, cfg, task.ID)
			want := a2aQueued
			if tc.aged {
				want = a2aExpired
			}
			if task.Events[i].Delivery != want {
				t.Fatalf("delivery=%q want %q: %+v", task.Events[i].Delivery, want, task)
			}
			if tc.aged {
				return
			}
			if tc.unlisted && task.Events[i].WaitingSince.IsZero() {
				t.Fatal("missing presence did not start grace")
			}
			if tc.unlisted {
				parentRow.Status, parentRow.State = proto.StatusDone, proto.StateIdle
				h.mu.Lock()
				h.sessions[parent.Ref.Machine] = append(h.sessions[parent.Ref.Machine], parentRow)
				h.mu.Unlock()
			} else {
				setStatus(h.fakeHub, parent.Ref.Machine, parent.Ref.Session, proto.StatusDone)
			}
			task = a2aProcessOne(t, s, st, cfg, task.ID)
			if tc.unlisted {
				task = a2aProcessOne(t, s, st, cfg, task.ID)
			} // first pass clears the saved clock, next delivers
			if task.Events[i].Delivery != a2aDelivered || !task.Events[i].WaitingSince.IsZero() {
				t.Fatalf("recovered sender did not receive result with clear clock: %+v", task.Events[i])
			}
		})
	}
}

func TestA2AIdleNotificationBypassesBusyPollLease(t *testing.T) {
	s, h, st, cfg, parent, child := a2aFixture(t)
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusWorking)
	task, err := s.a2aStart(t.Context(), st, cfg, parent, child, "leased", "", "Deliver on idle.", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A worker checked the busy target and left its next check eight seconds
	// away. An idle notification must make it due without waiting out that lease.
	rows, err := st.A2AClaim(t.Context(), 1)
	if err != nil || len(rows) != 1 || rows[0].ID != task.ID {
		t.Fatalf("claim: %+v %v", rows, err)
	}
	if rows, err := st.A2AClaim(t.Context(), 1); err != nil || len(rows) != 0 {
		t.Fatalf("busy check lease not held: %+v %v", rows, err)
	}
	loopCtx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.a2aLoop(loopCtx) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("A2A loop did not stop")
		}
	})
	setStatus(h.fakeHub, child.Machine, child.Session, proto.StatusDone)
	s.a2aRecipientIdle(t.Context(), child)
	waitFor(t, "idle notification to bypass the eight-second lease", func() bool {
		current, err := decodeA2A(st.A2AGet(t.Context(), task.ID))
		if err != nil {
			t.Fatal(err)
		}
		return current.State == a2aWorking
	})
	if len(h.sentCalls()) != 1 {
		t.Fatalf("idle request was not delivered exactly once: %+v", h.sentCalls())
	}
}
