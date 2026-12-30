package kb

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestV2FusionRRFDominanceOverAdditiveRelaxed(t *testing.T) {
	// Construct a snapshot where:
	// - Row 1 ("Rigel alpha"): matches graph alias ("orion"->"rigel") + BM25/relaxed "alpha"
	// - Row 2 ("alpha beta ..."): matches 2 common relaxed terms ("alpha", "beta") with weak BM25.
	// Previously additive subScore gave Row 2 2*(1/61) from relaxed + 1/61 from lex = 3/61,
	// beating Row 1. With bounded RRF scaling, Row 2 receives <= 2/(rrfK+1) and Row 1 wins.
	x := sampleSnap([]rankSample{
		{path: "docs/aliases.md", text: "Orion aka Rigel"},
		{path: "docs/target.md", text: "Rigel alpha"},
		{path: "docs/noise.md", text: "alpha beta filler one two three four five"},
		{path: "docs/filler1.md", text: "alpha beta"},
		{path: "docs/filler2.md", text: "beta"},
	})
	x.build()

	relaxed := []string{"orion", "alpha", "beta"}
	scores := x.rank("orion alpha beta", relaxed, nil, false)

	targetScore := scores.get(1)
	noiseScore := scores.get(2)
	if targetScore == 0 || noiseScore == 0 {
		t.Fatalf("expected nonzero scores for target=%v and noise=%v", targetScore, noiseScore)
	}
	maxRelaxedContribution := 1.0 / (rrfK + 1)
	if noiseScore > 2*maxRelaxedContribution+1e-9 {
		t.Fatalf("additive relaxed inflation detected: noiseScore=%v > 2/(rrfK+1)=%v", noiseScore, 2*maxRelaxedContribution)
	}
	if targetScore <= noiseScore {
		t.Fatalf("expected BM25+graph target (%v) to beat noisy relaxed collision (%v)", targetScore, noiseScore)
	}
}

func TestV2FusionRelaxedMatchesNFKC(t *testing.T) {
	x := sampleSnap([]rankSample{
		{path: "docs/fullwidth.md", text: "Ｖ２ Release notes"},
		{path: "docs/ascii.md", text: "v2 release notes"},
	})
	x.build()

	for _, query := range []string{"v2 missing", "Ｖ２ missing"} {
		scores := x.rank(query, words(query), nil, false)
		if scores.get(0) == 0 || scores.get(1) == 0 {
			t.Fatalf("query=%q failed to score NFKC/ASCII rows: row0=%v row1=%v", query, scores.get(0), scores.get(1))
		}
	}
}

func TestV2FusionExactCompoundTokenPriority(t *testing.T) {
	cases := []struct {
		name      string
		query     string
		relaxed   []string
		intact    string
		collision string
	}{
		{
			name:      "snake_case_identifier",
			query:     "api_v2_gateway missing",
			relaxed:   []string{"api_v2_gateway", "api", "v2", "gateway", "missing"},
			intact:    "api_v2_gateway handler failed",
			collision: "# api v2 gateway api v2",
		},
		{
			name:      "file_path",
			query:     "server/internal/kb/search_v2.go missing",
			relaxed:   []string{"server/internal/kb/search_v2.go", "server", "internal", "kb", "search", "v2", "go", "missing"},
			intact:    "edited server/internal/kb/search_v2.go today",
			collision: "# server internal kb search v2 go",
		},
		{
			name:      "issue_id_hyphen",
			query:     "TASK-4821 missing",
			relaxed:   []string{"task-4821", "task", "4821", "missing"},
			intact:    "resolved TASK-4821 on main",
			collision: "# task 4821 task 4821",
		},
		{
			name:      "mixed_script_compound",
			query:     "iOS卡顿 missing",
			relaxed:   []string{"ios", "卡顿", "missing"},
			intact:    "排查iOS卡顿问题",
			collision: "# iOS 性能 卡顿 分析",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := sampleSnap([]rankSample{
				{path: "docs/collision.md", text: tc.collision},
				{path: "docs/intact.md", text: tc.intact},
			})
			x.build()

			scores := x.rank(tc.query, tc.relaxed, nil, false)
			if scores.get(1) <= scores.get(0) {
				t.Fatalf("intact compound (%v) must outrank split-token collision (%v)", scores.get(1), scores.get(0))
			}
		})
	}
}

