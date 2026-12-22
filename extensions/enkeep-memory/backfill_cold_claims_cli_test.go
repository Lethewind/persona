package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestBackfillColdClaimsCLIReadOnlyApplyAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"
	const secretMarker = "SYNTHETIC_PROSE_NEVER_IN_CLI_OUTPUT"

	ev := []entry.Evidence{{
		Source:       entry.SrcAssistant,
		Ref:          "chats/synth-cli-1",
		Day:          oldDay,
		N:            1,
		Workspace:    "project-maple",
		Who:          entry.WhoSelf,
		Role:         "user",
		SessionClass: entry.SessionDirectHuman,
		Authority:    entry.AuthDirectSelfStatement,
		Quote:        secretMarker,
	}}
	cl := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-maple"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-cli-1", oldDay, false,
		[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: "project-maple", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Observe(obs); err != nil {
		t.Fatal(err)
	}
	cl.SetSeen(ev)

	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}
	st.S.Entries["synth-cli-cold"] = &entry.Entry{
		ID: "synth-cli-cold", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Dormant, Origin: entry.Behavior, Text: secretMarker,
		First: oldDay, Last: oldDay, Count: 2, Evidence: ev, Claims: cl,
	}
	st.S.Entries["synth-cli-parent"] = &entry.Entry{
		ID: "synth-cli-parent", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic parent container",
		Members: []string{"synth-cli-cold"}, First: oldDay, Last: asOf, Count: 2,
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	// Reset ColdClaimsVersion to 0 to simulate pre-upgrade state.json.
	st.MutateEntry("synth-cli-parent").InvalidateColdClaimsSummary()
	if _, err := st.SaveHotStateOnly(); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Remove raw/ so dry-run proves zero directory creation.
	_ = os.RemoveAll(filepath.Join(dir, "raw"))

	// 1. Dry-run JSON report: read-only, zero directory creation, zero writes, content-free.
	var dryBuf bytes.Buffer
	dryRep, err := RunBackfillColdClaimsCLI(BackfillColdClaimsCLIOptions{
		StateDir: dir,
		DryRun:   true,
		JSON:     true,
		Out:      &dryBuf,
	})
	if err != nil {
		t.Fatalf("dry-run CLI: %v", err)
	}
	if !dryRep.DryRun || !dryRep.HasColdStore || dryRep.ContainersUpdated != 1 || dryRep.StateWritten {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}
	if _, err := os.Stat(filepath.Join(dir, "raw")); !os.IsNotExist(err) {
		t.Fatal("dry-run must not create raw/ directory")
	}
	if strings.Contains(dryBuf.String(), secretMarker) || strings.Contains(dryBuf.String(), "synth-cli-") {
		t.Fatalf("CLI JSON output must be strictly content-free, got: %s", dryBuf.String())
	}
	var decoded store.BackfillColdClaimsReport
	if err := json.Unmarshal(dryBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON output: %v", err)
	}

	// 2. Apply run: atomically writes state.json.
	var applyBuf bytes.Buffer
	applyRep, err := RunBackfillColdClaimsCLI(BackfillColdClaimsCLIOptions{
		StateDir: dir,
		Out:      &applyBuf,
	})
	if err != nil {
		t.Fatalf("apply CLI: %v", err)
	}
	if applyRep.ContainersUpdated != 1 || !applyRep.StateWritten {
		t.Fatalf("unexpected apply report: %+v", applyRep)
	}

	// 3. Re-run: strictly idempotent (0 updates, 0 writes).
	var rerunBuf bytes.Buffer
	rerunRep, err := RunBackfillColdClaimsCLI(BackfillColdClaimsCLIOptions{
		StateDir: dir,
		JSON:     true,
		Out:      &rerunBuf,
	})
	if err != nil {
		t.Fatalf("rerun CLI: %v", err)
	}
	if rerunRep.ContainersAlreadyReady != 1 || rerunRep.ContainersUpdated != 0 || rerunRep.StateWritten {
		t.Fatalf("expected 0-change idempotent CLI re-run, got %+v", rerunRep)
	}
}

