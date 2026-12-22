package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// fullSendBuffer stops accepting writes until the test releases it.
type fullSendBuffer struct{ hangUp chan struct{} }

func (w fullSendBuffer) Write([]byte) (int, error) {
	<-w.hangUp
	return 0, errors.New("connection closed")
}

// rosterLog can hold a manager's first write while recording later snapshots.
type rosterLog struct {
	gate    chan struct{}
	started chan struct{}
	mu      sync.Mutex
	lists   [][]busManagerBrief
}

func (l *rosterLog) Write(b []byte) (int, error) {
	if l.gate != nil {
		select {
		case l.started <- struct{}{}:
		default:
		}
		<-l.gate
	}
	var m struct {
		Event  string
		Params struct{ Managers []busManagerBrief }
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return 0, err
	}
	if m.Event == "managers" {
		l.mu.Lock()
		l.lists = append(l.lists, m.Params.Managers)
		l.mu.Unlock()
	}
	return len(b), nil
}

func (l *rosterLog) got() [][]busManagerBrief {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([][]busManagerBrief(nil), l.lists...)
}

// rosterConn makes w the current connection of manager id.
func rosterConn(h *Hub, id string, w interface{ Write([]byte) (int, error) }) *busConn {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	if h.bus.current == nil {
		h.bus.current = map[string]*busConn{}
	}
	c := &busConn{ident: db.BusIdentity{ID: id, Role: bus.RoleManager}, peer: rpc.New("h", w)}
	h.bus.current[id] = c
	return c
}

// rosterIdle: c's roster sender has written the newest list and ended, so nothing more is on its way to c.
func rosterIdle(c *busConn) bool { return c.roster.Idle() }

// A stalled manager must not delay another manager's roster.
func TestRosterReachesTheOthersPastAStalledManager(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = &memIdents{}
	stalled := fullSendBuffer{hangUp: make(chan struct{})}
	t.Cleanup(func() { close(stalled.hangUp) }) // the stalled connections hang up: their writes return
	for i := range 8 {
		rosterConn(h, fmt.Sprintf("m-stalled%d", i), stalled)
	}
	healthy := &rosterLog{}
	hc := rosterConn(h, "m-healthy", healthy)

	done := make(chan struct{})
	go func() {
		h.busRosterChanged(context.Background(), nil)
		close(done)
	}()
	receiveWithin(t, done, time.Second, "busRosterChanged waited on a manager whose connection takes no writes")
	eventually(t, 2*time.Second, "the healthy manager's roster sender ended", func() bool { return rosterIdle(hc) })
	requireEqual(t, len(healthy.got()), 1, "the healthy manager got")
}

