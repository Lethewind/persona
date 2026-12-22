package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func scanProg(steps ...map[string]string) SearchProgram {
	var p SearchProgram
	for _, a := range steps {
		p.Steps = append(p.Steps, StepSpec{Op: "scan_sessions", Args: a})
	}
	return p
}

func convSession(id, user, assistant string, at time.Time) *SessionRecord {
	return &SessionRecord{SessionID: id, Project: "p", Title: id, UpdatedAt: at, Turns: []SessionTurn{
		{Line: 1, Role: "user", Text: user},
		{Line: 2, Role: "assistant", Text: assistant},
	}}
}

func TestNegativeOnlyAndPunctuationQueries(t *testing.T) {
	sessions := []*SessionRecord{
		convSession("s-foo", "this mentions foo", "ok", t0),
		convSession("s-arrow", "a closure x => x + 1", "and a::path", t0),
		convSession("s-plain", "nothing special", "ok", t0),
	}
	run := func(query string) []string {
		res := executeSessions(nil, sessions, statsOf(sessions), scanProg(map[string]string{"query": query}), t0)
		ids := hitIDs(res)
		slices.Sort(ids)
		return ids
	}
	if got := run("-foo"); !slices.Equal(got, []string{"s-arrow", "s-plain"}) {
		t.Fatalf("a -term alone must still leave out the sessions holding it: %v", got)
	}
	for _, q := range []string{"=>", "::"} {
		if terms := parseQueryTerms(q).Terms; !slices.Equal(terms, []string{q}) {
			t.Fatalf("%q must be searched literally: %v", q, terms)
		}
		if got := run(q); !slices.Equal(got, []string{"s-arrow"}) {
			t.Fatalf("%q must match as a substring, not list everything: %v", q, got)
		}
	}
	// A word with letters keeps its usual terms.
	if terms := parseQueryTerms("foo =>").Terms; !slices.Equal(terms, []string{"foo"}) {
		t.Fatalf("literal fallback only when nothing else is searchable: %v", terms)
	}
}

func TestHintsFuseOnlyIntoTheirQuery(t *testing.T) {
	sessions := []*SessionRecord{
		convSession("s-hinted", "unrelated words", "more of them", t0),
		convSession("s-alpha", "alpha here", "ok", t0),
		convSession("s-beta", "beta here", "ok", t0),
	}
	st := &State{semActive: true, semHints: map[string]semHint{"s-hinted": {SessionID: "s-hinted", Sim: 0.9, Line: 1}}}
	// The hints were found for "alpha" (the first step); the semantic second step searches "beta".
	prog := scanProg(map[string]string{"query": "alpha"}, map[string]string{"query": "beta", "mode": modeSemantic})
	res := executeSessions(st, sessions, statsOf(sessions), prog, t0)
	ids := hitIDs(res)
	if !slices.Contains(ids, "s-beta") {
		t.Fatalf("a step with another query must not use the hints (and so rank by keywords): %v", ids)
	}
	n := 0
	for _, id := range ids {
		if id == "s-hinted" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the hinted session belongs to the first step only: %v", ids)
	}
	// The keyword step of another query is not scaled down to the hybrid weight either.
	plain := executeSessions(nil, sessions, statsOf(sessions), scanProg(map[string]string{"query": "beta"}), t0)
	for _, h := range res.Hits {
		if h.SessionID == "s-beta" && h.Score != plain.Hits[0].Score {
			t.Fatalf("unfused step must score as lexical: %v vs %v", h.Score, plain.Hits[0].Score)
		}
	}
}

func TestVectorSearchScopeErrorsBeforeTopN(t *testing.T) {
	e := hashEmbedder{dim: hashDim}
	idx := openVectorIndex("", e)
	var set sessionSet
	for i := range vecTopSessions + 20 {
		set.Sessions = append(set.Sessions, convSession(fmt.Sprintf("s-%03d", i), "database timeout", "retry the database timeout", t0))
	}
	errSess := convSession("s-err", "database timeout while migrating schemas and other unrelated words", "failed", t0)
	errSess.ErrorCount = 1
	set.Sessions = append(set.Sessions, errSess)
	if err := idx.refresh(context.Background(), []sessionSet{set}); err != nil {
		t.Fatal(err)
	}
	qv, _ := e.Embed(context.Background(), []string{"database timeout"})
	name := func(string) string { return "" }
	all, _ := idx.search(qv[0], vecFilter{}, name, nil)
	if _, ok := all[""]["s-err"]; ok {
		t.Skip("the error session made the unfiltered top N; the test needs it pushed out")
	}
	_, f, ok := semanticQuery(scanProg(map[string]string{"query": "database timeout", "scope": "errors"}), t0)
	if !ok || !f.errorsOnly {
		t.Fatalf("scope=errors must reach the vector filter: %+v", f)
	}
	errs, _ := idx.search(qv[0], f, name, nil)
	if _, ok := errs[""]["s-err"]; !ok || len(errs[""]) != 1 {
		t.Fatalf("the top N must be taken over the sessions with errors: %v", errs)
	}
}

