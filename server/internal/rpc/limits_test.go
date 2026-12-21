package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseLimitsModeAndEnv(t *testing.T) {
	for _, raw := range []string{"", "observe", "OBSERVE", "unknown", "close"} {
		if got := ParseLimitsMode(raw); got != LimitsObserve {
			t.Fatalf("ParseLimitsMode(%q) = %v, want observe", raw, got)
		}
	}
	for _, raw := range []string{"enforce", " ENFORCE "} {
		if got := ParseLimitsMode(raw); got != LimitsEnforce {
			t.Fatalf("ParseLimitsMode(%q) = %v, want enforce", raw, got)
		}
	}
	t.Setenv(EnvLimitsMode, "")
	requireEqual(t, LimitsModeFromEnv(), LimitsObserve)
	t.Setenv(EnvLimitsMode, "enforce")
	requireEqual(t, LimitsModeFromEnv(), LimitsEnforce)
	require(t, (Limits{}).IsZero(), "zero Limits must report IsZero")
	require(t, !(Limits{Mode: LimitsObserve}).IsZero(), "configured Limits must not report IsZero")
}

func TestLimitsObserveNeverRejectsOrClamps(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var clockMu sync.Mutex
	origClock := limitClock
	limitClock = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	t.Cleanup(func() { limitClock = origClock })

	var evMu sync.Mutex
	var events []LimitEvent
	record := func(ev LimitEvent) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
	}

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	client, server := pipePair(t, "c", "s", func(client, server *Peer) {
		client.Limits = Limits{FrameBytes: 40, PendingCalls: 1, ControlReserve: 1, Mode: LimitsObserve, ControlMethods: []string{"ping"}, OnLimit: record}
		server.Limits = Limits{FrameBytes: 40, ConcurrentRequests: 1, ControlReserve: 1, Mode: LimitsObserve, ControlMethods: []string{"ping"}, OnLimit: record}
		server.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "slow" {
				entered <- struct{}{}
				<-release
			}
			return map[string]string{"payload": strings.Repeat("a", 80)}, nil
		}
	})

	ctx := testTimeout(t, 5*time.Second)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			var out map[string]string
			errs[i] = client.Call(ctx, "slow", map[string]string{"pad": strings.Repeat("x", 60)}, &out)
		})
	}
	for range 2 {
		receiveWithin(t, entered, 2*time.Second, "observe mode must admit concurrent requests")
	}
	close(release)
	wg.Wait()
	for i, err := range errs {
		requireOK(t, err)
		_ = i
	}
	// Advance clock past rate-limit window and trigger one more oversized call to verify suppressed count.
	clockMu.Lock()
	now = now.Add(limitLogInterval + time.Second)
	clockMu.Unlock()
	requireOK(t, client.Call(ctx, "big", map[string]string{"pad": strings.Repeat("y", 60)}, nil))

	cs, ss := client.LimitStats(), server.LimitStats()
	require(t, cs.MaxFrameOutBytes > 40 && cs.FrameOutExceeded >= 2, "client frame out stats=%+v", cs)
	require(t, cs.MaxFrameInBytes > 40 && cs.FrameInExceeded >= 2, "client frame in stats=%+v", cs)
	require(t, cs.MaxPending >= 2 && cs.PendingExceeded >= 1, "client pending stats=%+v", cs)
	require(t, ss.MaxConcurrent >= 2 && ss.ConcurrentExceeded >= 1, "server concurrent stats=%+v", ss)
	require(t, ss.MaxFrameInBytes > 40 && ss.FrameInExceeded >= 2, "server frame in stats=%+v", ss)
	require(t, !ready(client.Done()) && !ready(server.Done()), "observe mode must never close peers")

	evMu.Lock()
	defer evMu.Unlock()
	require(t, len(events) > 0, "expected OnLimit diagnostics")
	sawSuppressed := false
	for _, ev := range events {
		require(t, !ev.Enforced, "observe mode emitted enforced event: %+v", ev)
		if ev.Suppressed > 0 {
			sawSuppressed = true
		}
	}
	require(t, sawSuppressed, "expected rate-limited suppressed count after window advance: %+v", events)
}

