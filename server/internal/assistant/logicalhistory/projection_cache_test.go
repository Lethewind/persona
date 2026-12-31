package logicalhistory

import (
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type projCacheDevices struct {
	ports.Devices
	mu          sync.RWMutex
	byMachine   map[string][]proto.Session
	complete    map[string]bool
	ver         atomic.Uint64
	versioned   bool
	snapshotOps atomic.Int64
	onSnapshot  func(m string)
}

func (d *projCacheDevices) Canonical(m string) string { return m }

func (d *projCacheDevices) Has(m string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	_, ok := d.byMachine[m]
	return ok
}

func (d *projCacheDevices) Summary(m string) (devices.Summary, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	_, ok := d.byMachine[m]
	return devices.Summary{ID: m, Online: true, Reachable: true}, ok
}

func (d *projCacheDevices) Shown(m string) (devices.Shown, bool) {
	return devices.Shown{Listed: true}, true
}

func (d *projCacheDevices) Sessions(m string) ([]proto.Session, bool) {
	d.snapshotOps.Add(1)
	d.mu.RLock()
	defer d.mu.RUnlock()
	rows, ok := d.byMachine[m]
	return slices.Clone(rows), ok
}

func (d *projCacheDevices) AppendSessions(dst []proto.Session, m string) ([]proto.Session, bool) {
	d.snapshotOps.Add(1)
	d.mu.RLock()
	defer d.mu.RUnlock()
	rows, ok := d.byMachine[m]
	return append(dst, rows...), ok
}

func (d *projCacheDevices) Session(m, id string) (proto.Session, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, s := range d.byMachine[m] {
		if s.SessionID == id {
			return s, true
		}
	}
	return proto.Session{}, false
}

func (d *projCacheDevices) AtomicSessionsSnapshot(dst []proto.Session, m string) ([]proto.Session, bool, bool) {
	d.snapshotOps.Add(1)
	if d.onSnapshot != nil {
		d.onSnapshot(m)
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	rows, ok := d.byMachine[m]
	if dst != nil {
		return append(dst, rows...), ok, d.complete[m]
	}
	return slices.Clone(rows), ok, d.complete[m]
}

func (d *projCacheDevices) AtomicFleetSessionsVersion() uint64 {
	if !d.versioned {
		return 0
	}
	return d.ver.Load() + 1
}

func (d *projCacheDevices) setRows(m string, rows []proto.Session, complete bool) {
	d.mu.Lock()
	if d.byMachine == nil {
		d.byMachine = map[string][]proto.Session{}
	}
	if d.complete == nil {
		d.complete = map[string]bool{}
	}
	d.byMachine[m] = rows
	d.complete[m] = complete
	d.mu.Unlock()
	d.ver.Add(1)
}

type projCacheStore struct {
	ports.LogicalConversationStore
	mu   sync.RWMutex
	rows []db.LogicalConversation
}

func (s *projCacheStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.rows), nil
}

type projCacheServices struct {
	DeviceServices
	HistoryFeedServices
	devs ports.Devices
}

func (w *projCacheServices) PhysicalSameMachine(a, b string) bool { return a == b }
func (w *projCacheServices) PhysicalAliases(m string) []string    { return []string{m} }
func (w *projCacheServices) DeviceLayer() ports.Devices           { return w.devs }
func (w *projCacheServices) ForgetSearchRefusals()                {}

func newProjCacheFixture(tb testing.TB, versioned bool, sessionCount int) (*LogicalDevices, *Component, *projCacheDevices, *projCacheStore) {
	tb.Helper()
	base := platformtest.NewBase(tb)
	st := &projCacheStore{
		rows: []db.LogicalConversation{{
			MachineID: "box-a",
			SessionID: "logical-main",
			History:   "logical:h1",
			Segments: []logwire.Segment{{
				ID:        "seg-1",
				Ordinal:   1,
				MachineID: "box-b",
				SessionID: "phys-live",
				State:     "active",
			}},
		}},
	}
	base.SetStore(&struct {
		*platformtest.MemStore
		ports.LogicalConversationStore
	}{base.MemStore(), st})
	rowsA := make([]proto.Session, sessionCount)
	for i := range rowsA {
		rowsA[i] = proto.Session{
			MachineID: "box-a",
			SessionID: fmt.Sprintf("sess-%03d", i),
			Title:     fmt.Sprintf("Synthetic session %d", i),
			Status:    proto.StatusIdle,
			State:     proto.StateIdle,
		}
	}
	devs := &projCacheDevices{versioned: versioned}
	devs.setRows("box-a", rowsA, true)
	devs.setRows("box-b", []proto.Session{{
		MachineID: "box-b",
		SessionID: "phys-live",
		Assistant: true,
		Title:     "Active logical segment",
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
	}}, true)
	wp := &projCacheServices{devs: devs}
	c := New(fakeHost{base}, WithDeviceServices(wp), WithHistoryFeedServices(wp))
	ld := NewLogicalDevices(devs, c)
	wp.devs = ld
	return ld, c, devs, st
}

func TestProjectionCacheCoalescesAndInvalidates(t *testing.T) {
	ld, c, devs, st := newProjCacheFixture(t, true, 16)

	// First read computes the projection (box-a physical + box-b completeness check = 2 snapshot ops).
	list1, found, complete, srcComplete, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || !found || !complete || !srcComplete || len(list1) != 17 {
		t.Fatalf("first read = (len=%d found=%v complete=%v src=%v err=%v)", len(list1), found, complete, srcComplete, err)
	}
	opsAfterFirst := devs.snapshotOps.Load()

	// Repeated reads (including with segments tracking) hit cache with zero physical snapshot calls.
	for i := range 8 {
		segs := SegmentGenerations{}
		got, ok, comp, srcComp, err := ld.ReadSessionsSnapshot(nil, "box-a", false, segs)
		if err != nil || !ok || !comp || !srcComp || len(got) != 17 {
			t.Fatalf("cached read %d = (len=%d ok=%v comp=%v src=%v err=%v)", i, len(got), ok, comp, srcComp, err)
		}
		if _, hasSeg := segs["box-b"]; !hasSeg {
			t.Fatalf("cached read %d did not populate segments for box-b", i)
		}
		// Mutating caller-owned result must not corrupt cached snapshot.
		got[0].Title = "mutated-by-caller"
	}
	if devs.snapshotOps.Load() != opsAfterFirst {
		t.Fatalf("cache misses on unchanged state: snapshotOps=%d, want %d", devs.snapshotOps.Load(), opsAfterFirst)
	}

	// Verify caller mutation did not leak into cache.
	check, _, _, _, _ := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if check[0].Title != "Synthetic session 0" {
		t.Fatalf("cached slice mutated by caller: got %q", check[0].Title)
	}

	// Physical session mutation immediately invalidates cache.
	updated := slices.Clone(check[:16])
	updated[0].Title = "Updated physical title"
	devs.setRows("box-a", updated, true)
	afterPhys, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || afterPhys[0].Title != "Updated physical title" {
		t.Fatalf("after physical update got title %q (err=%v)", afterPhys[0].Title, err)
	}

	// LogicalChanged immediately invalidates cache.
	st.mu.Lock()
	st.rows = append(st.rows, db.LogicalConversation{
		MachineID: "box-a",
		SessionID: "logical-second",
		History:   "logical:h2",
		Segments: []logwire.Segment{{
			ID:        "seg-2",
			Ordinal:   1,
			MachineID: "box-b",
			SessionID: "phys-live",
			State:     "active",
		}},
	})
	st.mu.Unlock()
	c.LogicalChanged()
	afterLogical, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || len(afterLogical) != 18 {
		t.Fatalf("after LogicalChanged len=%d, want 18 (err=%v)", len(afterLogical), err)
	}

	// RecentStarts mutation immediately invalidates cache.
	c.logical.recentStarts.Record("box-a", proto.Session{
		SessionID: "recent-1",
		Assistant: true,
		Title:     "Brand new chat",
		UpdatedAt: time.Now(),
	}, time.Now())
	afterRecent, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || len(afterRecent) != 19 {
		t.Fatalf("after RecentStarts.Record len=%d, want 19 (err=%v)", len(afterRecent), err)
	}
	c.ForgetRecentStart("box-a", "recent-1")
	afterForget, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || len(afterForget) != 18 {
		t.Fatalf("after ForgetRecentStart len=%d, want 18 (err=%v)", len(afterForget), err)
	}
}

func TestProjectionCacheSkipsPutOnConcurrentRecentStartMutation(t *testing.T) {
	ld, c, devs, _ := newProjCacheFixture(t, true, 4)

	// Simulate a recentStarts mutation occurring mid-projection (after cacheKey was
	// captured, before projCache.put). The stale projection must not be cached under
	// the old recentVer.
	var injected atomic.Bool
	devs.onSnapshot = func(m string) {
		if m == "box-a" && injected.CompareAndSwap(false, true) {
			c.logical.recentStarts.Record("box-a", proto.Session{
				SessionID: "concurrent-recent",
				Assistant: true,
				Title:     "Concurrent start",
				UpdatedAt: time.Now(),
			}, time.Now())
		}
	}
	_, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil {
		t.Fatalf("first read err=%v", err)
	}
	devs.onSnapshot = nil
	opsBefore := devs.snapshotOps.Load()
	got, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil {
		t.Fatalf("second read err=%v", err)
	}
	if devs.snapshotOps.Load() == opsBefore {
		t.Fatal("stale projection was cached across concurrent recentStarts mutation")
	}
	if !slices.ContainsFunc(got, func(s proto.Session) bool { return s.SessionID == "concurrent-recent" }) {
		t.Fatal("second read missing concurrent recent start")
	}
}

func TestProjectionCacheConcurrentRace(t *testing.T) {
	ld, c, devs, _ := newProjCacheFixture(t, true, 32)
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 80 {
				switch {
				case id == 0 && i%10 == 0:
					c.LogicalChanged()
				case id == 1 && i%10 == 0:
					devs.ver.Add(1)
				default:
					_, _, _, _, _ = ld.ReadSessionsSnapshot(nil, "box-a", true, SegmentGenerations{})
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkProjectSessionsCoalesced(b *testing.B) {
	for _, tc := range []struct {
		name      string
		versioned bool
	}{
		{"uncached", false},
		{"coalesced", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ld, c, _, _ := newProjCacheFixture(b, tc.versioned, 100)
			rows, index, err := c.ReadLogicalIndex(false)
			if err != nil {
				b.Fatal(err)
			}
			// Warm once.
			_, _, _, _ = ld.projectSessions(nil, "box-a", rows, index, nil)
			var dst []proto.Session
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				dst, _, _, _ = ld.projectSessions(dst[:0], "box-a", rows, index, nil)
			}
		})
	}
}
