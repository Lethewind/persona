package curate

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
)

func synthGardenObsEntry(text, ref, day string, scopes []entry.Scope, durable bool, vt *entry.ValidTime) *entry.Entry {
	var flags []string
	if durable {
		flags = []string{flagDurable}
	}
	return &entry.Entry{
		Facet:         entry.Interaction,
		Grain:         entry.Action,
		Text:          text,
		Domain:        entry.Life,
		Scopes:        scopes,
		Vt:            vt,
		Origin:        entry.Behavior,
		OriginVersion: "daily/21@rules/5",
		Flags:         flags,
		Evidence: []entry.Evidence{{
			Source:       entry.SrcChat,
			Ref:          ref,
			Day:          day,
			N:            1,
			Seq:          1,
			Speaker:      "gardener",
			Who:          entry.WhoSelf,
			Role:         "user",
			Quote:        text,
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
			Workspace:    "garden-ws",
			Space:        "greenhouse",
		}},
	}
}

func TestClaimsObservePerSightingDurableSplitsGroups(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	id1 := c.Observe(synthGardenObsEntry("close greenhouse vents before frost", "chats/garden-1", "2026-12-01", sc, true, nil), "r1")
	id2 := c.Observe(synthGardenObsEntry("close greenhouse vents before frost", "chats/garden-2", "2026-12-02", sc, false, nil), "r2")
	if id1 == "" || id1 != id2 {
		t.Fatalf("expected merge into same entry, got id1=%q id2=%q", id1, id2)
	}
	e := c.St.S.Entries[id1]
	if e.Claims == nil {
		t.Fatal("expected Claims populated")
	}
	if ok, why := e.Claims.ReadableFor(e.Evidence); !ok {
		t.Fatalf("Claims not readable: %s", why)
	}
	if len(e.Claims.G) != 2 {
		t.Fatalf("expected 2 distinct groups (durable vs non-durable), got %d: %+v", len(e.Claims.G), e.Claims.G)
	}
	var sawLtTrue, sawLtFalse bool
	for _, g := range e.Claims.G {
		if g.K.T != nil && g.K.T.Lt {
			sawLtTrue = true
		} else {
			sawLtFalse = true
		}
	}
	if !sawLtTrue || !sawLtFalse {
		t.Fatalf("expected one group with t.lt=true and one without, got %+v", e.Claims.G)
	}

	// Event replay must reproduce Claims byte-for-byte.
	evs, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	assertClaimsByteEqual(t, "durable split replay", replayed[id1].Claims, e.Claims)
}

func TestClaimsLegacyFreezeDurableFlagStaysConservativeUntilDirectDurableSighting(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	// Seed a legacy entry with durable flag and Claims == nil (pre-claims store).
	text := "keep potting soil dry over winter"
	id := EntryID(entry.Interaction, entry.Action, text, "")
	legacy := &entry.Entry{
		ID:            id,
		Facet:         entry.Interaction,
		Grain:         entry.Action,
		Text:          text,
		Domain:        entry.Life,
		Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}},
		First:         "2026-11-01",
		Last:          "2026-11-01",
		Count:         1,
		Status:        entry.Stable,
		Origin:        entry.Behavior,
		OriginVersion: "daily/20@rules/5",
		Flags:         []string{flagDurable},
		Updated:       "2026-11-01T08:00:00Z",
		Evidence: []entry.Evidence{{
			Source:       entry.SrcChat,
			Ref:          "chats/garden-old",
			Day:          "2026-11-01",
			N:            1,
			Speaker:      "gardener",
			Who:          entry.WhoSelf,
			Role:         "user",
			Quote:        text,
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
			Workspace:    "garden-ws",
			Space:        "greenhouse",
		}},
	}
	c.St.S.Entries[id] = legacy

	// 1. Verify legacy freeze alone produces a legacy group with t.lt == false and NOT time-unlimited.
	frozen, err := entry.LegacyClaims(legacy, entry.ClaimBirthChannel(legacy))
	if err != nil {
		t.Fatalf("LegacyClaims: %v", err)
	}
	if len(frozen.G) != 1 || frozen.G[0].K.Ss != entry.ClaimLegacy || frozen.G[0].K.D {
		t.Fatalf("unexpected frozen legacy group: %+v", frozen.G)
	}
	if frozen.G[0].K.T != nil && frozen.G[0].K.T.Lt {
		t.Fatalf("legacy frozen group must NOT set t.lt=true from sticky durable flag: %+v", frozen.G[0].K.T)
	}
	rFrozen := settle.ReadEntryClaims(legacy, frozen, "", settle.ClaimsContext{ID: id})
	if len(rFrozen.Groups) != 1 || rFrozen.Groups[0].Input.TimeUnlimitedStated {
		t.Fatalf("legacy frozen group with durable flag must not read as TimeUnlimitedStated: %+v", rFrozen.Groups)
	}

	// 2. Subsequent direct durable sighting triggers legacy freeze + adds a new group with t.lt=true and d=true.
	gotID := c.Observe(synthGardenObsEntry(text, "chats/garden-new", "2026-12-06", []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}, true, nil), "r1")
	if gotID != id {
		t.Fatalf("got id=%q want %q", gotID, id)
	}
	e := c.St.S.Entries[id]
	if ok, why := e.Claims.ReadableFor(e.Evidence); !ok {
		t.Fatalf("Claims not readable after freeze+observe: %s", why)
	}
	if len(e.Claims.G) != 2 {
		t.Fatalf("expected 2 groups (1 legacy + 1 new direct durable), got %d", len(e.Claims.G))
	}
	rAfter := settle.ReadEntryClaims(e, e.Claims, "", settle.ClaimsContext{ID: id})
	var legacyHasUnlimited, newHasUnlimited bool
	for _, gr := range rAfter.Groups {
		if gr.Group.K.Ss == entry.ClaimLegacy {
			legacyHasUnlimited = gr.Input.TimeUnlimitedStated
		} else {
			if gr.Group.K.T == nil || !gr.Group.K.T.Lt || !gr.Group.K.D {
				t.Fatalf("new group expected lt=true and d=true, got %+v", gr.Group.K)
			}
			newHasUnlimited = gr.Input.TimeUnlimitedStated
		}
	}
	if legacyHasUnlimited {
		t.Fatal("legacy group must not be TimeUnlimitedStated")
	}
	if !newHasUnlimited {
		t.Fatal("new direct durable group must read as TimeUnlimitedStated")
	}
}

