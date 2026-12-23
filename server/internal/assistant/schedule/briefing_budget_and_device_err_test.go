package schedule

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

type deviceErrTestHost struct {
	*fallbackHost
	deviceWithErr func(ctx context.Context, id string) (assistantwire.Device, bool, error)
}

func (h *deviceErrTestHost) DeviceWithErr(ctx context.Context, id string) (assistantwire.Device, bool, error) {
	if h.deviceWithErr != nil {
		return h.deviceWithErr(ctx, id)
	}
	d, ok := h.fallbackHost.Device(ctx, id)
	return d, ok, nil
}

type blockingBriefing struct {
	onPrepare func(ctx context.Context, task *Task, at time.Time, skip func() bool) bool
}

func (b blockingBriefing) Prepare(ctx context.Context, task *Task, at time.Time, skip func() bool) bool {
	if b.onPrepare != nil {
		return b.onPrepare(ctx, task, at, skip)
	}
	return false
}
func (b blockingBriefing) InputsQuiet(context.Context, Task, time.Time) bool                 { return false }
func (b blockingBriefing) Sent(ScheduleRun, Task)                                            {}
func (b blockingBriefing) Reached(string)                                                    {}
func (b blockingBriefing) NotStarted(context.Context, Task, ScheduleRun, bool)               {}
func (b blockingBriefing) Fallback(context.Context, ScheduleRun, Task, assistantwire.Device) {}

func isOfflineMessage(err error) bool {
	var msg *i18n.Message
	return errors.As(err, &msg) && msg.Key == "assistant-schedule.execution_offline"
}

func TestPrepareRoutineFactsBudgetIsolatesDispatchContext(t *testing.T) {
	prevTimeout := routineFactsTimeout
	routineFactsTimeout = 40 * time.Millisecond
	t.Cleanup(func() { routineFactsTimeout = prevTimeout })

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, fh := newFallbackHarness(t, false, runCtx)
	var factsDeadlineOK bool
	var factsCtxErr error
	brief := blockingBriefing{
		onPrepare: func(ctx context.Context, _ *Task, _ time.Time, _ func() bool) bool {
			deadline, ok := ctx.Deadline()
			factsDeadlineOK = ok && time.Until(deadline) <= 2*routineFactsTimeout
			<-ctx.Done()
			factsCtxErr = ctx.Err()
			return false
		},
	}
	c := NewWithFeatures(fh, brief, nil, fh.PushRoutine)
	c.sched.Loaded = true
	c.setTransientRandForTest(func(int64) int64 { return 0 })

	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	task := fallbackTask(now)
	task.Facts = true
	task.RunSessionID, task.RunLauncher = "", ""
	c.sched.Tasks = []Task{task}

	dispatch := &scheduledDispatchTracker{ctx: runCtx}
	res := c.runTaskOnce(task, now, now, false, false, 0, dispatch)
	if !factsDeadlineOK {
		t.Fatal("prepareRoutineFacts did not enforce an isolated timeout budget")
	}
	if factsCtxErr != context.DeadlineExceeded {
		t.Fatalf("facts context error = %v, want %v", factsCtxErr, context.DeadlineExceeded)
	}
	if res.err != nil {
		t.Fatalf("dispatch failed after routine facts timeout: %v", res.err)
	}
	if !res.handled || res.sess.SessionID == "" {
		t.Fatalf("expected dispatch to continue and start conversation, got handled=%v sess=%+v", res.handled, res.sess)
	}
}

