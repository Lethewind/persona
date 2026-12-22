package export

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthExportClaims(t *testing.T, id string, scopes []entry.ClaimScope, ws string) *entry.Claims {
	t.Helper()
	c := entry.NewClaims()
	coord := entry.ClaimCoord{
		S:   "S1",
		Cls: string(entry.SessionDirectHuman),
		Au:  string(entry.AuthDirectSelfStatement),
		Ro:  "user",
	}
	if ws != "" {
		coord.Ws = ws
	}
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: scopes, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-exp-"+id, "2026-12-01", false,
		[]entry.ClaimCoord{coord},
	)
	if err != nil {
		t.Fatalf("NewClaimObs(%s): %v", id, err)
	}
	if _, err := c.Observe(obs); err != nil {
		t.Fatalf("Observe(%s): %v", id, err)
	}
	return c
}

func synthExportFixture(t *testing.T) (*store.State, []entry.KBProject, []settle.ApplicabilityLogEvent) {
	t.Helper()
	projects := []entry.KBProject{
		{ID: "project-compost", Name: "project-compost"},
		{ID: "project-garden", Name: "project-garden"},
	}
	makeEntry := func(id string, facet entry.Facet, text string, count int, scopes []entry.Scope, claimScopes []entry.ClaimScope, ws string) *entry.Entry {
		ev := []entry.Evidence{{
			Source: "S1", Ref: "chats/synth-exp-" + id, Day: "2026-12-01", Workspace: ws,
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
			Authority: entry.AuthDirectSelfStatement,
		}}
		cl := synthExportClaims(t, id, claimScopes, ws)
		cl.SetSeen(ev)
		return &entry.Entry{
			ID:       id,
			Facet:    facet,
			Grain:    entry.Action,
			Text:     text,
			Status:   entry.Stable,
			Origin:   entry.Behavior,
			Count:    count,
			Kinds:    []string{"S1", "S3"},
			Last:     "2026-12-10",
			Scopes:   scopes,
			Evidence: ev,
			Claims:   cl,
		}
	}

	st := &store.State{Entries: map[string]*entry.Entry{}}
	add := func(e *entry.Entry) { st.Entries[e.ID] = e }

	globalSc := []entry.Scope{{Kind: entry.ScopeGlobal}}
	globalCl := []entry.ClaimScope{{K: entry.ScopeGlobal}}
	compostSc := []entry.Scope{{Kind: entry.ScopeProject, Name: "project-compost"}}
	compostCl := []entry.ClaimScope{{K: entry.ScopeProject, N: "project-compost"}}
	gardenSc := []entry.Scope{{Kind: entry.ScopeProject, Name: "project-garden"}}
	gardenCl := []entry.ClaimScope{{K: entry.ScopeProject, N: "project-garden"}}

	add(makeEntry("i-keep", entry.Interaction, "Water seed trays before dawn.", 10, globalSc, globalCl, ""))
	add(makeEntry("i-excl-compost", entry.Interaction, "Mist fern fronds after sunset.", 8, globalSc, globalCl, ""))
	add(makeEntry("i-excl-all", entry.Interaction, "Stack terracotta pots on the north wall.", 6, globalSc, globalCl, ""))
	add(makeEntry("i-reading-only", entry.Interaction, "Rinse clay pots with warm water.", 4, globalSc, globalCl, ""))

	add(makeEntry("p-compost-excl", entry.Interaction, "Turn compost bins every Tuesday.", 7, compostSc, compostCl, "project-compost"))
	add(makeEntry("p-compost-keep", entry.Interaction, "Shred dry oak leaves before adding.", 5, compostSc, compostCl, "project-compost"))
	add(makeEntry("p-garden-keep", entry.Interaction, "Prune tomato suckers in the morning.", 5, gardenSc, gardenCl, "project-garden"))

	tKeep := makeEntry("t-keep", entry.Tools, "Check kiln-alpha vents before firing.", 5, globalSc, globalCl, "")
	tKeep.Object = "kiln-alpha"
	add(tKeep)

	tExcl := makeEntry("t-excl-all", entry.Tools, "Preheat kiln-beta on low flame first.", 3, globalSc, globalCl, "")
	tExcl.Object = "kiln-beta"
	add(tExcl)

	wKeep := makeEntry("w-commit-keep", entry.World, "Deliver herb seeds before Friday", 5, globalSc, globalCl, "")
	wKeep.Commitment = &entry.Commitment{From: "self", To: "person:p1", What: "Deliver herb seeds before Friday", Due: "2026-12-20"}
	add(wKeep)

	wExcl := makeEntry("w-commit-excl", entry.World, "Send dahlia bulbs to neighbor", 3, globalSc, globalCl, "")
	wExcl.Commitment = &entry.Commitment{From: "self", To: "person:p1", What: "Send dahlia bulbs to neighbor", Due: "2026-12-20"}
	add(wExcl)

	log := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-02T00:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "i-excl-compost",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-1", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-02T00:01:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "i-excl-all",
			Dimension: settle.CorrectionDimensionPlace,
			All:       true,
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-2", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-02T00:02:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "i-reading-only",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:        settle.ApplicabilityByReading,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/r-1", Day: "2026-12-02"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-02T00:03:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "p-compost-excl",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-3", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-02T00:04:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "t-excl-all",
			Dimension: settle.CorrectionDimensionPlace,
			All:       true,
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-4", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-02T00:05:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "w-commit-excl",
			Dimension: settle.CorrectionDimensionPlace,
			All:       true,
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-5", Day: "2026-12-02", N: 1},
		}),
	}
	return st, projects, log
}

