package recall

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSearchOneHopEntityExpansion(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"i-proj": {
				ID: "i-proj", Facet: entry.Interaction, Status: entry.Stable, Count: 3, Last: "2026-11-20",
				Text:   "在示例服务里改动前必须先跑契约测试",
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "示例服务"}},
				Impact: entry.Impact{Moment: "dispatch", Action: "先跑契约测试", Object: "示例服务"},
				Evidence: []entry.Evidence{
					{Source: "S1", Day: "2026-11-18", Who: entry.WhoSelf, Quote: "示例服务改动前一定要先跑契约测试"},
					{Source: "S1", Day: "2026-11-19", Who: entry.WhoSelf, Quote: "示例服务改动前一定要先跑契约测试"}, // duplicate
					{Source: "S1", Day: "2026-11-20", Who: entry.WhoSelf, Quote: "不跑契约测试不许合进主分支"},
				},
			},
			"t-dep": {
				ID: "t-dep", Facet: entry.Tools, Status: entry.Stable, Count: 2, Last: "2026-11-19",
				Text:   "合成鉴权库发版后要同步更新依赖锁文件",
				Object: "合成鉴权库",
				Impact: entry.Impact{Moment: "use_object", Action: "更新锁文件", Object: "合成鉴权库"},
				Evidence: []entry.Evidence{
					{Source: "S1", Day: "2026-11-19", Who: entry.WhoSelf, Quote: "合成鉴权库发版记得更锁文件"},
				},
			},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-proj-1": {ID: "n-proj-1", Type: "project", Name: "示例服务", Status: "active"},
				"n-proj-2": {ID: "n-proj-2", Type: "repo", Name: "合成鉴权库", Status: "active"},
				"n-pers-1": {ID: "n-pers-1", Type: "person", Name: "甲乙丙负责人", Status: "active"},
				"n-top-1":  {ID: "n-top-1", Type: "topic", Name: "泛泛话题", Status: "active"},
			},
			Assertions: map[string]*store.Assertion{
				"a-1": {ID: "a-1", S: "n-pers-1", P: "owns", O: "n-proj-1", Status: "active", ValidFrom: "2026-11-15"},
				"a-2": {ID: "a-2", S: "n-proj-1", P: "depends_on", O: "n-proj-2", Status: "active", ValidFrom: "2026-11-16"},
				"a-3": {ID: "a-3", S: "n-proj-1", P: "about", O: "n-top-1", Status: "active", ValidFrom: "2026-11-17"}, // noise edge
			},
		},
	}

	res := Search(st, Query{Text: "示例服务"})
	if len(res.Entities) != 1 {
		t.Fatalf("Entities = %d, want 1", len(res.Entities))
	}
	ec := res.Entities[0]
	if ec.Name != "示例服务" {
		t.Fatalf("Entity name = %q, want 示例服务", ec.Name)
	}
	if len(ec.Skeleton) != 2 {
		t.Fatalf("Skeleton edges = %+v, want 2 (owns + depends_on, excluding noise 'about')", ec.Skeleton)
	}
	if len(ec.Rules) != 1 || ec.Rules[0].ID != "i-proj" {
		t.Fatalf("Anchored rules = %+v, want [i-proj]", ec.Rules)
	}
	if len(ec.Quotes) != 2 {
		t.Fatalf("Deduplicated quotes = %+v, want 2", ec.Quotes)
	}

	// 1-hop neighbor entry (t-dep on 合成鉴权库) should appear in res.Hits with Hop=1.
	var foundHop bool
	for _, h := range res.Hits {
		if h.ID == "t-dep" {
			foundHop = true
			if h.Hop != 1 || !strings.Contains(h.Via, "合成鉴权库") {
				t.Errorf("1-hop hit metadata wrong: %+v", h)
			}
			if !strings.Contains(Format(h), "1跳") {
				t.Errorf("Format missing 1跳 marker: %q", Format(h))
			}
		}
	}
	if !foundHop {
		t.Fatalf("expected 1-hop neighbor hit t-dep in %+v", res.Hits)
	}

	// SkeletonNeighbors helper returns structural neighbors only.
	nbs := SkeletonNeighbors(st, []string{"示例服务"}, 4)
	if len(nbs) != 2 {
		t.Fatalf("SkeletonNeighbors = %v, want 2", nbs)
	}
}