func TestTaskExecutionDeviceQueryErrorsAreTransientNotOffline(t *testing.T) {
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, fh := newFallbackHarness(t, false, runCtx)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	task := fallbackTask(now)
	task.RunSessionID, task.RunLauncher = "", ""

	cases := []struct {
		name          string
		queryErr      error
		wantTransient bool
	}{
		{name: "deadline exceeded", queryErr: context.DeadlineExceeded, wantTransient: true},
		{name: "rpc closed", queryErr: rpc.ErrClosed, wantTransient: true},
		{name: "temporary db error", queryErr: errors.New("database lock wait timeout"), wantTransient: true},
		{name: "context canceled", queryErr: context.Canceled, wantTransient: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &deviceErrTestHost{
				fallbackHost: fh,
				deviceWithErr: func(context.Context, string) (assistantwire.Device, bool, error) {
					return assistantwire.Device{}, false, tc.queryErr
				},
			}
			c := NewWithFeatures(h, nil, nil, h.PushRoutine)
			c.sched.Loaded = true

			_, err := c.taskExecutionOn(context.Background(), task, "mac", true)
			if err == nil {
				t.Fatal("expected error when device inventory query fails")
			}
			if isOfflineMessage(err) {
				t.Fatalf("device query failure must not masquerade as execution_offline: %v", err)
			}
			if !errors.Is(err, tc.queryErr) {
				t.Fatalf("returned error %v does not wrap %v", err, tc.queryErr)
			}
			if got := isTransientPreDeliveryError(err); got != tc.wantTransient {
				t.Fatalf("isTransientPreDeliveryError(%v) = %v, want %v", err, got, tc.wantTransient)
			}
		})
	}
}

func TestTaskExecutionGenuineOfflineOrMissingStillReturnsOffline(t *testing.T) {
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, fh := newFallbackHarness(t, false, runCtx)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	task := fallbackTask(now)
	task.RunSessionID, task.RunLauncher = "", ""

	cases := []struct {
		name string
		dev  assistantwire.Device
		ok   bool
	}{
		{name: "missing from valid list", dev: assistantwire.Device{}, ok: false},
		{name: "offline in valid list", dev: assistantwire.Device{ID: "mac", Online: false}, ok: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &deviceErrTestHost{
				fallbackHost: fh,
				deviceWithErr: func(context.Context, string) (assistantwire.Device, bool, error) {
					return tc.dev, tc.ok, nil
				},
			}
			c := NewWithFeatures(h, nil, nil, h.PushRoutine)
			c.sched.Loaded = true

			_, err := c.taskExecutionOn(context.Background(), task, "mac", true)
			if !isOfflineMessage(err) {
				t.Fatalf("taskExecutionOn error = %v, want assistant-schedule.execution_offline", err)
			}
			if isTransientPreDeliveryError(err) {
				t.Fatalf("genuine offline device error must not be classified as transient: %v", err)
			}
		})
	}
}

func TestRunTaskRetriesTransientDeviceLookupErrorThenSucceeds(t *testing.T) {
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, fh := newFallbackHarness(t, false, runCtx)
	var attempts atomic.Int32
	h := &deviceErrTestHost{
		fallbackHost: fh,
		deviceWithErr: func(_ context.Context, id string) (assistantwire.Device, bool, error) {
			if attempts.Add(1) == 1 {
				return assistantwire.Device{}, false, context.DeadlineExceeded
			}
			return assistantwire.Device{ID: id, Name: "Mac", Online: true}, true, nil
		},
	}
	c := NewWithFeatures(h, nil, nil, h.PushRoutine)
	c.sched.Loaded = true
	c.setTransientRandForTest(func(int64) int64 { return 0 })
	c.SetTransientRetryPolicy(2, 0, time.Millisecond, 5*time.Millisecond, 0, 0)

	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	task := fallbackTask(now)
	task.RunSessionID, task.RunLauncher = "", ""
	c.sched.Tasks = []Task{task}

	sess, err := c.RunTask(task, now, now, false, false)
	if err != nil {
		t.Fatalf("RunTask failed instead of retrying transient device lookup error: %v", err)
	}
	if sess.SessionID == "" {
		t.Fatal("expected retried RunTask to start a session")
	}
	if got := attempts.Load(); got < 2 {
		t.Fatalf("DeviceWithErr attempts = %d, want >= 2 (initial timeout + retry)", got)
	}
}