func TestV2FusionDerivedHeadingPropagation(t *testing.T) {
	t.Run("existing_body_match_prevents_zero_evidence_promotion", func(t *testing.T) {
		raw := "# Apollo\n- lunch menu\n- Apollo rollout Friday\n- unrelated dinner\n"
		p := &v2Parsed{
			raw:   raw,
			lines: make([]v2Line, strings.Count(raw, "\n")+1),
		}
		if !p.parse("projects/apollo/summary.md") {
			t.Fatal("parse failed")
		}
		x := &v2Snapshot{
			files: []v2File{{rel: "projects/apollo/summary.md", parsed: p, first: 0, end: 4}},
			rows: []v2Row{
				{fileIdx: 0, lineIdx: 0},
				{fileIdx: 0, lineIdx: 1},
				{fileIdx: 0, lineIdx: 2},
				{fileIdx: 0, lineIdx: 3},
			},
		}
		x.build()

		scores := x.rank("apollo", []string{"apollo"}, nil, false)
		headingScore := scores.get(0)
		bodyMatchScore := scores.get(2)
		if headingScore <= 0 || bodyMatchScore <= 0 {
			t.Fatalf("expected positive heading (%v) and body match (%v) scores", headingScore, bodyMatchScore)
		}
		if scores.get(1) != 0 || scores.get(3) != 0 {
			t.Fatalf("zero-evidence body lines must remain 0: line1=%v line3=%v", scores.get(1), scores.get(3))
		}
		if _, ok := scores.sparse[1]; ok {
			t.Fatal("zero-evidence body line 1 inserted into scores.sparse")
		}
		if _, ok := scores.sparse[3]; ok {
			t.Fatal("zero-evidence body line 3 inserted into scores.sparse")
		}
		// Base RRF without heading boost is at most 1/(rrfK+1) here; heading bonus <= 0.25 * headingScore.
		maxExpected := 1/(rrfK+1) + 0.25*headingScore
		if bodyMatchScore > maxExpected+1e-12 {
			t.Fatalf("body reinforcement exceeded 0.25*headingScore cap: got %v > %v", bodyMatchScore, maxExpected)
		}
	})

	t.Run("heading_only_match_reaches_immediate_sibling_at_quarter_scale", func(t *testing.T) {
		rawDerived := "# Apollo\nfirst sibling line\nsecond unrelated line\nthird unrelated line\n"
		pDerived := &v2Parsed{
			raw:   rawDerived,
			lines: make([]v2Line, strings.Count(rawDerived, "\n")+1),
		}
		rawDirect := "Apollo direct hit\n"
		pDirect := &v2Parsed{
			raw:   rawDirect,
			lines: make([]v2Line, strings.Count(rawDirect, "\n")+1),
		}
		if !pDerived.parse("projects/apollo/summary.md") || !pDirect.parse("docs/direct.md") {
			t.Fatal("parse failed")
		}
		x := &v2Snapshot{
			files: []v2File{
				{rel: "projects/apollo/summary.md", parsed: pDerived, first: 0, end: 4},
				{rel: "docs/direct.md", parsed: pDirect, first: 4, end: 5},
			},
			rows: []v2Row{
				{fileIdx: 0, lineIdx: 0},
				{fileIdx: 0, lineIdx: 1},
				{fileIdx: 0, lineIdx: 2},
				{fileIdx: 0, lineIdx: 3},
				{fileIdx: 1, lineIdx: 0},
			},
		}
		x.build()

		scores := x.rank("apollo", []string{"apollo"}, nil, false)
		headingScore := scores.get(0)
		siblingScore := scores.get(1)
		directScore := scores.get(4)
		if math.Abs(siblingScore-0.25*headingScore) > 1e-12 {
			t.Fatalf("immediate sibling score=%v, want 0.25*headingScore=%v", siblingScore, 0.25*headingScore)
		}
		if siblingScore >= directScore {
			t.Fatalf("zero-evidence sibling (%v) must rank strictly below direct match (%v)", siblingScore, directScore)
		}
		if scores.get(2) != 0 || scores.get(3) != 0 {
			t.Fatalf("non-immediate body lines must not be flooded: line2=%v line3=%v", scores.get(2), scores.get(3))
		}
	})
}

