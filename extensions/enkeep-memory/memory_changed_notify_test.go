package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
)

func memoryNotifyTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func newCoalescingMemoryNotifier(t *testing.T, sender memoryChangedSendFunc) *memoryChangedNotifier {
	t.Helper()
	n := &memoryChangedNotifier{debounce: time.Hour, maxWait: time.Hour}
	n.setSender(sender)
	t.Cleanup(n.close)
	return n
}

func TestMemoryChangedParamsWireFormat(t *testing.T) {
	params := memoryChangedParams{
		Contribution:   memorySourceID,
		DataGeneration: 42,
		Reason:         "mark_wrong",
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	const want = `{"contribution":"memory","data_generation":42,"reason":"mark_wrong"}`
	if got := string(raw); got != want {
		t.Fatalf("payload = %s, want %s", got, want)
	}

	empty, err := json.Marshal(memoryChangedParams{})
	if err != nil {
		t.Fatalf("marshal empty params: %v", err)
	}
	if got := string(empty); got != `{}` {
		t.Fatalf("empty payload = %s, want {}", got)
	}
}

func TestMemoryChangedContributionDeclared(t *testing.T) {
	if memorySourceID != "memory" {
		t.Fatalf("memorySourceID = %q, want memory", memorySourceID)
	}
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest struct {
		Contributes struct {
			MemorySources []struct {
				ID string `json:"id"`
			} `json:"memory_sources"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	for _, src := range manifest.Contributes.MemorySources {
		if src.ID == memorySourceID {
			return
		}
	}
	t.Fatalf("manifest does not declare memory_sources id %q", memorySourceID)
}

func TestMemoryChangedGenerationMonotonic(t *testing.T) {
	var got []memoryChangedParams
	n := newCoalescingMemoryNotifier(t, func(p memoryChangedParams) error {
		got = append(got, p)
		return nil
	})
	ctx := memoryNotifyTestContext(t)

	for want := uint64(1); want <= 12; want++ {
		n.notify(nil, "delta")
		if !n.flush(ctx) {
			t.Fatalf("flush timed out at generation %d", want)
		}
	}
	if len(got) != 12 {
		t.Fatalf("sent %d events, want 12", len(got))
	}
	for i, p := range got {
		want := uint64(i + 1)
		if p.DataGeneration != want {
			t.Fatalf("event %d generation = %d, want %d", i, p.DataGeneration, want)
		}
		if p.Contribution != "memory" {
			t.Fatalf("event %d contribution = %q", i, p.Contribution)
		}
		if p.Reason != "delta" {
			t.Fatalf("event %d reason = %q, want delta", i, p.Reason)
		}
	}
}

func TestMemoryChangedCoalescesBurstToLatestGeneration(t *testing.T) {
	var calls atomic.Int32
	var last memoryChangedParams
	n := newCoalescingMemoryNotifier(t, func(p memoryChangedParams) error {
		calls.Add(1)
		last = p
		return nil
	})
	ctx := memoryNotifyTestContext(t)

	const changes = 25
	for i := 0; i < changes; i++ {
		n.notify(nil, "rule_update")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("sender called %d times before debounce elapsed", got)
	}
	if got := n.generation.Load(); got != changes {
		t.Fatalf("generation = %d, want %d", got, changes)
	}
	if !n.flush(ctx) {
		t.Fatal("flush timed out")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("sender called %d times for one burst, want 1", got)
	}
	if last.DataGeneration != changes {
		t.Fatalf("sent generation = %d, want latest %d", last.DataGeneration, changes)
	}
	if last.Reason != "rule_update" {
		t.Fatalf("sent reason = %q, want rule_update", last.Reason)
	}
}

func TestMemoryChangedConcurrentNotify(t *testing.T) {
	var calls atomic.Int32
	var lastGen atomic.Uint64
	n := newCoalescingMemoryNotifier(t, func(p memoryChangedParams) error {
		calls.Add(1)
		lastGen.Store(p.DataGeneration)
		return nil
	})

	const goroutines = 12
	const each = 50
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				n.notify(nil, "delta")
			}
		}()
	}
	wg.Wait()

	const total = goroutines * each
	if got := n.generation.Load(); got != total {
		t.Fatalf("generation = %d, want %d", got, total)
	}
	ctx := memoryNotifyTestContext(t)
	if !n.flush(ctx) {
		t.Fatal("flush timed out")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("sender called %d times, want one coalesced send", got)
	}
	if got := lastGen.Load(); got != total {
		t.Fatalf("sent generation = %d, want %d", got, total)
	}
}

func TestMemoryChangedFailureDoesNotBlockOrSkipLaterEvents(t *testing.T) {
	attempts := 0
	var reasons []string
	n := newCoalescingMemoryNotifier(t, func(p memoryChangedParams) error {
		attempts++
		reasons = append(reasons, p.Reason)
		if attempts == 1 {
			return errors.New("synthetic unavailable hub")
		}
		return nil
	})
	ctx := memoryNotifyTestContext(t)

	done := make(chan struct{})
	go func() {
		n.notify(nil, "mark_wrong")
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("notify blocked the caller")
	}
	if !n.flush(ctx) {
		t.Fatal("first flush timed out")
	}

	n.notify(nil, "rule_update")
	if !n.flush(ctx) {
		t.Fatal("second flush timed out")
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if len(reasons) != 2 || reasons[0] != "mark_wrong" || reasons[1] != "rule_update" {
		t.Fatalf("reasons = %v", reasons)
	}
}

func TestMemoryChangedNilAndUninitializedHubDegrade(t *testing.T) {
	var nilApp *app
	nilApp.notifyMemoryChanged("delta") // must not panic

	var noHub app
	noHub.notifyMemoryChanged("delta")
	if got := noHub.memoryNotify.generation.Load(); got != 0 {
		t.Fatalf("nil hub consumed generation %d", got)
	}

	// ext.Hub{}.p is nil; the production wrapper recovers that panic.
	a := &app{hub: &ext.Hub{}}
	a.memoryNotify.debounce = time.Millisecond
	a.memoryNotify.enable(a.hub)
	a.notifyMemoryChanged("mark_wrong")
	ctx := memoryNotifyTestContext(t)
	if !a.memoryNotify.waitIdle(ctx) {
		t.Fatal("uninitialized hub notification did not finish")
	}
	a.memoryNotify.close()
}

func TestInvalidateMemoryCachesDropsLocalStateBeforeSend(t *testing.T) {
	a := &app{}
	a.memCache.gen = 41
	a.memCache.memValid = true
	a.memCache.ppValid = true
	a.memoryNotify.debounce = time.Hour

	var observedGen uint64
	var memValid, ppValid bool
	a.memoryNotify.setSender(func(p memoryChangedParams) error {
		observedGen = a.memCacheGeneration()
		a.memCacheMu.RLock()
		memValid = a.memCache.memValid
		ppValid = a.memCache.ppValid
		a.memCacheMu.RUnlock()
		if p.Reason != "mark_wrong" {
			t.Errorf("reason = %q, want mark_wrong", p.Reason)
		}
		if p.Contribution != "memory" {
			t.Errorf("contribution = %q, want memory", p.Contribution)
		}
		return nil
	})
	t.Cleanup(a.memoryNotify.close)

	a.invalidateMemoryCaches("mark_wrong")
	if got := a.memCacheGeneration(); got != 42 {
		t.Fatalf("local generation after invalidate = %d, want 42", got)
	}
	a.memCacheMu.RLock()
	memValidImmediately := a.memCache.memValid
	ppValidImmediately := a.memCache.ppValid
	a.memCacheMu.RUnlock()
	if memValidImmediately || ppValidImmediately {
		t.Fatalf("local caches still valid immediately after invalidate: mem=%t pp=%t", memValidImmediately, ppValidImmediately)
	}

	ctx := memoryNotifyTestContext(t)
	if !a.memoryNotify.flush(ctx) {
		t.Fatal("flush timed out")
	}
	if observedGen != 42 {
		t.Fatalf("sender observed local generation %d, want 42 (invalidation must precede notify)", observedGen)
	}
	if memValid || ppValid {
		t.Fatalf("sender observed stale valid caches: mem=%t pp=%t", memValid, ppValid)
	}
}

func TestInvalidateRulebookCacheNotifiesRuleUpdate(t *testing.T) {
	a := &app{}
	a.memoryNotify.debounce = time.Hour
	var got []memoryChangedParams
	a.memoryNotify.setSender(func(p memoryChangedParams) error {
		got = append(got, p)
		return nil
	})
	t.Cleanup(a.memoryNotify.close)

	a.invalidateRulebookCache("memory")
	ctx := memoryNotifyTestContext(t)
	if !a.memoryNotify.flush(ctx) {
		t.Fatal("flush timed out")
	}
	if len(got) != 1 {
		t.Fatalf("sent %d events, want 1", len(got))
	}
	if got[0].Reason != "rule_update" {
		t.Fatalf("reason = %q, want rule_update", got[0].Reason)
	}
}

func TestMemoryChangedReasonNormalization(t *testing.T) {
	cases := map[string]string{
		"":                      memoryChangedDefaultReason,
		"   ":                   memoryChangedDefaultReason,
		"mark_wrong":            "mark_wrong",
		"  rule_update  ":       "rule_update",
		strings.Repeat("x", 90): strings.Repeat("x", memoryChangedReasonMax),
		strings.Repeat("界", 90): strings.Repeat("界", memoryChangedReasonMax),
	}
	for input, want := range cases {
		if got := normalizeMemoryChangedReason(input); got != want {
			t.Errorf("normalize(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestMemoryChangedCloseCancelsPendingAndLaterNotify(t *testing.T) {
	var calls atomic.Int32
	n := newCoalescingMemoryNotifier(t, func(memoryChangedParams) error {
		calls.Add(1)
		return nil
	})
	ctx := memoryNotifyTestContext(t)

	n.notify(nil, "delta")
	n.close()
	if !n.waitIdle(ctx) {
		t.Fatal("notifier did not become idle after close")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("closed notifier sent %d pending events", got)
	}
	n.notify(nil, "delta")
	if got := n.generation.Load(); got != 1 {
		t.Fatalf("notify after close changed generation to %d", got)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("notify after close sent %d events", got)
	}
}

func waitMemoryNotifyCondition(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestMemoryChangedDisabledUntilEnable(t *testing.T) {
	var calls atomic.Int32
	n := &memoryChangedNotifier{debounce: time.Hour, maxWait: time.Hour}
	n.mu.Lock()
	n.sender = func(memoryChangedParams) error {
		calls.Add(1)
		return nil
	}
	n.mu.Unlock()
	t.Cleanup(n.close)

	n.notify(nil, "curate")
	if got := n.generation.Load(); got != 0 {
		t.Fatalf("disabled notifier consumed generation %d", got)
	}
	n.mu.Lock()
	pending := n.pendingSet
	n.mu.Unlock()
	if pending {
		t.Fatal("disabled notifier queued a cold-start event")
	}

	n.enable(nil)
	n.notify(nil, "curate")
	if got := n.generation.Load(); got != 1 {
		t.Fatalf("enabled generation = %d, want 1", got)
	}
	ctx := memoryNotifyTestContext(t)
	if !n.flush(ctx) {
		t.Fatal("flush timed out")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("enabled sender calls = %d, want 1", got)
	}
}

func TestInvalidateLocalMemoryCachesDoesNotNotify(t *testing.T) {
	a := &app{}
	a.memCache.gen = 7
	var calls atomic.Int32
	a.memoryNotify.setSender(func(memoryChangedParams) error {
		calls.Add(1)
		return nil
	})
	a.memoryNotify.debounce = time.Hour
	a.memoryNotify.maxWait = time.Hour
	t.Cleanup(a.memoryNotify.close)

	a.invalidateLocalMemoryCaches()
	if got := a.memCacheGeneration(); got != 8 {
		t.Fatalf("local generation = %d, want 8", got)
	}
	if got := a.memoryNotify.generation.Load(); got != 0 {
		t.Fatalf("local-only invalidation consumed generation %d", got)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("local-only invalidation sent %d events", got)
	}

	a.invalidateMemoryCaches("mark_wrong")
	ctx := memoryNotifyTestContext(t)
	if !a.memoryNotify.flush(ctx) {
		t.Fatal("flush timed out")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("committed invalidation sent %d events, want 1", got)
	}
}

func TestMemoryChangedFireRedeliversLatestWhileInflight(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	fireDone := make(chan struct{})

	var mu sync.Mutex
	var sent []uint64
	active, maxActive := 0, 0

	n := &memoryChangedNotifier{debounce: time.Hour, maxWait: time.Hour}
	n.setSender(func(p memoryChangedParams) error {
		mu.Lock()
		active++
		if active > maxActive {
			maxActive = active
		}
		sent = append(sent, p.DataGeneration)
		block := p.DataGeneration == 1
		mu.Unlock()
		if block {
			close(firstStarted)
			<-releaseFirst
		}
		mu.Lock()
		active--
		mu.Unlock()
		return nil
	})
	t.Cleanup(n.close)
	ctx := memoryNotifyTestContext(t)

	n.notify(nil, "mark_wrong")
	n.mu.Lock()
	firstSeq := n.timerSeq
	n.mu.Unlock()
	go func() {
		n.fire(firstSeq)
		close(fireDone)
	}()
	select {
	case <-firstStarted:
	case <-ctx.Done():
		t.Fatal("first send did not start")
	}

	const laterChanges = 8
	for i := 0; i < laterChanges; i++ {
		n.notify(nil, "delta")
	}
	n.mu.Lock()
	latestSeq := n.timerSeq
	n.mu.Unlock()
	redeliverReturned := make(chan struct{})
	go func() {
		n.fire(latestSeq)
		close(redeliverReturned)
	}()
	select {
	case <-redeliverReturned:
	case <-ctx.Done():
		t.Fatal("fire while another send was in flight did not return")
	}

	close(releaseFirst)
	select {
	case <-fireDone:
	case <-ctx.Done():
		t.Fatal("serial redelivery did not finish")
	}
	if !n.waitIdle(ctx) {
		t.Fatal("notifier did not become idle")
	}

	mu.Lock()
	got := append([]uint64(nil), sent...)
	peak := maxActive
	mu.Unlock()
	if peak != 1 {
		t.Fatalf("peak concurrent sends = %d, want 1", peak)
	}
	wantLast := uint64(1 + laterChanges)
	if len(got) != 2 || got[0] != 1 || got[1] != wantLast {
		t.Fatalf("sent generations = %v, want [1 %d]", got, wantLast)
	}
}

func TestMemoryChangedCloseWithInflightSend(t *testing.T) {
	t.Run("converges_after_release", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		fireDone := make(chan struct{})
		n := &memoryChangedNotifier{debounce: time.Hour, maxWait: time.Hour}
		n.setSender(func(memoryChangedParams) error {
			close(started)
			<-release
			return nil
		})
		t.Cleanup(n.close)

		n.notify(nil, "delta")
		n.mu.Lock()
		seq := n.timerSeq
		n.mu.Unlock()
		go func() {
			n.fire(seq)
			close(fireDone)
		}()
		<-started

		closeDone := make(chan struct{})
		go func() {
			n.close()
			close(closeDone)
		}()
		waitMemoryNotifyCondition(t, "close to mark the notifier closed", func() bool {
			n.mu.Lock()
			defer n.mu.Unlock()
			return n.closed
		})
		close(release)
		select {
		case <-closeDone:
		case <-time.After(time.Second):
			t.Fatal("close did not converge after the in-flight send returned")
		}
		select {
		case <-fireDone:
		case <-time.After(time.Second):
			t.Fatal("fire goroutine did not exit")
		}
	})

	t.Run("bounded_timeout_then_send_finishes", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		fireDone := make(chan struct{})
		n := &memoryChangedNotifier{debounce: time.Hour, maxWait: time.Hour}
		n.setSender(func(memoryChangedParams) error {
			close(started)
			<-release
			return nil
		})
		t.Cleanup(n.close)

		n.notify(nil, "delta")
		n.mu.Lock()
		seq := n.timerSeq
		n.mu.Unlock()
		go func() {
			n.fire(seq)
			close(fireDone)
		}()
		<-started

		closeDone := make(chan struct{})
		begin := time.Now()
		go func() {
			n.close()
			close(closeDone)
		}()
		select {
		case <-closeDone:
		case <-time.After(time.Second):
			t.Fatal("close blocked beyond its bounded wait")
		}
		if elapsed := time.Since(begin); elapsed > time.Second {
			t.Fatalf("close took %s, want a bounded wait", elapsed)
		}
		select {
		case <-fireDone:
			t.Fatal("fire exited while its sender was still blocked")
		default:
		}

		close(release)
		select {
		case <-fireDone:
		case <-time.After(time.Second):
			t.Fatal("fire goroutine did not exit after release")
		}
	})
}

func TestMemoryChangedMaxWaitCapsContinuousDebounce(t *testing.T) {
	var calls atomic.Int32
	n := &memoryChangedNotifier{debounce: time.Hour, maxWait: 20 * time.Millisecond}
	n.setSender(func(memoryChangedParams) error {
		calls.Add(1)
		return nil
	})
	t.Cleanup(n.close)

	n.notify(nil, "delta")
	n.notify(nil, "delta") // the pending event has already waited; maxWait caps this timer
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if !n.waitIdle(ctx) {
		t.Fatal("maxWait-capped notification was not delivered")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("sender calls = %d, want 1", got)
	}
}

func TestMemoryChangedExtServeEmitsWireFrame(t *testing.T) {
	var hub *ext.Hub
	initialized := make(chan struct{})
	prog := ext.Program{
		ID:       "enkeep-memory",
		Version:  "test",
		Manifest: manifest,
		Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
			hub = h
			close(initialized)
			return nil, nil
		},
	}
	host := exttest.Start(t, manifest, exttest.Serve(t, prog))
	select {
	case <-initialized:
	case <-time.After(2 * time.Second):
		t.Fatal("ext.Serve initialize did not complete")
	}

	n := &memoryChangedNotifier{debounce: time.Hour, maxWait: time.Hour}
	n.enable(hub)
	t.Cleanup(n.close)
	n.notify(hub, "mark_wrong")
	ctx := memoryNotifyTestContext(t)
	if !n.flush(ctx) {
		t.Fatal("flush timed out")
	}

	var event exttest.Event
	waitMemoryNotifyCondition(t, "memory.changed frame", func() bool {
		for _, ev := range host.Events() {
			if ev.Name == memoryChangedEventName {
				event = ev
				return true
			}
		}
		return false
	})
	var got memoryChangedParams
	if err := json.Unmarshal(event.Params, &got); err != nil {
		t.Fatalf("decode event params %s: %v", event.Params, err)
	}
	if got.Contribution != "memory" || got.DataGeneration != 1 || got.Reason != "mark_wrong" {
		t.Fatalf("unexpected wire params: %+v", got)
	}
}
