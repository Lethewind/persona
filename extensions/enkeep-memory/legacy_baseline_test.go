package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	exits "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func buildLegacyBaselineClaims(t *testing.T, e *entry.Entry, key entry.ClaimKey, coord entry.ClaimCoord, day string) *entry.Claims {
	t.Helper()
	c := entry.NewClaims()
	obs, err := entry.NewClaimObs(key, "", "", "chats/"+e.ID, day, false, []entry.ClaimCoord{coord})
	if err != nil {
		t.Fatalf("NewClaimObs(%s): %v", e.ID, err)
	}
	if err := c.Apply(obs); err != nil {
		t.Fatalf("Apply(%s): %v", e.ID, err)
	}
	c.Seen = entry.ClaimsSeenDigest(e.Evidence)
	return c
}

func buildLegacyBaselineFixture(t *testing.T) string {
	t.Helper()
	const today = "2026-12-09"
	dir := t.TempDir()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	orchardCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-orchard", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	aboutCoord := entry.ClaimCoord{S: entry.SrcAbout, RK: "about", Ro: "user"}

	stH.S.ActiveDays = []string{"2026-12-08", today}
	stH.S.Exits = &entry.Exits{
		Projects: []entry.KBProject{
			{ID: "proj-orchard", Name: "project-orchard"},
		},
	}

	makeGlobalRule := func(id, text string, last string) *entry.Entry {
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-11-01", Last: last,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: last,
				SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildLegacyBaselineClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			mainCoord, last,
		)
		return e
	}

	stH.S.Entries["synth-base-rule-01"] = makeGlobalRule("synth-base-rule-01", "Label stoneware kiln test tiles with cone rating and firing date", "2026-12-08")
	stH.S.Entries["synth-base-rule-02"] = makeGlobalRule("synth-base-rule-02", "Keep porcelain slip batches sealed in labeled jars between runs", "2026-12-07")
	stH.S.Entries["synth-base-excl"] = makeGlobalRule("synth-base-excl", "Measure greenhouse humidity before watering winter fern trays", "2026-12-08")
	stH.S.Entries["synth-base-rule-bk"] = makeGlobalRule("synth-base-rule-bk", "Inspect clay pugmill filters before mixing new terracotta batches", "2026-12-08")

	projRule := &entry.Entry{
		ID: "synth-base-proj", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text:   "Verify irrigation pressure gauge inside project-orchard before opening valves",
		Choice: "Verify irrigation pressure gauge inside project-orchard before opening valves",
		Count:  3, First: "2026-11-05", Last: "2026-12-08",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-orchard"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-base-proj", Day: "2026-12-08",
			Workspace: "project-orchard", SessionClass: entry.SessionCodingAgent, Role: "user", Who: entry.WhoSelf,
			Quote: "Verify irrigation pressure gauge inside project-orchard before opening valves",
		}},
	}
	projRule.Claims = buildLegacyBaselineClaims(t, projRule,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-orchard"}}, Ss: entry.ClaimStated, D: true},
		orchardCoord, "2026-12-08",
	)
	stH.S.Entries[projRule.ID] = projRule

	prinEntry := &entry.Entry{
		ID: "synth-base-prin", Facet: entry.Judgement, Status: entry.Stable, Origin: entry.SelfReport,
		Text:  "Prefer three small test tiles over guessing a full kiln glaze schedule",
		Count: 3, First: "2026-11-02", Last: "2026-12-08",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-base-prin", Day: "2026-12-08",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf,
			Quote: "Prefer three small test tiles over guessing a full kiln glaze schedule",
		}},
	}
	prinEntry.Claims = buildLegacyBaselineClaims(t, prinEntry,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		mainCoord, "2026-12-08",
	)
	stH.S.Entries[prinEntry.ID] = prinEntry

	coreBacking := &entry.Entry{
		ID: "synth-base-core-bk", Facet: entry.Persona, Type: "role", Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Runs a weekend botanical pottery studio", Count: 2, First: "2026-11-01", Last: "2026-12-08",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout, Ref: "about/synth-base-core-bk", Day: "2026-11-01",
			Role: "user", Who: entry.WhoSelf, Quote: "Runs a weekend botanical pottery studio",
		}},
	}
	coreBacking.Claims = buildLegacyBaselineClaims(t, coreBacking,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		aboutCoord, "2026-11-01",
	)
	stH.S.Entries[coreBacking.ID] = coreBacking

	ovBacking := &entry.Entry{
		ID: "synth-base-ov-bk", Facet: entry.Judgement, Status: entry.Stable, Origin: entry.Behavior,
		Text:  "Document glaze shrinkage percentages in a single studio notebook",
		Count: 2, First: "2026-11-03", Last: "2026-12-08",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-base-ov-bk", Day: "2026-12-08",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf,
			Quote: "Document glaze shrinkage percentages in a single studio notebook",
		}},
	}
	ovBacking.Claims = buildLegacyBaselineClaims(t, ovBacking,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		mainCoord, "2026-12-08",
	)
	stH.S.Entries[ovBacking.ID] = ovBacking

	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	ls := ledger.NewState()
	ls.Rules["lr-base-core"] = &ledger.LedgerRule{
		ID: "lr-base-core", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCommunicate,
		Text:   "Mention clay body shrinkage when proposing botanical planter dimensions",
		Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, UserEdited: true,
		EvidenceIDs: []string{coreBacking.ID}, EvidenceCount: 2, LastEvidenceAt: "2026-12-08",
	}
	ls.Rules["lr-base-active"] = &ledger.LedgerRule{
		ID: "lr-base-active", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text:   "Inspect clay pugmill filters before mixing new terracotta batches",
		Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, UserEdited: true,
		EvidenceIDs: []string{"synth-base-rule-bk"}, EvidenceCount: 2, LastEvidenceAt: "2026-12-08",
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:3c9e7a51bd"] = &overview.Pattern{
			ID: "ov:3c9e7a51bd", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.Core, Text: "Document glaze shrinkage percentages in a single studio notebook",
			EvidenceIDs: []string{ovBacking.ID}, ScenesCount: 3, SourcesCount: 4, UniqueQuotes: 3, LastEvidence: "2026-12-08",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	pt := &portrait.Portrait{
		Version:     portrait.CurrentVersion,
		GeneratedAt: "2026-12-08",
		Sections: []portrait.DimensionSection{
			{
				Dimension: entry.PortraitDimIdentityStage,
				Group:     portrait.GroupGeneral,
				Claims: []portrait.PortraitClaim{{
					ID: "pc-base-id", Dimension: entry.PortraitDimIdentityStage,
					Text: "Weekend ceramic glaze experimenter keeping studio notebooks", Status: entry.PortraitStatusConfirmed,
					SourceKind: portrait.SourceSelfStatement, EvidenceIDs: []string{coreBacking.ID}, UpdatedAt: "2026-12-08",
				}},
			},
			{
				Dimension: entry.PortraitDimCommunicationCognition,
				Group:     portrait.GroupGeneral,
				Claims: []portrait.PortraitClaim{{
					ID: "pc-base-comm", Dimension: entry.PortraitDimCommunicationCognition,
					Text: "Prefers compact tables for clay shrinkage comparisons", Status: entry.PortraitStatusConfirmed,
					SourceKind: portrait.SourceSelfStatement, EvidenceIDs: []string{coreBacking.ID}, UpdatedAt: "2026-12-08",
				}},
			},
			{
				Dimension: entry.PortraitDimHealthLifestyle,
				Group:     portrait.GroupSensitive,
				Claims: []portrait.PortraitClaim{{
					ID: "pc-base-sens", Dimension: entry.PortraitDimHealthLifestyle,
					Text: "Sensitive synthetic pollen sleep note excluded from standing", Status: entry.PortraitStatusConfirmed,
					SourceKind: portrait.SourceSelfStatement, Categories: []string{entry.CatHealth}, EvidenceIDs: []string{coreBacking.ID}, UpdatedAt: "2026-12-08",
				}},
			},
		},
	}
	if err := portrait.Save(dir, pt); err != nil {
		t.Fatal(err)
	}

	evExcl := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-08T10:00:00Z", Type: settle.ApplicabilityNotHere, Group: "synth-base-excl",
		Dimension: settle.CorrectionDimensionPlace, Place: &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-base-u1", Day: "2026-12-08", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{evExcl}); err != nil {
		t.Fatal(err)
	}

	pair := store.FinalizeApplicabilityPairEvent(store.ApplicabilityPairEvent{
		At:     "2026-12-08T10:05:00Z",
		Type:   store.ApplicabilityPairType,
		A:      "synth-base-rule-01",
		B:      "synth-base-rule-02",
		By:     settle.ApplicabilityByUser,
		Reason: "boundary unstated between kiln glaze tests",
		Basis:  settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-base-pair", Day: "2026-12-08", N: 1},
	})
	if _, _, err := store.AppendApplicabilityPairs(dir, []store.ApplicabilityPairEvent{pair}); err != nil {
		t.Fatal(err)
	}

	return dir
}

