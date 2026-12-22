package history

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// PurgeHistoryEra tests the one-click era=history rollback: pilot entries are
// removed, live/mixed entries kept, and raw archives + done markers preserved.

func synthPurgeEntry(id string, eras ...string) *entry.Entry {
	e := &entry.Entry{ID: id, Text: "synthetic pilot entry " + id, Status: entry.Candidate}
	for i, era := range eras {
		e.Evidence = append(e.Evidence, entry.Evidence{
			Source: entry.SrcChat, Ref: "chats/synth-" + id, Day: "2015-0" + string(rune('1'+i)) + "-01",
			N: i + 1, Who: entry.WhoSelf, Role: "user", Era: era,
		})
	}
	return e
}

func TestPurgeHistoryEraEntriesPure(t *testing.T) {
	h1 := synthPurgeEntry("h1", entry.EraHistory, entry.EraHistory)
	h2 := synthPurgeEntry("h2", entry.EraHistory)
	live := synthPurgeEntry("live", "")
	mixed := synthPurgeEntry("mixed", entry.EraHistory, "")
	entries := map[string]*entry.Entry{
		"h1": h1, "h2": h2, "live": live, "mixed": mixed,
	}
	rep := PurgeHistoryEraEntries(entries)
	if rep.ScannedEntries != 4 {
		t.Fatalf("scanned=%d want 4", rep.ScannedEntries)
	}
	if rep.PurgedEntries != 2 {
		t.Fatalf("purged=%d want 2 (report=%+v)", rep.PurgedEntries, rep)
	}
	if rep.PurgedEvidence != 3 { // h1 has 2 rows, h2 has 1
		t.Fatalf("purged evidence rows=%d want 3", rep.PurgedEvidence)
	}
	if rep.KeptMixed != 1 {
		t.Fatalf("kept mixed=%d want 1", rep.KeptMixed)
	}
	if _, ok := entries["h1"]; ok {
		t.Error("h1 must be deleted")
	}
	if _, ok := entries["h2"]; ok {
		t.Error("h2 must be deleted")
	}
	if _, ok := entries["live"]; !ok {
		t.Error("live entry must be kept")
	}
	if _, ok := entries["mixed"]; !ok {
		t.Error("mixed-era entry must be kept")
	}
	wantIDs := []string{"h1", "h2"}
	if len(rep.PurgedIDs) != 2 || rep.PurgedIDs[0] != wantIDs[0] || rep.PurgedIDs[1] != wantIDs[1] {
		t.Fatalf("purged ids = %v want %v (sorted)", rep.PurgedIDs, wantIDs)
	}
	// Idempotent second pass.
	rep2 := PurgeHistoryEraEntries(entries)
	if rep2.PurgedEntries != 0 {
		t.Fatalf("second purge removed %d entries", rep2.PurgedEntries)
	}
}

func TestPurgeHistoryEraWithStorePreservesArchives(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Preserved raw answer + done marker from the pilot.
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2015-09", RawEntry{Key: ArchiveKeyFor("synth-chat", "2015-09-01", "fp"), Chat: "synth-chat", Day: "2015-09-01", Text: `{"observations":[]}`}); err != nil {
		t.Fatal(err)
	}
	if err := hs.ExtractDone().Append(ExtractDoneRecord{
		Key: QueueKey("synth-chat", "2015-09-01", "fp"), Chat: "synth-chat", Day: "2015-09-01",
		Fingerprint: "fp", Mode: string(ModePilot), Month: "2015-09", ArchiveKey: ArchiveKeyFor("synth-chat", "2015-09-01", "fp"),
	}); err != nil {
		t.Fatal(err)
	}

	store := NewMapEntryStore(
		synthPurgeEntry("pilot-1", entry.EraHistory),
		synthPurgeEntry("pilot-2", entry.EraHistory, entry.EraHistory),
		synthPurgeEntry("daily-1", ""),
	)
	rep, err := PurgeHistoryEra(store, hs)
	if err != nil {
		t.Fatalf("PurgeHistoryEra: %v", err)
	}
	if rep.PurgedEntries != 2 {
		t.Fatalf("purged=%d want 2", rep.PurgedEntries)
	}
	if store.Persists != 1 {
		t.Errorf("store persist calls = %d want 1", store.Persists)
	}
	if len(rep.PreservedRawMonths) != 1 || rep.PreservedRawMonths[0] != "2015-09" {
		t.Errorf("preserved months = %v", rep.PreservedRawMonths)
	}
	if rep.PreservedDoneKeys != 1 {
		t.Errorf("preserved done keys = %d want 1", rep.PreservedDoneKeys)
	}
	// Raw archive is still readable with its answer intact.
	n, err := arch.CountMonth("2015-09")
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("raw archive entries after purge = %d want 1", n)
	}
	if _, ok := store.Entries()["daily-1"]; !ok {
		t.Error("daily lane entry must survive purge")
	}
}

func TestPurgeHistoryEraRequiresStore(t *testing.T) {
	if _, err := PurgeHistoryEra(nil, nil); err == nil {
		t.Fatal("nil store must return an error")
	}
}

