package memoryapp

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSceneRequestAlwaysPropagatesCallerSceneAndTiers(t *testing.T) {
	allScenes := []wire.MemoryCallerScene{
		wire.MemoryCallerSceneOwnerMain,
		wire.MemoryCallerSceneOwnerLeader,
		wire.MemoryCallerSceneOwnerPrivateSpace,
		wire.MemoryCallerSceneWorkSpace,
		wire.MemoryCallerSceneDevAgentHandoff,
		wire.MemoryCallerSceneOutward,
		wire.MemoryCallerSceneLockscreenPush,
		wire.MemoryCallerSceneThirdPartyExt,
	}
	for _, sc := range allScenes {
		s := NewScene("", "", nil, "").WithCallerScene(sc).WithAuthorizedTiers([]string{"life", "health"})
		req := s.Request(true)
		if req.CallerScene != sc {
			t.Fatalf("Request().CallerScene = %q, want %q", req.CallerScene, sc)
		}
		if sc == wire.MemoryCallerSceneThirdPartyExt {
			if !slices.Equal(req.AuthorizedTiers, []string{"life", "health"}) {
				t.Fatalf("third_party_ext tiers = %v, want [life health]", req.AuthorizedTiers)
			}
		} else if len(req.AuthorizedTiers) != 0 {
			t.Fatalf("non-third-party scene %q carried authorized_tiers=%v", sc, req.AuthorizedTiers)
		}
	}

	// Empty or unrecognized scenes must fail closed to work_space and never travel empty.
	for _, raw := range []wire.MemoryCallerScene{"", "   ", "future_unrecognized"} {
		req := NewScene("", "", nil, "").WithCallerScene(raw).Request(false)
		if req.CallerScene != wire.MemoryCallerSceneWorkSpace {
			t.Fatalf("Request() for raw scene %q = %q, want work_space", raw, req.CallerScene)
		}
	}
	if req := (Scene{}).Request(false); req.CallerScene != wire.MemoryCallerSceneWorkSpace {
		t.Fatalf("zero Scene.Request().CallerScene = %q, want work_space", req.CallerScene)
	}
}