func TestLimitsEnforceRejectWithErrorAndControlReserve(t *testing.T) {
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	canceled := make(chan struct{}, 2)
	var logLines []string
	var logMu sync.Mutex
	logf := func(format string, args ...any) {
		logMu.Lock()
		logLines = append(logLines, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	const secret = "TOP_SECRET_PAYLOAD_SHOULD_NEVER_LOG"
	client, server := pipePair(t, "c", "s", func(client, server *Peer) {
		client.EnableLanes([]string{"ping"}, []string{"bulk"})
		server.EnableLanes([]string{"ping"}, []string{"bulk"})
		client.Cancels = map[string]bool{"work": true}
		client.Limits = Limits{FrameBytes: 4096, PendingCalls: 2, ControlReserve: 2, Mode: LimitsEnforce, OnLimit: LogLimit("client", logf)}
		server.Limits = Limits{FrameBytes: 256, ConcurrentRequests: 2, ControlReserve: 2, Mode: LimitsEnforce, OnLimit: LogLimit("server", logf)}
		server.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
			switch method {
			case "work":
				entered <- struct{}{}
				select {
				case <-release:
					return map[string]bool{"ok": true}, nil
				case <-ctx.Done():
					canceled <- struct{}{}
					return nil, ctx.Err()
				}
			case "ping":
				return map[string]bool{"pong": true}, nil
			case "huge":
				return map[string]string{"secret": secret, "pad": strings.Repeat("z", 512)}, nil
			default:
				return map[string]bool{"ok": true}, nil
			}
		}
	})

	ctx := testTimeout(t, 5*time.Second)
	// Saturate both data slots (client pending = 2, server concurrent = 2).
	w1Ctx, w1Cancel := context.WithCancel(ctx)
	w1Done := async(func() error { return client.Call(w1Ctx, "work", map[string]string{"s": secret}, nil) })
	w2Done := async(func() error { return client.Call(ctx, "work", nil, nil) })
	receiveWithin(t, entered, 2*time.Second, "first work did not enter")
	receiveWithin(t, entered, 2*time.Second, "second work did not enter")

	// 1) Outbound PendingCalls enforced immediately without blocking; ErrLimitExceeded + ErrNotSent; non-retryable.
	err := client.Call(ctx, "work", nil, nil)
	requireErrorIs(t, err, ErrLimitExceeded)
	requireErrorIs(t, err, ErrNotSent)
	require(t, !retryableRefusal(err), "ErrLimitExceeded must not be retryable")

	// 2) Control lane call STILL succeeds despite saturated data PendingCalls and server data ConcurrentRequests!
	var pong struct{ Pong bool }
	requireOK(t, client.Call(ctx, "ping", nil, &pong))
	require(t, pong.Pong, "control ping must succeed under data saturation")

	// 3) Inbound ConcurrentRequests enforced with *rpc.Error{Code: CodeLimitExceeded} (raise client pending limit locally via direct wire frame).
	// Cancel w1 via rpc.cancel (exempt from limits) so client has 1 pending slot, then saturate server using a second peer? No: raise client pending check by testing server directly below!
	w1Cancel()
	receiveWithin(t, canceled, 2*time.Second, "rpc.cancel must still work under saturation")
	<-w1Done
	close(release)
	requireOK(t, <-w2Done)

	// 4) Oversized reply in LimitsEnforce returns CodeLimitExceeded and keeps peer alive.
	err = client.Call(ctx, "huge", nil, nil)
	var re *Error
	require(t, errors.As(err, &re) && re.Code == CodeLimitExceeded, "want CodeLimitExceeded reply, got %T %v", err, err)
	require(t, !strings.Contains(re.Message, secret), "oversized reply error leaked secret")
	requireOK(t, client.Call(ctx, "ping", nil, &pong))
	require(t, !ready(client.Done()) && !ready(server.Done()), "enforce mode must keep connection alive")

	// 5) Server inbound ConcurrentRequests enforcement returns *rpc.Error{Code: CodeLimitExceeded} without closing connection.
	inEntered := make(chan struct{}, 2)
	inRelease := make(chan struct{})
	inFinished := make(chan struct{})
	c2, s2 := pipePair(t, "c2", "s2", func(c2, s2 *Peer) {
		s2.TrackReplies = true
		s2.Limits = Limits{ConcurrentRequests: 1, ControlReserve: 1, Mode: LimitsEnforce, ControlMethods: []string{"ping"}}
		s2.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "hold" {
				AfterReply(ctx, func() { close(inFinished) })
				inEntered <- struct{}{}
				<-inRelease
			}
			return map[string]bool{"ok": true}, nil
		}
	})
	heldDone := async(func() error { return c2.Call(ctx, "hold", nil, nil) })
	receiveWithin(t, inEntered, 2*time.Second, "hold did not enter")
	err = c2.Call(ctx, "hold", nil, nil)
	var r2 *Error
	require(t, errors.As(err, &r2) && r2.Code == CodeLimitExceeded, "want inbound CodeLimitExceeded, got %T %v", err, err)
	requireOK(t, c2.Call(ctx, "ping", nil, nil))
	close(inRelease)
	requireOK(t, <-heldDone)
	receiveWithin(t, inFinished, 2*time.Second, "hold finishRequest did not run")
	requireOK(t, c2.Call(ctx, "after", nil, nil))
	require(t, s2.LimitStats().ConcurrentExceeded >= 1 && !ready(s2.Done()), "server must stay alive after inbound reject")

	logMu.Lock()
	defer logMu.Unlock()
	for _, line := range logLines {
		require(t, !strings.Contains(line, secret), "LogLimit leaked payload: %q", line)
	}
}

