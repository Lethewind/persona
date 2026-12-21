package codexq

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

func strPtr(s string) *string { return &s }

func sampleNativeIx(at time.Time) proto.Interaction {
	return proto.Interaction{
		ID:                    "cxq_1",
		MachineID:             "mac-a",
		SessionID:             "s1",
		Kind:                  proto.IxQuestion,
		Agent:                 "codex",
		ToolName:              "request_user_input_async",
		ToolUseID:             "call-1",
		CanQueueAnswer:        true,
		CanAnswerWorking:      true,
		CanInterruptAnswer:    true,
		NativeQuestionIndices: []int{0},
		Questions:             []proto.Question{{Question: "Color?"}},
		CreatedAt:             at,
		ExpiresAt:             at.Add(time.Hour),
	}
}

func TestEvaluateResultAndInterruptAuthorization(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ix := sampleNativeIx(at)
	intent := &db.CodexQuestionIntent{
		Resolution: proto.Resolution{Answers: map[string]string{"Color?": "Blue"}},
		By:         "owner",
		At:         at.Add(time.Second),
	}

	// Matching answer attributes to intent.By.
	out, ok := EvaluateResult(ix, intent, []proto.CodexQuestionFact{{
		SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Answer: strPtr("Blue"),
	}})
	if !ok || out.Status() != "resolved" || out.By() != "owner" || out.Resolution().Answers["Color?"] != "Blue" {
		t.Fatalf("matching intent: ok=%v out=%+v", ok, out)
	}

	// Different answer attributes to EndedByTerminal.
	out, ok = EvaluateResult(ix, intent, []proto.CodexQuestionFact{{
		SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Answer: strPtr("Green"),
	}})
	if !ok || out.Status() != "resolved" || out.By() != db.EndedByTerminal || out.Resolution().Answers["Color?"] != "Green" {
		t.Fatalf("different choice: ok=%v out=%+v", ok, out)
	}

	// Turn-aborted withdrawal stays open while interrupt is authorized.
	authIntent := *intent
	authIntent.InterruptAuthorized = true
	abortFact := []proto.CodexQuestionFact{{
		SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Withdrawn: true,
	}}
	if _, ok := EvaluateResult(ix, &authIntent, abortFact); ok {
		t.Fatal("turn-aborted withdrawal settled an interrupt-authorized native question")
	}
	// Superseded / rejected withdrawal closes even when interrupt is authorized.
	for _, reason := range []string{proto.CodexQuestionSuperseded, proto.CodexQuestionRejected} {
		out, ok := EvaluateResult(ix, &authIntent, []proto.CodexQuestionFact{{
			SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Withdrawn: true, WithdrawalReason: reason,
		}})
		if !ok || out.Status() != "cancelled" || out.By() != db.EndedByWithdrawn || out.TurnAborted() {
			t.Fatalf("reason %q: ok=%v out=%+v", reason, ok, out)
		}
	}

	// Partial batch stays open until every index has a fact, then preserves answered items on withdrawal.
	batch := ix
	batch.NativeQuestionIndices = []int{0, 2}
	batch.Questions = []proto.Question{{Question: "Color?"}, {Question: "Size?"}}
	if _, ok := EvaluateResult(batch, nil, []proto.CodexQuestionFact{{
		SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Answer: strPtr("Blue"),
	}}); ok {
		t.Fatal("partial batch settled prematurely")
	}
	out, ok = EvaluateResult(batch, nil, []proto.CodexQuestionFact{
		{SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Answer: strPtr("Blue")},
		{SessionID: "s1", CallID: "call-1", Index: 2, CreatedAt: at, Withdrawn: true, WithdrawalReason: proto.CodexQuestionSuperseded},
	})
	if !ok || out.Status() != "cancelled" || out.Resolution() == nil || out.Resolution().Answers["Color?"] != "Blue" {
		t.Fatalf("mixed batch: ok=%v out=%+v", ok, out)
	}
}