func TestSceneIncludesClosesDomainOnlyLeakWithoutRequestDomain(t *testing.T) {
	lifeOnly, ok, _ := FromWire(wire.MemoryEntry{ID: "life-only", Text: "weekend travel note", Domain: "life", Status: "active"})
	if !ok {
		t.Fatal("invalid life fixture")
	}
	healthOnly, ok, _ := FromWire(wire.MemoryEntry{ID: "health-only", Text: "annual checkup reminder", Domain: "health", Status: "active"})
	if !ok {
		t.Fatal("invalid health fixture")
	}
	workEntry, ok, _ := FromWire(wire.MemoryEntry{ID: "work-only", Text: "deployment window checklist", Domain: "work", Status: "active"})
	if !ok {
		t.Fatal("invalid work fixture")
	}

	// Leak 2: request omits Domain (Domain == ""), entries have only Domain=life/health with nil Categories and empty OriginSpace.
	denied := []Scene{
		{},
		NewScene("", "", nil, ""),
		NewScene("", "", nil, "").WithCallerScene("unknown_scene"),
		NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneWorkSpace),
		NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneDevAgentHandoff),
		NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneDevAgentHandoff).WithConfirmedTopic([]string{"finance"}),
		NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneOutward),
		NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneLockscreenPush),
		NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneThirdPartyExt),
	}
	for i, sc := range denied {
		if sc.Includes(lifeOnly) {
			t.Fatalf("case %d (%q): Includes leaked domain-only life entry without request domain", i, sc.CallerScene())
		}
		if sc.Includes(healthOnly) {
			t.Fatalf("case %d (%q): Includes leaked domain-only health entry without request domain", i, sc.CallerScene())
		}
		if !sc.Includes(workEntry) {
			t.Fatalf("case %d (%q): Includes blocked ordinary work entry", i, sc.CallerScene())
		}
	}

	// Owner scenes (owner_main, owner_leader, owner_private_space) allow life and health when no conflicting domain is requested.
	for _, sc := range []wire.MemoryCallerScene{
		wire.MemoryCallerSceneOwnerMain,
		wire.MemoryCallerSceneOwnerLeader,
		wire.MemoryCallerSceneOwnerPrivateSpace,
	} {
		scene := NewScene("", "", nil, "").WithCallerScene(sc)
		if !scene.Includes(lifeOnly) || !scene.Includes(healthOnly) || !scene.Includes(workEntry) {
			t.Fatalf("%q must allow life, health, and work entries when request domain is empty", sc)
		}
		// Explicit domain matching: domain="life" blocks health; domain="health" blocks life.
		lifeReq := NewScene("", "life", nil, "").WithCallerScene(sc)
		if !lifeReq.Includes(lifeOnly) || lifeReq.Includes(healthOnly) {
			t.Fatalf("%q with domain=life mismatch: life=%v health=%v", sc, lifeReq.Includes(lifeOnly), lifeReq.Includes(healthOnly))
		}
		healthReq := NewScene("", "health", nil, "").WithCallerScene(sc)
		if !healthReq.Includes(healthOnly) || healthReq.Includes(lifeOnly) {
			t.Fatalf("%q with domain=health mismatch: health=%v life=%v", sc, healthReq.Includes(healthOnly), healthReq.Includes(lifeOnly))
		}
	}

	// Third-party extension with explicit authorized_tiers.
	extLife := NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneThirdPartyExt).WithAuthorizedTiers([]string{"life"})
	if !extLife.Includes(lifeOnly) || extLife.Includes(healthOnly) {
		t.Fatalf("third_party_ext[life]: life=%v health=%v", extLife.Includes(lifeOnly), extLife.Includes(healthOnly))
	}
	extHealth := NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneThirdPartyExt).WithAuthorizedTiers([]string{"health"})
	if !extHealth.Includes(healthOnly) || extHealth.Includes(lifeOnly) {
		t.Fatalf("third_party_ext[health]: health=%v life=%v", extHealth.Includes(healthOnly), extHealth.Includes(lifeOnly))
	}

	// Narrow refuses widening non-owner scene to life or health even when initial Domain is empty.
	ws := NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneWorkSpace)
	if ws.Narrow("life", nil, "") || ws.Narrow("health", nil, "") {
		t.Fatal("work_space Narrow widened to life/health")
	}

	// Work entries with substring-resembling categories must not be blocked in work_space.
	workSubstr, ok, _ := FromWire(wire.MemoryEntry{
		ID:         "work-substr-cats",
		Text:       "rotate token after healthcheck passes",
		Domain:     "work",
		Categories: []string{"healthcheck", "personal access token"},
		Status:     "active",
	})
	if !ok {
		t.Fatal("invalid work substring fixture")
	}
	if !ws.Includes(workSubstr) {
		t.Fatal("work_space misclassified work entry with [healthcheck, personal access token] categories")
	}

	// Legacy track:portrait entries must be blocked in named work spaces and restricted non-owner scenes
	// (including same-space match and OwnerStarted handoff with confirmed topic).
	portraitCard, ok, _ := FromWire(wire.MemoryEntry{
		ID:          "portrait-finance",
		Text:        "restricted personal trait",
		Categories:  []string{"finance"},
		Subjects:    []string{"track:portrait"},
		OriginSpace: "qa-finance",
		Status:      "active",
	})
	if !ok {
		t.Fatal("invalid portrait fixture")
	}
	for i, blocked := range []Scene{
		NewScene("qa-finance", "work", nil, "").WithCallerScene(wire.MemoryCallerSceneWorkSpace),
		NewScene("team-ops", "work", nil, "").WithCallerScene(wire.MemoryCallerSceneWorkSpace),
		NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneDevAgentHandoff).WithConfirmedTopic([]string{"finance"}),
		NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneOutward),
		NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneLockscreenPush),
		NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneThirdPartyExt),
	} {
		if blocked.Includes(portraitCard) {
			t.Fatalf("restricted scene %d (%q) leaked track:portrait card", i, blocked.CallerScene())
		}
	}
}

