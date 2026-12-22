package memsrc

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func buildLargeHotPageFixture(numEntries, numNodes, numTypes int) *store.State {
	const asOf = "2026-12-14"
	st := &store.State{
		Entries: make(map[string]*entry.Entry, numEntries),
		Types:   make(map[entry.Facet][]entry.TypeDef, 2),
		Graph: &store.Graph{
			Nodes:      make(map[string]*store.Node, numNodes),
			Assertions: make(map[string]*store.Assertion, numNodes),
		},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "project-maple", Name: "project-maple"},
				{ID: "project-cedar", Name: "project-cedar"},
				{ID: "project-willow", Name: "project-willow"},
			},
		},
	}

	wfDefs := make([]entry.TypeDef, 0, numTypes)
	for i := 0; i < numTypes; i++ {
		name := fmt.Sprintf("rule_kind_%04d", i)
		renamed := ""
		if i%10 == 0 && i+1 < numTypes {
			renamed = fmt.Sprintf("rule_kind_%04d", i+1)
		}
		wfDefs = append(wfDefs, entry.TypeDef{Name: name, Renamed: renamed})
	}
	st.Types[entry.Workflow] = wfDefs

	for i := 0; i < numNodes; i++ {
		nid := fmt.Sprintf("node-%04d", i)
		st.Graph.Nodes[nid] = &store.Node{
			ID:     nid,
			Name:   fmt.Sprintf("Service-%04d", i),
			Type:   "system",
			Status: "active",
		}
		if i > 0 && i%2 == 0 {
			aid := fmt.Sprintf("assert-%04d", i)
			st.Graph.Assertions[aid] = &store.Assertion{
				ID:        aid,
				S:         fmt.Sprintf("node-%04d", i-1),
				P:         "depends_on",
				O:         nid,
				Status:    "active",
				ValidFrom: "2026-11-01",
			}
		}
	}

	projects := []string{"project-maple", "project-cedar", "project-willow"}
	for i := 0; i < numEntries; i++ {
		id := fmt.Sprintf("synth-page-item-%04d", i)
		proj := projects[i%len(projects)]
		st.Entries[id] = &entry.Entry{
			ID:      id,
			Facet:   entry.Workflow,
			Kind:    entry.KindRule,
			Grain:   entry.Action,
			Type:    fmt.Sprintf("rule_kind_%04d", i%max(1, numTypes)),
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Object:  fmt.Sprintf("Service-%04d", i%max(1, numNodes)),
			Text:    fmt.Sprintf("Always verify synthetic pipeline step %04d for %s with tool_runner-%02d", i, proj, i%32),
			Scopes:  []entry.Scope{{Kind: entry.ScopeObject, Name: proj}},
			First:   "2026-11-01",
			Last:    asOf,
			Count:   2,
			Tagged:  i%4 == 0, // 75% untagged to exercise Tags -> backfill -> PayloadCategories
			Updated: asOf,
		}
	}
	return st
}