func TestResolveCollisionsScopesClonedMachineIDs(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ixB := sampleNativeIx(at)
	ixB.MachineID = "mac-b"
	listed := map[string]proto.Interaction{ixB.ID: ixB}

	// Collision with live card on mac-a re-keys mac-b card and preserves NodeQuestionID.
	ResolveCollisions("mac-b", listed, func(id string) (string, bool) {
		if id == "cxq_1" {
			return "mac-a", true
		}
		return "", false
	}, func(string) (*db.InteractionRecord, error) { return nil, nil })
	wantID := MachineScopedID("cxq_1", "mac-b")
	got, ok := listed[wantID]
	if !ok || got.NodeQuestionID != "cxq_1" || len(listed) != 1 {
		t.Fatalf("scoped listed = %+v, want key %q", listed, wantID)
	}

	// Lookup error drops card fail-closed rather than hijacking another machine's ID.
	listedErr := map[string]proto.Interaction{ixB.ID: ixB}
	ResolveCollisions("mac-b", listedErr, func(string) (string, bool) { return "", false },
		func(string) (*db.InteractionRecord, error) { return nil, errors.New("db timeout") })
	if len(listedErr) != 0 {
		t.Fatalf("lookup error kept card: %+v", listedErr)
	}
}

func TestHandleQueuedResolveAndInterrupt(t *testing.T) {
	at := time.Now().UTC()
	ix := sampleNativeIx(at)
	var delivery proto.AnswerDelivery
	var intent *db.CodexQuestionIntent
	var waitReason string
	var intCh, recheckCh chan struct{}
	var intReq bool
	var stopped bool
	st := NewPendingState(ix, true, true, func() { stopped = true },
		&delivery, &intent, &waitReason, &intCh, &recheckCh, &intReq)
	persist := func(_ context.Context, _ proto.Interaction, in *db.CodexQuestionIntent) error { return nil }

	// Source unknown returns localized ErrUnavailable.
	handled, deliver, err := HandleQueuedResolve(context.Background(), st, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", false, persist)
	if !handled || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("source unknown: handled=%v deliver=%v err=%v", handled, deliver, err)
	}
	st.sourceUnknown = false

	// Initial interrupt_and_deliver before queuing is rejected.
	handled, deliver, err = HandleQueuedResolve(context.Background(), st, proto.Resolution{Action: "interrupt_and_deliver"}, "owner", false, persist)
	if !handled || !errors.Is(err, ErrInvalidAnswer) {
		t.Fatalf("initial interrupt: handled=%v deliver=%v err=%v", handled, deliver, err)
	}

	// Valid answer queues and persists intent.
	handled, deliver, err = HandleQueuedResolve(context.Background(), st, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", false, persist)
	if !handled || !deliver || !errors.Is(err, ErrQueued) || !stopped || intent == nil || intent.InterruptAuthorized {
		t.Fatalf("queue: handled=%v deliver=%v err=%v stopped=%v intent=%+v", handled, deliver, err, stopped, intent)
	}
	if recheckCh == nil || cap(recheckCh) != 1 {
		t.Fatalf("recheck channel has capacity %d, want 1", cap(recheckCh))
	}
	Recheck(nil)
	Recheck(recheckCh)
	Recheck(recheckCh)
	if len(recheckCh) != 1 {
		t.Fatalf("pending rechecks = %d, want 1", len(recheckCh))
	}

	// Subsequent interrupt_and_deliver marks InterruptAuthorized and wakes channel.
	handled, deliver, err = HandleQueuedResolve(context.Background(), st, proto.Resolution{Action: "interrupt_and_deliver"}, "owner", false, persist)
	if !handled || deliver || !errors.Is(err, ErrQueued) || !intent.InterruptAuthorized || !intReq {
		t.Fatalf("interrupt: handled=%v deliver=%v err=%v intent=%+v intReq=%v", handled, deliver, err, intent, intReq)
	}
	select {
	case <-intCh:
	default:
		t.Fatal("interrupt channel was not signaled")
	}
}

// NewPendingState keeps its two flags apart: a source-unknown card that is not a Codex card is refused as
// unavailable, and a card that is neither is left to the caller.
func TestNewPendingStateKeepsCodexAndSourceApart(t *testing.T) {
	ix := sampleNativeIx(time.Now().UTC())
	var delivery proto.AnswerDelivery
	var intent *db.CodexQuestionIntent
	var waitReason string
	var intCh, recheckCh chan struct{}
	var intReq bool
	persist := func(context.Context, proto.Interaction, *db.CodexQuestionIntent) error { return nil }
	answer := proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}

	unknown := NewPendingState(ix, false, true, func() {}, &delivery, &intent, &waitReason, &intCh, &recheckCh, &intReq)
	if handled, deliver, err := HandleQueuedResolve(context.Background(), unknown, answer, "owner", false, persist); !handled || deliver || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("source unknown, not Codex: handled=%v deliver=%v err=%v", handled, deliver, err)
	}
	plain := NewPendingState(ix, false, false, func() { t.Fatal("a card that is not Codex stopped its reminder") },
		&delivery, &intent, &waitReason, &intCh, &recheckCh, &intReq)
	if handled, deliver, err := HandleQueuedResolve(context.Background(), plain, answer, "owner", false, persist); handled || deliver || err != nil {
		t.Fatalf("not Codex: handled=%v deliver=%v err=%v", handled, deliver, err)
	}
}

