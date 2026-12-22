package larksync

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// searchPlatform is a documents-tier platform whose own Drive and wiki are empty: everything the owner can read
// is shared with them and found by time-windowed open_time document search.
//   - Window 0 (most recent 30d): page 1 has doxS and doxL, page 2 has wiki node wikX (wrapping doxW)
//   - Window 2 (60..90d ago): shared folder fldS (holding doxF) and forbidden folder fldNo
//   - Later incremental passes return doxS in the incremental open_time window.
type searchPlatform struct {
	*fakeOpen
	mu     sync.Mutex
	bodies []map[string]any
	// onPage, when set, runs before a page is answered (the budget tests move the clock there).
	onPage func(winStart, winEnd int64, page string)
	// fail, when set, answers instead of the platform.
	fail func(w http.ResponseWriter, winStart, winEnd int64, page string) bool
}

var searchEdited = testNow.Add(-10 * time.Minute)

func searchUnitOf(entity, token, docTypes, url string, edited time.Time) map[string]any {
	return map[string]any{"entity_type": entity, "title_highlighted": "<h>" + token + "</h>", "result_meta": map[string]any{
		"token": token, "doc_types": docTypes, "url": url, "update_time": secs(edited),
	}}
}

func docxDoc(f *fakeOpen, tok string, rev int, text string) {
	f.data("/open-apis/docx/v1/documents/"+tok, map[string]any{"document": map[string]any{"revision_id": rev, "title": "T " + tok}})
	f.data("/open-apis/docx/v1/documents/"+tok+"/blocks", map[string]any{"items": []any{
		map[string]any{"block_id": tok, "block_type": 1, "children": []string{"x"}},
		map[string]any{"block_id": "x", "parent_id": tok, "block_type": 2, "text": map[string]any{"elements": []any{map[string]any{"text_run": map[string]any{"content": text}}}}},
	}})
}

// docSearchRange validates that a doc_wiki/search body carries either bounded open_time on both doc_filter and
// wiki_filter (mode="open_time") or creator_ids + bounded create_time on both filters (mode="creator").
func docSearchRange(t *testing.T, body map[string]any) (int64, int64, string) {
	t.Helper()
	df, _ := body["doc_filter"].(map[string]any)
	wf, _ := body["wiki_filter"].(map[string]any)
	if df == nil || wf == nil {
		t.Fatalf("search body missing doc_filter or wiki_filter: %v", body)
	}
	readPair := func(key string) (int64, int64, bool) {
		r1, _ := df[key].(map[string]any)
		r2, _ := wf[key].(map[string]any)
		if r1 == nil && r2 == nil {
			return 0, 0, false
		}
		if r1 == nil || r2 == nil {
			t.Fatalf("asymmetric %s filter doc=%v wiki=%v", key, df, wf)
		}
		s1, _ := r1["start"].(float64)
		e1, _ := r1["end"].(float64)
		s2, _ := r2["start"].(float64)
		e2, _ := r2["end"].(float64)
		if s1 != s2 || e1 != e2 || s1 <= 0 || e1 < s1 {
			t.Fatalf("invalid %s range doc=%v wiki=%v", key, r1, r2)
		}
		return int64(s1), int64(e1), true
	}
	if s, e, ok := readPair("open_time"); ok {
		return s, e, "open_time"
	}
	if s, e, ok := readPair("create_time"); ok {
		if df["creator_ids"] == nil || wf["creator_ids"] == nil {
			t.Fatalf("create_time search without creator_ids: %v", body)
		}
		return s, e, "creator"
	}
	t.Fatalf("search body missing open_time or creator_ids+create_time filter: %v", body)
	return 0, 0, ""
}

func newSearchPlatform(t *testing.T, clk *fakeClock) *searchPlatform {
	p := &searchPlatform{fakeOpen: newFakeOpen(t, clk)}
	emptyDocs(p.fakeOpen)
	p.handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("folder_token") {
		case "":
			writeData(w, map[string]any{"files": []any{}})
		case "fldNo":
			writeCode(w, http.StatusBadRequest, 1061004, "forbidden folder")
		case "fldS":
			writeData(w, map[string]any{"files": []any{
				map[string]any{"token": "dox000000000017xxxxxxxxxxxx", "name": "In a shared folder", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000017xxxxxxxxxxxx", "modified_time": secs(testNow.Add(-400 * 24 * time.Hour))},
			}})
		default:
			t.Errorf("folder %q", r.URL.Query().Get("folder_token"))
		}
	})
	w0Start := testNow.Add(-docSearchWindow).Unix()
	w2At := testNow.Add(-75 * 24 * time.Hour).Unix()
	p.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("search body: %v", err)
		}
		p.mu.Lock()
		p.bodies = append(p.bodies, body)
		p.mu.Unlock()
		ws, we, mode := docSearchRange(t, body)
		page, _ := body["page_token"].(string)
		if p.onPage != nil {
			p.onPage(ws, we, page)
		}
		if p.fail != nil && p.fail(w, ws, we, page) {
			return
		}
		if mode == "creator" {
			writeData(w, map[string]any{"res_units": []any{}})
			return
		}
		switch {
		case ws >= w0Start && we >= testNow.Unix() && we-ws <= int64(docSearchWindow/time.Second) && ws > testNow.Add(-2*time.Hour).Unix():
			// Narrow incremental window: only the recent edit.
			if page != "" {
				t.Errorf("unexpected incremental page %q", page)
				writeData(w, map[string]any{"res_units": []any{}})
				return
			}
			writeData(w, map[string]any{"res_units": []any{
				searchUnitOf("DOC", "dox000000000048xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000048xxxxxxxxxxxx", searchEdited),
			}})
		case ws == w0Start && page == "":
			writeData(w, map[string]any{"has_more": true, "page_token": "p2", "res_units": []any{
				searchUnitOf("DOC", "dox000000000048xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000048xxxxxxxxxxxx", searchEdited),
				searchUnitOf("DOC", "dox000000000025xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000025xxxxxxxxxxxx", testNow.Add(-200*24*time.Hour)),
			}})
		case ws == w0Start && page == "p2":
			writeData(w, map[string]any{"res_units": []any{
				searchUnitOf("WIKI", "wik000000000018xxxxxxxxxxxx", "", "https://tenant.feishu.cn/wiki/wik000000000018xxxxxxxxxxxx", testNow.Add(-300*24*time.Hour)),
			}})
		case ws <= w2At && w2At <= we:
			writeData(w, map[string]any{"res_units": []any{
				searchUnitOf("DOC", "fldS", "FOLDER", "", testNow.Add(-24*time.Hour)),
				searchUnitOf("DOC", "fldNo", "FOLDER", "", testNow.Add(-24*time.Hour)), // visible, not listable
			}})
		default:
			writeData(w, map[string]any{"res_units": []any{}})
		}
	})
	p.data("/open-apis/wiki/v2/spaces/get_node", map[string]any{"node": map[string]any{"node_token": "wik000000000018xxxxxxxxxxxx", "obj_token": "doxW", "obj_type": "docx", "title": "Shared wiki page", "obj_edit_time": secs(testNow.Add(-300 * 24 * time.Hour))}})
	docxDoc(p.fakeOpen, "dox000000000048xxxxxxxxxxxx", 2, "shared body")
	docxDoc(p.fakeOpen, "dox000000000025xxxxxxxxxxxx", 3, "linked body")
	docxDoc(p.fakeOpen, "doxW", 5, "wiki body")
	docxDoc(p.fakeOpen, "dox000000000017xxxxxxxxxxxx", 1, "folder body")
	return p
}

func (p *searchPlatform) seen() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.bodies)
}

func searchCursor(t *testing.T, raw string) docSearchProgress {
	t.Helper()
	var prog docSearchProgress
	if err := json.Unmarshal([]byte(raw), &prog); err != nil {
		t.Fatalf("docs_search cursor %q: %v", raw, err)
	}
	return prog
}