func TestBackfillColdClaimsCLIRejectsRunningDaemonAndInFlightState(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.Entries["synth-guard-1"] = &entry.Entry{
		ID: "synth-guard-1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic guard parent",
		Members: []string{"synth-missing-cold"}, First: "2026-12-10", Last: "2026-12-14", Count: 1,
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// 1. Holding the shared serve lock simulates a running daemon; apply must refuse.
	sharedLock, err := acquireServeSharedLock(dir)
	if err != nil {
		t.Fatalf("acquireServeSharedLock: %v", err)
	}
	if _, err := RunBackfillColdClaimsCLI(BackfillColdClaimsCLIOptions{StateDir: dir}); err == nil {
		releaseServeLock(sharedLock)
		t.Fatal("expected apply backfill-cold-claims to fail while serve shared lock is held")
	}
	// Dry-run remains strictly read-only and still succeeds even while daemon runs.
	if _, err := RunBackfillColdClaimsCLI(BackfillColdClaimsCLIOptions{StateDir: dir, DryRun: true}); err != nil {
		releaseServeLock(sharedLock)
		t.Fatalf("dry-run should succeed while serve lock is held: %v", err)
	}
	releaseServeLock(sharedLock)

	// 2. Non-empty ClaimsReread state must also refuse apply.
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st2.Lock()
	st2.S.ClaimsReread = map[string][]string{"2026-12-14": {"chats/synth-guard@2026-12-14"}}
	if err := st2.Save(); err != nil {
		t.Fatal(err)
	}
	st2.Unlock()
	_ = st2.Close()

	if _, err := RunBackfillColdClaimsCLI(BackfillColdClaimsCLIOptions{StateDir: dir}); err == nil {
		t.Fatal("expected apply backfill-cold-claims to refuse non-empty ClaimsReread state")
	}
}

func TestHistoryPurgeInvalidatesAffectedColdClaims(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}
	cAnchor := &entry.Entry{
		ID: "synth-hp-cold-anchor", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Dormant, Origin: entry.Behavior, Text: "Cold anchor leaf",
		First: oldDay, Last: oldDay, Count: 1,
	}
	hAllHist := &entry.Entry{
		ID: "synth-hp-all-hist", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior, Text: "All history hot leaf",
		First: asOf, Last: asOf, Count: 1,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/hp-1", Day: asOf, Era: entry.EraHistory,
		}},
	}
	hMixed := &entry.Entry{
		ID: "synth-hp-mixed", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Mixed era hot leaf",
		First: asOf, Last: asOf, Count: 2,
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chats/hp-2", Day: asOf, Era: entry.EraHistory},
			{Source: entry.SrcAssistant, Ref: "chats/hp-3", Day: asOf},
		},
	}
	hDeadToMixed := &entry.Entry{
		ID: "synth-hp-dead-to-mixed", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Retired, Pinned: true, MergedInto: hMixed.ID,
		Text: "Hot dead pointing to mixed leaf", First: asOf, Last: asOf, Count: 1,
	}
	rPurged := &entry.Entry{
		ID: "synth-hp-parent-purged", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Container referencing purged leaf",
		Members: []string{hAllHist.ID, cAnchor.ID}, First: oldDay, Last: asOf, Count: 2,
	}
	rMixed := &entry.Entry{
		ID: "synth-hp-parent-mixed", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Container referencing trimmed mixed leaf via merge",
		Members: []string{hDeadToMixed.ID, cAnchor.ID}, First: oldDay, Last: asOf, Count: 2,
	}
	for _, e := range []*entry.Entry{cAnchor, hAllHist, hMixed, hDeadToMixed, rPurged, rMixed} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	rep, err := runHistoryPurge(dir, false)
	if err != nil {
		t.Fatalf("runHistoryPurge: %v", err)
	}
	if rep.Report == nil || rep.Report.PurgedEntries != 1 || len(rep.Report.TrimmedMixedIDs) != 1 {
		t.Fatalf("unexpected history purge report: %+v", rep.Report)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if reopened.S.Entries[rPurged.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("expected history-purge to invalidate ColdClaims on container referencing purged member")
	}
	if reopened.S.Entries[rMixed.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("expected history-purge to invalidate ColdClaims on container reaching trimmed mixed member")
	}
}