// deliveryFuncs is a DeliveryHooks made of functions.
type deliveryFuncs struct {
	IsCurrentF   func() bool
	ShowF        func()
	CallNodeF    func(ctx context.Context, params map[string]any) error
	SetWaitF     func(reason string) bool
	LogWaitF     func(reason string)
	MarkGoneF    func()
	MarkFailureF func(ctx context.Context, code string)
	FinishF      func(r proto.Resolution, by, failure string)
}

func (d deliveryFuncs) IsCurrent() bool { return d.IsCurrentF() }
func (d deliveryFuncs) Show()           { d.ShowF() }
func (d deliveryFuncs) CallNode(ctx context.Context, params map[string]any) error {
	return d.CallNodeF(ctx, params)
}
func (d deliveryFuncs) SetWait(reason string) bool                   { return d.SetWaitF(reason) }
func (d deliveryFuncs) LogWait(reason string)                        { d.LogWaitF(reason) }
func (d deliveryFuncs) MarkGone()                                    { d.MarkGoneF() }
func (d deliveryFuncs) MarkFailure(ctx context.Context, code string) { d.MarkFailureF(ctx, code) }
func (d deliveryFuncs) Finish(r proto.Resolution, by, failure string) {
	d.FinishF(r, by, failure)
}

func TestDeliverRetryInterruptAndNativeGone(t *testing.T) {
	at := time.Now().UTC()
	ix := sampleNativeIx(at)
	intCh := make(chan struct{}, 1)
	var calls atomic.Int32
	var sawInterrupt atomic.Bool
	var markedGone atomic.Bool
	var lastWait string

	Deliver(context.Background(), ix, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", time.Second, intCh, make(chan struct{}, 1), deliveryFuncs{
		IsCurrentF: func() bool { return true },
		ShowF:      func() {},
		CallNodeF: func(_ context.Context, params map[string]any) error {
			n := calls.Add(1)
			if n == 1 {
				intCh <- struct{}{}
				return &rpc.Error{Code: proto.CodexAnswerBusy, Data: json.RawMessage(`{"reason":"draft"}`)}
			}
			if res, ok := params["resolution"].(proto.Resolution); ok && res.Action == "interrupt_and_deliver" {
				sawInterrupt.Store(true)
			}
			return &rpc.Error{Code: proto.CodexAnswerGone}
		},
		SetWaitF:     func(r string) bool { lastWait = r; return true },
		LogWaitF:     func(string) {},
		MarkGoneF:    func() { markedGone.Store(true) },
		MarkFailureF: func(context.Context, string) { t.Fatal("unexpected failure") },
		FinishF:      func(proto.Resolution, string, string) { t.Fatal("native gone should wait for rollout fact") },
	})
	if lastWait != "draft" || !sawInterrupt.Load() || !markedGone.Load() {
		t.Fatalf("wait=%q sawInterrupt=%v markedGone=%v", lastWait, sawInterrupt.Load(), markedGone.Load())
	}

	// Verify InputDraft stays distinguishable from non-preflight errors.
	var gotCode string
	Deliver(context.Background(), ix, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", time.Second, nil, make(chan struct{}, 1), deliveryFuncs{
		IsCurrentF:   func() bool { return true },
		ShowF:        func() {},
		CallNodeF:    func(context.Context, map[string]any) error { return &rpc.Error{Code: screen.InputDraft} },
		SetWaitF:     func(string) bool { return false },
		LogWaitF:     func(string) {},
		MarkGoneF:    func() {},
		MarkFailureF: func(_ context.Context, code string) { gotCode = code },
		FinishF:      func(proto.Resolution, string, string) {},
	})
	if gotCode != screen.InputDraft {
		t.Fatalf("gotCode = %q, want %q", gotCode, screen.InputDraft)
	}
}

