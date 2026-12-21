package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestEpochModeParsing(t *testing.T) {
	cases := []struct {
		raw     string
		enforce bool
		str     string
	}{
		{"", false, "observe"},
		{"observe", false, "observe"},
		{"OBSERVE", false, "observe"},
		{"unknown", false, "observe"},
		{"enforce", true, "enforce"},
		{"ENFORCE", true, "enforce"},
		{"  EnFoRcE \t", true, "enforce"},
	}
	for _, tc := range cases {
		m := ParseEpochMode(tc.raw)
		if m.IsEnforce() != tc.enforce || m.IsObserve() == tc.enforce || m.String() != tc.str {
			t.Fatalf("ParseEpochMode(%q) = enforce:%v observe:%v str:%q; want enforce:%v str:%q",
				tc.raw, m.IsEnforce(), m.IsObserve(), m.String(), tc.enforce, tc.str)
		}
	}
	var zero EpochMode
	if !zero.IsObserve() || zero.IsEnforce() || zero.String() != "observe" {
		t.Fatalf("zero EpochMode = %q (enforce=%v)", zero.String(), zero.IsEnforce())
	}
	t.Setenv(EnvEpochMode, "")
	if !EpochModeFromEnv().IsObserve() {
		t.Fatal("empty env should default to observe")
	}
	t.Setenv(EnvEpochMode, "enforce")
	if !EpochModeFromEnv().IsEnforce() {
		t.Fatal("PERSONA_BUS_EPOCH_MODE=enforce should return enforce")
	}
}

func TestSanitizeInstanceTag(t *testing.T) {
	if got := SanitizeInstanceTag("  abc_123-XYZ!@#;=\n "); got != "abc_123-XYZ" {
		t.Fatalf("got %q", got)
	}
	long := strings.Repeat("a", 60)
	if got := SanitizeInstanceTag(long); len(got) != maxInstanceTagBytes {
		t.Fatalf("len=%d, want %d", len(got), maxInstanceTagBytes)
	}
	if got := SanitizeInstanceTag(";;;"); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}

func TestFormatAndParseReplacedReason(t *testing.T) {
	reason := FormatReplacedReason(42, 17, "inst_A-1", false)
	if reason != "replaced:epoch=42;prev=17;by=inst_A-1" {
		t.Fatalf("unexpected format: %q", reason)
	}
	if len(reason) > maxReplacedReasonBytes {
		t.Fatalf("reason exceeds RFC 6455 limit: %d", len(reason))
	}
	parsed := ParseReplacedReason(reason)
	if !parsed.HasEpoch() || parsed.Epoch() != 42 || parsed.Prev() != 17 || parsed.By() != "inst_A-1" || parsed.Self() {
		t.Fatalf("unexpected parse: epoch=%d prev=%d by=%q self=%v has=%v",
			parsed.Epoch(), parsed.Prev(), parsed.By(), parsed.Self(), parsed.HasEpoch())
	}

	selfReason := FormatReplacedReason(99, 98, strings.Repeat("z", 80), true)
	if len(selfReason) > maxReplacedReasonBytes {
		t.Fatalf("selfReason len=%d > %d", len(selfReason), maxReplacedReasonBytes)
	}
	sp := ParseReplacedReason(selfReason)
	if !sp.HasEpoch() || sp.Epoch() != 99 || sp.Prev() != 98 || !sp.Self() || len(sp.By()) != maxInstanceTagBytes {
		t.Fatalf("unexpected self parse: epoch=%d prev=%d by=%q self=%v has=%v",
			sp.Epoch(), sp.Prev(), sp.By(), sp.Self(), sp.HasEpoch())
	}

	// Non-positive epoch falls back to unstructured N-1 reason.
	bare := FormatReplacedReason(0, 0, "inst", false)
	if ParseReplacedReason(bare).HasEpoch() {
		t.Fatalf("bare reason %q should not report HasEpoch", bare)
	}

	// Unknown future fields are ignored cleanly.
	ext := ParseReplacedReason("replaced:epoch=7;prev=3;by=peer1;future=abc")
	if !ext.HasEpoch() || ext.Epoch() != 7 || ext.Prev() != 3 || ext.By() != "peer1" {
		t.Fatalf("forward-compat parse failed: %+v", ext)
	}

	// Unstructured or malformed reasons fail safe to HasEpoch() == false.
	for _, bad := range []string{"", "replaced by a newer connection", "handover", "replaced:by=abc", "replaced:epoch=0", "replaced:epoch=-1", "replaced:epoch=nan"} {
		if info := ParseReplacedReason(bad); info.HasEpoch() {
			t.Fatalf("expected HasEpoch=false for %q, got epoch=%d", bad, info.Epoch())
		}
	}
}

