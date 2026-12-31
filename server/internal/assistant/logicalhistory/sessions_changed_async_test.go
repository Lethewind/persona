package logicalhistory

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"strconv"
	"sync"
	"testing"
	"time"
)

type sessionsProjectionPort struct {
	nodeDeltaServices

	mu        sync.Mutex
	calls     []string
	last      int64
	onProject func(Projection)
	entered   chan struct{}
	release   chan struct{}
	once      sync.Once
}

func newSessionsProjectionPort() *sessionsProjectionPort {
	return &sessionsProjectionPort{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
}

func (w *sessionsProjectionPort) releaseProjection() {
	w.once.Do(func() { close(w.release) })
}

func (w *sessionsProjectionPort) SetSessionsFromNode(machine string, list []proto.Session, p Projection) {
	w.mu.Lock()
	w.calls = append(w.calls, machine)
	w.last = list[0].Rev
	if w.onProject != nil {
		w.onProject(p)
	}

	w.mu.Unlock()
	select {
	case w.entered <- struct{}{}:
	default:
	}
	<-w.release
}

func (w *sessionsProjectionPort) callsNow() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.calls...)
}

func sessionsProjectionComponent(t *testing.T, wp *sessionsProjectionPort) *Component {
	t.Helper()
	base := platformtest.NewBase(t)
	st := &sessionsWakeStore{rows: []db.LogicalConversation{{
		MachineID: "server",
		SessionID: "main",
		Segments: []logwire.Segment{{
			ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "live", State: "active",
		}},
	}}}
	base.SetStore(&struct {
		*platformtest.MemStore
		ports.LogicalConversationStore
	}{base.MemStore(), st})
	devs := &deltaFakeDevices{byMachine: map[string][]proto.Session{
		"server": {{MachineID: "server", SessionID: "main", Assistant: true, Status: proto.StatusIdle}},
	}}
	wp.devs = devs
	return New(fakeHost{base}, WithDeviceServices(wp), WithHistoryFeedServices(wp))
}

// TestSessionsChangedProjectionLeavesTheEventCaller proves a node's sessions.changed returns as soon as the list is
// invalidated: the logical index read and the assistant projection run on the ordered fleet queue, not on the device
// event worker whose stallWait disconnects the node (#node-event-stall).
func TestSessionsChangedProjectionLeavesTheEventCaller(t *testing.T) {
	wp := newSessionsProjectionPort()
	c := sessionsProjectionComponent(t, wp)
	t.Cleanup(wp.releaseProjection)

	returned := make(chan struct{})
	go func() {
		c.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("sessions.changed blocked on the projection: the device event worker waits for DB/todo work")
	}

	select {
	case <-wp.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the queued projection never ran")
	}
}

// TestSessionsChangedProjectionsKeepEventOrder proves two lists handed to one machine are projected in arrival order
// even while the first projection is still blocked, and neither event caller waits for the projection.
func TestSessionsChangedProjectionsKeepEventOrder(t *testing.T) {
	wp := newSessionsProjectionPort()
	c := sessionsProjectionComponent(t, wp)
	t.Cleanup(wp.releaseProjection)

	firstReturned := make(chan struct{})
	go func() {
		c.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
		close(firstReturned)
	}()
	select {
	case <-firstReturned:
	case <-time.After(time.Second):
		t.Fatal("the first sessions.changed blocked on the projection")
	}
	<-wp.entered

	secondReturned := make(chan struct{})
	go func() {
		c.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
		close(secondReturned)
	}()
	select {
	case <-secondReturned:
	case <-time.After(time.Second):
		t.Fatal("the second sessions.changed waited for the first projection")
	}

	wp.releaseProjection()
	select {
	case <-wp.entered:
	case <-time.After(2 * time.Second):
		t.Fatalf("queued projections did not both run: %v", wp.callsNow())
	}
	if calls := wp.callsNow(); len(calls) == 2 {
		if calls[0] != "server" || calls[1] != "server" {
			t.Fatalf("projection order changed: %v", calls)
		}
	} else {
		t.Fatalf("queued projections did not both run: %v", calls)
	}
}

func projectionBurst(t *testing.T) (*Component, *sessionsProjectionPort) {
	t.Helper()
	w := newSessionsProjectionPort()
	c := sessionsProjectionComponent(t, w)

	t.Cleanup(func() { w.releaseProjection(); c.WaitSessionLists() })
	return c, w
}

func TestListReservesPositionOnArrival(t *testing.T) {
	c, w := projectionBurst(t)
	w.releaseProjection()
	c.NodeEvent("server", "sessions.changed", nil)
	seen := make(chan int, 1)
	c.InOrder(func() { seen <- len(w.callsNow()) })
	if n := <-seen; n != 1 {
		t.Fatalf("later task saw %d projections, want 1", n)
	}
}

