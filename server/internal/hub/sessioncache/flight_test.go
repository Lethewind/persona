package sessioncache

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// remote is a node read the test answers when it says so, counting how often it is asked.
type remote struct {
	calls   atomic.Int32
	release chan struct{}
	page    Page
	ctxs    chan context.Context
}

func newRemote(p Page) *remote {
	return &remote{release: make(chan struct{}), page: p, ctxs: make(chan context.Context, 8)}
}

func (r *remote) read(ctx context.Context) (Page, error) {
	r.calls.Add(1)
	r.ctxs <- ctx
	select {
	case <-r.release:
		return r.page, nil
	case <-ctx.Done():
		return Page{}, ctx.Err()
	}
}

// waitFor yields until ok holds; the test fails after a few seconds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func (c *Cache) waitersOf(k Key, q Query) int {
	c.reads.mu.Lock()
	defer c.reads.mu.Unlock()
	for fk, f := range c.reads.m {
		if fk.ticket.key == k && fk.query == q {
			return f.waiters
		}
	}
	return 0
}

type answer struct {
	page Page
	err  error
}

func readAsync(c *Cache, ctx context.Context, k Key, s Session, q Query, r *remote) <-chan answer {
	out := make(chan answer, 1)
	go func() {
		p, err := c.Read(ctx, k, s, q, r.read)
		out <- answer{p, err}
	}()
	return out
}

func TestReadSharesOneRemoteReadAmongIdenticalRequests(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	session := Session{listed: true, rev: 1}
	r := newRemote(latestPage("h", false, assistantItem(1, "one"), assistantItem(2, "two")))
	var answers []<-chan answer
	for i := range 3 {
		answers = append(answers, readAsync(&c, context.Background(), k, session, Query{}, r))
		waitFor(t, "the request to wait", func() bool { return c.waitersOf(k, Query{}) == i+1 })
	}
	close(r.release)
	var got []Page
	for _, a := range answers {
		res := <-a
		if res.err != nil {
			t.Fatal(res.err)
		}
		got = append(got, res.page)
	}
	if n := r.calls.Load(); n != 1 {
		t.Fatalf("remote reads = %d, want 1", n)
	}
	got[0].items[0].Text = "changed by one request"
	if got[1].items[0].Text != "one" || got[2].items[0].Text != "one" {
		t.Fatal("each request must get its own copy of the items")
	}
	if _, ok := c.Lookup(k, session, Query{}); !ok {
		t.Fatal("the shared read must be stored")
	}
}

func TestReadDoesNotShareAcrossFenceOrQuery(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	session := Session{listed: true, rev: 1}
	r := newRemote(latestPage("h", false, assistantItem(1, "one")))
	first := readAsync(&c, context.Background(), k, session, Query{}, r)
	waitFor(t, "the first read", func() bool { return r.calls.Load() == 1 })
	c.Invalidate(k.machineID, k.sessionID) // a clear lands while the first read is out
	afterClear := readAsync(&c, context.Background(), k, session, Query{}, r)
	waitFor(t, "a read under the new fence", func() bool { return r.calls.Load() == 2 })
	after := Query{after: true, afterSeq: 1}
	other := readAsync(&c, context.Background(), k, session, after, r)
	waitFor(t, "a read of another page", func() bool { return r.calls.Load() == 3 })
	close(r.release)
	for _, a := range []<-chan answer{first, afterClear, other} {
		if res := <-a; res.err != nil {
			t.Fatal(res.err)
		}
	}
}

func TestReadKeepsGoingWhileAnyRequestWaits(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	session := Session{listed: true, rev: 1}
	r := newRemote(latestPage("h", false, assistantItem(1, "one")))
	ctx, leave := context.WithCancel(context.Background())
	first := readAsync(&c, ctx, k, session, Query{}, r)
	readCtx := <-r.ctxs
	second := readAsync(&c, context.Background(), k, session, Query{}, r)
	waitFor(t, "the second request to wait", func() bool { return c.waitersOf(k, Query{}) == 2 })
	leave()
	if res := <-first; !errors.Is(res.err, context.Canceled) {
		t.Fatalf("the request that left got %v, want context.Canceled", res.err)
	}
	if readCtx.Err() != nil {
		t.Fatal("the read must go on while a request still waits for it")
	}
	close(r.release)
	if res := <-second; res.err != nil || len(res.page.items) != 1 {
		t.Fatalf("the waiting request got %v, %d items", res.err, len(res.page.items))
	}
}

