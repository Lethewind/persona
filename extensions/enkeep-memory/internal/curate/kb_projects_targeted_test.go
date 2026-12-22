package curate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

type kbTargetedTestSource struct {
	*kbCacheTestSource

	lmu       sync.Mutex
	listCalls int
	listErr   error
	notFound  map[string]bool
}

func newKBTargetedTestSource(n int) *kbTargetedTestSource {
	return &kbTargetedTestSource{
		kbCacheTestSource: newKBCacheTestSource(n),
		notFound:          map[string]bool{},
	}
}

func (s *kbTargetedTestSource) List(ctx context.Context, kind string) ([]wire.KBEntry, error) {
	s.lmu.Lock()
	s.listCalls++
	err := s.listErr
	s.lmu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.kbCacheTestSource.List(ctx, kind)
}

func (s *kbTargetedTestSource) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	s.lmu.Lock()
	nf := s.notFound[id]
	s.lmu.Unlock()
	if nf {
		s.mu.Lock()
		s.gets++
		s.mu.Unlock()
		return wire.KBDetail{}, kbsrc.ErrNotFound
	}
	return s.kbCacheTestSource.Get(ctx, kind, id)
}

func (s *kbTargetedTestSource) lists() int {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	return s.listCalls
}

func TestKBProjects_TargetedGetFastPathSkipsList(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := newKBTargetedTestSource(20)
	clock := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	c := newKBCacheTestCurator(t, st, src)
	c.Now = func() time.Time { return clock }

	// Cold refresh performs 1 List + 20 Gets.
	got, err := c.RefreshKBProjects(context.Background())
	if err != nil || len(got) != 20 {
		t.Fatalf("cold RefreshKBProjects len=%d err=%v", len(got), err)
	}
	if src.lists() != 1 || src.getCount() != 20 {
		t.Fatalf("cold calls: list=%d get=%d, want 1/20", src.lists(), src.getCount())
	}

	// Update 3 projects and mark them dirty: <= 8 dirty IDs on a warm cache must use targeted Get with 0 List calls.
	src.mu.Lock()
	m := src.meta["proj-0002"]
	m.Aliases = []string{"beacon-renamed"}
	src.meta["proj-0002"] = m
	src.mu.Unlock()
	src.lmu.Lock()
	src.notFound["proj-0005"] = true
	src.lmu.Unlock()

	c.MarkKBProjectsDirty("proj-0002")
	c.MarkKBProjectsDirty("proj-0003")
	c.MarkKBProjectsDirty("proj-0005")

	listsBefore := src.lists()
	getsBefore := src.getCount()
	got, err = c.RefreshKBProjects(context.Background())
	if err != nil {
		t.Fatalf("targeted RefreshKBProjects: %v", err)
	}
	if src.lists() != listsBefore {
		t.Fatalf("targeted fast path unexpectedly called List: delta=%d", src.lists()-listsBefore)
	}
	if deltaGets := src.getCount() - getsBefore; deltaGets != 3 {
		t.Fatalf("targeted Gets = %d, want 3", deltaGets)
	}
	if len(got) != 19 {
		t.Fatalf("expected 19 projects after proj-0005 notFound removal, got %d", len(got))
	}
	foundAlias := false
	for _, p := range got {
		if p.ID == "proj-0002" && len(p.Aliases) == 1 && p.Aliases[0] == "beacon-renamed" {
			foundAlias = true
		}
		if p.ID == "proj-0005" {
			t.Fatalf("removed project proj-0005 still present")
		}
	}
	if !foundAlias {
		t.Fatalf("targeted update did not apply updated alias for proj-0002")
	}

	// Marking 9 dirty IDs (> kbProjectsTargetedMax=8) falls back to List.
	src.lmu.Lock()
	delete(src.notFound, "proj-0005")
	src.lmu.Unlock()
	for i := 1; i <= 9; i++ {
		c.MarkKBProjectsDirty(fmt.Sprintf("proj-%04d", i))
	}
	listsBefore = src.lists()
	if _, err := c.RefreshKBProjects(context.Background()); err != nil {
		t.Fatalf("fallback >8 dirty RefreshKBProjects: %v", err)
	}
	if src.lists() != listsBefore+1 {
		t.Fatalf(">8 dirty IDs should fall back to List: list delta=%d", src.lists()-listsBefore)
	}

	// Empty dirty ID (dirtyAll) falls back to List.
	c.MarkKBProjectsDirty("")
	listsBefore = src.lists()
	if _, err := c.RefreshKBProjects(context.Background()); err != nil {
		t.Fatalf("dirtyAll RefreshKBProjects: %v", err)
	}
	if src.lists() != listsBefore+1 {
		t.Fatalf("dirtyAll should fall back to List: list delta=%d", src.lists()-listsBefore)
	}

	// Expired full reconcile (> 7 days) falls back to List even with 1 dirty ID.
	clock = clock.Add(8 * 24 * time.Hour)
	c.MarkKBProjectsDirty("proj-0001")
	listsBefore = src.lists()
	if _, err := c.RefreshKBProjects(context.Background()); err != nil {
		t.Fatalf("expired RefreshKBProjects: %v", err)
	}
	if src.lists() != listsBefore+1 {
		t.Fatalf("expired cache should fall back to List: list delta=%d", src.lists()-listsBefore)
	}
}

func TestKBProjects_LogOwnershipDistinguishesExitsFromWirePlaces(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := newKBTargetedTestSource(2)
	src.listErr = context.DeadlineExceeded
	var logs []string
	c := newKBCacheTestCurator(t, st, src)
	c.Logf = func(f string, args ...any) {
		logs = append(logs, fmt.Sprintf(f, args...))
	}

	// RefreshKBProjects (wire_places path) returns error to caller without logging misleading "exits:" lines.
	if _, err := c.RefreshKBProjects(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RefreshKBProjects err = %v, want DeadlineExceeded", err)
	}
	for _, line := range logs {
		if strings.Contains(line, "exits:") {
			t.Fatalf("RefreshKBProjects emitted exits log: %s", line)
		}
	}

	// kbProjects (exit compilation path) logs under "exits:".
	_ = c.kbProjects(context.Background())
	sawExits := false
	for _, line := range logs {
		if strings.Contains(line, "exits: knowledge-base projects not read:") {
			sawExits = true
		}
	}
	if !sawExits {
		t.Fatalf("kbProjects did not emit exits log, got: %v", logs)
	}
}