func TestSceneCombineFiltersUnfilteredPoolAndStandingBlocksSensitiveDomains(t *testing.T) {
	pool, _, _, _ := BatchOf([]wire.MemoryEntriesResult{{
		Tagged: true,
		Entries: []wire.MemoryEntry{
			{ID: "work-1", Text: "run targeted verification", Domain: "work", Standing: true, Status: "active"},
			{ID: "life-only", Text: "family dinner schedule", Domain: "life", Standing: true, Status: "active"},
			{ID: "health-only", Text: "blood pressure reading", Domain: "health", Standing: true, Status: "active"},
		},
	}})
	live, ok, _ := FromWire(wire.MemoryEntry{ID: "scene-work", Text: "ci pipeline rule", Domain: "work", Status: "active"})
	if !ok {
		t.Fatal("invalid live fixture")
	}

	// Leak 3: Scene.Combine must filter both scene and unfiltered pool entries without mutating pool.
	for _, sc := range []wire.MemoryCallerScene{
		wire.MemoryCallerSceneWorkSpace,
		wire.MemoryCallerSceneDevAgentHandoff,
		wire.MemoryCallerSceneOutward,
		wire.MemoryCallerSceneLockscreenPush,
		wire.MemoryCallerSceneThirdPartyExt,
	} {
		scene := NewScene("", "", nil, "").WithCallerScene(sc)
		got := scene.Combine([]Entry{live}, pool)
		var ids []string
		for _, e := range got {
			ids = append(ids, e.ID())
		}
		if !slices.Equal(ids, []string{"scene-work", "work-1"}) {
			t.Fatalf("Combine(%q) = %v, want [scene-work work-1]", sc, ids)
		}
	}
	if len(pool) != 3 {
		t.Fatalf("pool slice mutated by Combine: len=%d", len(pool))
	}

	// Standing assembly must block domain-only life/health entries even for owner_main and owner_leader.
	infoFn := func(e proto.AssistantEntry) sceneuse.InfoUse {
		return ExtensionInfoUse(e, true, func(string) ([]string, bool) { return nil, true }, func(c []string) ([]string, bool) { return c, true })
	}
	ruleFn := func(info sceneuse.InfoUse, sc sceneuse.Scene) sceneuse.UsageRule {
		return sceneuse.BaseUsage(info, sc, sceneuse.Grant{})
	}
	for _, sc := range []wire.MemoryCallerScene{wire.MemoryCallerSceneOwnerMain, wire.MemoryCallerSceneOwnerLeader} {
		scene := NewScene("", "", nil, "").WithCallerScene(sc)
		asm := NewAssembly(scene, RoleStanding, "").WithSource("", true, nil, false)
		all, use := Sources(nil, pool, scene, "en", infoFn, infoFn)
		selected, _ := SelectEntries(all, asm, use, ruleFn)
		if got := EntryIDs(selected); !slices.Equal(got, []string{ExtensionEntryIDPrefix + "work-1"}) {
			t.Fatalf("standing(%q) = %v, want only work-1", sc, got)
		}
		// SelectEntities must also block domain-only life/health entries via InfoUse.Sensitive().
		ent := SelectEntities(pool, NewAssembly(scene, RoleRecall, "").WithSource("", true, nil, false), infoFn, ruleFn)
		if len(ent) != 1 || ent[0].ID() != "work-1" {
			t.Fatalf("SelectEntities(%q) = %+v, want only work-1", sc, ent)
		}
	}

	// Domain-only life/health entries (Categories: nil) with BOTH empty and non-empty OriginSpace:
	// blocked in non-owner scenes + full-pool Combine, and positively allowed on demand in owner_main and owner_leader.
	originPool, _, _, _ := BatchOf([]wire.MemoryEntriesResult{{
		Tagged: true,
		Entries: []wire.MemoryEntry{
			{ID: "work-base", Text: "shared work rule", Domain: "work", Status: "active"},
			{ID: "life-empty-origin", Text: "weekend travel note", Domain: "life", Status: "active"},
			{ID: "life-with-origin", Text: "family dining spot", Domain: "life", OriginSpace: "life", Status: "active"},
			{ID: "health-empty-origin", Text: "sleep target note", Domain: "health", Status: "active"},
			{ID: "health-with-origin", Text: "annual clinic checkup", Domain: "health", OriginSpace: "health", Status: "active"},
		},
	}})
	for _, sc := range []wire.MemoryCallerScene{
		wire.MemoryCallerSceneWorkSpace,
		wire.MemoryCallerSceneDevAgentHandoff,
		wire.MemoryCallerSceneOutward,
		wire.MemoryCallerSceneLockscreenPush,
		wire.MemoryCallerSceneThirdPartyExt,
	} {
		scene := NewScene("", "", nil, "").WithCallerScene(sc)
		got := scene.Combine(nil, originPool)
		if len(got) != 1 || got[0].ID() != "work-base" {
			t.Fatalf("Combine(%q) with non-empty origin_space leaked: %+v", sc, got)
		}
	}
	for _, sc := range []wire.MemoryCallerScene{wire.MemoryCallerSceneOwnerMain, wire.MemoryCallerSceneOwnerLeader} {
		scene := NewScene("", "", nil, "").WithCallerScene(sc)
		asm := NewAssembly(scene, RoleRecall, "").WithSource("", true, nil, true)
		all, use := Sources(nil, originPool, scene, "en", infoFn, infoFn)
		selected, _ := SelectEntries(all, asm, use, ruleFn)
		got := EntryIDs(selected)
		for _, want := range []string{
			ExtensionEntryIDPrefix + "work-base",
			ExtensionEntryIDPrefix + "life-empty-origin",
			ExtensionEntryIDPrefix + "life-with-origin",
			ExtensionEntryIDPrefix + "health-empty-origin",
			ExtensionEntryIDPrefix + "health-with-origin",
		} {
			if !slices.Contains(got, want) {
				t.Fatalf("RoleRecall(%q) missing %q in %v", sc, want, got)
			}
		}
	}

	// owner_private_space (life / health) RoleRecall admits same-domain entries with empty or non-empty origin_space
	// while strictly isolating cross-domain entries.
	lifeSpaceScene := NewScene("life", "life", nil, "track").WithCallerScene(wire.MemoryCallerSceneOwnerPrivateSpace)
	lifeAll, lifeUse := Sources(nil, originPool, lifeSpaceScene, "en", infoFn, infoFn)
	lifeSel, _ := SelectEntries(lifeAll, NewAssembly(lifeSpaceScene, RoleRecall, "").WithSource("life", true, nil, true), lifeUse, ruleFn)
	lifeIDs := EntryIDs(lifeSel)
	if !slices.Contains(lifeIDs, ExtensionEntryIDPrefix+"life-empty-origin") || !slices.Contains(lifeIDs, ExtensionEntryIDPrefix+"life-with-origin") {
		t.Fatalf("owner_private_space(life) RoleRecall missing life entries: %v", lifeIDs)
	}
	if slices.Contains(lifeIDs, ExtensionEntryIDPrefix+"health-empty-origin") || slices.Contains(lifeIDs, ExtensionEntryIDPrefix+"health-with-origin") {
		t.Fatalf("owner_private_space(life) RoleRecall leaked health entries: %v", lifeIDs)
	}

	healthSpaceScene := NewScene("health", "health", nil, "track").WithCallerScene(wire.MemoryCallerSceneOwnerPrivateSpace)
	healthAll, healthUse := Sources(nil, originPool, healthSpaceScene, "en", infoFn, infoFn)
	healthSel, _ := SelectEntries(healthAll, NewAssembly(healthSpaceScene, RoleRecall, "").WithSource("health", true, nil, true), healthUse, ruleFn)
	healthIDs := EntryIDs(healthSel)
	if !slices.Contains(healthIDs, ExtensionEntryIDPrefix+"health-empty-origin") || !slices.Contains(healthIDs, ExtensionEntryIDPrefix+"health-with-origin") {
		t.Fatalf("owner_private_space(health) RoleRecall missing health entries: %v", healthIDs)
	}
	if slices.Contains(healthIDs, ExtensionEntryIDPrefix+"life-empty-origin") || slices.Contains(healthIDs, ExtensionEntryIDPrefix+"life-with-origin") {
		t.Fatalf("owner_private_space(health) RoleRecall leaked life entries: %v", healthIDs)
	}
}