// Documents shared with the owner (outside their own Drive, which is empty here) are found by open_time windowed
// document search across multiple windows: a docx, a wiki node (resolved to its obj_token) and a shared folder's
// documents. A document a message link already put in the knowledge base at the same revision is not read again or
// handed over: it only gains the doc_search source. The second pass queries only the incremental open_time window.
func TestDocSearchFindsSharedDocumentsAndDedupsLinkedOnes(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	idx := newMemIndex()
	linkRef := larksyncwire.SourceRef{Channel: larksyncwire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: larksyncwire.EntryMessage, SeenAt: testNow.Add(-time.Hour)}
	idx.recs[larksyncwire.KeyDoc+"dox000000000025xxxxxxxxxxxx"] = larksyncwire.IndexRecord{Key: larksyncwire.KeyDoc + "dox000000000025xxxxxxxxxxxx", Kind: recDoc, Revision: 3, BodyHash: hashOf("linked body"), Sources: []larksyncwire.SourceRef{linkRef}}

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 || res.Partial {
		t.Fatalf("errors %+v partial %v", res.Errors, res.Partial)
	}
	for tok, body := range map[string]string{"dox000000000048xxxxxxxxxxxx": "shared body", "doxW": "wiki body", "dox000000000017xxxxxxxxxxxx": "folder body"} {
		d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+tok)
		if !ok || d.Body != body {
			t.Errorf("%s = %+v (docs %d)", tok, d, len(res.Docs))
			continue
		}
		if got := entries(d.Sources); !slices.Equal(got, []string{b.Key + "/doc_search"}) {
			t.Errorf("%s sources = %v", tok, got)
		}
	}
	if w, _ := docByKey(res.Docs, larksyncwire.KeyDoc+"doxW"); !slices.Equal(w.Aliases, []string{"wik000000000018xxxxxxxxxxxx"}) || w.URL != "https://tenant.feishu.cn/wiki/wik000000000018xxxxxxxxxxxx" {
		t.Errorf("wiki hit = %+v, want known by its node token", w)
	}
	if _, again := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000025xxxxxxxxxxxx"); again {
		t.Error("a document the knowledge base holds at this revision was handed over again")
	}
	if n := p.count("/open-apis/docx/v1/documents/dox000000000025xxxxxxxxxxxx/blocks"); n != 0 {
		t.Errorf("dox000000000025xxxxxxxxxxxx's body read %d times, want 0", n)
	}
	rec, _ := idx.get(larksyncwire.KeyDoc + "dox000000000025xxxxxxxxxxxx")
	if got := entries(rec.Sources); rec.Revision != 3 || !slices.Equal(got, []string{b.Key + "/doc_search", b.Key + "/message_link"}) {
		t.Errorf("dox000000000025xxxxxxxxxxxx record = rev %d sources %v", rec.Revision, got)
	}
	prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch])
	if prog.Version != searchProgressV2 || !prog.Done || prog.Since != testNow.Unix() || prog.Newest != searchEdited.Unix() || prog.LastHits != 5 || prog.WindowsChecked == 0 || prog.ZeroRuns != 0 {
		t.Errorf("cursor = %+v", prog)
	}
	var sawActive, sawWidened, sawOpenMode, sawCreatorMode bool
	for _, body := range p.seen() {
		if body["query"] != "" || body["page_size"] != float64(docSearchPageSize) {
			t.Errorf("body = %v", body)
		}
		ws, we, mode := docSearchRange(t, body)
		span := we - ws
		if span > int64(docSearchEmptyWindow/time.Second) {
			t.Errorf("window wider than docSearchEmptyWindow: [%d, %d]", ws, we)
		}
		if span == int64(docSearchWindow/time.Second) {
			sawActive = true
		}
		if span == int64(docSearchEmptyWindow/time.Second) {
			sawWidened = true
		}
		if mode == "open_time" {
			sawOpenMode = true
		}
		if mode == "creator" {
			sawCreatorMode = true
		}
	}
	if !sawActive || !sawWidened || !sawOpenMode || !sawCreatorMode {
		t.Errorf("expected active/widened windows and open_time/creator phases, got active=%v widened=%v open=%v creator=%v", sawActive, sawWidened, sawOpenMode, sawCreatorMode)
	}

	// The later pass: incremental window [Since - editOverlap, now] across open_time + creator phases, without re-reading unchanged docs.
	n := len(p.seen())
	blocks := p.count("/open-apis/docx/v1/documents/dox000000000048xxxxxxxxxxxx/blocks")
	res, err = s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res.Errors)
	}
	if len(res.Docs) != 0 {
		t.Errorf("second run handed over %d documents, want none (nothing changed)", len(res.Docs))
	}
	if p.count("/open-apis/docx/v1/documents/dox000000000048xxxxxxxxxxxx/blocks") != blocks {
		t.Error("an unchanged shared document was read again")
	}
	later := p.seen()[n:]
	if len(later) != 2 {
		t.Fatalf("second pass made %d searches, want 2 (open_time + creator_ids)", len(later))
	}
	for i, wantMode := range []string{"open_time", "creator"} {
		ws, we, mode := docSearchRange(t, later[i])
		if mode != wantMode || ws != testNow.Add(-editOverlap).Unix() || we != testNow.Unix() {
			t.Errorf("incremental[%d] = (%s [%d, %d]), want (%s [%d, %d])", i, mode, ws, we, wantMode, testNow.Add(-editOverlap).Unix(), testNow.Unix())
		}
	}
}

// A search the platform refuses (a missing scope) fails only its own resource: nothing it found counts and its cursor
// stays, so the next run searches from the same place. A rate limit is waited out and the pass goes on.
func TestDocSearchFailureKeepsTheCursorAndRateLimitIsWaitedOut(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	p.fail = func(w http.ResponseWriter, _, _ int64, page string) bool {
		if page == "p2" {
			writeCode(w, http.StatusBadRequest, 99991679, "no search:docs:read")
			return true
		}
		return false
	}
	prev := map[string]string{larksyncwire.ResDocSearch: `{"v":2}`}
	res, err := s.Run(t.Context(), b, staticToken("tok"), prev, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 1 || res.Errors[0].Resource != larksyncwire.ResDocSearch || res.Errors[0].Kind != larksyncwire.ErrKindScope {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if _, moved := res.Cursors[larksyncwire.ResDocSearch]; moved {
		t.Errorf("a failed search moved its cursor: %v", res.Cursors)
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000048xxxxxxxxxxxx"); ok {
		t.Error("what a failed search found was handed over")
	}

	limited := 0
	p.fail = func(w http.ResponseWriter, _, _ int64, page string) bool {
		if page == "" && limited == 0 {
			limited++
			w.Header().Set("Retry-After", "3")
			writeCode(w, http.StatusTooManyRequests, 99991400, "too many requests")
			return true
		}
		return false
	}
	res, err = s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("rate limited run: %v %+v", err, res.Errors)
	}
	if !slices.Contains(s.slept(), 3*time.Second) {
		t.Errorf("slept %v, want the 3 s Retry-After", s.slept())
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000048xxxxxxxxxxxx"); !ok || !searchCursor(t, res.Cursors[larksyncwire.ResDocSearch]).Done {
		t.Errorf("after the wait: docs %d, cursor %q", len(res.Docs), res.Cursors[larksyncwire.ResDocSearch])
	}
}

// The first pass goes on across runs: a run whose budget ends keeps what it read and saves the window + page it
// stopped at; the next run asks for that page and does not read again what is held.
func TestDocSearchResumesWhereTheBudgetStopped(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	b.Budget = time.Minute
	p.onPage = func(_, _ int64, page string) {
		if page == "p2" {
			clk.advance(2 * time.Minute)
		}
	}
	idx := newMemIndex()
	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Partial {
		t.Error("a run that ran out of budget is not partial")
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000048xxxxxxxxxxxx"); !ok {
		t.Fatal("what the first page read was dropped")
	}
	prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch])
	if prog.Version != searchProgressV2 || prog.Done || prog.Page != "p2" || prog.WindowEnd != testNow.Unix() {
		t.Fatalf("cursor = %+v, want v2 window0 page p2", prog)
	}
	p.onPage = nil
	n := len(p.seen())
	b.Budget = 0
	res, err = s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res.Errors)
	}
	if first := p.seen()[n]; first["page_token"] != "p2" {
		t.Errorf("second run began with %v, want page p2", first)
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxW"); !ok {
		t.Error("the rest of the pass was not read")
	}
	if c := p.count("/open-apis/docx/v1/documents/dox000000000048xxxxxxxxxxxx/blocks"); c != 1 {
		t.Errorf("dox000000000048xxxxxxxxxxxx read %d times, want once", c)
	}
	if !searchCursor(t, res.Cursors[larksyncwire.ResDocSearch]).Done {
		t.Error("the pass did not finish")
	}
}

// When the budget runs out partway through an incremental doc_search page, what was already read is kept, the run is
// marked partial, and the docs_search cursor stays put so the next run picks up the skipped hits on that page.
func TestDocSearchIncrementalMidPageBudgetKeepsCursorAndMarksPartial(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	emptyDocs(f)
	prevSince := testNow.Add(-10 * time.Hour)
	new1Edited := testNow.Add(-5 * time.Minute)
	new2Edited := testNow.Add(-5 * time.Hour)
	f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _, mode := docSearchRange(t, body)
		if mode != "open_time" {
			writeData(w, map[string]any{"res_units": []any{}})
			return
		}
		writeData(w, map[string]any{"res_units": []any{
			searchUnitOf("DOC", "dox000000000034xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000034xxxxxxxxxxxx", new1Edited),
			searchUnitOf("DOC", "dox000000000035xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000035xxxxxxxxxxxx", new2Edited),
			searchUnitOf("DOC", "dox000000000040xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000040xxxxxxxxxxxx", testNow.Add(-30*24*time.Hour)),
		}})
	})
	docxDoc(f, "dox000000000034xxxxxxxxxxxx", 1, "first body")
	docxDoc(f, "dox000000000035xxxxxxxxxxxx", 1, "second body")
	docxDoc(f, "dox000000000040xxxxxxxxxxxx", 1, "old body")
	f.handle("/open-apis/docx/v1/documents/dox000000000034xxxxxxxxxxxx/blocks", func(w http.ResponseWriter, _ *http.Request) {
		clk.advance(2 * time.Minute) // exhaust budget after reading the first hit on the page
		writeData(w, map[string]any{"items": []any{
			map[string]any{"block_id": "dox000000000034xxxxxxxxxxxx", "block_type": 1, "children": []string{"x"}},
			map[string]any{"block_id": "x", "parent_id": "dox000000000034xxxxxxxxxxxx", "block_type": 2, "text": map[string]any{"elements": []any{map[string]any{"text_run": map[string]any{"content": "first body"}}}}},
		}})
	})

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierDocs)
	b.Budget = time.Minute
	idx := newMemIndex()
	cursors := map[string]string{
		larksyncwire.ResDrive:              secs(testNow),
		larksyncwire.ResDrive + fullSuffix: "1",
		larksyncwire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, prevSince.Unix(), prevSince.Unix()),
		larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("first run: %v %+v", err, res.Errors)
	}
	if !res.Partial {
		t.Fatal("incremental run that ran out of budget mid-page was not marked partial")
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000034xxxxxxxxxxxx"); !ok {
		t.Fatal("dox000000000034xxxxxxxxxxxx read before budget ran out was dropped")
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000035xxxxxxxxxxxx"); ok {
		t.Fatal("dox000000000035xxxxxxxxxxxx should not have been read after budget expired")
	}
	if raw, moved := res.Cursors[larksyncwire.ResDocSearch]; moved {
		t.Fatalf("docs_search cursor advanced past unread hits on mid-page budget exhaustion: %s", raw)
	}

	// Next run with fresh budget re-reads the page without re-fetching doxNew1, delivers doxNew2, and advances cursor.
	b.Budget = 0
	res, err = s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 || res.Partial {
		t.Fatalf("second run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
	}
	if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000035xxxxxxxxxxxx"); !ok || d.Body != "second body" {
		t.Fatalf("dox000000000035xxxxxxxxxxxx = %+v (ok=%v), want delivered on next run", d, ok)
	}
	if c := f.count("/open-apis/docx/v1/documents/dox000000000034xxxxxxxxxxxx/blocks"); c != 1 {
		t.Errorf("dox000000000034xxxxxxxxxxxx blocks read %d times, want 1", c)
	}
	if prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch]); !prog.Done || prog.Newest != new1Edited.Unix() || prog.LastHits != 3 {
		t.Errorf("cursor = %+v, want done with newest=%d last_hits=3", prog, new1Edited.Unix())
	}
}

