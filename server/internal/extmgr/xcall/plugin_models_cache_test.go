package xcall

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func newTestUnixModelClient(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "vmc-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "v.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}
	return &http.Client{Transport: &http.Transport{DialContext: dial}, Timeout: 5 * time.Second}
}

func TestPluginModelCacheSingleflightTTLNegativeAndInvalidation(t *testing.T) {
	var hits atomic.Int64
	var mode atomic.Int32 // 0 = ok v1, 1 = 500 err, 2 = ok v2
	gate := make(chan struct{})
	hitStarted := make(chan struct{})
	var hitOnce sync.Once
	var useGate atomic.Bool

	client := newTestUnixModelClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		if useGate.Load() {
			hitOnce.Do(func() { close(hitStarted) })
			<-gate
		}
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusInternalServerError)
		case 2:
			_ = json.NewEncoder(w).Encode(assistantwire.VoiceModels{
				Default: "m2",
				Models:  []assistantwire.ModelChoice{{ID: "m2", Name: "Model 2"}},
			})
		default:
			_ = json.NewEncoder(w).Encode(assistantwire.VoiceModels{
				Default: "m1",
				Models:  []assistantwire.ModelChoice{{ID: "m1", Name: "Model 1"}},
			})
		}
	})

	var cache PluginModelCache
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cache.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	token1 := new(int)
	token2 := new(int)

	// Canceled context must not start a fetch or poison the cache.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cache.Get(canceledCtx, "voice", token1, client); err == nil {
		t.Fatal("expected error for canceled context")
	}
	if hits.Load() != 0 {
		t.Fatalf("canceled context triggered %d HTTP hits, want 0", hits.Load())
	}

	// Singleflight: 8 concurrent callers trigger only 1 HTTP request.
	useGate.Store(true)
	var wg sync.WaitGroup
	results := make([]assistantwire.VoiceModels, 8)
	errs := make([]error, 8)
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = cache.Get(context.Background(), "voice", token1, client)
		}(i)
	}
	select {
	case <-hitStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for singleflight HTTP request to start")
	}
	close(gate)
	wg.Wait()
	useGate.Store(false)

	if hits.Load() != 1 {
		t.Fatalf("singleflight HTTP hits = %d, want 1", hits.Load())
	}
	for i := range 8 {
		if errs[i] != nil || results[i].Default != "m1" || len(results[i].Models) != 1 {
			t.Fatalf("caller %d = %+v %v", i, results[i], errs[i])
		}
	}
	// Mutating returned slice must not corrupt cached copy.
	results[0].Models[0].ID = "corrupted"
	cached, err := cache.Get(context.Background(), "voice", token1, client)
	if err != nil || len(cached.Models) != 1 || cached.Models[0].ID != "m1" || hits.Load() != 1 {
		t.Fatalf("cache hit after mutation = %+v %v hits=%d", cached, err, hits.Load())
	}

	// Positive TTL expiry (30s) triggers re-fetch; negative error is cached for 5s only.
	mode.Store(1)
	advance(PluginModelsTTL + time.Second)
	if _, err := cache.Get(context.Background(), "voice", token1, client); err == nil {
		t.Fatal("expected error after server switched to 500")
	}
	if hits.Load() != 2 {
		t.Fatalf("hits after positive TTL expiry = %d, want 2", hits.Load())
	}
	advance(2 * time.Second)
	if _, err := cache.Get(context.Background(), "voice", token1, client); err == nil || hits.Load() != 2 {
		t.Fatalf("expected negative cache hit, err=%v hits=%d", err, hits.Load())
	}
	mode.Store(2)
	advance(PluginModelsErrTTL)
	recovered, err := cache.Get(context.Background(), "voice", token1, client)
	if err != nil || recovered.Default != "m2" || hits.Load() != 3 {
		t.Fatalf("recovery = %+v %v hits=%d", recovered, err, hits.Load())
	}

	// Explicit invalidation forces immediate refresh within TTL.
	mode.Store(0)
	cache.Invalidate("plugin.voice")
	refreshed, err := cache.Get(context.Background(), "voice", token1, client)
	if err != nil || refreshed.Default != "m1" || hits.Load() != 4 {
		t.Fatalf("after invalidation = %+v %v hits=%d", refreshed, err, hits.Load())
	}

	// Runtime token swap bypasses stale entry automatically.
	mode.Store(2)
	swapped, err := cache.Get(context.Background(), "voice", token2, client)
	if err != nil || swapped.Default != "m2" || hits.Load() != 5 {
		t.Fatalf("after runtime token swap = %+v %v hits=%d", swapped, err, hits.Load())
	}

	// Invalidation during an in-flight request prevents stale response from repopulating cache.
	gate2 := make(chan struct{})
	hit2Started := make(chan struct{})
	var hit2Once sync.Once
	mode.Store(0)
	cache.Invalidate("voice")
	client2 := newTestUnixModelClient(t, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		hit2Once.Do(func() { close(hit2Started) })
		<-gate2
		_ = json.NewEncoder(w).Encode(assistantwire.VoiceModels{Default: "stale"})
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = cache.Get(context.Background(), "voice", token2, client2)
	}()
	select {
	case <-hit2Started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight HTTP request to start")
	}
	cache.Invalidate("voice")
	close(gate2)
	<-done

	mode.Store(2)
	afterRace, err := cache.Get(context.Background(), "voice", token2, client)
	if err != nil || afterRace.Default != "m2" || hits.Load() != 7 {
		t.Fatalf("stale in-flight repopulated cache: %+v %v hits=%d", afterRace, err, hits.Load())
	}
}