func TestClaimsExpiredRetiredAcceptsSightingWithoutRevivingAndTombstonesDrop(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	expiredID := c.Observe(synthGardenObsEntry(
		"water seed trays twice daily",
		"chats/garden-spring",
		"2026-11-01",
		sc,
		false,
		&entry.ValidTime{F: "2026-11-01", T: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
	), "r1")
	expEntry := c.St.S.Entries[expiredID]
	expEntry.Status = entry.Retired
	expEntry.ValidTo = "2026-12-01"

	// New sighting with extended end date hits expired-retired entry:
	// Observe returns "" (no revival), Status/ValidTo stay unchanged, Claims records the new group.
	retID := c.Observe(synthGardenObsEntry(
		"water seed trays twice daily",
		"chats/garden-winter",
		"2026-12-06",
		sc,
		false,
		&entry.ValidTime{F: "2026-12-06", T: "2026-12-31", P: entry.VTPrecDay, B: entry.VTBasisStated},
	), "r2")
	if retID != "" {
		t.Fatalf("expired-retired Observe must return \"\" (not revive), got %q", retID)
	}
	after := c.St.S.Entries[expiredID]
	if after.Status != entry.Retired || after.ValidTo != "2026-12-01" || after.Live() {
		t.Fatalf("expired-retired entry was revived: status=%s validTo=%q live=%v", after.Status, after.ValidTo, after.Live())
	}
	if after.Claims == nil || len(after.Claims.G) != 2 {
		t.Fatalf("expected 2 groups on expired-retired entry, got %+v", after.Claims)
	}
	if !after.Claims.HasUnitDay("chats/garden-winter", "2026-12-06") {
		t.Fatal("expired-retired entry did not record new sighting in Claims")
	}
	if ok, why := after.Claims.ReadableFor(after.Evidence); !ok {
		t.Fatalf("expired-retired Claims not readable: %s", why)
	}

	// Deleted and marked-wrong tombstones MUST still drop completely.
	delID := c.Observe(synthGardenObsEntry("remove wilted basil stems", "chats/garden-del", "2026-11-01", sc, false, nil), "r3")
	c.St.S.Entries[delID].Deleted = true
	delBefore, _ := json.Marshal(c.St.S.Entries[delID].Claims)
	if got := c.Observe(synthGardenObsEntry("remove wilted basil stems", "chats/garden-del2", "2026-12-06", sc, false, nil), "r4"); got != "" {
		t.Fatalf("deleted entry must return \"\", got %q", got)
	}
	delAfter, _ := json.Marshal(c.St.S.Entries[delID].Claims)
	if string(delBefore) != string(delAfter) {
		t.Fatal("deleted tombstone must not accept new claims")
	}

	wrongID := c.Observe(synthGardenObsEntry("label herb jars with chalk", "chats/kitchen-w1", "2026-11-01", sc, false, nil), "r5")
	c.St.S.Entries[wrongID].Verdicts = append(c.St.S.Entries[wrongID].Verdicts, entry.Verdict{Mark: "wrong", At: "2026-11-02T00:00:00Z", By: "user"})
	wrongBefore, _ := json.Marshal(c.St.S.Entries[wrongID].Claims)
	if got := c.Observe(synthGardenObsEntry("label herb jars with chalk", "chats/kitchen-w2", "2026-12-06", sc, false, nil), "r6"); got != "" {
		t.Fatalf("wrong-marked entry must return \"\", got %q", got)
	}
	wrongAfter, _ := json.Marshal(c.St.S.Entries[wrongID].Claims)
	if string(wrongBefore) != string(wrongAfter) {
		t.Fatal("wrong-marked tombstone must not accept new claims")
	}
}

func TestClaimsRejectOutOfDomainKeyAndKeepSticky(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "ReadingRoom"}}
	id := c.Observe(synthGardenObsEntry("stack library periodicals by month", "chats/library-1", "2026-12-01", sc, false, nil), "r1")
	if id == "" {
		t.Fatal("initial observe failed")
	}
	// Second sighting carries an out-of-domain date string ("next-friday").
	bad := synthGardenObsEntry("stack library periodicals by month", "chats/library-2", "2026-12-02", sc, false, &entry.ValidTime{T: "next-friday"})
	c.Observe(bad, "r2")

	e := c.St.S.Entries[id]
	if e.Claims == nil || !e.Claims.Rejected() {
		t.Fatalf("expected Claims.Rejected()==true after out-of-domain date, got %+v", e.Claims)
	}
	if ok, why := e.Claims.ReadableFor(e.Evidence); ok || why != entry.ClaimsUnreadableRejected {
		t.Fatalf("ReadableFor = (%v, %q), want (false, %q)", ok, why, entry.ClaimsUnreadableRejected)
	}
	if e.Claims.HasUnit("chats/library-2") {
		t.Fatal("refused sighting must not join any group")
	}

	// Event replay preserves the sticky rejected mark.
	evs, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	if !replayed[id].Claims.Rejected() {
		t.Fatal("replayed Claims lost sticky rejected mark")
	}
}