// An incremental doc_search page whose units omit update_time/edit_time continues to subsequent pages cleanly.
func TestDocSearchIncrementalContinuesPastTimestampLessPage(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	emptyDocs(f)
	prevSince := testNow.Add(-10 * time.Hour)
	page2Edited := testNow.Add(-5 * time.Minute)
	f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _, mode := docSearchRange(t, body)
		if mode != "open_time" {
			writeData(w, map[string]any{"res_units": []any{}})
			return
		}
		page, _ := body["page_token"].(string)
		switch page {
		case "":
			writeData(w, map[string]any{
				"has_more":   true,
				"page_token": "inc2",
				"res_units": []any{
					map[string]any{
						"entity_type":       "DOC",
						"title_highlighted": "No Timestamp",
						"result_meta": map[string]any{
							"token":     "dox000000000038xxxxxxxxxxxx",
							"doc_types": "DOCX",
							"url":       "https://tenant.feishu.cn/docx/dox000000000038xxxxxxxxxxxx",
						},
					},
				},
			})
		case "inc2":
			writeData(w, map[string]any{
				"res_units": []any{
					searchUnitOf("DOC", "dox000000000047xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000047xxxxxxxxxxxx", page2Edited),
				},
			})
		default:
			t.Errorf("unexpected page_token %q", page)
			writeData(w, map[string]any{"res_units": []any{}})
		}
	})
	docxDoc(f, "dox000000000038xxxxxxxxxxxx", 1, "no time body")
	docxDoc(f, "dox000000000047xxxxxxxxxxxx", 1, "page two body")

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierDocs)
	cursors := map[string]string{
		larksyncwire.ResDrive:              secs(testNow),
		larksyncwire.ResDrive + fullSuffix: "1",
		larksyncwire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, prevSince.Unix(), prevSince.Unix()),
		larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
	if err != nil || len(res.Errors) != 0 || res.Partial {
		t.Fatalf("run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
	}
	if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000047xxxxxxxxxxxx"); !ok || d.Body != "page two body" {
		t.Fatalf("dox000000000047xxxxxxxxxxxx = %+v (ok=%v), want delivered from page 2", d, ok)
	}
	if prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch]); !prog.Done || prog.Newest != page2Edited.Unix() || prog.LastHits != 2 {
		t.Errorf("cursor = %+v, want done with newest=%d last_hits=2", prog, page2Edited.Unix())
	}
}

// A 0-hit doc_search or minute_search pass records explicit telemetry in its cursor (last_hits=0, windows_checked,
// zero_runs incrementing across runs) and logs clearly in the hub log instead of failing silently.
func TestSearchZeroHitsAndFailuresLeaveVisibleCursorAndLog(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	emptyDocs(f)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierDocs)

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("first run: %v %+v", err, res.Errors)
	}
	dp := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch])
	if !dp.Done || dp.LastHits != 0 || dp.WindowsChecked != docSearchEmptyStop || dp.ZeroRuns != 1 || dp.LastRunAt != testNow.Unix() {
		t.Fatalf("docs_search zero-hit cursor = %+v", dp)
	}
	var mp minuteSearchProgress
	if err := json.Unmarshal([]byte(res.Cursors[larksyncwire.ResMinuteSearch]), &mp); err != nil || !mp.Done || mp.LastHits != 0 || mp.WindowsChecked != minuteSearchEmpty || mp.ZeroRuns != 1 {
		t.Fatalf("minutes_search zero-hit cursor = %+v err=%v", mp, err)
	}

	// Second 0-hit run increments ZeroRuns to 2 and checks 1 incremental window.
	clk.advance(time.Hour)
	res2, err := s.Run(t.Context(), b, staticToken("tok"), res.Cursors, newMemIndex())
	if err != nil || len(res2.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res2.Errors)
	}
	dp2 := searchCursor(t, res2.Cursors[larksyncwire.ResDocSearch])
	if dp2.ZeroRuns != 2 || dp2.WindowsChecked != 1 || dp2.LastHits != 0 {
		t.Fatalf("second docs_search cursor = %+v", dp2)
	}

	w := newServiceWorld(t)
	w.svc.logSearchOutcome("primary~a1", res2.Cursors, []larksyncwire.ResourceError{
		{Resource: larksyncwire.ResDocSearch, Kind: larksyncwire.ErrKindTransient, Detail: "503"},
	})
	logs := strings.Join(w.host.logged(), "\n")
	if !strings.Contains(logs, "docs_search failed (transient): 503") ||
		!strings.Contains(logs, "docs_search completed with 0 hits (windows=1, zero_runs=2)") ||
		!strings.Contains(logs, "minutes_search completed with 0 hits (windows=1, zero_runs=2)") {
		t.Fatalf("unexpected search outcome logs:\n%s", logs)
	}
}

// A legacy v0 docs_search cursor (written before open_time windowing) automatically upgrades into a v2 time-windowed
// pass so bindings that previously got 0 or truncated results backfill cleanly.
func TestDocSearchLegacyCursorUpgradesToTimeWindowedPass(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newSearchPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	legacy := map[string]string{
		larksyncwire.ResDrive:              secs(testNow),
		larksyncwire.ResDrive + fullSuffix: "1",
		larksyncwire.ResDocSearch:          fmt.Sprintf(`{"done":true,"newest":%d}`, testNow.Unix()),
		larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
	}
	res, err := s.Run(t.Context(), b, staticToken("tok"), legacy, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: %v %+v", err, res.Errors)
	}
	if _, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000017xxxxxxxxxxxx"); !ok {
		t.Fatal("legacy cursor upgrade did not backfill historical window document dox000000000017xxxxxxxxxxxx")
	}
	if prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch]); prog.Version != searchProgressV2 || !prog.Done {
		t.Fatalf("upgraded cursor = %+v", prog)
	}
}

// A binding whose first run read only the last 30 days (an older hub) has a Drive cursor but no complete walk: its
// next run walks the whole Drive and the wiki again, reading what is older and not held yet, and only then moves the
// cursors. After that a walk reads only recent edits.
func TestDriveAndWikiCatchUpBeforeTheirFirstCompleteWalk(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	idx := newMemIndex()
	// What the older hub's 30-day first run left: cursors at the newest edit, doxA and doxM held.
	cursors := map[string]string{"drive": secs(testNow.Add(-10 * time.Minute)), "wiki:sp1": secs(testNow.Add(-10 * time.Minute))}
	for tok, rev := range map[string]int64{"dox000000000004xxxxxxxxxxxx": 1, "doxM": 4} {
		idx.recs[larksyncwire.KeyDoc+tok] = larksyncwire.IndexRecord{Key: larksyncwire.KeyDoc + tok, Kind: recDoc, Revision: rev, BodyHash: "held"}
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("catch-up run: %v %+v", err, res.Errors)
	}
	if od, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"old"); !ok || od.Body != "old body" {
		t.Fatalf("catch-up: old = %+v, want read", od)
	}
	for _, held := range []string{"dox000000000004xxxxxxxxxxxx", "doxM"} {
		if _, again := docByKey(res.Docs, larksyncwire.KeyDoc+held); again {
			t.Errorf("%s, held at its revision, was handed over again", held)
		}
	}
	if res.Cursors["drive:full"] != "1" || res.Cursors["wiki:sp1:full"] != "1" {
		t.Fatalf("cursors after the catch-up = %v", res.Cursors)
	}
	for k, v := range res.Cursors {
		cursors[k] = v
	}

	oldMeta := p.count("/open-apis/docx/v1/documents/old")
	res, err = s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("later run: %v %+v", err, res.Errors)
	}
	if p.count("/open-apis/docx/v1/documents/old") != oldMeta {
		t.Error("a walk after the complete one went back past its cursor")
	}
	if _, moved := res.Cursors["drive:full"]; moved {
		t.Errorf("the complete-walk mark was written again: %v", res.Cursors)
	}
}

// A Drive walk that fails part way moves neither its cursor nor the complete-walk mark: the next run walks it all
// again.
func TestDriveWalkFailureKeepsTheCatchUpPending(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	p.handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("folder_token") == "fldF" {
			writeCode(w, http.StatusBadRequest, 1061004, "forbidden folder")
			return
		}
		writeData(w, map[string]any{"files": []any{
			map[string]any{"token": "fldF", "name": "Folder", "type": "folder", "modified_time": secs(testNow)},
		}})
	})
	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Errors, func(e larksyncwire.ResourceError) bool { return e.Resource == larksyncwire.ResDrive }) {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if _, ok := res.Cursors["drive"]; ok {
		t.Errorf("a failed walk moved its cursor: %v", res.Cursors)
	}
	if _, ok := res.Cursors["drive:full"]; ok {
		t.Errorf("a failed walk marked itself complete: %v", res.Cursors)
	}
}

// When readWiki encounters large personal wiki spaces that exceed its budget share, readWiki stops partway without
// starving readDocSearch, readMinuteSearch, or readLinkedDocs, and unfinished spaces are prioritized ahead of
// already-walked spaces.
func TestWikiBudgetCapPreventsStarvingSearchAndLinkedDocs(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	emptyDocs(f)
	var walked []string
	f.data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{
		map[string]any{"space_id": "spDone", "space_type": "person", "visibility": "private"},
		map[string]any{"space_id": "spSlow", "space_type": "my_library", "visibility": "private"},
	}})
	f.handle("/open-apis/wiki/v2/spaces/spSlow/nodes", func(w http.ResponseWriter, _ *http.Request) {
		walked = append(walked, "spSlow")
		// Exhaust readWiki's 50% share (10m of 20m) but leave plenty of run budget for search and links.
		clk.advance(11 * time.Minute)
		writeData(w, map[string]any{"has_more": true, "page_token": "more", "items": []any{}})
	})
	f.handle("/open-apis/wiki/v2/spaces/spDone/nodes", func(w http.ResponseWriter, _ *http.Request) {
		walked = append(walked, "spDone")
		writeData(w, map[string]any{"items": []any{}})
	})
	f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		ws, we, mode := docSearchRange(t, body)
		if mode == "open_time" && we >= testNow.Unix() && ws == testNow.Add(-docSearchWindow).Unix() {
			writeData(w, map[string]any{"res_units": []any{
				searchUnitOf("DOC", "dox000000000005xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000005xxxxxxxxxxxx", searchEdited),
			}})
			return
		}
		writeData(w, map[string]any{"res_units": []any{}})
	})
	docxDoc(f, "dox000000000005xxxxxxxxxxxx", 1, "found despite slow wiki")

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierDocs)
	b.Budget = 20 * time.Minute
	cursors := map[string]string{
		larksyncwire.ResDrive:              secs(testNow),
		larksyncwire.ResDrive + fullSuffix: "1",
		"wiki:spDone":                      secs(testNow),
		"wiki:spDone" + fullSuffix:         "1",
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: err=%v errors=%+v", err, res.Errors)
	}
	if !res.Partial {
		t.Fatal("expected partial run because readWiki hit its share")
	}
	if len(walked) == 0 || walked[0] != "spSlow" {
		t.Fatalf("walked order = %v, want unfinished spSlow prioritized before spDone", walked)
	}
	if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000005xxxxxxxxxxxx"); !ok || d.Body != "found despite slow wiki" {
		t.Fatalf("doc_search was starved by readWiki: docs=%+v", res.Docs)
	}
	if res.Cursors[larksyncwire.ResDocSearch] == "" || res.Cursors[larksyncwire.ResMinuteSearch] == "" {
		t.Fatalf("search cursors missing after slow wiki: %v", res.Cursors)
	}
}

