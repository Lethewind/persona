package startops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start.UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func samplePayload(prompt string) map[string]any {
	return map[string]any{"prompt": prompt, "purpose": "lark.agent", "report_tasks": true}
}

func startReq(opID, role, ext, dev string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", nil)
	if opID != "" {
		r.Header.Set(OpIDHeader, opID)
	}
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	if ext != "" {
		r.Header.Set(assistantwire.ExtensionHeader, ext)
	}
	if dev != "" {
		r.Header.Set(assistantwire.DeviceIDHeader, dev)
	}
	return r
}

func TestDetachedExecutionSurvivesBusDropAndReconcilesOnRetry(t *testing.T) {
	st := NewMemStore(nil, 64)
	d := New()
	const opID = "00000000-0000-4000-8000-000000023538"
	const body = `{"session":{"machine_id":"m1","session_id":"sess-23538"},"launcher_note":"ok"}`

	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32

	// First request drops mid-flight (simulating hub-manager bus disconnect).
	ctx1, cancel1 := context.WithCancel(t.Context())
	done1 := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		r := startReq(opID, "extension", "lark", "").WithContext(ctx1)
		d.ServeStart(ctx1, st, w, r, samplePayload("deploy check"), 5*time.Second, func(execCtx context.Context, _ i18n.Lang, gotOp proto.StartOpID) Outcome {
			if gotOp != opID {
				t.Errorf("got opID %q, want %q", gotOp, opID)
			}
			if runs.Add(1) == 1 {
				close(started)
				select {
				case <-release:
				case <-execCtx.Done():
					t.Errorf("execCtx was cancelled on bus drop: %v", execCtx.Err())
				}
			}
			return Done(http.StatusOK, []byte(body))
		})
		done1 <- w.Code
	}()

	<-started
	cancel1()
	if code := <-done1; code != http.StatusBadGateway {
		t.Fatalf("dropped request status = %d, want 502", code)
	}

	// Retry 1 arrives while the detached start is still running: coalesces onto in-flight start.
	done2 := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		r := startReq(opID, "extension", "lark", "")
		d.ServeStart(t.Context(), st, w, r, samplePayload("deploy check"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
			runs.Add(1)
			return Done(http.StatusOK, []byte(`{"session":{"session_id":"duplicate"}}`))
		})
		done2 <- w
	}()

	close(release)
	w2 := <-done2
	if w2.Code != http.StatusOK || w2.Body.String() != body {
		t.Fatalf("in-flight retry = %d %s, want 200 %s", w2.Code, w2.Body.String(), body)
	}

	// Retry 2 arrives after completion (even on a fresh Deduper backed by the same durable store, simulating restart).
	dRestarted := New()
	w3 := httptest.NewRecorder()
	dRestarted.ServeStart(t.Context(), st, w3, startReq(opID, "extension", "lark", ""), samplePayload("deploy check"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		runs.Add(1)
		return Done(http.StatusOK, []byte(`{"session":{"session_id":"duplicate2"}}`))
	})
	if w3.Code != http.StatusOK || w3.Body.String() != body {
		t.Fatalf("post-restart retry = %d %s, want 200 %s", w3.Code, w3.Body.String(), body)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("start executed %d times, want 1", got)
	}
}

func TestConcurrentSameOpIDSingleFlightZeroDuplicates(t *testing.T) {
	st := NewMemStore(nil, 64)
	d := New()
	const opID = "11111111-1111-4111-8111-111111111111"
	const workers = 16

	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	results := make([]string, workers)
	codes := make([]int, workers)

	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			w := httptest.NewRecorder()
			d.ServeStart(t.Context(), st, w, startReq(opID, "full", "", "dev_phone"), samplePayload("hi"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
				if runs.Add(1) == 1 {
					close(started)
					<-release
				}
				return Done(http.StatusOK, []byte(`{"session":{"session_id":"s-single"}}`))
			})
			codes[idx] = w.Code
			results[idx] = w.Body.String()
		}(i)
	}

	<-started
	close(release)
	wg.Wait()

	if got := runs.Load(); got != 1 {
		t.Fatalf("executed %d times across %d concurrent callers, want 1", got, workers)
	}
	for i := range workers {
		if codes[i] != http.StatusOK || results[i] != `{"session":{"session_id":"s-single"}}` {
			t.Fatalf("worker %d = %d %s", i, codes[i], results[i])
		}
	}
}