func TestPluginModelCacheSupersededInflightAndChainOnUp(t *testing.T) {
	var cache PluginModelCache
	extObj := new(int)
	token1 := NewPluginRuntimeToken(extObj, 1)
	token2 := NewPluginRuntimeToken(extObj, 2)

	gate1 := make(chan struct{})
	fl1Started := make(chan struct{})
	var fl1Once sync.Once
	var hits1 atomic.Int64
	client1 := newTestUnixModelClient(t, func(w http.ResponseWriter, _ *http.Request) {
		hits1.Add(1)
		fl1Once.Do(func() { close(fl1Started) })
		<-gate1
		_ = json.NewEncoder(w).Encode(assistantwire.VoiceModels{
			Models:  []assistantwire.ModelChoice{{ID: "m-stale-gen1"}},
			Default: "m-stale-gen1",
		})
	})

	var hits2 atomic.Int64
	client2 := newTestUnixModelClient(t, func(w http.ResponseWriter, _ *http.Request) {
		hits2.Add(1)
		_ = json.NewEncoder(w).Encode(assistantwire.VoiceModels{
			Models:  []assistantwire.ModelChoice{{ID: "m-fresh-gen2"}},
			Default: "m-fresh-gen2",
		})
	})

	// Start fl1 with token1 and wait until its HTTP request is in flight.
	fl1Done := make(chan struct{})
	go func() {
		defer close(fl1Done)
		_, _ = cache.Get(context.Background(), "voice", token1, client1)
	}()
	select {
	case <-fl1Started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fl1 to start")
	}

	// Without calling Invalidate, process restarts (Gen 1 -> Gen 2): fl2 completes first.
	got2, err := cache.Get(context.Background(), "voice", token2, client2)
	if err != nil || got2.Default != "m-fresh-gen2" || hits2.Load() != 1 {
		t.Fatalf("fl2 result = %+v %v hits2=%d", got2, err, hits2.Load())
	}

	// Now let superseded fl1 finish; it must NOT overwrite token2's fresh cached entry.
	close(gate1)
	<-fl1Done

	cached, err := cache.Get(context.Background(), "voice", token2, client2)
	if err != nil || cached.Default != "m-fresh-gen2" || hits2.Load() != 1 {
		t.Fatalf("superseded fl1 overwrote token2 cache: %+v %v hits2=%d", cached, err, hits2.Load())
	}

	// ChainOnUp runs previous callback and invalidates the cached voice models.
	var prevCalled atomic.Bool
	onUp := cache.ChainOnUp(func() { prevCalled.Store(true) }, "voice")
	onUp()
	if !prevCalled.Load() {
		t.Fatal("ChainOnUp did not invoke previous callback")
	}
	afterUp, err := cache.Get(context.Background(), "voice", token2, client2)
	if err != nil || afterUp.Default != "m-fresh-gen2" || hits2.Load() != 2 {
		t.Fatalf("expected cache miss after ChainOnUp, got %+v %v hits2=%d", afterUp, err, hits2.Load())
	}
}