func TestLimitsNonCloseDoesNotEnableRuntimeCancel(t *testing.T) {
	for _, mode := range []LimitsMode{LimitsObserve, LimitsEnforce} {
		t.Run(mode.String(), func(t *testing.T) {
			p := New("h", io.Discard)
			p.Limits = Limits{ConcurrentRequests: 1, Mode: mode}
			entered := make(chan context.Context, 1)
			done := make(chan struct{})
			var ctxErr atomic.Bool
			p.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
				entered <- ctx
				<-done
				ctxErr.Store(ctx.Err() != nil)
				return nil, nil
			}
			r, w := io.Pipe()
			defer r.Close()
			served := async(func() error { return p.Serve(context.Background(), r) })
			_, _ = io.WriteString(w, "{\"id\":\"1\",\"method\":\"wait\"}\n")
			reqCtx := receiveWithin(t, entered, time.Second, "handler did not start")
			p.Close(ErrClosed)
			_ = w.Close()
			receiveWithin(t, served, time.Second, "Serve did not exit")
			require(t, reqCtx.Err() == nil, "mode %s must not cancel handler context on peer close", mode)
			close(done)
		})
	}
	var buf bytes.Buffer
	_ = buf
}

type gatedWriter struct {
	w       io.Writer
	gate    <-chan struct{}
	blocked chan struct{}
	once    sync.Once
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	if g.gate != nil {
		g.once.Do(func() {
			if g.blocked != nil {
				close(g.blocked)
			}
		})
		<-g.gate
	}
	return g.w.Write(p)
}

