package sessionexec

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestLeaseChangesWhileQueued(t *testing.T) {
	var d Directory
	route := proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "pane"}
	a, err := d.Routes().Admit("s", route, "a:1")
	if err != nil {
		t.Fatal(err)
	}
	release := d.Writes().Take("s")
	entered := make(chan struct{})
	done := make(chan error)
	go func() {
		finish, err := d.Begin(t.Context(), "s", a, func() error { close(entered); return nil })
		if err == nil {
			finish()
		}
		done <- err
	}()
	<-entered
	if d.Input().Idle("s", 0) {
		t.Fatal("stop overtook waiting input")
	}
	other := d.Writes().Take("other")
	d.Routes().Advance("s", proto.SessionRouteRef{}, "a:2")
	release()
	var e *rpc.Error
	if err := <-done; !errors.As(err, &e) || e.Code != proto.CodeStaleRoute || DeliveredOf(e) != "none" {
		t.Fatalf("stale send: %v", err)
	}
	other()
	if !d.Input().Idle("s", 0) {
		t.Fatal("leaked input reservation")
	}
}

func TestWrappedAmbiguousDelivery(t *testing.T) {
	var d Deliveries
	err := errors.Join(errors.New("disconnect"), Uncertain(errors.New("timeout")))
	if got := d.Once("m", func() error { return err }); got != err {
		t.Fatal(got)
	}
	if got := d.Once("m", func() error { t.Fatal("replayed input"); return nil }); got != err {
		t.Fatal(got)
	}
}

func TestInputWatchArrival(t *testing.T) {
	var in Input
	// Cancels on concurrent Arrive while watched.
	var fired atomic.Int32
	unwatch := in.WatchArrival("s1", func() { fired.Add(1) })
	leave := in.Arrive("s1")
	if fired.Load() != 1 {
		t.Fatalf("WatchArrival fired = %d on Arrive, want 1", fired.Load())
	}
	unwatch()
	leave()

	// Unwatching stops notifications on subsequent Arrive.
	leave2 := in.Arrive("s1")
	if fired.Load() != 1 {
		t.Fatalf("unwatched callback fired = %d, want 1", fired.Load())
	}

	// Watching while input is already pending cancels immediately.
	var immediate atomic.Int32
	unwatch2 := in.WatchArrival("s1", func() { immediate.Add(1) })
	unwatch2()
	leave2()
	if immediate.Load() != 1 {
		t.Fatalf("immediate pending WatchArrival fired = %d, want 1", immediate.Load())
	}
}
func TestSentLogOnce(t *testing.T) {
	var l Deliveries
	var typed atomic.Int32
	deliver := func() error { typed.Add(1); return nil }
	if err := l.Once("m1", deliver); err != nil || l.Once("m1", deliver) != nil || typed.Load() != 1 {
		t.Fatalf("a delivered message is typed once, got %d", typed.Load())
	}
	// Refused: nothing typed, so the retry runs.
	refuse := func() error { return &rpc.Error{Code: "input_draft", Data: []byte(`{"delivered":"none"}`)} }
	_ = l.Once("m2", refuse)
	if err := l.Once("m2", deliver); err != nil || typed.Load() != 2 {
		t.Fatalf("retry after a refusal: %v %d", err, typed.Load())
	}
	// Failed while typing: it may be there, the retry reports the same instead of typing again.
	_ = l.Once("m3", func() error { return Uncertain(errors.New("socket closed")) })
	if err := l.Once("m3", deliver); err == nil || typed.Load() != 2 {
		t.Fatalf("retry after an uncertain send: %v %d", err, typed.Load())
	}
	// A retry while the first is still typing waits for it.
	release := make(chan struct{})
	started := make(chan struct{})
	go func() { _ = l.Once("m4", func() error { close(started); <-release; typed.Add(1); return nil }) }()
	<-started
	done := make(chan error)
	go func() { done <- l.Once("m4", deliver) }()
	close(release)
	if err := <-done; err != nil || typed.Load() != 3 {
		t.Fatalf("concurrent retry: %v %d", err, typed.Load())
	}
	// No id: every call sends.
	_ = l.Once("", deliver)
	_ = l.Once("", deliver)
	if typed.Load() != 5 {
		t.Fatal(typed.Load())
	}
}