func TestClaimsMergeUnionsBothEntriesAndReplaysIdentically(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	idA := c.Observe(synthGardenObsEntry("sort pantry jars by spice family", "chats/kitchen-a", "2026-12-01", []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}}, false, nil), "r1")
	idB := c.Observe(synthGardenObsEntry("group kitchen spice jars by type", "chats/kitchen-b", "2026-12-02", []entry.Scope{{Kind: entry.ScopeProject, Name: "Bakehouse"}}, true, nil), "r2")
	if err := c.Merge(idB, idA, "same pantry habit", "r3"); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	into := c.St.S.Entries[idA]
	if into.Claims == nil || len(into.Claims.G) != 2 {
		t.Fatalf("expected 2 merged groups on into, got %+v", into.Claims)
	}
	if ok, why := into.Claims.ReadableFor(into.Evidence); !ok {
		t.Fatalf("merged Claims not readable: %s", why)
	}
	if !into.Claims.HasUnitDay("chats/kitchen-a", "2026-12-01") || !into.Claims.HasUnitDay("chats/kitchen-b", "2026-12-02") {
		t.Fatal("merged Claims missing sightings from either entry")
	}

	evs, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	assertClaimsByteEqual(t, "Merge replay", replayed[idA].Claims, into.Claims)
}

func TestClaimsTrim60KeepsAllUnitsAndNeverDecreasesCount(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	var id string
	for i := 1; i <= 65; i++ {
		month := 10
		dayNum := i
		if i > 31 {
			month = 11
			dayNum = i - 31
		}
		if dayNum > 30 {
			month = 12
			dayNum -= 30
		}
		day := fmt.Sprintf("2026-%02d-%02d", month, dayNum)
		ref := fmt.Sprintf("chats/garden-%03d", i)
		id = c.Observe(synthGardenObsEntry("record greenhouse humidity each morning", ref, day, sc, false, nil), "r-trim")
	}
	e := c.St.S.Entries[id]
	if len(e.Evidence) != maxEvidence {
		t.Fatalf("Evidence len = %d, want %d (trimmed)", len(e.Evidence), maxEvidence)
	}
	if e.Count != 65 {
		t.Fatalf("Count dropped on 60-line trim: got %d, want 65", e.Count)
	}
	if e.Claims == nil || len(e.Claims.G) != 1 || e.Claims.G[0].Sightings() != 65 {
		t.Fatalf("Claims lost sightings after 60-line trim: %+v", e.Claims)
	}
	if !e.Claims.HasUnit("chats/garden-001") || !e.Claims.HasUnit("chats/garden-065") {
		t.Fatal("Claims must keep trimmed early unit alongside latest unit")
	}
	if ok, why := e.Claims.ReadableFor(e.Evidence); !ok {
		t.Fatalf("Claims not readable after 60-line trim: %s", why)
	}
}