// minutesPlatform lists minutes in bounded create_time windows across three phases:
//   - phase 0 (create_time only): obcnM40000000000 (visible/shared minute not in owner/participant) and obcnM10000000000
//   - phase 1 (owner_ids + create_time): obcnM10000000000 (page 1) and obcnM20000000000 (page 2, permission denied)
//   - phase 2 (participant_ids + create_time): obcnM10000000000 again and obcnM30000000000 (transcript export forbidden)
type minutesPlatform struct {
	*fakeOpen
	mu     sync.Mutex
	bodies []map[string]any
	pages  []string
}

func newMinutesPlatform(t *testing.T, clk *fakeClock) *minutesPlatform {
	p := &minutesPlatform{fakeOpen: newFakeOpen(t, clk)}
	emptyDocs(p.fakeOpen)
	item := func(tok string) map[string]any {
		return map[string]any{"token": tok, "display_info": "<h>" + tok + "</h>", "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/" + tok}}
	}
	w0Start := testNow.Add(-minuteSearchWindow).UTC().Format(time.RFC3339)
	p.handle(minuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("minutes body: %v", err)
		}
		p.mu.Lock()
		p.bodies = append(p.bodies, body)
		p.pages = append(p.pages, r.URL.Query().Get("page_token"))
		p.mu.Unlock()
		if body["sorter"] != "create_time_desc" {
			t.Errorf("sorter = %v", body["sorter"])
		}
		filter, _ := body["filter"].(map[string]any)
		ct, _ := filter["create_time"].(map[string]any)
		if ct == nil || ct["start_time"] == "" || ct["end_time"] == "" {
			t.Errorf("minutes search missing bounded create_time: %v", filter)
			writeData(w, map[string]any{"items": []any{}})
			return
		}
		inActiveWindow := ct["start_time"] == w0Start || ct["start_time"] == testNow.Add(-minuteSearchOverlap).UTC().Format(time.RFC3339)
		if !inActiveWindow {
			writeData(w, map[string]any{"items": []any{}})
			return
		}
		switch {
		case filter["owner_ids"] == nil && filter["participant_ids"] == nil:
			writeData(w, map[string]any{"items": []any{item("obcnM40000000000"), item("obcnM10000000000")}})
		case filter["owner_ids"] != nil && r.URL.Query().Get("page_token") == "":
			writeData(w, map[string]any{"has_more": true, "page_token": "o2", "items": []any{item("obcnM10000000000")}})
		case filter["owner_ids"] != nil:
			writeData(w, map[string]any{"items": []any{item("obcnM20000000000")}})
		case filter["participant_ids"] != nil:
			writeData(w, map[string]any{"items": []any{item("obcnM10000000000"), item("obcnM30000000000")}})
		default:
			t.Errorf("filter = %v", filter)
			writeData(w, map[string]any{"items": []any{}})
		}
	})
	created := testNow.Add(-5 * 24 * time.Hour)
	for _, tok := range []string{"obcnM10000000000", "obcnM30000000000", "obcnM40000000000"} {
		p.data("/open-apis/minutes/v1/minutes/"+tok, map[string]any{"minute": map[string]any{"title": "Meeting " + tok, "create_time": msgTime(created), "url": "https://tenant.feishu.cn/minutes/" + tok}})
	}
	p.handle("/open-apis/minutes/v1/minutes/obcnM10000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("Speaker 1: hello\n"))
	})
	p.handle("/open-apis/minutes/v1/minutes/obcnM40000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("Speaker 2: shared minute\n"))
	})
	p.handle("/open-apis/minutes/v1/minutes/obcnM30000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 2091005, "export not allowed")
	})
	p.handle("/open-apis/minutes/v1/minutes/obcnM20000000000", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 2091005, "permission denied")
	})
	return p
}

// Minutes are listed with bounded create_time windows across visible-window, owner_ids, and participant_ids phases,
// deduplicated per run so each minute is fetched once. Unreadable minutes keep their link/title and reason at
// revision 0. Subsequent passes query [Since - minuteSearchOverlap, now].
func TestMinuteSearchListsTheOwnersMinutesAndRecordsWhyOneIsUnreadable(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newMinutesPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	idx := newMemIndex()

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: %v %+v", err, res.Errors)
	}
	m1, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnM10000000000")
	if !ok || m1.Body != "Speaker 1: hello" || m1.Kind != "meetings" || m1.Revision <= 0 {
		t.Fatalf("obcnM10000000000 = %+v", m1)
	}
	m4, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnM40000000000")
	if !ok || m4.Body != "Speaker 2: shared minute" || m4.Kind != "meetings" || m4.Revision <= 0 {
		t.Fatalf("obcnM40000000000 (time-window-only phase) = %+v", m4)
	}
	if got := entries(m1.Sources); !slices.Equal(got, []string{b.Key + "/minute_search"}) {
		t.Errorf("obcnM10000000000 sources = %v", got)
	}
	if n := p.count("/open-apis/minutes/v1/minutes/obcnM10000000000"); n != 1 {
		t.Errorf("obcnM10000000000 read %d times, want once though listed across all three phases", n)
	}
	m2, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnM20000000000")
	if !ok || m2.Revision != 0 || !strings.HasPrefix(m2.Note, "unreadable: get minute") || m2.Title != "https://tenant.feishu.cn/minutes/obcnM20000000000" {
		t.Errorf("unreadable minute = %+v, want its link and the reason at revision 0", m2)
	}
	m3, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnM30000000000")
	if !ok || m3.Revision != 0 || m3.Title != "Meeting obcnM30000000000" || !strings.HasPrefix(m3.Note, "unreadable: minute transcript") {
		t.Errorf("minute without its transcript = %+v", m3)
	}
	var prog minuteSearchProgress
	if err := json.Unmarshal([]byte(res.Cursors[larksyncwire.ResMinuteSearch]), &prog); err != nil || prog.Version != searchProgressV2 || !prog.Done || prog.Since != testNow.Unix() || prog.LastHits != 6 {
		t.Fatalf("cursor %q: %v", res.Cursors[larksyncwire.ResMinuteSearch], err)
	}
	for _, body := range p.bodies {
		filter := body["filter"].(map[string]any)
		ct, _ := filter["create_time"].(map[string]any)
		if ct == nil || ct["start_time"] == "" || ct["end_time"] == "" {
			t.Errorf("first pass filter missing bounded create_time = %v", filter)
		}
	}

	n := len(p.bodies)
	res, err = s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("second run: %v %+v", err, res.Errors)
	}
	if len(p.bodies[n:]) == 0 {
		t.Fatal("second pass made no minute search requests")
	}
	for _, body := range p.bodies[n:] {
		ct, _ := body["filter"].(map[string]any)["create_time"].(map[string]any)
		if wantStart, wantEnd := testNow.Add(-minuteSearchOverlap).UTC().Format(time.RFC3339), testNow.UTC().Format(time.RFC3339); ct == nil || ct["start_time"] != wantStart || ct["end_time"] != wantEnd {
			t.Errorf("later pass create_time = %v, want [%s, %s]", ct, wantStart, wantEnd)
		}
	}
	if n := p.count("/open-apis/minutes/v1/minutes/obcnM10000000000"); n != 1 {
		t.Errorf("a held minute was read again (%d)", n)
	}
	if n := p.count("/open-apis/minutes/v1/minutes/obcnM20000000000"); n != 2 {
		t.Errorf("the unreadable minute was tried %d times, want again on the second run", n)
	}
	if len(res.Docs) != 0 {
		t.Errorf("second run handed over %+v, want nothing new", res.Docs)
	}
}

// A minutes listing that fails (a missing scope) keeps its cursor and fails only itself.
func TestMinuteSearchFailureKeepsTheCursor(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	emptyDocs(f)
	f.handle(minuteSearchPath, func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusBadRequest, 99991679, "no minutes:minutes.search:read")
	})
	s := newTestSyncer(t, clk)
	res, err := s.Run(t.Context(), binding(f, "primary~a1", larksyncwire.TierDocs), staticToken("tok"), nil, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 1 || res.Errors[0].Resource != larksyncwire.ResMinuteSearch || res.Errors[0].Kind != larksyncwire.ErrKindScope {
		t.Fatalf("errors = %+v", res.Errors)
	}
	if _, moved := res.Cursors[larksyncwire.ResMinuteSearch]; moved {
		t.Errorf("cursors = %v", res.Cursors)
	}
}

// A minute linked in a message that cannot be read is no longer skipped silently either.
func TestLinkedMinuteUnreadableIsKeptWithItsReason(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierFull)
	f.data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_a"}}})
	f.data("/open-apis/im/v1/messages", map[string]any{"items": []any{
		textMsg("om_1", "oc_a", "ou_peer", "notes: https://tenant.feishu.cn/minutes/obcnX00000000000", testNow.Add(-time.Hour)),
	}})
	emptySearch(f)
	emptyDocs(f)
	f.handle("/open-apis/minutes/v1/minutes/obcnX00000000000", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 2091005, "permission denied")
	})
	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: %v %+v", err, res.Errors)
	}
	m, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnX00000000000")
	if !ok || m.Revision != 0 || !strings.Contains(m.Note, "permission denied") || !slices.Equal(entries(m.Sources), []string{b.Key + "/message_link"}) {
		t.Fatalf("linked unreadable minute = %+v", m)
	}
}

