package kb

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"pgregory.net/rapid"
)

func TestV2ParseFastLineRapidParity(t *testing.T) {
	fragments := []string{
		"a", "Z", "0", "9", " ", "_", "/", ".", "-", ":", "=", "(", ")",
		"aka", "AKA", "Aka", "alias", "ALIAS", "a.k.a", "A.K.A", "known as", "KNOWN AS", "codename", "Codename",
		"北", "极", "星", "用", "推", "名", "叫", "号", "称", "知", "识", "库",
		"·", "—", "‘", "’", "“", "”", "、", "。", "《", "》", "「", "」", "『", "』", "【", "】",
		"…", "，", "：", "（", "）", "Ａ", "Ｂ", "Ｖ２", "café", "cafe\u0301", "🙂",
	}

	rapid.Check(t, func(rt *rapid.T) {
		parts := rapid.SliceOfN(rapid.SampledFrom(fragments), 0, 16).Draw(rt, "parts")
		text := strings.Join(parts, "")
		needCount := rapid.Bool().Draw(rt, "needCount")

		lower, normal, lowerDiff, normDiff, tokenCount, mayPrivate, mayDecl := v2ParseFastLine(text, needCount)

		wantLower := fold(text)
		wantNormal := norm.NFKC.String(wantLower)
		if wantNormal != wantLower {
			wantNormal = strings.ToLower(wantNormal)
		}
		if lower != wantLower {
			rt.Fatalf("lower(%q) = %q, want %q", text, lower, wantLower)
		}
		if normal != wantNormal {
			rt.Fatalf("normal(%q) = %q, want %q", text, normal, wantNormal)
		}
		if lowerDiff != (wantLower != text) {
			rt.Fatalf("lowerDiff(%q) = %v, want %v", text, lowerDiff, wantLower != text)
		}
		if normDiff != (wantNormal != wantLower) {
			rt.Fatalf("normDiff(%q) = %v, want %v", text, normDiff, wantNormal != wantLower)
		}
		if needCount {
			wantCount := v2CountTokens(wantNormal)
			if tokenCount != wantCount {
				rt.Fatalf("tokenCount(%q) = %d, want %d (normal=%q)", text, tokenCount, wantCount, wantNormal)
			}
		}
		if PrivateProfileLine(text) && !mayPrivate {
			rt.Fatalf("PrivateProfileLine(%q) = true, but mayPrivate = false", text)
		}
		if len(v2Declarations(wantNormal)) > 0 && !mayDecl {
			rt.Fatalf("v2Declarations(%q) non-empty, but mayDecl = false", wantNormal)
		}
	})
}

func TestV2ParseFastLinePunctuationAndEllipsis(t *testing.T) {
	// Fast-pathed NFKC-invariant CJK punctuation keeps normDiff == false and zero-alloc lower == text.
	fastLine := "北极星·星云—‘单引’“双引”、句读。《书籍》「甲」『乙』【丙】"
	lower, normal, lowerDiff, normDiff, tokenCount, mayPrivate, mayDecl := v2ParseFastLine(fastLine, true)
	if lower != fastLine || normal != fastLine || lowerDiff || normDiff || mayPrivate || mayDecl {
		t.Fatalf("unexpected fast-path output for %q: lowerDiff=%v normDiff=%v mayPrivate=%v mayDecl=%v",
			fastLine, lowerDiff, normDiff, mayPrivate, mayDecl)
	}
	if want := v2CountTokens(normal); tokenCount != want {
		t.Fatalf("tokenCount = %d, want %d", tokenCount, want)
	}

	// Ellipsis (U+2026) and fullwidth ASCII must fall back to norm.NFKC so normDiff == true.
	for _, tc := range []struct {
		in, wantNorm string
	}{
		{"进度加载中…", "进度加载中..."},
		{"Ｖ２版本，发布：", "v2版本,发布:"},
	} {
		_, normal, _, normDiff, tokenCount, _, _ := v2ParseFastLine(tc.in, true)
		if normal != tc.wantNorm || !normDiff {
			t.Fatalf("v2ParseFastLine(%q) = (%q, normDiff=%v), want (%q, true)", tc.in, normal, normDiff, tc.wantNorm)
		}
		if want := v2CountTokens(normal); tokenCount != want {
			t.Fatalf("tokenCount(%q) = %d, want %d", tc.in, tokenCount, want)
		}
	}
}