func TestClaimsBirthChannelAboutMeSetsDirectFromRows(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	aboutEntry := &entry.Entry{
		Facet:         entry.Persona,
		Grain:         entry.Action,
		Text:          "prefer ceramic pots over plastic planters for indoor herbs",
		Domain:        entry.Life,
		Scopes:        []entry.Scope{{Kind: entry.ScopeGlobal}},
		Origin:        entry.SelfReport,
		OriginVersion: "about/1",
		Flags:         []string{flagDurable},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAbout,
			Ref:          "about/me",
			Day:          "2026-12-06",
			N:            1,
			Seq:          1,
			Speaker:      "gardener",
			Who:          entry.WhoSelf,
			Role:         "user",
			Quote:        "prefer ceramic pots over plastic planters for indoor herbs",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
		}},
	}
	id := c.Observe(aboutEntry, "r-about")
	if id == "" {
		t.Fatal("Observe on about-me entry returned empty id")
	}
	got := c.St.S.Entries[id]
	if got.Claims == nil || len(got.Claims.G) != 1 {
		t.Fatalf("expected 1 claim group on about-me entry, got %+v", got.Claims)
	}
	g := got.Claims.G[0]
	if g.K.B != entry.ClaimBornAboutMe {
		t.Fatalf("expected b=%q, got %q", entry.ClaimBornAboutMe, g.K.B)
	}
	if !g.K.D {
		t.Fatalf("about-me entry with direct self row must set d=true, got %+v", g.K)
	}
	if g.K.T == nil || !g.K.T.Lt {
		t.Fatalf("durable about-me sighting must set t.lt=true, got %+v", g.K.T)
	}
	reading := settle.ReadEntryClaims(got, got.Claims, entry.ClaimBornAboutMe, settle.ClaimsContext{ID: id})
	if len(reading.Groups) != 1 || !reading.Groups[0].Input.TimeUnlimitedStated {
		t.Fatalf("direct durable about-me group must read as TimeUnlimitedStated=true, got %+v", reading.Groups)
	}
}

