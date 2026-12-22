package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
)

// Synthetic scale and cache regression tests: zero real names or private data.

func populateSyntheticScaleApp(t *testing.T, numEntries, numContacts int) *app {
	t.Helper()
	a := v4App(t)
	a.openOverview(a.c.St.Dir)
	a.openLedger(a.c.St.Dir)
	a.c.OnPublish = a.onPublish

	a.c.St.Lock()
	st := a.c.St.S
	st.ActiveDays = []string{"2026-11-28", "2026-11-29", "2026-11-30"}
	if st.Contacts == nil {
		st.Contacts = map[string]*entry.Contact{}
	}
	for i := 0; i < numContacts; i++ {
		who := fmt.Sprintf("person:synth-%04d", i)
		tier := entry.PortraitTierStandard
		if i < people.DefaultFocusLimit {
			tier = entry.PortraitTierFocus
		}
		ct := &entry.Contact{
			Person:       who,
			Name:         fmt.Sprintf("Synth Contact %04d", i),
			PortraitTier: tier,
			Ties:         map[string]int{"dm": max(1, 40-i/6), "group": 2},
			First:        "2026-10-01",
			Last:         "2026-11-29",
			Score:        1000 - i*3,
		}
		if i < 3 {
			ct.Aliases = []string{fmt.Sprintf("alias-s%d", i)}
		}
		st.Contacts[who] = ct
	}
	for i := 0; i < numEntries; i++ {
		id := fmt.Sprintf("se-%06d", i)
		if i%5 == 0 {
			pIdx := (i / 5) % numContacts
			who := fmt.Sprintf("person:synth-%04d", pIdx)
			st.Entries[id] = &entry.Entry{
				ID: id, Facet: entry.People, Person: who, Part: entry.PartFact, Type: "role",
				Grain: entry.Class, Text: fmt.Sprintf("Coordinates synthetic stream %d", i%19),
				Status: entry.Stable, Count: 2, Last: "2026-11-29",
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g", Day: "2026-11-29", Who: who, Quote: "q"}},
			}
		} else {
			st.Entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Text: fmt.Sprintf("Synthetic milestone fact %d", i),
				Status: entry.Stable, Count: 1, Last: "2026-11-29",
			}
		}
	}
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()

	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lg-synth-1"] = &ledger.LedgerRule{
			ID: "lg-synth-1", Kind: ledger.KindGuardrail, Scope: "global",
			Text: "Do not conflate leaf frost with overnight rain", Status: ledger.StatusActive,
			Origin: ledger.OriginSeedConfirmed, GuardrailExempt: true, EvidenceCount: 2,
			FirstSeen: "2026-11-20", LastEvidenceAt: "2026-11-29",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ledger update: %v", err)
	}
	pt := portrait.New("zh-Hans")
	pt.GeneratedAt = "2026-11-30T10:00:00Z"
	pt.Day = "2026-11-30"
	pt.BioOverview = "Synthetic orchard keeper focused on careful grafting."
	a.setPortrait(pt)
	return a
}

