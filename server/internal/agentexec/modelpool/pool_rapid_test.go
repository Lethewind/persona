package modelpool

import (
	"sync"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

// fakeWorker is a deterministic Worker port double.
type fakeWorker struct {
	key          WarmKey
	alive        bool
	requests     int
	cmds         []string
	destroyCount atomic.Int32
}

func newFakeWorker(key WarmKey) *fakeWorker {
	return &fakeWorker{key: key, alive: true}
}

func (w *fakeWorker) WarmKey() WarmKey                  { return w.key }
func (w *fakeWorker) Alive() bool                       { return w.alive }
func (w *fakeWorker) Requests() int                     { return w.requests }
func (w *fakeWorker) AddRequest()                       { w.requests++ }
func (w *fakeWorker) SnapshotDynamicCommands() []string { return w.cmds }
func (w *fakeWorker) Destroy() {
	w.alive = false
	w.destroyCount.Add(1)
}

func rpKey(launcher string) WarmKey {
	return NewWarmKey(NewProcKey(launcher, [32]byte{}), "", [32]byte{}, "", "")
}

// startOrReuse drives acquire + worker registration exactly like the node caller.
func startOrReuse(t *testing.T, p *Pool, key WarmKey) (*fakeWorker, Worker, bool) {
	t.Helper()
	reused, victim, acquired := p.Acquire(key, "hello")
	if !acquired {
		return nil, victim, false
	}
	if victim != nil {
		victim.Destroy()
	}
	if w, ok := reused.(*fakeWorker); ok && w != nil {
		return w, nil, true
	}
	w := newFakeWorker(key)
	if !p.SetActive(key.Proc(), w) {
		t.Fatal("SetActive rejected after acquire")
	}
	return w, nil, true
}

// TestRapidPoolSelectionLRU fills a generated-capacity pool, touches keys in a generated order, and proves the next
// new key evicts exactly the least-recently-released worker.
func TestRapidPoolSelectionLRU(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxWorkers := rapid.IntRange(1, 4).Draw(rt, "maxWorkers")
		p := NewPool(WithMaxWorkers(maxWorkers))
		defer p.Close()

		keys := make([]WarmKey, maxWorkers)
		workers := make(map[string]*fakeWorker, maxWorkers)
		lastTouch := make(map[string]int, maxWorkers)
		tick := 0

		// Fill every slot once, in order. Release bumps the pool generation, so release order is recency order.
		for i := range maxWorkers {
			key := rpKey("k" + string(rune('a'+i)))
			keys[i] = key
			w, _, ok := startOrReuse(t, p, key)
			if !ok {
				t.Fatal("initial fill acquire rejected")
			}
			workers[key.Proc().LauncherKey()] = w
			p.Release(key.Proc(), w, true, false)
			tick++
			lastTouch[key.Proc().LauncherKey()] = tick
		}

		// Touch a generated sequence of existing keys (some repeated), updating recency.
		touches := rapid.IntRange(0, maxWorkers*2).Draw(rt, "touches")
		for range touches {
			idx := rapid.IntRange(0, maxWorkers-1).Draw(rt, "idx")
			key := keys[idx]
			w, _, ok := startOrReuse(t, p, key)
			if !ok {
				t.Fatal("touch acquire rejected")
			}
			p.Release(key.Proc(), w, true, false)
			tick++
			lastTouch[key.Proc().LauncherKey()] = tick
		}

		// Independent expectation: the smallest touch tick is the LRU victim.
		wantVictim := ""
		wantTick := int(^uint(0) >> 1)
		for launcher, tk := range lastTouch {
			if tk < wantTick {
				wantTick, wantVictim = tk, launcher
			}
		}

		fresh := rpKey("fresh")
		_, victim, acquired := p.Acquire(fresh, "hello")
		if !acquired {
			t.Fatal("new key on all-idle full pool must evict and acquire")
		}
		vw := victim.(*fakeWorker)
		if got := vw.WarmKey().Proc().LauncherKey(); got != wantVictim {
			t.Fatalf("LRU victim = %q, want %q", got, wantVictim)
		}
		if p.SlotCount() != maxWorkers {
			t.Fatalf("slot count after eviction = %d, want %d", p.SlotCount(), maxWorkers)
		}
	})
}

// TestRapidPoolBusyRejection proves a busy key is never double-served and a full all-busy pool goes cold.
func TestRapidPoolBusyRejection(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxWorkers := rapid.IntRange(1, 3).Draw(rt, "maxWorkers")
		p := NewPool(WithMaxWorkers(maxWorkers))
		defer p.Close()

		keys := []WarmKey{rpKey("a"), rpKey("b"), rpKey("c"), rpKey("d")}
		var held []*fakeWorker
		for i := 0; i < maxWorkers; i++ {
			w, _, ok := startOrReuse(t, p, keys[i])
			if !ok {
				t.Fatal("fill acquire rejected")
			}
			held = append(held, w) // left busy
		}
		if _, _, acquired := p.Acquire(keys[maxWorkers], "hello"); acquired {
			t.Fatal("full all-busy pool must reject a new key")
		}
		if _, _, acquired := p.Acquire(keys[0], "hello"); acquired {
			t.Fatal("busy key must reject a second request")
		}
		// Free the first slot; the key can be acquired again.
		p.Release(keys[0].Proc(), held[0], false, false)
		if _, _, acquired := p.Acquire(keys[0], "hello"); !acquired {
			t.Fatal("acquire after release must succeed")
		}
	})
}