func TestDeliveriesRetainsDedupeOnTimeoutAndUnconfirmedErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"deadline exceeded", context.DeadlineExceeded},
		{"raw error", errors.New("socket timeout")},
		{"rpc error without delivered none", &rpc.Error{Code: "timeout", Message: "timed out"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d Deliveries
			var calls atomic.Int32
			got := d.Once("msg-1", func() error {
				calls.Add(1)
				return tc.err
			})
			if !MaybeDelivered(got) {
				t.Fatalf("first error = %v, want converged delivered=unknown", got)
			}
			retry := d.Once("msg-1", func() error {
				calls.Add(1)
				return nil
			})
			if calls.Load() != 1 {
				t.Fatalf("replayed send after %s: calls=%d, want 1", tc.name, calls.Load())
			}
			if !MaybeDelivered(retry) {
				t.Fatalf("retry error = %v, want cached delivered=unknown", retry)
			}
			rec, replaceable := d.Completed("msg-1")
			if rec == nil || !replaceable {
				t.Fatalf("Completed(msg-1) = (%v, %v), want replaceable ambiguous receipt", rec, replaceable)
			}
			// Echo unconfirmed restores previous ambiguous attempt rather than deleting dedupe key.
			unconfirmed := &rpc.Error{Code: proto.CodeEchoUnconfirmed, Message: "unconfirmed"}
			if err := d.OnceReplacing("msg-1", rec, func() error { return unconfirmed }); err != unconfirmed {
				t.Fatalf("OnceReplacing(echo_unconfirmed) = %v, want %v", err, unconfirmed)
			}
			if again := d.Once("msg-1", func() error { calls.Add(1); return nil }); !MaybeDelivered(again) || calls.Load() != 1 {
				t.Fatalf("retry after echo_unconfirmed = %v, calls=%d, want cached unknown with 1 call", again, calls.Load())
			}
		})
	}
}

func TestConnectionReplacementInvalidatesOutstandingOperations(t *testing.T) {
	var ref ConnectionRef[string]
	old := ref.Bind("peer")
	if !old.Current() || ref.Snapshot() != old {
		t.Fatal("transport resume lost binding")
	}
	next := ref.Bind("peer")
	if old.Current() || old.Release() || !next.Current() {
		t.Fatal("stale detach displaced the new peer")
	}
	if !next.Release() || ref.Load() != "" || next.Current() {
		t.Fatal("connection still published")
	}
	if fresh := ref.Bind("new"); fresh.generation <= next.generation {
		t.Fatal("generation reused after disconnect")
	}
}

func TestStopRequiresRetirementBeforeAllowingSupervisorResume(t *testing.T) {
	cause, retire := proto.StopIdle, false
	if _, err := ResolveStop(cause, retire, true, true); err == nil {
		t.Fatal("automatic stop without retirement")
	}
	if cause, err := ResolveStop(cause, retire, true, false); err != nil || cause != proto.StopUser {
		t.Fatalf("ordinary stop: %q %v", cause, err)
	}
	retire = true
	if cause, err := ResolveStop(cause, retire, true, true); err != nil || cause != proto.StopIdle {
		t.Fatalf("idle stop: %q %v", cause, err)
	}
	cause = proto.StopRestart
	if _, err := ResolveStop(cause, retire, true, true); err == nil {
		t.Fatal("restart closed a terminal")
	}
}

func TestReplacementWhileWaitingForStartup(t *testing.T) {
	var d Directory
	old := d.Connect(t.Context())
	lease := Admission{}.On(old)
	release, err := d.Begin(t.Context(), "waiting", lease, func() error {
		// Startup can drive the first prompt itself and replace the manager.
		d.Writes().Take("waiting")()
		d.Connect(t.Context())
		return nil
	})
	if release != nil || !errors.Is(err, context.Canceled) || !d.Input().Idle("waiting", 0) {
		t.Fatalf("replaced startup committed or retained the input slot: %v", err)
	}
}