func TestCallerAndDigestConflictReturns409OpIDReused(t *testing.T) {
	st := NewMemStore(nil, 64)
	d := New()
	const opID = "22222222-2222-4222-8222-222222222222"

	w1 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, w1, startReq(opID, "extension", "lark", ""), samplePayload("first"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		return Done(http.StatusOK, []byte(`{"session":{"session_id":"s1"}}`))
	})
	if w1.Code != http.StatusOK {
		t.Fatalf("first = %d %s", w1.Code, w1.Body.String())
	}

	// Same caller, different payload -> 409 op_id_reused.
	w2 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, w2, startReq(opID, "extension", "lark", ""), samplePayload("second"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		t.Fatal("must not run on digest mismatch")
		return Outcome{}
	})
	var body2 map[string]any
	_ = json.Unmarshal(w2.Body.Bytes(), &body2)
	if w2.Code != http.StatusConflict || body2["code"] != codeOpIDReused {
		t.Fatalf("digest mismatch = %d %v", w2.Code, body2)
	}

	// Different extension, same payload -> 409 op_id_reused.
	w3 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, w3, startReq(opID, "extension", "slack", ""), samplePayload("first"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		t.Fatal("must not run on caller mismatch")
		return Outcome{}
	})
	var body3 map[string]any
	_ = json.Unmarshal(w3.Body.Bytes(), &body3)
	if w3.Code != http.StatusConflict || body3["code"] != codeOpIDReused {
		t.Fatalf("caller mismatch = %d %v", w3.Code, body3)
	}
}

func TestRetryableFailureForgetsReceiptWhileDefiniteAndUnknownStayRecorded(t *testing.T) {
	st := NewMemStore(nil, 64)
	d := New()

	// 1. Pre-start retryable failure (503 offline, delivered: none, retryable: true) releases receipt.
	const retryOp = "33333333-3333-4333-8333-333333333333"
	var retryRuns atomic.Int32
	w1 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, w1, startReq(retryOp, "extension", "lark", ""), samplePayload("retry"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		retryRuns.Add(1)
		return dispatchError(t.Context(), apierr.ErrOffline)
	})
	if w1.Code != http.StatusServiceUnavailable {
		t.Fatalf("retryable first = %d %s", w1.Code, w1.Body.String())
	}
	w2 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, w2, startReq(retryOp, "extension", "lark", ""), samplePayload("retry"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		retryRuns.Add(1)
		return Done(http.StatusOK, []byte(`{"session":{"session_id":"s-recovered"}}`))
	})
	if w2.Code != http.StatusOK || retryRuns.Load() != 2 {
		t.Fatalf("retry after node_unreachable = %d %s runs=%d", w2.Code, w2.Body.String(), retryRuns.Load())
	}

	// 1b. Pre-start deadline refusal (504 deadline, delivered: none, retryable: true) also releases receipt.
	const deadlineOp = "34343434-3434-4343-8343-343434343434"
	var deadlineRuns atomic.Int32
	wd1 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, wd1, startReq(deadlineOp, "extension", "lark", ""), samplePayload("deadline"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		deadlineRuns.Add(1)
		return dispatchError(t.Context(), &rpc.Error{Code: "deadline", Data: json.RawMessage(`{"delivered":"none","retryable":true,"stage":"preparation_timeout"}`)})
	})
	if wd1.Code != http.StatusGatewayTimeout {
		t.Fatalf("deadline first = %d %s", wd1.Code, wd1.Body.String())
	}
	wd2 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, wd2, startReq(deadlineOp, "extension", "lark", ""), samplePayload("deadline"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		deadlineRuns.Add(1)
		return Done(http.StatusOK, []byte(`{"session":{"session_id":"s-after-deadline"}}`))
	})
	if wd2.Code != http.StatusOK || deadlineRuns.Load() != 2 {
		t.Fatalf("retry after pre-start deadline = %d %s runs=%d", wd2.Code, wd2.Body.String(), deadlineRuns.Load())
	}

	// 2. Definite non-retryable failure (409 conversation_busy) stays recorded and replays verbatim.
	const busyOp = "44444444-4444-4444-8444-444444444444"
	var busyRuns atomic.Int32
	for range 2 {
		w := httptest.NewRecorder()
		d.ServeStart(t.Context(), st, w, startReq(busyOp, "extension", "lark", ""), samplePayload("busy"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
			busyRuns.Add(1)
			return dispatchError(t.Context(), &rpc.Error{Code: "conversation_busy", Data: json.RawMessage(`{"delivered":"none","retryable":false}`)})
		})
		if w.Code != http.StatusConflict {
			t.Fatalf("busy = %d %s", w.Code, w.Body.String())
		}
	}
	if busyRuns.Load() != 1 {
		t.Fatalf("definite failure ran %d times, want 1", busyRuns.Load())
	}

	// 3. Uncertain outcome stays unknown and never starts a second conversation.
	const unknownOp = "55555555-5555-4555-8555-555555555555"
	var unknownRuns atomic.Int32
	for range 2 {
		w := httptest.NewRecorder()
		d.ServeStart(t.Context(), st, w, startReq(unknownOp, "extension", "lark", ""), samplePayload("uncertain"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
			unknownRuns.Add(1)
			return dispatchError(t.Context(), &rpc.Error{Code: "timeout", Data: json.RawMessage(`{"delivered":"unknown","retryable":false}`)})
		})
		if w.Code != http.StatusBadGateway {
			t.Fatalf("uncertain = %d %s", w.Code, w.Body.String())
		}
	}
	if unknownRuns.Load() != 1 {
		t.Fatalf("uncertain outcome ran %d times, want 1", unknownRuns.Load())
	}
}