func TestRetryPace(t *testing.T) {
	for _, tc := range []struct {
		name     string
		last     time.Duration
		reason   string
		changed  bool
		want     time.Duration
		wantLast time.Duration
	}{
		{"first", 0, "native_unavailable", true, time.Second, time.Second},
		{"second", time.Second, "native_unavailable", false, 2 * time.Second, 2 * time.Second},
		{"change during ramp", 2 * time.Second, "delivery_busy", true, 4 * time.Second, 4 * time.Second},
		{"fourth", 4 * time.Second, "native_unavailable", false, 8 * time.Second, 8 * time.Second},
		{"fifth", 8 * time.Second, "native_unavailable", false, 16 * time.Second, 16 * time.Second},
		{"reach cap", 16 * time.Second, "native_unavailable", false, 30 * time.Second, 30 * time.Second},
		{"stay capped", 30 * time.Second, "native_unavailable", false, 30 * time.Second, 30 * time.Second},
		{"change at cap", 30 * time.Second, "delivery_busy", true, time.Second, time.Second},
		{"park first", 0, "claude_hook_unavailable", true, 5 * time.Minute, 0},
		{"stay parked", 0, "claude_hook_unavailable", false, 5 * time.Minute, 0},
		{"park during ramp", 4 * time.Second, "claude_hook_unavailable", true, 5 * time.Minute, 4 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pace := retryPace{last: tc.last}
			if got := pace.next(tc.reason, tc.changed); got != tc.want || pace.last != tc.wantLast {
				t.Fatalf("delay=%v last=%v, want delay=%v last=%v", got, pace.last, tc.want, tc.wantLast)
			}
		})
	}

	var pace retryPace
	reasons := []string{"native_unavailable", "delivery_busy"}
	calls := 0
	for elapsed := time.Duration(0); elapsed < time.Hour; {
		elapsed += pace.next(reasons[calls%len(reasons)], true)
		calls++
	}
	if calls > 360 {
		t.Fatalf("alternating reasons caused %d attempts in one hour, want at most 360", calls)
	}
}

func busyDeliveryError(reason string) error {
	data, _ := json.Marshal(map[string]string{"reason": reason})
	return &rpc.Error{Code: proto.CodexAnswerBusy, Data: data}
}