func TestV2ParseFastLineCapitalizedAliases(t *testing.T) {
	for _, line := range []string{
		"Orion AKA Rigel",
		"Orion Alias Rigel",
		"Orion A.K.A. Rigel",
		"Orion Also Known As Rigel",
		"Orion Codename Rigel",
	} {
		_, normal, lowerDiff, normDiff, _, _, mayDecl := v2ParseFastLine(line, true)
		if !lowerDiff || normDiff || !mayDecl {
			t.Fatalf("line %q: lowerDiff=%v normDiff=%v mayDecl=%v, want true/false/true", line, lowerDiff, normDiff, mayDecl)
		}
		if pairs := v2Declarations(normal); len(pairs) == 0 {
			t.Fatalf("line %q: expected alias pairs from %q", line, normal)
		}
	}
	if _, _, _, _, _, _, mayDecl := v2ParseFastLine("Orion Known As Rigel", true); !mayDecl {
		t.Fatal("expected Known As to set mayDecl")
	}

	// Ordinary uppercase prose without alias triggers must not set mayDecl.
	_, _, lowerDiff, normDiff, _, _, mayDecl := v2ParseFastLine("Orion Roadmap Quarterly Review", true)
	if !lowerDiff || normDiff || mayDecl {
		t.Fatalf("non-alias uppercase prose set mayDecl=%v (lowerDiff=%v normDiff=%v)", mayDecl, lowerDiff, normDiff)
	}

	// End-to-end graph recall for capitalized alias.
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, filepath.Join(KindDoc, "aliases.md"), "Orion AKA Rigel\n")
	tierWrite(t, dir, filepath.Join(KindDoc, "notes.md"), "Rigel rollout completed\n")
	got := e.SearchTieredText("Orion", true, 10, nil)
	if !strings.Contains(got, "Rigel rollout completed") {
		t.Fatalf("expected SearchTieredText(\"Orion\") to recall alias Rigel, got:\n%s", got)
	}
}

func TestCodeIdentifierTokens(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"SearchTieredText", []string{"search", "tiered", "text"}},
		{"v2Snapshot", []string{"v2", "snapshot"}},
		{"v2Snapshot.ensureLex", []string{"v2", "snapshot", "ensure", "lex"}},
		{"server/internal/kb/search_v2_bm25.go", []string{"server", "internal", "kb", "search", "v2", "bm25", "go"}},
		{"TASK-4821", []string{"task", "4821"}},
		{"a/b/c.go", []string{"go"}},
		{"x_y", nil},
		{"iOS卡顿", []string{"ios", "卡顿"}},
		{"HTTPServer", []string{"http", "server"}},
		{"ｖ２＿ｇａｔｅｗａｙ", []string{"v2", "gateway"}},
		{"ｖ２．ｓｎａｐｓｈｏｔ", []string{"v2", "snapshot"}},
		{"ＴＡＳＫ－４８２１", []string{"task", "4821"}},
		{"ＳｅａｒｃｈＴｉｅｒｅｄＴｅｘｔ", []string{"search", "tiered", "text"}},
	}
	for _, tc := range cases {
		got := codeIdentifierTokens(tc.in)
		if !slices.Equal(got, tc.want) {
			t.Errorf("codeIdentifierTokens(%q) = %q, want %q", tc.in, got, tc.want)
		}
		for _, tok := range got {
			if len(tok) < 2 || utf8.RuneCountInString(tok) < 1 {
				t.Errorf("codeIdentifierTokens(%q) emitted short token %q", tc.in, tok)
			}
		}
	}
	if !hasCamelCase("SearchTieredText") || !hasCamelCase("v2Snapshot") || !hasCamelCase("HTTPServer") || !hasCamelCase("ＳｅａｒｃｈＴｉｅｒｅｄＴｅｘｔ") {
		t.Fatal("hasCamelCase missed CamelCase symbol")
	}
	if hasCamelCase("Orion") || hasCamelCase("ORION") || hasCamelCase("iOS") || hasCamelCase("TASK-4821") {
		t.Fatal("hasCamelCase false positive")
	}
}