func TestShouldSupersedeTruthTable(t *testing.T) {
	cases := []struct {
		name    string
		reason  string
		myInst  string
		myEpoch int64
		helloed bool
		want    bool
	}{
		{"n1_bare", "replaced by a newer connection", "me", 1, true, false},
		{"self_flag", "replaced:epoch=2;prev=1;by=other;self=1", "me", 1, true, false},
		{"same_by_tag", "replaced:epoch=2;prev=1;by=me", "me", 1, true, false},
		{"newer_epoch_other", "replaced:epoch=2;prev=1;by=other", "me", 1, true, true},
		{"equal_epoch", "replaced:epoch=2;prev=1;by=other", "me", 2, true, false},
		{"older_epoch", "replaced:epoch=1;prev=0;by=other", "me", 2, true, false},
		{"pre_hello_no_prev", "replaced:epoch=3;by=other", "me", 0, false, true},
		{"pre_hello_epoch_gt_prev", "replaced:epoch=4;prev=3;by=other", "me", 0, false, true},
		{"pre_hello_epoch_le_prev", "replaced:epoch=3;prev=3;by=other", "me", 0, false, false},
		{"post_hello_zero_epoch_n1", "replaced:epoch=2;prev=1;by=other", "me", 0, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ShouldSupersede(ParseReplacedReason(tc.reason), tc.myInst, tc.myEpoch, tc.helloed)
			if got != tc.want {
				t.Fatalf("ShouldSupersede(%q, inst=%q, myEpoch=%d, helloed=%v) = %v, want %v",
					tc.reason, tc.myInst, tc.myEpoch, tc.helloed, got, tc.want)
			}
		})
	}
}

