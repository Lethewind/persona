package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestServeLazyMode_ZeroEvidenceDiskReadsOnPagingAndGraphHotIndex(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	e1 := &entry.Entry{
		ID:      "e-rule-1",
		Facet:   entry.Workflow,
		Grain:   entry.Action,
		Status:  entry.Stable,
		Pinned:  true,
		Origin:  entry.SelfReport,
		Text:    "Verify tests on every pull request in Beacon",
		Object:  "Beacon",
		First:   "2026-10-01",
		Last:    "2026-12-10",
		Count:   3,
		Updated: "2026-12-10T09:00:00Z",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/dev-1", Day: "2026-10-01", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "Run verification before review"},
			{Source: entry.SrcChat, Ref: "chats/dev-2", Day: "2026-11-05", N: 3, Who: entry.WhoSelf, Role: "user", Quote: "Keep Beacon tests green"},
			{Source: entry.SrcChat, Ref: "chats/dev-3", Day: "2026-12-10", N: 7, Who: entry.WhoSelf, Role: "user", Quote: "Always check CI before merge"},
		},
	}
	cl, cerr := entry.LegacyClaims(e1, entry.ClaimBirthChannel(e1))
	if cerr != nil {
		st.Unlock()
		t.Fatalf("LegacyClaims: %v", cerr)
	}
	cl.SetSeen(e1.Evidence)
	e1.Claims = cl
	st.S.Entries[e1.ID] = e1
	st.S.Exits.Projects = []entry.KBProject{{ID: "proj-beacon", Name: "Beacon", Aliases: []string{"beacon-app"}}}
	st.S.Graph = &store.Graph{
		Nodes: map[string]*store.Node{
			"n-beacon": {ID: "n-beacon", Type: entry.ScopeProject, Name: "Beacon", Status: "active", Aliases: []store.Alias{{Name: "beacon-core"}}},
			"n-team":   {ID: "n-team", Type: "org", Name: "Platform Team", Status: "active"},
		},
		Assertions: map[string]*store.Assertion{
			"a-1": {ID: "a-1", S: "n-beacon", P: "owned_by", O: "n-team", Status: "active"},
		},
	}
	st.S.Proposals = []*store.Proposal{{ID: "P-0100", Kind: "graph_merge", Status: "pending", Title: "Synthetic proposal"}}
	st.S.Rejections = []store.Rejection{{Day: "2026-12-10", Key: "chats/dev-1@2026-12-10", Class: store.Fact, Code: "noise", Claim: "Synthetic"}}
	st.S.Runs = []*store.Run{{ID: "daily-2026-12-10-1", Kind: "daily", Period: "2026-12-10", Started: "2026-12-10T01:00:00Z", Finished: "2026-12-10T01:05:00Z", Report: "# Daily Summary\nClean run.\n"}}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	a := newApp()
	if _, err := a.init(context.Background(), testSplitInitParams(dir), nil); err != nil {
		t.Fatalf("app.init: %v", err)
	}
	defer a.Close()

	// Serve mode must open with LazyEvidence and LazyLedgers active.
	if !a.c.St.LazyLedgersActive() {
		t.Fatalf("expected LazyLedgersActive=true in serve mode")
	}
	if a.c.St.S.Graph != nil {
		t.Fatalf("expected raw Graph unloaded after GraphHotIndex build in serve mode")
	}
	if a.c.St.S.GraphHotIndex() == nil || !a.c.St.S.HasGraphSkeleton() {
		t.Fatalf("expected GraphHotIndex with detached skeleton in serve mode")
	}
	if len(a.c.St.S.Proposals) != 0 || len(a.c.St.S.Rejections) != 0 {
		t.Fatalf("expected Proposals/Rejections unloaded at idle startup")
	}
	if len(a.c.St.S.Runs) != 1 || a.c.St.S.Runs[0].Report != "" {
		t.Fatalf("expected header-only Runs in serve mode")
	}

	// Regular memory.entries paging must execute with ZERO evidence sidecar disk lookups.
	beforeLookups := a.c.St.S.EvidenceDiskReads()
	page, _, err := a.memoryPage(memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         20,
		ResidentBytes: 8192,
		AsOfDay:       "2026-12-10",
	})
	if err != nil {
		t.Fatalf("memoryPage: %v", err)
	}
	if len(page.Entries) == 0 {
		t.Fatalf("expected non-empty memoryPage entries")
	}
	if got := a.c.St.S.EvidenceDiskReads() - beforeLookups; got != 0 {
		t.Fatalf("regular memory.entries paging performed %d evidence disk lookups, want 0", got)
	}

	// On-demand UI snapshot for review loads Proposals without leaving them pinned in Store.S.
	revSt, done := a.readWithLedgers(store.LedgerDomainProposals)
	done()
	if len(revSt.Proposals) != 1 || revSt.Proposals[0].ID != "P-0100" {
		t.Fatalf("readWithLedgers(Proposals) returned %+v, want P-0100", revSt.Proposals)
	}
	if len(a.c.St.S.Proposals) != 0 || a.c.St.LedgerLoaded(store.LedgerDomainProposals) {
		t.Fatalf("expected Proposals unloaded again after readWithLedgers")
	}
}

