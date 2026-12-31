package records

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/db"
)

const (
	ResidentAge = 7 * 24 * time.Hour
	windowBatch = 128
	// Full lists retain all historical rows anyway. Amortize per-page stage
	// and brief reads without enlarging targeted reads or eviction sweeps.
	historyScanBatch = 512
	// A list header scan skips the cold detail ledger. Each batch still
	// expands the same legacy stage map, so group more IDs for that path.
	headerScanBatch = 2048
)

type WindowStore interface {
	TodoSessionHolders(context.Context, string, string) ([]string, error)
	VisitTodoSessionDirs(context.Context, []string, func(string, string, string, string)) error
	LatestClosedTodo(context.Context, string, string) (string, error)
	briefReader
	TodoReader
	ResidentTodoIDs(context.Context, time.Time) ([]string, error)
	TodoGroup(context.Context, string) ([]string, error)
	TodoHistoryPage(context.Context, string, []string, int) ([]string, error)
	ColdTodoCount(context.Context, []string) (int, error)
	VisitColdTodos(context.Context, time.Time, []string, func(string, int64, time.Time, time.Time, bool)) error
	TodoStagesByID(context.Context, []string, any) error
	PutTodoStage(context.Context, string, any, map[string]any) error
}

type windowState[T any] struct {
	store   WindowStore
	mu      *sync.RWMutex
	gen     *atomic.Uint64
	hot     map[string]*T
	load    func(context.Context, []string, bool) (map[string]*T, error)
	publish func(map[string]*T) bool
}

type coldHeaderVersioner interface {
	ColdHeaderVersion(context.Context, []string) (string, error)
}

type coldHeaderSnapshot[T any] struct {
	epoch   uint64
	coldVer string
	rows    map[string]*T
}

// Window keeps only the resident map and one sweep cursor. Readers borrow
// the sweep fence across a request, never the book lock across database I/O.
type Window[T any] struct {
	state atomic.Pointer[windowState[T]]
	sweep sync.Mutex
	// Pin calls can nest. Writers must use TryLock only, never Lock:
	// a queued writer would block the inner read lock behind its own caller.
	fence sync.RWMutex
	after string

	// coldCache retains immutable cold-header snapshots (indexed by db.TerminalHeaders)
	// revalidated directly via ColdHeaderVersion and residency epoch.
	coldEpoch  atomic.Uint64
	coldMu     sync.RWMutex
	coldCache  [2]*coldHeaderSnapshot[T]
	coldFlight singleflight.Group
}

func (w *Window[T]) Bind(st any, mu *sync.RWMutex, gen *atomic.Uint64, rows map[string]*T, load func(context.Context, []string, bool) (map[string]*T, error), publish func(map[string]*T) bool) {
	if store, ok := st.(WindowStore); ok {
		w.coldEpoch.Add(1)
		w.coldMu.Lock()
		w.coldCache = [2]*coldHeaderSnapshot[T]{}
		w.coldMu.Unlock()
		w.state.Store(&windowState[T]{store, mu, gen, rows, load, publish})
	}
}

func (w *Window[T]) Enabled() bool { return w.state.Load() != nil }

func (w *Window[T]) Pin() func() {
	w.fence.RLock()
	return w.fence.RUnlock
}

var errInventoryChanged = errors.New("task inventory changed during history read")