// TestRapidPoolRotation verifies the request-count cap rotates (destroys and drops) a worker exactly at maxRequests.
func TestRapidPoolRotation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxReq := rapid.IntRange(1, 6).Draw(rt, "maxRequests")
		p := NewPool(WithMaxRequests(maxReq))
		defer p.Close()
		key := rpKey("rot")

		var w *fakeWorker
		for i := 1; i <= maxReq; i++ {
			rw, _, ok := startOrReuse(t, p, key)
			if !ok {
				t.Fatal("acquire rejected")
			}
			w = rw
			p.Release(key.Proc(), w, true, true)
			if i < maxReq && w.destroyCount.Load() != 0 {
				t.Fatalf("worker rotated early at request %d/%d", i, maxReq)
			}
		}
		if w.destroyCount.Load() != 1 {
			t.Fatalf("worker destroyed %d times after cap, want 1", w.destroyCount.Load())
		}
		if p.SlotCount() != 0 {
			t.Fatal("rotated slot must be dropped")
		}
	})
}

// TestRapidPoolGenerationGuard exercises the generation check directly: a stale generation never evicts, the
// current one does. No timers or sleeps are involved.
func TestRapidPoolGenerationGuard(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := NewPool()
		defer p.Close()
		key := rpKey("gen")
		w, _, ok := startOrReuse(t, p, key)
		if !ok {
			t.Fatal("acquire failed")
		}
		p.Release(key.Proc(), w, true, true) // arms the timer with the current generation

		p.Lock()
		gen := p.slots[key.Proc()].idleGen
		p.Unlock()
		if gen == 0 {
			t.Fatal("expected a nonzero idle generation")
		}
		p.EvictIfIdle(key.Proc(), gen-1) // stale
		if w.destroyCount.Load() != 0 {
			t.Fatal("stale generation evicted the worker")
		}
		p.EvictIfIdle(key.Proc(), gen) // current
		if w.destroyCount.Load() != 1 {
			t.Fatal("current generation did not evict the worker")
		}
		if p.SlotCount() != 0 {
			t.Fatal("evicted slot must be removed")
		}
	})
}

// TestRapidPoolConcurrentRelease hammers acquire/release under -race and asserts the slot cap always holds.
func TestRapidPoolConcurrentRelease(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		goroutines := rapid.IntRange(1, 8).Draw(rt, "goroutines")
		iterations := rapid.IntRange(1, 40).Draw(rt, "iterations")
		p := NewPool(WithMaxWorkers(3))
		defer p.Close()
		keys := []WarmKey{rpKey("k0"), rpKey("k1"), rpKey("k2"), rpKey("k3")}

		var wg sync.WaitGroup
		for g := 0; g < goroutines; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for i := 0; i < iterations; i++ {
					key := keys[(g+i)%len(keys)]
					reused, victim, acquired := p.Acquire(key, "hello")
					if victim != nil {
						victim.Destroy()
					}
					if !acquired {
						continue
					}
					w, ok := reused.(*fakeWorker)
					if !ok || w == nil {
						w = newFakeWorker(key)
						p.SetActive(key.Proc(), w)
					}
					p.Release(key.Proc(), w, i%3 != 0, true)
					if p.SlotCount() > 3 {
						t.Errorf("slot cap violated: %d", p.SlotCount())
						return
					}
				}
			}(g)
		}
		wg.Wait()
	})
}

// TestRapidSlashMatching generates prompt/command pairs and checks the stage-1 boundary matcher never matches a
// command inside a larger token.
func TestRapidSlashMatching(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cmd := rapid.SampledFrom([]string{"plan", "grill-me", "learn"}).Draw(rt, "cmd")
		prefix := rapid.SampledFrom([]string{"/", "  /", "\t/"}).Draw(rt, "prefix")
		suffix := rapid.SampledFrom([]string{"", " ", "\t", " arg", "\n", "x"}).Draw(rt, "suffix")
		prompt := prefix + cmd + suffix
		cmds := map[string]struct{}{cmd: {}}
		want := suffix == "" || suffix[0] == ' ' || suffix[0] == '\t' || suffix[0] == '\n'
		if got := PromptMatchesSlashCommand(prompt, cmds); got != want {
			t.Fatalf("PromptMatchesSlashCommand(%q) = %v, want %v", prompt, got, want)
		}
	})
}