// Finding #1: >64 concurrent over-limit burst under writer stall must deliver 100% CodeLimitExceeded replies (zero drops/hangs);
// overly long method names are clipped to stay under FrameBytes; extreme overflow beyond rejectQueueMax closes peer fail-fast.
func TestLimitsEnforceBurstOver64AndOverflowClose(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	t.Cleanup(func() { _ = c2sR.Close(); _ = c2sW.Close(); _ = s2cR.Close(); _ = s2cW.Close() })

	gate := make(chan struct{})
	blocked := make(chan struct{})
	gw := &gatedWriter{w: s2cW, gate: gate, blocked: blocked}
	client := New("c", c2sW)
	server := New("s", gw)
	server.Limits = Limits{FrameBytes: 256, ConcurrentRequests: 1, ControlReserve: 1, Mode: LimitsEnforce, ControlMethods: []string{"ping"}}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	server.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "hold" {
			entered <- struct{}{}
			<-release
		}
		return map[string]bool{"ok": true}, nil
	}
	go func() { _ = client.Serve(t.Context(), s2cR) }()
	go func() { _ = server.Serve(t.Context(), c2sR) }()

	ctx := testTimeout(t, 10*time.Second)
	heldDone := async(func() error { return client.Call(ctx, "hold", nil, nil) })
	receiveWithin(t, entered, 2*time.Second, "initial hold did not enter")

	// Flood 200 (>64) concurrent over-limit calls while server writer is stalled, plus one long-method call.
	const burst = 200
	errs := make([]error, burst)
	var wg sync.WaitGroup
	for i := range burst {
		m := "burst.op"
		if i == 0 {
			m = strings.Repeat("m", 200) // must be clipped so reject reply fits FrameBytes=256
		}
		wg.Go(func() { errs[i] = client.Call(ctx, m, nil, nil) })
	}
	// Wait until rejectLoop hits the gated writer, then let Serve queue more, then release the gate.
	receiveWithin(t, blocked, 2*time.Second, "rejectLoop did not reach gated writer")
	close(gate)
	wg.Wait()
	for i, err := range errs {
		var re *Error
		require(t, errors.As(err, &re) && re.Code == CodeLimitExceeded, "caller %d got %T %v, want CodeLimitExceeded", i, err, err)
	}
	require(t, server.LimitStats().RejectsDropped == 0 && !ready(server.Done()), "burst within queue cap must not drop or close peer")
	close(release)
	requireOK(t, <-heldDone)

	// Extreme overflow beyond rejectQueueMax (512 for ConcurrentRequests=1) closes peer fail-fast with RejectsDropped > 0.
	ovR, ovW := io.Pipe()
	neverUnblock := make(chan struct{})
	defer close(neverUnblock)
	ovPeer := New("ov", &gatedWriter{w: io.Discard, gate: neverUnblock})
	ovPeer.Limits = Limits{ConcurrentRequests: 1, Mode: LimitsEnforce}
	ovEntered := make(chan struct{}, 1)
	ovPeer.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		ovEntered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ovServed := async(func() error { return ovPeer.Serve(t.Context(), ovR) })
	_, _ = io.WriteString(ovW, "{\"id\":\"0\",\"method\":\"hold\"}\n")
	receiveWithin(t, ovEntered, 2*time.Second, "overflow hold did not enter")
	var rawBurst strings.Builder
	for i := 1; i <= 520; i++ {
		fmt.Fprintf(&rawBurst, "{\"id\":\"%d\",\"method\":\"flood\"}\n", i)
	}
	go func() { _, _ = io.WriteString(ovW, rawBurst.String()); _ = ovW.Close() }()
	ovErr := receiveWithin(t, ovServed, 5*time.Second, "overflow peer did not close fail-fast")
	requireErrorIs(t, ovErr, ErrLimitExceeded)
	require(t, ovPeer.LimitStats().RejectsDropped >= 1, "expected RejectsDropped >= 1, got %+v", ovPeer.LimitStats())
}

// Finding #2: observeReadError records LimitsObserve when ReadLimit == FrameBytes, and avoids false report when ReadLimit < FrameBytes.
func TestLimitsObserveAndEnforceReadError(t *testing.T) {
	t.Run("observe with ReadLimit equal to FrameBytes", func(t *testing.T) {
		var events []LimitEvent
		p := New("h", io.Discard)
		p.ReadLimit = 64
		p.Limits = Limits{FrameBytes: 64, Mode: LimitsObserve, OnLimit: func(ev LimitEvent) { events = append(events, ev) }}
		err := p.Serve(t.Context(), strings.NewReader(strings.Repeat("x", 80)+"\n"))
		require(t, err != nil, "expected read limit error")
		st := p.LimitStats()
		require(t, st.FrameInExceeded == 1 && st.MaxFrameInBytes >= 65, "stats=%+v", st)
		require(t, len(events) == 1 && events[0].Metric == LimitFrameIn && events[0].Enforced && events[0].Observed >= 65, "events=%+v", events)
	})
	t.Run("enforce with ReadLimit below FrameBytes avoids false LimitFrameIn", func(t *testing.T) {
		var events []LimitEvent
		p := New("h", io.Discard)
		p.ReadLimit = 64
		p.Limits = Limits{FrameBytes: 128, Mode: LimitsEnforce, OnLimit: func(ev LimitEvent) { events = append(events, ev) }}
		err := p.Serve(t.Context(), strings.NewReader(strings.Repeat("x", 80)+"\n"))
		require(t, err != nil, "expected read limit error")
		require(t, p.LimitStats().FrameInExceeded == 0 && len(events) == 0, "unexpected false FrameIn report: stats=%+v events=%+v", p.LimitStats(), events)
	})
}