// Ensure restores the related rows as a unit. Never resurrect a task deleted
// during the read or replace a newer edit with an earlier snapshot.
func (w *Window[T]) Ensure(ctx context.Context, id string) error {
	s := w.state.Load()
	if s == nil || id == "" {
		return nil
	}
	for range 4 {
		s.mu.RLock()
		found, gen := s.hot[id] != nil, s.gen.Load()
		s.mu.RUnlock()
		if found {
			return nil
		}
		ids, err := s.store.TodoGroup(ctx, id)
		if err != nil || len(ids) == 0 {
			return err
		}
		rows, err := s.load(ctx, ids, false)
		if err != nil {
			return err
		}
		s.mu.Lock()
		if s.hot[id] != nil {
			s.mu.Unlock()
			return nil
		}
		if gen == s.gen.Load() && len(rows) == len(ids) && rows[id] != nil && s.publish(rows) {
			w.coldEpoch.Add(1)
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
	}
	return errInventoryChanged
}

func (s *windowState[T]) residentLocked() []string {
	ids := make([]string, 0, len(s.hot))
	for id := range s.hot {
		ids = append(ids, id)
	}
	return ids
}

// ColdCountLocked captures the exclusion set alongside the live tally.
// Run the returned query after releasing the lock. A concurrent page-in
// changes residency but does not advance the durable write counter.
func (w *Window[T]) ColdCountLocked() func(context.Context) (int, error) {
	s := w.state.Load()
	if s == nil {
		return func(context.Context) (int, error) { return 0, nil }
	}
	ids := s.residentLocked()
	return func(ctx context.Context) (int, error) { return s.store.ColdTodoCount(ctx, ids) }
}

type residentOnly struct{}

// ForLiveWork limits operational sweeps to open, recent and protected
// tasks. Explicit history requests retain the normal keyset reader.
func ForLiveWork(ctx context.Context) context.Context {
	return context.WithValue(ctx, residentOnly{}, true)
}

// Missing returns request-local rows. The caller merges resident rows last.
// A full legacy read walks the primary key in bounded batches.
func (w *Window[T]) Missing(ctx context.Context, selected map[string]bool) (map[string]*T, error) {
	s := w.state.Load()
	if s == nil || selected == nil && ctx.Value(residentOnly{}) == true {
		return nil, nil
	}
	out := map[string]*T{}
	if selected != nil {
		s.mu.RLock()
		var ids []string
		for id := range selected {
			if s.hot[id] == nil {
				ids = append(ids, id)
			}
		}
		s.mu.RUnlock()
		for page := range slices.Chunk(ids, windowBatch) {
			rows, err := s.load(ctx, page, true)
			if err != nil {
				return nil, err
			}
			maps.Copy(out, rows)
		}
		return out, nil
	}
	if HeaderOnly(ctx) {
		if coldVerStore, ok := s.store.(coldHeaderVersioner); ok {
			return w.missingColdHeadersCached(ctx, s, coldVerStore)
		}
	}
	return w.scanMissing(ctx, s)
}

func (w *Window[T]) residentSnapshot(s *windowState[T]) (uint64, []string) {
	s.mu.RLock()
	epoch := w.coldEpoch.Load()
	resident := s.residentLocked()
	s.mu.RUnlock()
	return epoch, resident
}

func (w *Window[T]) missingColdHeadersCached(ctx context.Context, s *windowState[T], coldVerStore coldHeaderVersioner) (map[string]*T, error) {
	slot := 0
	if db.TerminalHeaders(ctx) {
		slot = 1
	}
	epoch, resident := w.residentSnapshot(s)
	coldVer, err := coldVerStore.ColdHeaderVersion(ctx, resident)
	if err != nil || coldVer == "" {
		return w.scanMissing(ctx, s)
	}

	w.coldMu.RLock()
	snap := w.coldCache[slot]
	w.coldMu.RUnlock()

	if snap != nil && snap.epoch == epoch && snap.coldVer == coldVer && w.coldEpoch.Load() == epoch {
		return snap.rows, nil
	}

	flightKey := strconv.Itoa(slot) + ":" + strconv.FormatUint(epoch, 10) + ":" + coldVer
	ch := w.coldFlight.DoChan(flightKey, func() (any, error) {
		scanCtx := context.WithoutCancel(ctx)
		epochBefore, resBefore := w.residentSnapshot(s)
		verBefore, verErr := coldVerStore.ColdHeaderVersion(scanCtx, resBefore)
		rows, scanErr := w.scanMissing(scanCtx, s)
		if scanErr != nil {
			return nil, scanErr
		}
		if verErr == nil && verBefore != "" && w.coldEpoch.Load() == epochBefore {
			epochAfter, resAfter := w.residentSnapshot(s)
			if epochAfter == epochBefore {
				if verAfter, afterErr := coldVerStore.ColdHeaderVersion(scanCtx, resAfter); afterErr == nil && verAfter == verBefore && w.coldEpoch.Load() == epochBefore {
					w.coldMu.Lock()
					if w.coldEpoch.Load() == epochBefore {
						w.coldCache[slot] = &coldHeaderSnapshot[T]{
							epoch:   epochBefore,
							coldVer: verBefore,
							rows:    rows,
						}
					}
					w.coldMu.Unlock()
				}
			}
		}
		return rows, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(map[string]*T), nil
	}
}

func (w *Window[T]) scanMissing(ctx context.Context, s *windowState[T]) (map[string]*T, error) {
	out := map[string]*T{}
	s.mu.RLock()
	resident := s.residentLocked()
	s.mu.RUnlock()
	batch := historyScanBatch
	if HeaderOnly(ctx) {
		batch = headerScanBatch
	}
	after := ""
	for {
		ids, err := s.store.TodoHistoryPage(ctx, after, resident, batch)
		if err != nil || len(ids) == 0 {
			return out, err
		}
		// Only a full header scan can have another independent page. Keep
		// selection ordered and share neither row maps nor a mutable cursor.
		last := ids
		var next []string
		if HeaderOnly(ctx) && len(ids) == batch {
			next, err = s.store.TodoHistoryPage(ctx, ids[len(ids)-1], resident, batch)
			if err != nil {
				return nil, err
			}
			last = next
		}
		if len(next) == 0 {
			rows, err := s.load(ctx, ids, true)
			if err != nil {
				return nil, err
			}
			maps.Copy(out, rows)
		} else {
			g, readCtx := errgroup.WithContext(ctx)
			var pages [2]map[string]*T
			for i, page := range [][]string{ids, next} {
				g.Go(func() error {
					rows, err := s.load(readCtx, page, true)
					pages[i] = rows
					return err
				})
			}
			if err := g.Wait(); err != nil {
				return nil, err
			}
			for _, rows := range pages {
				maps.Copy(out, rows)
			}
		}
		if len(last) < batch {
			return out, nil
		}
		after = last[len(last)-1]
	}
}

type version struct {
	revision            int64
	updated, supervised time.Time
	leader              bool
}

type tryLocker interface {
	TryLock() bool
	Unlock()
}

// TryAll never waits on another writer while holding a book lock.
func TryAll(apply func(), locks ...tryLocker) bool {
	for _, l := range locks {
		if !l.TryLock() {
			return false
		}
		defer l.Unlock()
	}
	apply()
	return true
}

// Sweep rechecks the same durable version and writer locks before dropping
// references. No delete, change notification, or lifecycle write is involved.
func (w *Window[T]) Sweep(ctx context.Context, now time.Time, done func(*T) *time.Time,
	match func(*T, int64, time.Time, time.Time) bool, drop func(string, *T, bool), locks ...tryLocker) error {
	s := w.state.Load()
	if s == nil || !w.sweep.TryLock() {
		return nil
	}
	defer w.sweep.Unlock()
	cutoff := now.Add(-ResidentAge)
	s.mu.RLock()
	gen := s.gen.Load()
	var ids []string
	for id, t := range s.hot {
		if at := done(t); id > w.after && at != nil && at.Before(cutoff) {
			ids = append(ids, id)
		}
	}
	s.mu.RUnlock()
	slices.Sort(ids)
	w.after = ""
	if len(ids) > windowBatch {
		ids = ids[:windowBatch]
		w.after = ids[len(ids)-1]
	}
	if len(ids) == 0 {
		return nil
	}
	candidates := map[string]version{}
	err := s.store.VisitColdTodos(ctx, cutoff, ids, func(id string, rev int64, updated, supervised time.Time, leader bool) {
		candidates[id] = version{rev, updated, supervised, leader}
	})
	if err != nil || len(candidates) == 0 {
		return err
	}
	if !w.fence.TryLock() {
		return nil
	}
	defer w.fence.Unlock()
	TryAll(func() {
		if ctx.Err() != nil || s.gen.Load() != gen {
			return
		}
		for id, v := range candidates {
			if t := s.hot[id]; t == nil || !match(t, v.revision, v.updated, v.supervised) {
				return
			}
		}
		for id, v := range candidates {
			drop(id, s.hot[id], v.leader)
		}
		w.coldEpoch.Add(1)
	}, append(locks, s.mu)...)
	return ctx.Err()
}

func (w *Window[T]) Schedule(ctx context.Context, now time.Time, run func(context.Context, time.Time) error, logf func(string, ...any)) {
	if !w.Enabled() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err := run(ctx, now); err != nil && ctx.Err() == nil {
			logf("task window: %v", err)
		}
	}()
}

func MergeRows[T any](hot, extra map[string]*T) map[string]*T {
	if len(extra) == 0 {
		return hot
	}
	maps.Copy(extra, hot)
	return extra
}

func (h *TodoHistory[T]) ReadPage(ctx context.Context, ids []string, apply func(string, string, *T)) error {
	if HeaderOnly(ctx) || len(ids) == 0 {
		return nil
	}
	batch, err := h.fetch(ctx, ids, true, func(ctx context.Context, missing []string, keep keepRecord[todoDetail[T]]) error {
		return h.load(ctx, h.reader, missing, keep)
	})
	if err != nil {
		return err
	}
	for _, id := range ids {
		if d := batch[id]; d != nil {
			apply(id, d.notes, d.ledger)
		} else {
			return errors.New("missing historical task detail")
		}
	}
	return nil
}

func SelectInventory(ctx context.Context, st any) (context.Context, []string, error) {
	if w, ok := st.(WindowStore); ok {
		ids, err := w.ResidentTodoIDs(ctx, time.Now().Add(-ResidentAge))
		return db.WithTodoSelection(ctx, ids, false), ids, err
	}
	return ctx, nil, nil
}

func (w *Window[T]) EnsureSession(ctx context.Context, machine, session string) error {
	s := w.state.Load()
	if s == nil {
		return nil
	}
	id, err := s.store.LatestClosedTodo(ctx, machine, session)
	if err != nil {
		return err
	}
	return w.Ensure(ctx, id)
}

func (w *Window[T]) EnsureLinks(ctx context.Context, id string, parent *string, after *[]string) error {
	if !w.Enabled() {
		return nil
	}
	ids := []string{id}
	if parent != nil {
		ids = append(ids, *parent)
	}
	if after != nil {
		ids = append(ids, (*after)...)
	}
	for _, ref := range ids {
		if err := w.Ensure(ctx, strings.TrimSpace(ref)); err != nil {
			return err
		}
	}
	return nil
}