func TestReadStopsWhenEveryRequestHasGone(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	session := Session{listed: true, rev: 1}
	r := newRemote(latestPage("h", false, assistantItem(1, "one")))
	ctx, leave := context.WithCancel(context.Background())
	first := readAsync(&c, ctx, k, session, Query{}, r)
	readCtx := <-r.ctxs
	leave()
	<-first
	<-readCtx.Done() // nobody waits: the read is cancelled
	again := readAsync(&c, context.Background(), k, session, Query{}, r)
	waitFor(t, "a new read", func() bool { return r.calls.Load() == 2 })
	close(r.release)
	if res := <-again; res.err != nil {
		t.Fatalf("a request after everyone left must read anew, got %v", res.err)
	}
}

func TestReadAloneForPagesTheCacheCannotHold(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	session := Session{listed: true, rev: 1}
	r := newRemote(latestPage("h", false, assistantItem(1, "one")))
	strict := Query{strict: true}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Read(context.Background(), k, session, strict, r.read); err != nil {
				t.Error(err)
			}
		}()
	}
	waitFor(t, "both strict reads", func() bool { return r.calls.Load() == 2 })
	close(r.release)
	wg.Wait()
}

func TestReadSurvivesFirstWaiterDeadlineWhileCoWaiterWaits(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	session := Session{listed: true, rev: 1}
	r := newRemote(latestPage("h", false, assistantItem(1, "one")))

	shortCtx, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()
	first := readAsync(&c, shortCtx, k, session, Query{}, r)
	readCtx := <-r.ctxs

	secondCtx, cancelSecond := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelSecond()
	second := readAsync(&c, secondCtx, k, session, Query{}, r)
	waitFor(t, "the second request to join", func() bool { return c.waitersOf(k, Query{}) == 2 })

	if res := <-first; !errors.Is(res.err, context.DeadlineExceeded) {
		t.Fatalf("first waiter got %v, want context.DeadlineExceeded", res.err)
	}
	grace := time.NewTimer(60 * time.Millisecond)
	defer grace.Stop()
	select {
	case <-readCtx.Done():
		t.Fatalf("shared flight context ended while co-waiter still waits: %v", readCtx.Err())
	case <-grace.C:
	}
	close(r.release)
	if res := <-second; res.err != nil || len(res.page.items) != 1 {
		t.Fatalf("co-waiter got err=%v items=%d, want nil and 1 item", res.err, len(res.page.items))
	}
	if n := r.calls.Load(); n != 1 {
		t.Fatalf("remote reads = %d, want 1", n)
	}
}

func TestReadStopsWhenSoleWaiterDeadlineExpires(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	session := Session{listed: true, rev: 1}
	r := newRemote(latestPage("h", false, assistantItem(1, "one")))

	shortCtx, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()
	first := readAsync(&c, shortCtx, k, session, Query{}, r)
	readCtx := <-r.ctxs

	if res := <-first; !errors.Is(res.err, context.DeadlineExceeded) {
		t.Fatalf("sole waiter got %v, want context.DeadlineExceeded", res.err)
	}
	<-readCtx.Done()
}

func TestReadAlreadyDoneContextDoesNotStartFlight(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	session := Session{listed: true, rev: 1}
	r := newRemote(latestPage("h", false, assistantItem(1, "one")))

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Read(canceledCtx, k, session, Query{}, r.read); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Read got %v, want context.Canceled", err)
	}
	expiredCtx, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if _, err := c.Read(expiredCtx, k, session, Query{}, r.read); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired Read got %v, want context.DeadlineExceeded", err)
	}
	if n := r.calls.Load(); n != 0 {
		t.Fatalf("remote reads = %d, want 0", n)
	}
}