func TestV2FusionMultiTermNoiseCutoff(t *testing.T) {
	x := sampleSnap([]rankSample{
		{path: "docs/strong.md", text: "知识库检索模块"},
		{path: "docs/noise.md", text: "不知道今天怎么优化了"}, // shares chars '知' and '化' (and '优' if present), 0 bigrams with 知识库检索
	})
	x.build()

	// "知识库检索性能" -> q.terms has 5 bigrams (>= 3). Strong bigram hit exists in row 0.
	// Row 1 ("不知道今天怎么优化了") only shares single characters '知' + '优'/'化', 0 bigrams.
	scores := x.rank("知识库检索性能", []string{"知识", "识库", "库检", "检索", "索性", "性能"}, nil, false)
	if scores.get(0) <= 0 {
		t.Fatalf("expected strong bigram row 0 to score > 0, got %v", scores.get(0))
	}
	if scores.get(1) != 0 {
		t.Fatalf("expected unigram-only noise row 1 to be filtered out, got %v", scores.get(1))
	}
}

func TestV2FusionOverflowVsResidentRRFScale(t *testing.T) {
	e, dir := tierTestEngine(t)
	const old = "chats/old/messages/2001-01-01.md"
	// Resident 1-term hits in both a derived summary (with # heading) and a chat line.
	tierWrite(t, dir, "projects/recent/summary.md", "# alpha\nrecent alpha summary\n")
	tierWrite(t, dir, "chats/recent/messages/2026-01-01.md", "alpha single term chat\n")
	// Overflow file matching 2 terms ("alpha" and "beta") in !strict fallback mode
	// for a 3-term query "alpha beta gamma".
	tierWrite(t, dir, old, "alpha beta matched in overflow\n"+strings.Repeat("filler\n", v2MaxRows))
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	updateIndex(t, e)

	rep := e.searchTiered("alpha beta gamma", true, 10, nil)
	if !rep.Fallback || len(rep.Hits) == 0 {
		t.Fatalf("expected fallback hits, got %+v", rep)
	}
	if rep.Hits[0].Path != old || rep.Hits[0].WordHits != 2 {
		t.Fatalf("expected 2-term overflow hit %s to rank first above 1-term resident hits, got top=%+v (all=%+v)",
			old, rep.Hits[0], rep.Hits)
	}
	for _, h := range rep.Hits {
		if h.Path == "projects/recent/summary.md" && h.Score >= rep.Hits[0].Score {
			t.Fatalf("1-term resident hit (%+v) dominated 2-term overflow hit (%+v)", h, rep.Hits[0])
		}
	}
}

func TestV2FusionFallbackProximityLowerBufParity(t *testing.T) {
	e, dir := tierTestEngine(t)
	// Pure lowercase/CJK file => p.lowerBuf == ""
	tierWrite(t, dir, "projects/lower/summary.md", "cobalt milestone\n预算审批通过\n")
	// Mixed-case file => p.lowerBuf != ""
	tierWrite(t, dir, "projects/mixed/summary.md", "Cobalt milestone\n预算审批通过\n")
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}

	rep := e.searchTiered("cobalt 预算", false, 10, nil)
	if !rep.Fallback || rep.FallbackMode != fallbackProximity {
		t.Fatalf("expected fallbackProximity, got fallback=%v mode=%d hits=%+v", rep.Fallback, rep.FallbackMode, rep.Hits)
	}
	var gotPaths []string
	for _, h := range rep.Hits {
		gotPaths = append(gotPaths, h.Path)
		if !strings.Contains(strings.ToLower(h.Line), "cobalt") || !strings.Contains(h.Line, "预算") {
			t.Fatalf("unexpected proximity snippet: %+v", h)
		}
	}
	slices.Sort(gotPaths)
	want := []string{"projects/lower/summary.md", "projects/mixed/summary.md"}
	if !slices.Equal(gotPaths, want) {
		t.Fatalf("proximity paths=%v, want %v", gotPaths, want)
	}
}