type pollHookStore struct {
	*MemStore
	onRead func(opID proto.StartOpID)
}

func (s *pollHookStore) AssistantStartOp(ctx context.Context, opID proto.StartOpID) (*db.AssistantStartOp, error) {
	if s.onRead != nil {
		s.onRead(opID)
	}
	return s.MemStore.AssistantStartOp(ctx, opID)
}

func TestSlotSwitchLateFinishGraceAndExpiry(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC))
	sharedDB := NewMemStore(clk.Now, 64)
	d := New(WithClock(clk.Now), WithPollInterval(5*time.Millisecond), WithLateFinishGrace(200*time.Millisecond), WithWaitTimeout(time.Second))

	const opLate proto.StartOpID = "66666666-6666-4666-8666-666666666666"
	payload := samplePayload("slot switch")
	digest, err := Digest(payload)
	if err != nil {
		t.Fatal(err)
	}
	// Slot 1 claimed the start and Slot 2 ran startup recovery while Slot 1 is still draining.
	if _, claimed, err := sharedDB.BeginAssistantStartOp(t.Context(), db.AssistantStartOp{
		OpID: opLate, Caller: "ext:lark", Digest: digest,
	}); err != nil || !claimed {
		t.Fatalf("seed claim: claimed=%v err=%v", claimed, err)
	}
	if ok, err := sharedDB.BindAssistantStartTarget(t.Context(), opLate, "m1"); err != nil || !ok {
		t.Fatalf("bind target = %v, %v", ok, err)
	}
	if err := sharedDB.RecoverAssistantStartOps(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Slot 1 writes its completed outcome once Slot 2 begins polling inside the grace window.
	var finishedOnce sync.Once
	hookedDB := &pollHookStore{
		MemStore: sharedDB,
		onRead: func(id proto.StartOpID) {
			if id == opLate {
				finishedOnce.Do(func() {
					raw, _ := json.Marshal(storedResult{Status: http.StatusOK, Body: []byte(`{"session":{"session_id":"s-slot1"}}`)})
					_ = sharedDB.FinishAssistantStartOp(context.Background(), opLate, db.AssistantStartOpDone, raw)
				})
			}
		},
	}

	w := httptest.NewRecorder()
	d.ServeStart(t.Context(), hookedDB, w, startReq(opLate.String(), "extension", "lark", ""), payload, 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		t.Error("slot 2 must wait for slot 1 instead of executing twice")
		return Outcome{}
	}, func(context.Context, i18n.Lang, proto.StartOpID, wireids.MachineID) (Outcome, bool) {
		t.Error("queried the node before the late finish grace elapsed")
		return Outcome{}, false
	})
	if w.Code != http.StatusOK || w.Body.String() != `{"session":{"session_id":"s-slot1"}}` {
		t.Fatalf("slot 2 reply = %d %s", w.Code, w.Body.String())
	}

	// Past late-finish grace with no result written: returns send_in_doubt without executing twice.
	const opLost proto.StartOpID = "77777777-7777-4777-8777-777777777777"
	if _, claimed, err := sharedDB.BeginAssistantStartOp(t.Context(), db.AssistantStartOp{
		OpID: opLost, Caller: "ext:lark", Digest: digest,
	}); err != nil || !claimed {
		t.Fatalf("seed lost claim: claimed=%v err=%v", claimed, err)
	}
	if err := sharedDB.RecoverAssistantStartOps(t.Context()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	wLost := httptest.NewRecorder()
	d.ServeStart(t.Context(), sharedDB, wLost, startReq(opLost.String(), "extension", "lark", ""), payload, 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		t.Fatal("must not re-execute crashed op past grace")
		return Outcome{}
	})
	var lostBody map[string]any
	_ = json.Unmarshal(wLost.Body.Bytes(), &lostBody)
	if wLost.Code != http.StatusBadGateway || lostBody["code"] != codeSendInDoubt || lostBody["delivered"] != "unknown" {
		t.Fatalf("past grace = %d %v", wLost.Code, lostBody)
	}

	// Past 30-day retention: opLate can be reclaimed cleanly.
	clk.Advance(DefaultRetention + time.Hour)
	var reclaimed atomic.Int32
	wReclaim := httptest.NewRecorder()
	d.ServeStart(t.Context(), sharedDB, wReclaim, startReq(opLate.String(), "extension", "lark", ""), payload, 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		reclaimed.Add(1)
		return Done(http.StatusOK, []byte(`{"session":{"session_id":"s-new"}}`))
	})
	if wReclaim.Code != http.StatusOK || reclaimed.Load() != 1 {
		t.Fatalf("expired reclaim = %d %s runs=%d", wReclaim.Code, wReclaim.Body.String(), reclaimed.Load())
	}
}