// The hub's log says which minutes were kept without their transcript, and how many other documents were kept
// without their content.
func TestLogUnreadableNamesMinutesAndCountsDocuments(t *testing.T) {
	w := newServiceWorld(t)
	w.svc.logUnreadable("primary~a1", larksyncwire.Result{Docs: []larksyncwire.Doc{
		{ObjType: "minutes", ObjToken: "obcnM20000000000", Note: "unreadable: get minute (permission denied, code 2091005)"},
		{ObjType: "docx", ObjToken: "doxN", Note: "unreadable: docx blocks (forbidden, code 1770032)"},
		{ObjType: "docx", ObjToken: "dox000000000039xxxxxxxxxxxx", Body: "fine"},
	}})
	logs := w.host.logged()
	if len(logs) != 2 || !strings.Contains(logs[0], "minute obcnM20000000000") || !strings.Contains(logs[0], "permission denied") || !strings.Contains(logs[1], "1 documents") {
		t.Fatalf("logs = %q", logs)
	}
}

// On a docs_standard binding (which does not read IM), link-only Feishu/Lark document, wiki, and minutes stubs
// recorded in the knowledge base by other connectors enter links_queue, resolve wiki nodes to obj_token with aliases,
// backfill their bodies (keeping forbidden links in retry backoff), and merge canonically into the existing KB items
// while preserving original ID/Source and adding larksync to sources[].
func TestDocsStandardBackfillsExternalKBDocWikiAndMinuteLinks(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	emptyDocs(f)
	f.data("/open-apis/wiki/v2/spaces/get_node", map[string]any{"node": map[string]any{
		"node_token": "wik000000000005xxxxxxxxxxxx", "obj_token": "doxFromWiki", "obj_type": "docx",
		"title": "External Wiki Page", "obj_edit_time": secs(testNow.Add(-2 * time.Hour)),
	}})
	f.handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, map[string]any{"metas": []any{
			map[string]any{"doc_token": "dox000000000016xxxxxxxxxxxx", "doc_type": "docx", "title": "External Doc", "latest_modify_time": secs(testNow.Add(-time.Hour)), "url": "https://tenant.feishu.cn/docx/dox000000000016xxxxxxxxxxxx"},
			map[string]any{"doc_token": "dox000000000010xxxxxxxxxxxx", "doc_type": "docx", "title": "Private Doc", "latest_modify_time": secs(testNow.Add(-time.Hour)), "url": "https://tenant.feishu.cn/docx/dox000000000010xxxxxxxxxxxx"},
		}})
	})
	docxDoc(f, "dox000000000016xxxxxxxxxxxx", 2, "external doc body")
	docxDoc(f, "doxFromWiki", 4, "external wiki body")
	f.handle("/open-apis/docx/v1/documents/dox000000000010xxxxxxxxxxxx", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	f.handle("/open-apis/docx/v1/documents/dox000000000010xxxxxxxxxxxx/blocks", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	f.handle("/open-apis/docx/v1/documents/dox000000000010xxxxxxxxxxxx/raw_content", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	f.data("/open-apis/minutes/v1/minutes/obcnExt100000000", map[string]any{"minute": map[string]any{
		"title": "External Minute", "create_time": msgTime(testNow.Add(-3 * time.Hour)), "url": "https://tenant.feishu.cn/minutes/obcnExt100000000",
	}})
	f.handle("/open-apis/minutes/v1/minutes/obcnExt100000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("Speaker: external minute transcript\n"))
	})

	w := newServiceWorld(t)
	w.clock = testNow
	w.host.primaryApp.Domain = f.srv.URL
	w.svc.newSyncer = func() larksyncwire.Syncer { return newTestSyncer(t, clk) }
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_owner", "tok", "ref", 2*time.Hour)
	w.host.bodylessKB = []kbwire.Item{
		{Kind: "docs", ID: "dox000000000016xxxxxxxxxxxx", Source: "lark", URL: "https://tenant.feishu.cn/docx/dox000000000016xxxxxxxxxxxx", At: testNow.Add(-time.Hour)},
		{Kind: "docs", ID: "wik000000000005xxxxxxxxxxxx", Source: "extchat", URL: "https://tenant.feishu.cn/wiki/wik000000000005xxxxxxxxxxxx", At: testNow.Add(-2 * time.Hour)},
		{Kind: "meetings", ID: "obcnExt100000000", Source: "extchat", URL: "https://tenant.feishu.cn/minutes/obcnExt100000000", At: testNow.Add(-3 * time.Hour)},
		{Kind: "docs", ID: "dox000000000010xxxxxxxxxxxx", Source: "extchat", URL: "https://tenant.feishu.cn/docx/dox000000000010xxxxxxxxxxxx", At: testNow.Add(-time.Hour)},
		{Kind: "docs", ID: "nonLark", Source: "extchat", URL: "https://example.com/docs/ignore", At: testNow.Add(-time.Hour)},
	}

	if err := w.svc.runSync(t.Context(), key); err != nil {
		t.Fatalf("first runSync: %v", err)
	}
	items, err := w.svc.Connector().(interface{ ItemSource() kbwire.ItemSource }).ItemSource().Items(t.Context())
	if err != nil {
		t.Fatalf("connector Items: %v", err)
	}
	byKey := map[string]kbwire.Item{}
	for _, it := range items {
		byKey[it.CanonicalKey] = it
	}
	if it, ok := byKey[larksyncwire.KeyDoc+"dox000000000016xxxxxxxxxxxx"]; !ok || it.Kind != "docs" || it.Content != "external doc body" || !hasSourceChannel(it.Sources, larksyncwire.ConnectorID) {
		t.Fatalf("external doc item = %+v (ok=%v)", it, ok)
	}
	if it, ok := byKey[larksyncwire.KeyDoc+"doxFromWiki"]; !ok || it.Kind != "docs" || it.Content != "external wiki body" || !slices.Contains(it.Aliases, "wik000000000005xxxxxxxxxxxx") || !hasSourceChannel(it.Sources, larksyncwire.ConnectorID) {
		t.Fatalf("external wiki item = %+v (ok=%v)", it, ok)
	}
	if it, ok := byKey[larksyncwire.KeyMinute+"obcnExt100000000"]; !ok || it.Kind != "meetings" || it.Content != "Speaker: external minute transcript" || !hasSourceChannel(it.Sources, larksyncwire.ConnectorID) {
		t.Fatalf("external minute item = %+v (ok=%v)", it, ok)
	}

	// Second run 5 minutes later: doxDenied stays in links_queue backoff and is not re-fetched; already-indexed items are skipped.
	deniedCalls := f.count("/open-apis/docx/v1/documents/dox000000000010xxxxxxxxxxxx")
	clk.advance(5 * time.Minute)
	w.clock = clk.t
	if err := w.svc.runSync(t.Context(), key); err != nil {
		t.Fatalf("second runSync: %v", err)
	}
	if got := f.count("/open-apis/docx/v1/documents/dox000000000010xxxxxxxxxxxx"); got != deniedCalls {
		t.Errorf("forbidden external link was retried during backoff: calls %d -> %d", deniedCalls, got)
	}
}

func hasSourceChannel(refs []kbwire.SourceRef, channel string) bool {
	return slices.ContainsFunc(refs, func(r kbwire.SourceRef) bool { return r.Channel == channel })
}

// A persisted minutes_search page_token rejected as expired or invalid (in either the first-pass backfill or a
// resumed incremental pass) is discarded and pagination restarts from page 1 of the current window and phase.
// Already-indexed minutes are skipped without re-fetching or duplicating writes, and the cursor advances cleanly.
func TestMinuteSearchRecoversFromExpiredPageToken(t *testing.T) {
	item := func(tok string) map[string]any {
		return map[string]any{"token": tok, "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/" + tok}}
	}
	t.Run("first_pass", func(t *testing.T) {
		clk := &fakeClock{t: testNow}
		f := newFakeOpen(t, clk)
		emptyDocs(f)
		w0Start := testNow.Add(-minuteSearchWindow).UTC().Format(time.RFC3339)
		var phase0Pages []string
		f.handle(minuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			filter, _ := body["filter"].(map[string]any)
			ct, _ := filter["create_time"].(map[string]any)
			if ct == nil || ct["start_time"] != w0Start || filter["owner_ids"] != nil || filter["participant_ids"] != nil {
				writeData(w, map[string]any{"items": []any{}})
				return
			}
			tok := r.URL.Query().Get("page_token")
			phase0Pages = append(phase0Pages, tok)
			switch tok {
			case "stale_tok":
				writeCode(w, http.StatusBadRequest, 2091002, "page_token is invalid or expired, please start a new search")
			case "":
				writeData(w, map[string]any{"has_more": true, "page_token": "fresh_2", "items": []any{item("obcnOld000000000")}})
			case "fresh_2":
				writeData(w, map[string]any{"items": []any{item("obcnNew000000000")}})
			default:
				t.Errorf("unexpected page_token %q", tok)
				writeData(w, map[string]any{"items": []any{}})
			}
		})
		created := testNow.Add(-2 * time.Hour)
		for _, tok := range []string{"obcnOld000000000", "obcnNew000000000"} {
			f.data("/open-apis/minutes/v1/minutes/"+tok, map[string]any{"minute": map[string]any{"title": "Meeting " + tok, "create_time": msgTime(created), "url": "https://tenant.feishu.cn/minutes/" + tok}})
			f.handle("/open-apis/minutes/v1/minutes/"+tok+"/transcript", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("Speaker: " + tok + "\n"))
			})
		}

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", larksyncwire.TierDocs)
		idx := newMemIndex()
		idx.recs[larksyncwire.KeyMinute+"obcnOld000000000"] = larksyncwire.IndexRecord{
			Key:      larksyncwire.KeyMinute + "obcnOld000000000",
			Kind:     recMinute,
			Revision: created.Unix(),
			BodyHash: hashOf("Speaker: obcnOld000000000"),
			Sources:  []larksyncwire.SourceRef{{Channel: larksyncwire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: larksyncwire.EntryMinuteSearch, SeenAt: testNow.Add(-time.Hour)}},
		}
		staleCursor, _ := json.Marshal(minuteSearchProgress{
			Version:    searchProgressV2,
			WindowEnd:  testNow.Unix(),
			Floor:      testNow.Add(-minuteSearchLookback).Unix(),
			Phase:      0,
			Page:       "stale_tok",
			WindowHits: 1,
			Started:    testNow.Unix(),
			PassHits:   1,
		})
		cursors := map[string]string{
			larksyncwire.ResDrive:              secs(testNow),
			larksyncwire.ResDrive + fullSuffix: "1",
			larksyncwire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
			larksyncwire.ResMinuteSearch:       string(staleCursor),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res.Errors) != 0 || res.Partial {
			t.Fatalf("run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
		}
		if want := []string{"stale_tok", "", "fresh_2"}; !slices.Equal(phase0Pages, want) {
			t.Errorf("phase 0 page_tokens = %v, want %v", phase0Pages, want)
		}
		if c := f.count("/open-apis/minutes/v1/minutes/obcnOld000000000"); c != 0 {
			t.Errorf("already-indexed obcnOld000000000 fetched %d times, want 0", c)
		}
		if _, dup := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnOld000000000"); dup {
			t.Error("already-indexed obcnOld000000000 was handed over again")
		}
		if m, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnNew000000000"); !ok || m.Body != "Speaker: obcnNew000000000" {
			t.Fatalf("obcnNew000000000 = %+v (ok=%v), want delivered after restart", m, ok)
		}
		var prog minuteSearchProgress
		if err := json.Unmarshal([]byte(res.Cursors[larksyncwire.ResMinuteSearch]), &prog); err != nil || !prog.Done || prog.Page != "" {
			t.Fatalf("cursor = %+v err=%v, want done with empty page", prog, err)
		}
	})

	t.Run("incremental_pass", func(t *testing.T) {
		clk := &fakeClock{t: testNow}
		f := newFakeOpen(t, clk)
		emptyDocs(f)
		prevSince := testNow.Add(-2 * time.Hour)
		resumedEnd := testNow.Add(-time.Hour)
		var phase0Pages []string
		f.handle(minuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			filter, _ := body["filter"].(map[string]any)
			if filter["owner_ids"] != nil || filter["participant_ids"] != nil {
				writeData(w, map[string]any{"items": []any{}})
				return
			}
			tok := r.URL.Query().Get("page_token")
			phase0Pages = append(phase0Pages, tok)
			switch tok {
			case "inc_stale":
				writeCode(w, http.StatusBadRequest, 2091002, "page_token is invalid or expired, please start a new search")
			case "":
				writeData(w, map[string]any{"has_more": true, "page_token": "inc_fresh", "items": []any{item("obcnInc100000000")}})
			case "inc_fresh":
				writeData(w, map[string]any{"items": []any{item("obcnInc200000000")}})
			default:
				t.Errorf("unexpected incremental page_token %q", tok)
				writeData(w, map[string]any{"items": []any{}})
			}
		})
		created := testNow.Add(-90 * time.Minute)
		for _, tok := range []string{"obcnInc100000000", "obcnInc200000000"} {
			f.data("/open-apis/minutes/v1/minutes/"+tok, map[string]any{"minute": map[string]any{"title": "Meeting " + tok, "create_time": msgTime(created), "url": "https://tenant.feishu.cn/minutes/" + tok}})
			f.handle("/open-apis/minutes/v1/minutes/"+tok+"/transcript", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("Speaker: " + tok + "\n"))
			})
		}

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", larksyncwire.TierDocs)
		idx := newMemIndex()
		idx.recs[larksyncwire.KeyMinute+"obcnInc100000000"] = larksyncwire.IndexRecord{
			Key:      larksyncwire.KeyMinute + "obcnInc100000000",
			Kind:     recMinute,
			Revision: created.Unix(),
			BodyHash: hashOf("Speaker: obcnInc100000000"),
			Sources:  []larksyncwire.SourceRef{{Channel: larksyncwire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: larksyncwire.EntryMinuteSearch, SeenAt: resumedEnd}},
		}
		staleCursor, _ := json.Marshal(minuteSearchProgress{
			Version: searchProgressV2,
			Done:    true,
			Since:   prevSince.Unix(),
			Started: resumedEnd.Unix(),
			Phase:   0,
			Page:    "inc_stale",
		})
		cursors := map[string]string{
			larksyncwire.ResDrive:              secs(testNow),
			larksyncwire.ResDrive + fullSuffix: "1",
			larksyncwire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
			larksyncwire.ResMinuteSearch:       string(staleCursor),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res.Errors) != 0 || res.Partial {
			t.Fatalf("incremental run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
		}
		if want := []string{"inc_stale", "", "inc_fresh"}; !slices.Equal(phase0Pages, want) {
			t.Errorf("incremental phase 0 page_tokens = %v, want %v", phase0Pages, want)
		}
		if c := f.count("/open-apis/minutes/v1/minutes/obcnInc100000000"); c != 0 {
			t.Errorf("already-indexed obcnInc100000000 fetched %d times, want 0", c)
		}
		if m, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnInc200000000"); !ok || m.Body != "Speaker: obcnInc200000000" {
			t.Fatalf("obcnInc200000000 = %+v (ok=%v), want delivered", m, ok)
		}
		var prog minuteSearchProgress
		if err := json.Unmarshal([]byte(res.Cursors[larksyncwire.ResMinuteSearch]), &prog); err != nil || !prog.Done || prog.Page != "" || prog.Started != 0 || prog.Since != resumedEnd.Unix() {
			t.Fatalf("incremental cursor = %+v err=%v", prog, err)
		}
	})
}