func makeExportClaimsSource(st *store.State, mode string, projects []entry.KBProject, log []settle.ApplicabilityLogEvent) *exitline.ClaimsSource {
	if mode == exitline.ClaimsReadOff {
		return nil
	}
	return &exitline.ClaimsSource{
		Mode:              mode,
		Lookup:            store.EntryLookup(st),
		Corrections:       log,
		CorrectionIndex:   settle.NewApplicabilityCorrectionIndex(log),
		CorrectionsLoaded: true,
		GroupOf:           settle.DefaultCorrectionGroupID,
		KnownProjects:     settle.KnownProjectsFromKB(projects),
		MainSpaceNames:    settle.NormalizeMainSpaceNames(nil),
	}
}

func TestExportClaimsReadOffAndShadowByteIdenticalLiteral(t *testing.T) {
	fixedNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	wantInstructions := strings.Join([]string{
		"# About the user (curated by enkeep-memory)",
		"",
		"## Working with the user",
		"- Water seed trays before dawn.",
		"- Mist fern fronds after sunset.",
		"- Stack terracotta pots on the north wall.",
		"- Rinse clay pots with warm water.",
		"",
		"## Machines and tools",
		"- How to use the machines and tools, their pitfalls and limits are in the skill enkeep-machines-and-tools: kiln-alpha, kiln-beta.",
		"",
		"## People, projects and open commitments",
		"- Deliver herb seeds before Friday (due 2026-12-20)",
		"- Send dahlia bulbs to neighbor (due 2026-12-20)",
		"- Projects with the most entries: project-compost, project-garden",
		"",
		"- Lines marked inferred or evaluation on people pages are for reference only; do not pass them on.",
		"- For a specific person, project, system, machine or account, or before choosing for the user at a fork, call decisions_query to look up the user's curated entries first; before dispatching work, reporting or asking the user, query with one occasion word as the tag (dispatch, report, ask, task) for that occasion's rules and their exceptions.",
		"",
	}, "\n")

	wantCompost := strings.Join([]string{
		"# Project context: project-compost",
		"",
		"## Working with the user (general)",
		"- Water seed trays before dawn.",
		"- Mist fern fronds after sunset.",
		"- Stack terracotta pots on the north wall.",
		"",
		"## Project-specific rules",
		"- Turn compost bins every Tuesday.",
		"- Shred dry oak leaves before adding.",
		"",
	}, "\n")

	wantGarden := strings.Join([]string{
		"# Project context: project-garden",
		"",
		"## Working with the user (general)",
		"- Water seed trays before dawn.",
		"- Mist fern fronds after sunset.",
		"- Stack terracotta pots on the north wall.",
		"",
		"## Project-specific rules",
		"- Prune tomato suckers in the morning.",
		"",
	}, "\n")

	wantSkillDesc, _ := json.Marshal("The user's handbook of machines and tools: how to reach and use them, pitfalls, limits. Read when working with: kiln-alpha, kiln-beta")
	wantSkill := strings.Join([]string{
		"---",
		"name: enkeep-machines-and-tools",
		"description: " + string(wantSkillDesc),
		"---",
		"",
		"# Machines and tools",
		"",
		"## kiln-alpha",
		"- Check kiln-alpha vents before firing.",
		"",
		"## kiln-beta",
		"- Preheat kiln-beta on low flame first.",
		"",
	}, "\n")

	wantInbox := strings.Join([]string{
		"# About the user (curated by enkeep-memory)",
		"",
		"## People who matter and open commitments",
		"- Deliver herb seeds before Friday (due 2026-12-20)",
		"- Send dahlia bulbs to neighbor (due 2026-12-20)",
		"",
	}, "\n")

	for _, mode := range []string{exitline.ClaimsReadOff, exitline.ClaimsReadShadow} {
		t.Run(mode, func(t *testing.T) {
			st, projects, log := synthExportFixture(t)
			dir := t.TempDir()
			_, err := Compile(context.Background(), st, Options{
				Dir:          dir,
				Lang:         "en",
				Loc:          time.UTC,
				Now:          func() time.Time { return fixedNow },
				Projects:     projects,
				ClaimsSource: makeExportClaimsSource(st, mode, projects, log),
			})
			if err != nil {
				t.Fatalf("Compile(%s): %v", mode, err)
			}
			checks := map[string]string{
				InstructionsPath: wantInstructions,
				filepath.Join(ProjectsDir, "project-compost.md"): wantCompost,
				filepath.Join(ProjectsDir, "project-garden.md"):  wantGarden,
				filepath.Join(SkillsDir, ToolsSkill, "SKILL.md"): wantSkill,
				InboxContextPath: wantInbox,
			}
			for rel, want := range checks {
				gotBytes, err := os.ReadFile(filepath.Join(dir, rel))
				if err != nil {
					t.Fatalf("%s: read %s: %v", mode, rel, err)
				}
				if string(gotBytes) != want {
					t.Fatalf("%s: %s byte mismatch:\n--- got ---\n%s\n--- want ---\n%s", mode, rel, string(gotBytes), want)
				}
			}
		})
	}
}