func TestPluginModelCacheSeededConcurrencyInterleavings(t *testing.T) {
	const (
		numSeeds = 64
		numSteps = 60
	)
	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15+1))

		var (
			mu         sync.Mutex
			now        = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
			extObj     = new(int)
			extEpoch   = uint64(1)
			procGen    = uint64(1)
			backendVer = uint64(1)
			failMode   = false
		)
		cache := PluginModelCache{
			now: func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			},
		}

		type flight struct {
			reqGen   uint64
			reqEpoch uint64
			ver      uint64
			fail     bool
			release  chan struct{}
			released bool
		}
		var (
			flightsMu sync.Mutex
			flights   []*flight
			quiescing bool
		)

		// Per-generation clients so each request carries the exact (extEpoch, procGen) that initiated it.
		newGenClient := func(epoch, gen uint64) *http.Client {
			return &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					mu.Lock()
					ver := backendVer
					fail := failMode
					mu.Unlock()

					fl := &flight{
						reqEpoch: epoch,
						reqGen:   gen,
						ver:      ver,
						fail:     fail,
						release:  make(chan struct{}),
					}
					flightsMu.Lock()
					if quiescing {
						fl.released = true
						close(fl.release)
					}
					flights = append(flights, fl)
					flightsMu.Unlock()

					select {
					case <-fl.release:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
					if fl.fail {
						return &http.Response{
							StatusCode: http.StatusInternalServerError,
							Body:       http.NoBody,
							Header:     make(http.Header),
						}, nil
					}
					tag := fmt.Sprintf("e%d-g%d-v%d", fl.reqEpoch, fl.reqGen, fl.ver)
					payload, _ := json.Marshal(assistantwire.VoiceModels{
						Models:  []assistantwire.ModelChoice{{ID: tag}},
						Default: tag,
					})
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       newBytesReadCloser(payload),
						Header:     make(http.Header),
					}, nil
				}),
			}
		}

		var (
			wg         sync.WaitGroup
			errMu      sync.Mutex
			violations []string
		)
		recordViolation := func(msg string) {
			errMu.Lock()
			violations = append(violations, msg)
			errMu.Unlock()
		}

		spawnCallers := func(n int) {
			mu.Lock()
			curExt := extObj
			curEpoch := extEpoch
			curGen := procGen
			mu.Unlock()
			token := NewPluginRuntimeToken(curExt, curGen)
			client := newGenClient(curEpoch, curGen)
			wantPrefix := fmt.Sprintf("e%d-g%d-", curEpoch, curGen)
			for range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					got, err := cache.Get(context.Background(), "voice", token, client)
					if err != nil {
						return
					}
					// Generation fencing: a successful Get for (curEpoch, curGen) must never receive
					// a response fetched under a different extension pointer or process generation.
					if len(got.Default) < len(wantPrefix) || got.Default[:len(wantPrefix)] != wantPrefix {
						recordViolation(fmt.Sprintf("seed %d: cross-generation leak: got %q, want prefix %q", seed, got.Default, wantPrefix))
					}
				}()
			}
		}

		releaseOne := func() {
			flightsMu.Lock()
			var pending []*flight
			for _, fl := range flights {
				if !fl.released {
					pending = append(pending, fl)
				}
			}
			if len(pending) == 0 {
				flightsMu.Unlock()
				return
			}
			pick := pending[rng.IntN(len(pending))]
			pick.released = true
			flightsMu.Unlock()
			close(pick.release)
		}

		releaseAll := func() {
			flightsMu.Lock()
			quiescing = true
			var toClose []chan struct{}
			for _, fl := range flights {
				if !fl.released {
					fl.released = true
					toClose = append(toClose, fl.release)
				}
			}
			flightsMu.Unlock()
			for _, ch := range toClose {
				close(ch)
			}
		}

		for range numSteps {
			switch rng.IntN(10) {
			case 0, 1, 2: // singleflight coalescing burst (1..3 callers)
				spawnCallers(1 + rng.IntN(3))
			case 3, 4: // release one in-flight request (possibly stale/superseded)
				releaseOne()
			case 5: // in-place crash/restart generation bump
				mu.Lock()
				procGen++
				backendVer++
				mu.Unlock()
			case 6: // extension instance reload (new extObj pointer)
				mu.Lock()
				extObj = new(int)
				extEpoch++
				procGen = 1
				backendVer++
				mu.Unlock()
			case 7: // per-ID Invalidate or InvalidateAll
				mu.Lock()
				backendVer++
				mu.Unlock()
				if rng.IntN(2) == 0 {
					cache.Invalidate("voice")
				} else {
					cache.Invalidate()
				}
			case 8: // toggle transient 500 error mode
				mu.Lock()
				failMode = !failMode
				mu.Unlock()
			case 9: // advance synthetic clock across error or positive TTL
				mu.Lock()
				if rng.IntN(2) == 0 {
					now = now.Add(PluginModelsErrTTL + time.Second)
				} else {
					now = now.Add(PluginModelsTTL + time.Second)
				}
				mu.Unlock()
			}
		}

		// Quiesce all in-flight probes and assert zero hung waiters.
		releaseAll()
		allDone := make(chan struct{})
		go func() {
			wg.Wait()
			close(allDone)
		}()
		select {
		case <-allDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("seed %d: hung waiter(s) after releasing all flights", seed)
		}

		// Post-invalidation freshness invariant: invalidate + bump version + disable errors,
		// then verify a fresh Get returns the new version (no stale cached value lingers).
		mu.Lock()
		failMode = false
		backendVer++
		finalVer := backendVer
		finalExt := extObj
		finalEpoch := extEpoch
		finalGen := procGen
		mu.Unlock()
		cache.Invalidate("voice")

		// Auto-releasing client for post-quiescence verification.
		autoClient := &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				tag := fmt.Sprintf("e%d-g%d-v%d", finalEpoch, finalGen, finalVer)
				payload, _ := json.Marshal(assistantwire.VoiceModels{
					Models:  []assistantwire.ModelChoice{{ID: tag}},
					Default: tag,
				})
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       newBytesReadCloser(payload),
					Header:     make(http.Header),
				}, nil
			}),
		}
		got, err := cache.Get(context.Background(), "voice", NewPluginRuntimeToken(finalExt, finalGen), autoClient)
		wantTag := fmt.Sprintf("e%d-g%d-v%d", finalEpoch, finalGen, finalVer)
		if err != nil || got.Default != wantTag {
			t.Fatalf("seed %d: post-invalidation Get = %+v %v, want %q", seed, got, err, wantTag)
		}
		if len(violations) > 0 {
			t.Fatalf("seed %d violations: %v", seed, violations)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type bytesReadCloser struct {
	data []byte
	off  int
}

func newBytesReadCloser(b []byte) *bytesReadCloser { return &bytesReadCloser{data: b} }

func (b *bytesReadCloser) Read(p []byte) (int, error) {
	if b.off >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.off:])
	b.off += n
	return n, nil
}