func TestMemorySourceSnapshotCacheAndInvalidation(t *testing.T) {
	a := populateSyntheticScaleApp(t, 20000, 250)

	// Page 1 populates the immutable snapshot cache; pages 2..5 and a full second 5-page pass
	// must trigger ZERO additional PersonPortraits builds.
	p := memsrc.Params{Contribution: memorySourceID, Limit: 200, ResidentBytes: 16384}
	t0 := time.Now()
	res0, _, err := a.memoryPage(p)
	if err != nil {
		t.Fatalf("memoryPage 0: %v", err)
	}
	if len(res0.Entries) == 0 || !res0.HasMore || res0.After == "" {
		t.Fatalf("memoryPage 0 unexpected result: entries=%d hasMore=%v", len(res0.Entries), res0.HasMore)
	}
	a.memCacheMu.RLock()
	buildsAfterPage1 := a.memCache.ppBuilds
	a.memCacheMu.RUnlock()
	if buildsAfterPage1 < 1 {
		t.Fatalf("expected at least 1 PersonPortraits build on cold snapshot, got %d", buildsAfterPage1)
	}

	p.After = res0.After
	for pageIdx := 1; pageIdx < 5; pageIdx++ {
		res, _, err := a.memoryPage(p)
		if err != nil {
			t.Fatalf("memoryPage %d: %v", pageIdx, err)
		}
		if len(res.Entries) == 0 {
			t.Fatalf("memoryPage %d returned 0 entries", pageIdx)
		}
		if !res.HasMore || res.After == "" {
			break
		}
		p.After = res.After
	}
	coldAndWarmDur := time.Since(t0)

	// Second 5-page pass on the warm snapshot should hit both extrasCache and memsrc poolCache.
	p = memsrc.Params{Contribution: memorySourceID, Limit: 200, ResidentBytes: 16384}
	tWarm := time.Now()
	for pageIdx := 0; pageIdx < 5; pageIdx++ {
		res, _, err := a.memoryPage(p)
		if err != nil {
			t.Fatalf("warm memoryPage %d: %v", pageIdx, err)
		}
		if !res.HasMore || res.After == "" {
			break
		}
		p.After = res.After
	}
	warmDur := time.Since(tWarm)
	a.memCacheMu.RLock()
	buildsAfterWarm := a.memCache.ppBuilds
	a.memCacheMu.RUnlock()
	if buildsAfterWarm != buildsAfterPage1 {
		t.Fatalf("warm pagination rebuilt PersonPortraits: got %d builds, want %d", buildsAfterWarm, buildsAfterPage1)
	}

	// Publishing a new state snapshot must invalidate the cache and rebuild cleanly.
	a.c.St.Lock()
	a.c.St.S.Entries["se-new-999999"] = &entry.Entry{
		ID: "se-new-999999", Facet: entry.People, Person: "person:synth-0000", Part: entry.PartFact,
		Grain: entry.Class, Text: "Added new project ownership", Status: entry.Stable, Count: 2, Last: "2026-11-30",
	}
	a.c.Publish()
	a.c.St.Unlock()
	// Publish also queues the debounced background refresh, which invalidates the caches again when it runs. Wait
	// for it, as populateSyntheticScaleApp does: a build it overtakes is rightly not cached, so a slow build (-race)
	// would otherwise not be counted.
	a.DrainPublish()

	if _, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, ResidentBytes: 16384}); err != nil {
		t.Fatalf("post-publish memoryPage: %v", err)
	}
	a.memCacheMu.RLock()
	buildsAfterPublish := a.memCache.ppBuilds
	a.memCacheMu.RUnlock()
	if buildsAfterPublish <= buildsAfterPage1 {
		t.Fatalf("expected PersonPortraits rebuild after Publish, got %d (before=%d)", buildsAfterPublish, buildsAfterPage1)
	}

	t.Logf("20k entries x 250 contacts: 5-page first=%v, 5-page warm=%v, builds=%d", coldAndWarmDur, warmDur, buildsAfterPublish)
}

func TestPeopleTabAndLedgerPageScaleLatency(t *testing.T) {
	a := populateSyntheticScaleApp(t, 20000, 250)
	trZh := trOf("zh-Hans", "zh-Hans")

	st, done := a.read()
	defer done()

	tPeople := time.Now()
	secs, _ := a.peopleTab(trZh, st, page{Tab: tabPeople})
	peopleDur := time.Since(tPeople)

	if len(secs) < 3 {
		t.Fatalf("peopleTab returned %d sections, want >= 3", len(secs))
	}
	foundStandard := false
	foundFoldNotice := false
	for _, s := range secs {
		if strings.Contains(s.Title, "Standard") {
			foundStandard = true
			for _, it := range s.Items {
				if strings.Contains(it.Text, "折叠显示前 30 位") {
					foundFoldNotice = true
				}
			}
		}
	}
	if !foundStandard || !foundFoldNotice {
		t.Fatalf("peopleTab missing Standard section (%v) or fold notice (%v)", foundStandard, foundFoldNotice)
	}

	tLedger1 := time.Now()
	v1 := a.ledgerPage(trZh, st)
	ledgerColdDur := time.Since(tLedger1)
	if v1 == nil || len(v1.Sections) < 3 {
		t.Fatalf("ledgerPage returned invalid view: %+v", v1)
	}

	tLedger2 := time.Now()
	_ = a.ledgerPage(trZh, st)
	ledgerWarmDur := time.Since(tLedger2)

	t.Logf("20k entries x 250 contacts UI latency: peopleTab=%v, ledgerCold=%v, ledgerWarm=%v", peopleDur, ledgerColdDur, ledgerWarmDur)
	if peopleDur > 5*time.Second {
		t.Fatalf("peopleTab exceeded 5s budget: %v", peopleDur)
	}
	if ledgerColdDur > 5*time.Second {
		t.Fatalf("ledgerPage exceeded 5s budget: %v", ledgerColdDur)
	}
}