// A persisted docs_search page_token rejected as expired/invalid (including via OpenAPI v2 error.field_violations)
// is discarded and pagination restarts from page 1 of the current window and phase without duplicating indexed docs.
// If budget expires right after clearing the stale token, the cleared cursor is still saved as partial.
func TestDocSearchRecoversFromExpiredPageToken(t *testing.T) {
	t.Run("field_violations_restart", func(t *testing.T) {
		clk := &fakeClock{t: testNow}
		f := newFakeOpen(t, clk)
		emptyDocs(f)
		w0Start := testNow.Add(-docSearchWindow).Unix()
		var openPages []string
		f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ws, _, mode := docSearchRange(t, body)
			if mode != "open_time" || ws != w0Start {
				writeData(w, map[string]any{"res_units": []any{}})
				return
			}
			page, _ := body["page_token"].(string)
			openPages = append(openPages, page)
			switch page {
			case "stale_doc_tok":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 99992402,
					"msg":  "field validation failed",
					"error": map[string]any{
						"field_violations": []any{
							map[string]any{"field": "page_token", "description": "page_token is expired", "value": "secret_should_not_appear"},
						},
					},
				})
			case "":
				writeData(w, map[string]any{"has_more": true, "page_token": "fresh_doc_2", "res_units": []any{
					searchUnitOf("DOC", "dox000000000022xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000022xxxxxxxxxxxx", searchEdited),
				}})
			case "fresh_doc_2":
				writeData(w, map[string]any{"res_units": []any{
					searchUnitOf("DOC", "dox000000000021xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000021xxxxxxxxxxxx", searchEdited),
				}})
			default:
				t.Errorf("unexpected docs page_token %q", page)
				writeData(w, map[string]any{"res_units": []any{}})
			}
		})
		docxDoc(f, "dox000000000022xxxxxxxxxxxx", 2, "held body")
		docxDoc(f, "dox000000000021xxxxxxxxxxxx", 1, "fresh body")

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", larksyncwire.TierDocs)
		idx := newMemIndex()
		idx.recs[larksyncwire.KeyDoc+"dox000000000022xxxxxxxxxxxx"] = larksyncwire.IndexRecord{
			Key:      larksyncwire.KeyDoc + "dox000000000022xxxxxxxxxxxx",
			Kind:     recDoc,
			Revision: 2,
			BodyHash: hashOf("held body"),
			Sources:  []larksyncwire.SourceRef{{Channel: larksyncwire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: larksyncwire.EntryDocSearch, SeenAt: testNow.Add(-time.Hour)}},
		}
		staleCursor, _ := json.Marshal(docSearchProgress{
			Version:    searchProgressV2,
			WindowEnd:  testNow.Unix(),
			Floor:      testNow.Add(-docSearchMaxLookback).Unix(),
			Phase:      0,
			Page:       "stale_doc_tok",
			WindowHits: 1,
			Started:    testNow.Unix(),
			PassHits:   1,
		})
		cursors := map[string]string{
			larksyncwire.ResDrive:              secs(testNow),
			larksyncwire.ResDrive + fullSuffix: "1",
			larksyncwire.ResDocSearch:          string(staleCursor),
			larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res.Errors) != 0 || res.Partial {
			t.Fatalf("run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
		}
		if want := []string{"stale_doc_tok", "", "fresh_doc_2"}; !slices.Equal(openPages, want) {
			t.Errorf("doc_search page_tokens = %v, want %v", openPages, want)
		}
		if c := f.count("/open-apis/docx/v1/documents/dox000000000022xxxxxxxxxxxx/blocks"); c != 0 {
			t.Errorf("already-indexed dox000000000022xxxxxxxxxxxx blocks read %d times, want 0", c)
		}
		if _, dup := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000022xxxxxxxxxxxx"); dup {
			t.Error("already-indexed dox000000000022xxxxxxxxxxxx was handed over again")
		}
		if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000021xxxxxxxxxxxx"); !ok || d.Body != "fresh body" {
			t.Fatalf("dox000000000021xxxxxxxxxxxx = %+v (ok=%v), want delivered", d, ok)
		}
		if prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch]); !prog.Done || prog.Page != "" {
			t.Fatalf("cursor = %+v, want done with empty page", prog)
		}
	})

	t.Run("budget_exhausted_after_clearing_stale_token", func(t *testing.T) {
		clk := &fakeClock{t: testNow}
		f := newFakeOpen(t, clk)
		emptyDocs(f)
		f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if page, _ := body["page_token"].(string); page == "stale_doc_tok" {
				clk.advance(2 * time.Minute)
				writeCode(w, http.StatusBadRequest, 10003, "page_token is invalid or expired, please start a new search")
				return
			}
			t.Errorf("unexpected retry after budget expired: %v", body)
			writeData(w, map[string]any{"res_units": []any{}})
		})

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", larksyncwire.TierDocs)
		b.Budget = time.Minute
		staleCursor, _ := json.Marshal(docSearchProgress{
			Version:   searchProgressV2,
			WindowEnd: testNow.Unix(),
			Floor:     testNow.Add(-docSearchMaxLookback).Unix(),
			Phase:     0,
			Page:      "stale_doc_tok",
			Started:   testNow.Unix(),
		})
		cursors := map[string]string{
			larksyncwire.ResDrive:              secs(testNow),
			larksyncwire.ResDrive + fullSuffix: "1",
			larksyncwire.ResDocSearch:          string(staleCursor),
			larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
		if err != nil || len(res.Errors) != 0 || !res.Partial {
			t.Fatalf("run: err=%v errors=%+v partial=%v", err, res.Errors, res.Partial)
		}
		prog := searchCursor(t, res.Cursors[larksyncwire.ResDocSearch])
		if prog.Done || prog.Page != "" || prog.WindowEnd != testNow.Unix() {
			t.Fatalf("cursor = %+v, want page cleared while keeping current window", prog)
		}
	})
}

