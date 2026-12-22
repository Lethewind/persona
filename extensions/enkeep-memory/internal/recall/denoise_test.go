package recall

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// synthetic fixtures only.

// TestRecallDenoisingNearDupWeakTriplesGenericAndDecisionSupersede verifies recall denoising:
//  1. Jaccard >= 0.60 near-duplicate folding keeps 1 representative preferring higher authority / recency.
//  2. Weak relation triples (about, same_circle, stale passing edges, "X 和 self 合作", bare "X 和 Y 合作") are filtered.
//  3. Generic entities ("记忆插件", "self", "用户", "同事") and pure hex short strings ("a1b2c3d4", "deadbeef") never trigger 1-hop expansion.
//  4. Newer decisions on the same topic demote older facts (0.4x) and rank strictly ahead.
//  5. Private people opt-in gate (IncludePrivatePeople && relationships).
func TestRecallDenoisingNearDupWeakTriplesGenericAndDecisionSupersede(t *testing.T) {
	st := &store.State{
		ActiveDays: []string{"2026-11-30"},
		Contacts: map[string]*entry.Contact{
			"person:p1": {Person: "person:p1", Name: "占位同事甲", Aliases: []string{"小甲"}},
		},
		Entries: map[string]*entry.Entry{
			// 1. Three Jaccard >= 0.60 near-duplicates: low-auth older, mid-auth older, high-auth newer user-owned.
			"dup-ai-old": {
				ID: "dup-ai-old", Facet: entry.Interaction, Status: entry.Stable, Count: 5, Last: "2026-10-10",
				Text:   "示例服务发版前必须执行集成回归验证并保留完整日志",
				Object: "示例服务",
				Evidence: []entry.Evidence{
					{Source: entry.SrcAgent, Authority: entry.AuthAIInferred, Day: "2026-10-10", Who: entry.WhoSelf},
				},
			},
			"dup-mid-old": {
				ID: "dup-mid-old", Facet: entry.Interaction, Status: entry.Stable, Count: 4, Last: "2026-11-01",
				Text:   "示例服务发版前必须执行集成回归验证并保留日志",
				Object: "示例服务",
				Evidence: []entry.Evidence{
					{Source: entry.SrcChat, Authority: entry.AuthReportedByOther, Day: "2026-11-01", Who: "other"},
				},
			},
			"dup-user-new": {
				ID: "dup-user-new", Facet: entry.Interaction, Origin: entry.SelfReport, Status: entry.Stable, Count: 2, Last: "2026-11-28",
				Text:   "示例服务发版前必须执行集成回归验证并保留完整测试日志",
				Object: "示例服务",
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Authority: entry.AuthDirectSelfStatement, Day: "2026-11-28", Who: entry.WhoSelf},
				},
			},

			// 2. Weak relation triples (must all be filtered out).
			"weak-self-collab": {
				ID: "weak-self-collab", Facet: entry.World, Predicate: "collaborates_with", Status: entry.Stable, Count: 5, Last: "2026-11-25",
				Subject: "person:p1", Target: "self", Text: "占位同事甲 和 self 合作",
			},
			"weak-bare-collab": {
				ID: "weak-bare-collab", Facet: entry.World, Predicate: "collaborates_with", Status: entry.Stable, Count: 5, Last: "2026-11-25",
				Subject: "占位同事甲", Target: "占位同事乙", Text: "占位同事甲 和 占位同事乙 合作",
			},
			"weak-stale-wait": {
				ID: "weak-stale-wait", Facet: entry.World, Predicate: "waiting_on", Status: entry.Stable, Count: 3, Last: "2026-10-01",
				Subject: "示例服务", Target: "占位同事甲", Text: "示例服务 waiting_on 占位同事甲 审批",
			},
			"weak-about": {
				ID: "weak-about", Facet: entry.World, Predicate: "about", Status: entry.Stable, Count: 3, Last: "2026-11-28",
				Subject: "占位同事甲", Target: "示例服务", Text: "占位同事甲 about 示例服务",
			},
			"strong-collab": {
				ID: "strong-collab", Facet: entry.World, Predicate: "collaborates_with", Status: entry.Stable, Count: 3, Last: "2026-11-28",
				Subject: "占位同事甲", Target: "占位同事乙", Text: "占位同事甲与占位同事乙共同负责示例服务灰度发布与容灾预案",
			},

			// 3. Same-topic old fact vs newer decision.
			"old-param": {
				ID: "old-param", Facet: entry.World, Type: "fact", Status: entry.Stable, Count: 8, Last: "2026-10-05",
				Object: "极光缓存", Text: "极光缓存默认超时参数配置为 30 秒",
			},
			"new-decision": {
				ID: "new-decision", Facet: entry.World, Type: "decision", Status: entry.Stable, Count: 1, Last: "2026-11-27",
				Object: "极光缓存", Text: "决定将极光缓存默认超时参数切换到 10 秒",
			},

			// 4. Private people evaluation entry (opt-in only).
			"priv-eval": {
				ID: "priv-eval", Facet: entry.People, Part: entry.PartUserEval, Status: entry.Stable, Count: 2, Last: "2026-11-26",
				Person: "person:p1", Text: "占位同事甲的阳台番茄长势好且藤架结实",
				Categories: []entry.Category{{Name: entry.CatRelationships, By: entry.ByModel}},
			},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-gen-1":  {ID: "n-gen-1", Type: "system", Name: "记忆插件", Status: "active"},
				"n-gen-2":  {ID: "n-gen-2", Type: "person", Name: "self", Status: "active"},
				"n-gen-3":  {ID: "n-gen-3", Type: "person", Name: "同事", Status: "active"},
				"n-hex-1":  {ID: "n-hex-1", Type: "project", Name: "a1b2c3d4", Status: "active"},
				"n-hex-2":  {ID: "n-hex-2", Type: "project", Name: "deadbeef", Status: "active"},
				"n-real-1": {ID: "n-real-1", Type: "project", Name: "示例服务", Status: "active"},
				"n-real-2": {ID: "n-real-2", Type: "person", Name: "占位同事甲", Status: "active"},
			},
			Assertions: map[string]*store.Assertion{
				"a-gen-1":  {ID: "a-gen-1", S: "n-gen-1", P: "depends_on", O: "n-real-1", Status: "active", ValidFrom: "2026-11-20"},
				"a-gen-2":  {ID: "a-gen-2", S: "n-real-2", P: "collaborates_with", O: "n-gen-2", Status: "active", ValidFrom: "2026-11-20"},
				"a-gen-3":  {ID: "a-gen-3", S: "n-gen-3", P: "owns", O: "n-real-1", Status: "active", ValidFrom: "2026-11-20"},
				"a-hex-1":  {ID: "a-hex-1", S: "n-hex-1", P: "depends_on", O: "n-real-1", Status: "active", ValidFrom: "2026-11-20"},
				"a-hex-2":  {ID: "a-hex-2", S: "n-hex-2", P: "depends_on", O: "n-real-1", Status: "active", ValidFrom: "2026-11-20"},
				"a-real-1": {ID: "a-real-1", S: "n-real-2", P: "owns", O: "n-real-1", Status: "active", ValidFrom: "2026-11-20"},
			},
		},
	}

	// 1. Near-duplicate folding: 3 near-duplicates collapse to 1, selecting higher-authority newer dup-user-new.
	dupRes := Search(st, Query{Text: "示例服务 发版 集成回归验证"})
	var dupHits []string
	for _, h := range dupRes.Hits {
		if strings.HasPrefix(h.ID, "dup-") {
			dupHits = append(dupHits, h.ID)
		}
	}
	if !slices.Equal(dupHits, []string{"dup-user-new"}) {
		t.Fatalf("near-duplicate folding failed: got %v, want [dup-user-new]", dupHits)
	}

	// 2. Weak relation triples filtered out, substantive collaboration retained.
	weakRes := Search(st, Query{Text: "占位同事甲 合作 示例服务"})
	for _, h := range weakRes.Hits {
		for _, bad := range []string{"weak-self-collab", "weak-bare-collab", "weak-stale-wait", "weak-about"} {
			if h.ID == bad {
				t.Errorf("weak relation triple %s leaked into recall hits: %+v", bad, h)
			}
		}
	}
	if !slices.ContainsFunc(weakRes.Hits, func(h Hit) bool { return h.ID == "strong-collab" }) {
		t.Errorf("substantive collaboration strong-collab should remain recallable: %+v", weakRes.Hits)
	}

	// 3. Generic entities and pure hex short strings must NEVER trigger 1-hop graph expansion.
	for _, genericQuery := range []string{"记忆插件", "self", "用户 同事", "a1b2c3d4", "deadbeef"} {
		gRes := Search(st, Query{Text: genericQuery})
		if len(gRes.Entities) != 0 {
			t.Errorf("generic/hex query %q must not trigger 1-hop entity expansion, got %+v", genericQuery, gRes.Entities)
		}
	}
	// SkeletonNeighbors also refuses generic/hex names.
	if nbs := SkeletonNeighbors(st, []string{"记忆插件", "self", "a1b2c3d4"}, 4); len(nbs) != 0 {
		t.Errorf("SkeletonNeighbors must ignore generic/hex inputs, got %v", nbs)
	}
	// Querying a concrete entity (占位同事甲) must NOT leak "collaborates_with self" edge into its Skeleton.
	realEntRes := Search(st, Query{Text: "占位同事甲"})
	for _, ec := range realEntRes.Entities {
		for _, se := range ec.Skeleton {
			if strings.EqualFold(se.From, "self") || strings.EqualFold(se.To, "self") {
				t.Errorf("self collaboration edge leaked into EntityContext skeleton: %+v", se)
			}
		}
	}

	// 4. Newer decision supersedes older same-topic fact via 0.4x demotion.
	decRes := Search(st, Query{Text: "极光缓存 默认超时参数"})
	if len(decRes.Hits) < 2 {
		t.Fatalf("expected both decision and old fact in hits, got %+v", decRes.Hits)
	}
	if decRes.Hits[0].ID != "new-decision" {
		t.Fatalf("newer decision must outrank older fact: got order %s (%.3f) before %s (%.3f)",
			decRes.Hits[0].ID, decRes.Hits[0].Score, decRes.Hits[1].ID, decRes.Hits[1].Score)
	}

	// 5. Private people opt-in gate: withheld unless BOTH IncludePrivatePeople=true AND Categories includes "relationships".
	privDefault := Search(st, Query{Text: "占位同事甲 阳台番茄", Categories: []string{entry.CatRelationships}})
	if slices.ContainsFunc(privDefault.Hits, func(h Hit) bool { return h.ID == "priv-eval" }) {
		t.Error("private people eval must stay withheld when IncludePrivatePeople=false")
	}
	privNoCat := Search(st, Query{Text: "占位同事甲 阳台番茄", IncludePrivatePeople: true})
	if slices.ContainsFunc(privNoCat.Hits, func(h Hit) bool { return h.ID == "priv-eval" }) {
		t.Error("private people eval must stay withheld when relationships category is not named")
	}
	privOptIn := Search(st, Query{Text: "占位同事甲 阳台番茄", Categories: []string{entry.CatRelationships}, IncludePrivatePeople: true})
	if !slices.ContainsFunc(privOptIn.Hits, func(h Hit) bool { return h.ID == "priv-eval" }) {
		t.Fatalf("private people eval should be returned when IncludePrivatePeople=true and relationships named: %+v", privOptIn.Hits)
	}
}
