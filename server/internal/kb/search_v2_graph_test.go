package kb

import (
	"math"
	"slices"
	"sync"
	"testing"
)

func checkV2GraphRanks(t *testing.T, graph *v2Graph, query string, want ...int) {
	t.Helper()
	got := graph.rank(query)
	var ids []int
	for i, hit := range got {
		if !(hit.score > 0) || math.IsInf(hit.score, 0) || i > 0 && got[i-1].score < hit.score {
			t.Fatalf("rank(%q) has invalid scores or order: %+v", query, got)
		}
		ids = append(ids, hit.id)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("rank(%q) = %+v, want row IDs %v", query, got, want)
	}
}

func TestV2GraphAliasOneHop(t *testing.T) {
	rows := []rankSample{
		{path: "names", text: "Orion aka Rigel"},
		{path: "next", text: "Rigel aka Vega"},
		{path: "notes", text: "Vega rollout"},
		{path: "notes", text: "Rigel rollout"},
		{path: "notes", text: "Orion roadmap"},
		{path: "notes", text: "RigelBeta rollout"},
	}
	g := newV2Graph(rows)
	// The second declaration mentions Rigel directly. Vega alone is two hops away.
	checkV2GraphRanks(t, g, "ORION rollout", 3, 1)
	checkV2GraphRanks(t, g, "rigel", 2, 4)
	checkV2GraphRanks(t, g, "Vega", 0, 3)
	checkV2GraphRanks(t, g, "orion orion", 1, 3)
	checkV2GraphRanks(t, g, "   ")
	checkV2GraphRanks(t, g, "unknown")
}

func TestV2GraphAliasForms(t *testing.T) {
	for _, declaration := range []string{
		"北极星（Polaris）", "北极星又名 Polaris", "北极星，简称：Polaris",
		"Polaris (alias: 北极星)", "Polaris = 北极星", "Polaris also known as 北极星",
		"北极星的代号为Ｐｏｌａｒｉｓ", "Polaris a.k.a. 北极星",
	} {
		t.Run(declaration, func(t *testing.T) {
			g := newV2Graph([]rankSample{
				{path: "names", text: declaration},
				{path: "notes", text: "北极星已经上线"},
				{path: "notes", text: "北极气温"},
				{path: "notes", text: "Polaris release"},
			})
			checkV2GraphRanks(t, g, "polaris", 1)
			checkV2GraphRanks(t, g, "北极星进度", 3)
			checkV2GraphRanks(t, g, "北极")
		})
	}
}

func TestV2GraphRepeatedAlias(t *testing.T) {
	g := newV2Graph([]rankSample{
		{path: "a", text: "北极星（North-Star）"},
		{path: "b", text: "北极星（North-Star）"},
		{path: "c", text: "North-Star launch"},
		{path: "c", text: "North wind"},
		{path: "c", text: "北极星上线"},
	})
	checkV2GraphRanks(t, g, "北极星", 2)
	checkV2GraphRanks(t, g, "north-star", 4)
	// Repeating the declaration must not turn fragments into independent edges.
	checkV2GraphRanks(t, g, "北极")
	checkV2GraphRanks(t, g, "north")
}

func (g *v2Graph) addAlias(a, b string, id int) {
	if id < 0 || id >= len(g.lines) || g.lines[id].path == "" {
		return
	}
	for _, pair := range addPair(nil, v2Normalize(a), v2Normalize(b)) {
		g.link(pair, id)
	}
}

func TestV2GraphStructuredAliasSource(t *testing.T) {
	g := newV2Graph([]rankSample{
		{}, // A row removed by the caller's visibility predicate.
		{path: "projects/star/meta.json", text: "{"},
		{path: "docs/a", text: "North Star schedule"},
		{path: "docs/b", text: "North wind"},
	})
	for _, source := range []int{-1, 0, 4} {
		g.addAlias("N-S", "North Star", source)
	}
	checkV2GraphRanks(t, g, "n-s")
	g.addAlias("Ｎ-Ｓ", "North Star", 1)
	g.addAlias("N-S", "!!!", 1)
	checkV2GraphRanks(t, g, "n-s", 2)
	checkV2GraphRanks(t, g, "n")
}

func TestV2GraphStrongCooccurrence(t *testing.T) {
	rows := []rankSample{
		{path: "meeting", text: "Orion Rigel north"},
		{path: "chat", text: "Rigel Orion south"},
		{path: "notes", text: "Rigel rollout"},
		{path: "notes", text: "north rollout"},
		{path: "names", text: "Orion aka Bellatrix"},
		{path: "notes", text: "Bellatrix rollout"},
	}
	g := newV2Graph(rows)
	checkV2GraphRanks(t, g, "orion", 5, 2)
	checkV2GraphRanks(t, g, "orion rigel", 5)
	if hits := g.rank("orion rollout"); len(hits) != 2 || hits[0].score < 2 || hits[1].score >= 2 {
		t.Fatalf("alias and inferred scores must stay distinct for fusion: %+v", hits)
	}
	checkV2GraphRanks(t, g, "north")
	// Both observations still exist but no longer come from independent paths.
	rows[1].path = "meeting"
	checkV2GraphRanks(t, newV2Graph(rows), "orion", 5)
	checkV2GraphRanks(t, newV2Graph(rows[1:]), "orion", 4)
}

func TestV2GraphWeakEvidence(t *testing.T) {
	g := newV2Graph([]rankSample{
		{path: "a", text: "Orion Orion Rigel Rigel shared the"},
		{path: "b", text: "Orion shared the"},
		{path: "b", text: "Rigel shared"},
		{path: "c", text: "shared the"},
		{path: "d", text: "shared"},
		{path: "e", text: "shared"},
		{path: "f", text: "shared"},
		{path: "g", text: "shared"},
		{path: "h", text: "Orion (2026)"},
		{path: "i", text: "2026 roadmap"},
	})
	checkV2GraphRanks(t, g, "orion")
	checkV2GraphRanks(t, g, "shared")
}

func TestV2GraphSourceIsolation(t *testing.T) {
	rows := []rankSample{
		{path: "private/names", text: "Orion aka Rigel"},
		{path: "docs/Orion", text: "Rigel rollout"},
		{path: "docs/Rigel", text: "Other rollout"},
	}
	full := newV2Graph(rows)
	limited := newV2Graph(rows[1:])
	checkV2GraphRanks(t, limited, "orion")
	checkV2GraphRanks(t, full, "orion", 1)
	checkV2GraphRanks(t, limited, "orion")
	checkV2GraphRanks(t, newV2Graph(nil), "orion")
	rows[0].path = ""
	checkV2GraphRanks(t, newV2Graph(rows), "orion")
}

func TestV2GraphConcurrentOneHop(t *testing.T) {
	rows := []rankSample{
		{path: "a", text: "Orion Rigel"},
		{path: "b", text: "Orion Rigel"},
		{path: "c", text: "Rigel Vega"},
		{path: "d", text: "Rigel Vega"},
		{path: "e", text: "Vega"},
	}
	g := newV2Graph(rows)
	clear(rows)
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			for range 20 {
				hits := g.rank("orion")
				if len(hits) != 2 || hits[0].id != 2 || hits[1].id != 3 {
					t.Errorf("expected only direct Rigel matches, got %+v", hits)
					return
				}
				hits[0].id = -1
			}
		})
	}
	group.Wait()
}