func TestClaimsForcedRereadFreezesLegacyAndForgetsMarkedUnitDay(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	// Case 1: legacy entry (Claims == nil) holding U@D plus an earlier day U2@D2.
	text1 := "cover tender lettuce beds before frost"
	id1 := EntryID(entry.Interaction, entry.Action, text1, "")
	c.St.S.Entries[id1] = &entry.Entry{
		ID:            id1,
		Facet:         entry.Interaction,
		Grain:         entry.Action,
		Text:          text1,
		Domain:        entry.Life,
		Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}},
		First:         "2026-12-01",
		Last:          "2026-12-06",
		Count:         2,
		Status:        entry.Stable,
		Origin:        entry.Behavior,
		OriginVersion: "daily/20@rules/5",
		Updated:       "2026-12-06T08:00:00Z",
		Evidence: []entry.Evidence{
			{
				Source:       entry.SrcChat,
				Ref:          "chats/garden-prev",
				Day:          "2026-12-01",
				N:            1,
				Who:          entry.WhoSelf,
				Role:         "user",
				SessionClass: entry.SessionDirectHuman,
				Space:        "greenhouse",
			},
			{
				Source:       entry.SrcChat,
				Ref:          "chats/garden-rerun",
				Day:          "2026-12-06",
				N:            2,
				Who:          entry.WhoSelf,
				Role:         "user",
				SessionClass: entry.SessionDirectHuman,
				Space:        "greenhouse",
			},
		},
	}

	// Case 2: legacy entry (Claims == nil) holding ONLY U@D with Count=1 (Tr=0).
	text2 := "rinse terracotta saucers weekly"
	id2 := EntryID(entry.Interaction, entry.Action, text2, "")
	c.St.S.Entries[id2] = &entry.Entry{
		ID:            id2,
		Facet:         entry.Interaction,
		Grain:         entry.Action,
		Text:          text2,
		Domain:        entry.Life,
		Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}},
		First:         "2026-12-06",
		Last:          "2026-12-06",
		Count:         1,
		Status:        entry.Stable,
		Origin:        entry.Behavior,
		OriginVersion: "daily/20@rules/5",
		Updated:       "2026-12-06T08:00:00Z",
		Evidence: []entry.Evidence{{
			Source:       entry.SrcChat,
			Ref:          "chats/garden-rerun",
			Day:          "2026-12-06",
			N:            3,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Space:        "greenhouse",
		}},
	}

	c.St.S.ForceReruns = []string{"2026-12-06"}
	c.beginDailyClaimsReread("2026-12-06", "daily/21", "rules/5", "daily-force-1")
	c.forgetClaimsForUnitDayOnce("chats/garden-rerun", "2026-12-06")

	// Re-observe both entries from chats/garden-rerun@2026-12-06 under changed scope Bakehouse.
	newScope := []entry.Scope{{Kind: entry.ScopeProject, Name: "Bakehouse"}}
	c.Observe(synthGardenObsEntry(text1, "chats/garden-rerun", "2026-12-06", newScope, false, nil), "daily-force-1")
	c.Observe(synthGardenObsEntry(text2, "chats/garden-rerun", "2026-12-06", newScope, false, nil), "daily-force-1")
	c.finishClaimsReread()

	got1 := c.St.S.Entries[id1]
	if ok, why := got1.Claims.ReadableFor(got1.Evidence); !ok {
		t.Fatalf("case 1 Claims not readable: %s", why)
	}
	if len(got1.Claims.G) != 2 {
		t.Fatalf("case 1 expected 2 groups (degraded legacy + new Bakehouse), got %+v", got1.Claims.G)
	}
	rerunGroupCount := 0
	var sawLegacyDegraded bool
	for _, g := range got1.Claims.G {
		hasRerun := false
		for _, u := range g.U {
			if u.R == "chats/garden-rerun" {
				hasRerun = true
			}
		}
		if g.K.Ss == entry.ClaimLegacy {
			if !g.Dg {
				t.Fatalf("case 1 legacy group must be marked dg=true, got %+v", g)
			}
			if hasRerun {
				t.Fatalf("case 1 legacy group must not retain forgotten U@D: %+v", g)
			}
			sawLegacyDegraded = true
		} else if hasRerun {
			rerunGroupCount++
			if len(g.K.Sc) != 1 || g.K.Sc[0].N != "bakehouse" {
				t.Fatalf("case 1 new group expected bakehouse scope, got %+v", g.K)
			}
		}
	}
	if !sawLegacyDegraded || rerunGroupCount != 1 {
		t.Fatalf("case 1 unexpected groups: sawLegacyDegraded=%v rerunGroupCount=%d groups=%+v", sawLegacyDegraded, rerunGroupCount, got1.Claims.G)
	}

	got2 := c.St.S.Entries[id2]
	if ok, why := got2.Claims.ReadableFor(got2.Evidence); !ok {
		t.Fatalf("case 2 Claims not readable: %s", why)
	}
	if len(got2.Claims.G) != 1 || got2.Claims.G[0].K.Ss == entry.ClaimLegacy || got2.Claims.G[0].K.Sc[0].N != "bakehouse" {
		t.Fatalf("case 2 expected only new Bakehouse group (empty legacy group dropped), got %+v", got2.Claims.G)
	}
}

func TestClaimsNonUnitSightingSyncsSeenAndReplaysIdentically(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "ReadingRoom"}}
	id := c.Observe(synthGardenObsEntry("dust wooden bookshelves on Sundays", "chats/library-1", "2026-12-01", sc, false, nil), "r1")
	if id == "" {
		t.Fatal("initial Observe failed")
	}

	// Sighting with empty Ref cannot enter the unit layer, yet mutates Evidence.
	noRef := &entry.Entry{
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Text:   "dust wooden bookshelves on Sundays",
		Scopes: sc,
		Origin: entry.Behavior,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "",
			Day:    "2026-12-02",
			N:      1,
			Who:    entry.WhoSelf,
			Role:   "user",
			Quote:  "dust wooden bookshelves on Sundays",
		}},
	}
	c.Observe(noRef, "r2")

	// Sighting with month-only Day also cannot enter the unit layer.
	monthOnly := &entry.Entry{
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Text:   "dust wooden bookshelves on Sundays",
		Scopes: sc,
		Origin: entry.Behavior,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/library-month",
			Day:    "2026-12",
			N:      2,
			Who:    entry.WhoSelf,
			Role:   "user",
			Quote:  "dust wooden bookshelves on Sundays",
		}},
	}
	c.Observe(monthOnly, "r3")

	got := c.St.S.Entries[id]
	if ok, why := got.Claims.ReadableFor(got.Evidence); !ok {
		t.Fatalf("Claims must stay readable after non-unit evidence rows: %s", why)
	}
	if len(got.Claims.G) != 1 || got.Claims.G[0].Sightings() != 1 {
		t.Fatalf("non-unit rows must not create unit entries, got %+v", got.Claims.G)
	}

	evs, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	assertClaimsByteEqual(t, "non-unit sighting replay", replayed[id].Claims, got.Claims)
	if ok, why := replayed[id].Claims.ReadableFor(replayed[id].Evidence); !ok {
		t.Fatalf("replayed Claims not readable after non-unit sighting: %s", why)
	}

	// Overlay path with a non-unit sighting must also resync Seen.
	overlayEntry := got.Clone()
	overlayEntry.Claims = nil
	overlayEntry.Evidence = []entry.Evidence{{
		Source: entry.SrcChat,
		Ref:    "",
		Day:    "2026-12-03",
		N:      5,
		Who:    entry.WhoSelf,
		Role:   "user",
	}}
	snap := &store.LiveDeltaSnapshot{
		Gen:    1,
		MaxSeq: 1,
		Events: []store.LiveDeltaEvent{{
			Seq:     1,
			EventID: "ld-nonunit-1",
			Kind:    store.LiveDeltaFastObserve,
			At:      "2026-12-03T10:00:00Z",
			Day:     "2026-12-03",
			Entry:   overlayEntry,
		}},
	}
	overlaid, _, _ := store.ApplyLiveDeltaOverlay(&store.State{
		Entries: map[string]*entry.Entry{id: got.Clone()},
	}, snap)
	ovGot := overlaid.Entries[id]
	if ok, why := ovGot.Claims.ReadableFor(ovGot.Evidence); !ok {
		t.Fatalf("overlay Claims not readable after non-unit sighting: %s", why)
	}
}

