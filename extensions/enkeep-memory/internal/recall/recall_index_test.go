package recall

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func buildParityRecallState() *store.State {
	g := &store.Graph{
		Nodes: map[string]*store.Node{
			"n-proj-alpha": {
				ID:     "n-proj-alpha",
				Name:   "AlphaGrid",
				Type:   "project",
				Status: "active",
				Aliases: []store.Alias{
					{Name: "阿尔法网格"},
				},
			},
			"n-proj-beta": {
				ID:     "n-proj-beta",
				Name:   "BetaQueue",
				Type:   "project",
				Status: "active",
				Aliases: []store.Alias{
					{Name: "贝塔队列"},
				},
			},
			"n-svc-gw": {
				ID:     "n-svc-gw",
				Name:   "EdgeGateway",
				Type:   "service",
				Status: "active",
			},
			"n-person-1": {
				ID:     "n-person-1",
				Name:   "Lin Chen",
				Type:   "person",
				Status: "active",
			},
		},
		Assertions: map[string]*store.Assertion{
			"a-1": {ID: "a-1", S: "n-proj-alpha", P: "depends_on", O: "n-svc-gw", ValidFrom: "2026-10-01"},
			"a-2": {ID: "a-2", S: "n-proj-beta", P: "depends_on", O: "n-svc-gw", ValidFrom: "2026-10-05"},
			"a-3": {ID: "a-3", S: "n-person-1", P: "owns", O: "n-proj-alpha", ValidFrom: "2026-10-02"},
		},
	}

	st := &store.State{
		Entries:    make(map[string]*entry.Entry, 520),
		ActiveDays: []string{"2026-11-28", "2026-11-29", "2026-11-30"},
		Graph:      g,
		Contacts: map[string]*entry.Contact{
			"person:eng-01": {
				Person:  "person:eng-01",
				Name:    "Engineer One",
				Aliases: []string{"工号一"},
			},
			"person:eng-02": {
				Person: "person:eng-02",
				Name:   "Engineer Two",
			},
		},
	}

	projects := []string{"AlphaGrid", "BetaQueue", "EdgeGateway", "CoreRouter", "LedgerSync"}
	zhTopics := []string{"校验和", "回滚策略", "分片缓存", "连接池", "快照压缩", "流水线门禁", "冷存储偏移", "索引重建"}
	enTopics := []string{"checksum", "rollback", "shard-cache", "conn-pool", "snapshot", "pipeline-gate", "cold-offset", "index-rebuild"}
	days := []string{"2026-10-15", "2026-11-01", "2026-11-12", "2026-11-20", "2026-11-28", "2026-11-29"}

	for i := 0; i < 500; i++ {
		id := fmt.Sprintf("idx-e-%04d", i)
		proj := projects[i%len(projects)]
		zh := zhTopics[i%len(zhTopics)]
		en := enTopics[(i*3)%len(enTopics)]
		day := days[i%len(days)]

		facet := entry.Workflow
		switch i % 6 {
		case 0:
			facet = entry.Interaction
		case 1:
			facet = entry.Tools
		case 2:
			facet = entry.World
		case 3:
			facet = entry.Judgement
		case 4:
			facet = entry.People
		}

		status := entry.Stable
		switch {
		case i%23 == 0:
			status = entry.Dormant
		case i%29 == 0:
			status = entry.Candidate
		case i%41 == 0:
			status = entry.Retired
		}

		e := &entry.Entry{
			ID:        id,
			Facet:     facet,
			Status:    status,
			Count:     1 + (i % 5),
			Kinds:     []string{entry.SrcChat},
			First:     "2026-10-01",
			Last:      day,
			Situation: fmt.Sprintf("在 %s 执行 %s 阶段", proj, zh),
			Choice:    fmt.Sprintf("优先校验 %s 并记录 %s 指标", en, zh),
		}

		switch {
		case i < 10:
			// Single-character and short-term coverage.
			e.Text = fmt.Sprintf("短词 闸 %s %s %d", proj, zh, i)
			e.Object = proj
		case i%17 == 0:
			// Categorized sensitive entry to exercise dynamic category gating.
			e.Text = fmt.Sprintf("%s 的分类记录 %s %s (%d)", proj, zh, en, i)
			e.Categories = []entry.Category{{Name: entry.CatRelationships, By: entry.ByUser}}
		case i%19 == 0:
			// Decision entries for supersede demotion parity.
			e.Facet = entry.World
			e.Type = "decision"
			e.Subject = proj
			e.Text = fmt.Sprintf("%s 决定采用新的 %s 与 %s 校验流程 #%d", proj, zh, en, i)
		case i%31 == 0:
			// Weak passing relation for dynamic date staleness parity.
			e.Facet = entry.World
			e.Predicate = "waiting_on"
			e.Subject = "Engineer One"
			e.Target = proj
			e.Text = fmt.Sprintf("Engineer One waiting_on %s regarding %s", proj, en)
		case i%43 == 0:
			// Ephemeral entry for dynamic recall TTL expiry parity.
			e.Facet = entry.World
			e.MemoryClass = entry.ClassEphemeral
			e.Object = proj
			e.Text = fmt.Sprintf("临时状态 %s 正在执行 %s 批次 #%d", proj, en, i)
		case i%37 == 0:
			// Private people inference entry.
			e.Facet = entry.People
			e.Person = "person:eng-01"
			e.Part = entry.PartInferred
			e.Inferred = true
			e.Categories = []entry.Category{{Name: entry.CatRelationships, By: entry.ByUser}}
			e.Text = fmt.Sprintf("推断 Engineer One 在 %s 偏好严格 %s", proj, zh)
		case i%13 == 0:
			// World skeleton relation anchored on graph entity.
			e.Facet = entry.World
			e.Predicate = "uses"
			e.Subject = proj
			e.Target = "EdgeGateway"
			e.Text = fmt.Sprintf("%s uses EdgeGateway for %s (%s)", proj, en, zh)
		default:
			e.Text = fmt.Sprintf("%s 服务必须先执行 %s (%s) 再推进发布批次 b%03d", proj, zh, en, i)
			e.Object = proj
			if i%5 == 0 {
				e.Subject = proj
				e.Impact.Object = en
			}
			if i%11 == 0 {
				e.Pinned = true
			}
			if i%15 == 0 {
				e.Person = "person:eng-02"
			}
		}

		if i%9 == 0 {
			e.Evidence = []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    "chats/team-eng",
				Day:    day,
				N:      2,
				Who:    entry.WhoSelf,
				Quote:  fmt.Sprintf("确认 %s 的 %s 规则", proj, zh),
			}}
		}
		st.Entries[id] = e
	}
	return st
}

