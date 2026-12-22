package curate

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// storeIO lets the goroutine that holds the store's lock make an outside call (the hub, the knowledge base, the
// model) with the lock released for the call's length, so the daily pass's long reading and asking never hold up
// readers and tools. Only that goroutine may use it, and only between two touches of the state: a call made while
// another is out (a worker of a fan-out the owner waits for) runs without touching the lock, which is already free.
type storeIO struct {
	st   *store.Store
	busy sync.Mutex
}

func newStoreIO(st *store.Store) *storeIO {
	if st == nil {
		return nil
	}
	return &storeIO{st: st}
}

// do runs fn with the store's lock released (see storeIO).
func (t *storeIO) do(fn func()) {
	if t == nil || !t.busy.TryLock() {
		fn()
		return
	}
	defer t.busy.Unlock()
	t.st.Unlock()
	defer t.st.Lock()
	fn()
}

type storeIOKey struct{}

// withStoreIO marks ctx as the lock holder's own: the reading helpers called with it release the lock for their calls.
// Never hand such a ctx to a worker goroutine.
func withStoreIO(ctx context.Context, t *storeIO) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, storeIOKey{}, t)
}

func storeIOOf(ctx context.Context) *storeIO {
	t, _ := ctx.Value(storeIOKey{}).(*storeIO)
	return t
}

// src is the knowledge base for a call made with ctx: when ctx is the lock holder's own (withStoreIO), each call
// releases the store's lock for its length.
func (c *Curator) src(ctx context.Context) kbsrc.Source {
	if t := storeIOOf(ctx); t != nil && c.Src != nil {
		return unlockedSource{inner: c.Src, io: t}
	}
	return c.Src
}

// unlockedSource is a kbsrc.Source whose calls run through storeIO.do.
type unlockedSource struct {
	inner kbsrc.Source
	io    *storeIO
}

func (s unlockedSource) List(ctx context.Context, kind string) (out []wire.KBEntry, err error) {
	s.io.do(func() { out, err = s.inner.List(ctx, kind) })
	return out, err
}

func (s unlockedSource) Get(ctx context.Context, kind, id string) (out wire.KBDetail, err error) {
	s.io.do(func() { out, err = s.inner.Get(ctx, kind, id) })
	return out, err
}

func (s unlockedSource) Day(ctx context.Context, chat, day string) (out wire.KBDayResult, err error) {
	s.io.do(func() { out, err = s.inner.Day(ctx, chat, day) })
	return out, err
}

func (s unlockedSource) Recent(ctx context.Context, since, until time.Time) (out []wire.KBEntry, err error) {
	s.io.do(func() { out, err = s.inner.Recent(ctx, since, until) })
	return out, err
}

func (s unlockedSource) Update(ctx context.Context, p wire.KBUpdateParams) (out map[string]json.RawMessage, err error) {
	s.io.do(func() { out, err = s.inner.Update(ctx, p) })
	return out, err
}

func (s unlockedSource) Owner(ctx context.Context) (out wire.KBOwner, err error) {
	s.io.do(func() { out, err = s.inner.Owner(ctx) })
	return out, err
}

// storeUnlockedModel releases the store's lock for the length of each call through storeIO (see there).
type storeUnlockedModel struct {
	inner model.Model
	io    *storeIO
}

func (m *storeUnlockedModel) Complete(ctx context.Context, r model.Request) (resp model.Response, err error) {
	m.io.do(func() { resp, err = m.inner.Complete(ctx, r) })
	return resp, err
}

// CacheSystemSupported forwards the wrapped model's capability (model.ModelSupportsCacheSystem).
func (m *storeUnlockedModel) CacheSystemSupported() bool {
	return model.ModelSupportsCacheSystem(m.inner)
}