func TestEpochTrackerMonotonicOutOfOrderAndQuiesce(t *testing.T) {
	var tr EpochTracker
	if tr.Floor("m1") != 0 {
		t.Fatalf("initial floor = %d, want 0", tr.Floor("m1"))
	}

	// Out-of-order concurrent local allocations: epoch 2 commits first, epoch 1 must be rejected.
	e1 := tr.NextLocal("m1")
	e2 := tr.NextLocal("m1")
	if e1 != 1 || e2 != 2 {
		t.Fatalf("NextLocal = %d, %d; want 1, 2", e1, e2)
	}
	if ok, hi, holder := tr.CheckOrRecord("m1", e2, "inst-B"); !ok || hi != 2 || holder != "inst-B" {
		t.Fatalf("CheckOrRecord(e2) = %v, %d, %q", ok, hi, holder)
	}
	if ok, hi, holder := tr.CheckOrRecord("m1", e1, "inst-A"); ok || hi != 2 || holder != "inst-B" {
		t.Fatalf("CheckOrRecord(stale e1) = %v, %d, %q; want false, 2, inst-B", ok, hi, holder)
	}
	st := tr.Stats()
	if st.LocalFallbacks() != 2 || st.StaleRejected() != 1 || st.PendingSyncs() != 1 {
		t.Fatalf("stats = fallbacks:%d stale:%d pending:%d", st.LocalFallbacks(), st.StaleRejected(), st.PendingSyncs())
	}

	// MarkSynced with older floor does not clear a newer pending local advance.
	tr.MarkSynced("m1", 1)
	if len(tr.PendingSync()) != 1 {
		t.Fatal("MarkSynced(1) cleared pending floor 2")
	}
	tr.MarkSynced("m1", 2)
	if len(tr.PendingSync()) != 0 {
		t.Fatal("MarkSynced(2) did not clear pending floor 2")
	}

	// Allocate while quiesced uses local fallback and marks pending; FlushPending syncs back.
	paused := true
	allocEpoch, ok := tr.Allocate(t.Context(), "m1", time.Second,
		func(onPaused func()) bool {
			if paused {
				onPaused()
				return false
			}
			return true
		},
		func() {},
		func(context.Context, string, int64) (int64, bool, error) {
			t.Fatal("advance must not run while quiesced")
			return 0, false, nil
		},
		nil,
	)
	if !ok || allocEpoch != 3 {
		t.Fatalf("quiesced Allocate = %d, %v; want 3, true", allocEpoch, ok)
	}
	if got := tr.PendingSync()["m1"]; got != 3 {
		t.Fatalf("pending floor = %d, want 3", got)
	}

	var synced map[string]int64
	paused = false
	tr.FlushPending(time.Second, func(func()) bool { return true }, func() {}, func(_ context.Context, id string, floor int64) error {
		if synced == nil {
			synced = map[string]int64{}
		}
		synced[id] = floor
		return nil
	}, nil)
	if synced["m1"] != 3 || len(tr.PendingSync()) != 0 {
		t.Fatalf("FlushPending synced=%v pending=%v", synced, tr.PendingSync())
	}

	// Deleted/revoked identity (exists=false) must NOT fall back to NextLocal.
	beforeFallbacks := tr.Stats().LocalFallbacks()
	if ep, exists := tr.Allocate(t.Context(), "m1", time.Second, nil, nil,
		func(context.Context, string, int64) (int64, bool, error) { return 0, false, nil }, nil); exists || ep != 0 {
		t.Fatalf("deleted Allocate = %d, %v; want 0, false", ep, exists)
	}
	if tr.Stats().LocalFallbacks() != beforeFallbacks {
		t.Fatal("deleted identity unexpectedly fell back to local counter")
	}

	// Transient store error falls back to monotonic local floor > previous synced floor.
	ep, exists := tr.Allocate(t.Context(), "m1", time.Second, nil, nil,
		func(context.Context, string, int64) (int64, bool, error) { return 0, false, errors.New("pg down") }, nil)
	if !exists || ep != 4 {
		t.Fatalf("error fallback Allocate = %d, %v; want 4, true", ep, exists)
	}
}

