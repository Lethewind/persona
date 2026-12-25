package kb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func stage1Doc(t *testing.T, dir, id, title, body string) string {
	t.Helper()
	rel := "docs/" + id + ".json"
	raw := fmt.Sprintf(`{"id":%q,"title":%q,"content":%q,"modified_at":"2026-01-02T03:04:05Z"}`,
		id, title, body)
	tierWrite(t, dir, rel, raw+"\n")
	path := filepath.Join(dir, rel)
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("age %s: %v", rel, err)
	}
	return rel
}

func stage1Engine(t *testing.T) (*Engine, string) {
	t.Helper()
	e, dir := tierTestEngine(t)
	_ = os.Remove(filepath.Join(dir, "README.md"))
	return e, dir
}

func stage1Index(t *testing.T, e *Engine) {
	t.Helper()
	updateIndex(t, e)
}

func stage1Logs(e *Engine) *[]string {
	logs := &[]string{}
	var mu sync.Mutex
	e.Logf = func(format string, args ...any) {
		mu.Lock()
		*logs = append(*logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	e.searchSlowAfter = -1
	return logs
}

func stage1LogText(logs *[]string) string {
	return strings.Join(*logs, "\n")
}

type stage1CoverageResult struct {
	text      string
	total     int
	hitCount  int
	ids       []string
	truncated bool
	alias     bool
	partial   bool
	reason    string
	cause     string
}

func stage1SearchCoverage(e *Engine, query string, skipPath func(string) bool) stage1CoverageResult {
	text, total, hitCount, ids, truncated, alias, partial, reason, cause, err :=
		e.SearchCoverageContextOutcome(context.Background(), query, "", false, 10, skipPath)
	if err != nil {
		return stage1CoverageResult{reason: "error", cause: err.Error()}
	}
	return stage1CoverageResult{text: text, total: total, hitCount: hitCount, ids: ids, truncated: truncated,
		alias: alias, partial: partial, reason: reason, cause: cause}
}

func TestStage1IndexExclusionNeverLeaksHiddenEntries(t *testing.T) {
	const query = "stageonecanaryterm"
	fields := []string{"files_total", "index_excluded", "stat_checked", "files_read", "hits", "matched_candidates"}

	type observed struct {
		result stage1CoverageResult
		values map[string]int
		calls  int64
	}
	run := func(t *testing.T, hiddenBody string, includeHidden bool) observed {
		e, dir := stage1Engine(t)
		stage1Doc(t, dir, "visible-ordinary", "Visible ordinary design note", "unrelated archive filler")
		var hiddenRel string
		if includeHidden {
			hiddenRel = stage1Doc(t, dir, "hidden-canary", "Hidden sensitive note", hiddenBody)
		}
		stage1Index(t, e)
		if f := e.searchFilter(words(query)); f == nil {
			t.Fatal("the synthetic index did not provide a query filter")
		}
		var calls atomic.Int64
		skip := func(rel string) bool {
			if strings.Contains(rel, "hidden-canary") {
				calls.Add(1)
				return true
			}
			return false
		}
		logs := stage1Logs(e)
		res := stage1SearchCoverage(e, query, skip)
		line := stage1LogText(logs)
		values := map[string]int{}
		for _, name := range fields {
			values[name] = slowField(t, line, name)
		}
		if res.reason != kbwire.SearchStopComplete || res.cause != kbwire.SearchCauseNone {
			t.Fatalf("stop = %s/%s, want complete/none", res.reason, res.cause)
		}
		if res.total != 0 || res.hitCount != 0 || len(res.ids) != 0 || res.truncated || res.partial {
			t.Fatalf("hidden or absent match changed coverage: %+v", res)
		}
		for _, private := range []string{"hidden-canary", hiddenRel, query} {
			if private != "" && strings.Contains(line, private) {
				t.Fatalf("slow log leaked %q: %s", private, line)
			}
		}
		return observed{result: res, values: values, calls: calls.Load()}
	}

	t.Run("index candidate denied by visibility", func(t *testing.T) {
		got := run(t, "the file contains "+query+" in its body", true)
		if got.calls != 1 {
			t.Fatalf("visibility calls = %d, want exactly the one non-excluded candidate", got.calls)
		}
		for _, name := range fields {
			if got.values[name] != 0 {
				t.Fatalf("%s = %d for a denied candidate, want 0", name, got.values[name])
			}
		}
	})
	t.Run("index excluded before visibility", func(t *testing.T) {
		got := run(t, "an unrelated hidden body", true)
		if got.calls != 0 {
			t.Fatalf("visibility calls = %d for an index-excluded hidden file, want 0", got.calls)
		}
		for _, name := range fields {
			if got.values[name] != 0 {
				t.Fatalf("%s = %d for an excluded hidden file, want 0", name, got.values[name])
			}
		}
	})
	t.Run("hidden file absent", func(t *testing.T) {
		got := run(t, "", false)
		for _, name := range fields {
			if got.values[name] != 0 {
				t.Fatalf("%s = %d without a hidden file, want 0", name, got.values[name])
			}
		}
	})
}

func TestStage1RPCIndexFirstDoesNotLeakHiddenCounts(t *testing.T) {
	const query = "stageonerpccanary"
	for _, matches := range []bool{true, false} {
		t.Run(fmt.Sprintf("matches=%v", matches), func(t *testing.T) {
			e, dir := stage1Engine(t)
			stage1Doc(t, dir, "visible-rpc", "Visible RPC note", "ordinary filler")
			body := "unrelated hidden filler"
			if matches {
				body = query + " inside the hidden body"
			}
			stage1Doc(t, dir, "hidden-rpc", "Hidden RPC note", body)
			stage1Index(t, e)
			var calls atomic.Int64
			skip := func(rel string) bool {
				if strings.Contains(rel, "hidden-rpc") {
					calls.Add(1)
					return true
				}
				return false
			}
			logs := stage1Logs(e)
			hits, reason, cause, err := e.SearchFilteredContextOutcome(context.Background(), query, false, 10, skip)
			if err != nil || len(hits) != 0 || reason != kbwire.SearchStopComplete || cause != kbwire.SearchCauseNone {
				t.Fatalf("hits=%d reason=%s cause=%s err=%v", len(hits), reason, cause, err)
			}
			line := stage1LogText(logs)
			for _, name := range []string{"files_total", "index_excluded", "stat_checked", "files_read", "hits", "matched_candidates"} {
				if got := slowField(t, line, name); got != 0 {
					t.Fatalf("%s = %d, want 0: %s", name, got, line)
				}
			}
			if matches && calls.Load() != 1 {
				t.Fatalf("non-excluded hidden candidate visibility calls = %d, want 1", calls.Load())
			}
			if !matches && calls.Load() != 0 {
				t.Fatalf("index-excluded hidden candidate visibility calls = %d, want 0", calls.Load())
			}
		})
	}
}

func TestStage1RequestReusesStatsAndInvalidatesOnMutation(t *testing.T) {
	e, dir := stage1Engine(t)
	stage1Doc(t, dir, "reuse-one", "Reuse note", "synthetic body")
	req := newSearchRequest(context.Background(), e, "", false, nil)
	req.prepare(nil)
	if len(req.fileStates) != 1 {
		t.Fatalf("file states = %d, want 1", len(req.fileStates))
	}
	st := fileTime{mod: 123, size: 456, ok: true}
	req.fileStates[0].st = st
	req.fileStates[0].path = searchPathAllowed
	req.prepare(nil)
	if req.didWalk {
		t.Fatal("unchanged request walked the directory again")
	}
	if req.fileStates[0].st != st || req.fileStates[0].path != searchPathAllowed {
		t.Fatal("same-generation verification state was not reused")
	}

	e.Store.bumpMutationVersion()
	req.prepare(nil)
	if !req.didWalk {
		t.Fatal("a Store mutation did not invalidate the directory snapshot")
	}
	if req.fileStates[0].st.ok || req.fileStates[0].path != searchPathUnknown {
		t.Fatal("mutation left stale verification state")
	}

	firstSnap := &searchSnap{}
	req.prepare(&searchFilter{snap: firstSnap})
	req.fileStates[0].st = st
	secondSnap := &searchSnap{}
	req.prepare(&searchFilter{snap: secondSnap})
	if req.fileStates[0].st.ok {
		t.Fatal("an index segment replacement reused the old stat verification")
	}
}

func TestStage1FallbackRoundsStatOnceAndKeepLargestTotal(t *testing.T) {
	e, dir := stage1Engine(t)
	const n = 40
	for i := 0; i < n; i++ {
		stage1Doc(t, dir, fmt.Sprintf("ordinary-%02d", i), fmt.Sprintf("Ordinary note %02d", i),
			"filler without the proximity pair")
	}
	stage1Doc(t, dir, "proximity-hit", "Proximity note", "copperleaf on the first line\nvioletstone on the next line")
	stage1Index(t, e)
	logs := stage1Logs(e)
	res := stage1SearchCoverage(e, "copperleaf violetstone", nil)
	if res.total == 0 || res.hitCount == 0 {
		t.Fatalf("proximity fallback did not return its hit: %+v", res)
	}
	if res.reason != kbwire.SearchStopComplete {
		t.Fatalf("reason = %s, want complete", res.reason)
	}
	line := stage1LogText(logs)
	if got := slowField(t, line, "stat_checked"); got < n+1 || got > n+2 {
		t.Fatalf("stat_checked = %d, want %d..%d: at most one stat per file plus the read-time stat for the uncached hit:\n%s", got, n+1, n+2, line)
	}
	if got := slowField(t, line, "files_total"); got != n+1 {
		t.Fatalf("files_total = %d, want the largest round %d, not a sum:\n%s", got, n+1, line)
	}
}

func TestStage1NoIndexInternalStatIsCounted(t *testing.T) {
	e, dir := stage1Engine(t)
	stage1Doc(t, dir, "no-index", "No index note", "stageonewithoutindex term")
	e.Store.search.broken.Store(true)
	if f := e.searchFilter(words("stageonewithoutindex")); f != nil {
		t.Fatal("broken index unexpectedly produced a filter")
	}
	logs := stage1Logs(e)
	res := stage1SearchCoverage(e, "stageonewithoutindex", nil)
	if res.hitCount != 1 || res.reason != kbwire.SearchStopComplete {
		t.Fatalf("result = %+v", res)
	}
	line := stage1LogText(logs)
	if got := slowField(t, line, "stat_checked"); got != 1 {
		t.Fatalf("stat_checked = %d, want the internal findCache.text stat (1):\n%s", got, line)
	}
	if got := slowField(t, line, "files_read"); got != 1 {
		t.Fatalf("files_read = %d, want 1:\n%s", got, line)
	}
}

func TestStage1IndexedAndUnindexedFallbackResultsMatch(t *testing.T) {
	e, dir := stage1Engine(t)
	stage1Doc(t, dir, "same-line", "Same line note", "cobalt and quartz on one line")
	stage1Doc(t, dir, "cross-line", "Cross line note", "copperleaf first\nvioletstone second")
	stage1Doc(t, dir, "or-first", "OR first", "flaxseed only here")
	stage1Doc(t, dir, "or-second", "OR second", "persimmon only here")
	stage1Doc(t, dir, "unrelated", "Unrelated", "ordinary filler")
	stage1Index(t, e)

	for _, query := range []string{
		"cobalt quartz",
		"copperleaf violetstone",
		"flaxseed persimmon",
		"wqxpjrv kdzzgtn",
	} {
		t.Run(query, func(t *testing.T) {
			indexed := stage1SearchCoverage(e, query, nil)
			e.Store.search.broken.Store(true)
			unindexed := stage1SearchCoverage(e, query, nil)
			e.Store.search.broken.Store(false)
			if indexed.reason == "error" || unindexed.reason == "error" {
				t.Fatalf("search errors: indexed=%+v unindexed=%+v", indexed, unindexed)
			}
			if !reflect.DeepEqual(indexed, unindexed) {
				t.Fatalf("indexed and unindexed results differ:\nindexed=%+v\nunindexed=%+v", indexed, unindexed)
			}
		})
	}
}

func TestStage1HitJSONDecodesOnceAndKeepsNarrowFallback(t *testing.T) {
	raw := `{"id":"doc-decode","title":"Visible title","modified_at":"2026-01-02T03:04:05Z","content":"body"}`
	var decoded hitJSON
	if _, ok := decoded.decode(raw); !ok {
		t.Fatal("valid Item did not decode")
	}
	if _, ok := decoded.decode(raw); !ok {
		t.Fatal("second shared decode failed")
	}
	if decoded.decodes != 1 {
		t.Fatalf("decode calls = %d, want 1", decoded.decodes)
	}

	bad := `{"id":"doc-decode","title":"","content":7,"modified_at":"2026-01-02T03:04:05Z"}`
	var fallback hitJSON
	if _, ok := fallback.decode(bad); ok {
		t.Fatal("malformed content unexpectedly decoded as a full Item")
	}
	if !isUntitledDocStubContentDecoded("docs/doc-decode.json", bad, &fallback) {
		t.Fatal("narrow stub fallback changed the previous answer")
	}
	s := &tieredScan{}
	at := s.hitRecency("docs/doc-decode.json", fileStat{}, bad, &fallback)
	want := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if !at.Equal(want) {
		t.Fatalf("fallback recency = %s, want %s", at, want)
	}
}