func TestEntityExpansionPurityAndHubFanIn(t *testing.T) {
	st := &store.State{
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-st":     {ID: "n-st", Type: "org", Name: "ST", Status: "active"},
				"n-us":     {ID: "n-us", Type: "org", Name: "US", Status: "active"},
				"n-launch": {ID: "n-launch", Type: "project", Name: "Launch", Status: "active"},
				"n-doc":    {ID: "n-doc", Type: "topic", Name: "文档", Status: "active"},
				"n-hub":    {ID: "n-hub", Type: "service", Name: "datastore", Status: "active"},
				"n-owner":  {ID: "n-owner", Type: "person", Name: "网关负责人", Status: "active"},
				"n-dep1":   {ID: "n-dep1", Type: "project", Name: "p1", Status: "active"},
				"n-dep2":   {ID: "n-dep2", Type: "project", Name: "p2", Status: "active"},
				"n-dep3":   {ID: "n-dep3", Type: "project", Name: "p3", Status: "active"},
				"n-up":     {ID: "n-up", Type: "service", Name: "upstream-api", Status: "active"},
			},
			Assertions: map[string]*store.Assertion{
				"a-st":   {ID: "a-st", S: "n-st", P: "member_of", O: "n-us", Status: "active"},
				"a-own":  {ID: "a-own", S: "n-owner", P: "owns", O: "n-hub", Status: "active"},
				"a-out":  {ID: "a-out", S: "n-hub", P: "depends_on", O: "n-up", Status: "active"},
				"a-in1":  {ID: "a-in1", S: "n-dep1", P: "depends_on", O: "n-hub", Status: "active"},
				"a-in2":  {ID: "a-in2", S: "n-dep2", P: "depends_on", O: "n-hub", Status: "active"},
				"a-in3":  {ID: "a-in3", S: "n-dep3", P: "depends_on", O: "n-hub", Status: "active"},
				"a-ldoc": {ID: "a-ldoc", S: "n-owner", P: "owns", O: "n-doc", Status: "active"},
			},
		},
	}
	// Short ASCII "ST" must never match "datastore", "Launch" must never match "launcher", and "文档" must not expand.
	res := Search(st, Query{Text: "datastore launcher 文档配置"})
	if len(res.Entities) != 1 || res.Entities[0].Name != "datastore" {
		t.Fatalf("expected only datastore matched, got %+v", res.Entities)
	}
	// Hub fan-in (>2 incoming depends_on) must be pruned while keeping owns and outgoing depends_on.
	skel := res.Entities[0].Skeleton
	if len(skel) != 2 {
		t.Fatalf("expected 2 pruned skeleton edges (owns + outgoing depends_on), got %+v", skel)
	}
}