func startEpochTestServer(t *testing.T, onConn func(attempt int, r *http.Request, ws *websocket.Conn)) *httptest.Server {
	t.Helper()
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path {
			http.NotFound(w, r)
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		n := int(attempts.Add(1))
		onConn(n, r, ws)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func serveSingleHello(ctx context.Context, ws *websocket.Conn, reply func(method string, params json.RawMessage) (any, error)) (*rpc.Peer, <-chan error) {
	conn := NewConn(ctx, ws)
	p := rpc.New("h", conn)
	p.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		return reply(method, params)
	}
	done := make(chan error, 1)
	go func() { done <- p.Serve(ctx, conn) }()
	return p, done
}

func TestClientEpochObserveModeKeepsReconnecting(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var headersMu sync.Mutex
	var headers []string
	secondConnected := make(chan struct{}, 1)

	srv := startEpochTestServer(t, func(attempt int, r *http.Request, ws *websocket.Conn) {
		headersMu.Lock()
		headers = append(headers, r.Header.Get(HeaderBusInstance))
		headersMu.Unlock()

		helloDone := make(chan struct{}, 1)
		_, done := serveSingleHello(ctx, ws, func(string, json.RawMessage) (any, error) {
			select {
			case helloDone <- struct{}{}:
			default:
			}
			return assistantwire.BusEpochHello{BusEpoch: int64(attempt)}, nil
		})
		select {
		case <-helloDone:
		case <-ctx.Done():
			return
		}
		if attempt == 1 {
			_ = ws.Close(CloseReplaced, FormatReplacedReason(2, 1, "otherinst", false))
			<-done
			return
		}
		select {
		case secondConnected <- struct{}{}:
		default:
		}
		<-ctx.Done()
	})

	var logsMu sync.Mutex
	var logs []string
	c := &Client{
		Hub: srv.URL, Token: "tok", HelloMethod: assistantwire.MethodHello,
		Backoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond,
		EpochMode: func() EpochMode { return EpochModeObserve },
		Logf: func(f string, args ...any) {
			logsMu.Lock()
			logs = append(logs, fmt.Sprintf(f, args...))
			logsMu.Unlock()
		},
	}
	runDone := make(chan error, 1)
	go func() { runDone <- c.Run(ctx) }()

	select {
	case <-secondConnected:
	case <-time.After(5 * time.Second):
		t.Fatal("observe mode client did not reconnect after 4001")
	}
	cancel()
	<-runDone

	stats := c.EpochStats()
	if stats.ObservedSuperseded() != 1 || stats.EnforcedStandby() != 0 || stats.InStandby() {
		t.Fatalf("unexpected observe stats: observed=%d enforced=%d standby=%v",
			stats.ObservedSuperseded(), stats.EnforcedStandby(), stats.InStandby())
	}
	headersMu.Lock()
	defer headersMu.Unlock()
	if len(headers) < 2 || headers[0] == "" || headers[0] != headers[1] || headers[0] != c.InstanceTag() {
		t.Fatalf("X-Persona-Bus-Instance headers = %v, want stable %q", headers, c.InstanceTag())
	}
	logsMu.Lock()
	defer logsMu.Unlock()
	if !slices.ContainsFunc(logs, func(s string) bool { return strings.Contains(s, "[observe] would enter standby") }) {
		t.Fatalf("missing observe log line in %v", logs)
	}
}

func TestClientEpochEnforceStandbyAndResume(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var attempts atomic.Int32
	secondConnected := make(chan struct{}, 1)
	srv := startEpochTestServer(t, func(attempt int, _ *http.Request, ws *websocket.Conn) {
		attempts.Store(int32(attempt))
		helloDone := make(chan struct{}, 1)
		_, done := serveSingleHello(ctx, ws, func(string, json.RawMessage) (any, error) {
			select {
			case helloDone <- struct{}{}:
			default:
			}
			if attempt == 1 {
				return assistantwire.BusEpochHello{BusEpoch: 2}, nil
			}
			return assistantwire.BusEpochHello{BusEpoch: 6}, nil
		})
		select {
		case <-helloDone:
		case <-ctx.Done():
			return
		}
		if attempt == 1 {
			_ = ws.Close(CloseReplaced, FormatReplacedReason(5, 2, "winner99", false))
			<-done
			return
		}
		select {
		case secondConnected <- struct{}{}:
		default:
		}
		<-ctx.Done()
	})

	supersededCh := make(chan ReplacedInfo, 1)
	c := &Client{
		Hub: srv.URL, Token: "tok", HelloMethod: assistantwire.MethodHello,
		Backoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond,
		EpochMode: func() EpochMode { return EpochModeEnforce },
		OnSuperseded: func(info ReplacedInfo) {
			supersededCh <- info
		},
	}
	runDone := make(chan error, 1)
	go func() { runDone <- c.Run(ctx) }()

	var got ReplacedInfo
	select {
	case got = <-supersededCh:
	case <-time.After(5 * time.Second):
		t.Fatal("OnSuperseded was not invoked")
	}
	if got.Epoch() != 5 || got.Prev() != 2 || got.By() != "winner99" {
		t.Fatalf("unexpected ReplacedInfo: epoch=%d prev=%d by=%q", got.Epoch(), got.Prev(), got.By())
	}

	// Wait until InStandby is true, and ensure no second dial fires while parked.
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !c.EpochStats().InStandby() {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("client never entered standby")
		}
	}
	select {
	case <-secondConnected:
		t.Fatal("client reconnected while parked in standby")
	case <-time.After(80 * time.Millisecond):
	}
	if attempts.Load() != 1 || c.EpochStats().EnforcedStandby() != 1 {
		t.Fatalf("attempts=%d enforced=%d", attempts.Load(), c.EpochStats().EnforcedStandby())
	}

	// ResumeStandby wakes the client cleanly.
	if !c.ResumeStandby() {
		t.Fatal("ResumeStandby returned false while parked")
	}
	select {
	case <-secondConnected:
	case <-time.After(5 * time.Second):
		t.Fatal("client did not reconnect after ResumeStandby")
	}
	cancel()
	<-runDone
}

