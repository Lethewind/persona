package store

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func TestEntryLookupCache_Over4096CapacityLRUAndFieldIntegrity(t *testing.T) {
	if defaultEntryLookupCacheCap < 16384 {
		t.Fatalf("defaultEntryLookupCacheCap = %d, want >= 16384", defaultEntryLookupCacheCap)
	}

	// Part 1: > 4,096 distinct cold entries stay resident in default EntryLookupCache
	// without thrashing on a second pass.
	const overCapCount = 4200
	coldEntries := make([]*entry.Entry, 0, overCapCount)
	for i := 0; i < overCapCount; i++ {
		id := fmt.Sprintf("synth-over4k-%05d", i)
		coldEntries = append(coldEntries, &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Dormant,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic rule %05d", i),
			First:  "2026-08-01",
			Last:   "2026-08-05",
			Count:  1,
		})
	}
	st4k := makeColdBatchFixture(t, coldEntries, nil)
	var coldLookups atomic.Int64
	var coldScans atomic.Int64
	st4k.S.ColdLookupHook = func(string) { coldLookups.Add(1) }
	st4k.S.ColdScanHook = func() { coldScans.Add(1) }

	lc, rel := AcquireScopedEntryLookupCache(st4k.S)
	defer rel()
	for i := 0; i < overCapCount; i++ {
		id := fmt.Sprintf("synth-over4k-%05d", i)
		if got := lc.Lookup(id); got == nil || got.ID != id {
			t.Fatalf("round 1 lookup(%s) = %+v, want entry", id, got)
		}
	}
	afterRound1 := coldLookups.Load()
	if afterRound1 != overCapCount {
		t.Fatalf("round 1 cold lookups = %d, want %d", afterRound1, overCapCount)
	}
	for i := 0; i < overCapCount; i++ {
		id := fmt.Sprintf("synth-over4k-%05d", i)
		if got := lc.Lookup(id); got == nil || got.ID != id {
			t.Fatalf("round 2 lookup(%s) = %+v, want entry", id, got)
		}
	}
	if coldLookups.Load() != afterRound1 {
		t.Fatalf("round 2 over %d cold entries triggered %d extra ReadAt lookups, want 0", overCapCount, coldLookups.Load()-afterRound1)
	}
	if coldScans.Load() != 0 {
		t.Fatalf("cold scans = %d, want 0 (sparse entries_index active)", coldScans.Load())
	}

	// Part 2: True LRU eviction order + concurrency safety.
	smallCold := make([]*entry.Entry, 0, 6)
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("synth-lru-cold-%02d", i)
		smallCold = append(smallCold, &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Dormant,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic small cold %02d", i),
			First:  "2026-08-01",
			Last:   "2026-08-05",
			Count:  1,
		})
	}
	stLRU := makeColdBatchFixture(t, smallCold, nil)
	var lruLookups atomic.Int64
	stLRU.S.ColdLookupHook = func(string) { lruLookups.Add(1) }

	lruCache := NewEntryLookupCacheWithCap(stLRU.S, 3)
	defer lruCache.Close()

	// Load 0, 1, 2; promote 0 to MRU; insert 3 -> evicts 1 (not 0).
	for i := 0; i < 3; i++ {
		_ = lruCache.Lookup(fmt.Sprintf("synth-lru-cold-%02d", i))
	}
	beforeTouch := lruLookups.Load()
	_ = lruCache.Lookup("synth-lru-cold-00")
	if lruLookups.Load() != beforeTouch {
		t.Fatalf("expected hit on synth-lru-cold-00")
	}
	_ = lruCache.Lookup("synth-lru-cold-03")
	before0 := lruLookups.Load()
	_ = lruCache.Lookup("synth-lru-cold-00")
	if lruLookups.Load() != before0 {
		t.Fatalf("MRU synth-lru-cold-00 was unexpectedly evicted")
	}
	before1 := lruLookups.Load()
	_ = lruCache.Lookup("synth-lru-cold-01")
	if lruLookups.Load() == before1 {
		t.Fatalf("LRU synth-lru-cold-01 should have been evicted")
	}

	// Concurrent -race stress on LRU hits, misses, and evictions.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				id := fmt.Sprintf("synth-lru-cold-%02d", (gid+i)%len(smallCold))
				if got := lruCache.Lookup(id); got == nil || got.ID != id {
					t.Errorf("concurrent lookup(%s) = %+v", id, got)
					return
				}
				if got := lruCache.Lookup(fmt.Sprintf("synth-lru-miss-%d", i%4)); got != nil {
					t.Errorf("concurrent miss returned %+v", got)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	// Part 3: Lightweight projection field integrity verification.
	ev := []entry.Evidence{{
		Source:       entry.SrcChat,
		Ref:          "chats/synth-proj-1",
		Day:          "2026-08-03",
		N:            7,
		Seq:          2,
		Who:          entry.WhoSelf,
		Role:         "user",
		Quote:        "Synthetic bulky inline quote that can be trimmed on scoped online cache",
		QuoteRef:     entry.QuoteRefFor("Synthetic bulky inline quote that can be trimmed on scoped online cache"),
		Workspace:    "project-omega",
		Space:        "space-main",
		SessionClass: entry.SessionDirectHuman,
		Authority:    entry.AuthDirectSelfStatement,
	}}
	claims := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-omega"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-proj-1", "2026-08-03", false,
		[]entry.ClaimCoord{{S: entry.SrcChat, Ws: "project-omega", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := claims.Observe(obs); err != nil {
		t.Fatal(err)
	}
	claims.SetSeen(ev)

	rich := &entry.Entry{
		ID:                 "synth-rich-cold",
		Facet:              entry.Workflow,
		Kind:               entry.KindRule,
		Grain:              entry.Class,
		Status:             entry.Dormant,
		Origin:             entry.Behavior,
		Text:               "Synthetic rich cold entry",
		First:              "2026-08-01",
		Last:               "2026-08-05",
		Count:              2,
		Vt:                 &entry.ValidTime{F: "2026-08-01", T: "2026-12-31", P: entry.VTPrecDay, B: entry.VTBasisStated},
		ValidFrom:          "2026-08-01",
		Sensitive:          "finance",
		Person:             "person:synth-p1",
		Members:            []string{"synth-member-a"},
		Scopes:             []entry.Scope{{Kind: entry.ScopeProject, Name: "project-omega"}},
		Leverage:           &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
		Claims:             claims,
		Evidence:           ev,
		Export:             &entry.ExportText{Text: "Large cached export text", Basis: "deadbeef"},
		ObservedSceneTypes: []string{"scene-a", "scene-b"},
		ObservedUserWeeks:  []string{"2026-W31"},
		ActiveDays:         []string{"2026-08-01", "2026-08-03"},
		Situations:         []string{"during release freeze", "during schema migration"},
	}
	stRich := makeColdBatchFixture(t, []*entry.Entry{rich}, nil)
	scoped, relScoped := AcquireScopedEntryLookupCache(stRich.S)
	defer relScoped()

	got := scoped.Lookup(rich.ID)
	if got == nil {
		t.Fatalf("expected rich cold entry from scoped cache")
	}
	if got.Claims == nil {
		t.Fatal("Claims stripped unexpectedly")
	}
	if ok, reason := got.Claims.ReadableFor(got.Evidence); !ok {
		t.Fatalf("Claims.ReadableFor failed after projection: reason=%q", reason)
	}
	if !reflect.DeepEqual(got.Members, rich.Members) || got.Person != rich.Person || got.Sensitive != rich.Sensitive {
		t.Fatalf("Members/Person/Sensitive corrupted: %+v", got)
	}
	if !reflect.DeepEqual(got.Situations, rich.Situations) {
		t.Fatalf("Situations stripped unexpectedly: got=%v want=%v", got.Situations, rich.Situations)
	}
	if got.Vt == nil || got.Vt.F != "2026-08-01" || got.Vt.T != "2026-12-31" || got.ValidFrom != "2026-08-01" {
		t.Fatalf("ValidTime corrupted: vt=%+v validFrom=%q", got.Vt, got.ValidFrom)
	}
	if !reflect.DeepEqual(got.Scopes, rich.Scopes) || got.Leverage == nil || got.Leverage.Reach != entry.ReachCrossProject {
		t.Fatalf("Scopes/Leverage corrupted: scopes=%+v lev=%+v", got.Scopes, got.Leverage)
	}
	if len(got.Evidence) != 1 || got.Evidence[0].Day != "2026-08-03" || got.Evidence[0].Source != entry.SrcChat || got.Evidence[0].QuoteRef != ev[0].QuoteRef {
		t.Fatalf("Evidence provenance corrupted: %+v", got.Evidence)
	}
	if got.Evidence[0].Quote != "" {
		t.Fatalf("expected redundant/inline Evidence.Quote stripped on scoped cache, got %q", got.Evidence[0].Quote)
	}
	if got.Export != nil || got.ActiveDays != nil || got.ObservedSceneTypes != nil || got.ObservedUserWeeks != nil {
		t.Fatalf("expected unused bulky fields trimmed: export=%+v activeDays=%v", got.Export, got.ActiveDays)
	}

	// Verify offline NewEntryLookupCache also preserves Situations.
	offlineCache := NewEntryLookupCache(stRich.S)
	defer offlineCache.Close()
	if gotOff := offlineCache.Lookup(rich.ID); gotOff == nil || !reflect.DeepEqual(gotOff.Situations, rich.Situations) {
		t.Fatalf("offline EntryLookupCache lost Situations: got=%v want=%v", gotOff, rich.Situations)
	}

	// Part 4: cold Persona self-fact with inline Quote and empty QuoteRef must
	// retain ev.HasQuote()==true, entry.SelfFact()==true, and identical
	// ReadClaimsMembers Place.Value==TriUnlimited via AcquireScopedEntryLookupCache.
	const inlineSelfQuote = "Synthetic inline self-role statement without externalized quote ref"
	selfFactCold := &entry.Entry{
		ID:       "synth-cold-self-fact",
		Facet:    entry.Persona,
		Type:     "role",
		Grain:    entry.Action,
		Status:   entry.Dormant,
		Origin:   entry.Behavior,
		Text:     "Synthetic user role self-fact",
		First:    "2026-08-01",
		Last:     "2026-08-01",
		Count:    1,
		Leverage: &entry.Leverage{Reach: entry.ReachOneOff},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/synth-self-fact-1",
			Day:          "2026-08-01",
			Who:          entry.WhoSelf,
			Role:         "user",
			Workspace:    "project-alpha",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
			Quote:        inlineSelfQuote,
			QuoteRef:     "",
		}},
	}
	stSelf := makeColdBatchFixture(t, []*entry.Entry{selfFactCold}, nil)
	bareCold := stSelf.S.ColdEntryByID(selfFactCold.ID)
	if bareCold == nil || !entry.SelfFact(bareCold) {
		t.Fatalf("baseline bare ColdEntryByID expected SelfFact=true, got %+v", bareCold)
	}
	scopedSelf, relSelf := AcquireScopedEntryLookupCache(stSelf.S)
	defer relSelf()
	cachedCold := scopedSelf.Lookup(selfFactCold.ID)
	if cachedCold == nil {
		t.Fatal("scopedSelf.Lookup returned nil")
	}
	if cachedCold.Evidence[0].Quote != "" {
		t.Fatalf("expected inline Quote stripped on scoped cache, got %q", cachedCold.Evidence[0].Quote)
	}
	if wantRef := entry.QuoteRefFor(inlineSelfQuote); cachedCold.Evidence[0].QuoteRef != wantRef {
		t.Fatalf("expected backfilled QuoteRef=%q, got %q", wantRef, cachedCold.Evidence[0].QuoteRef)
	}
	if !cachedCold.Evidence[0].HasQuote() || !entry.SelfFact(cachedCold) {
		t.Fatalf("scoped cold self-fact lost quote/SelfFact invariant: HasQuote=%v SelfFact=%v, want true/true", cachedCold.Evidence[0].HasQuote(), entry.SelfFact(cachedCold))
	}
	bareRead := settle.ReadClaimsMembers([]settle.ClaimsMember{{ID: bareCold.ID, Entry: bareCold, Born: entry.ClaimBirthChannel(bareCold)}}, settle.ClaimsContext{ID: "synth-container"})
	cachedRead := settle.ReadClaimsMembers([]settle.ClaimsMember{{ID: cachedCold.ID, Entry: cachedCold, Born: entry.ClaimBirthChannel(cachedCold)}}, settle.ClaimsContext{ID: "synth-container"})
	if len(bareRead.Groups) == 0 || len(cachedRead.Groups) == 0 {
		t.Fatalf("expected non-empty groups: bare=%d cached=%d", len(bareRead.Groups), len(cachedRead.Groups))
	}
	if cachedRead.Groups[0].App.Place.Value != bareRead.Groups[0].App.Place.Value || cachedRead.Groups[0].App.Place.Value != settle.TriUnlimited {
		t.Fatalf("ReadClaimsMembers Place.Value diverged: cached=%q bare=%q want=%q",
			cachedRead.Groups[0].App.Place.Value, bareRead.Groups[0].App.Place.Value, settle.TriUnlimited)
	}
}