func TestNoHeaderAndInvalidUUID(t *testing.T) {
	st := NewMemStore(nil, 64)
	d := New()

	// Without X-Persona-Op-Id, every request executes directly.
	var runs atomic.Int32
	for range 2 {
		w := httptest.NewRecorder()
		d.ServeStart(t.Context(), st, w, startReq("", "full", "", "dev_1"), samplePayload("plain"), 5*time.Second, func(_ context.Context, _ i18n.Lang, op proto.StartOpID) Outcome {
			if op != "" {
				t.Errorf("expected empty op, got %q", op)
			}
			runs.Add(1)
			return Done(http.StatusOK, []byte(`{"session":{"session_id":"s"}}`))
		})
		if w.Code != http.StatusOK {
			t.Fatalf("no header = %d", w.Code)
		}
	}
	if runs.Load() != 2 {
		t.Fatalf("no header runs = %d, want 2", runs.Load())
	}

	// Invalid UUID header returns 400.
	wBad := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, wBad, startReq("not-a-uuid", "full", "", "dev_1"), samplePayload("bad"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		t.Fatal("must not execute invalid UUID")
		return Outcome{}
	})
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid UUID = %d %s", wBad.Code, wBad.Body.String())
	}

	// A start that panics is not answered here: the panic is not swallowed (TestStartPanicEndsTheProcessAfterCleanup),
	// and a run that never returns leaves an unknown receipt and an in-doubt answer (TestAbandonedRunLeavesUnknownReceipt).
}