// Coalesce overlapping changes without sending a stale roster.
func TestRosterChangesReachASlowManagerInOrder(t *testing.T) {
	h := newTestHub(t)
	idents := &memIdents{}
	h.bus.idents = idents
	slow := &rosterLog{gate: make(chan struct{}), started: make(chan struct{}, 1)}
	var open sync.Once
	letThrough := func() { open.Do(func() { close(slow.gate) }) }
	t.Cleanup(letThrough)
	sc := rosterConn(h, "m-slow", slow)
	ctx := context.Background()
	const changes = 6
	change := func(i int) {
		if err := idents.SaveBusIdentity(ctx, db.BusIdentity{ID: fmt.Sprintf("m-%d", i), Role: bus.RoleManager}, fmt.Sprint(i)); err != nil {
			t.Error(err)
		}
		h.busRosterChanged(ctx, nil)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		change(0)
		<-slow.started // the first list is being written, and that write does not return yet
		for i := 1; i < changes; i++ {
			change(i)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%d roster changes waited on the slow manager", changes)
	}

	letThrough()
	eventually(t, 5*time.Second, "the slow manager's roster sender ended", func() bool { return rosterIdle(sc) })
	var sizes []string
	for _, list := range slow.got() {
		sizes = append(sizes, fmt.Sprint(len(list)))
	}
	// The first list, then the newest: the ones in between were replaced while the first was being written.
	if got, want := strings.Join(sizes, ","), fmt.Sprintf("1,%d", changes); got != want {
		t.Fatalf("the slow manager got lists of sizes %s, want %s", got, want)
	}
}

type rosterErrIdents struct {
	*memIdents
	mu  sync.Mutex
	err error
}

func (f *rosterErrIdents) BusIdentities(ctx context.Context) ([]db.BusIdentity, error) {
	f.mu.Lock()
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.memIdents.BusIdentities(ctx)
}

func (f *rosterErrIdents) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func TestRosterChangedSkipsBroadcastOnIdentityStoreError(t *testing.T) {
	h := newTestHub(t)
	store := &rosterErrIdents{memIdents: &memIdents{}}
	h.bus.idents = store
	ctx := context.Background()

	for _, id := range []string{"m-1", "m-2"} {
		if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: id, Role: bus.RoleManager}, "tok-"+id); err != nil {
			t.Fatal(err)
		}
	}

	healthy := &rosterLog{}
	hc := rosterConn(h, "m-1", healthy)

	slow := &rosterLog{gate: make(chan struct{}), started: make(chan struct{}, 1)}
	var open sync.Once
	letThrough := func() { open.Do(func() { close(slow.gate) }) }
	t.Cleanup(letThrough)
	sc := rosterConn(h, "m-2", slow)

	// Initial valid broadcast populates healthy and holds slow on its first write.
	h.busRosterChanged(ctx, nil)
	<-slow.started
	eventually(t, 2*time.Second, "healthy manager received initial roster", func() bool { return rosterIdle(hc) })
	if got := healthy.got(); len(got) != 1 || len(got[0]) != 2 {
		t.Fatalf("initial healthy roster = %v, want 1 list of 2 managers", got)
	}

	// Queue a newer valid roster (3 managers) while slow is still blocked on write #1.
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: "m-3", Role: bus.RoleManager}, "tok-m-3"); err != nil {
		t.Fatal(err)
	}
	h.busRosterChanged(ctx, nil)
	eventually(t, 2*time.Second, "healthy manager received updated roster", func() bool { return rosterIdle(hc) })

	// A transient DB error must neither broadcast an empty roster to healthy nor clobber slow's queued valid roster.
	store.setErr(errors.New("transient db timeout"))
	h.busRosterChanged(ctx, nil)

	letThrough()
	eventually(t, 2*time.Second, "slow manager finished sending", func() bool { return rosterIdle(sc) })
	eventually(t, 2*time.Second, "healthy manager idle", func() bool { return rosterIdle(hc) })

	if got := healthy.got(); len(got) != 2 || len(got[0]) != 2 || len(got[1]) != 3 {
		t.Fatalf("healthy rosters after transient error = %v, want sizes [2, 3] with no empty broadcast", got)
	}
	if got := slow.got(); len(got) != 2 || len(got[0]) != 2 || len(got[1]) != 3 {
		t.Fatalf("slow rosters after transient error = %v, want sizes [2, 3] (queued valid roster preserved)", got)
	}

	// Recovery after the DB error clears resumes publishing fresh rosters.
	store.setErr(nil)
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: "m-4", Role: bus.RoleManager}, "tok-m-4"); err != nil {
		t.Fatal(err)
	}
	h.busRosterChanged(ctx, nil)
	eventually(t, 2*time.Second, "healthy manager received recovered roster", func() bool { return rosterIdle(hc) })
	if got := healthy.got(); len(got) != 3 || len(got[2]) != 4 {
		t.Fatalf("healthy rosters after recovery = %v, want 3rd list of 4 managers", got)
	}
}

type failingRosterWriter struct {
	gate    chan struct{}
	started chan struct{}
	writes  atomic.Int32
}

func (w *failingRosterWriter) Write([]byte) (int, error) {
	if w.writes.Add(1) == 1 {
		close(w.started)
		<-w.gate
	}
	return 0, errors.New("broken pipe")
}

func TestRosterSenderStopsAfterWriteFailure(t *testing.T) {
	h := newTestHub(t)
	w := &failingRosterWriter{
		gate:    make(chan struct{}),
		started: make(chan struct{}),
	}
	c := rosterConn(h, "m-broken", w)

	c.sendRoster(1, []busManagerBrief{{ID: "m-1"}})
	<-w.started
	c.sendRoster(2, []busManagerBrief{{ID: "m-1"}, {ID: "m-2"}})
	close(w.gate)

	eventually(t, 2*time.Second, "roster sender exited after write failure", func() bool { return rosterIdle(c) })
	if got := w.writes.Load(); got != 1 {
		t.Fatalf("rosterSender attempted %d writes after connection write failure, want 1", got)
	}
}