func TestSharedPageRenderIndexReusedAcrossPagesAndConcurrentSafe(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)
	const asOf = "2026-12-14"

	// Intentionally unsealed graph & bare State (no st.typeRenames) with > smallStateFingerprintMax entries.
	st := buildLargeHotPageFixture(650, 400, 300)

	// Reset skeleton build stats by clearing caches before page 1.
	ClearPagePoolCache()
	buildsBefore := recall.SkeletonIndexBuilds()
	scansBefore := recall.SkeletonGraphCountScans()

	p1, _, err := HubPageWith(st, nil, nil, Params{
		Limit:   200,
		AsOfDay: asOf,
	})
	if err != nil {
		t.Fatalf("page 1 error: %v", err)
	}
	if len(p1.Entries) == 0 || !p1.HasMore || p1.After == "" {
		t.Fatalf("expected multi-page result on p1, got entries=%d hasMore=%v", len(p1.Entries), p1.HasMore)
	}

	buildsAfterP1 := recall.SkeletonIndexBuilds()
	scansAfterP1 := recall.SkeletonGraphCountScans()
	if buildsAfterP1-buildsBefore > 1 {
		t.Fatalf("page 1 built skeleton index %d times, want <= 1", buildsAfterP1-buildsBefore)
	}
	if scansAfterP1-scansBefore > 1 {
		t.Fatalf("page 1 scanned unsealed graph counts %d times, want <= 1", scansAfterP1-scansBefore)
	}

	// Verify poolBase carries a shared renderIdx and pages 2 & 3 do not trigger any skeleton rebuild.
	p2, _, err := HubPageWith(st, nil, nil, Params{
		Limit:   200,
		After:   p1.After,
		AsOfDay: asOf,
	})
	if err != nil {
		t.Fatalf("page 2 error: %v", err)
	}
	if len(p2.Entries) == 0 || !p2.HasMore || p2.After == "" {
		t.Fatalf("expected page 2 entries and cursor, got entries=%d hasMore=%v", len(p2.Entries), p2.HasMore)
	}

	p3, _, err := HubPageWith(st, nil, nil, Params{
		Limit:   200,
		After:   p2.After,
		AsOfDay: asOf,
	})
	if err != nil {
		t.Fatalf("page 3 error: %v", err)
	}
	if len(p3.Entries) == 0 {
		t.Fatal("expected non-empty page 3")
	}

	buildsAfterP3 := recall.SkeletonIndexBuilds()
	scansAfterP3 := recall.SkeletonGraphCountScans()
	if buildsAfterP3 != buildsAfterP1 || scansAfterP3 != scansAfterP1 {
		t.Fatalf("pages 2 & 3 triggered skeleton rebuilds/scans (builds %d->%d, scans %d->%d), want 0",
			buildsAfterP1, buildsAfterP3, scansAfterP1, scansAfterP3)
	}

	// Concurrent pagination over shared poolBase.renderIdx must be race-free and deterministic.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for step := 0; step < 4; step++ {
				got2, _, err := HubPageWith(st, nil, nil, Params{Limit: 200, After: p1.After, AsOfDay: asOf})
				if err != nil {
					t.Errorf("concurrent p2 error: %v", err)
					return
				}
				if len(got2.Entries) != len(p2.Entries) {
					t.Errorf("concurrent p2 len=%d want %d", len(got2.Entries), len(p2.Entries))
					return
				}
				for i := range got2.Entries {
					if got2.Entries[i].ID != p2.Entries[i].ID || !slices.Equal(got2.Entries[i].Subjects, p2.Entries[i].Subjects) {
						t.Errorf("concurrent p2 mismatch at %d", i)
						return
					}
				}
			}
		}()
	}
	wg.Wait()

	// ClearPagePoolCache must release all references cleanly (zero global retention).
	ClearPagePoolCache()
	poolRet, standRet, skelRet := CacheRetained()
	if poolRet || standRet || skelRet {
		t.Fatalf("CacheRetained after ClearPagePoolCache = (%v, %v, %v), want all false", poolRet, standRet, skelRet)
	}
}

func TestEnrichUserOwnedSubjectsParityWithRegex(t *testing.T) {
	reRef := regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_.-]{2,}`)
	refEnrich := func(body string) []string {
		var out []string
		add := func(s string) {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		for _, m := range reRef.FindAllString(body, -1) {
			m = strings.Trim(m, ".-_")
			if len(m) < 3 {
				continue
			}
			low := strings.ToLower(m)
			if uoIdentStop[low] {
				continue
			}
			hasLetter := false
			for i := 0; i < len(low); i++ {
				if low[i] >= 'a' && low[i] <= 'z' {
					hasLetter = true
					break
				}
			}
			if hasLetter {
				add(m)
			}
		}
		lowBody := strings.ToLower(body)
		for _, r := range uoOccasions {
			for _, cue := range r.cues {
				if strings.Contains(lowBody, strings.ToLower(cue)) {
					for _, tag := range r.tags {
						add(tag)
					}
					break
				}
			}
		}
		return out
	}

	samples := []string{
		"Run -foo_bar.v2 and --ab and 12345 on staging-node-01 with API and JSON!",
		"安排 Agent 派活前先更新 STATE.md 并做编译验收汇报",
		"Plan Mode 开工后评审分歧并记录独立判断，禁止泄露 token 密钥",
		"Pure Chinese text without ASCII identifiers: 仅检查中文匹配与标点",
		"__leading_under -dash-start .dot.start x1 x12 a.b a_b_c THE And FoR",
		"conversat\u0130on_send triggers dotted-I unicode lowercase cue",
		"to\u212Aen triggers kelvin unicode lowercase cue",
	}
	for _, s := range samples {
		var got []string
		enrichUserOwnedSubjects(s, func(tag string) {
			if !slices.Contains(got, tag) {
				got = append(got, tag)
			}
		})
		want := refEnrich(s)
		if !slices.Equal(got, want) {
			t.Fatalf("enrichUserOwnedSubjects(%q) = %v, want %v", s, got, want)
		}
	}
}

func BenchmarkWarmPage200WithSharedRenderIndex(b *testing.B) {
	b.Cleanup(ClearPagePoolCache)
	const asOf = "2026-12-14"
	st := buildLargeHotPageFixture(1000, 600, 500)
	p1, _, err := HubPageWith(st, nil, nil, Params{Limit: 200, AsOfDay: asOf})
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		res, _, err := HubPageWith(st, nil, nil, Params{Limit: 200, After: p1.After, AsOfDay: asOf})
		if err != nil || len(res.Entries) != 200 {
			b.Fatalf("warm page 2 failed: err=%v len=%d", err, len(res.Entries))
		}
	}
}
