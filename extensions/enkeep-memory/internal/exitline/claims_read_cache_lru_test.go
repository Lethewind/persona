package exitline

import (
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func TestClaimsReadCache_ContainerLRUAndConcurrency(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")

	if DefaultClaimsReadCacheMaxEntries > 1024 {
		t.Fatalf("DefaultClaimsReadCacheMaxEntries = %d, want <= 1024", DefaultClaimsReadCacheMaxEntries)
	}

	makeLeaf := func(id, project string) *entry.Entry {
		ev := []entry.Evidence{{
			Source: "S1", Ref: "chats/" + id, Day: "2026-12-01",
			Workspace: project, Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}}
		c := entry.NewClaims()
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: project}}, Ss: entry.ClaimStated, D: true},
			"", "", "chats/"+id, "2026-12-01", false,
			[]entry.ClaimCoord{{S: "S1", Ws: project, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatal(err)
		}
		c.SetSeen(ev)
		return &entry.Entry{
			ID: id, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Stable, Origin: entry.Behavior,
			Text: "Synthetic leaf rule " + id, Evidence: ev, Claims: c,
		}
	}

	byID := map[string]*entry.Entry{}
	var containers []*entry.Entry
	for i := 0; i < 6; i++ {
		mA := makeLeaf(fmt.Sprintf("synth-lru-leaf-%d-a", i), fmt.Sprintf("project-a-%d", i))
		mB := makeLeaf(fmt.Sprintf("synth-lru-leaf-%d-b", i), fmt.Sprintf("project-b-%d", i))
		cls := &entry.Entry{
			ID:      fmt.Sprintf("synth-lru-cls-%d", i),
			Facet:   entry.Workflow,
			Kind:    entry.KindRule,
			Grain:   entry.Class,
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Text:    fmt.Sprintf("Synthetic container %d", i),
			Members: []string{mA.ID, mB.ID},
		}
		byID[mA.ID] = mA
		byID[mB.ID] = mB
		byID[cls.ID] = cls
		containers = append(containers, cls)
	}
	soloLeaf := makeLeaf("synth-lru-solo", "project-solo")
	byID[soloLeaf.ID] = soloLeaf

	// Container-only LRU skips single non-container leaf entries and caps at <= 1024.
	var lookups atomic.Int64
	rc := NewContainerClaimsReadCache(3)
	src := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Lookup:            func(id string) *entry.Entry { lookups.Add(1); return byID[id] },
		CorrectionsLoaded: true,
		ReadCache:         rc,
	}

	_ = ReadingFromEntriesResolved(src, soloLeaf.ID, []*entry.Entry{soloLeaf}, settle.ClaimsContext{})
	if rLen, fLen := rc.Len(); rLen != 0 || fLen != 0 {
		t.Fatalf("container-only cache stored leaf entry: Len()=(%d,%d), want (0,0)", rLen, fLen)
	}

	// Fill capacity 3 with containers 0, 1, 2.
	r0 := ReadingFromEntriesResolved(src, containers[0].ID, []*entry.Entry{containers[0]}, settle.ClaimsContext{})
	_ = ReadingFromEntriesResolved(src, containers[1].ID, []*entry.Entry{containers[1]}, settle.ClaimsContext{})
	_ = ReadingFromEntriesResolved(src, containers[2].ID, []*entry.Entry{containers[2]}, settle.ClaimsContext{})
	if rLen, _ := rc.Len(); rLen != 3 {
		t.Fatalf("container LRU readings len = %d, want 3", rLen)
	}

	// Touch container 0 to promote it to MRU; inserting container 3 must evict container 1 (LRU), not 0.
	beforeTouch := lookups.Load()
	r0Again := ReadingFromEntriesResolved(src, containers[0].ID, []*entry.Entry{containers[0]}, settle.ClaimsContext{})
	if lookups.Load() != beforeTouch {
		t.Fatalf("expected cache hit on container 0, got extra lookups %d -> %d", beforeTouch, lookups.Load())
	}
	if !reflect.DeepEqual(r0, r0Again) {
		t.Fatalf("cached container 0 reading diverged")
	}

	_ = ReadingFromEntriesResolved(src, containers[3].ID, []*entry.Entry{containers[3]}, settle.ClaimsContext{})
	if rLen, _ := rc.Len(); rLen != 3 {
		t.Fatalf("container LRU exceeded cap 3: got %d", rLen)
	}

	// Container 0 must still be cached (0 extra lookups); container 1 was evicted (>0 lookups).
	before0 := lookups.Load()
	_ = ReadingFromEntriesResolved(src, containers[0].ID, []*entry.Entry{containers[0]}, settle.ClaimsContext{})
	if lookups.Load() != before0 {
		t.Fatalf("MRU container 0 was unexpectedly evicted")
	}
	before1 := lookups.Load()
	_ = ReadingFromEntriesResolved(src, containers[1].ID, []*entry.Entry{containers[1]}, settle.ClaimsContext{})
	if lookups.Load() == before1 {
		t.Fatalf("LRU container 1 should have been evicted")
	}

	// Fold cache in container-only mode caches multi-group readings and enforces LRU bound.
	for i := 0; i < 5; i++ {
		rr := ReadingFromEntriesResolved(src, containers[i].ID, []*entry.Entry{containers[i]}, settle.ClaimsContext{})
		_ = rc.FoldForWire(containers[i].ID, rr.Reading, rr.Corrections, "2026-12-15", true)
	}
	if _, fLen := rc.Len(); fLen > 3 || fLen == 0 {
		t.Fatalf("container LRU folds len = %d, want in [1, 3]", fLen)
	}

	// Cap clamping check for NewContainerClaimsReadCache.
	clamped := NewContainerClaimsReadCache(99999)
	if clamped.maxEntries != DefaultClaimsReadCacheMaxEntries {
		t.Fatalf("NewContainerClaimsReadCache(99999).maxEntries = %d, want %d", clamped.maxEntries, DefaultClaimsReadCacheMaxEntries)
	}

	// Concurrent -race stress across readers, writers, and LRU evictions.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				c := containers[(gid+i)%len(containers)]
				rr := ReadingFromEntriesResolved(src, c.ID, []*entry.Entry{c}, settle.ClaimsContext{})
				_ = FoldForWireCached(src, c.ID, rr.Reading, rr.Corrections, "2026-12-15", true)
				if i%10 == 0 {
					_ = ReadingFromEntriesResolved(src, soloLeaf.ID, []*entry.Entry{soloLeaf}, settle.ClaimsContext{})
				}
			}
		}(g)
	}
	wg.Wait()

	if rLen, fLen := rc.Len(); rLen > 3 || fLen > 3 {
		t.Fatalf("post-concurrency LRU bounds violated: (%d, %d)", rLen, fLen)
	}
}