func TestClientEpochEnforceStopWhenSuperseded(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var attempts atomic.Int32
	srv := startEpochTestServer(t, func(attempt int, _ *http.Request, ws *websocket.Conn) {
		attempts.Add(1)
		helloDone := make(chan struct{}, 1)
		_, done := serveSingleHello(ctx, ws, func(string, json.RawMessage) (any, error) {
			select {
			case helloDone <- struct{}{}:
			default:
			}
			return assistantwire.BusEpochHello{BusEpoch: 1}, nil
		})
		<-helloDone
		_ = ws.Close(CloseReplaced, FormatReplacedReason(2, 1, "peerB", false))
		<-done
	})

	c := &Client{
		Hub: srv.URL, Token: "tok", HelloMethod: assistantwire.MethodHello,
		Backoff: 10 * time.Millisecond, StopWhenSuperseded: true,
		EpochMode: func() EpochMode { return EpochModeEnforce },
	}
	err := c.Run(ctx)
	if !errors.Is(err, ErrSuperseded) {
		t.Fatalf("Run returned %v, want ErrSuperseded", err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", attempts.Load())
	}
}

func TestClientEpochSelfReconnectAndN1NeverStandby(t *testing.T) {
	cases := []struct {
		name   string
		reason func(inst string) string
	}{
		{"self_flag", func(string) string { return FormatReplacedReason(4, 3, "other", true) }},
		{"same_instance_tag", func(inst string) string { return FormatReplacedReason(4, 3, inst, false) }},
		{"n1_bare_4001", func(string) string { return "replaced by a newer connection" }},
		{"stale_epoch", func(string) string { return FormatReplacedReason(2, 1, "other", false) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			secondConnected := make(chan struct{}, 1)
			srv := startEpochTestServer(t, func(attempt int, r *http.Request, ws *websocket.Conn) {
				helloDone := make(chan struct{}, 1)
				_, done := serveSingleHello(ctx, ws, func(string, json.RawMessage) (any, error) {
					select {
					case helloDone <- struct{}{}:
					default:
					}
					return assistantwire.BusEpochHello{BusEpoch: 3}, nil
				})
				select {
				case <-helloDone:
				case <-ctx.Done():
					return
				}
				if attempt == 1 {
					_ = ws.Close(CloseReplaced, tc.reason(r.Header.Get(HeaderBusInstance)))
					<-done
					return
				}
				select {
				case secondConnected <- struct{}{}:
				default:
				}
				<-ctx.Done()
			})

			c := &Client{
				Hub: srv.URL, Token: "tok", HelloMethod: assistantwire.MethodHello,
				Backoff: 10 * time.Millisecond, StopWhenSuperseded: true,
				EpochMode: func() EpochMode { return EpochModeEnforce },
			}
			runDone := make(chan error, 1)
			go func() { runDone <- c.Run(ctx) }()

			select {
			case <-secondConnected:
			case err := <-runDone:
				t.Fatalf("client exited instead of reconnecting: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("client did not reconnect")
			}
			cancel()
			<-runDone
			if c.EpochStats().EnforcedStandby() != 0 {
				t.Fatalf("EnforcedStandby = %d, want 0", c.EpochStats().EnforcedStandby())
			}
		})
	}
}

func TestClientPreHello4001AndOnHelloError(t *testing.T) {
	t.Run("stale_connection_with_close_replaced", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		srv := startEpochTestServer(t, func(_ int, _ *http.Request, ws *websocket.Conn) {
			_, done := serveSingleHello(ctx, ws, func(string, json.RawMessage) (any, error) {
				go func() {
					_ = ws.Close(CloseReplaced, FormatReplacedReason(5, 4, "winner", false))
				}()
				return nil, &rpc.Error{Code: CodeStaleConnection, Message: "a newer connection took over"}
			})
			<-done
		})
		var sawCode atomic.Value
		c := &Client{
			Hub: srv.URL, Token: "tok", HelloMethod: assistantwire.MethodHello,
			Backoff: 10 * time.Millisecond, StopWhenSuperseded: true,
			EpochMode: func() EpochMode { return EpochModeEnforce },
			OnHelloError: func(e *rpc.Error) {
				sawCode.Store(e.Code)
			},
		}
		err := c.Run(ctx)
		if !errors.Is(err, ErrSuperseded) {
			t.Fatalf("Run returned %v, want ErrSuperseded", err)
		}
		if code, _ := sawCode.Load().(string); code != "" && code != CodeStaleConnection {
			t.Fatalf("OnHelloError code = %q", code)
		}
	})

	t.Run("on_hello_error_hook_and_revoked", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		srv := startEpochTestServer(t, func(attempt int, _ *http.Request, ws *websocket.Conn) {
			_, done := serveSingleHello(ctx, ws, func(string, json.RawMessage) (any, error) {
				if attempt == 1 {
					return nil, &rpc.Error{Code: "hub_epoch_ahead", Message: "epoch ahead"}
				}
				return nil, &rpc.Error{Code: CodeTokenRevoked, Message: "revoked"}
			})
			<-done
		})
		var codesMu sync.Mutex
		var codes []string
		c := &Client{
			Hub: srv.URL, Token: "tok", HelloMethod: assistantwire.MethodHello,
			Backoff: 10 * time.Millisecond, StopWhenRevoked: true,
			OnHelloError: func(e *rpc.Error) {
				codesMu.Lock()
				codes = append(codes, e.Code)
				codesMu.Unlock()
			},
		}
		err := c.Run(ctx)
		if !errors.Is(err, ErrRevoked) {
			t.Fatalf("Run returned %v, want ErrRevoked", err)
		}
		codesMu.Lock()
		defer codesMu.Unlock()
		if !slices.Equal(codes, []string{"hub_epoch_ahead", CodeTokenRevoked}) {
			t.Fatalf("OnHelloError codes = %v", codes)
		}
	})
}