func (b *bytesReadCloser) Close() error { return nil }

type voiceCacheSMFlight struct {
	id       uint64
	token    PluginRuntimeToken
	epoch    uint64
	procGen  uint64
	ver      uint64
	fail     bool
	cacheGen uint64
	started  chan struct{}
	release  chan struct{}
	released bool
	done     chan struct{}
}

type voiceCacheModelEntry struct {
	token     PluginRuntimeToken
	tag       string
	isErr     bool
	expiresAt time.Time
}

type voiceCacheStateMachine struct {
	cache      PluginModelCache
	mu         sync.Mutex
	now        time.Time
	extObj     *int
	extEpoch   uint64
	procGen    uint64
	backendVer uint64
	failMode   bool
	invGen     uint64

	modelEntry   *voiceCacheModelEntry
	nextFlightID uint64
	activeFlight *voiceCacheSMFlight

	waitersLeft int
	waitersIn   chan struct{}

	flightsMu sync.Mutex
	flights   []*voiceCacheSMFlight
	quiescing bool
	wg        sync.WaitGroup

	errMu      sync.Mutex
	violations []string
}

func newVoiceCacheStateMachine() *voiceCacheStateMachine {
	sm := &voiceCacheStateMachine{
		now:        time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC),
		extObj:     new(int),
		extEpoch:   1,
		procGen:    1,
		backendVer: 1,
	}
	sm.cache = PluginModelCache{
		now: func() time.Time {
			sm.mu.Lock()
			defer sm.mu.Unlock()
			if sm.waitersLeft > 0 {
				sm.waitersLeft--
				if sm.waitersLeft == 0 && sm.waitersIn != nil {
					close(sm.waitersIn)
					sm.waitersIn = nil
				}
			}
			return sm.now
		},
	}
	return sm
}