func waitingDeliveryHooks(t *testing.T) deliveryFuncs {
	t.Helper()
	lastWait := "checking"
	return deliveryFuncs{
		IsCurrentF: func() bool { return true },
		ShowF:      func() {},
		SetWaitF: func(reason string) bool {
			changed := reason != lastWait
			lastWait = reason
			return changed
		},
		LogWaitF:     func(string) {},
		MarkGoneF:    func() { t.Fatal("unexpected native question withdrawal") },
		MarkFailureF: func(_ context.Context, code string) { t.Fatalf("unexpected delivery failure: %s", code) },
	}
}

func TestDeliverBusyBackoff(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reason   string
		ramp     []time.Duration
		steady   time.Duration
		minCalls int
		maxCalls int
	}{
		{"ordinary", "native_unavailable", []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second},
			answerRetryMax, int(time.Hour / answerRetryMax), int(time.Hour/answerRetryMax) + 8},
		{"parked", "claude_hook_unavailable", nil, 5 * time.Minute, 2, int(time.Hour/(5*time.Minute)) + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				const lifetime = time.Hour + time.Millisecond
				ix := sampleNativeIx(start)
				ix.ExpiresAt = start.Add(lifetime)
				interruptCh, recheckCh := make(chan struct{}, 1), make(chan struct{}, 1)
				hooks := waitingDeliveryHooks(t)
				busy := busyDeliveryError(tc.reason)
				var attempts []time.Duration
				var waits []string
				var finishedAt time.Duration
				var failure string
				hooks.CallNodeF = func(context.Context, map[string]any) error {
					attempts = append(attempts, time.Since(start))
					return busy
				}
				hooks.LogWaitF = func(reason string) { waits = append(waits, reason) }
				hooks.FinishF = func(_ proto.Resolution, _, code string) { finishedAt, failure = time.Since(start), code }
				Deliver(context.Background(), ix, proto.Resolution{}, "owner", time.Minute, interruptCh, recheckCh, hooks)
				if n := len(attempts); n < tc.minCalls || n > tc.maxCalls {
					t.Fatalf("attempts = %d, want %d–%d", n, tc.minCalls, tc.maxCalls)
				}
				if attempts[0] != 0 || attempts[len(attempts)-1] >= lifetime {
					t.Fatalf("first attempt at %v and last at %v, want immediate start and no attempt at or after expiry", attempts[0], attempts[len(attempts)-1])
				}
				for i := 1; i < len(attempts); i++ {
					want := tc.steady
					if i <= len(tc.ramp) {
						want = tc.ramp[i-1]
					}
					if got := attempts[i] - attempts[i-1]; got != want {
						t.Fatalf("delay before attempt %d = %v, want %v", i+1, got, want)
					}
				}
				if !slices.Equal(waits, []string{tc.reason}) {
					t.Fatalf("logged waits = %v, want one %q", waits, tc.reason)
				}
				if failure != proto.CodexAnswerGone || finishedAt != lifetime {
					t.Fatalf("finished with %q at %v, want %q at %v", failure, finishedAt, proto.CodexAnswerGone, lifetime)
				}
			})
		})
	}
}