func TestSearchTieredCodeIdentifierRecallAndPromotion(t *testing.T) {
	runSuite := func(t *testing.T, indexed bool) {
		e, dir := tierTestEngine(t)
		tierWrite(t, dir, filepath.Join(KindDoc, "code.md"),
			"Refactored Search Tiered Text and v2Snapshot::ensureLex for hybrid recall.\n"+
				"File search_v2_bm25.go handles tokenization.\n"+
				"Ticket TASK 4821 resolved the timeout in lark-oc_9f8e7d2a.\n"+
				"Allowed marker zqx_ok_rec_minutes stays visible.\n")
		tierWrite(t, dir, filepath.Join(KindChat, "chat-dev", "messages", "2026-03-01.md"),
			"2026-03-01 10:00 Alice: checked internal/kb/search_v2_bm25.go and oc_9f8e7d2a.\n")
		for i := range 8 {
			tierWrite(t, dir, filepath.Join(KindChat, "chat-noise-"+string(rune('a'+i)), "messages", "2026-02-01.md"),
				"2026-02-01 09:00 Bob: go ahead with task list and text note.\n")
		}
		if indexed {
			if err := ageFiles(dir, time.Hour); err != nil {
				t.Fatal(err)
			}
			if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
				t.Fatal(err)
			}
		}

		// 1. CamelCase query promotes and recalls spaced/reformatted full-token match even when indexed.
		repCamel := e.searchTiered("SearchTieredText", true, 10, nil)
		if !repCamel.Fallback || len(repCamel.Hits) == 0 || !strings.Contains(repCamel.Hits[0].Line, "Search Tiered Text") {
			t.Fatalf("indexed=%v SearchTieredText = fallback:%v mode:%d hits:%+v",
				indexed, repCamel.Fallback, repCamel.FallbackMode, repCamel.Hits)
		}

		// 2. Dotted CamelCase path/symbol.
		repDot := e.searchTiered("v2Snapshot.ensureLex", true, 10, nil)
		if !repDot.Fallback || len(repDot.Hits) == 0 || !strings.Contains(repDot.Hits[0].Line, "ensureLex") {
			t.Fatalf("indexed=%v v2Snapshot.ensureLex = fallback:%v hits:%+v", indexed, repDot.Fallback, repDot.Hits)
		}

		// 3. Full repo path matches partial/basename path without returning single-token "go" noise first.
		repPath := e.searchTiered("server/internal/kb/search_v2_bm25.go", true, 10, nil)
		if !repPath.Fallback || len(repPath.Hits) == 0 || !strings.Contains(repPath.Hits[0].Line, "search_v2_bm25.go") {
			t.Fatalf("indexed=%v path query = fallback:%v hits:%+v", indexed, repPath.Fallback, repPath.Hits)
		}

		// 4. Hyphenated ID matches spaced form via fallback.
		repTask := e.searchTiered("TASK-4821", true, 10, nil)
		if !repTask.Fallback || len(repTask.Hits) == 0 || !strings.Contains(repTask.Hits[0].Line, "TASK 4821") {
			t.Fatalf("indexed=%v TASK-4821 = fallback:%v mode:%d hits:%+v",
				indexed, repTask.Fallback, repTask.FallbackMode, repTask.Hits)
		}

		// 5. Missing ID must NEVER report Fallback == false with hits.
		repMissing := e.searchTiered("TASK-9999", true, 10, nil)
		if len(repMissing.Hits) > 0 && !repMissing.Fallback {
			t.Fatalf("indexed=%v missing TASK-9999 reported Fallback == false with hits: %+v", indexed, repMissing.Hits)
		}

		// 5b. Missing snake_case identifier must not match partial 2/4 token overlap (zqx_ok_rec_minutes).
		if outLeak := e.SearchTieredText("zqx_leak_rec_deleted", true, 10, nil); outLeak != "" {
			t.Fatalf("indexed=%v SearchTieredText(\"zqx_leak_rec_deleted\") falsely matched:\n%s", indexed, outLeak)
		}
		// 6. Chat/entity ID with '-' and '_' recalls target substring.
		repID := e.searchTiered("lark-oc_9f8e7d2a", true, 10, nil)
		if len(repID.Hits) == 0 || !strings.Contains(repID.Hits[0].Line, "oc_9f8e7d2a") {
			t.Fatalf("indexed=%v lark-oc_9f8e7d2a = fallback:%v hits:%+v", indexed, repID.Fallback, repID.Hits)
		}

		// 7. 1-char path segments in a/b/QuxMissingSymbol must not defeat .search/ index pruning
		// (noise files contain 'a' and 'b' via "ahead" and "bob", so 1-char tokens would match all 10 files).
		tokensAB := codeIdentifierTokens("a/b/QuxMissingSymbol")
		if !slices.Equal(tokensAB, []string{"qux", "missing", "symbol"}) {
			t.Fatalf("codeIdentifierTokens(a/b/QuxMissingSymbol) = %q", tokensAB)
		}
		if indexed {
			base := tieredScan{engine: e, ctx: context.Background(), limit: 10, entityCap: 3}
			plan := base.plan(searchReport{Query: "a/b/QuxMissingSymbol", Words: words("a/b/QuxMissingSymbol")}, nil)
			for _, term := range plan.terms {
				if len(term) < 2 {
					t.Fatalf("plan.terms leaked 1-char token %q: %q", term, plan.terms)
				}
			}
			cold := &Engine{Store: e.Store}
			before := cold.find.reads.Load()
			rep := cold.searchTieredCoveredWithScrub(context.Background(), nil, "a/b/QuxMissingSymbol", "", true, 10, nil, nil, true)
			if len(rep.Hits) != 0 {
				t.Fatalf("unexpected hits for absent a/b/QuxMissingSymbol: %+v", rep.Hits)
			}
			if reads := cold.find.reads.Load() - before; reads != 0 {
				t.Fatalf("1-char segments defeated index pruning: read %d files (want 0)", reads)
			}
		}
	}

	t.Run("unindexed", func(t *testing.T) { runSuite(t, false) })
	t.Run("indexed", func(t *testing.T) { runSuite(t, true) })

	// 8. Streaming early-exit preserved when len(andHits) >= limit for _/@:- and CamelCase queries.
	t.Run("streaming_early_exit", func(t *testing.T) {
		e, dir := tierTestEngine(t)
		for i := range 12 {
			date := time.Date(2026, 3, 1+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
			tierWrite(t, dir, filepath.Join(KindChat, "chat-fast-"+string(rune('a'+i)), "messages", date+".md"),
				"2026-03-01 10:00 Alice: SearchTieredText and TASK-4821 hit.\n")
		}
		for _, q := range []string{"SearchTieredText", "TASK-4821"} {
			rep := e.searchTiered(q, true, 3, nil)
			if rep.Fallback || rep.Hybrid || len(rep.Hits) != 3 {
				t.Fatalf("query %q: fallback=%v hybrid=%v hits=%d, want non-fallback non-hybrid 3 hits",
					q, rep.Fallback, rep.Hybrid, len(rep.Hits))
			}
		}
	})
	// 9. Fullwidth NFKC compound identifier queries must match ASCII docs (indexed and unindexed).
	t.Run("fullwidth_nfkc_identifiers", func(t *testing.T) {
		for _, indexed := range []bool{false, true} {
			e, dir := tierTestEngine(t)
			tierWrite(t, dir, filepath.Join(KindDoc, "fw1.md"), "service v2_gateway timeout config\n")
			tierWrite(t, dir, filepath.Join(KindDoc, "fw2.md"), "module v2.snapshot initialized\n")
			tierWrite(t, dir, filepath.Join(KindDoc, "fw3.md"), "resolved TASK-4821 on main\n")
			tierWrite(t, dir, filepath.Join(KindDoc, "fw4.md"), "Search Tiered Text guide\n")
			if indexed {
				if err := ageFiles(dir, time.Hour); err != nil {
					t.Fatal(err)
				}
				if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			for _, tc := range []struct {
				query, want string
			}{
				{"ｖ２＿ｇａｔｅｗａｙ", "service v2_gateway timeout config"},
				{"ｖ２．ｓｎａｐｓｈｏｔ", "module v2.snapshot initialized"},
				{"ＴＡＳＫ－４８２１", "resolved TASK-4821 on main"},
				{"ＳｅａｒｃｈＴｉｅｒｅｄＴｅｘｔ", "Search Tiered Text guide"},
			} {
				out := e.SearchTieredText(tc.query, true, 10, nil)
				if !strings.Contains(out, tc.want) {
					t.Fatalf("indexed=%v SearchTieredText(%q) = %q, want substring %q", indexed, tc.query, out, tc.want)
				}
			}
		}
	})
}

func TestSearchTieredParticleSplitLongCJKPhrase(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, filepath.Join(KindDoc, "cjk1.md"), "这篇文档总结了知识库的检索优化方案。\n")
	tierWrite(t, dir, filepath.Join(KindDoc, "cjk2.md"), "重点讨论了性能的瓶颈与分析过程。\n")

	for _, tc := range []struct {
		query, want string
	}{
		{"知识库检索优化", "知识库的检索优化"},
		{"性能瓶颈分析", "性能的瓶颈与分析"},
	} {
		rep := e.searchTiered(tc.query, true, 10, nil)
		if !rep.Fallback || rep.FallbackMode != fallbackProximity || len(rep.Hits) == 0 {
			t.Fatalf("query %q: fallback=%v mode=%d hits=%+v, want proximity fallback hit",
				tc.query, rep.Fallback, rep.FallbackMode, rep.Hits)
		}
		if !strings.Contains(rep.Hits[0].Line, tc.want) {
			t.Fatalf("query %q: top hit %q does not contain %q", tc.query, rep.Hits[0].Line, tc.want)
		}
	}
}