// If the platform keeps rejecting fresh page_tokens within the same window/phase, both minutes_search and docs_search
// restart at most once and then fail cleanly instead of looping indefinitely.
func TestSearchStalePageTokenRestartsAtMostOncePerPhase(t *testing.T) {
	t.Run("minutes_search", func(t *testing.T) {
		clk := &fakeClock{t: testNow}
		f := newFakeOpen(t, clk)
		emptyDocs(f)
		var seenPages []string
		f.handle(minuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
			tok := r.URL.Query().Get("page_token")
			seenPages = append(seenPages, tok)
			if tok != "" {
				writeCode(w, http.StatusBadRequest, 2091002, "page_token is invalid or expired, please start a new search")
				return
			}
			writeData(w, map[string]any{"has_more": true, "page_token": "always_bad", "items": []any{}})
		})

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", larksyncwire.TierDocs)
		staleCursor, _ := json.Marshal(minuteSearchProgress{
			Version:   searchProgressV2,
			WindowEnd: testNow.Unix(),
			Floor:     testNow.Add(-minuteSearchLookback).Unix(),
			Phase:     0,
			Page:      "stale_tok",
			Started:   testNow.Unix(),
		})
		cursors := map[string]string{
			larksyncwire.ResDrive:              secs(testNow),
			larksyncwire.ResDrive + fullSuffix: "1",
			larksyncwire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
			larksyncwire.ResMinuteSearch:       string(staleCursor),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"stale_tok", "", "always_bad"}; !slices.Equal(seenPages, want) {
			t.Errorf("minutes page_tokens = %v, want %v", seenPages, want)
		}
		if len(res.Errors) != 1 || res.Errors[0].Resource != larksyncwire.ResMinuteSearch || res.Errors[0].Kind != larksyncwire.ErrKindOther {
			t.Fatalf("errors = %+v, want single minutes_search other error", res.Errors)
		}
	})

	t.Run("docs_search_incremental", func(t *testing.T) {
		clk := &fakeClock{t: testNow}
		f := newFakeOpen(t, clk)
		emptyDocs(f)
		var seenPages []string
		f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			page, _ := body["page_token"].(string)
			seenPages = append(seenPages, page)
			if page != "" {
				writeCode(w, http.StatusBadRequest, 10003, "invalid page_token")
				return
			}
			writeData(w, map[string]any{"has_more": true, "page_token": "always_bad", "res_units": []any{}})
		})

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", larksyncwire.TierDocs)
		cursors := map[string]string{
			larksyncwire.ResDrive:              secs(testNow),
			larksyncwire.ResDrive + fullSuffix: "1",
			larksyncwire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Add(-time.Hour).Unix()),
			larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"", "always_bad", "", "always_bad"}; !slices.Equal(seenPages, want) {
			t.Errorf("docs incremental page_tokens = %v, want %v", seenPages, want)
		}
		if len(res.Errors) != 1 || res.Errors[0].Resource != larksyncwire.ResDocSearch || res.Errors[0].Kind != larksyncwire.ErrKindOther {
			t.Fatalf("errors = %+v, want single docs_search other error", res.Errors)
		}
	})
}

func TestIsStalePageTokenError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"minutes_expired_msg", &larksyncwire.Error{Kind: larksyncwire.ErrKindOther, Msg: "page_token is invalid or expired, please start a new search"}, true},
		{"field_violation_msg", &larksyncwire.Error{Kind: larksyncwire.ErrKindOther, Msg: "field validation failed (page_token: page_token is expired)"}, true},
		{"space_page_token", &larksyncwire.Error{Kind: larksyncwire.ErrKindOther, Msg: "invalid page token"}, true},
		{"auth_kind_ignored", &larksyncwire.Error{Kind: larksyncwire.ErrKindAuth, Msg: "page_token expired"}, false},
		{"scope_kind_ignored", &larksyncwire.Error{Kind: larksyncwire.ErrKindScope, Msg: "page_token invalid"}, false},
		{"rate_limit_ignored", &larksyncwire.Error{Kind: larksyncwire.ErrKindRateLimited, Msg: "page_token expired"}, false},
		{"unrelated_other", &larksyncwire.Error{Kind: larksyncwire.ErrKindOther, Msg: "invalid filter parameter"}, false},
		{"nil_error", nil, false},
	}
	for _, tc := range cases {
		if got := isStalePageTokenError(tc.err); got != tc.want {
			t.Errorf("%s: isStalePageTokenError(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
	if got := errorEnvelopeDetail(json.RawMessage(`{"field_violations":[{"field":"page_token","description":"invalid","value":"tok_secret"}]}`)); got != "page_token: invalid" {
		t.Errorf("errorEnvelopeDetail = %q, want %q", got, "page_token: invalid")
	}
}

// When an incremental doc_search pass hits docSearchIncPages (either mid-phase 0 or right as phase 0 finishes before
// phase 1 starts), it marks the run partial, preserves Since, and saves resumable cursor state so the next run picks
// up the remaining open_time pages and the creator_ids phase without permanently skipping documents.
func TestDocSearchIncrementalPageCapMarksPartialAndResumes(t *testing.T) {
	t.Run("phase0_overflow_resumes_page_and_creator_phase", func(t *testing.T) {
		clk := &fakeClock{t: testNow}
		f := newFakeOpen(t, clk)
		emptyDocs(f)
		prevSince := testNow.Add(-10 * time.Hour)
		overflowEdited := testNow.Add(-3 * time.Minute)
		createdEdited := testNow.Add(-2 * time.Minute)
		totalOpenPages := docSearchIncPages + 1
		var seen []string
		f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ws, we, mode := docSearchRange(t, body)
			page, _ := body["page_token"].(string)
			seen = append(seen, fmt.Sprintf("%s:%d..%d:%s", mode, ws, we, page))
			if mode == "creator" {
				writeData(w, map[string]any{"res_units": []any{
					searchUnitOf("DOC", "dox000000000009xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000009xxxxxxxxxxxx", createdEdited),
				}})
				return
			}
			idx := 1
			if page != "" {
				_, _ = fmt.Sscanf(page, "p%d", &idx)
			}
			tok := fmt.Sprintf("doxP%d", idx)
			edited := testNow.Add(-time.Duration(idx) * time.Minute)
			if idx == totalOpenPages {
				tok = "doxOverflow"
				edited = overflowEdited
			}
			resp := map[string]any{"res_units": []any{
				searchUnitOf("DOC", tok, "DOCX", "https://tenant.feishu.cn/docx/"+tok, edited),
			}}
			if idx < totalOpenPages {
				resp["has_more"] = true
				resp["page_token"] = fmt.Sprintf("p%d", idx+1)
			}
			writeData(w, resp)
		})
		for i := 1; i < totalOpenPages; i++ {
			docxDoc(f, fmt.Sprintf("doxP%d", i), 1, fmt.Sprintf("body %d", i))
		}
		docxDoc(f, "doxOverflow", 1, "overflow body")
		docxDoc(f, "dox000000000009xxxxxxxxxxxx", 1, "created body")

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", larksyncwire.TierDocs)
		idx := newMemIndex()
		cursors := map[string]string{
			larksyncwire.ResDrive:              secs(testNow),
			larksyncwire.ResDrive + fullSuffix: "1",
			larksyncwire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, prevSince.Unix(), prevSince.Unix()),
			larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
		}

		res1, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res1.Errors) != 0 {
			t.Fatalf("run 1: err=%v errors=%+v", err, res1.Errors)
		}
		if !res1.Partial {
			t.Fatal("run 1 hitting docSearchIncPages was not marked partial")
		}
		if _, ok := docByKey(res1.Docs, larksyncwire.KeyDoc+"doxOverflow"); ok {
			t.Fatal("doxOverflow should not have been fetched in run 1")
		}
		if _, ok := docByKey(res1.Docs, larksyncwire.KeyDoc+"dox000000000009xxxxxxxxxxxx"); ok {
			t.Fatal("dox000000000009xxxxxxxxxxxx should not have been fetched in run 1")
		}
		prog1 := searchCursor(t, res1.Cursors[larksyncwire.ResDocSearch])
		if !prog1.Done || prog1.Since != prevSince.Unix() || prog1.Started != testNow.Unix() || prog1.Phase != 0 || prog1.Page != fmt.Sprintf("p%d", totalOpenPages) {
			t.Fatalf("run 1 cursor = %+v, want done=true since=%d started=%d phase=0 page=p%d", prog1, prevSince.Unix(), testNow.Unix(), totalOpenPages)
		}

		// Run 2 resumes the exact same window from p26 and then completes phase 1 before advancing Since.
		clk.advance(5 * time.Minute)
		seenBeforeRun2 := len(seen)
		res2, err := s.Run(t.Context(), b, staticToken("tok"), res1.Cursors, idx)
		if err != nil || len(res2.Errors) != 0 || res2.Partial {
			t.Fatalf("run 2: err=%v errors=%+v partial=%v", err, res2.Errors, res2.Partial)
		}
		if d, ok := docByKey(res2.Docs, larksyncwire.KeyDoc+"doxOverflow"); !ok || d.Body != "overflow body" {
			t.Fatalf("doxOverflow = %+v (ok=%v), want delivered in run 2", d, ok)
		}
		if d, ok := docByKey(res2.Docs, larksyncwire.KeyDoc+"dox000000000009xxxxxxxxxxxx"); !ok || d.Body != "created body" {
			t.Fatalf("dox000000000009xxxxxxxxxxxx = %+v (ok=%v), want delivered in run 2", d, ok)
		}
		wantWindow := fmt.Sprintf("%d..%d", prevSince.Add(-editOverlap).Unix(), testNow.Unix())
		wantRun2 := []string{
			fmt.Sprintf("open_time:%s:p%d", wantWindow, totalOpenPages),
			fmt.Sprintf("creator:%s:", wantWindow),
		}
		if gotRun2 := seen[seenBeforeRun2:]; !slices.Equal(gotRun2, wantRun2) {
			t.Fatalf("run 2 searches = %v, want %v", gotRun2, wantRun2)
		}
		prog2 := searchCursor(t, res2.Cursors[larksyncwire.ResDocSearch])
		if !prog2.Done || prog2.Since != testNow.Unix() || prog2.Started != 0 || prog2.Phase != 0 || prog2.Page != "" || prog2.LastHits != totalOpenPages+1 {
			t.Fatalf("run 2 cursor = %+v, want completed since=%d last_hits=%d", prog2, testNow.Unix(), totalOpenPages+1)
		}
	})

	t.Run("phase0_exact_cap_resumes_creator_phase", func(t *testing.T) {
		clk := &fakeClock{t: testNow}
		f := newFakeOpen(t, clk)
		emptyDocs(f)
		prevSince := testNow.Add(-10 * time.Hour)
		createdEdited := testNow.Add(-2 * time.Minute)
		var seen []string
		f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ws, we, mode := docSearchRange(t, body)
			page, _ := body["page_token"].(string)
			seen = append(seen, fmt.Sprintf("%s:%d..%d:%s", mode, ws, we, page))
			if mode == "creator" {
				writeData(w, map[string]any{"res_units": []any{
					searchUnitOf("DOC", "dox000000000009xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000009xxxxxxxxxxxx", createdEdited),
				}})
				return
			}
			idx := 1
			if page != "" {
				_, _ = fmt.Sscanf(page, "p%d", &idx)
			}
			tok := fmt.Sprintf("doxExact%d", idx)
			resp := map[string]any{"res_units": []any{
				searchUnitOf("DOC", tok, "DOCX", "https://tenant.feishu.cn/docx/"+tok, testNow.Add(-time.Duration(idx)*time.Minute)),
			}}
			if idx < docSearchIncPages {
				resp["has_more"] = true
				resp["page_token"] = fmt.Sprintf("p%d", idx+1)
			}
			writeData(w, resp)
		})
		for i := 1; i <= docSearchIncPages; i++ {
			docxDoc(f, fmt.Sprintf("doxExact%d", i), 1, fmt.Sprintf("exact body %d", i))
		}
		docxDoc(f, "dox000000000009xxxxxxxxxxxx", 1, "created body")

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", larksyncwire.TierDocs)
		idx := newMemIndex()
		cursors := map[string]string{
			larksyncwire.ResDrive:              secs(testNow),
			larksyncwire.ResDrive + fullSuffix: "1",
			larksyncwire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, prevSince.Unix(), prevSince.Unix()),
			larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, testNow.Unix()),
		}

		res1, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res1.Errors) != 0 {
			t.Fatalf("run 1: err=%v errors=%+v", err, res1.Errors)
		}
		if !res1.Partial {
			t.Fatal("run 1 ending phase 0 right at docSearchIncPages was not marked partial")
		}
		prog1 := searchCursor(t, res1.Cursors[larksyncwire.ResDocSearch])
		if !prog1.Done || prog1.Since != prevSince.Unix() || prog1.Started != testNow.Unix() || prog1.Phase != 1 || prog1.Page != "" {
			t.Fatalf("run 1 cursor = %+v, want done=true since=%d started=%d phase=1 page=''", prog1, prevSince.Unix(), testNow.Unix())
		}

		clk.advance(5 * time.Minute)
		seenBeforeRun2 := len(seen)
		res2, err := s.Run(t.Context(), b, staticToken("tok"), res1.Cursors, idx)
		if err != nil || len(res2.Errors) != 0 || res2.Partial {
			t.Fatalf("run 2: err=%v errors=%+v partial=%v", err, res2.Errors, res2.Partial)
		}
		if d, ok := docByKey(res2.Docs, larksyncwire.KeyDoc+"dox000000000009xxxxxxxxxxxx"); !ok || d.Body != "created body" {
			t.Fatalf("dox000000000009xxxxxxxxxxxx = %+v (ok=%v), want delivered in run 2", d, ok)
		}
		wantWindow := fmt.Sprintf("%d..%d", prevSince.Add(-editOverlap).Unix(), testNow.Unix())
		wantRun2 := []string{fmt.Sprintf("creator:%s:", wantWindow)}
		if gotRun2 := seen[seenBeforeRun2:]; !slices.Equal(gotRun2, wantRun2) {
			t.Fatalf("run 2 searches = %v, want %v", gotRun2, wantRun2)
		}
		prog2 := searchCursor(t, res2.Cursors[larksyncwire.ResDocSearch])
		if !prog2.Done || prog2.Since != testNow.Unix() || prog2.Started != 0 || prog2.Phase != 0 || prog2.Page != "" || prog2.LastHits != docSearchIncPages+1 {
			t.Fatalf("run 2 cursor = %+v, want completed since=%d last_hits=%d", prog2, testNow.Unix(), docSearchIncPages+1)
		}
	})
}