func (sm *voiceCacheStateMachine) curTokenLocked() PluginRuntimeToken {
	return NewPluginRuntimeToken(sm.extObj, sm.procGen)
}

func (sm *voiceCacheStateMachine) GetSync(rt *rapid.T) {
	sm.mu.Lock()
	tok := sm.curTokenLocked()
	epoch, gen, ver, fail, now := sm.extEpoch, sm.procGen, sm.backendVer, sm.failMode, sm.now
	expectedHit := sm.modelEntry != nil && sm.modelEntry.token == tok && now.Before(sm.modelEntry.expiresAt)
	var expectedEntry voiceCacheModelEntry
	if expectedHit {
		expectedEntry = *sm.modelEntry
	}
	coalesced := sm.activeFlight != nil && sm.activeFlight.token == tok
	sm.mu.Unlock()
	if coalesced {
		return
	}

	var hits atomic.Int64
	wantTag := fmt.Sprintf("e%d-g%d-v%d", epoch, gen, ver)
	client := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			hits.Add(1)
			if fail {
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       http.NoBody,
					Header:     make(http.Header),
				}, nil
			}
			payload, _ := json.Marshal(assistantwire.VoiceModels{
				Models:  []assistantwire.ModelChoice{{ID: wantTag}},
				Default: wantTag,
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       newBytesReadCloser(payload),
				Header:     make(http.Header),
			}, nil
		}),
	}

	got, err := sm.cache.Get(context.Background(), "voice", tok, client)
	if expectedHit {
		if hits.Load() != 0 {
			rt.Fatalf("expected cache hit (0 HTTP calls), got %d hits", hits.Load())
		}
		if expectedEntry.isErr {
			if err == nil {
				rt.Fatalf("expected negative cache hit error, got %+v", got)
			}
		} else if err != nil || got.Default != expectedEntry.tag {
			rt.Fatalf("cached Get = (%+v, %v), want tag %q", got, err, expectedEntry.tag)
		}
		return
	}

	if hits.Load() != 1 {
		rt.Fatalf("expected cache miss (1 HTTP call), got %d hits", hits.Load())
	}
	ttl := PluginModelsTTL
	if fail {
		if err == nil {
			rt.Fatalf("expected 500 error, got %+v", got)
		}
		ttl = PluginModelsErrTTL
	} else if err != nil || got.Default != wantTag {
		rt.Fatalf("fresh Get = (%+v, %v), want %q", got, err, wantTag)
	}
	sm.mu.Lock()
	// Sync miss superseded any prior activeFlight in c.inflight["voice"] and cleared it on finish.
	sm.activeFlight = nil
	sm.modelEntry = &voiceCacheModelEntry{
		token:     tok,
		tag:       wantTag,
		isErr:     fail,
		expiresAt: sm.now.Add(ttl),
	}
	sm.mu.Unlock()
}