func TestUnknownReceiptReconcilesViaNodeStartStatus(t *testing.T) {
	st := NewMemStore(nil, 64)
	d := New()
	const opID proto.StartOpID = "99999999-9999-4999-8999-999999999999"
	payload := samplePayload("mid-flight drop")

	var runs atomic.Int32
	// First attempt fails with uncertain node disconnect (stored as unknown).
	w1 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, w1, startReq(opID.String(), "extension", "lark", ""), payload, 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		runs.Add(1)
		if ok, err := st.BindAssistantStartTarget(t.Context(), opID, "m1"); err != nil || !ok {
			t.Errorf("bind target = %v, %v", ok, err)
		}
		return dispatchError(t.Context(), &rpc.Error{Code: "node_unreachable", Data: json.RawMessage(`{"delivered":"unknown"}`)})
	})
	if w1.Code != http.StatusBadGateway {
		t.Fatalf("first = %d %s", w1.Code, w1.Body.String())
	}

	// Retry 1: node reports start.status == pending -> returns 502 assistant_in_doubt so hub permits another retry.
	nodeState := proto.StartStatusPending
	var finalizeCount atomic.Int32
	reconcile := func(ctx context.Context, lang i18n.Lang, id proto.StartOpID, target wireids.MachineID) (Outcome, bool) {
		return ReconcileNodeStart(ctx, lang, target.String(), id, "", "lark_agent", "lark", "lark",
			func(_ context.Context, _ string, p proto.StartStatusParams, out *proto.StartStatus) error {
				if p.OpID != opID {
					t.Errorf("start.status op_id = %q, want %q", p.OpID, opID)
				}
				*out = proto.StartStatus{State: nodeState}
				if nodeState == proto.StartStatusStarted {
					out.SessionID = "sess-reconciled-99"
				}
				return nil
			},
			func(id string) bool { return id == "sess-reconciled-99" },
			func(context.Context, string, string) (proto.Session, bool) { return proto.Session{}, false },
			func(_ context.Context, sess proto.Session) proto.Session {
				finalizeCount.Add(1)
				if sess.SessionID != "sess-reconciled-99" || sess.MachineID != "m1" || sess.OpenedBy != "lark" {
					t.Errorf("reconciled session = %+v", sess)
				}
				return sess
			},
			func(sess proto.Session) any { return map[string]any{"session": sess} },
		)
	}

	w2 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, w2, startReq(opID.String(), "extension", "lark", ""), payload, 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		runs.Add(1)
		return Outcome{}
	}, reconcile)
	var b2 map[string]any
	_ = json.Unmarshal(w2.Body.Bytes(), &b2)
	if w2.Code != http.StatusBadGateway || b2["code"] != assistantwire.CodeAssistantInDoubt {
		t.Fatalf("while node pending = %d %v", w2.Code, b2)
	}

	// Retry 2: node reports start.status == started -> promotes receipt to done and returns 200 OK with session.
	nodeState = proto.StartStatusStarted
	w3 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, w3, startReq(opID.String(), "extension", "lark", ""), payload, 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		runs.Add(1)
		return Outcome{}
	}, reconcile)
	var b3 map[string]any
	_ = json.Unmarshal(w3.Body.Bytes(), &b3)
	sess3, _ := b3["session"].(map[string]any)
	if w3.Code != http.StatusOK || sess3["session_id"] != "sess-reconciled-99" {
		t.Fatalf("reconciled = %d %v", w3.Code, b3)
	}
	if finalizeCount.Load() != 1 {
		t.Fatalf("finalizeCount = %d, want 1", finalizeCount.Load())
	}

	// Retry 3: now persisted as done -> replays directly without calling reconcile or run again.
	w4 := httptest.NewRecorder()
	d.ServeStart(t.Context(), st, w4, startReq(opID.String(), "extension", "lark", ""), payload, 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		runs.Add(1)
		return Outcome{}
	}, func(context.Context, i18n.Lang, proto.StartOpID, wireids.MachineID) (Outcome, bool) {
		t.Fatal("reconcile must not run after receipt is done")
		return Outcome{}, false
	})
	if w4.Code != http.StatusOK || w4.Body.String() != w3.Body.String() {
		t.Fatalf("cached replay = %d %s", w4.Code, w4.Body.String())
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1", runs.Load())
	}
}

// A run that never returns normally (runtime.Goexit here, which runs the same deferred cleanup a panic does without
// ending the test binary) leaves its receipt unknown, so no retry starts a second conversation blindly, and answers its
// caller "in doubt".
func TestAbandonedRunLeavesUnknownReceipt(t *testing.T) {
	st := NewMemStore(nil, 64)
	const opID proto.StartOpID = "88888888-8888-4888-8888-888888888888"
	w := httptest.NewRecorder()
	New().ServeStart(t.Context(), st, w, startReq(opID.String(), "extension", "lark", ""), samplePayload("abandoned"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
		runtime.Goexit()
		return Outcome{}
	})
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); w.Code != http.StatusBadGateway || err != nil || body["code"] != codeSendInDoubt || body["delivered"] != "unknown" {
		t.Fatalf("abandoned start answered %d %s, want 502 %s", w.Code, w.Body.String(), codeSendInDoubt)
	}
	if op, err := st.AssistantStartOp(t.Context(), opID); err != nil || op == nil || op.State != db.AssistantStartOpUnknown {
		t.Fatalf("abandoned receipt = %+v err=%v, want unknown", op, err)
	}
}