func TestClaimsReadCache_ByteBudgetEvictionAndOversizedSkip(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")

	if DefaultClaimsReadCacheMaxBytes > 8<<20 {
		t.Fatalf("DefaultClaimsReadCacheMaxBytes = %d, want <= %d", DefaultClaimsReadCacheMaxBytes, 8<<20)
	}
	def := NewContainerClaimsReadCache(0)
	if def.readings.maxBytes <= 0 || def.folds.maxBytes <= 0 || def.readings.maxBytes+def.folds.maxBytes > DefaultClaimsReadCacheMaxBytes {
		t.Fatalf("default container cache byte budgets (%d + %d) exceed DefaultClaimsReadCacheMaxBytes (%d)",
			def.readings.maxBytes, def.folds.maxBytes, DefaultClaimsReadCacheMaxBytes)
	}

	makeLeaf := func(id, project string) *entry.Entry {
		ev := []entry.Evidence{{
			Source: "S1", Ref: "chats/" + id, Day: "2026-12-01",
			Workspace: project, Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}}
		c := entry.NewClaims()
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: project}}, Ss: entry.ClaimStated, D: true},
			"", "", "chats/"+id, "2026-12-01", false,
			[]entry.ClaimCoord{{S: "S1", Ws: project, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatal(err)
		}
		c.SetSeen(ev)
		return &entry.Entry{
			ID: id, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Stable, Origin: entry.Behavior,
			Text: "Synthetic byte-budget leaf " + id, Evidence: ev, Claims: c,
		}
	}

	byID := map[string]*entry.Entry{}
	var containers []*entry.Entry
	for i := 0; i < 6; i++ {
		mA := makeLeaf(fmt.Sprintf("synth-bb-leaf-%d-a", i), fmt.Sprintf("project-bb-a-%d", i))
		mB := makeLeaf(fmt.Sprintf("synth-bb-leaf-%d-b", i), fmt.Sprintf("project-bb-b-%d", i))
		cls := &entry.Entry{
			ID:      fmt.Sprintf("synth-bb-cls-%d", i),
			Facet:   entry.Workflow,
			Kind:    entry.KindRule,
			Grain:   entry.Class,
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Text:    fmt.Sprintf("Synthetic byte-budget container %d", i),
			Members: []string{mA.ID, mB.ID},
		}
		byID[mA.ID] = mA
		byID[mB.ID] = mB
		byID[cls.ID] = cls
		containers = append(containers, cls)
	}

	// Measure one container reading & fold size so we can configure a tight budget
	// holding at most ~2 containers even though maxEntries=1024.
	probeSrc := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Lookup:            func(id string) *entry.Entry { return byID[id] },
		CorrectionsLoaded: true,
	}
	sampleRR := ReadingFromEntriesResolved(probeSrc, containers[0].ID, []*entry.Entry{containers[0]}, settle.ClaimsContext{})
	sampleFold := settle.FoldForWire(sampleRR.Reading, sampleRR.Corrections, "2026-12-15", true)
	oneReadBytes := estimateResolvedReadingBytes(sampleRR)
	oneFoldBytes := estimateWireApplicabilityBytes(sampleFold)
	if oneReadBytes <= 0 || oneFoldBytes <= 0 {
		t.Fatalf("expected positive estimated sizes, got read=%d fold=%d", oneReadBytes, oneFoldBytes)
	}

	readBudget := oneReadBytes*2 + oneReadBytes/2
	foldBudget := oneFoldBytes*2 + oneFoldBytes/2
	rc := newClaimsReadCacheWithBudget(1024, readBudget, foldBudget, true)
	src := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Lookup:            func(id string) *entry.Entry { return byID[id] },
		CorrectionsLoaded: true,
		ReadCache:         rc,
	}

	for _, cls := range containers {
		rr := ReadingFromEntriesResolved(src, cls.ID, []*entry.Entry{cls}, settle.ClaimsContext{})
		_ = FoldForWireCached(src, cls.ID, rr.Reading, rr.Corrections, "2026-12-15", true)
	}

	rLen, fLen := rc.Len()
	rBytes, fBytes := rc.Bytes()
	if rBytes > readBudget || fBytes > foldBudget {
		t.Fatalf("byte budget exceeded: readings=%d/%d folds=%d/%d", rBytes, readBudget, fBytes, foldBudget)
	}
	if rLen == 0 || rLen > 2 || fLen == 0 || fLen > 2 {
		t.Fatalf("expected byte budget to evict down to [1,2] items despite maxEntries=1024, got readings=%d folds=%d", rLen, fLen)
	}

	// Oversized single entry (> readBudget) must be skipped without evicting existing entries.
	var bigMembers []string
	for i := 0; i < 8; i++ {
		m := makeLeaf(fmt.Sprintf("synth-bb-big-%d", i), fmt.Sprintf("project-bb-big-%d", i))
		byID[m.ID] = m
		bigMembers = append(bigMembers, m.ID)
	}
	bigCls := &entry.Entry{
		ID:      "synth-bb-huge-container",
		Facet:   entry.Workflow,
		Kind:    entry.KindRule,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "Synthetic oversized container",
		Members: bigMembers,
	}
	byID[bigCls.ID] = bigCls

	rLenBefore, _ := rc.Len()
	rBytesBefore, _ := rc.Bytes()
	_ = ReadingFromEntriesResolved(src, bigCls.ID, []*entry.Entry{bigCls}, settle.ClaimsContext{})
	rLenAfter, _ := rc.Len()
	rBytesAfter, _ := rc.Bytes()
	if rLenAfter != rLenBefore || rBytesAfter != rBytesBefore {
		t.Fatalf("oversized entry mutated cache state: len %d->%d bytes %d->%d", rLenBefore, rLenAfter, rBytesBefore, rBytesAfter)
	}
}