func TestExportClaimsReadOnEnforcesOccasionExclusionsAndSameDayFlush(t *testing.T) {
	fixedNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	st, projects, log := synthExportFixture(t)
	dir := t.TempDir()

	// Step 1: compile once under off so instructions.md is already written today
	// carrying i-excl-all; Step 2 under on MUST flush instructions.md same day.
	repOff, err := Compile(context.Background(), st, Options{
		Dir:      dir,
		Lang:     "en",
		Loc:      time.UTC,
		Now:      func() time.Time { return fixedNow },
		Projects: projects,
	})
	if err != nil {
		t.Fatalf("initial off Compile: %v", err)
	}
	if !repOff.Files[InstructionsPath].Written {
		t.Fatalf("precondition: expected initial instructions.md written, got %+v", repOff.Files[InstructionsPath])
	}

	repOn, err := Compile(context.Background(), st, Options{
		Dir:          dir,
		Lang:         "en",
		Loc:          time.UTC,
		Now:          func() time.Time { return fixedNow },
		Projects:     projects,
		ClaimsSource: makeExportClaimsSource(st, exitline.ClaimsReadOn, projects, log),
	})
	if err != nil {
		t.Fatalf("on Compile: %v", err)
	}
	if repOn.Deferred || !repOn.Files[InstructionsPath].Written {
		t.Fatalf("same-day newly excluded Exit A entry must flush immediately: deferred=%v file=%+v", repOn.Deferred, repOn.Files[InstructionsPath])
	}

	wantInstructionsOn := strings.Join([]string{
		"# About the user (curated by enkeep-memory)",
		"",
		"## Working with the user",
		"- Water seed trays before dawn.",
		"- Mist fern fronds after sunset.",
		"- Rinse clay pots with warm water.",
		"",
		"## Machines and tools",
		"- How to use the machines and tools, their pitfalls and limits are in the skill enkeep-machines-and-tools: kiln-alpha.",
		"",
		"## People, projects and open commitments",
		"- Deliver herb seeds before Friday (due 2026-12-20)",
		"- Projects with the most entries: project-compost, project-garden",
		"",
		"- Lines marked inferred or evaluation on people pages are for reference only; do not pass them on.",
		"- For a specific person, project, system, machine or account, or before choosing for the user at a fork, call decisions_query to look up the user's curated entries first; before dispatching work, reporting or asking the user, query with one occasion word as the tag (dispatch, report, ask, task) for that occasion's rules and their exceptions.",
		"",
	}, "\n")

	// Notice: project-compost omits BOTH p-compost-excl AND global i-excl-compost
	// (general section), while keeping reading-grade-only i-reading-only!
	wantCompostOn := strings.Join([]string{
		"# Project context: project-compost",
		"",
		"## Working with the user (general)",
		"- Water seed trays before dawn.",
		"- Rinse clay pots with warm water.",
		"",
		"## Project-specific rules",
		"- Shred dry oak leaves before adding.",
		"",
	}, "\n")

	wantGardenOn := strings.Join([]string{
		"# Project context: project-garden",
		"",
		"## Working with the user (general)",
		"- Water seed trays before dawn.",
		"- Mist fern fronds after sunset.",
		"- Rinse clay pots with warm water.",
		"",
		"## Project-specific rules",
		"- Prune tomato suckers in the morning.",
		"",
	}, "\n")

	wantSkillDescOn, _ := json.Marshal("The user's handbook of machines and tools: how to reach and use them, pitfalls, limits. Read when working with: kiln-alpha")
	wantSkillOn := strings.Join([]string{
		"---",
		"name: enkeep-machines-and-tools",
		"description: " + string(wantSkillDescOn),
		"---",
		"",
		"# Machines and tools",
		"",
		"## kiln-alpha",
		"- Check kiln-alpha vents before firing.",
		"",
	}, "\n")

	wantInboxOn := strings.Join([]string{
		"# About the user (curated by enkeep-memory)",
		"",
		"## People who matter and open commitments",
		"- Deliver herb seeds before Friday (due 2026-12-20)",
		"",
	}, "\n")

	checks := map[string]string{
		InstructionsPath: wantInstructionsOn,
		filepath.Join(ProjectsDir, "project-compost.md"): wantCompostOn,
		filepath.Join(ProjectsDir, "project-garden.md"):  wantGardenOn,
		filepath.Join(SkillsDir, ToolsSkill, "SKILL.md"): wantSkillOn,
		InboxContextPath: wantInboxOn,
	}
	for rel, want := range checks {
		gotBytes, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatalf("on: read %s: %v", rel, err)
		}
		if string(gotBytes) != want {
			t.Fatalf("on: %s byte mismatch:\n--- got ---\n%s\n--- want ---\n%s", rel, string(gotBytes), want)
		}
	}
}