func TestV2FusionFullwidthNFKCQuery(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "docs/gateway.md", "service v2_gateway timeout\n")
	tierWrite(t, dir, "docs/issue.md", "resolved TASK-4821 on main\n")
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}

	gotGW := e.SearchTieredText("ｖ２＿ｇａｔｅｗａｙ", true, 10, nil)
	if !strings.Contains(gotGW, "v2_gateway") {
		t.Fatalf("fullwidth NFKC query missed ASCII doc: %q", gotGW)
	}
	gotTask := e.SearchTieredText("ＴＡＳＫ－４８２１", true, 10, nil)
	if !strings.Contains(gotTask, "TASK-4821") {
		t.Fatalf("fullwidth NFKC query missed TASK-4821 doc: %q", gotTask)
	}
	// Verify appendMatches assigns WordHits > 0 on NFKC fallback matches.
	rep := e.searchTiered("ｖ２＿ｇａｔｅｗａｙ", true, 10, nil)
	if len(rep.Hits) == 0 {
		t.Fatal("expected hits for fullwidth NFKC query")
	}
	for _, h := range rep.Hits {
		if h.WordHits == 0 {
			t.Fatalf("expected WordHits > 0 for NFKC match %+v", h)
		}
	}

	e2, dir2 := tierTestEngine(t)
	tierWrite(t, dir2, "docs/fullwidth.md", "Ｖ２＿ＧＡＴＥＷＡＹ handler\n")
	if err := ageFiles(dir2, time.Hour); err != nil {
		t.Fatal(err)
	}
	// A plain identifier with an underscore can stay on the streaming path.
	// Exercise the hybrid scorer independently of the promotion policy.
	const query = "v2_gateway"
	report := searchReport{Query: query, Words: words(query)}
	got, ok := e2.searchHybrid(t.Context(), e2.Store.search.purgeEpoch.Load(), report, nil, "", true, 10, nil, nil)
	if !ok || len(got.Hits) == 0 || got.Hits[0].WordHits == 0 || !strings.Contains(got.Hits[0].Line, "Ｖ２＿ＧＡＴＥＷＡＹ") {
		t.Fatalf("ASCII query missed the normalized hybrid match: %+v", got.Hits)
	}
}

func TestV2FusionThreeTermResidentBeatsTwoTermOverflow(t *testing.T) {
	e, dir := tierTestEngine(t)
	const resident = "docs/resident3.md"
	const overflow = "chats/old/messages/2001-01-01.md"
	tierWrite(t, dir, resident, "alpha beta gamma matched three terms\n")
	tierWrite(t, dir, overflow, "alpha beta matched two terms\n"+strings.Repeat("filler\n", v2MaxRows))
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	updateIndex(t, e)

	rep := e.searchTiered("alpha beta gamma delta", true, 10, nil)
	if !rep.Fallback || len(rep.Hits) < 2 {
		t.Fatalf("expected fallback hits from resident and overflow, got %+v", rep)
	}
	if rep.Hits[0].Path != resident || rep.Hits[0].WordHits != 3 {
		t.Fatalf("expected 3-term resident hit %s to rank above 2-term overflow hit, got top=%+v (all=%+v)",
			resident, rep.Hits[0], rep.Hits)
	}
	if rep.Hits[1].Path != overflow || rep.Hits[1].WordHits != 2 {
		t.Fatalf("expected 2-term overflow hit %s second, got %+v", overflow, rep.Hits[1])
	}
}