type legacyBaselineArtifacts struct {
	MemoryEntriesJSON string
	CompileTextJSON   string
	CompileTraceJSON  string
	ExitsFilesJSON    string
	ExitAuditJSON     string
}

func runLegacyBaselineSuite(t *testing.T, dir, claimsMode string) legacyBaselineArtifacts {
	t.Helper()
	const today = "2026-12-09"
	fixedNow := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	memsrc.ClearPagePoolCache()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ledH, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := portrait.LoadExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{
		St:   stH,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
	}
	c.Publish()
	a := &app{
		c:            c,
		dataDir:      dir,
		ov:           ovH,
		led:          ledH,
		portraitSnap: pt,
	}
	cfgRaw, err := json.Marshal(map[string]any{
		"claims_read":        claimsMode,
		"wire_applicability": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.UpdateConfig(cfgRaw); err != nil {
		t.Fatalf("UpdateConfig(%s): %v", claimsMode, err)
	}

	// 1. memory.entries JSON through production app.memoryPage.
	res, _, err := a.memoryPage(memsrc.Params{
		Contribution: memorySourceID,
		Limit:        200,
		AsOfDay:      today,
	})
	if err != nil {
		t.Fatalf("memoryPage(%s): %v", claimsMode, err)
	}
	memJSON, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}

	// 2 & 3. CompileResidentWithOptions text and ExitTrace.
	st, err := readState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	claimsIn := buildSharedClaimsInput(st, dir, claimsMode, nil, nil, true)
	extras := offlineExitExtras(st, src, offlinePersonPortraitsWithClaims(st, nil, today, "en", claimsIn, nil), today, ledger.DefaultPolicy())
	cands, traces := memsrc.CompileResidentWithOptions(st, extras, memsrc.ResidentBytes, newResidentCompileOptions(today, "", claimsIn))
	type candLine struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	lines := make([]candLine, 0, len(cands))
	for _, cd := range cands {
		lines = append(lines, candLine{ID: cd.ID, Text: cd.Text})
	}
	compileTextJSON, err := json.Marshal(lines)
	if err != nil {
		t.Fatal(err)
	}
	compileTraceJSON, err := json.Marshal(traces)
	if err != nil {
		t.Fatal(err)
	}

	// 4. exits static files via exits.Preview (fixed clock).
	var projects []entry.KBProject
	if st.Exits != nil {
		projects = st.Exits.Projects
	}
	prevFiles, err := exits.Preview(context.Background(), st, exits.Options{
		Lang:         "en",
		Loc:          time.UTC,
		Now:          func() time.Time { return fixedNow },
		Projects:     projects,
		ClaimsSource: claimsIn.Source,
		ClaimsBase:   claimsIn.Base,
	})
	if err != nil {
		t.Fatalf("exits.Preview(%s): %v", claimsMode, err)
	}
	sort.Slice(prevFiles, func(i, j int) bool { return prevFiles[i].Path < prevFiles[j].Path })
	type staticFile struct {
		Path    string `json:"path"`
		Exit    string `json:"exit"`
		Content string `json:"content"`
	}
	sf := make([]staticFile, 0, len(prevFiles))
	for _, f := range prevFiles {
		sf = append(sf, staticFile{Path: f.Path, Exit: f.Exit, Content: f.Content})
	}
	exitsFilesJSON, err := json.Marshal(sf)
	if err != nil {
		t.Fatal(err)
	}

	// 5. exit-audit -list legacy JSON report.
	auditRep, err := runExitAudit(exitAuditOpts{
		State:         dir,
		ClaimsRead:    claimsMode,
		Today:         today,
		Lang:          "en",
		ResidentBytes: memsrc.ResidentBytes,
		List:          memsrc.StandingProfileLegacy,
	})
	if err != nil {
		t.Fatalf("runExitAudit(%s): %v", claimsMode, err)
	}
	auditJSON, err := json.Marshal(auditRep)
	if err != nil {
		t.Fatal(err)
	}

	return legacyBaselineArtifacts{
		MemoryEntriesJSON: string(memJSON),
		CompileTextJSON:   string(compileTextJSON),
		CompileTraceJSON:  string(compileTraceJSON),
		ExitsFilesJSON:    string(exitsFilesJSON),
		ExitAuditJSON:     string(auditJSON),
	}
}

// legacyBaselineOff and legacyBaselineOnWireOff are the outputs the previous
// release (before the applicability standing profile existed) produced for
// buildLegacyBaselineFixture with the default configuration. They are
// hand-pinned literals: the default legacy profile must keep every exit
// byte-identical, with claims_read off and with claims_read on while
// wire_applicability stays off.
var legacyBaselineOff = legacyBaselineArtifacts{
	MemoryEntriesJSON: `{"entries":[{"id":"pc-base-id","text":"[画]Weekend ceramic glaze experimenter keeping studio notebooks","facet":"persona","status":"active","standing":true,"rank":989,"subjects":["我的画像","我是谁","身份","处境","关于我","portrait","identity","身份与转型处境","identity_stage"]},{"id":"pc-base-comm","text":"[画]Prefers compact tables for clay shrinkage comparisons","facet":"persona","status":"active","standing":true,"rank":988,"subjects":["我的画像","沟通模式","认知模式","表达风格","portrait","communication","沟通与认知模式","communication_cognition"]},{"id":"lr-base-active","text":"Inspect clay pugmill filters before mixing new terracotta batches","facet":"interaction","status":"active","standing":true,"rank":987,"subjects":["Inspect","clay","pugmill","filters","before","mixing","new","terracotta","batches"]},{"id":"synth-base-excl","text":"Measure greenhouse humidity before watering winter fern trays","facet":"interaction","status":"active","standing":true,"rank":986,"subjects":["Measure","greenhouse","humidity","before","watering","winter","fern","trays"]},{"id":"synth-base-rule-01","text":"Label stoneware kiln test tiles with cone rating and firing date","facet":"interaction","status":"active","standing":true,"rank":985,"subjects":["Label","stoneware","kiln","test","tiles","with","cone","rating","firing","date"]},{"id":"synth-base-rule-02","text":"Keep porcelain slip batches sealed in labeled jars between runs","facet":"interaction","status":"active","standing":true,"rank":984,"subjects":["Keep","porcelain","slip","batches","sealed","labeled","jars","between","runs"]},{"id":"synth-base-proj","text":"Verify irrigation pressure gauge inside project-orchard before opening valves","facet":"interaction","status":"active","standing":true,"rank":983,"subjects":["project-orchard","Verify","irrigation","pressure","gauge","inside","before","opening","valves","scope:project:proj-orchard"]},{"id":"ov:pattern:3c9e7a51bd","text":"[原]Document glaze shrinkage percentages in a single studio notebook","facet":"judgement","status":"active","standing":true,"rank":982,"subjects":["Document","glaze","shrinkage","percentages","single","studio","notebook"]},{"id":"synth-base-prin","text":"Prefer three small test tiles over guessing a full kiln glaze schedule","facet":"judgement","status":"active","standing":true,"rank":981,"subjects":["Prefer","three","small","test","tiles","over","guessing","full","kiln","glaze","schedule"]},{"id":"profile:overview","text":"用户侧写汇总（我是怎样的人）：和 AI 协作：Measure greenhouse humidity before watering winter fern trays；默认判断：Prefer three small test tiles over guessing a full kiln glaze schedule；个人与近况：Runs a weekend botanical pottery studio。","facet":"persona","status":"active","rank":995,"subjects":["用户侧写","我是怎样的人","关于我","profile","summary"]},{"id":"profile:interaction","text":"用户侧写·和AI交互：Measure greenhouse humidity before watering winter fern trays；Verify irrigation pressure gauge inside project-orchard before opening valves；Label stoneware kiln test tiles with cone rating and firing date。","facet":"interaction","status":"active","rank":990,"subjects":["用户侧写","和AI交互","偏好","规矩","interaction","project-orchard"]},{"id":"profile:judgement","text":"用户侧写·默认判断：Prefer three small test tiles over guessing a full kiln glaze schedule；Document glaze shrinkage percentages in a single studio notebook。","facet":"judgement","status":"active","rank":990,"subjects":["用户侧写","默认判断","决策","取舍","judgement"]},{"id":"profile:persona","text":"用户侧写·人物理解与近况：Runs a weekend botanical pottery studio。","facet":"persona","status":"active","rank":990,"subjects":["用户侧写","关于我","近况","个人风格","persona"]},{"id":"portrait:identity_stage","text":"我的画像·身份与转型处境：Weekend ceramic glaze experimenter keeping studio notebooks。","facet":"persona","status":"active","rank":985,"subjects":["我的画像","我是谁","身份","处境","关于我","portrait","identity","身份与转型处境","identity_stage"]},{"id":"portrait:communication_cognition","text":"我的画像·沟通与认知模式：Prefers compact tables for clay shrinkage comparisons。","facet":"persona","status":"active","rank":980,"subjects":["我的画像","沟通模式","认知模式","表达风格","portrait","communication","沟通与认知模式","communication_cognition"]},{"id":"portrait:cat:health:pc-base-sens","text":"我的画像·健康与作息：Sensitive synthetic pollen sleep note excluded from standing","facet":"persona","status":"active","categories":["health"],"rank":920,"subjects":["我的画像","健康","作息","睡眠","portrait","health","健康与作息","health_lifestyle"]},{"id":"lr-base-core","text":"Mention clay body shrinkage when proposing botanical planter dimensions","facet":"interaction","status":"active","rank":910,"subjects":["Mention","clay","body","shrinkage","when","proposing","botanical","planter","dimensions"]},{"id":"synth-base-core-bk","text":"Runs a weekend botanical pottery studio 原话：「Runs a weekend botanical pottery studio」（2026-11-01）","facet":"persona","status":"active","rank":820,"subjects":["Runs","weekend","botanical","pottery","studio"]},{"id":"synth-base-rule-bk","text":"Inspect clay pugmill filters before mixing new terracotta batches 原话：「Inspect clay pugmill filters before mixing new terracotta batches」（2026-12-08）","facet":"interaction","status":"active","rank":820,"subjects":["Inspect","clay","pugmill","filters","before","mixing","new","terracotta","batches"]},{"id":"synth-base-ov-bk","text":"Document glaze shrinkage percentages in a single studio notebook 原话：「Document glaze shrinkage percentages in a single studio notebook」（2026-12-08）","facet":"judgement","status":"active","rank":261}],"tagged":true,"has_more":false}`,
	CompileTextJSON:   `[{"id":"pc-base-id","text":"[画]Weekend ceramic glaze experimenter keeping studio notebooks"},{"id":"pc-base-comm","text":"[画]Prefers compact tables for clay shrinkage comparisons"},{"id":"lr-base-active","text":"Inspect clay pugmill filters before mixing new terracotta batches"},{"id":"synth-base-excl","text":"Measure greenhouse humidity before watering winter fern trays"},{"id":"synth-base-rule-01","text":"Label stoneware kiln test tiles with cone rating and firing date"},{"id":"synth-base-rule-02","text":"Keep porcelain slip batches sealed in labeled jars between runs"},{"id":"synth-base-proj","text":"Verify irrigation pressure gauge inside project-orchard before opening valves"},{"id":"ov:pattern:3c9e7a51bd","text":"[原]Document glaze shrinkage percentages in a single studio notebook"},{"id":"synth-base-prin","text":"Prefer three small test tiles over guessing a full kiln glaze schedule"}]`,
	CompileTraceJSON:  `[{"id":"lr-base-active","kind":"ledger_rule","text":"Inspect clay pugmill filters before mixing new terracotta batches","disposition":"standing","slot":"band2_contract"},{"id":"pc-base-id","kind":"portrait_claim","text":"[画]Weekend ceramic glaze experimenter keeping studio notebooks","disposition":"standing","slot":"band1_profile"},{"id":"pc-base-comm","kind":"portrait_claim","text":"[画]Prefers compact tables for clay shrinkage comparisons","disposition":"standing","slot":"band1_profile"},{"id":"ov:pattern:3c9e7a51bd","kind":"entry","text":"[原]Document glaze shrinkage percentages in a single studio notebook","disposition":"standing","slot":"band3_principle"},{"id":"synth-base-core-bk","kind":"entry","text":"Runs a weekend botanical pottery studio","disposition":"covered_by_standing","covered_by":"pc-base-id"},{"id":"synth-base-excl","kind":"entry","text":"Measure greenhouse humidity before watering winter fern trays","disposition":"standing","slot":"band2_contract"},{"id":"synth-base-prin","kind":"entry","text":"Prefer three small test tiles over guessing a full kiln glaze schedule","disposition":"standing","slot":"band3_principle"},{"id":"synth-base-proj","kind":"entry","text":"Verify irrigation pressure gauge inside project-orchard before opening valves","disposition":"standing","slot":"band2_contract"},{"id":"synth-base-rule-01","kind":"entry","text":"Label stoneware kiln test tiles with cone rating and firing date","disposition":"standing","slot":"band2_contract"},{"id":"synth-base-rule-02","kind":"entry","text":"Keep porcelain slip batches sealed in labeled jars between runs","disposition":"standing","slot":"band2_contract"},{"id":"synth-base-rule-bk","kind":"entry","text":"Inspect clay pugmill filters before mixing new terracotta batches","disposition":"covered_by_standing","covered_by":"lr-base-active"},{"id":"lr-base-core","kind":"ledger_rule","text":"Mention clay body shrinkage when proposing botanical planter dimensions","disposition":"excluded","exclude_reason":"ephemeral_expired"},{"id":"pc-base-sens","kind":"portrait_claim","text":"Sensitive synthetic pollen sleep note excluded from standing","disposition":"recall_only","exclude_reason":"sensitive_scene_gated"}]`,
	ExitsFilesJSON:    `[{"path":"agent/projects/proj-orchard.md","exit":"D","content":"# Project context: project-orchard\n\n## Working with the user (general)\n- Measure greenhouse humidity before watering winter fern trays\n- Label stoneware kiln test tiles with cone rating and firing date\n- Inspect clay pugmill filters before mixing new terracotta batches\n\n## Project-specific rules\n- Verify irrigation pressure gauge inside project-orchard before opening valves\n"},{"path":"assistant/instructions.md","exit":"A","content":"# About the user (curated by enkeep-memory)\n\n## Working with the user\n- Measure greenhouse humidity before watering winter fern trays\n- Label stoneware kiln test tiles with cone rating and firing date\n- Inspect clay pugmill filters before mixing new terracotta batches\n- Keep porcelain slip batches sealed in labeled jars between runs\n\n## Default judgements\n- Prefer three small test tiles over guessing a full kiln glaze schedule\n\n## People, projects and open commitments\n- Projects with the most entries: project-orchard\n\n## About the user\n- Runs a weekend botanical pottery studio\n\n- Lines marked inferred or evaluation on people pages are for reference only; do not pass them on.\n- For a specific person, project, system, machine or account, or before choosing for the user at a fork, call decisions_query to look up the user's curated entries first; before dispatching work, reporting or asking the user, query with one occasion word as the tag (dispatch, report, ask, task) for that occasion's rules and their exceptions.\n- When asking the user, if a default judgement above covers the same kind of fork, add \"you would usually pick X, because …\", with X and the reason from that judgement.\n"},{"path":"inbox/context.md","exit":"E","content":"# About the user (curated by enkeep-memory)\n\n## Who the user is and how they communicate\n- Runs a weekend botanical pottery studio\n"},{"path":"inbox/never_quote.txt","exit":"E","content":""}]`,
	ExitAuditJSON:     `{"today":"2026-12-09","pass":false,"claims_read":"off","claims_read_source":"flag","lines_checked":20,"lines_unchecked":0,"readings_fit":false,"lines_without_entry":4,"members_contract_mismatch":0,"failures":[{"check":"applicability_mismatch","count":1}],"per_turn":{"list":"legacy","room":1400},"skipped":[],"not_seen":["live_delta: the hub's in-session additions to the per-turn set","rulebook_dedupe: the hub's rulebook de-duplication","shared_tombstones: entries deleted through the hub's shared tombstones","main_space_names: the main conversation's configured space names (live and offline share the default [\"main\"] until the hub advertises custom names)","todo_closed: to-do close days, for lines that end with a to-do","worker_handoff: what the hub hands a worker","history_lane_projection: history-lane entries carry no post-hoc applicability corrections and use legacy valid-time projection (tracked separately)","snapshot_memory_entries_path: offline audit reads state.json and compiles per-turn candidates via CompileResidentWithOptions (which keeps EvidenceIDs/CoveredIDs for backing-entry checks) rather than paging app.memoryPageCtx/HubPageWith on a live snapshot, so it does not cover HubPageWith wire filters (Pageable/idRe/non-active withholding/HubPoolMost), live profile summary, the compiled self-card and atlas surface, or overview_standing=single","over_budget_lines: whole lines left out over budget are not counted with the unified line switch off; pass -line-stats to report them"],"exits":[{"name":"per_turn","lines":9,"bytes":600,"room":1400,"checked":9,"unchecked":[],"mismatch":[],"member_detail":[],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":[]},{"name":"agent/projects/proj-orchard.md","lines":4,"bytes":271,"room":1536,"checked":4,"unchecked":[],"mismatch":[{"line":"synth-base-proj","entries":["synth-base-proj"],"reason":"place_mismatch","detail":"current place system=persona, project=proj-orchard is not on the entry's limited place line"}],"member_detail":[],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":[]},{"name":"assistant/instructions.md","lines":10,"bytes":1024,"room":6144,"checked":6,"unchecked":[],"mismatch":[],"member_detail":[],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":["Projects with the most entries: project-orchard","Lines marked inferred or evaluation on people pages are for reference only; do not pass them on.","For a specific person, project, system, machine or account, or before choosing for the user at a fork, call decisions_query to look up the user's curated entries first; before dispatching work, reporting or asking the user, query with one occasion word as the tag (dispatch, report, ask, task) for that occasion's rules and their exceptions.","When asking the user, if a default judgement above covers the same kind of fork, add \"you would usually pick X, because …\", with X and the reason from that judgement."]},{"name":"inbox/context.md","lines":1,"bytes":40,"checked":1,"unchecked":[],"mismatch":[],"member_detail":[],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":[]},{"name":"inbox/never_quote.txt","lines":0,"bytes":0,"checked":0,"unchecked":[],"mismatch":[],"member_detail":[],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":[]}],"corrections_log":{"events":1,"unreadable":[],"stopped":false,"user":1,"reading":0,"periodic":0,"reading_revokes_of_user":0,"missing_groups":[],"user_not_main":[],"supervisor_relayed":[]},"regression":{"answers":1,"probes":1,"violations":[],"unverifiable":[],"expired":[],"undetermined":[],"superseded":0},"line_stats_provided":false,"line_stats":null,"claims_audit":{"status":"not_applicable","reason":"claims_read=off"},"wire_assumptions":{"hub_capabilities":["memory_applicability","memory_applicability_reincluded"],"hub_reincluded":true,"status":"evaluated","places_cache_status":"missing"},"wire_applicability":{"evaluated":16,"attached":16,"no_send":0,"aligned_exact":14,"aligned_coarsened":2,"aligned_coarsened_reasons":{"project_slug":2}}}`,
}

var legacyBaselineOnWireOff = legacyBaselineArtifacts{
	MemoryEntriesJSON: `{"entries":[{"id":"synth-base-core-bk","text":"Runs a weekend botanical pottery studio","facet":"persona","status":"active","standing":true,"rank":989,"subjects":["Runs","weekend","botanical","pottery","studio"]},{"id":"lr-base-active","text":"Inspect clay pugmill filters before mixing new terracotta batches","facet":"interaction","status":"active","standing":true,"rank":988,"subjects":["Inspect","clay","pugmill","filters","before","mixing","new","terracotta","batches"]},{"id":"synth-base-rule-01","text":"Label stoneware kiln test tiles with cone rating and firing date","facet":"interaction","status":"active","standing":true,"rank":987,"subjects":["Label","stoneware","kiln","test","tiles","with","cone","rating","firing","date"]},{"id":"synth-base-rule-02","text":"Keep porcelain slip batches sealed in labeled jars between runs","facet":"interaction","status":"active","standing":true,"rank":986,"subjects":["Keep","porcelain","slip","batches","sealed","labeled","jars","between","runs"]},{"id":"synth-base-proj","text":"Verify irrigation pressure gauge inside project-orchard before opening valves","facet":"interaction","status":"active","standing":true,"rank":985,"subjects":["project-orchard","Verify","irrigation","pressure","gauge","inside","before","opening","valves","scope:project:proj-orchard"]},{"id":"ov:pattern:3c9e7a51bd","text":"[原]Document glaze shrinkage percentages in a single studio notebook","facet":"judgement","status":"active","standing":true,"rank":984,"subjects":["Document","glaze","shrinkage","percentages","single","studio","notebook"]},{"id":"synth-base-prin","text":"Prefer three small test tiles over guessing a full kiln glaze schedule","facet":"judgement","status":"active","standing":true,"rank":983,"subjects":["Prefer","three","small","test","tiles","over","guessing","full","kiln","glaze","schedule"]},{"id":"profile:overview","text":"用户侧写汇总（我是怎样的人）：Verify irrigation pressure gauge inside project-orchard before opening valves；Label stoneware kiln test tiles with cone rating and firing date；Prefer three small test tiles over guessing a full kiln glaze schedule；Document glaze shrinkage percentages in a single studio notebook；Runs a weekend botanical pottery studio。","facet":"persona","status":"active","rank":995,"subjects":["用户侧写","我是怎样的人","关于我","profile","summary"]},{"id":"profile:interaction","text":"用户侧写·和AI交互：Verify irrigation pressure gauge inside project-orchard before opening valves；Label stoneware kiln test tiles with cone rating and firing date；Inspect clay pugmill filters before mixing new terracotta batches；Keep porcelain slip batches sealed in labeled jars between runs。","facet":"interaction","status":"active","rank":990,"subjects":["用户侧写","和AI交互","偏好","规矩","interaction","project-orchard"]},{"id":"profile:judgement","text":"用户侧写·默认判断：Prefer three small test tiles over guessing a full kiln glaze schedule；Document glaze shrinkage percentages in a single studio notebook。","facet":"judgement","status":"active","rank":990,"subjects":["用户侧写","默认判断","决策","取舍","judgement"]},{"id":"profile:persona","text":"用户侧写·人物理解与近况：Runs a weekend botanical pottery studio。","facet":"persona","status":"active","rank":990,"subjects":["用户侧写","关于我","近况","个人风格","persona"]},{"id":"lr-base-core","text":"Mention clay body shrinkage when proposing botanical planter dimensions","facet":"interaction","status":"active","rank":910,"subjects":["Mention","clay","body","shrinkage","when","proposing","botanical","planter","dimensions"]},{"id":"synth-base-rule-bk","text":"Inspect clay pugmill filters before mixing new terracotta batches 原话：「Inspect clay pugmill filters before mixing new terracotta batches」（2026-12-08）","facet":"interaction","status":"active","rank":820,"subjects":["Inspect","clay","pugmill","filters","before","mixing","new","terracotta","batches"]},{"id":"synth-base-ov-bk","text":"Document glaze shrinkage percentages in a single studio notebook 原话：「Document glaze shrinkage percentages in a single studio notebook」（2026-12-08）","facet":"judgement","status":"active","rank":261}],"tagged":true,"has_more":false}`,
	CompileTextJSON:   `[{"id":"pc-base-id","text":"[画]Weekend ceramic glaze experimenter keeping studio notebooks"},{"id":"pc-base-comm","text":"[画]Prefers compact tables for clay shrinkage comparisons"},{"id":"lr-base-active","text":"Inspect clay pugmill filters before mixing new terracotta batches"},{"id":"synth-base-rule-01","text":"Label stoneware kiln test tiles with cone rating and firing date"},{"id":"synth-base-rule-02","text":"Keep porcelain slip batches sealed in labeled jars between runs"},{"id":"synth-base-proj","text":"Verify irrigation pressure gauge inside project-orchard before opening valves"},{"id":"ov:pattern:3c9e7a51bd","text":"[原]Document glaze shrinkage percentages in a single studio notebook"},{"id":"synth-base-prin","text":"Prefer three small test tiles over guessing a full kiln glaze schedule"}]`,
	CompileTraceJSON:  `[{"id":"lr-base-active","kind":"ledger_rule","text":"Inspect clay pugmill filters before mixing new terracotta batches","disposition":"standing","slot":"band2_contract"},{"id":"pc-base-id","kind":"portrait_claim","text":"[画]Weekend ceramic glaze experimenter keeping studio notebooks","disposition":"standing","slot":"band1_profile"},{"id":"pc-base-comm","kind":"portrait_claim","text":"[画]Prefers compact tables for clay shrinkage comparisons","disposition":"standing","slot":"band1_profile"},{"id":"ov:pattern:3c9e7a51bd","kind":"entry","text":"[原]Document glaze shrinkage percentages in a single studio notebook","disposition":"standing","slot":"band3_principle"},{"id":"synth-base-core-bk","kind":"entry","text":"Runs a weekend botanical pottery studio","disposition":"covered_by_standing","covered_by":"pc-base-id"},{"id":"synth-base-prin","kind":"entry","text":"Prefer three small test tiles over guessing a full kiln glaze schedule","disposition":"standing","slot":"band3_principle"},{"id":"synth-base-proj","kind":"entry","text":"Verify irrigation pressure gauge inside project-orchard before opening valves","disposition":"standing","slot":"band2_contract"},{"id":"synth-base-rule-01","kind":"entry","text":"Label stoneware kiln test tiles with cone rating and firing date","disposition":"standing","slot":"band2_contract"},{"id":"synth-base-rule-02","kind":"entry","text":"Keep porcelain slip batches sealed in labeled jars between runs","disposition":"standing","slot":"band2_contract"},{"id":"synth-base-rule-bk","kind":"entry","text":"Inspect clay pugmill filters before mixing new terracotta batches","disposition":"covered_by_standing","covered_by":"lr-base-active"},{"id":"lr-base-core","kind":"ledger_rule","text":"Mention clay body shrinkage when proposing botanical planter dimensions","disposition":"excluded","exclude_reason":"ephemeral_expired"},{"id":"pc-base-sens","kind":"portrait_claim","text":"Sensitive synthetic pollen sleep note excluded from standing","disposition":"recall_only","exclude_reason":"sensitive_scene_gated"},{"id":"synth-base-excl","kind":"entry","text":"Measure greenhouse humidity before watering winter fern trays","disposition":"excluded","exclude_reason":"applicability_no_send"}]`,
	ExitsFilesJSON:    `[{"path":"agent/projects/proj-orchard.md","exit":"D","content":"# Project context: project-orchard\n\n## Working with the user (general)\n- Label stoneware kiln test tiles with cone rating and firing date\n- Inspect clay pugmill filters before mixing new terracotta batches\n- Keep porcelain slip batches sealed in labeled jars between runs\n\n## Project-specific rules\n- Verify irrigation pressure gauge inside project-orchard before opening valves\n"},{"path":"assistant/instructions.md","exit":"A","content":"# About the user (curated by enkeep-memory)\n\n## Working with the user\n- Measure greenhouse humidity before watering winter fern trays\n- Label stoneware kiln test tiles with cone rating and firing date\n- Inspect clay pugmill filters before mixing new terracotta batches\n- Keep porcelain slip batches sealed in labeled jars between runs\n\n## Default judgements\n- Prefer three small test tiles over guessing a full kiln glaze schedule\n\n## People, projects and open commitments\n- Projects with the most entries: project-orchard\n\n## About the user\n- Runs a weekend botanical pottery studio\n\n- Lines marked inferred or evaluation on people pages are for reference only; do not pass them on.\n- For a specific person, project, system, machine or account, or before choosing for the user at a fork, call decisions_query to look up the user's curated entries first; before dispatching work, reporting or asking the user, query with one occasion word as the tag (dispatch, report, ask, task) for that occasion's rules and their exceptions.\n- When asking the user, if a default judgement above covers the same kind of fork, add \"you would usually pick X, because …\", with X and the reason from that judgement.\n"},{"path":"inbox/context.md","exit":"E","content":"# About the user (curated by enkeep-memory)\n\n## Who the user is and how they communicate\n- Runs a weekend botanical pottery studio\n"},{"path":"inbox/never_quote.txt","exit":"E","content":""}]`,
	ExitAuditJSON:     `{"today":"2026-12-09","pass":false,"claims_read":"on","claims_read_source":"flag","lines_checked":19,"lines_unchecked":0,"readings_fit":false,"lines_without_entry":4,"members_contract_mismatch":0,"failures":[{"check":"applicability_mismatch","count":1}],"per_turn":{"list":"legacy","room":1400},"skipped":[],"not_seen":["live_delta: the hub's in-session additions to the per-turn set","rulebook_dedupe: the hub's rulebook de-duplication","shared_tombstones: entries deleted through the hub's shared tombstones","main_space_names: the main conversation's configured space names (live and offline share the default [\"main\"] until the hub advertises custom names)","todo_closed: to-do close days, for lines that end with a to-do","worker_handoff: what the hub hands a worker","history_lane_projection: history-lane entries carry no post-hoc applicability corrections and use legacy valid-time projection (tracked separately)","snapshot_memory_entries_path: offline audit reads state.json and compiles per-turn candidates via CompileResidentWithOptions (which keeps EvidenceIDs/CoveredIDs for backing-entry checks) rather than paging app.memoryPageCtx/HubPageWith on a live snapshot, so it does not cover HubPageWith wire filters (Pageable/idRe/non-active withholding/HubPoolMost), live profile summary, the compiled self-card and atlas surface, or overview_standing=single","over_budget_lines: whole lines left out over budget are not counted with the unified line switch off; pass -line-stats to report them"],"exits":[{"name":"per_turn","lines":8,"bytes":538,"room":1400,"checked":8,"unchecked":[],"mismatch":[],"member_detail":[],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":[]},{"name":"agent/projects/proj-orchard.md","lines":4,"bytes":273,"room":1536,"checked":4,"unchecked":[],"mismatch":[{"line":"synth-base-proj","entries":["synth-base-proj"],"reason":"place_mismatch","detail":"current place system=persona, project=proj-orchard is not on the entry's limited place line"}],"member_detail":[],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":[]},{"name":"assistant/instructions.md","lines":10,"bytes":1024,"room":6144,"checked":6,"unchecked":[],"mismatch":[],"member_detail":[],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":["Projects with the most entries: project-orchard","Lines marked inferred or evaluation on people pages are for reference only; do not pass them on.","For a specific person, project, system, machine or account, or before choosing for the user at a fork, call decisions_query to look up the user's curated entries first; before dispatching work, reporting or asking the user, query with one occasion word as the tag (dispatch, report, ask, task) for that occasion's rules and their exceptions.","When asking the user, if a default judgement above covers the same kind of fork, add \"you would usually pick X, because …\", with X and the reason from that judgement."]},{"name":"inbox/context.md","lines":1,"bytes":40,"checked":1,"unchecked":[],"mismatch":[],"member_detail":[],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":[]},{"name":"inbox/never_quote.txt","lines":0,"bytes":0,"checked":0,"unchecked":[],"mismatch":[],"member_detail":[],"expired":[],"dangling":[],"dangling_marked":[],"condition_dropped":[],"members_contract_mismatch":[],"no_entry":[]}],"corrections_log":{"events":1,"unreadable":[],"stopped":false,"user":1,"reading":0,"periodic":0,"reading_revokes_of_user":0,"missing_groups":[],"user_not_main":[],"supervisor_relayed":[]},"regression":{"answers":1,"probes":1,"violations":[],"unverifiable":[],"expired":[],"undetermined":[],"superseded":0},"line_stats_provided":false,"line_stats":null,"claims_audit":{"status":"evaluated","total_live_entries":8,"user_partial_exclusion_count":1,"user_partial_exclusion_by_reason":{"user_partial_exclusion_where":1},"user_partial_exclusion_ids":["synth-base-excl"],"wire_unavailable_filtered_count":1,"wire_unavailable_filtered_by_reason":{"user_partial_exclusion_where":1},"wire_unavailable_filtered_ids":["synth-base-excl"]},"wire_assumptions":{"hub_capabilities":["memory_applicability","memory_applicability_reincluded"],"hub_reincluded":true,"status":"evaluated","places_cache_status":"missing"},"wire_applicability":{"evaluated":16,"attached":16,"no_send":0,"aligned_exact":14,"aligned_coarsened":2,"aligned_coarsened_reasons":{"project_slug":2}}}`,
}

// TestLegacyMainBaselineByteIdentical pins memory.entries, the compiled
// per-turn text and trace, the static exit files, and the exit-audit report
// for the default legacy profile against the previous-release literals.
func TestLegacyMainBaselineByteIdentical(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, "")
	t.Setenv(ledger.RecallTier1Env, "0")
	dir := buildLegacyBaselineFixture(t)

	cases := []struct {
		name string
		mode string
		want legacyBaselineArtifacts
	}{
		{name: "off", mode: curate.ClaimsReadOff, want: legacyBaselineOff},
		{name: "on_wire_off", mode: curate.ClaimsReadOn, want: legacyBaselineOnWireOff},
	}
	for _, tc := range cases {
		got := runLegacyBaselineSuite(t, dir, tc.mode)
		checks := []struct {
			field string
			got   string
			want  string
		}{
			{"memory_entries", got.MemoryEntriesJSON, tc.want.MemoryEntriesJSON},
			{"compile_text", got.CompileTextJSON, tc.want.CompileTextJSON},
			{"compile_trace", got.CompileTraceJSON, tc.want.CompileTraceJSON},
			{"exits_files", got.ExitsFilesJSON, tc.want.ExitsFilesJSON},
			{"exit_audit", got.ExitAuditJSON, tc.want.ExitAuditJSON},
		}
		for _, ck := range checks {
			if ck.got != ck.want {
				t.Errorf("%s/%s differs from the previous-release baseline:\n got: %s\nwant: %s", tc.name, ck.field, ck.got, ck.want)
			}
		}
	}
}