// Finding #3 & #4: Framed UpgradeLanes path under LimitsEnforce, rejectRoute control prioritization, and inbound reply method resolution.
func TestLimitsEnforceFramedLanesAndControlRoute(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	workFinished := make(chan struct{})
	client, server := pipePair(t, "c", "s", func(client, server *Peer) {
		// Exact production wiring order: Limits before EnableLanes + CreditReplies + UpgradeLanes.
		client.Limits = Limits{FrameBytes: 4096, ConcurrentRequests: 4, PendingCalls: 8, ControlReserve: 4, Mode: LimitsEnforce, ControlMethods: []string{"node.info"}}
		server.TrackReplies = true
		server.Limits = Limits{FrameBytes: 256, ConcurrentRequests: 1, PendingCalls: 8, ControlReserve: 2, Mode: LimitsEnforce, ControlMethods: []string{"node.info"}}
		client.EnableLanes([]string{"ping"}, []string{"bulk.op"})
		server.EnableLanes([]string{"ping"}, []string{"bulk.op"})
		server.CreditReplies("work", "huge")
		server.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
			switch method {
			case "work":
				AfterReply(ctx, func() { close(workFinished) })
				entered <- struct{}{}
				<-release
				return map[string]bool{"ok": true}, nil
			case "ping", "node.info":
				return map[string]string{"method": method}, nil
			case "huge":
				return map[string]string{"pad": strings.Repeat("z", 512)}, nil
			default:
				return map[string]bool{"ok": true}, nil
			}
		}
	})
	ctx := testTimeout(t, 5*time.Second)
	requireOK(t, client.UpgradeLanes(ctx))
	require(t, client.Framed() && server.Framed(), "expected framed lanes after UpgradeLanes")
	require(t, server.rejectRoute("node.info") == controlRoute, "ControlMethods must route via controlRoute in rejectRoute")

	wDone := async(func() error { return client.Call(ctx, "work", nil, nil) })
	receiveWithin(t, entered, 2*time.Second, "framed work did not enter")

	// Over-limit framed data request receives CodeLimitExceeded without stalling or dropping connection.
	err := client.Call(ctx, "work", nil, nil)
	var re *Error
	require(t, errors.As(err, &re) && re.Code == CodeLimitExceeded, "framed reject=%T %v", err, err)

	// Control lane (ping) and ControlMethods (node.info) succeed while data slot is saturated.
	for _, m := range []string{"ping", "node.info"} {
		var out map[string]string
		requireOK(t, client.Call(ctx, m, nil, &out))
		requireEqual(t, out["method"], m)
	}
	close(release)
	requireOK(t, <-wDone)
	receiveWithin(t, workFinished, 2*time.Second, "framed work finishRequest did not run")

	// Oversized framed reply returns CodeLimitExceeded and keeps framed peer alive.
	err = client.Call(ctx, "huge", nil, nil)
	require(t, errors.As(err, &re) && re.Code == CodeLimitExceeded, "framed huge=%T %v", err, err)
	requireOK(t, client.Call(ctx, "ping", nil, nil))
	require(t, client.Framed() && server.Framed() && !ready(client.Done()) && !ready(server.Done()), "framed peers must remain healthy")

	// P3 check: LimitsObserve oversized inbound reply resolves pending call Method, and WriteLimit rejection sets Enforced=true.
	var gotReplyMethod string
	var gotWriteEnforced bool
	cObs, _ := pipePair(t, "co", "so", func(cObs, sObs *Peer) {
		cObs.Limits = Limits{FrameBytes: 40, Mode: LimitsObserve, OnLimit: func(ev LimitEvent) {
			if ev.Metric == LimitFrameIn {
				gotReplyMethod = ev.Method
			}
		}}
		sObs.WriteLimit = 120
		sObs.Limits = Limits{FrameBytes: 100, Mode: LimitsObserve, OnLimit: func(ev LimitEvent) {
			if ev.Metric == LimitFrameOut && ev.Enforced {
				gotWriteEnforced = true
			}
		}}
		sObs.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "too.big" {
				return strings.Repeat("b", 200), nil
			}
			return strings.Repeat("a", 60), nil
		}
	})
	requireOK(t, cObs.Call(ctx, "my.reply.method", nil, nil))
	requireEqual(t, gotReplyMethod, "my.reply.method")
	err = cObs.Call(ctx, "too.big", nil, nil)
	require(t, err != nil && gotWriteEnforced, "expected WriteLimit rejection in observe mode to report Enforced=true, err=%v", err)
}
