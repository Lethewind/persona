package transcriptindex

import (
	"testing"
	"time"
)

type metaCacheValue struct {
	name string
}

func TestMetaCacheSnapshotsAreIndependent(t *testing.T) {
	var cache MetaCache[metaCacheValue, *int]
	cache.Metas().Put("a", metaCacheValue{name: "old"})
	cache.GoneDirs().Put("/work", time.Unix(1, 0))
	cache.Scans().Put("a", new(int))

	metas := cache.Metas().Snapshot()
	metas["b"] = metaCacheValue{name: "other"}
	dirs := cache.GoneDirs().Snapshot()
	dirs["/other"] = time.Unix(2, 0)
	scans := cache.Scans().Snapshot()
	scans["b"] = new(int)

	if cache.Metas().Len() != 1 || cache.Scans().Len() != 1 {
		t.Fatal("snapshot mutation changed the cache")
	}
	if len(cache.GoneDirs().Snapshot()) != 1 {
		t.Fatalf("gone-dir snapshot mutation changed the cache: %v", cache.GoneDirs().Snapshot())
	}
}

func TestGoneDirBookKeepsNewest(t *testing.T) {
	var dirs GoneDirBook
	old := time.Unix(10, 0)
	newer := time.Unix(20, 0)
	dirs.Put("/work", old)
	dirs.Put("/work", newer)
	dirs.Put("/work", old)
	got := dirs.Snapshot()["/work"]
	if !got.Equal(newer) {
		t.Fatalf("time = %v, want %v", got, newer)
	}
}

func TestScanBookDeleteIfMergeAndDrain(t *testing.T) {
	var scans ScanBook[*int]
	first, second := 1, 2
	scans.Put("a", &first)
	scans.Put("b", &second)

	other := new(int)
	*other = first
	if scans.DeleteIf("a", other) {
		t.Fatal("a different pointer was deleted")
	}
	if !scans.DeleteIf("a", scans.Value("a")) {
		t.Fatal("the current pointer was not deleted")
	}
	scans.MergeMissing(map[string]*int{"b": &first, "c": &second})
	if scans.Len() != 2 {
		t.Fatalf("len = %d, want 2 (existing b wins, c added)", scans.Len())
	}
	if got := scans.Value("b"); got == &first || *got != second {
		t.Fatalf("existing scan was overwritten: %+v", got)
	}
	drained := scans.Drain()
	if len(drained) != 2 || scans.Len() != 0 {
		t.Fatalf("drain returned %d and left %d", len(drained), scans.Len())
	}
	drained["d"] = &first
	if scans.Len() != 0 {
		t.Fatal("mutating the drained map changed the cache")
	}
}

func TestClearMetaAndScansLeavesGoneDirs(t *testing.T) {
	var cache MetaCache[metaCacheValue, *int]
	cache.Metas().Put("a", metaCacheValue{})
	cache.Scans().Put("a", new(int))
	cache.GoneDirs().Put("/work", time.Now())
	cache.ClearMetaAndScans()
	if cache.Metas().Len() != 0 || cache.Scans().Len() != 0 {
		t.Fatal("metas or scans remained after clear")
	}
	if len(cache.GoneDirs().Snapshot()) != 1 {
		t.Fatal("gone-directory times were cleared")
	}
}

func TestMetaBookMergeAndDrainAndCarry(t *testing.T) {
	type metaVal struct {
		name   string
		readAt time.Time
	}
	var src, dst MetaCache[metaVal, *int]
	now := time.Now()
	first, second := 1, 2
	src.Metas().Put("a", metaVal{name: "from-old", readAt: now})
	src.Metas().Put("b", metaVal{name: "carried", readAt: now})
	src.Scans().Put("a", &first)
	src.Scans().Put("b", &second)

	var carry Carry[metaVal, *int]
	carry.HandOver(&src)
	if src.Metas().Len() != 0 || src.Scans().Len() != 0 {
		t.Fatalf("handOver left entries: metas=%d scans=%d", src.Metas().Len(), src.Scans().Len())
	}

	dst.Metas().Put("a", metaVal{name: "from-new", readAt: now})
	dst.Scans().Put("a", &second)
	var prepared []*int
	carry.Adopt(func(s *int) { prepared = append(prepared, s) }, func(metas map[string]metaVal, scans map[string]*int) {
		dst.Metas().MergeMissing(metas, func(m metaVal) metaVal { m.readAt = time.Time{}; return m })
		dst.Scans().MergeMissing(scans)
	})
	if len(prepared) != 2 {
		t.Fatalf("prepared scans = %d, want 2", len(prepared))
	}
	if got := dst.Metas().Value("a"); got.name != "from-new" || got.readAt.IsZero() {
		t.Fatalf("existing meta was overwritten: %+v", got)
	}
	if got := dst.Metas().Value("b"); got.name != "carried" || !got.readAt.IsZero() {
		t.Fatalf("carried meta = %+v, want name=carried and zero readAt", got)
	}
	if got := dst.Scans().Value("a"); got != &second {
		t.Fatalf("existing scan was overwritten")
	}
	if got := dst.Scans().Value("b"); got != &second {
		t.Fatalf("carried scan missing")
	}
	// Take / Adopt consumes the carry so a third node cannot share the same scan pointers.
	if m, s := carry.Take(); len(m) != 0 || len(s) != 0 {
		t.Fatalf("carry not drained after adopt: metas=%d scans=%d", len(m), len(s))
	}
}