func TestRecallConsumesMergedEntitiesSkipsArchivedAndDecaysEphemeral(t *testing.T) {
	st := &store.State{
		ActiveDays: []string{"2026-11-27"},
		Entries: map[string]*entry.Entry{
			"ops-fresh": {
				ID: "ops-fresh", Facet: entry.Tools, Status: entry.Stable, Count: 2, Last: "2026-11-20",
				Object: "synthdb", Text: "synthdb 升级前需刷新健康检查缓存",
			},
			"ops-stale": {
				ID: "ops-stale", Facet: entry.Tools, Status: entry.Stable, Count: 2, Last: "2026-10-01",
				Object: "synthdb", Text: "synthdb 旧脚本已废弃提示",
			},
			"ep-expired": {
				ID: "ep-expired", Facet: entry.World, Type: "status", Status: entry.Stable, Count: 1, Last: "2026-11-01",
				Subject: "project:synthdb", Text: "synthdb PR #1234 卡在测试",
			},
			"ep-recent": {
				ID: "ep-recent", Facet: entry.World, Type: "status", Status: entry.Candidate, Count: 1, Last: "2026-11-22",
				Subject: "synthdb", Text: "synthdb 正在灰度验证",
			},
			"w-about": {
				ID: "w-about", Facet: entry.World, Predicate: "about", Status: entry.Stable, Count: 3, Last: "2026-11-25",
				Subject: "synthdb", Text: "synthdb 关联某个文档",
			},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-sys-1":  {ID: "n-sys-1", Type: "system", Name: "synthdb", Status: "active"},
				"n-sys-2":  {ID: "n-sys-2", Type: "system", Name: "synth", MergedInto: "n-sys-1", Status: "candidate"},
				"n-p-1":    {ID: "n-p-1", Type: "person", Name: "乙壹贰", Status: "active"},
				"n-p-2":    {ID: "n-p-2", Type: "person", Name: "甲壹", Status: "active"},
				"n-task-1": {ID: "n-task-1", Type: "task", Name: "synthdb task", Status: "archived"},
			},
			Assertions: map[string]*store.Assertion{
				"a-own":   {ID: "a-own", S: "n-p-1", P: "owns", O: "n-sys-2", Status: "active", ValidFrom: "2026-11-10"},
				"a-c1":    {ID: "a-c1", S: "n-p-1", P: "collaborates_with", O: "n-p-2", Status: "active", ValidFrom: "2026-11-10"},
				"a-c2":    {ID: "a-c2", S: "n-p-2", P: "collaborates_with", O: "n-p-1", Status: "active", ValidFrom: "2026-11-11"},
				"a-task":  {ID: "a-task", S: "n-p-1", P: "assigned", O: "n-task-1", Status: "active", ValidFrom: "2026-11-10"},
				"a-about": {ID: "a-about", S: "n-sys-1", P: "about", O: "n-p-2", Status: "archived", ValidFrom: "2026-11-10"},
			},
			Merges: []*store.MergeRec{{From: "n-sys-2", Into: "n-sys-1", At: "2026-11-26", Proposal: "synth-auto-v1"}},
		},
	}

	// Querying by the merged alias "synth" resolves to canonical entity "synthdb".
	res := Search(st, Query{Text: "synth"})
	if len(res.Entities) != 1 || res.Entities[0].Name != "synthdb" {
		t.Fatalf("expected merged canonical entity synthdb, got %+v", res.Entities)
	}
	if len(res.Entities[0].Skeleton) != 1 || res.Entities[0].Skeleton[0].From != "乙壹贰" || res.Entities[0].Skeleton[0].To != "synthdb" {
		t.Errorf("expected owns edge resolved to canonical synthdb, got %+v", res.Entities[0].Skeleton)
	}
	// Expired ephemeral (>= 14d) and stopped "about" world entries must be excluded; fresh ops ranks above 57d ops.
	var hitIDs []string
	for _, h := range res.Hits {
		hitIDs = append(hitIDs, h.ID)
	}
	got := strings.Join(hitIDs, ",")
	if strings.Contains(got, "ep-expired") || strings.Contains(got, "w-about") {
		t.Errorf("expired ephemeral or stopped about leaked into hits: %s", got)
	}
	if !strings.Contains(got, "ops-fresh") || !strings.Contains(got, "ep-recent") {
		t.Errorf("expected ops-fresh and ep-recent in hits: %s", got)
	}
	if len(res.Entities[0].Rules) >= 2 && res.Entities[0].Rules[0].ID != "ops-fresh" {
		t.Errorf("expected fresh ops_runbook to rank ahead of aged ops_runbook, got %+v", res.Entities[0].Rules)
	}

	// Querying 乙壹贰 should deduplicate mirror collaborates_with edges and skip archived task node.
	pRes := Search(st, Query{Text: "乙壹贰"})
	if len(pRes.Entities) != 1 {
		t.Fatalf("expected 乙壹贰 entity context, got %+v", pRes.Entities)
	}
	collabCount := 0
	for _, se := range pRes.Entities[0].Skeleton {
		if se.Predicate == "collaborates_with" {
			collabCount++
		}
		if strings.Contains(se.To, "task") {
			t.Errorf("archived task leaked into skeleton: %+v", se)
		}
	}
	if collabCount != 1 {
		t.Errorf("expected 1 deduplicated collaborates_with edge, got %d (%+v)", collabCount, pRes.Entities[0].Skeleton)
	}
}

func TestSkeletonNeighborsDeterministic(t *testing.T) {
	neighbors := []string{"zeta-svc", "alpha-svc", "mu-svc", "beta-svc", "omega-svc", "delta-svc", "gamma-svc", "epsilon-svc"}
	want := []string{"alpha-svc", "beta-svc", "delta-svc", "epsilon-svc"}

	for run := 0; run < 50; run++ {
		nodes := map[string]*store.Node{
			"n-root": {ID: "n-root", Type: "project", Name: "core-gateway", Status: "active"},
		}
		assertions := map[string]*store.Assertion{}
		for i, nb := range neighbors {
			nid := fmt.Sprintf("n-nb-%d", i)
			nodes[nid] = &store.Node{ID: nid, Type: "service", Name: nb, Status: "active"}
			assertions[fmt.Sprintf("a-fwd-%d", i)] = &store.Assertion{
				ID: fmt.Sprintf("a-fwd-%d", i), S: "n-root", P: "depends_on", O: nid, Status: "active", ValidFrom: "2026-11-20",
			}
			assertions[fmt.Sprintf("a-c1-%d", i)] = &store.Assertion{
				ID: fmt.Sprintf("a-c1-%d", i), S: "n-root", P: "collaborates_with", O: nid, Status: "active", ValidFrom: "2026-11-18",
			}
			assertions[fmt.Sprintf("a-c2-%d", i)] = &store.Assertion{
				ID: fmt.Sprintf("a-c2-%d", i), S: nid, P: "collaborates_with", O: "n-root", Status: "active", ValidFrom: "2026-11-22",
			}
		}
		st := &store.State{Graph: &store.Graph{Nodes: nodes, Assertions: assertions}}
		got := SkeletonNeighbors(st, []string{"core-gateway"}, 4)
		if !slices.Equal(got, want) {
			t.Fatalf("run %d: SkeletonNeighbors = %v, want %v", run, got, want)
		}
	}
}