// TestServeLazyEvidence_ForgetSourcesScrubsAndPreventsFalseDelete verifies that
// in LazyEvidence mode, ForgetSources hydrates all externalized evidence before scrubbing so
// forgotten-source rows in earlier sidecar entries are completely removed from disk while live
// entries with earlier kept-source rows are not falsely deleted.
func TestServeLazyEvidence_ForgetSourcesScrubsAndPreventsFalseDelete(t *testing.T) {
	dir := t.TempDir()
	// Enable the quotes sidecar so quote externalization and tombstoning run end to end.
	if err := os.WriteFile(filepath.Join(dir, store.QuotesSidecarFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	// Entry A: first 2 rows from forgotten source, last representative row from kept source.
	st.S.Entries["e-forget-hidden"] = &entry.Entry{
		ID: "e-forget-hidden", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Stable,
		Text: "Synthetic workflow rule A", First: "2026-11-01", Last: "2026-12-10",
		Count: 3, Updated: "2026-12-10T09:00:00Z",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/forget-room", Day: "2026-11-01", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "FORGET_SECRET_TOKEN_ALPHA_1"},
			{Source: entry.SrcChat, Ref: "chats/forget-room", Day: "2026-11-15", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "FORGET_SECRET_TOKEN_ALPHA_2"},
			{Source: entry.SrcChat, Ref: "chats/keep-room", Day: "2026-12-10", N: 3, Who: entry.WhoSelf, Role: "user", Quote: "KEEP_SYNTH_QUOTE_A"},
		},
	}
	// Entry B: first 2 rows from kept source, last representative row from forgotten source (Claims == nil).
	st.S.Entries["e-keep-survive"] = &entry.Entry{
		ID: "e-keep-survive", Facet: entry.Tools, Grain: entry.Action, Status: entry.Stable,
		Text: "Synthetic tool rule B", First: "2026-11-01", Last: "2026-12-10",
		Count: 3, Updated: "2026-12-10T09:00:00Z",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/keep-room", Day: "2026-11-01", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "KEEP_SYNTH_QUOTE_B1"},
			{Source: entry.SrcChat, Ref: "chats/keep-room", Day: "2026-11-20", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "KEEP_SYNTH_QUOTE_B2"},
			{Source: entry.SrcChat, Ref: "chats/forget-room", Day: "2026-12-10", N: 3, Who: entry.WhoSelf, Role: "user", Quote: "FORGET_SECRET_TOKEN_BETA_3"},
		},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	lazy, err := store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	defer lazy.Close()
	if !lazy.S.IsEvidenceLazy(lazy.S.Entries["e-forget-hidden"]) || !lazy.S.IsEvidenceLazy(lazy.S.Entries["e-keep-survive"]) {
		t.Fatalf("expected both multi-row entries to open lazily")
	}

	c := &curate.Curator{St: lazy, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}, Lang: "en"}
	removed, err := c.ForgetSources([]string{"forget"})
	if err != nil {
		t.Fatalf("ForgetSources: %v", err)
	}
	if removed == 0 {
		t.Fatalf("expected ForgetSources to scrub forgotten rows, got removed=0")
	}
	// After ForgetSources commits and releases leases, surviving multi-row entries must re-dehydrate
	// into detached 1-element slices rather than remaining pinned in memory.
	lazy.Lock()
	eKeepAfterHit := lazy.S.Entries["e-keep-survive"]
	if !lazy.S.IsEvidenceLazy(eKeepAfterHit) || len(eKeepAfterHit.Evidence) != 1 || cap(eKeepAfterHit.Evidence) != 1 {
		lazy.Unlock()
		t.Fatalf("e-keep-survive after hit ForgetSources: lazy=%v len=%d cap=%d, want true/1/1",
			lazy.S.IsEvidenceLazy(eKeepAfterHit), len(eKeepAfterHit.Evidence), cap(eKeepAfterHit.Evidence))
	}
	lazy.Unlock()

	// Zero-hit ForgetSources skips Save(); hydrated entries must still re-dehydrate on lease release.
	zeroRemoved, err := c.ForgetSources([]string{"nonexistent-room"})
	if err != nil {
		t.Fatalf("zero-hit ForgetSources: %v", err)
	}
	if zeroRemoved != 0 {
		t.Fatalf("zero-hit ForgetSources removed = %d, want 0", zeroRemoved)
	}
	lazy.Lock()
	eKeepAfterZero := lazy.S.Entries["e-keep-survive"]
	if !lazy.S.IsEvidenceLazy(eKeepAfterZero) || len(eKeepAfterZero.Evidence) != 1 || cap(eKeepAfterZero.Evidence) != 1 {
		lazy.Unlock()
		t.Fatalf("e-keep-survive after zero-hit ForgetSources: lazy=%v len=%d cap=%d, want true/1/1",
			lazy.S.IsEvidenceLazy(eKeepAfterZero), len(eKeepAfterZero.Evidence), cap(eKeepAfterZero.Evidence))
	}
	lazy.Unlock()

	// Reopen eagerly and inspect both entries + on-disk evidence/quotes files.
	reopen, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopen.Close()
	eA := reopen.S.Entries["e-forget-hidden"]
	if eA == nil || len(eA.Evidence) != 1 || eA.Evidence[0].Ref != "chats/keep-room" {
		t.Fatalf("entry A after ForgetSources = %+v, want exactly 1 kept row from chats/keep-room", eA)
	}
	eB := reopen.S.Entries["e-keep-survive"]
	if eB == nil || len(eB.Evidence) != 2 {
		t.Fatalf("entry B was falsely deleted or truncated after ForgetSources: %+v", eB)
	}
	for _, ev := range eB.Evidence {
		if ev.Ref != "chats/keep-room" {
			t.Fatalf("entry B retained forgotten source row: %+v", ev)
		}
	}

	// Scan all remaining evidence/*.jsonl files on disk to verify zero residual forgotten-source rows.
	evFiles, err := filepath.Glob(filepath.Join(dir, store.EvidenceDirName, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range evFiles {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "chats/forget-room") || strings.Contains(string(raw), "FORGET_SECRET_TOKEN") {
			t.Fatalf("forgotten source leaked in %s:\n%s", filepath.Base(p), string(raw))
		}
	}
	// Verify quotes-v3.jsonl redacted the forgotten quotes while preserving kept quotes.
	if qRaw, err := os.ReadFile(filepath.Join(dir, store.QuotesSidecarFile)); err == nil {
		if strings.Contains(string(qRaw), "FORGET_SECRET_TOKEN") {
			t.Fatalf("forgotten quote text leaked in %s", store.QuotesSidecarFile)
		}
	}
}

// TestServeLazyMode_HotReadParity_QuoteHintRecallToolsAndLegacyFallback verifies
// behavioral equivalence between serve lazy mode and eager mode across QuoteHint,
// recall entities/authority, legacy Claims fallback, diagnostics, tools, and contended reads.
func TestServeLazyMode_HotReadParity_QuoteHintRecallToolsAndLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	// Entry 1: non-Stable entry with first row AuthDirectSelfStatement and last representative row Reported/AuthReportedByOther.
	// Lazy mode must match eager mode's authority weight and NOT suppress it as an unverified reported candidate.
	eMixedAuth := &entry.Entry{
		ID: "e-mixed-auth", Facet: entry.World, Grain: entry.Action, Status: entry.Candidate,
		Type: "decision", Text: "Synthetic decision for Beacon rollout schedule", Object: "Beacon",
		First: "2026-11-01", Last: "2026-12-10", Count: 2, Updated: "2026-12-10T09:00:00Z",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/eng-1", Day: "2026-11-01", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Direct owner decision on Beacon"},
			{Source: entry.SrcChat, Ref: "chats/eng-2", Day: "2026-12-10", N: 2, Who: "person:peer", Role: "user", Reported: true, Authority: entry.AuthReportedByOther, Quote: "Secondhand mention"},
		},
	}
	// Entry 2: multi-evidence entry with nil Claims (forces legacy fallback) spanning two chat sources.
	eLegacyFallback := &entry.Entry{
		ID: "e-legacy-app", Facet: entry.Tools, Grain: entry.Action, Status: entry.Stable,
		Text: "Use strict linting in Northwind Lab", Object: "Northwind Lab",
		First: "2026-11-01", Last: "2026-12-10", Count: 2, Updated: "2026-12-10T09:00:00Z",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/lab-1", Day: "2026-11-01", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "Enable strict lint"},
			{Source: entry.SrcChat, Ref: "chats/lab-2", Day: "2026-12-10", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "Keep lint strict"},
		},
	}
	st.S.Entries[eMixedAuth.ID] = eMixedAuth
	st.S.Entries[eLegacyFallback.ID] = eLegacyFallback

	// Graph with project node + merged alias + org node (none in Contacts).
	st.S.Graph = &store.Graph{
		Nodes: map[string]*store.Node{
			"n-beacon": {ID: "n-beacon", Type: entry.ScopeProject, Name: "Beacon", Status: "active", Aliases: []store.Alias{{Name: "beacon-core"}}},
			"n-org":    {ID: "n-org", Type: "org", Name: "Northwind Lab", Status: "active"},
		},
		Assertions: map[string]*store.Assertion{
			"a-1": {ID: "a-1", S: "n-beacon", P: "owned_by", O: "n-org", Status: "active"},
		},
	}
	// SeenSessions with non-zero QuoteHint + S3 read issue.
	if st.S.SeenSessions == nil {
		st.S.SeenSessions = map[string]*store.SeenSession{}
	}
	st.S.SeenSessions["node-a/sess-relay"] = &store.SeenSession{
		Title:         "Synthetic Relay Session",
		SessionClass:  "relay",
		ByPersona:     true,
		FirstMsgRelay: "persona_strong",
		ReadErr:       "synthetic read timeout",
		Last:          "2026-12-10",
	}
	// Blocked person_card proposal + undoable person_card Applied record.
	blockedChange, _ := json.Marshal(curate.Change{
		Update: &wire.KBUpdateParams{Kind: "people", ID: "person-synth-1"},
		Profile: &kbsrc.PersonProfile{
			Facts: []kbsrc.ProfileItem{{Text: "Synthetic profile fact", Sources: []string{"chats/eng-1"}}},
		},
	})
	st.S.Proposals = []*store.Proposal{
		{ID: "P-BLOCKED-1", Kind: "person_card", Status: "blocked", Title: "Blocked person card", Change: blockedChange},
	}
	st.S.Applied = []*store.Applied{
		{ID: "A-0001", Proposal: "P-APPLIED-1", Kind: "person_card", Entity: "people/person-synth-1", At: "2026-12-10T07:00:00Z"},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Capture eager baseline results before opening lazy serve app.
	eagerSt, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	eagerRecall := recall.Search(eagerSt.S, recall.Query{Text: "beacon-core", Limit: 10, Today: "2026-12-10"})
	eagerHint := eagerSt.S.QuoteHint("agents/node-a/sess-relay")
	eagerSrc := curate.BuildClaimsSource(eagerSt.S, curate.ClaimsReadOn, nil, nil, true, nil, nil)
	eagerLegRes := exitline.ReadingFromEntriesResolved(eagerSrc, eLegacyFallback.ID, []*entry.Entry{eagerSt.S.Entries[eLegacyFallback.ID]}, settle.ClaimsContext{})
	_ = eagerSt.Close()

	// Open serve app (LazyEvidence=true, LazyLedgers=true).
	a := newApp()
	a.source = &kbsrc.Fixture{}
	if _, err := a.init(context.Background(), testSplitInitParams(dir), nil); err != nil {
		t.Fatalf("app.init: %v", err)
	}
	defer a.Close()

	// Verify idle serve state has SeenSessions, Graph, Proposals, Applied unloaded.
	if len(a.c.St.S.SeenSessions) != 0 || a.c.St.S.Graph != nil || len(a.c.St.S.Proposals) != 0 || len(a.c.St.S.Applied) != 0 {
		t.Fatalf("expected SeenSessions/Graph/Proposals/Applied unloaded at serve idle")
	}

	// QuoteHint must match eager mode identically while SeenSessions is unloaded, and
	// ReadProjection must keep Graph==nil when backed by GraphHotIndex.
	snap, done := a.read()
	if snap.Graph != nil || snap.GraphHotIndex() == nil {
		done()
		t.Fatalf("published projection must preserve Graph==nil with non-nil GraphHotIndex: graph=%v hot=%v", snap.Graph, snap.GraphHotIndex())
	}
	lazyHint := snap.QuoteHint("agents/node-a/sess-relay")
	if lazyHint != eagerHint || !lazyHint.ByPersona || lazyHint.FirstMsgRelay != "persona_strong" || lazyHint.SessionClass != "relay" {
		done()
		t.Fatalf("lazy QuoteHint = %+v, want eager %+v", lazyHint, eagerHint)
	}

	// recall.NewIndex + authority/reported helpers + non-hit corpus scan must trigger zero sidecar disk reads.
	beforeReads := snap.EvidenceDiskReads()
	idx := recall.NewIndex(snap)
	if snap.EntryBestEvidenceAuthorityWeight(snap.Entries[eMixedAuth.ID]) != entry.AuthDirectSelfStatement.Weight() {
		done()
		t.Fatalf("lazy EntryBestEvidenceAuthorityWeight = %d, want %d",
			snap.EntryBestEvidenceAuthorityWeight(snap.Entries[eMixedAuth.ID]), entry.AuthDirectSelfStatement.Weight())
	}
	if snap.EntryEvidenceAllReported(snap.Entries[eMixedAuth.ID]) {
		done()
		t.Fatalf("lazy EntryEvidenceAllReported returned true for entry with AuthDirectSelfStatement row")
	}
	_ = recall.Search(snap, recall.Query{Text: "zzznomatchtoken", Limit: 10, Today: "2026-12-10"})
	if gotReads := snap.EvidenceDiskReads() - beforeReads; gotReads != 0 {
		done()
		t.Fatalf("recall index + metadata/scoring scan triggered %d evidence disk reads, want 0", gotReads)
	}

	// recall.Search + recall.SearchWithIndex with Graph==nil must match graph entities and
	// preserve non-unverified hits (on-demand quote hydration touches only returned top-K hits/rules).
	beforeSearchReads := snap.EvidenceDiskReads()
	lazyRecall := recall.Search(snap, recall.Query{Text: "beacon-core", Limit: 10, Today: "2026-12-10"})
	lazyIdxRecall := recall.SearchWithIndex(idx, recall.Query{Text: "beacon-core", Limit: 10, Today: "2026-12-10"})
	maxQuoteReads := len(lazyRecall.Hits) + len(lazyIdxRecall.Hits)
	for _, ec := range lazyRecall.Entities {
		maxQuoteReads += len(ec.Rules)
	}
	for _, ec := range lazyIdxRecall.Entities {
		maxQuoteReads += len(ec.Rules)
	}
	if gotReads := snap.EvidenceDiskReads() - beforeSearchReads; gotReads > int64(maxQuoteReads) {
		done()
		t.Fatalf("recall top-K quote hydration triggered %d disk reads, want <= %d", gotReads, maxQuoteReads)
	}
	if len(lazyRecall.Entities) == 0 || len(lazyRecall.Entities) != len(eagerRecall.Entities) {
		done()
		t.Fatalf("lazy recall Entities = %+v, want eager %+v", lazyRecall.Entities, eagerRecall.Entities)
	}
	if len(lazyIdxRecall.Entities) != len(eagerRecall.Entities) {
		done()
		t.Fatalf("lazy indexed recall Entities = %+v, want eager %+v", lazyIdxRecall.Entities, eagerRecall.Entities)
	}
	if len(lazyRecall.Hits) != len(eagerRecall.Hits) || len(lazyIdxRecall.Hits) != len(eagerRecall.Hits) {
		done()
		t.Fatalf("lazy recall hits (%d/%d) != eager hits (%d)", len(lazyRecall.Hits), len(lazyIdxRecall.Hits), len(eagerRecall.Hits))
	}

	// Legacy fallback (!ok Claims) resolves complete evidence via EntryEvidence callback.
	lazySrc := curate.BuildClaimsSource(snap, curate.ClaimsReadOn, nil, nil, true, nil, nil)
	lazyLegRes := exitline.ReadingFromEntriesResolved(lazySrc, eLegacyFallback.ID, []*entry.Entry{snap.Entries[eLegacyFallback.ID]}, settle.ClaimsContext{})
	done()
	if len(lazyLegRes.Reading.Groups) != len(eagerLegRes.Reading.Groups) {
		t.Fatalf("lazy legacy fallback groups = %d, want eager %d", len(lazyLegRes.Reading.Groups), len(eagerLegRes.Reading.Groups))
	}

	// s3AndRecordingDiag must report S3 read issue even while SeenSessions is unloaded.
	if diag := a.s3AndRecordingDiag(); !strings.Contains(diag, "node-a/sess-relay") {
		t.Fatalf("s3AndRecordingDiag missed unloaded S3 read issue, got: %q", diag)
	}

	// ResetAutoApplyBreaker must load Applied/Proposals so cursor records non-zero counts.
	if err := a.c.ResetAutoApplyBreaker("person_card"); err != nil {
		t.Fatalf("ResetAutoApplyBreaker: %v", err)
	}
	a.c.St.Lock()
	breakerVal := a.c.St.S.Cursors["auto_apply.breaker.person_card"]
	a.c.St.Unlock()
	if !strings.HasSuffix(breakerVal, "#1#1") {
		t.Fatalf("ResetAutoApplyBreaker cursor = %q, want suffix #1#1 (loaded Applied & Proposals)", breakerVal)
	}

	// TryCheckProfileCapability must see blocked person_card proposal and probe profile capability.
	a.c.TryCheckProfileCapability(context.Background())
	a.c.St.Lock()
	capCursor := a.c.St.S.Cursors["hub.person_profile"]
	a.c.St.Unlock()
	if !strings.HasPrefix(capCursor, "yes@") {
		t.Fatalf("TryCheckProfileCapability did not probe blocked proposal: cursor=%q", capCursor)
	}

	// Parameterless undo must find A-0001 via readWithLedgersChecked(Applied), not report "no undoable".
	_, undoErr := call(t, a, "enkeep_people_manage", map[string]any{"action": "undo"})
	if undoErr != nil && strings.Contains(undoErr.Error(), "no undoable person_card writeback found") {
		t.Fatalf("parameterless undo failed to see unloaded Applied ledger: %v", undoErr)
	}

	// readWithLedgers must wait out brief lock contention instead of returning empty ledgers.
	a.c.St.Lock()
	go func() {
		time.Sleep(40 * time.Millisecond)
		a.c.St.Unlock()
	}()
	contendedSt, doneContended := a.readWithLedgers(store.LedgerDomainProposals)
	doneContended()
	if len(contendedSt.Proposals) != 1 || contendedSt.Proposals[0].ID != "P-BLOCKED-1" {
		t.Fatalf("readWithLedgers under brief contention returned %+v, want P-BLOCKED-1", contendedSt.Proposals)
	}
}
