package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	exits "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestWithdrawResolvesEntryMergeAliasesOnFullState(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	const (
		today          = "2026-12-10"
		project        = "project-orchard"
		visibleProject = "project-visible"
		oldID          = "i-withdraw-old"
		newID          = "i-withdraw-new"
		keepID         = "i-withdraw-keep"
		unique         = "Verify the synthetic valve rating before the weekly inspection"
		keep           = "Label the synthetic trays before the weekly inventory"
	)
	dir := t.TempDir()
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	projects := []entry.KBProject{{ID: project, Name: project}, {ID: visibleProject, Name: visibleProject}}
	stH.S.ActiveDays = []string{today}
	stH.S.Exits = &entry.Exits{Projects: projects}
	evidence := []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/synth-withdraw", Day: today,
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
	}}
	makeEntry := func(id, text string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action, Kind: entry.KindRule,
			Text: text, Status: entry.Stable, Origin: entry.Behavior, Count: 5, Last: today,
			Export:   &entry.ExportText{User: text},
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: project}, {Kind: entry.ScopeProject, Name: visibleProject}},
			Evidence: evidence,
		}
	}
	successor := makeEntry(newID, unique)
	claims := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: project}, {K: entry.ScopeProject, N: visibleProject}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-withdraw", today, false,
		[]entry.ClaimCoord{{S: entry.SrcAssistant, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user", Ws: project}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := claims.Observe(obs); err != nil {
		t.Fatal(err)
	}
	claims.SetSeen(evidence)
	successor.Claims = claims
	keepEntry := makeEntry(keepID, keep)
	keepEntry.Claims = claims
	stH.S.Entries = map[string]*entry.Entry{
		oldID:  {ID: oldID, Status: entry.Retired, MergedInto: newID},
		newID:  successor,
		keepID: keepEntry,
	}
	ev := aliasTestEvent(oldID, "chats/synth-withdraw-u")
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatal(err)
	}

	a := &app{
		c: &curate.Curator{
			St: stH, Hub: hubapi.None{}, Lang: "en",
			Cfg:  curate.Config{ClaimsRead: curate.ClaimsReadOn},
			Live: &curate.Live{},
		},
		dataDir: dir,
	}
	a.c.Publish()

	compile := func(in sharedClaimsInput) {
		t.Helper()
		_, err := exits.Compile(context.Background(), stH.S, exits.Options{
			Dir: dir, Lang: "en", Loc: time.UTC, Now: func() time.Time { return now },
			Hub: hubapi.None{}, Run: "test", Projects: projects,
			ClaimsSource: in.Source, ClaimsBase: in.Base,
			MutateEntry: func(id string) *entry.Entry { return stH.S.Entries[id] },
		})
		if err != nil {
			t.Fatalf("initial exit compile: %v", err)
		}
	}
	initial := buildSharedClaimsInput(stH.S, dir, curate.ClaimsReadOn, nil, nil, true)
	attachCarrierAliasesToClaimsInput(&initial, stH.S, offlineExitSources{}, false, true)
	compile(initial)

	readProject := func() string {
		raw, err := os.ReadFile(filepath.Join(dir, "agent", "projects", project+".md"))
		if err != nil {
			t.Fatalf("read project exit: %v", err)
		}
		return string(raw)
	}
	before := readProject()
	if strings.Contains(before, unique) || !strings.Contains(before, keep) {
		t.Fatalf("initial aliased project file has wrong entries:\n%s", before)
	}
	if len(exitIndex(dir)) == 0 {
		t.Fatalf("initial exit manifest has no indexed entries; withdrawal would skip recompilation")
	}
	if len(exitIndex(dir)[newID]) == 0 {
		t.Fatalf("successor %s is not in the exit index; the withdrawal substate would omit it", newID)
	}

	a.withdraw(context.Background())

	a.memCacheMu.RLock()
	withdrawAliases := a.memCache.aliases
	a.memCacheMu.RUnlock()
	if len(withdrawAliases[newID]) == 0 {
		t.Fatalf("withdraw alias resolution has no predecessor for %s (substate-only lookup lost the merged entry)", newID)
	}

	after := readProject()
	if !strings.Contains(after, keep) {
		t.Fatalf("withdraw project file lost the unrelated entry:\n%s", after)
	}
	if strings.Contains(after, unique) {
		t.Fatalf("withdraw reintroduced the excluded successor without full-state aliases:\n%s", after)
	}
}