// panicChildEnv makes this test binary the child of TestStartPanicEndsTheProcessAfterCleanup.
const panicChildEnv = "STARTOPS_PANIC_CHILD"

// printingStore says each receipt write on stdout before making it, so a parent sees what a dying child wrote.
type printingStore struct{ *MemStore }

func (p printingStore) FinishAssistantStartOp(ctx context.Context, opID proto.StartOpID, state db.AssistantStartOpState, result []byte) error {
	fmt.Fprintf(os.Stdout, "receipt %s %s\n", opID, state)
	return p.MemStore.FinishAssistantStartOp(ctx, opID, state, result)
}

// A panic in a start is not swallowed: it ends the process, as it did before the start ran detached, and only after
// the deferred cleanup has marked the receipt unknown (the next manager's RecoverAssistantStartOps covers the rest).
// The panic runs in a child process, since it ends the process it happens in.
func TestStartPanicEndsTheProcessAfterCleanup(t *testing.T) {
	const opID proto.StartOpID = "99999999-9999-4999-8999-999999999999"
	if os.Getenv(panicChildEnv) == "1" {
		w := httptest.NewRecorder()
		New().ServeStart(context.Background(), printingStore{NewMemStore(nil, 64)}, w, startReq(opID.String(), "extension", "lark", ""), samplePayload("panic"), 5*time.Second, func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
			panic("synthetic start panic")
		})
		select {} // the panic ends the process; returning here would mean it was swallowed
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartPanicEndsTheProcessAfterCleanup$", "-test.count=1")
	cmd.Env = append(os.Environ(), panicChildEnv+"=1")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || ctx.Err() != nil || !strings.Contains(stderr.String(), "panic: synthetic start panic") {
		t.Fatalf("the start's panic did not end the child: %v (deadline: %v)\nstderr: %s", err, ctx.Err(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "receipt "+opID.String()+" unknown") {
		t.Fatalf("the child ended before marking its receipt unknown; stdout: %s", stdout.String())
	}
}

func TestKeyedStartRequiresStore(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	w := httptest.NewRecorder()
	New().ServeStart(t.Context(), nil, w, startReq(id, "full", "", "phone"), samplePayload("hello"), time.Second,
		func(context.Context, i18n.Lang, proto.StartOpID) Outcome {
			t.Error("executed a keyed start without a receipt store")
			return Outcome{}
		})
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), codeReceiptTempFail) {
		t.Fatalf("missing store = %d %s", w.Code, w.Body)
	}
}

func TestStartRecoveredBeforeBinding(t *testing.T) {
	st := NewMemStore(nil, 1)
	const id = "11111111-1111-4111-8111-111111111111"
	var runs atomic.Int32
	for range 2 {
		w := httptest.NewRecorder()
		New().ServeStart(t.Context(), st, w, startReq(id, "full", "", "phone"), samplePayload("hello"), time.Second,
			func(ctx context.Context, lang i18n.Lang, opID proto.StartOpID) Outcome {
				runs.Add(1)
				ctx, attempt := Track(ctx, st)
				if err := st.RecoverAssistantStartOps(ctx); err != nil {
					t.Error(err)
				}
				err := BindTarget(ctx, opID, "first")
				if err == nil {
					t.Error("recovered claim authorized a send")
				}
				return attempt.EncodeResult(lang, nil, 0, err)
			})
	}
	row, err := st.AssistantStartOp(t.Context(), id)
	if err != nil || row == nil || row.State != db.AssistantStartOpUnknown || row.TargetMachineID != "" || runs.Load() != 1 {
		t.Fatalf("receipt %+v, err %v, runs %d", row, err, runs.Load())
	}
}