func TestPurgeHistoryEraMixedStripsEraClaimsAndPreservesCount(t *testing.T) {
	mixed := synthPurgeEntry("mixed-claims", entry.EraHistory, "")
	mixed.Count = 4
	cl := entry.NewClaims()
	k := entry.ClaimKey{
		Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}},
		Ss: entry.ClaimStated,
		D:  true,
	}
	oHist, err := entry.NewClaimObs(k, "", "", mixed.Evidence[0].Ref, mixed.Evidence[0].Day, true, []entry.ClaimCoord{
		{S: entry.SrcChat, Sp: "greenhouse", Cls: string(entry.SessionDirectHuman), Era: entry.EraHistory},
	})
	if err != nil {
		t.Fatal(err)
	}
	oLive, err := entry.NewClaimObs(k, "", "", mixed.Evidence[1].Ref, mixed.Evidence[1].Day, false, []entry.ClaimCoord{
		{S: entry.SrcChat, Sp: "greenhouse", Cls: string(entry.SessionDirectHuman)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Observe(oHist); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Observe(oLive); err != nil {
		t.Fatal(err)
	}
	cl.SetSeen(mixed.Evidence)
	mixed.Claims = cl

	entries := map[string]*entry.Entry{mixed.ID: mixed}
	rep := PurgeHistoryEraEntries(entries)
	if rep.KeptMixed != 1 || rep.TrimmedMixedEvidence != 1 || rep.TrimmedMixedClaims != 1 {
		t.Fatalf("unexpected mixed purge report: %+v", rep)
	}
	if len(mixed.Evidence) != 1 || mixed.Evidence[0].Era != "" {
		t.Fatalf("expected only live evidence row left, got %+v", mixed.Evidence)
	}
	if mixed.Count != 4 {
		t.Fatalf("Count must not decrease on history era purge: got %d, want 4", mixed.Count)
	}
	if ok, why := mixed.Claims.ReadableFor(mixed.Evidence); !ok {
		t.Fatalf("Claims not readable after history era purge: %s", why)
	}
	if len(mixed.Claims.G) != 1 || len(mixed.Claims.G[0].P) != 1 || mixed.Claims.G[0].P[0].Era != "" {
		t.Fatalf("expected only live coord left in Claims, got %+v", mixed.Claims.G)
	}
}

func TestPurgeHistoryEraFreezesUnfrozenMixedBirthEntry(t *testing.T) {
	// About-me host carrying global scope plus an absorbed era=history behavior row
	// (no Claims yet). Purging history rows MUST freeze legacy first and mark dg=true
	// with empty b so remaining about/me rows cannot later freeze with b=about_me and widen.
	mixedBirth := &entry.Entry{
		ID:     "e-about-mixed-hist",
		Facet:  entry.Persona,
		Grain:  entry.Action,
		Text:   "prefer morning sunlight on the herb shelf",
		Origin: entry.SelfReport,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Status: entry.Stable,
		Count:  1,
		Evidence: []entry.Evidence{
			{
				Source: entry.SrcAbout,
				Ref:    "about/me",
				Day:    "2026-11-01",
				N:      1,
				Who:    entry.WhoSelf,
				Role:   "user",
			},
			{
				Source: entry.SrcChat,
				Ref:    "chats/synth-hist-beh",
				Day:    "2015-05-01",
				N:      2,
				Who:    entry.WhoSelf,
				Role:   "user",
				Era:    entry.EraHistory,
			},
		},
	}

	entries := map[string]*entry.Entry{mixedBirth.ID: mixedBirth}
	rep := PurgeHistoryEraEntries(entries)
	if rep.KeptMixed != 1 || rep.TrimmedMixedEvidence != 1 || rep.TrimmedMixedClaims != 1 {
		t.Fatalf("unexpected mixed birth purge report: %+v", rep)
	}
	if len(rep.FrozenMixedIDs) != 1 || rep.FrozenMixedIDs[0] != mixedBirth.ID {
		t.Fatalf("expected FrozenMixedIDs=[%s], got %v", mixedBirth.ID, rep.FrozenMixedIDs)
	}
	if len(mixedBirth.Evidence) != 1 || mixedBirth.Evidence[0].Ref != "about/me" {
		t.Fatalf("expected only about/me row left, got %+v", mixedBirth.Evidence)
	}
	if mixedBirth.Claims == nil || len(mixedBirth.Claims.G) != 1 {
		t.Fatalf("expected 1 frozen legacy group, got %+v", mixedBirth.Claims)
	}
	g := mixedBirth.Claims.G[0]
	if g.K.Ss != entry.ClaimLegacy || !g.Dg || g.K.B != "" {
		t.Fatalf("frozen legacy group must be ss=legacy, dg=true, b=\"\", got %+v", g)
	}
	if ok, why := mixedBirth.Claims.ReadableFor(mixedBirth.Evidence); !ok {
		t.Fatalf("Claims not readable after freezing mixed birth entry: %s", why)
	}
}