func TestCodeIdentifierOverflowFallback(t *testing.T) {
	e, dir := tierTestEngine(t)
	const path = "docs/overflow.md"
	const line = "Search Tiered Text"
	// Only the overflow file contains the decomposed identifier.
	tierWrite(t, dir, path, strings.Repeat("x", v2MaxBytes+1)+"\n"+line)
	tierWrite(t, dir, "docs/other.md", "unrelated notes")

	for _, query := range []string{"SearchTieredText", "SearchTiered-Text"} {
		got := e.searchTiered(query, true, 10, nil)
		if !got.Fallback || got.FallbackMode != fallbackProximity || len(got.Hits) != 1 ||
			got.Hits[0].Path != path || got.Hits[0].Line != line {
			t.Errorf("%s: want decomposed overflow hit, got %+v", query, got)
		}
	}
}

func TestCodeIdentifierRelaxedWindow(t *testing.T) {
	// No four-line proximity block covers all terms. Only the middle
	// line sees both endpoints in its five-line relaxed window.
	const body = "abc\ngap\ndef\ngap\nghi"
	const overflow = "docs/overflow.md"
	for _, tc := range []struct {
		name  string
		paths []string
	}{
		{"resident", []string{"docs/one.md"}},
		{"overflow", []string{overflow}},
		{"resident_and_overflow", []string{"docs/one.md", overflow}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, dir := tierTestEngine(t)
			for _, path := range tc.paths {
				text := body
				if path == overflow {
					text += "\n" + strings.Repeat("x", v2MaxBytes+1)
				}
				tierWrite(t, dir, path, text)
			}
			coverage := &searchCoverage{maxCount: 10}
			got := e.searchTieredCovered(t.Context(), coverage, "abc-def-ghi", "", true, 10, nil)
			if !got.Fallback || got.FallbackMode != fallbackRelaxedOR || len(got.Hits) != len(tc.paths) || coverage.total != len(tc.paths) {
				t.Fatalf("want one relaxed hit per file, got %+v, coverage=%d", got, coverage.total)
			}
			if tc.paths[0] == overflow && !got.Hybrid {
				t.Error("hybrid filtering dropped the scored overflow window")
			}
			for _, path := range tc.paths {
				if !slices.ContainsFunc(got.Hits, func(h tieredHit) bool {
					return h.Path == path && h.Line == "def" && h.WordHits == 1 && h.WindowHits == 3
				}) {
					t.Errorf("missing middle line in %s: %+v", path, got.Hits)
				}
			}
		})
	}
}