func (sm *voiceCacheStateMachine) StartBlockedFlight(rt *rapid.T) {
	sm.mu.Lock()
	tok := sm.curTokenLocked()
	epoch, gen, ver, fail, now, invGen := sm.extEpoch, sm.procGen, sm.backendVer, sm.failMode, sm.now, sm.invGen
	cachedHit := sm.modelEntry != nil && sm.modelEntry.token == tok && now.Before(sm.modelEntry.expiresAt)
	alreadyActive := sm.activeFlight != nil && sm.activeFlight.token == tok
	if cachedHit || alreadyActive {
		sm.mu.Unlock()
		return
	}
	sm.nextFlightID++
	flID := sm.nextFlightID
	fl := &voiceCacheSMFlight{
		id:       flID,
		token:    tok,
		epoch:    epoch,
		procGen:  gen,
		ver:      ver,
		fail:     fail,
		cacheGen: invGen,
		started:  make(chan struct{}),
		release:  make(chan struct{}),
		done:     make(chan struct{}),
	}
	sm.activeFlight = fl
	sm.mu.Unlock()

	callers := rapid.IntRange(1, 3).Draw(rt, "callers")
	var startOnce sync.Once
	var hits atomic.Int64
	tag := fmt.Sprintf("e%d-g%d-v%d", epoch, gen, ver)
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			startOnce.Do(func() { close(fl.started) })
			select {
			case <-fl.release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			if fl.fail {
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       http.NoBody,
					Header:     make(http.Header),
				}, nil
			}
			payload, _ := json.Marshal(assistantwire.VoiceModels{
				Models:  []assistantwire.ModelChoice{{ID: tag}},
				Default: tag,
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       newBytesReadCloser(payload),
				Header:     make(http.Header),
			}, nil
		}),
	}

	sm.flightsMu.Lock()
	if sm.quiescing {
		fl.released = true
		close(fl.release)
	}
	sm.flights = append(sm.flights, fl)
	sm.flightsMu.Unlock()

	var localWG sync.WaitGroup
	wantPrefix := fmt.Sprintf("e%d-g%d-", epoch, gen)
	spawnOne := func() {
		sm.wg.Add(1)
		localWG.Add(1)
		go func() {
			defer sm.wg.Done()
			defer localWG.Done()
			got, err := sm.cache.Get(context.Background(), "voice", tok, client)
			if err != nil {
				return
			}
			if len(got.Default) < len(wantPrefix) || got.Default[:len(wantPrefix)] != wantPrefix {
				sm.errMu.Lock()
				sm.violations = append(sm.violations, fmt.Sprintf("cross-gen leak: got %q want prefix %q", got.Default, wantPrefix))
				sm.errMu.Unlock()
			}
		}()
	}

	// Launch the leader first and wait until its HTTP request is active in cache.inflight.
	spawnOne()
	select {
	case <-fl.started:
	case <-time.After(500 * time.Millisecond):
		rt.Fatal("timed out waiting for blocked flight HTTP start")
	}

	// Deterministically join every coalesced waiter onto fl before returning so a subsequent
	// Invalidate/BumpGen action cannot race ahead of an unscheduled waiter goroutine.
	if waiters := callers - 1; waiters > 0 {
		waitersIn := make(chan struct{})
		sm.mu.Lock()
		sm.waitersLeft = waiters
		sm.waitersIn = waitersIn
		sm.mu.Unlock()
		for range waiters {
			spawnOne()
		}
		select {
		case <-waitersIn:
		case <-time.After(500 * time.Millisecond):
			rt.Fatal("timed out waiting for coalesced waiters to join flight")
		}
		// cache.now() runs under cache.mu right before reading cache.inflight[extID];
		// cycling cache.mu guarantees the final waiter has read fl and exited the lock.
		sm.cache.mu.Lock()
		sm.cache.mu.Unlock()
	}

	go func() {
		localWG.Wait()
		close(fl.done)
	}()

	if hits.Load() != 1 {
		rt.Fatalf("singleflight coalesced %d callers into %d HTTP hits, want 1", callers, hits.Load())
	}
}