func assertRecallResultsEqual(t *testing.T, q Query, want, got Result) {
	t.Helper()
	if got.Pool != want.Pool {
		t.Fatalf("query=%+v: Pool mismatch: got=%d want=%d", q, got.Pool, want.Pool)
	}
	if len(got.Hits) != len(want.Hits) {
		t.Fatalf("query=%+v: len(Hits) mismatch: got=%d want=%d", q, len(got.Hits), len(want.Hits))
	}
	for i := range want.Hits {
		wh, gh := want.Hits[i], got.Hits[i]
		if gh.ID != wh.ID || gh.Facet != wh.Facet || gh.Status != wh.Status || gh.Last != wh.Last ||
			gh.Text != wh.Text || gh.Hop != wh.Hop || gh.Via != wh.Via ||
			math.Abs(gh.Score-wh.Score) > 1e-12 ||
			!slices.Equal(gh.Cats, wh.Cats) ||
			!slices.Equal(gh.Kinds, wh.Kinds) ||
			!slices.Equal(gh.Quotes, wh.Quotes) {
			t.Fatalf("query=%+v: Hit[%d] mismatch:\ngot:  %+v\nwant: %+v", q, i, gh, wh)
		}
	}
	if len(got.Entities) != len(want.Entities) {
		t.Fatalf("query=%+v: len(Entities) mismatch: got=%d want=%d", q, len(got.Entities), len(want.Entities))
	}
	for i := range want.Entities {
		we, ge := want.Entities[i], got.Entities[i]
		if ge.Name != we.Name || ge.Type != we.Type ||
			!slices.Equal(ge.Quotes, we.Quotes) ||
			len(ge.Rules) != len(we.Rules) {
			t.Fatalf("query=%+v: Entity[%d] mismatch:\ngot:  %+v\nwant: %+v", q, i, ge, we)
		}
		for r := range we.Rules {
			if ge.Rules[r].ID != we.Rules[r].ID || ge.Rules[r].Text != we.Rules[r].Text {
				t.Fatalf("query=%+v: Entity[%d].Rule[%d] mismatch: got=%+v want=%+v", q, i, r, ge.Rules[r], we.Rules[r])
			}
		}
		if len(ge.Skeleton) != len(we.Skeleton) {
			t.Fatalf("query=%+v: Entity[%d] skeleton len mismatch: got=%d want=%d", q, i, len(ge.Skeleton), len(we.Skeleton))
		}
	}
}