func TestQuoteSidecarCompactKeyVariableFallbackAndMissNegativeCache(t *testing.T) {
	dir := t.TempDir()
	qPath := filepath.Join(dir, QuotesSidecarFile)
	qs := NewQuoteSidecar(qPath)
	defer func() { _ = qs.Close() }()

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	qs.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	stdQuote1 := "Synthetic standard 12-byte ref quote alpha"
	stdRef1 := entry.QuoteRefFor(stdQuote1)
	stdQuote2 := "Synthetic standard 12-byte ref quote beta"
	stdRef2 := entry.QuoteRefFor(stdQuote2)
	shortKey := "k1"
	shortQuote := "Synthetic short variable key quote"
	longKey := "synthetic-variable-length-key-0001"
	longQuote := "Synthetic long variable key quote"

	if added, err := qs.AppendBatch(map[string]string{
		stdRef1:  stdQuote1,
		stdRef2:  stdQuote2,
		shortKey: shortQuote,
		longKey:  longQuote,
	}); err != nil || added != 4 {
		t.Fatalf("AppendBatch: added=%d err=%v", added, err)
	}

	// Verify 12-byte refs live in zero-pointer spans12 and variable-length keys live in spansOther.
	qs.mu.RLock()
	if qs.idx == nil || len(qs.idx.spans12) != 2 || len(qs.idx.spansOther) != 2 {
		qs.mu.RUnlock()
		t.Fatalf("unexpected compact index split: idx=%+v", qs.idx)
	}
	qs.mu.RUnlock()

	for k, want := range map[string]string{
		stdRef1:  stdQuote1,
		stdRef2:  stdQuote2,
		shortKey: shortQuote,
		longKey:  longQuote,
	} {
		got, ok, err := qs.Lookup(k)
		if err != nil || !ok || got != want {
			t.Fatalf("Lookup(%q) = (%q, %v, %v), want (%q, true, nil)", k, got, ok, err, want)
		}
	}

	// Span miss negative cache: first miss stats once, next 50 misses within statInterval do 0 os.Stat calls.
	missKey := entry.QuoteRefFor("Synthetic absent quote key")
	statsBeforeMiss := qs.statCount.Load()
	if _, ok, err := qs.Lookup(missKey); err != nil || ok {
		t.Fatalf("first miss Lookup = (%v, %v), want (false, nil)", ok, err)
	}
	statsAfterFirst := qs.statCount.Load()
	if statsAfterFirst-statsBeforeMiss != 1 {
		t.Fatalf("first miss stat delta = %d, want 1", statsAfterFirst-statsBeforeMiss)
	}
	for i := 0; i < 50; i++ {
		if _, ok, err := qs.Lookup(missKey); err != nil || ok {
			t.Fatalf("repeat miss %d Lookup = (%v, %v), want (false, nil)", i, ok, err)
		}
	}
	if qs.statCount.Load() != statsAfterFirst {
		t.Fatalf("repeated misses within statInterval triggered %d extra os.Stat calls, want 0", qs.statCount.Load()-statsAfterFirst)
	}

	// AppendBatch of a previously missed key clears its negative cache entry immediately.
	lateQuote := "Synthetic absent quote key"
	if added, err := qs.AppendBatch(map[string]string{missKey: lateQuote}); err != nil || added != 1 {
		t.Fatalf("AppendBatch late quote: added=%d err=%v", added, err)
	}
	if got, ok, err := qs.Lookup(missKey); err != nil || !ok || got != lateQuote {
		t.Fatalf("Lookup after AppendBatch of previously missed key = (%q, %v, %v), want (%q, true, nil)", got, ok, err, lateQuote)
	}

	// Another miss, then Invalidate() must clear the negative cache and pick up out-of-band file writes.
	oobQuote := "Synthetic out-of-band quote written before invalidate"
	oobKey := entry.QuoteRefFor(oobQuote)
	if _, ok, err := qs.Lookup(oobKey); err != nil || ok {
		t.Fatalf("pre-oob miss Lookup = (%v, %v), want (false, nil)", ok, err)
	}
	f, err := os.OpenFile(qPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(f, "{\"k\":%q,\"q\":%q}\n", oobKey, oobQuote); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// Still cached as miss within statInterval before Invalidate.
	if _, ok, err := qs.Lookup(oobKey); err != nil || ok {
		t.Fatalf("expected throttled miss before Invalidate/interval expiry, got ok=%v err=%v", ok, err)
	}
	qs.Invalidate()
	if got, ok, err := qs.Lookup(oobKey); err != nil || !ok || got != oobQuote {
		t.Fatalf("Lookup after Invalidate = (%q, %v, %v), want (%q, true, nil)", got, ok, err, oobQuote)
	}

	// Advancing clock past statInterval also refreshes negative cache for out-of-band writes.
	oob2Quote := "Synthetic out-of-band quote after interval expiry"
	oob2Key := entry.QuoteRefFor(oob2Quote)
	if _, ok, err := qs.Lookup(oob2Key); err != nil || ok {
		t.Fatalf("pre-oob2 miss = (%v, %v)", ok, err)
	}
	f2, err := os.OpenFile(qPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(f2, "{\"k\":%q,\"q\":%q}\n", oob2Key, oob2Quote); err != nil {
		_ = f2.Close()
		t.Fatal(err)
	}
	if err := f2.Close(); err != nil {
		t.Fatal(err)
	}
	advance(2 * quoteSidecarStatInterval)
	if got, ok, err := qs.Lookup(oob2Key); err != nil || !ok || got != oob2Quote {
		t.Fatalf("Lookup after statInterval expiry = (%q, %v, %v), want (%q, true, nil)", got, ok, err, oob2Quote)
	}

	// Concurrent -race stress across hits, misses, and variable-length keys.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				switch (gid + i) % 4 {
				case 0:
					if got, ok, err := qs.Lookup(stdRef1); err != nil || !ok || got != stdQuote1 {
						t.Errorf("concurrent stdRef1: (%q, %v, %v)", got, ok, err)
						return
					}
				case 1:
					if got, ok, err := qs.Lookup(shortKey); err != nil || !ok || got != shortQuote {
						t.Errorf("concurrent shortKey: (%q, %v, %v)", got, ok, err)
						return
					}
				case 2:
					if got, ok, err := qs.Lookup(longKey); err != nil || !ok || got != longQuote {
						t.Errorf("concurrent longKey: (%q, %v, %v)", got, ok, err)
						return
					}
				default:
					if _, ok, err := qs.Lookup(fmt.Sprintf("absent-key-%d", i%3)); err != nil || ok {
						t.Errorf("concurrent miss: (%v, %v)", ok, err)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