func (sm *voiceCacheStateMachine) CompleteFlight(rt *rapid.T) {
	sm.flightsMu.Lock()
	var pending []*voiceCacheSMFlight
	for _, fl := range sm.flights {
		if !fl.released {
			pending = append(pending, fl)
		}
	}
	if len(pending) == 0 {
		sm.flightsMu.Unlock()
		return
	}
	pick := pending[rapid.IntRange(0, len(pending)-1).Draw(rt, "flightIdx")]
	pick.released = true
	sm.flightsMu.Unlock()

	close(pick.release)
	select {
	case <-pick.done:
	case <-time.After(500 * time.Millisecond):
		rt.Fatal("timed out waiting for completed flight waiters")
	}

	sm.mu.Lock()
	if sm.activeFlight == pick && sm.invGen == pick.cacheGen {
		sm.activeFlight = nil
		ttl := PluginModelsTTL
		if pick.fail {
			ttl = PluginModelsErrTTL
		}
		sm.modelEntry = &voiceCacheModelEntry{
			token:     pick.token,
			tag:       fmt.Sprintf("e%d-g%d-v%d", pick.epoch, pick.procGen, pick.ver),
			isErr:     pick.fail,
			expiresAt: sm.now.Add(ttl),
		}
	}
	sm.mu.Unlock()
}

func (sm *voiceCacheStateMachine) BumpGen(_ *rapid.T) {
	sm.mu.Lock()
	sm.procGen++
	sm.backendVer++
	sm.mu.Unlock()
}

func (sm *voiceCacheStateMachine) ReloadExt(_ *rapid.T) {
	sm.mu.Lock()
	sm.extObj = new(int)
	sm.extEpoch++
	sm.procGen = 1
	sm.backendVer++
	sm.mu.Unlock()
}

func (sm *voiceCacheStateMachine) Invalidate(rt *rapid.T) {
	sm.mu.Lock()
	sm.invGen++
	sm.backendVer++
	sm.modelEntry = nil
	sm.activeFlight = nil
	sm.mu.Unlock()
	if rapid.Bool().Draw(rt, "withPrefix") {
		sm.cache.Invalidate("plugin.voice")
	} else {
		sm.cache.Invalidate("voice")
	}
}

func (sm *voiceCacheStateMachine) InvalidateAll(_ *rapid.T) {
	sm.mu.Lock()
	sm.invGen++
	sm.backendVer++
	sm.modelEntry = nil
	sm.activeFlight = nil
	sm.mu.Unlock()
	sm.cache.Invalidate()
}

func (sm *voiceCacheStateMachine) ToggleFail(_ *rapid.T) {
	sm.mu.Lock()
	sm.failMode = !sm.failMode
	sm.mu.Unlock()
}