func TestDeliverInterruptWakesAndResetsBackoff(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reason   string
		signalAt time.Duration
		retry    bool
	}{
		{"ordinary", "native_unavailable", 10*time.Minute + 7*time.Second, false},
		{"parked", "claude_hook_unavailable", 7 * time.Second, false},
		{"still busy", "native_unavailable", 10*time.Minute + 7*time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				interruptCh, recheckCh := make(chan struct{}, 1), make(chan struct{}, 1)
				time.AfterFunc(tc.signalAt, func() { interruptCh <- struct{}{} })
				hooks := waitingDeliveryHooks(t)
				busy := busyDeliveryError(tc.reason)
				var interrupted []time.Duration
				var finishedAt time.Duration
				hooks.CallNodeF = func(_ context.Context, params map[string]any) error {
					if params["resolution"].(proto.Resolution).Action == "interrupt_and_deliver" {
						interrupted = append(interrupted, time.Since(start))
						if !tc.retry || len(interrupted) > 1 {
							return nil
						}
					}
					return busy
				}
				hooks.FinishF = func(_ proto.Resolution, _, failure string) {
					if failure != "" {
						t.Fatalf("interrupt finished with %q", failure)
					}
					finishedAt = time.Since(start)
				}
				Deliver(context.Background(), sampleNativeIx(start), proto.Resolution{}, "owner", time.Minute, interruptCh, recheckCh, hooks)
				want := []time.Duration{tc.signalAt}
				if tc.retry {
					want = append(want, tc.signalAt+time.Second)
				}
				if !slices.Equal(interrupted, want) || finishedAt != want[len(want)-1] {
					t.Fatalf("interrupt attempts at %v and finish at %v, want attempts at %v and finish at the last attempt", interrupted, finishedAt, want)
				}
			})
		})
	}
}

func TestDeliverRecheckFinishesOnPromptChanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		const recheckAt = 8*time.Minute + 3*time.Second
		ix := proto.Interaction{
			Kind: proto.IxQuestion, Agent: "claude", ToolName: "AskUserQuestion",
			CanQueueAnswer: true, CanInterruptAnswer: true, ExpiresAt: start.Add(time.Hour),
		}
		interruptCh, recheckCh := make(chan struct{}, 1), make(chan struct{}, 1)
		var answered atomic.Bool
		time.AfterFunc(recheckAt, func() {
			answered.Store(true)
			Recheck(recheckCh)
		})
		hooks := waitingDeliveryHooks(t)
		busy := busyDeliveryError("claude_hook_unavailable")
		var attempts []time.Duration
		var finishedAt time.Duration
		var failure string
		hooks.CallNodeF = func(_ context.Context, params map[string]any) error {
			attempts = append(attempts, time.Since(start))
			if action := params["resolution"].(proto.Resolution).Action; action != "" {
				t.Fatalf("recheck sent unexpected action %q", action)
			}
			if answered.Load() {
				return &rpc.Error{Code: screen.PromptChanged}
			}
			return busy
		}
		hooks.FinishF = func(_ proto.Resolution, _, code string) { finishedAt, failure = time.Since(start), code }
		Deliver(context.Background(), ix, proto.Resolution{}, "owner", time.Minute, interruptCh, recheckCh, hooks)
		want := []time.Duration{0, 5 * time.Minute, recheckAt}
		if !slices.Equal(attempts, want) || failure != screen.PromptChanged || finishedAt != recheckAt {
			t.Fatalf("attempts at %v, finished with %q at %v, want attempts at %v and %q at %v", attempts, failure, finishedAt, want, screen.PromptChanged, recheckAt)
		}
	})
}

func TestReconcileExistingNativeRecovery(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ix := sampleNativeIx(at)
	existing := []ExistingCard{NewExistingCard(ix.ID, ix, true, nil, proto.AnswerDelivery{}, false, false)}
	same := func(a, b proto.Interaction) bool { return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt) }

	// Missing from snapshot without terminal facts marks source unknown rather than dropping.
	d1 := ReconcileExisting("mac-a", true, nil, existing, map[string]proto.Interaction{}, same)
	if c1 := changesOf(d1); len(d1.Gone()) != 0 || len(c1) != 1 || !c1[0].sourceUnknown {
		t.Fatalf("transient missing: %+v", d1)
	}

	// Reappearing with TerminalOnly updates both flags.
	existing[0] = NewExistingCard(ix.ID, ix, true, nil, proto.AnswerDelivery{}, true, false)
	next := ix
	next.TerminalOnly = true
	listed := map[string]proto.Interaction{ix.ID: next}
	d2 := ReconcileExisting("mac-a", true, nil, existing, listed, same)
	if c2 := changesOf(d2); len(c2) != 1 || c2[0].sourceUnknown || !c2[0].setTerminal || !c2[0].terminalOnly || len(listed) != 0 {
		t.Fatalf("recovery: %+v listed=%+v", d2, listed)
	}
}