func TestClaimsManualRetirementsNeverAcceptSightings(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}

	// 1. Hypothesis rejected via rejectHighLeverage (Status=Retired, ValidTo="").
	hypID := c.Observe(synthGardenObsEntry("prune lavender stems in late autumn", "chats/garden-h1", "2026-11-01", sc, false, nil), "r1")
	hyp := c.St.S.Entries[hypID]
	hyp.Status = entry.Candidate
	chRaw, _ := json.Marshal(Change{EntryID: hypID})
	c.rejectHighLeverage(&store.Proposal{ID: "P-hyp", Kind: "guardrail_new", Change: chRaw})
	if c.St.S.Entries[hypID].Status != entry.Retired || c.St.S.Entries[hypID].ValidTo != "" {
		t.Fatalf("expected hypothesis retired without ValidTo, got status=%s validTo=%q", c.St.S.Entries[hypID].Status, c.St.S.Entries[hypID].ValidTo)
	}
	if isExpiredRetired(c.St.S.Entries[hypID]) {
		t.Fatal("manually rejected hypothesis must not match isExpiredRetired")
	}
	beforeHyp, _ := json.Marshal(c.St.S.Entries[hypID].Claims)
	if got := c.Observe(synthGardenObsEntry("prune lavender stems in late autumn", "chats/garden-h2", "2026-12-06", sc, false, nil), "r2"); got != "" {
		t.Fatalf("rejected hypothesis must return \"\", got %q", got)
	}
	afterHyp, _ := json.Marshal(c.St.S.Entries[hypID].Claims)
	if string(beforeHyp) != string(afterHyp) {
		t.Fatal("rejected hypothesis must not accept new claims")
	}

	// 2. Transitional seed retirement (Status=Retired, ValidTo set, flagSettleV2TransitionSeedRetired).
	transitionSeedID := c.Observe(synthGardenObsEntry("store bulb crates in cool cellar", "chats/garden-w0", "2026-11-01", sc, false, nil), "r3")
	transitionSeed := c.St.S.Entries[transitionSeedID]
	transitionSeed.Status = entry.Retired
	transitionSeed.ValidTo = "2026-12-01"
	transitionSeed.Flags = append(transitionSeed.Flags, flagSettleV2TransitionSeedRetired)
	if isExpiredRetired(transitionSeed) {
		t.Fatal("transitional seed retirement must not match isExpiredRetired")
	}
	beforeSeedClaims, _ := json.Marshal(transitionSeed.Claims)
	if got := c.Observe(synthGardenObsEntry("store bulb crates in cool cellar", "chats/garden-w0-2", "2026-12-06", sc, false, nil), "r4"); got != "" {
		t.Fatalf("retired transitional seed entry must return \"\", got %q", got)
	}
	afterSeedClaims, _ := json.Marshal(c.St.S.Entries[transitionSeedID].Claims)
	if string(beforeSeedClaims) != string(afterSeedClaims) {
		t.Fatal("retired transitional seed entry must not accept new claims")
	}
}