// A queued send leaves the line only once it owns the input slot.
func TestInputTurnLeavesTheLineOnlyWithTheLock(t *testing.T) {
	var d Directory
	release, err := d.Begin(t.Context(), "session", Admission{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	next := make(chan func(), 1)
	go func() {
		unlock, err := d.Begin(t.Context(), "session", Admission{}, func() error { close(ready); return nil })
		if err != nil {
			t.Error(err)
		}
		next <- unlock
	}()
	<-ready
	tail := d.Waiting("session")
	if tail == nil {
		t.Fatal("second operation left the line before receiving the input slot")
	}
	select {
	case <-tail:
		t.Fatal("queued operation overtook the first input")
	default:
	}
	release()
	unlock := <-next
	defer unlock()
	select {
	case <-tail:
	default:
		t.Fatal("operation did not leave the line when it received the input slot")
	}
}

func TestQueuedReceiptSurvivesRetryUntilRestartOrExpiry(t *testing.T) {
	for _, durable := range []bool{false, true} {
		var d Deliveries
		calls := 0
		send := func() (QueueReceipt, error) {
			calls++
			ctx, q := WithQueueReceipt(t.Context())
			MarkQueued(ctx, durable)
			return *q, nil
		}
		// A repeat answered from the first send's receipt says it is one (Replayed): it sent nothing new.
		check := func(log *Deliveries, want int, replay bool) {
			t.Helper()
			q, err := log.OnceQueued("relay", send)
			if err != nil || calls != want || !q.Queued() || q.Durable() != durable || q.Replayed() != replay {
				t.Fatalf("durable=%v: receipt=%+v calls=%d want=%d replayed want %v err=%v", durable, q, calls, want, replay, err)
			}
		}
		check(&d, 1, false)
		d.sent["relay"].at = time.Now().Add(-11 * time.Minute)
		check(&d, 1, true)
		d.sent["relay"].at = time.Now().Add(-relayTTL)
		check(&d, 2, false)
		check(new(Deliveries), 3, false)
	}
}

func TestSendOnceSharesQueueReceipt(t *testing.T) {
	var deliveries Deliveries
	start, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	send := func(ctx context.Context) error {
		if calls.Add(1) == 1 {
			close(start)
			<-release
		}
		MarkQueued(ctx, false)
		return nil
	}
	results := make(chan QueueReceipt, 2)
	attempt := func() {
		q, err := deliveries.SendOnce(t.Context(), "msg", nil, send)
		if err != nil {
			t.Error(err)
		}
		results <- q
	}
	go attempt()
	<-start
	go attempt()
	close(release)
	a, b := <-results, <-results
	if !a.Queued() || !b.Queued() || a.Replayed() == b.Replayed() || calls.Load() != 1 {
		t.Fatalf("receipts=%+v %+v calls=%d", a, b, calls.Load())
	}
	if r, _ := deliveries.Completed("msg"); r == nil || r.ttl != sentTTL {
		t.Fatal("changed client receipt lifetime")
	}
	// A checked ambiguous attempt may be replaced, but only once.
	deliveries.Replace("msg", Uncertain(errors.New("synthetic lost reply")))
	prev, ok := deliveries.Completed("msg")
	if !ok {
		t.Fatal("ambiguous attempt not replaceable")
	}
	for _, replay := range []bool{false, true} {
		q, err := deliveries.SendOnce(t.Context(), "msg", prev, send)
		if err != nil || !q.Queued() || q.Replayed() != replay {
			t.Fatalf("replacement: %+v err=%v", q, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("calls=%d", calls.Load())
	}
	deliveries.sent["msg"].at = time.Now().Add(-sentTTL - time.Second)
	fresh, err := deliveries.SendOnce(t.Context(), "msg", nil, func(context.Context) error { return nil })
	if err != nil || fresh.Replayed() || fresh.Queued() {
		t.Fatalf("expired receipt affected an immediate send: %+v %v", fresh, err)
	}
}