func TestReconcileExistingRechecksQueuedAnswers(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	native := sampleNativeIx(at)
	plain := proto.Interaction{ID: "clq_1", MachineID: native.MachineID, Kind: proto.IxQuestion, Agent: "claude", CreatedAt: at}
	replacement := plain
	replacement.CreatedAt = at.Add(time.Second)
	same := func(a, b proto.Interaction) bool { return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt) }
	queued := proto.QueueAnswer(at)
	for _, tc := range []struct {
		name           string
		ix             proto.Interaction
		delivery       proto.AnswerDelivery
		listed         proto.Interaction
		nativeEvidence bool
		sourceUnknown  bool
		wantGone       bool
		wantChanged    bool
		wantRecheck    bool
	}{
		{name: "missing queued card", ix: plain, delivery: queued, wantRecheck: true},
		{name: "missing unanswered card", ix: plain, wantGone: true},
		{name: "same queued card", ix: plain, delivery: queued, listed: plain},
		{name: "replacement", ix: plain, delivery: queued, listed: replacement, wantGone: true},
		{name: "missing native queued card", ix: native, delivery: queued, nativeEvidence: true, wantChanged: true, wantRecheck: true},
		{name: "missing native unanswered card", ix: native, nativeEvidence: true, wantChanged: true},
		{name: "native source recovered", ix: native, delivery: queued, listed: native, nativeEvidence: true, sourceUnknown: true, wantChanged: true, wantRecheck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listed := map[string]proto.Interaction{}
			if tc.listed.ID != "" {
				listed[tc.listed.ID] = tc.listed
			}
			existing := []ExistingCard{NewExistingCard(tc.ix.ID, tc.ix, true, nil, tc.delivery, tc.sourceUnknown, false)}
			diff := ReconcileExisting(tc.ix.MachineID, tc.nativeEvidence, nil, existing, listed, same)
			var changed, rechecked []string
			diff.EachChanged(func(id string, _, _, _ bool) { changed = append(changed, id) })
			diff.EachRecheck(func(id string) { rechecked = append(rechecked, id) })
			for _, result := range []struct {
				name string
				ids  []string
				want bool
			}{
				{"gone", diff.Gone(), tc.wantGone},
				{"changed", changed, tc.wantChanged},
				{"rechecked", rechecked, tc.wantRecheck},
			} {
				var want []string
				if result.want {
					want = []string{tc.ix.ID}
				}
				if !slices.Equal(result.ids, want) {
					t.Errorf("%s = %v, want %v", result.name, result.ids, want)
				}
			}
		})
	}
}

// changesOf is what d's EachChanged reports, in order.
func changesOf(d ReconcileOutcome) []reconcileChange {
	var out []reconcileChange
	d.EachChanged(func(id string, sourceUnknown, terminalOnly, setTerminal bool) {
		out = append(out, reconcileChange{id: id, sourceUnknown: sourceUnknown, terminalOnly: terminalOnly, setTerminal: setTerminal})
	})
	return out
}

func TestStripNodeOwnedFieldsDropsReadOnlyProof(t *testing.T) {
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ReadOnlyCommand: true, LoopPathsVerified: true, WorkspaceWriteVerified: true, ReadPathsVerified: true, ReadPathsUnconfirmed: true,
		DecisionClass: proto.DecisionOwnerKnows, ToolInput: json.RawMessage(`{"command":"rm -rf build"}`)}
	if got := StripNodeOwnedFields(ix); got.LoopPathsVerified || got.WorkspaceWriteVerified || got.ReadPathsVerified || got.ReadPathsUnconfirmed || got.ReadOnlyCommand || got.DecisionClass != "" {
		t.Fatalf("a node's read-only claim survived: %+v", got)
	}
}
