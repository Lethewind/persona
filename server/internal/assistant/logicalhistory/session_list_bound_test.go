package logicalhistory

import (
	"fmt"
	"github.com/nwverse/persona/server/internal/proto"
	"runtime"
	"sync"
	"testing"
)

// turnWatch follows one machine's projected lists as the assistant does: a session that worked in the list before and
// is done in this one ended its turn.
type turnWatch struct {
	*sessionsProjectionPort
	mu     sync.Mutex
	status map[string]string
	ended  map[string]int
	lists  int
}

func (w *turnWatch) SetSessionsFromNode(machine string, list []proto.Session, p Projection) {
	w.mu.Lock()
	w.lists++
	for i := range list {
		if w.status[list[i].SessionID] == proto.StatusWorking && list[i].Status == proto.StatusDone {
			w.ended[list[i].SessionID]++
		}
		w.status[list[i].SessionID] = list[i].Status
	}
	w.mu.Unlock()
	w.sessionsProjectionPort.SetSessionsFromNode(machine, list, p)
}

// heldFleet is a component whose worker is held in its first projection, with rows working sessions on one machine.
func heldFleet(t *testing.T, rows int) (*Component, *turnWatch, []proto.Session) {
	t.Helper()
	w := &turnWatch{sessionsProjectionPort: newSessionsProjectionPort(), status: map[string]string{}, ended: map[string]int{}}
	c := sessionsProjectionComponent(t, w.sessionsProjectionPort)
	c.devices, c.historyFeed = w, w
	t.Cleanup(func() { w.releaseProjection(); c.WaitSessionLists() })
	list := make([]proto.Session, rows)
	for i := range list {
		list[i] = proto.Session{MachineID: "server", SessionID: fmt.Sprintf("s%03d", i), Status: proto.StatusWorking}
	}
	w.devs.(*deltaFakeDevices).byMachine["server"] = list
	c.NodeEvent("server", "sessions.changed", nil)
	<-w.entered
	return c, w, list
}

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// Lists that each change a turn cannot stand in for one another, and other work comes between them. However many
// arrive while the worker is busy, what waits for one machine stays within waitingRows.
func TestWaitingListsStayBoundedWhileTheWorkerIsBusy(t *testing.T) {
	const rows, events = 400, 1200 // whole, the lists are over 700 MB
	c, w, list := heldFleet(t, rows)
	burst := func(from, to int) {
		for i := from; i < to; i++ {
			row := &list[i%rows]
			row.Rev++
			if row.Status == proto.StatusWorking {
				row.Status = proto.StatusDone
			} else {
				row.Status = proto.StatusWorking
			}
			c.NodeEvent("server", "sessions.changed", nil)
			c.InOrder(func() {}) // a revision note, a followed item: never two lists side by side
		}
	}
	before := liveHeap()
	burst(0, events/4)
	early := liveHeap()
	burst(events/4, events)
	late := liveHeap()
	t.Logf("live heap: %d MB, %d MB after %d lists, %d MB after %d", before>>20, early>>20, events/4, late>>20, events)
	if late > early+4<<20 {
		t.Errorf("the waiting lists grew by %d MB with the events", (late-early)>>20)
	}
	w.releaseProjection()
	c.WaitSessionLists()
	if most := waitingRows/rows + 2; w.lists > most {
		t.Errorf("%d lists waited, want at most %d", w.lists, most)
	}
	for i := range list {
		if w.status[list[i].SessionID] != list[i].Status {
			t.Fatalf("%s ended as %q, the node says %q", list[i].SessionID, w.status[list[i].SessionID], list[i].Status)
		}
	}
}

// A list that gives its place up hands its turn ends to the one that takes it: every session that finished while the
// worker was busy is still seen finishing, once.
func TestFullWaitingListsKeepEveryTurnEnd(t *testing.T) {
	const rows = 300
	c, w, list := heldFleet(t, rows)
	for i := range list {
		list[i].Status = proto.StatusDone
		c.NodeEvent("server", "sessions.changed", nil)
	}
	w.releaseProjection()
	c.WaitSessionLists()
	if w.lists >= rows {
		t.Fatalf("%d lists projected: the waiting ones never filled up", w.lists)
	}
	for i := range list {
		if n := w.ended[list[i].SessionID]; n != 1 {
			t.Fatalf("%s was seen ending its turn %d times, want once", list[i].SessionID, n)
		}
	}
}

// One machine's full backlog takes nothing from another's.
func TestFullWaitingListsLeaveOtherMachinesAlone(t *testing.T) {
	const rows = 300
	c, w, list := heldFleet(t, rows)
	d := w.devs.(*deltaFakeDevices)
	d.byMachine["other"] = []proto.Session{{MachineID: "other", SessionID: "x", Status: proto.StatusWorking}}
	c.NodeEvent("other", "sessions.changed", nil)
	d.byMachine["other"][0].Status = proto.StatusDone
	c.NodeEvent("other", "sessions.changed", nil)
	for i := range list {
		list[i].Status = proto.StatusDone
		c.NodeEvent("server", "sessions.changed", nil)
	}
	w.releaseProjection()
	c.WaitSessionLists()
	if w.ended["x"] != 1 {
		t.Fatalf("the other machine's turn ended %d times, want once", w.ended["x"])
	}
}