func TestClaimsForcedRereadMidRoundFreezeRegisteredInIndex(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	makeLegacy := func(text string) string {
		id := EntryID(entry.Interaction, entry.Action, text, "")
		c.St.S.Entries[id] = &entry.Entry{
			ID:            id,
			Facet:         entry.Interaction,
			Grain:         entry.Action,
			Text:          text,
			Domain:        entry.Life,
			Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}},
			First:         "2026-12-06",
			Last:          "2026-12-06",
			Count:         2,
			Status:        entry.Stable,
			Origin:        entry.Behavior,
			OriginVersion: "daily/20@rules/5",
			Updated:       "2026-12-06T08:00:00Z",
			Evidence: []entry.Evidence{
				{
					Source:       entry.SrcChat,
					Ref:          "chats/garden-u1",
					Day:          "2026-12-06",
					N:            1,
					Who:          entry.WhoSelf,
					Role:         "user",
					SessionClass: entry.SessionDirectHuman,
					Space:        "greenhouse",
				},
				{
					Source:       entry.SrcChat,
					Ref:          "chats/garden-u2",
					Day:          "2026-12-06",
					N:            2,
					Who:          entry.WhoSelf,
					Role:         "user",
					SessionClass: entry.SessionDirectHuman,
					Space:        "greenhouse",
				},
			},
		}
		return id
	}

	// Both legacy entries start with Claims==nil holding U1@D and U2@D.
	textReobs := "water rosemary cuttings sparingly in winter"
	textOmit := "sweep stone paths after heavy rain"
	idReobs := makeLegacy(textReobs)
	idOmit := makeLegacy(textOmit)

	// Also seed a legacy pair for Merge mid-round freeze registration.
	idMergeInto := makeLegacy("store garden twine in dry tin")
	idMergeFrom := EntryID(entry.Interaction, entry.Action, "keep hemp twine in dry metal box", "")
	c.St.S.Entries[idMergeFrom] = &entry.Entry{
		ID:            idMergeFrom,
		Facet:         entry.Interaction,
		Grain:         entry.Action,
		Text:          "keep hemp twine in dry metal box",
		Domain:        entry.Life,
		Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}},
		First:         "2026-12-06",
		Last:          "2026-12-06",
		Count:         1,
		Status:        entry.Stable,
		Origin:        entry.Behavior,
		OriginVersion: "daily/20@rules/5",
		Updated:       "2026-12-06T08:00:00Z",
		Evidence: []entry.Evidence{{
			Source:       entry.SrcChat,
			Ref:          "chats/garden-u3",
			Day:          "2026-12-06",
			N:            3,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Space:        "greenhouse",
		}},
	}

	// Forced rerun processes U2 FIRST (freezing legacy entries before U1 is marked),
	// then forgets U1 and U3 AFTER the mid-round freezes.
	c.St.S.ForceReruns = []string{"2026-12-06"}
	c.beginDailyClaimsReread("2026-12-06", "daily/21", "rules/5", "daily-force-reverse")

	// 1. U2 runs first: forgets U2 (not in index yet), then freezes idReobs and idOmit.
	c.forgetClaimsForUnitDayOnce("chats/garden-u2", "2026-12-06")
	scBake := []entry.Scope{{Kind: entry.ScopeProject, Name: "Bakehouse"}}
	c.Observe(synthGardenObsEntry(textReobs, "chats/garden-u2", "2026-12-06", scBake, false, nil), "daily-force-reverse")
	c.Observe(synthGardenObsEntry(textOmit, "chats/garden-u2", "2026-12-06", scBake, false, nil), "daily-force-reverse")

	// Mid-round Merge freezes idMergeInto (with U1@D) and idMergeFrom (with U3@D).
	if err := c.Merge(idMergeFrom, idMergeInto, "same practice", "daily-force-reverse"); err != nil {
		t.Fatalf("Merge mid-round: %v", err)
	}

	// 2. U1 runs second: ForgetUnitDayOnce MUST find the mid-round frozen entries in the index.
	c.forgetClaimsForUnitDayOnce("chats/garden-u1", "2026-12-06")
	scHerb := []entry.Scope{{Kind: entry.ScopeProject, Name: "HerbBed"}}
	// U1 re-observes idReobs under HerbBed, and omits idOmit.
	c.Observe(synthGardenObsEntry(textReobs, "chats/garden-u1", "2026-12-06", scHerb, false, nil), "daily-force-reverse")

	// 3. U3 runs third: ForgetUnitDayOnce MUST find idMergeInto (from merged legacy entry) and drop U3@D.
	c.forgetClaimsForUnitDayOnce("chats/garden-u3", "2026-12-06")
	c.finishClaimsReread()

	gotReobs := c.St.S.Entries[idReobs]
	if ok, why := gotReobs.Claims.ReadableFor(gotReobs.Evidence); !ok {
		t.Fatalf("reobserved entry Claims not readable: %s", why)
	}
	u1Groups := 0
	for _, g := range gotReobs.Claims.G {
		if g.K.Ss == entry.ClaimLegacy {
			t.Fatalf("reobserved entry must not retain legacy group after both U2 and U1 were forgotten: %+v", gotReobs.Claims.G)
		}
		for _, u := range g.U {
			if u.R == "chats/garden-u1" {
				u1Groups++
				if len(g.K.Sc) != 1 || g.K.Sc[0].N != "herbbed" {
					t.Fatalf("U1@D group scope = %+v, want herbbed", g.K)
				}
			}
		}
	}
	if u1Groups != 1 {
		t.Fatalf("expected U1@D in exactly 1 group (no duplicate in legacy group), got %d: %+v", u1Groups, gotReobs.Claims.G)
	}

	gotOmit := c.St.S.Entries[idOmit]
	if ok, why := gotOmit.Claims.ReadableFor(gotOmit.Evidence); !ok {
		t.Fatalf("omitted entry Claims not readable: %s", why)
	}
	if gotOmit.Claims.HasUnitDay("chats/garden-u1", "2026-12-06") {
		t.Fatalf("omitted entry still retains U1@D from mid-round frozen legacy group: %+v", gotOmit.Claims.G)
	}
	if !gotOmit.Claims.HasUnitDay("chats/garden-u2", "2026-12-06") {
		t.Fatalf("omitted entry lost U2@D Bakehouse group: %+v", gotOmit.Claims.G)
	}

	gotMerged := c.St.S.Entries[idMergeInto]
	if ok, why := gotMerged.Claims.ReadableFor(gotMerged.Evidence); !ok {
		t.Fatalf("merged entry Claims not readable: %s", why)
	}
	if gotMerged.Claims.HasUnitDay("chats/garden-u1", "2026-12-06") || gotMerged.Claims.HasUnitDay("chats/garden-u3", "2026-12-06") {
		t.Fatalf("merged entry must forget both U1@D and U3@D after mid-round merge freeze: %+v", gotMerged.Claims.G)
	}
}