func (sm *voiceCacheStateMachine) AdvanceClock(rt *rapid.T) {
	delta := rapid.SampledFrom([]time.Duration{
		time.Second,
		PluginModelsErrTTL + time.Second,
		PluginModelsTTL + time.Second,
	}).Draw(rt, "delta")
	sm.mu.Lock()
	sm.now = sm.now.Add(delta)
	sm.mu.Unlock()
}

func (sm *voiceCacheStateMachine) Check(rt *rapid.T) {
	sm.errMu.Lock()
	defer sm.errMu.Unlock()
	if len(sm.violations) > 0 {
		rt.Fatalf("state machine invariant violation: %v", sm.violations)
	}
}

func (sm *voiceCacheStateMachine) quiesce(t *rapid.T) {
	sm.flightsMu.Lock()
	sm.quiescing = true
	var toClose []chan struct{}
	for _, fl := range sm.flights {
		if !fl.released {
			fl.released = true
			toClose = append(toClose, fl.release)
		}
	}
	sm.flightsMu.Unlock()
	for _, ch := range toClose {
		close(ch)
	}
	done := make(chan struct{})
	go func() {
		sm.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("hung waiter(s) during state machine quiesce")
	}
}

func TestPluginModelCacheRapidStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sm := newVoiceCacheStateMachine()
		defer func() {
			sm.quiesce(rt)
			sm.Check(rt)
		}()
		rt.Repeat(rapid.StateMachineActions(sm))
	})
}

func TestPluginModelCacheRapidRegressionWitness(t *testing.T) {
	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	)
	cache := PluginModelCache{
		now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	}
	ext := new(int)
	tok1 := NewPluginRuntimeToken(ext, 1)
	tok2 := NewPluginRuntimeToken(ext, 2)

	var errHits atomic.Int64
	errClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			errHits.Add(1)
			return &http.Response{StatusCode: http.StatusInternalServerError, Body: http.NoBody, Header: make(http.Header)}, nil
		}),
	}
	if _, err := cache.Get(context.Background(), "voice", tok1, errClient); err == nil {
		t.Fatal("expected initial 500 error")
	}
	clockMu.Lock()
	now = now.Add(2 * time.Second)
	clockMu.Unlock()
	if _, err := cache.Get(context.Background(), "voice", tok1, errClient); err == nil || errHits.Load() != 1 {
		t.Fatalf("expected negative cache hit (hits=%d)", errHits.Load())
	}

	staleStarted := make(chan struct{})
	staleRelease := make(chan struct{})
	staleClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			close(staleStarted)
			<-staleRelease
			raw, _ := json.Marshal(assistantwire.VoiceModels{Default: "stale-gen2"})
			return &http.Response{StatusCode: http.StatusOK, Body: newBytesReadCloser(raw), Header: make(http.Header)}, nil
		}),
	}
	staleDone := make(chan struct{})
	go func() {
		defer close(staleDone)
		_, _ = cache.Get(context.Background(), "voice", tok2, staleClient)
	}()
	<-staleStarted

	cache.Invalidate("voice")
	var freshHits atomic.Int64
	freshClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			freshHits.Add(1)
			raw, _ := json.Marshal(assistantwire.VoiceModels{Default: "fresh-v3"})
			return &http.Response{StatusCode: http.StatusOK, Body: newBytesReadCloser(raw), Header: make(http.Header)}, nil
		}),
	}
	if got, err := cache.Get(context.Background(), "voice", tok2, freshClient); err != nil || got.Default != "fresh-v3" {
		t.Fatalf("fresh v3 = (%+v, %v)", got, err)
	}
	close(staleRelease)
	<-staleDone
	if got, err := cache.Get(context.Background(), "voice", tok2, freshClient); err != nil || got.Default != "fresh-v3" || freshHits.Load() != 1 {
		t.Fatalf("stale completion corrupted fresh-v3 cache: (%+v, %v, hits=%d)", got, err, freshHits.Load())
	}
}