func TestDoAlreadyDoneContextSkipsClaimStartAndWaiterBump(t *testing.T) {
	st := NewMemStore(nil, 64)
	d := New()
	const cancelOp proto.StartOpID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const expireOp proto.StartOpID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	const flightOp proto.StartOpID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	digest, err := Digest(samplePayload("skip-done-ctx"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Already-canceled context on a fresh opID must not register a flight, claim opID, or run.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	var runs atomic.Int32
	_, err = d.Do(canceledCtx, st, i18n.En, cancelOp, "ext:lark", digest, time.Second, func(context.Context) Outcome {
		runs.Add(1)
		return Done(http.StatusOK, []byte(`{"session":{"session_id":"phantom"}}`))
	}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Do err = %v, want context.Canceled", err)
	}
	d.mu.Lock()
	leaked := d.inflight[cancelOp]
	d.mu.Unlock()
	if leaked != nil {
		select {
		case <-leaked.done:
		case <-time.After(2 * time.Second):
		}
		t.Fatalf("canceled Do registered detached flight (runs=%d)", runs.Load())
	}
	if runs.Load() != 0 {
		t.Fatalf("canceled Do executed %d times, want 0", runs.Load())
	}
	if row, lookupErr := st.AssistantStartOp(t.Context(), cancelOp); lookupErr != nil || row != nil {
		t.Fatalf("canceled Do left receipt %+v (err=%v), want nil", row, lookupErr)
	}

	// 2. Already-expired context on a fresh opID must return DeadlineExceeded without starting.
	expiredCtx, expireCancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer expireCancel()
	_, err = d.Do(expiredCtx, st, i18n.En, expireOp, "ext:lark", digest, time.Second, func(context.Context) Outcome {
		runs.Add(1)
		return Done(http.StatusOK, []byte(`{"session":{"session_id":"phantom-expired"}}`))
	}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired Do err = %v, want context.DeadlineExceeded", err)
	}
	d.mu.Lock()
	leakedExpired := d.inflight[expireOp]
	d.mu.Unlock()
	if leakedExpired != nil {
		select {
		case <-leakedExpired.done:
		case <-time.After(2 * time.Second):
		}
		t.Fatalf("expired Do registered detached flight (runs=%d)", runs.Load())
	}
	if runs.Load() != 0 {
		t.Fatalf("expired Do executed %d times, want 0", runs.Load())
	}
	if row, lookupErr := st.AssistantStartOp(t.Context(), expireOp); lookupErr != nil || row != nil {
		t.Fatalf("expired Do left receipt %+v (err=%v), want nil", row, lookupErr)
	}

	// 3. A live retry on cancelOp still succeeds cleanly once.
	liveOut, err := d.Do(t.Context(), st, i18n.En, cancelOp, "ext:lark", digest, time.Second, func(context.Context) Outcome {
		runs.Add(1)
		return Done(http.StatusOK, []byte(`{"session":{"session_id":"live-ok"}}`))
	}, nil)
	if err != nil || liveOut.status != http.StatusOK || string(liveOut.body) != `{"session":{"session_id":"live-ok"}}` || runs.Load() != 1 {
		t.Fatalf("live retry = (%+v, %v), runs=%d", liveOut, err, runs.Load())
	}

	// 4. On an active in-flight opID, an already-canceled caller must not increment existing.waiters.
	started := make(chan struct{})
	release := make(chan struct{})
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _ = d.Do(t.Context(), st, i18n.En, flightOp, "ext:lark", digest, 5*time.Second, func(context.Context) Outcome {
			close(started)
			<-release
			return Done(http.StatusOK, []byte(`{"session":{"session_id":"leader"}}`))
		}, nil)
	}()
	<-started

	d.mu.Lock()
	active := d.inflight[flightOp]
	d.mu.Unlock()
	if active == nil {
		t.Fatal("expected active flight")
	}
	_, err = d.Do(canceledCtx, st, i18n.En, flightOp, "ext:lark", digest, 5*time.Second, func(context.Context) Outcome {
		t.Error("canceled caller must not run")
		return Outcome{}
	}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter err = %v, want context.Canceled", err)
	}
	if gotWaiters := active.waiters.Load(); gotWaiters != 0 {
		t.Fatalf("canceled caller incremented existing flight waiters to %d, want 0", gotWaiters)
	}
	close(release)
	<-leaderDone
}