func TestExtractedBusHelpers(t *testing.T) {
	out, cut := FilterCapabilityNames([]string{"a", " ", "b", "a", strings.Repeat("x", 65), "c"}, 2)
	if !slices.Equal(out, []string{"a", "b"}) || !slices.Equal(cut, []string{"c"}) {
		t.Fatalf("FilterCapabilityNames = %v / %v", out, cut)
	}
	if !SameNameSet([]string{"a", "b"}, []string{"b", "a"}) || SameNameSet([]string{"a"}, []string{"b"}) {
		t.Fatal("SameNameSet mismatch")
	}
	if got := BodyRefusalCode(&rpc.Error{Code: assistantwire.CodeBodyIncomplete}); got != assistantwire.CodeBodyIncomplete {
		t.Fatalf("BodyRefusalCode = %q", got)
	}
	if got := BodyRefusalCode(errors.New("other")); got != "" {
		t.Fatalf("BodyRefusalCode(other) = %q", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	called := make(chan struct{})
	cleanup := OnCancel(ctx, func() { close(called) })
	cancel()
	cleanup()
	<-called
	if !IsLoopbackHub("http://127.0.0.1:18660") || !IsLoopbackHub("http://localhost:18660") || IsLoopbackHub("https://hub.example.com") {
		t.Fatal("IsLoopbackHub mismatch")
	}
}

func TestFilterCapabilityNamesBounds(t *testing.T) {
	const limit = 96
	var in []string
	for i := range limit + 1 {
		in = append(in, fmt.Sprintf("cap.%d", i))
	}
	in = append([]string{"", "  ", strings.Repeat("x", 65), "cap.0"}, in...)
	in = append(in, "cap.0", fmt.Sprintf("cap.%d", limit), "  ", strings.Repeat("y", 65), fmt.Sprintf("cap.%d", limit))
	out, cut := FilterCapabilityNames(in, limit)
	if len(out) != limit || out[0] != "cap.0" || out[len(out)-1] != fmt.Sprintf("cap.%d", limit-1) {
		t.Fatalf("kept %d: first %q, last %q", len(out), out[0], out[len(out)-1])
	}
	if want := []string{fmt.Sprintf("cap.%d", limit)}; !slices.Equal(cut, want) {
		t.Fatalf("cut %q, want %q", cut, want)
	}
	if _, cut := FilterCapabilityNames(in[:limit], limit); len(cut) != 0 {
		t.Fatalf("within limit cut %q", cut)
	}
}

func TestClientPreHelloCodeStaleConnectionEmbeddedReasonNoCloseFrame(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := startEpochTestServer(t, func(_ int, _ *http.Request, ws *websocket.Conn) {
		// Reply with CodeStaleConnection carrying the structured replaced reason and intentionally
		// do NOT send any WS Close frame (simulates slow/dropped WAN close frame >50ms).
		_, done := serveSingleHello(ctx, ws, func(string, json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: CodeStaleConnection, Message: FormatReplacedReason(5, 4, "winner", false)}
		})
		<-done
	})
	var sawCode atomic.Value
	c := &Client{
		Hub: srv.URL, Token: "tok", HelloMethod: assistantwire.MethodHello,
		Backoff: 10 * time.Millisecond, StopWhenSuperseded: true,
		EpochMode:    func() EpochMode { return EpochModeEnforce },
		OnHelloError: func(e *rpc.Error) { sawCode.Store(e.Code) },
	}
	start := time.Now()
	err := c.Run(ctx)
	if !errors.Is(err, ErrSuperseded) {
		t.Fatalf("Run returned %v, want ErrSuperseded", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("embedded stale reason waited too long (%v)", time.Since(start))
	}
	if code, _ := sawCode.Load().(string); code != CodeStaleConnection {
		t.Fatalf("OnHelloError code = %q, want %q", code, CodeStaleConnection)
	}
}

func TestClientReconnectToN1ResetsCurrentEpoch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	secondReady := make(chan struct{}, 1)
	srv := startEpochTestServer(t, func(attempt int, _ *http.Request, ws *websocket.Conn) {
		helloDone := make(chan struct{}, 1)
		_, done := serveSingleHello(ctx, ws, func(string, json.RawMessage) (any, error) {
			select {
			case helloDone <- struct{}{}:
			default:
			}
			if attempt == 1 {
				return assistantwire.BusEpochHello{BusEpoch: 3}, nil
			}
			return map[string]any{}, nil // N-1 hub omits bus_epoch
		})
		select {
		case <-helloDone:
		case <-ctx.Done():
			return
		}
		if attempt == 1 {
			_ = ws.Close(websocket.StatusGoingAway, "hub upgrade")
			<-done
			return
		}
		select {
		case secondReady <- struct{}{}:
		default:
		}
		<-ctx.Done()
	})

	c := &Client{
		Hub: srv.URL, Token: "tok", HelloMethod: assistantwire.MethodHello,
		Backoff: 10 * time.Millisecond, MaxBackoff: 20 * time.Millisecond,
	}
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	select {
	case <-secondReady:
	case <-time.After(5 * time.Second):
		t.Fatal("did not reconnect to N-1 hub")
	}
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for c.EpochStats().CurrentEpoch() != 0 {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("CurrentEpoch stayed stale (%d) after reconnecting to N-1 hub", c.EpochStats().CurrentEpoch())
		}
	}
	cancel()
	<-done
}

func TestEpochTrackerInFlightPGOverlapWithNextLocal(t *testing.T) {
	var tr EpochTracker
	tr.MarkSynced("m1", 5)

	entered := make(chan struct{})
	release := make(chan struct{})
	pgDone := make(chan int64, 1)
	go func() {
		ep, ok := tr.Allocate(t.Context(), "m1", time.Second, nil, nil,
			func(_ context.Context, _ string, floor int64) (int64, bool, error) {
				close(entered)
				<-release
				return floor + 1, true, nil // simulates PG advancing 5 -> 6 while in flight
			}, nil)
		if !ok {
			t.Error("expected ok=true")
		}
		pgDone <- ep
	}()
	<-entered

	// While PG AdvanceBusEpoch (which will return 6) is in flight, NextLocal must skip 6 and emit 7.
	localEp := tr.NextLocal("m1")
	close(release)
	pgEp := <-pgDone
	if pgEp != 6 || localEp != 7 {
		t.Fatalf("overlap produced pgEp=%d localEp=%d; want distinct 6 and 7", pgEp, localEp)
	}
	if pending := tr.PendingSync()["m1"]; pending != 7 {
		t.Fatalf("pending floor = %d, want 7 (must not be cleared by older PG epoch 6)", pending)
	}
}