func TestProbeYieldedRecall_IndexedParity(t *testing.T) {
	// The ranking this parity check repeats classifies entries with regexps, which the race detector slows about 30
	// times (over 4 minutes against under 10 seconds); scripts/ci.sh's limits step runs it without -race instead.
	if raceEnabled {
		t.Skip("race detector on: checked by scripts/ci.sh's limits step without -race")
	}
	st := buildParityRecallState()
	idx := NewIndex(st)
	if idx.BuildScans() != 1 {
		t.Fatalf("expected exactly 1 full scan in NewIndex, got %d", idx.BuildScans())
	}
	if len(idx.dynamicExpiryDocs) == 0 {
		t.Fatalf("expected non-empty dynamicExpiryDocs to exercise dynamic staleness and ephemeral TTL parity")
	}

	queries := []Query{
		{Text: "", Today: "2026-11-30"},
		{Text: "   ", Today: "2026-11-30"},
		{Text: "!!!---。。。", Today: "2026-11-30"},
		{Text: "闸", Today: "2026-11-30"},
		{Text: "a", Today: "2026-11-30"},
		{Text: "回滚", Today: "2026-11-30"},
		{Text: "AlphaGrid", Today: "2026-11-30"},
		{Text: "阿尔法网格", Today: "2026-11-30"},
		{Text: "BetaQueue 回滚策略", Today: "2026-11-30"},
		{Text: "EdgeGateway checksum", Today: "2026-11-30"},
		{Text: "CoreRouter 分片缓存", Today: "2026-11-30"},
		{Text: "LedgerSync cold-offset", Today: "2026-11-30"},
		{Text: "Engineer One", Today: "2026-11-30"},
		{Text: "工号一", Today: "2026-11-30"},
		{Text: "Engineer Two 快照压缩", Today: "2026-11-30"},
		{Text: "Lin Chen AlphaGrid", Today: "2026-11-30"},
		{Text: "流水线门禁 pipeline-gate", Today: "2026-11-30"},
		{Text: "冷存储偏移 索引重建", Today: "2026-11-30"},
		{Text: "连接池 conn-pool", Today: "2026-11-30", Limit: MostLimit},
		{Text: "校验和", Facets: []entry.Facet{entry.Tools, entry.Workflow}, Today: "2026-11-30"},
		{Text: "AlphaGrid 分类记录", Categories: []string{entry.CatRelationships}, Today: "2026-11-30"},
		{Text: "Engineer One 偏好", Categories: []string{entry.CatRelationships}, IncludePrivatePeople: true, Today: "2026-11-30"},
		{Text: "Engineer One waiting_on", Today: "2026-11-30"},
		{Text: "Engineer One waiting_on", Today: "2026-10-20"},
		{Text: "临时状态 正在执行", Today: "2026-10-20"},
		{Text: "临时状态 正在执行", Today: "2026-12-25"},
		{Text: "贝塔队列 校验和", Limit: 5, Today: "2026-11-30"},
		{Text: "发布批次 b042", Today: "2026-11-30"},
		{Text: "不存在的查询关键词 xyz999", Today: "2026-11-30"},
		{Text: "checksum/rollback:alpha", Today: "2026-11-30"},
		{Text: "索引", Facets: []entry.Facet{entry.Judgement}, Today: "2026-11-30"},
		{Text: "AlphaGrid", Limit: MostLimit, Today: "2026-11-30"},
	}

	if len(queries) < 30 {
		t.Fatalf("expected at least 30 parity queries, got %d", len(queries))
	}
	wantResults := make([]Result, len(queries))
	for i, q := range queries {
		want := Search(st, q)
		got := SearchWithIndex(idx, q)
		assertRecallResultsEqual(t, q, want, got)
		wantResults[i] = want
	}

	// Verify concurrent SearchWithIndex is race-free and deterministic.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for r := 0; r < 3; r++ {
				for i, q := range queries {
					if (i+worker+r)%2 != 0 {
						continue
					}
					got := SearchWithIndex(idx, q)
					if got.Pool != wantResults[i].Pool || len(got.Hits) != len(wantResults[i].Hits) {
						t.Errorf("concurrent mismatch on q=%q: got pool=%d hits=%d, want pool=%d hits=%d",
							q.Text, got.Pool, len(got.Hits), wantResults[i].Pool, len(wantResults[i].Hits))
						return
					}
					for k := range got.Hits {
						if got.Hits[k].ID != wantResults[i].Hits[k].ID || got.Hits[k].Text != wantResults[i].Hits[k].Text {
							t.Errorf("concurrent hit mismatch on q=%q[%d]", q.Text, k)
							return
						}
					}
				}
			}
		}(g)
	}
	wg.Wait()

	// Verify nil index and nil state behave identically.
	if r := SearchWithIndex(nil, Query{Text: "AlphaGrid"}); len(r.Hits) != 0 || r.Pool != 0 {
		t.Fatalf("nil index returned non-empty result: %+v", r)
	}
	if r := SearchWithIndex(NewIndex(nil), Query{Text: "AlphaGrid"}); len(r.Hits) != 0 || r.Pool != 0 {
		t.Fatalf("nil state index returned non-empty result: %+v", r)
	}
	// Ensure non-empty hits were actually exercised across the corpus.
	nonEmpty := 0
	for _, w := range wantResults {
		if len(w.Hits) > 0 && strings.TrimSpace(w.Hits[0].Text) != "" {
			nonEmpty++
		}
	}
	if nonEmpty < 20 {
		t.Fatalf("expected at least 20 queries with hits, got %d", nonEmpty)
	}
}