func TestListBurstYieldsAtBarrier(t *testing.T) {
	c, w := projectionBurst(t)
	emit := func(status string) {
		w.devs.(*deltaFakeDevices).byMachine["server"][0].Status = status
		c.NodeEvent("server", "sessions.changed", nil)
	}
	emit(proto.StatusIdle)
	<-w.entered
	emit(proto.StatusWorking)
	seen := make(chan int, 1)
	c.InOrder(func() { seen <- len(w.callsNow()) })
	for i := 0; i < 100; i++ {
		emit(proto.StatusWorking)
		emit(proto.StatusDone)
	}
	w.releaseProjection()
	if n := <-seen; n != 2 {
		t.Fatalf("task ran after %d projections, want 2", n)
	}
	c.WaitSessionLists()
	if n := len(w.callsNow()); n != 202 {
		t.Fatalf("lost boundaries: got %d", n)
	}
}

func TestListBurstCoalescesOnlyAdjacentUpdates(t *testing.T) {
	c, w := projectionBurst(t)
	c.NodeEvent("server", "sessions.changed", nil)
	<-w.entered
	for i := 1; i <= 300; i++ {
		row := &w.devs.(*deltaFakeDevices).byMachine["server"][0]
		row.Rev = int64(i)
		row.LastText = strconv.Itoa(i)
		c.NodeEvent("server", "sessions.changed", nil)
	}
	w.releaseProjection()
	c.WaitSessionLists()
	if n := len(w.callsNow()); n > 3 || n < 2 {
		t.Fatalf("projected %d lists, want running plus at most two pending", n)
	}
	if w.last != 300 {
		t.Fatalf("last revision %d", w.last)
	}
}

func (c *Component) WaitSessionLists() {
	done := make(chan struct{})
	c.InOrder(func() { close(done) })
	<-done
}

func TestNodeEventProjectionCallbackDoesNotBlockFullQueue(t *testing.T) {
	c, w := projectionBurst(t)
	var order []int
	w.onProject = func(p Projection) {
		p.after(func() { order = append(order, 2) })
		p.after(func() { order = append(order, 3) })
		order = append(order, 1)
	}
	c.NodeEvent("server", "sessions.changed", nil)
	<-w.entered
	for range 4096 {
		c.InOrder(func() { order = append(order, 4) })
	}
	w.releaseProjection()
	c.WaitSessionLists()
	if len(order) != 4099 || order[0] != 1 || order[1] != 2 || order[2] != 3 {
		t.Fatalf("projection callbacks ran out of order, length %d", len(order))
	}
}

func TestListProjectionUsesCapturedSegmentAcrossMachines(t *testing.T) {
	w := newSessionsProjectionPort()
	c := sessionsProjectionComponent(t, w)
	d := w.devs.(*deltaFakeDevices)
	d.byMachine["other"] = []proto.Session{{MachineID: "other", SessionID: "live", Status: proto.StatusWorking}}
	e := c.captureSessionListEvent("other", time.Now())
	d.byMachine["other"][0].Status = proto.StatusDone
	w.devs = NewLogicalDevices(d, c)
	rows := []db.LogicalConversation{{MachineID: "root", SessionID: "logical", Revision: 8, Segments: []logwire.Segment{
		{ID: "seg", Ordinal: 1, MachineID: "other", SessionID: "live", State: "active"},
	}}}
	list, ok := c.eventSessions(e, rows, nil)("root")
	if !ok || len(list) != 1 || list[0].SessionID != "logical" || list[0].Status != proto.StatusWorking {
		t.Fatalf("lost the captured active segment: %+v", list)
	}
}

func TestListBurstHonorsOtherMachineAndOrdinaryTask(t *testing.T) {
	c, w := projectionBurst(t)
	d := w.devs.(*deltaFakeDevices)
	d.byMachine["other"] = []proto.Session{{MachineID: "other", SessionID: "x", Status: proto.StatusIdle}}
	c.NodeEvent("server", "sessions.changed", nil)
	<-w.entered
	emit := func(rev int64) {
		d.byMachine["server"][0].Rev = rev
		c.NodeEvent("server", "sessions.changed", nil)
	}
	emit(1)
	emit(2)
	c.NodeEvent("other", "sessions.changed", nil)
	emit(3)
	emit(4)
	seen := make(chan int64, 1)
	c.InOrder(func() { seen <- w.last })
	for i := 5; i <= 300; i++ {
		emit(int64(i))
	}
	w.releaseProjection()
	c.WaitSessionLists()
	got := w.callsNow()
	if rev := <-seen; rev != 4 || len(got) != 8 || got[3] != "other" || w.last != 300 {
		t.Fatalf("barrier revision=%d calls=%v final=%d", rev, got, w.last)
	}
}

func TestListTurnClassificationPreservesWakeAndConnection(t *testing.T) {
	g := new(byte)
	a := sessionListEvent{machine: "m", generation: g, list: []proto.Session{{SessionID: "s", Status: proto.StatusWorking}}}
	b := a
	b.list = append([]proto.Session(nil), a.list...)
	b.list[0].WokeByTask = true
	if sameTurn(&a, &b) {
		t.Fatal("lost task wake")
	}
	b = a
	b.generation = new(byte)
	if sameTurn(&a, &b) {
		t.Fatal("merged across a reconnect")
	}
	b = a
	b.list = nil
	if sameTurn(&a, &b) {
		t.Fatal("lost removal")
	}
}