// flakyEmbedder fails any request holding a poisoned text.
type flakyEmbedder struct {
	hashEmbedder
	calls atomic.Int32
}

func (f *flakyEmbedder) ID() string { return "flaky" }

func (f *flakyEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	f.calls.Add(1)
	for _, t := range texts {
		if strings.Contains(t, "POISON") {
			return nil, errors.New("cannot embed")
		}
	}
	return f.hashEmbedder.Embed(ctx, texts)
}

func TestRefreshSkipsAFailingBatchAndKeepsUpdateTimes(t *testing.T) {
	emb := &flakyEmbedder{hashEmbedder: hashEmbedder{dim: hashDim}}
	idx := openVectorIndex("", emb)
	at := t0.Add(-time.Hour)
	poisoned := &SessionRecord{SessionID: "s-poison", Project: "p", UpdatedAt: at, Turns: []SessionTurn{
		{Line: 1, Role: "user", Text: "POISON exchange"},
		{Line: 2, Role: "assistant", Text: "answer"},
		{Line: 3, Role: "user", Text: "a healthy websocket exchange"},
	}}
	sessions := []*SessionRecord{poisoned}
	for i := range 2 * vecEmbedBatch {
		sessions = append(sessions, convSession(fmt.Sprintf("s-%02d", i), fmt.Sprintf("topic number %d", i), "fine", at))
	}
	err := idx.refresh(context.Background(), []sessionSet{{Sessions: sessions}})
	if err == nil {
		t.Fatal("the dropped exchange must be reported")
	}
	idx.mu.RLock()
	p := idx.sessions[vecKey("", "s-poison")]
	later := idx.sessions[vecKey("", fmt.Sprintf("s-%02d", 2*vecEmbedBatch-1))]
	idx.mu.RUnlock()
	if p == nil || !p.Incomplete || !p.UpdatedAt.Equal(at) || len(p.Chunks) != 1 {
		t.Fatalf("a partly embedded session keeps its update time and is marked incomplete: %+v", p)
	}
	if later == nil || later.Incomplete || len(later.Chunks) != 1 {
		t.Fatalf("batches after the failing one must still be embedded: %+v", later)
	}
	qv, _ := emb.Embed(context.Background(), []string{"healthy websocket"})
	hints, _ := idx.search(qv[0], vecFilter{since: at.Add(-time.Minute)}, func(string) string { return "" }, nil)
	if _, ok := hints[""]["s-poison"]; !ok {
		t.Fatalf("a since filter must still find a partly embedded session: %v", hints)
	}
	// The next refresh tries the incomplete session again, and only that.
	before := emb.calls.Load()
	_ = idx.refresh(context.Background(), []sessionSet{{Sessions: sessions}})
	if n := emb.calls.Load() - before; n == 0 || n > 2 {
		t.Fatalf("the incomplete session alone is retried: %d calls", n)
	}
}

func TestRefreshStopsWhenTheEmbedderIsDown(t *testing.T) {
	emb := &flakyEmbedder{hashEmbedder: hashEmbedder{dim: hashDim}}
	idx := openVectorIndex("", emb)
	var sessions []*SessionRecord
	for i := range 10 * vecEmbedBatch {
		sessions = append(sessions, convSession(fmt.Sprintf("s-%03d", i), fmt.Sprintf("POISON %d", i), "x", t0))
	}
	if err := idx.refresh(context.Background(), []sessionSet{{Sessions: sessions}}); err == nil {
		t.Fatal("want an error")
	}
	if n := emb.calls.Load(); n > 10 {
		t.Fatalf("a dead embedder must not be called for every exchange: %d calls", n)
	}
}

func TestConcurrentSavesDoNotCorrupt(t *testing.T) {
	dir := t.TempDir()
	e := hashEmbedder{dim: hashDim}
	idx := openVectorIndex(dir, e)
	var sessions []*SessionRecord
	for i := range 50 {
		sessions = append(sessions, convSession(fmt.Sprintf("s-%02d", i), fmt.Sprintf("subject %d", i), "reply", t0))
	}
	if err := idx.refresh(context.Background(), []sessionSet{{Sessions: sessions}}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() {
			idx.mu.Lock()
			idx.dirty = true
			idx.mu.Unlock()
			if err := idx.save(); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if st := openVectorIndex(dir, e).stats(); st.Sessions != 50 {
		t.Fatalf("the saved index must load whole: %+v", st)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(vectorPath(dir, e)), "*.tmp"))
	if len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
	if _, err := os.Stat(vectorPath(dir, e)); err != nil {
		t.Fatal(err)
	}
}