func TestResolveAssemblyCallerScene(t *testing.T) {
	cases := []struct {
		name       string
		role       int
		memoryRole string
		space      string
		spaceKnown bool
		domain     string
		outward    bool
		bg         bool
		want       wire.MemoryCallerScene
	}{
		{name: "owner main", role: RoleRecall, memoryRole: "main", spaceKnown: true, want: wire.MemoryCallerSceneOwnerMain},
		{name: "owner leader", role: RoleRecall, memoryRole: "leader", spaceKnown: true, want: wire.MemoryCallerSceneOwnerLeader},
		{name: "owner life space", role: RoleRecall, space: "life", spaceKnown: true, domain: "life", want: wire.MemoryCallerSceneOwnerPrivateSpace},
		{name: "unset exact life slug defaults work_space", role: RoleRecall, space: "life", spaceKnown: true, domain: "", want: wire.MemoryCallerSceneWorkSpace},
		{name: "unset life-space slug defaults work_space", role: RoleRecall, space: "life-space", spaceKnown: true, domain: "", want: wire.MemoryCallerSceneWorkSpace},
		{name: "owner health space", role: RoleRecall, space: "health", spaceKnown: true, domain: "health", want: wire.MemoryCallerSceneOwnerPrivateSpace},
		{name: "unset builtin health space stays owner_private_space", role: RoleRecall, space: "health", spaceKnown: true, domain: "", want: wire.MemoryCallerSceneOwnerPrivateSpace},
		{name: "work space leader", role: RoleRecall, memoryRole: "leader", space: "team-ops", spaceKnown: true, domain: "work", want: wire.MemoryCallerSceneWorkSpace},
		{name: "unclassified side chat", role: RoleRecall, spaceKnown: true, want: wire.MemoryCallerSceneWorkSpace},
		{name: "unknown space fails closed", role: RoleRecall, memoryRole: "main", spaceKnown: false, want: wire.MemoryCallerSceneWorkSpace},
		{name: "dev agent handoff role", role: RoleHandOff, memoryRole: "worker", spaceKnown: true, want: wire.MemoryCallerSceneDevAgentHandoff},
		{name: "inbox role is outward", role: RoleInbox, memoryRole: "background", spaceKnown: true, want: wire.MemoryCallerSceneOutward},
		{name: "outward flag overrides owner", role: RoleRecall, memoryRole: "main", spaceKnown: true, outward: true, want: wire.MemoryCallerSceneOutward},
		{name: "background fails closed", role: RoleRecall, memoryRole: "main", spaceKnown: true, bg: true, want: wire.MemoryCallerSceneWorkSpace},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveAssemblyCallerScene(tc.role, tc.memoryRole, tc.space, tc.spaceKnown, tc.domain, tc.outward, tc.bg); got != tc.want {
				t.Fatalf("ResolveAssemblyCallerScene = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSceneMergeFiltersColdAndCachedProviderEntries(t *testing.T) {
	private, ok, _ := FromWire(wire.MemoryEntry{ID: "private", Text: "appointment reminder", Domain: "health", Status: "active"})
	if !ok {
		t.Fatal("invalid private entry")
	}
	work, ok, _ := FromWire(wire.MemoryEntry{ID: "work", Text: "release checklist", Domain: "work", Status: "active"})
	if !ok {
		t.Fatal("invalid work entry")
	}
	fresh := CachedPool([]Entry{private, work}, true, nil, 0, nil, nil)
	for _, pool := range []Merged{{}, CachedPool([]Entry{private}, false, nil, 0, nil, nil)} {
		got := fresh.WithPool(pool, 7, Scene{}.WithCallerScene(wire.MemoryCallerSceneDevAgentHandoff))
		if len(got.Entries()) != 1 || got.Entries()[0].ID() != work.ID() {
			t.Fatal("handoff must retain only the work entry")
		}
		owner := fresh.WithPool(pool, 7, Scene{}.WithCallerScene(wire.MemoryCallerSceneOwnerMain))
		if len(owner.Entries()) != 2 {
			t.Fatal("handoff filtering changed the owner view")
		}
	}
}

func TestWorkSpaceSameSpaceReadbackAndStrictIsolation(t *testing.T) {
	mustEntry := func(w wire.MemoryEntry) Entry {
		t.Helper()
		w.Status = "active"
		e, ok, _ := FromWire(w)
		if !ok {
			t.Fatalf("invalid fixture %+v", w)
		}
		return e
	}

	lifeSameSpace := mustEntry(wire.MemoryEntry{ID: "life-own", Text: "household routine note", Domain: "life", OriginSpace: "life-space"})
	lifeSameSpaceCat := mustEntry(wire.MemoryEntry{ID: "life-own-fin", Text: "budget checkpoint", Domain: "life", OriginSpace: "life-space", Categories: []string{"finance"}})
	workOnPersonalSlug := mustEntry(wire.MemoryEntry{ID: "work-life-slug", Text: "project milestone note", Domain: "work", OriginSpace: "life-space"})
	lifeOtherSpace := mustEntry(wire.MemoryEntry{ID: "life-other", Text: "other personal note", Domain: "life", OriginSpace: "family-hub"})
	lifeNoOrigin := mustEntry(wire.MemoryEntry{ID: "life-global", Text: "unspaced personal note", Domain: "life"})
	healthDomainOwn := mustEntry(wire.MemoryEntry{ID: "health-dom", Text: "clinic note", Domain: "health", OriginSpace: "life-space"})
	healthCatOwn := mustEntry(wire.MemoryEntry{ID: "health-cat", Text: "sleep metric", Domain: "life", OriginSpace: "life-space", Categories: []string{"health"}})
	healthSubjOwn := mustEntry(wire.MemoryEntry{ID: "health-subj", Text: "legacy health note", Domain: "life", OriginSpace: "life-space", Subjects: []string{"track:health"}})
	healthSpaceOwn := mustEntry(wire.MemoryEntry{ID: "health-sp", Text: "built-in health note", Domain: "health", OriginSpace: "health"})
	portraitOwn := mustEntry(wire.MemoryEntry{ID: "portrait-own", Text: "legacy portrait note", Domain: "life", OriginSpace: "life-space", Subjects: []string{"track:portrait"}})
	workLifeMismatch := mustEntry(wire.MemoryEntry{ID: "team-life", Text: "life item tagged with work origin", Domain: "life", OriginSpace: "team-ops"})

	// 1. work_space allows same-space non-health readback (including explicit domain=life space).
	lifeSpaceWorkCaller := NewScene("life-space", "life", nil, "track").WithCallerScene(wire.MemoryCallerSceneWorkSpace)
	if !lifeSpaceWorkCaller.Includes(lifeSameSpace) {
		t.Fatal("work_space must allow reading back same-space domain=life entry")
	}
	if !lifeSpaceWorkCaller.Includes(lifeSameSpaceCat) {
		t.Fatal("work_space must allow reading back same-space domain=life entry with non-health category")
	}
	workOnLifeSlugScene := NewScene("life-space", "work", nil, "track").WithCallerScene(wire.MemoryCallerSceneWorkSpace)
	if !workOnLifeSlugScene.Includes(workOnPersonalSlug) {
		t.Fatal("work_space must allow reading back same-space domain=work entry on life-space slug")
	}
	if workOnLifeSlugScene.Includes(lifeSameSpace) {
		t.Fatal("work-domain space must still reject domain=life entry even with matching origin_space")
	}

	// 2. Cross-space, unspaced, health, portrait, and cross-domain entries stay strictly blocked in work_space.
	for _, blocked := range []Entry{
		lifeOtherSpace,
		lifeNoOrigin,
		healthDomainOwn,
		healthCatOwn,
		healthSubjOwn,
		portraitOwn,
	} {
		if lifeSpaceWorkCaller.Includes(blocked) {
			t.Fatalf("work_space leaked %q", blocked.ID())
		}
	}
	if NewScene("health", "health", nil, "track").WithCallerScene(wire.MemoryCallerSceneWorkSpace).Includes(healthSpaceOwn) {
		t.Fatal("work_space must strictly block health entries even when origin_space is health")
	}
	if NewScene("team-ops", "work", nil, "track").WithCallerScene(wire.MemoryCallerSceneWorkSpace).Includes(workLifeMismatch) {
		t.Fatal("work_space with domain=work must reject domain=life entry even with matching origin_space")
	}

	// 3. High-risk caller scenes strictly block same-space sensitive entries without relaxation.
	for _, sc := range []Scene{
		NewScene("life-space", "life", nil, "track").WithCallerScene(wire.MemoryCallerSceneDevAgentHandoff),
		NewScene("life-space", "life", nil, "track").WithCallerScene(wire.MemoryCallerSceneDevAgentHandoff).WithConfirmedTopic([]string{"finance"}),
		NewScene("life-space", "life", nil, "track").WithCallerScene(wire.MemoryCallerSceneOutward),
		NewScene("life-space", "life", nil, "track").WithCallerScene(wire.MemoryCallerSceneLockscreenPush),
		NewScene("life-space", "life", nil, "track").WithCallerScene(wire.MemoryCallerSceneThirdPartyExt),
		NewScene("life-space", "work", nil, "track").WithCallerScene(wire.MemoryCallerSceneOutward),
		NewScene("life-space", "work", nil, "track").WithCallerScene(wire.MemoryCallerSceneLockscreenPush),
		NewScene("life-space", "work", nil, "track").WithCallerScene(wire.MemoryCallerSceneThirdPartyExt),
	} {
		for _, entry := range []Entry{lifeSameSpace, lifeSameSpaceCat, workOnPersonalSlug, healthDomainOwn} {
			if sc.Includes(entry) {
				t.Fatalf("high-risk scene %q (domain=%q) leaked same-space entry %q", sc.CallerScene(), sc.Domain(), entry.ID())
			}
		}
	}
}