func TestMinuteSearchIncrementalMidPageBudgetDoesNotPinCursor(t *testing.T) {
	t.Run("mid-page-0 budget exhaustion leaves cursor unpinned so next run advances end_time", func(t *testing.T) {
		clk := &fakeClock{t: testNow}
		f := newFakeOpen(t, clk)
		emptyDocs(f)
		prevSince := testNow.Add(-10 * time.Hour)
		var endTimes []string
		f.handle(minuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if filter, ok := body["filter"].(map[string]any); ok {
				if ct, ok := filter["create_time"].(map[string]any); ok {
					if endStr, ok := ct["end_time"].(string); ok {
						endTimes = append(endTimes, endStr)
					}
				}
			}
			writeData(w, map[string]any{"items": []any{
				map[string]any{"token": "obcnB10000000000", "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/obcnB10000000000"}},
				map[string]any{"token": "obcnB20000000000", "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/obcnB20000000000"}},
			}})
		})
		for _, tok := range []string{"obcnB10000000000", "obcnB20000000000"} {
			tok := tok
			f.handle("/open-apis/minutes/v1/minutes/"+tok, func(w http.ResponseWriter, _ *http.Request) {
				writeData(w, map[string]any{"minute": map[string]any{
					"title": "Meeting " + tok, "create_time": fmt.Sprintf("%d", testNow.Add(-time.Hour).UnixMilli()),
					"url": "https://tenant.feishu.cn/minutes/" + tok,
				}})
			})
		}
		f.handle("/open-apis/minutes/v1/minutes/obcnB10000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
			clk.advance(2 * time.Minute) // exhaust budget mid-page-0 after first hit
			_, _ = w.Write([]byte("Speaker 1: first minute\n"))
		})
		f.handle("/open-apis/minutes/v1/minutes/obcnB20000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("Speaker 2: second minute\n"))
		})

		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", larksyncwire.TierDocs)
		b.Budget = time.Minute
		idx := newMemIndex()
		cursors := map[string]string{
			larksyncwire.ResDrive:              secs(testNow),
			larksyncwire.ResDrive + fullSuffix: "1",
			larksyncwire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, testNow.Unix(), testNow.Unix()),
			larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, prevSince.Unix()),
		}

		res1, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil || len(res1.Errors) != 0 {
			t.Fatalf("run 1: err=%v errors=%+v", err, res1.Errors)
		}
		if !res1.Partial {
			t.Fatal("run 1 exhausting budget mid-page-0 was not marked partial")
		}
		if _, ok := docByKey(res1.Docs, larksyncwire.KeyMinute+"obcnB10000000000"); !ok {
			t.Fatal("obcnB10000000000 read before budget ran out was dropped")
		}
		if _, ok := docByKey(res1.Docs, larksyncwire.KeyMinute+"obcnB20000000000"); ok {
			t.Fatal("obcnB20000000000 should not have been read after budget expired")
		}
		if raw, moved := res1.Cursors[larksyncwire.ResMinuteSearch]; moved {
			t.Fatalf("minutes_search cursor was pinned on mid-page-0 budget exhaustion: %s", raw)
		}

		// Merge moved cursors and run again 3 hours later: the window end must advance to the new run start.
		nextCursors := map[string]string{}
		for k, v := range cursors {
			nextCursors[k] = v
		}
		for k, v := range res1.Cursors {
			nextCursors[k] = v
		}
		clk.t = testNow.Add(3 * time.Hour)
		laterStart := clk.t
		endTimes = nil
		b.Budget = 0
		res2, err := s.Run(t.Context(), b, staticToken("tok"), nextCursors, idx)
		if err != nil || len(res2.Errors) != 0 || res2.Partial {
			t.Fatalf("run 2: err=%v errors=%+v partial=%v", err, res2.Errors, res2.Partial)
		}
		if len(endTimes) == 0 {
			t.Fatal("run 2 made no minute search requests")
		}
		wantEnd := laterStart.UTC().Format(time.RFC3339)
		if endTimes[0] != wantEnd {
			t.Fatalf("run 2 end_time = %q, want %q (not pinned to aborted run)", endTimes[0], wantEnd)
		}
		var prog minuteSearchProgress
		if err := json.Unmarshal([]byte(res2.Cursors[larksyncwire.ResMinuteSearch]), &prog); err != nil || !prog.Done || prog.Since != laterStart.Unix() {
			t.Fatalf("run 2 cursor = %q (%+v), want done with since=%d", res2.Cursors[larksyncwire.ResMinuteSearch], prog, laterStart.Unix())
		}
	})

	t.Run("clock behind Since clamps Started to winStart", func(t *testing.T) {
		clk := &fakeClock{t: testNow}
		f := newFakeOpen(t, clk)
		emptyDocs(f)
		f.handle(minuteSearchPath, func(w http.ResponseWriter, _ *http.Request) {
			writeData(w, map[string]any{"items": []any{}})
		})

		futureSince := testNow.Add(48 * time.Hour)
		wantMinSince := futureSince.Add(-minuteSearchOverlap).Unix()
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", larksyncwire.TierDocs)
		cursors := map[string]string{
			larksyncwire.ResDrive:              secs(testNow),
			larksyncwire.ResDrive + fullSuffix: "1",
			larksyncwire.ResDocSearch:          fmt.Sprintf(`{"v":2,"done":true,"since":%d,"newest":%d}`, testNow.Unix(), testNow.Unix()),
			larksyncwire.ResMinuteSearch:       fmt.Sprintf(`{"v":2,"done":true,"since":%d}`, futureSince.Unix()),
		}

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
		if err != nil || len(res.Errors) != 0 {
			t.Fatalf("run: err=%v errors=%+v", err, res.Errors)
		}
		var prog minuteSearchProgress
		if err := json.Unmarshal([]byte(res.Cursors[larksyncwire.ResMinuteSearch]), &prog); err != nil {
			t.Fatalf("decode cursor %q: %v", res.Cursors[larksyncwire.ResMinuteSearch], err)
		}
		if prog.Since != wantMinSince {
			t.Fatalf("prog.Since = %d, want clamped %d (not moved back to %d)", prog.Since, wantMinSince, testNow.Unix())
		}
	})
}