func TestClaimsMidRoundFreezeOnlyBacksUpActiveUnit(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	day := "2026-12-06"
	text := "line raised wooden beds with woven landscape cloth"
	id := EntryID(entry.Interaction, entry.Action, text, "")
	c.St.S.Entries[id] = &entry.Entry{
		ID:            id,
		Facet:         entry.Interaction,
		Grain:         entry.Action,
		Text:          text,
		Domain:        entry.Life,
		Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}},
		First:         day,
		Last:          day,
		Count:         2,
		Status:        entry.Stable,
		Origin:        entry.Behavior,
		OriginVersion: "daily/20@rules/5",
		Updated:       "2026-12-06T08:00:00Z",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/garden-u1", Day: day, N: 1, Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Space: "greenhouse"},
			{Source: entry.SrcChat, Ref: "chats/garden-u2", Day: day, N: 2, Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Space: "greenhouse"},
		},
	}

	c.St.S.ForceReruns = []string{day}
	c.beginDailyClaimsReread(day, "daily/21", "rules/5", "daily-active-backup")
	roundKey := c.claimsReread.roundKey

	// Unit 1 runs and commits cleanly (still marked in ClaimsReread, no longer active).
	c.setActiveClaimsRereadUnit("chats/garden-u1", day)
	c.forgetClaimsForUnitDayOnce("chats/garden-u1", day)
	c.finishUnitClaimsReread("chats/garden-u1", day, false)

	// Unit 2 starts, forgets U2, and observes the legacy entry (freezing both U1@D and U2@D).
	// ForgetMarkedInClaims must forget BOTH U1@D and U2@D, but only write a backup for active U2@D.
	c.setActiveClaimsRereadUnit("chats/garden-u2", day)
	c.forgetClaimsForUnitDayOnce("chats/garden-u2", day)
	scBake := []entry.Scope{{Kind: entry.ScopeProject, Name: "Bakehouse"}}
	c.Observe(synthGardenObsEntry(text, "chats/garden-u2", day, scBake, false, nil), "daily-active-backup")

	byTok := c.St.S.ClaimsRereadBackups[roundKey]
	if len(byTok) != 1 || byTok["chats/garden-u2@"+day] == nil {
		t.Fatalf("ClaimsRereadBackups must contain ONLY active unit U2@D (no late backup for U1@D), got %+v", byTok)
	}
	if byTok["chats/garden-u1@"+day] != nil {
		t.Fatalf("already-committed U1@D must not receive a late backup: %+v", byTok)
	}
	if c.St.S.Entries[id].Claims.HasUnitDay("chats/garden-u1", day) {
		t.Fatalf("U1@D must still be forgotten from the frozen legacy group: %+v", c.St.S.Entries[id].Claims.G)
	}
	c.finishUnitClaimsReread("chats/garden-u2", day, false)
	c.finishClaimsReread()
}
