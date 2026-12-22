package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func seedV5CLISyntheticDir(t *testing.T, dir string) {
	t.Helper()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	st.S.Installed = "2026-01-15T00:00:00Z"
	st.S.ActiveDays = []string{"2026-12-01", "2026-12-05", "2026-12-10"}
	st.S.Exits = &entry.Exits{
		Projects: entry.SealKBProjects([]entry.KBProject{
			{ID: "proj-orchard", Name: "Orchard", Aliases: []string{"orch"}, Dirs: []string{"/workspace/orchard"}},
		}),
	}
	st.S.Entries = map[string]*entry.Entry{
		"ent-work-01": {
			ID:                 "ent-work-01",
			Facet:              entry.Workflow,
			Grain:              entry.Class,
			Status:             entry.Stable,
			Text:               "Keep Orchard commits focused on one concern",
			First:              "2026-12-01",
			Last:               "2026-12-10",
			Updated:            "2026-12-10T09:00:00Z",
			Count:              4,
			Sessions:           2,
			ActiveDays:         []string{"2026-12-01", "2026-12-05", "2026-12-10"},
			Kinds:              []string{entry.SrcChat, entry.SrcAgent},
			ObservedUserWeeks:  []string{"2026-W49"},
			ObservedSceneTypes: []string{"assistant_chat", "agent_workflow"},
			Impact:             entry.Impact{Moment: "before_patch", Action: "Split unrelated edits", Object: "Orchard"},
			Pitfall:            "Mixing refactors with bug fixes",
			Fix:                "Separate mechanical edits",
			Members:            []string{"ent-cold-01"},
			MemberSummary: &entry.MemberSummary{
				Resolved:          1,
				ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
				ColdClaims: []entry.ColdClaimMember{
					{ID: "ent-cold-01", RefID: "ent-cold-01"},
				},
				Overview: &entry.MemberOverviewSummary{
					Projects:         []entry.MemberDayTag{{Name: "Orchard", MinDay: "2026-12-01"}},
					CorrDays:         []string{"2026-12-05"},
					HasUserConfirmed: true,
				},
				People: &entry.MemberPeopleSummary{
					Lines:      2,
					Reported:   0,
					ReportedBy: nil,
				},
				PortraitQuotes: []entry.MemberPortraitQuote{
					{Quote: "Keep commits small.", Ref: "chat/room-1", Day: "2026-12-01", Source: "S1", Tier: 1, Depth: 1},
				},
			},
			Evidence: []entry.Evidence{
				{Source: "S1", Ref: "chat/room-1", Day: "2026-12-01", N: 1, Role: "user", Who: entry.WhoSelf, Authority: entry.AuthDirectSelfStatement, Quote: "Keep commits small and focused."},
			},
		},
		"ent-person-01": {
			ID:         "ent-person-01",
			Facet:      entry.People,
			Grain:      entry.Class,
			Status:     entry.Stable,
			Object:     "person:alex",
			Part:       entry.PartFact,
			Text:       "Alex leads Orchard release engineering",
			First:      "2026-12-02",
			Last:       "2026-12-10",
			Updated:    "2026-12-10T08:00:00Z",
			Count:      3,
			ActiveDays: []string{"2026-12-02", "2026-12-10"},
			Members:    []string{"ent-person-cold-01"},
			MemberSummary: &entry.MemberSummary{
				Resolved: 1,
				People: &entry.MemberPeopleSummary{
					Lines:            2,
					Reported:         1,
					ReportedBy:       []string{"Sam"},
					FallbackSpeakers: []string{"Sam"},
				},
			},
			Evidence: []entry.Evidence{
				{Source: "S1", Ref: "chat/room-2", Day: "2026-12-02", N: 1, Role: "user", Who: entry.WhoSelf, Quote: "Alex owns release engineering for Orchard."},
			},
		},
		"ent-persona-01": {
			ID:         "ent-persona-01",
			Facet:      entry.Persona,
			Grain:      entry.Action,
			Status:     entry.Stable,
			Text:       "Prefer direct written summaries over long calls",
			First:      "2026-12-01",
			Last:       "2026-12-10",
			Updated:    "2026-12-10T07:00:00Z",
			Count:      3,
			ActiveDays: []string{"2026-12-01", "2026-12-05", "2026-12-10"},
			Evidence: []entry.Evidence{
				{Source: "S1", Ref: "chat/room-1", Day: "2026-12-01", N: 2, Role: "user", Who: entry.WhoSelf, Authority: entry.AuthDirectSelfStatement, Quote: "Send a short written summary instead of a call."},
			},
		},
	}
	st.S.Contacts = map[string]*entry.Contact{
		"person:alex": {Person: "person:alex", Name: "Alex", Last: "2026-12-10"},
	}
	st.S.Corrections = []entry.Correction{
		{ID: "corr-001", Entry: "ent-work-01", Quote: "keep commits small", Day: "2026-12-05", At: "2026-12-05T10:00:00Z", Source: "S1", Ref: "chat/room-1"},
	}
	st.S.Rejections = []store.Rejection{
		{Key: "rej-001", Class: store.Fact, Code: "duplicate", Day: "2026-12-10", Claim: "Synthetic rejected line"},
	}
	st.S.Runs = []*store.Run{
		{ID: "daily-2026-12-10", Kind: "daily", Period: "2026-12-10", Started: "2026-12-10T01:00:00Z", Finished: "2026-12-10T01:02:00Z", Report: "# Daily\nSynthetic report\n"},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()
}

func v5SnapshotDirHashes(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func runStateDigestForTest(t *testing.T, stateDir string) stateDigest {
	t.Helper()
	outDir, err := os.MkdirTemp("", "enkeep-v5-digest-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outDir) })
	if err := os.Chmod(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(outDir, "digest.json")
	if err := stateDigestCmd([]string{
		"-state", stateDir,
		"-day", "2026-12-10",
		"-exec-day", "2026-12-10",
		"-runs-since", "2026-12-01",
		"-out", outFile,
	}); err != nil {
		t.Fatalf("stateDigestCmd(%s): %v", stateDir, err)
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	var dg stateDigest
	if err := json.Unmarshal(raw, &dg); err != nil {
		t.Fatal(err)
	}
	return dg
}

func TestV5Sharding_ReadOnlyCLIsZeroWriteAndDigestEquivalence(t *testing.T) {
	dir := t.TempDir()
	seedV5CLISyntheticDir(t, dir)

	// Capture v2 single-file state-digest, exit-gate, and exit-audit baselines.
	dgV2 := runStateDigestForTest(t, dir)
	if dgV2.EntriesCount != 3 || dgV2.CorrectionsCount != 1 || len(dgV2.Rejections) != 1 || len(dgV2.Runs) != 1 {
		t.Fatalf("unexpected v2 digest baseline: entries=%d corr=%d rej=%d runs=%d",
			dgV2.EntriesCount, dgV2.CorrectionsCount, len(dgV2.Rejections), len(dgV2.Runs))
	}
	pol := ledgerPolicyFor("")
	gateV2, err := runExitGateWithClaimsAndPolicy(dir, "on", "en", "2026-12-10", pol)
	if err != nil {
		t.Fatalf("exit-gate baseline on v2 failed: %v", err)
	}
	gateV2JSON, err := json.Marshal(gateV2)
	if err != nil {
		t.Fatal(err)
	}
	auditV2, _, err := runExitAuditWithProbe(exitAuditOpts{
		State:         dir,
		Today:         "2026-12-10",
		Lang:          "en",
		List:          memsrc.StandingProfileLegacy,
		ResidentBytes: 4096,
	})
	if err != nil {
		t.Fatalf("exit-audit baseline on v2 failed: %v", err)
	}
	auditV2JSON, err := json.Marshal(auditV2)
	if err != nil {
		t.Fatal(err)
	}

	// Migrate to v5.
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Snapshot the entire v5 directory tree before running all 6 read-only CLIs + state-digest.
	beforeTree := v5SnapshotDirHashes(t, dir)

	// 1. exit-gate (CLI execution + byte-for-byte JSON equivalence with v2)
	if err := exitGateCmd([]string{"-state", dir, "-today", "2026-12-10", "-lang", "en"}); err != nil {
		t.Fatalf("exit-gate on v5 failed: %v", err)
	}
	gateV5, err := runExitGateWithClaimsAndPolicy(dir, "on", "en", "2026-12-10", pol)
	if err != nil {
		t.Fatalf("exit-gate compare on v5 failed: %v", err)
	}
	gateV5JSON, err := json.Marshal(gateV5)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gateV2JSON, gateV5JSON) {
		t.Fatalf("exit-gate JSON differs between v2 and v5:\nv2=%s\nv5=%s", string(gateV2JSON), string(gateV5JSON))
	}
	// 2. exit-audit (CLI execution + byte-for-byte JSON equivalence with v2)
	if err := exitAuditCmd([]string{"-state", dir, "-today", "2026-12-10", "-lang", "en", "-list", memsrc.StandingProfileLegacy, "-resident-bytes", "4096"}); err != nil {
		t.Fatalf("exit-audit on v5 failed: %v", err)
	}
	auditV5, _, err := runExitAuditWithProbe(exitAuditOpts{
		State:         dir,
		Today:         "2026-12-10",
		Lang:          "en",
		List:          memsrc.StandingProfileLegacy,
		ResidentBytes: 4096,
	})
	if err != nil {
		t.Fatalf("exit-audit compare on v5 failed: %v", err)
	}
	auditV5JSON, err := json.Marshal(auditV5)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(auditV2JSON, auditV5JSON) {
		t.Fatalf("exit-audit JSON differs between v2 and v5:\nv2=%s\nv5=%s", string(auditV2JSON), string(auditV5JSON))
	}
	// 3. audit-secrets (read-only without -apply)
	if err := auditSecretsCmd([]string{"-state", dir, "-out", filepath.Join(t.TempDir(), "secrets.json")}); err != nil {
		t.Fatalf("audit-secrets on v5 failed: %v", err)
	}
	// 4. stance-audit
	var stanceBuf bytes.Buffer
	if err := runStanceAuditCommand([]string{"-state", dir, "-strict=false"}, &stanceBuf); err != nil {
		t.Fatalf("stance-audit on v5 failed: %v", err)
	}
	// 5. daily-status
	var dailyBuf bytes.Buffer
	if err := dailyStatusCmd([]string{"-state", dir, "-json"}, &dailyBuf); err != nil {
		t.Fatalf("daily-status on v5 failed: %v", err)
	}
	// 6. stancev2-report
	var sv2Buf bytes.Buffer
	if err := runStanceV2ReportCommand([]string{"-state", dir, "-json"}, &sv2Buf); err != nil {
		t.Fatalf("stancev2-report on v5 failed: %v", err)
	}
	// Also state-digest on v5.
	dgV5 := runStateDigestForTest(t, dir)

	// Verify ZERO writes / ZERO mutations to the v5 directory across all 6 CLIs + state-digest.
	afterTree := v5SnapshotDirHashes(t, dir)
	if len(beforeTree) != len(afterTree) {
		t.Fatalf("read-only CLIs changed file count in v5 dir: before=%d after=%d", len(beforeTree), len(afterTree))
	}
	for rel, h := range beforeTree {
		if afterTree[rel] != h {
			t.Fatalf("read-only CLIs modified %s in v5 dir", rel)
		}
	}

	// Verify state-digest equivalence across v2, v5, v4, v3 via state-rehydrate -target-version!
	assertDigestEqual := func(label string, got stateDigest) {
		t.Helper()
		if got.EntriesCount != dgV2.EntriesCount || got.CorrectionsCount != dgV2.CorrectionsCount ||
			len(got.Rejections) != len(dgV2.Rejections) || len(got.Runs) != len(dgV2.Runs) {
			t.Fatalf("%s counts differ from v2: got=(%d,%d,%d,%d) want=(%d,%d,%d,%d)",
				label, got.EntriesCount, got.CorrectionsCount, len(got.Rejections), len(got.Runs),
				dgV2.EntriesCount, dgV2.CorrectionsCount, len(dgV2.Rejections), len(dgV2.Runs))
		}
		for k, v := range dgV2.Entries {
			if got.Entries[k] != v {
				t.Fatalf("%s entry digest mismatch for %s: got=%q want=%q", label, k, got.Entries[k], v)
			}
		}
	}
	assertDigestEqual("v5", dgV5)

	// state-rehydrate -target-version 4
	if err := stateRehydrateCmd([]string{"-state", dir, "-target-version", "4"}); err != nil {
		t.Fatalf("state-rehydrate -target-version 4: %v", err)
	}
	assertDigestEqual("v4", runStateDigestForTest(t, dir))

	// state-rehydrate -target-version 3
	if err := stateRehydrateCmd([]string{"-state", dir, "-target-version", "3"}); err != nil {
		t.Fatalf("state-rehydrate -target-version 3: %v", err)
	}
	assertDigestEqual("v3", runStateDigestForTest(t, dir))

	// state-rehydrate -target-version 2 (default single state.json)
	if err := stateRehydrateCmd([]string{"-state", dir, "-target-version", "2"}); err != nil {
		t.Fatalf("state-rehydrate -target-version 2: %v", err)
	}
	assertDigestEqual("v2-after-roundtrip", runStateDigestForTest(t, dir))

	// Zero-byte committed sidecar with uncommitted trailing bytes must return 0 entries cleanly.
	tornZeroPath := filepath.Join(t.TempDir(), "hot-entries-gen-1.jsonl")
	if err := os.WriteFile(tornZeroPath, []byte(`{"id":"uncommitted","e":{"id":"uncommitted","origin_version":"v1"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	zeroDg := &stateDigest{Entries: map[string]string{}}
	if err := scanSplitHotEntries(tornZeroPath, 0, zeroDg); err != nil {
		t.Fatalf("scanSplitHotEntries committedBytes=0 failed: %v", err)
	}
	if zeroDg.EntriesCount != 0 || len(zeroDg.Entries) != 0 {
		t.Fatalf("scanSplitHotEntries committedBytes=0 read uncommitted rows: count=%d", zeroDg.EntriesCount)
	}
}

func TestV5Sharding_ServeReadEquivalenceAndAsyncUpgrade(t *testing.T) {
	dir := t.TempDir()
	seedV5CLISyntheticDir(t, dir)

	// Open full non-lazy baseline and capture read surfaces.
	fullSt, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	fullCard := people.NewCardIndex(people.Input{
		Entries:         fullSt.S.Entries,
		Contacts:        fullSt.S.Contacts,
		Switches:        fullSt.S.Switches,
		QuoteOf:         fullSt.S.QuoteOf,
		EvidenceOf:      fullSt.S.EntryEvidence,
		MemberSummaryOf: fullSt.S.MemberSummaryOf,
		QuoteHint:       fullSt.S.QuoteHintLookup(),
		Today:           "2026-12-10",
	}).BuildCard("person:alex")
	fullPortrait := portrait.Build(fullSt.S, portrait.BuildOptions{DataThrough: "2026-12-10"})
	fullReview := toReview(fullSt.S, fullSt.S.Entries["ent-work-01"], true)
	fullSt.Lock()
	if _, err := fullSt.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		fullSt.Unlock()
		t.Fatal(err)
	}
	fullSt.Unlock()
	_ = fullSt.Close()

	// Rehydrate to v4 to test async serve upgrade v4 -> v5 + Publish().
	if _, err := store.RehydrateSplitWithOptions(dir, store.SplitRehydrateOptions{TargetVersion: store.SplitV4ReaderVersion}); err != nil {
		t.Fatal(err)
	}

	serveSt, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer serveSt.Close()

	need, reason := needsStateSplitMigration(serveSt, dir)
	if !need || reason != "" {
		t.Fatalf("needsStateSplitMigration on v4 = (%v, %q), want (true, \"\")", need, reason)
	}
	if !maybeMigrateStateSplitWith(serveSt, dir, store.SplitMigrateOptions{Context: context.Background()}) {
		t.Fatalf("expected maybeMigrateStateSplitWith to upgrade v4 -> v5")
	}
	if serveSt.SplitReaderVersionOnDisk() != store.SplitReaderVersion {
		t.Fatalf("expected v5 after async upgrade, got v%d", serveSt.SplitReaderVersionOnDisk())
	}

	// Build a fresh ReadProjection and verify serve read equivalence under lazy serve mode.
	serveSt.Lock()
	snap := serveSt.ReadProjection(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	serveSt.Unlock()
	defer snap.AcquireServeTransient()()

	lazyCard := people.NewCardIndex(people.Input{
		Entries:         snap.Entries,
		Contacts:        snap.Contacts,
		Switches:        snap.Switches,
		QuoteOf:         snap.QuoteOf,
		EvidenceOf:      snap.EntryEvidence,
		MemberSummaryOf: snap.MemberSummaryOf,
		QuoteHint:       snap.QuoteHintLookup(),
		Today:           "2026-12-10",
	}).BuildCard("person:alex")
	if (lazyCard == nil) != (fullCard == nil) {
		t.Fatalf("people card nil mismatch: lazy=%v full=%v", lazyCard != nil, fullCard != nil)
	}
	if lazyCard != nil {
		fullFact := fullCard.Parts[people.SecFacts]
		lazyFact := lazyCard.Parts[people.SecFacts]
		if len(lazyFact) != len(fullFact) || (len(lazyFact) > 0 && (lazyFact[0].Lines != fullFact[0].Lines || lazyFact[0].Reported != fullFact[0].Reported)) {
			t.Fatalf("people card MemberSummary mismatch: lazy=%+v full=%+v", lazyFact, fullFact)
		}
	}

	lazyPortrait := portrait.Build(snap, portrait.BuildOptions{DataThrough: "2026-12-10"})
	if len(lazyPortrait.Sections) != len(fullPortrait.Sections) || lazyPortrait.BasisHash != fullPortrait.BasisHash {
		t.Fatalf("portrait mismatch: lazy=(%d,%s) full=(%d,%s)",
			len(lazyPortrait.Sections), lazyPortrait.BasisHash, len(fullPortrait.Sections), fullPortrait.BasisHash)
	}

	lazyReview := toReview(snap, snap.Entries["ent-work-01"], true)
	if lazyReview.Impact.Action != fullReview.Impact.Action || len(lazyReview.Evidence) != len(fullReview.Evidence) {
		t.Fatalf("toReview mismatch under slim serve mode: lazy=%+v full=%+v", lazyReview, fullReview)
	}

	// Verify entryPage hydrates cold fields via EKIX without mutating snap.Entries.
	a := &app{c: &curate.Curator{St: serveSt}}
	v := a.entryPage(tr{en: true}, snap, "ent-work-01")
	if v == nil || len(v.Sections) == 0 {
		t.Fatalf("entryPage returned empty view")
	}
	rawView, _ := json.Marshal(v)
	if !strings.Contains(string(rawView), "Split unrelated edits") || !strings.Contains(string(rawView), "Separate mechanical edits") || !strings.Contains(string(rawView), "3 active days") {
		t.Fatalf("entryPage missing hydrated serve cold fields: %s", string(rawView))
	}
	if snap.Entries["ent-work-01"].ActiveDays != nil || snap.Entries["ent-work-01"].Impact.Action != "" {
		t.Fatalf("entryPage mutated live snapshot entry")
	}

	// Verify overview.ExitsWithState reads MemberSummary lazily without panicking or losing covered IDs.
	ov := &overview.State{
		Patterns: map[string]*overview.Pattern{
			"ov:abc0123456": {
				ID:          "ov:abc0123456",
				Facet:       string(entry.Workflow),
				Text:        "Keep Orchard commits small",
				Lifecycle:   overview.Core,
				EvidenceIDs: []string{"ent-work-01"},
			},
		},
	}
	exits := overview.ExitsWithState(snap, ov)
	if len(exits) != 1 || !slices.Contains(exits[0].CoveredIDs, "ent-cold-01") {
		t.Fatalf("overview.ExitsWithState lazy MemberSummary mismatch: %+v", exits)
	}
}

type v5SeedStubModel struct{}

func (v5SeedStubModel) Complete(_ context.Context, _ model.Request) (model.Response, error) {
	return model.Response{Text: `{"items":[{"i":0,"category":""}]}`, Model: "stub"}, nil
}

func TestV5Sharding_ServeSelfCardWriteAndLedgerEquivalence(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	st.S.Installed = "2026-01-15T00:00:00Z"
	// 2026-12-03 exists ONLY in ent-tool-oneshot.ActiveDays (not in evidence) plus a daily run with 0 calls.
	st.S.ActiveDays = []string{"2026-12-01", "2026-12-03", "2026-12-10"}
	st.S.Runs = []*store.Run{
		{ID: "daily-2026-12-03", Kind: "daily", Period: "2026-12-03", Counts: map[string]int{}},
	}
	st.S.Entries = map[string]*entry.Entry{
		// Core-slot Self fact with non-empty Qual + 2 evidence rows for SelfCard equivalence.
		"ent-self-lang": {
			ID:         "ent-self-lang",
			Facet:      entry.Persona,
			Kind:       entry.KindState,
			Grain:      entry.Action,
			Status:     entry.Stable,
			Origin:     entry.SelfReport,
			Subject:    "self",
			Predicate:  "lang.primary",
			Object:     "Esperanto",
			Target:     "Esperanto",
			Text:       "Primary working language is Esperanto",
			Qual:       "for technical notes",
			First:      "2026-12-01",
			Last:       "2026-12-10",
			Count:      2,
			ActiveDays: []string{"2026-12-01", "2026-12-10"},
			Evidence: []entry.Evidence{
				{Ref: "chat/room-1", Day: "2026-12-01", Source: entry.SrcChat, Who: entry.WhoSelf, Authority: entry.AuthDirectSelfStatement, Quote: "Preferred language for technical notes is Esperanto"},
				{Ref: "chat/room-2", Day: "2026-12-10", Source: entry.SrcChat, Who: entry.WhoSelf, Authority: entry.AuthDirectSelfStatement, Quote: "Confirmed Esperanto as primary working language"},
			},
		},
		// Tools oneShot entry (Pitfall + Fix stripped in serve mode) with ActiveDays-only day 2026-12-03.
		"ent-tool-oneshot": {
			ID:         "ent-tool-oneshot",
			Facet:      entry.Tools,
			Grain:      entry.Action,
			Status:     entry.Stable,
			Origin:     entry.Behavior,
			Text:       "Run harbor lint with isolated cache",
			Pitfall:    "Shared cache causes intermittent checksum errors",
			Fix:        "Pass an isolated temp cache directory",
			Kinds:      []string{entry.SrcTools},
			First:      "2026-12-03",
			Last:       "2026-12-10",
			Count:      1,
			ActiveDays: []string{"2026-12-03", "2026-12-10"},
			Evidence: []entry.Evidence{
				{Ref: "agents/host-a/sess-1", Day: "2026-12-10", Source: entry.SrcTools, Who: entry.WhoSelf, Quote: "isolated cache fixed checksum error"},
			},
		},
		// Seed entry whose Seed.Text is stripped in serve mode (for ImportSeeds idempotency).
		"ent-seed-01": {
			ID:     "ent-seed-01",
			Facet:  entry.Interaction,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Stable,
			Origin: entry.Seed,
			Text:   "Keep release notes concise and factual",
			First:  "2026-12-01",
			Last:   "2026-12-10",
			Count:  1,
			Seed: &entry.SeedInfo{
				Source:    "notes",
				ID:        "seed-concise-notes",
				Text:      "Keep release notes concise and factual",
				Hard:      true,
				Confirmed: "2026-12-01",
				Imported:  "2026-12-01T10:00:00Z",
			},
		},
		// Class + two Action members with Observed* & Leverage.Hint (for Unmerge + ledger.HydrateFromEntry).
		"ent-class-parent": {
			ID:         "ent-class-parent",
			Facet:      entry.Workflow,
			Kind:       entry.KindRule,
			Grain:      entry.Class,
			Status:     entry.Stable,
			Origin:     entry.Behavior,
			Text:       "Separate formatting from logic commits",
			Members:    []string{"ent-mem-keep", "ent-mem-drop"},
			First:      "2026-12-01",
			Last:       "2026-12-10",
			Count:      2,
			ActiveDays: []string{"2026-12-01", "2026-12-10"},
			Leverage: &entry.Leverage{
				Dimension: "work_method",
				Hint:      "Synthetic leverage hint preserved in serve mode",
				Principle: "Clean commit boundaries accelerate review",
			},
		},
		"ent-mem-keep": {
			ID:                 "ent-mem-keep",
			Facet:              entry.Workflow,
			Grain:              entry.Action,
			Status:             entry.Candidate,
			Origin:             entry.Behavior,
			Parent:             "ent-class-parent",
			Text:               "Keep formatting separate in Orchard",
			First:              "2026-12-01",
			Last:               "2026-12-01",
			Count:              1,
			ActiveDays:         []string{"2026-12-01"},
			ObservedUserWeeks:  []string{"2026-W47"},
			ObservedSceneTypes: []string{"agent_workflow"},
			Evidence: []entry.Evidence{
				{Ref: "chat/room-1", Day: "2026-12-01", Source: entry.SrcChat, Who: entry.WhoSelf, Quote: "keep formatting separate"},
				{Ref: "chat/room-1b", Day: "2026-12-02", Source: entry.SrcChat, Who: entry.WhoSelf, Quote: "second sighting for member keep"},
			},
		},
		"ent-class-merged": {
			ID:         "ent-class-merged",
			Facet:      entry.Workflow,
			Kind:       entry.KindRule,
			Grain:      entry.Class,
			Status:     entry.Retired,
			Origin:     entry.Behavior,
			MergedInto: "ent-class-parent",
			Members:    []string{"ent-mem-drop"},
			Text:       "Split mechanical edits in Harbor",
			First:      "2026-12-10",
			Last:       "2026-12-10",
			Count:      1,
		},
		"ent-mem-drop": {
			ID:         "ent-mem-drop",
			Facet:      entry.Workflow,
			Grain:      entry.Action,
			Status:     entry.Candidate,
			Origin:     entry.Behavior,
			Parent:     "ent-class-parent",
			Text:       "Split mechanical edits in Harbor",
			First:      "2026-12-10",
			Last:       "2026-12-10",
			Count:      1,
			ActiveDays: []string{"2026-12-10"},
			Evidence: []entry.Evidence{
				{Ref: "chat/room-2", Day: "2026-12-10", Source: entry.SrcChat, Who: entry.WhoSelf, Quote: "split mechanical edits"},
			},
		},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}

	// Capture full non-lazy SelfCard and ledger.HydrateFromEntry baselines before migrating to v5.
	fullSelfInputs := selfCardSlotInputsFromStateWithSharedClaims(st.S, dir, "2026-12-10", sharedClaimsInput{}, nil)
	fullSelfCard := memsrc.BuildSelfCard(fullSelfInputs, "en")
	fullRule := &ledger.LedgerRule{ID: "lr-synth-01", Status: ledger.StatusProposed}
	ledger.HydrateFromEntry(fullRule, st.S, st.S.Entries["ent-mem-keep"])

	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Reopen in v5 serve mode (all lazy/slimming options enabled).
	serve, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer serve.Close()
	serve.Now = func() time.Time { return now }

	// 1. SelfCard serve equivalence (Qual + complete multi-row Evidence via HydrateEntryView).
	serve.Lock()
	snap := serve.ReadProjection(now)
	serve.Unlock()
	if snap.Entries["ent-self-lang"].Qual != "" {
		t.Fatalf("expected ent-self-lang.Qual stripped in serve projection")
	}
	lazySelfInputs := selfCardSlotInputsFromStateWithSharedClaims(snap, dir, "2026-12-10", sharedClaimsInput{}, nil)
	lazySelfCard := memsrc.BuildSelfCard(lazySelfInputs, "en")
	fullCardJSON, _ := json.Marshal(fullSelfCard)
	lazyCardJSON, _ := json.Marshal(lazySelfCard)
	if !bytes.Equal(fullCardJSON, lazyCardJSON) {
		t.Fatalf("SelfCard mismatch between full and serve slimmed projection:\nfull=%s\nlazy=%s", string(fullCardJSON), string(lazyCardJSON))
	}
	if !strings.Contains(string(lazyCardJSON), "for technical notes") {
		t.Fatalf("expected serve SelfCard to preserve Qual qualifier, got: %s", string(lazyCardJSON))
	}

	// 2. ledger.HydrateFromEntry + EntryLeverageHint equivalence on slimmed serve state.
	if snap.Entries["ent-mem-keep"].ObservedUserWeeks != nil || snap.Entries["ent-mem-keep"].ObservedSceneTypes != nil {
		t.Fatalf("expected ent-mem-keep Observed* stripped in serve projection")
	}
	lazyRule := &ledger.LedgerRule{ID: "lr-synth-01", Status: ledger.StatusProposed}
	ledger.HydrateFromEntry(lazyRule, snap, snap.Entries["ent-mem-keep"])
	if !slices.Equal(lazyRule.HydratedWeeks, fullRule.HydratedWeeks) || !slices.Equal(lazyRule.HydratedSceneTypes, fullRule.HydratedSceneTypes) {
		t.Fatalf("ledger.HydrateFromEntry mismatch on slimmed Observed*: lazy=(%v,%v) full=(%v,%v)",
			lazyRule.HydratedWeeks, lazyRule.HydratedSceneTypes, fullRule.HydratedWeeks, fullRule.HydratedSceneTypes)
	}
	if hint := snap.EntryLeverageHint(snap.Entries["ent-class-parent"]); hint != "Synthetic leverage hint preserved in serve mode" {
		t.Fatalf("EntryLeverageHint = %q", hint)
	}

	// 3. ResettleWithin in serve mode: Tools oneShot stays Stable and ActiveDays-only day 2026-12-03 is NOT dropped.
	cur := &curate.Curator{St: serve, Model: v5SeedStubModel{}, Loc: time.UTC, Now: func() time.Time { return now }}
	resRep, err := cur.ResettleWithin("2026-12-10", true, 0)
	if err != nil {
		t.Fatalf("ResettleWithin in serve mode failed: %v", err)
	}
	if slices.Contains(resRep.DroppedDays, "2026-12-03") {
		t.Fatalf("ResettleWithin dropped active day 2026-12-03 that existed in slimmed ActiveDays: %v", resRep.DroppedDays)
	}
	if serve.S.Entries["ent-tool-oneshot"].Status != entry.Stable {
		t.Fatalf("ResettleWithin demoted Tools oneShot entry in serve mode: status=%s", serve.S.Entries["ent-tool-oneshot"].Status)
	}

	// 4. ImportSeeds in serve mode: unchanged seed must report Same=1, Updated=0.
	seedRep, err := cur.ImportSeeds(context.Background(), curate.SeedFormat{
		Source: "notes",
		Items: []curate.SeedItem{{
			ID:        "seed-concise-notes",
			Kind:      "rule",
			Text:      "Keep release notes concise and factual",
			Hard:      true,
			Confirmed: "2026-12-01",
		}},
	}, true, 0)
	if err != nil {
		t.Fatalf("ImportSeeds in serve mode failed: %v", err)
	}
	if seedRep.Same != 1 || seedRep.Updated != 0 {
		t.Fatalf("ImportSeeds misclassified unchanged slimmed seed: same=%d updated=%d", seedRep.Same, seedRep.Updated)
	}

	// 5. Unmerge in serve mode: surviving unhydrated member ent-mem-keep preserves full Count, ActiveDays, Observed*.
	if serve.S.Entries["ent-mem-keep"].ObservedUserWeeks != nil {
		t.Fatalf("expected surviving member ent-mem-keep to remain slimmed before Unmerge")
	}
	serve.Lock()
	unmergeErr := cur.Unmerge("ent-class-merged", "test-unmerge")
	serve.Unlock()
	if unmergeErr != nil {
		t.Fatalf("Unmerge in serve mode failed: %v", unmergeErr)
	}
	parent := serve.S.HydrateEntryView(serve.S.Entries["ent-class-parent"])
	if parent.Count != 2 {
		t.Fatalf("Unmerge lost surviving member evidence count: got %d want 2", parent.Count)
	}
	if !slices.Contains(parent.ObservedUserWeeks, "2026-W47") || !slices.Contains(parent.ObservedSceneTypes, "agent_workflow") {
		t.Fatalf("Unmerge lost surviving member Observed provenance: weeks=%v scenes=%v", parent.ObservedUserWeeks, parent.ObservedSceneTypes)
	}
}
