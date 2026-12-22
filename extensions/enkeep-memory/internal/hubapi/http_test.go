package hubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// fakeHub answers the routes as the hub writes them (placeholder data only) and records the queries it got.
type fakeHub struct {
	mu      sync.Mutex
	queries []string // "<path>?<query>"
	deny    map[string]string
	errorsK bool // folds carry errors and tool_names (hub fold metadata capability)
	paged   bool // the history applies since / before and pages with a cursor (hub history paging capability)
}

func (f *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.queries = append(f.queries, r.URL.Path+"?"+r.URL.RawQuery)
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer tok-placeholder" {
		w.WriteHeader(401)
		return
	}
	if scope, ok := f.deny[r.URL.Path]; ok {
		w.WriteHeader(403)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "not granted", "code": "permission_denied", "scope": scope})
		return
	}
	t := func(s string) string { return "2026-11-0" + s + "T10:00:00Z" }
	var body any
	switch r.URL.Path {
	case "/api/v1/sessions":
		body = map[string]any{"sessions": []map[string]any{
			{"machine_id": "m1", "session_id": "s-work", "title": "project-x", "updated_at": t("3"), "assistant": false, "status": "done"},
			{"machine_id": "m1", "session_id": "s-health", "title": "health", "updated_at": t("3"), "assistant": true, "space": "health"},
			{"machine_id": "m1", "session_id": "s-main", "title": "main", "updated_at": t("3"), "assistant": true},
		}, "has_more": false}
	case "/api/v1/sessions/m1/s-work/items":
		fold := map[string]any{"items": 3, "tools": 2, "through_seq": 4, "changes": []map[string]any{{"path": "/repo/project-x/a.go"}}}
		if f.errorsK {
			fold["errors"], fold["tool_names"] = 1, []string{"Bash", "Edit"}
		}
		body = map[string]any{"items": []map[string]any{
			{"id": "1", "seq": 1, "ts": t("3"), "role": "user", "kind": "text", "text": "do the thing for user-a"},
			{"id": "1b", "seq": 1, "ts": t("3"), "role": "user", "kind": "text", "text": "a supervision note", "source": map[string]any{"kind": "supervision"}},
			{"id": "2", "seq": 2, "ts": t("3"), "role": "assistant", "kind": "fold", "fold": fold},
			{"id": "5", "seq": 5, "ts": t("3"), "role": "assistant", "kind": "text", "text": "done"},
		}}
	case "/api/v1/sessions/m1/s-raw/items":
		// A hub answering from its conversation history with after_seq: the work comes unfolded.
		body = map[string]any{"items": []map[string]any{
			{"id": "1", "seq": 1, "ts": t("3"), "role": "user", "kind": "text", "text": "fix the build of project-x"},
			{"id": "2", "seq": 2, "ts": t("3"), "role": "assistant", "kind": "tool_use", "tool_name": "Bash", "tool_input": map[string]any{"command": "make"}},
			{"id": "3", "seq": 3, "ts": t("3"), "role": "user", "kind": "tool_result", "text": "error", "is_error": true},
			{"id": "4", "seq": 4, "ts": t("3"), "role": "assistant", "kind": "tool_use", "tool_name": "Edit", "tool_input": map[string]any{"file_path": "/repo/a.go"}},
			{"id": "5", "seq": 5, "ts": t("3"), "role": "assistant", "kind": "text", "text": "fixed"},
		}}
	case "/api/v1/interactions/history":
		if f.paged {
			// An extension's token: the private and health cards are left out but still take their place, so the first
			// page is empty with a cursor, the second holds the one card with a cursor, the third ends.
			card := map[string]any{"interaction": map[string]any{"id": "c1", "machine_id": "m1", "session_id": "s-work", "kind": "question", "created_at": t("3"),
				"tool_name": "ask_user", "reversible": true, "deadline": t("4"),
				"questions": []map[string]any{{"question": "which option?", "recommend": "A (Recommended)", "options": []map[string]any{{"label": "A (Recommended)"}, {"label": "B"}}}}},
				"status": "resolved", "resolution": map[string]any{"answers": map[string]string{"which option?": "B"}}}
			switch r.URL.Query().Get("before_id") {
			case "":
				body = map[string]any{"interactions": []map[string]any{}, "next_before": t("4"), "next_before_id": "p2"}
			case "p2":
				body = map[string]any{"interactions": []map[string]any{card}, "next_before": t("3"), "next_before_id": "p3"}
			default:
				body = map[string]any{"interactions": []map[string]any{}}
			}
			break
		}
		body = map[string]any{"interactions": []map[string]any{
			{"interaction": map[string]any{"id": "c1", "machine_id": "m1", "session_id": "s-work", "kind": "question", "created_at": t("3"),
				"tool_name": "ask_user", "reversible": true, "deadline": t("4"),
				"questions": []map[string]any{{"question": "which option?", "recommend": "A (Recommended)", "options": []map[string]any{{"label": "A (Recommended)"}, {"label": "B"}}}}},
				"status": "resolved", "resolution": map[string]any{"answers": map[string]string{"which option?": "B"}}},
			{"interaction": map[string]any{"id": "c2", "machine_id": "m1", "session_id": "s-work", "kind": "question", "created_at": t("3"), "private": true,
				"questions": []map[string]any{{"question": "private one"}}}, "status": "resolved"},
			{"interaction": map[string]any{"id": "c3", "machine_id": "m1", "session_id": "s-health", "kind": "question", "created_at": t("3"),
				"questions": []map[string]any{{"question": "health one"}}}, "status": "resolved"},
			{"interaction": map[string]any{"id": "c4", "machine_id": "m1", "session_id": "s-work", "kind": "question", "created_at": t("1"),
				"questions": []map[string]any{{"question": "older one"}}}, "status": "dismissed"},
		}}
	case "/api/v1/todos":
		body = map[string]any{"todos": []map[string]any{
			{"id": "t1", "title": "ship project-x", "created_at": t("2"), "updated_at": t("3"), "done_at": t("3"), "done_reason": "merged"},
			{"id": "t2", "title": "health todo", "created_at": t("2"), "updated_at": t("3"), "spaces": []map[string]any{{"space": "health"}}},
		}}
	case "/api/v1/todos/t1/decisions":
		body = map[string]any{"decisions": []map[string]any{{"question": "which branch?", "choice": "main", "reason": "small change", "source": "card", "created_at": t("3")}}}
	case "/api/v1/assistant":
		body = map[string]any{"name": "x", "notes_effective": "I work on project-x."}
	case "/api/v1/notify":
		body = map[string]any{"sent": true}
	default:
		w.WriteHeader(404)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "no such route", "code": "not_found"})
		return
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeHub) asked(path string) []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []url.Values
	for _, q := range f.queries {
		p, raw, _ := cutQuery(q)
		if p == path {
			v, _ := url.ParseQuery(raw)
			out = append(out, v)
		}
	}
	return out
}

func cutQuery(s string) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == '?' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func newHTTP(t *testing.T, f *fakeHub) *HTTP {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &HTTP{Base: srv.URL, Token: "tok-placeholder"}
}

// Every space is read, the health space's too (0.2.0-beta.40): each session carries its space.
func TestHTTPSessionsEverySpace(t *testing.T) {
	f := &fakeHub{}
	h := newHTTP(t, f)
	ss, err := h.Sessions(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	spaces := map[string]string{}
	for _, s := range ss {
		spaces[s.ID] = s.Space
	}
	if len(ss) != 3 || spaces["s-health"] != "health" || spaces["s-main"] != "" || spaces["s-work"] != "" {
		t.Fatalf("sessions: %+v", ss)
	}
	if q := f.asked("/api/v1/sessions"); len(q) == 0 || q[0].Get("limit") == "" {
		t.Errorf("the paged list was not asked: %v", q)
	}
	_, _ = h.Items(context.Background(), "m1", "s-health", ItemsQuery{Fold: true})
	if len(f.asked("/api/v1/sessions/m1/s-health/items")) != 1 {
		t.Error("a health space session's items were not asked")
	}
	// A card from it carries the space.
	since := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	cs, _ := h.Interactions(context.Background(), InteractionsQuery{Since: since, Before: since.AddDate(0, 0, 1)})
	if len(cs) != 2 || cs[1].Question != "health one" || cs[1].Space != "health" || cs[0].Space != "" {
		t.Errorf("cards with their space: %+v", cs)
	}
}

func TestHTTPItemsFoldedAfter(t *testing.T) {
	f := &fakeHub{}
	h := newHTTP(t, f)
	items, err := h.Items(context.Background(), "m1", "s-work", ItemsQuery{Fold: true, After: 7})
	if err != nil {
		t.Fatal(err)
	}
	q := f.asked("/api/v1/sessions/m1/s-work/items")
	if len(q) != 1 || q[0].Get("fold_work") != "1" || q[0].Get("after_seq") != "7" || q[0].Has("through_seq") {
		t.Fatalf("query: %v", q)
	}
	kinds := map[string]int{}
	for _, it := range items {
		kinds[it.Kind]++
	}
	if kinds[KindUser] != 1 || kinds[KindNotice] != 1 || kinds[KindFold] != 1 || kinds[KindAgent] != 1 {
		t.Errorf("kinds: %v", kinds)
	}
	for _, it := range items {
		if it.Kind == KindFold {
			if it.Fold.Calls != 2 || it.Fold.To != 4 || len(it.Fold.Files) != 1 || it.Fold.Known {
				t.Errorf("fold without hub fold metadata: %+v", it.Fold)
			}
		}
	}
	f.errorsK = true
	items, _ = h.Items(context.Background(), "m1", "s-work", ItemsQuery{Fold: true})
	for _, it := range items {
		if it.Kind == KindFold && (!it.Fold.Known || it.Fold.Errors != 1 || len(it.Fold.Tools) != 2) {
			t.Errorf("fold with hub fold metadata: %+v", it.Fold)
		}
	}
	_, _ = h.Items(context.Background(), "m1", "s-work", ItemsQuery{From: 2, Through: 4})
	q = f.asked("/api/v1/sessions/m1/s-work/items")
	last := q[len(q)-1]
	if last.Get("from_seq") != "2" || last.Get("through_seq") != "4" || last.Has("fold_work") {
		t.Errorf("segment query: %v", last)
	}
}

func TestHTTPInteractionsFiltered(t *testing.T) {
	f := &fakeHub{}
	h := newHTTP(t, f)
	since := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	cs, err := h.Interactions(context.Background(), InteractionsQuery{Since: since, Before: since.AddDate(0, 0, 1)})
	var w *WaitingHub
	if !errors.As(err, &w) || w.Change != "H3" {
		t.Fatalf("a range without hub paging: want WaitingHub H3, got %v", err)
	}
	if len(cs) != 2 || cs[0].Question != "which option?" || cs[1].Question != "health one" {
		t.Fatalf("private and out-of-range cards must be dropped, the health space's kept: %+v", cs)
	}
	c := cs[0]
	if len(c.Options) != 2 || c.Recommend != "A (Recommended)" || len(c.Answers) != 1 || c.Answers[0] != "B" || c.AnsweredBy != "user" ||
		c.Tool != "ask_user" || c.Reversible == nil || !*c.Reversible || c.Deadline.IsZero() {
		t.Errorf("card: %+v", c)
	}
	if q := f.asked("/api/v1/interactions/history"); len(q) != 1 || q[0].Get("limit") != "500" || !q[0].Has("since") {
		t.Errorf("an old hub is asked once, with the range it ignores: %v", q)
	}
	f.paged = true
	cs, err = h.Interactions(context.Background(), InteractionsQuery{Since: since})
	if err != nil || len(cs) != 1 || cs[0].Question != "which option?" {
		t.Fatalf("with hub paging, pages are followed past an empty one to the end: %v %+v", err, cs)
	}
	q := f.asked("/api/v1/interactions/history")
	if len(q) != 4 || q[2].Get("before_id") != "p2" || q[3].Get("before_id") != "p3" {
		t.Errorf("with hub paging the cursor is followed until there is none: %v", q)
	}
}

func TestHTTPScopesAndWaits(t *testing.T) {
	f := &fakeHub{deny: map[string]string{"/api/v1/todos": "todos.read", "/api/v1/assistant": "assistant.ask"}}
	h := newHTTP(t, f)
	if _, err := h.Todos(context.Background(), time.Time{}); !errors.Is(err, ErrNoScope) {
		t.Errorf("403 with a scope: %v", err)
	}
	if _, err := h.AboutMe(context.Background()); !errors.Is(err, ErrNoScope) {
		t.Errorf("403 with a scope: %v", err)
	}
	var w *WaitingHub
	if _, err := h.Memories(context.Background(), true); !errors.As(err, &w) || w.Change != "H2" {
		t.Errorf("memories wait for hub memory read (H2): %v", err)
	}
	if _, err := h.Adoptions(context.Background()); !errors.Is(err, ErrWaitingHub) {
		t.Errorf("adoptions wait for hub exit adoption: %v", err)
	}
}

func TestHTTPTodosAboutNotify(t *testing.T) {
	f := &fakeHub{}
	h := newHTTP(t, f)
	ts, err := h.Todos(context.Background(), time.Time{})
	if err != nil || len(ts) != 2 || !ts[0].Done || ts[0].Reason != "merged" || ts[1].Title != "health todo" {
		t.Fatalf("to-dos (the health space's kept): %+v %v", ts, err)
	}
	ds, err := h.TodoDecisions(context.Background(), "t1")
	if err != nil || len(ds) != 1 || ds[0].Choice != "main" || ds[0].By != "card" {
		t.Fatalf("decisions: %+v %v", ds, err)
	}
	if q := f.asked("/api/v1/todos/t1/decisions"); q[0].Get("all") != "1" {
		t.Errorf("decisions query: %v", q)
	}
	about, err := h.AboutMe(context.Background())
	if err != nil || about != "I work on project-x." {
		t.Errorf("about me: %q %v", about, err)
	}
	if err := h.Notify(context.Background(), "t", "b"); err != nil {
		t.Errorf("notify: %v", err)
	}
	if h.Read("items") != 0 || h.Read("todos") == 0 {
		t.Errorf("bytes read: items %d todos %d", h.Read("items"), h.Read("todos"))
	}
}

func TestHTTPMemories(t *testing.T) {
	h := &HTTP{}
	var w *WaitingHub
	if _, err := h.Memories(context.Background(), false); !errors.As(err, &w) || w.Change != "H2" {
		t.Fatalf("without an RPC: %v", err)
	}
	answer := func(code string) func(context.Context, string, any, any) error {
		return func(_ context.Context, method string, _ any, out any) error {
			if method != "assistant.memory" {
				t.Fatalf("method %s", method)
			}
			if code != "" {
				return &ext.Error{Message: "no", Code: code}
			}
			return json.Unmarshal([]byte(`{"entries":[{"name":"a.md","type":"feedback","size":3,"modified":"2026-11-03T00:00:00Z","truncated":true}]}`), out)
		}
	}
	for code, want := range map[string]error{"unknown_method": &WaitingHub{}, "permission_denied": &WaitingHub{}, "machine_offline": ErrOffline, "assistant_offline": ErrOffline} {
		h.Call = answer(code)
		if _, err := h.Memories(context.Background(), true); !errors.Is(err, want) {
			t.Errorf("%s: %v", code, err)
		}
	}
	h.Call = answer("")
	ms, err := h.Memories(context.Background(), true)
	if err != nil || len(ms) != 1 || !ms[0].Truncated || ms[0].Type != "feedback" || !ms[0].Created.IsZero() {
		t.Fatalf("entries: %v %+v", err, ms)
	}
}

// A page asked folded that comes back unfolded (the hub's history page with after_seq) is folded here, as the hub
// would: one fold from the first call through the last, with its calls, files, errors and tools; a segment is not.
func TestHTTPItemsFoldsUnfoldedWork(t *testing.T) {
	h := newHTTP(t, &fakeHub{})
	items, err := h.Items(context.Background(), "m1", "s-raw", ItemsQuery{Fold: true})
	if err != nil {
		t.Fatal(err)
	}
	var folds []*Fold
	for _, it := range items {
		if it.Kind == KindToolUse || it.Kind == KindToolResult {
			t.Fatalf("unfolded work left: %+v", it)
		}
		if it.Kind == KindFold {
			folds = append(folds, it.Fold)
		}
	}
	if len(folds) != 1 || folds[0].From != 2 || folds[0].To != 4 || folds[0].Calls != 2 || folds[0].Errors != 1 ||
		len(folds[0].Files) != 1 || !folds[0].Known {
		t.Fatalf("folds %+v", folds)
	}
	seg, _ := h.Items(context.Background(), "m1", "s-raw", ItemsQuery{From: 2, Through: 4})
	n := 0
	for _, it := range seg {
		if it.Kind == KindToolUse {
			n++
		}
	}
	if n != 2 {
		t.Errorf("a segment stays unfolded: %d calls", n)
	}
}

// itemQueryRecorder records the raw query strings a test server received.
type itemQueryRecorder struct {
	mu      sync.Mutex
	queries []string
}

func (r *itemQueryRecorder) add(q string) {
	r.mu.Lock()
	r.queries = append(r.queries, q)
	r.mu.Unlock()
}

func (r *itemQueryRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.queries...)
}

func (r *itemQueryRecorder) reset() {
	r.mu.Lock()
	r.queries = nil
	r.mu.Unlock()
}

// nodeLikeLongSession serves total synthetic raw items with the real Jarvis Hub/Node and runtime-sdk
// page() semantics:
//   - without after_seq: the reverse tail branch returns the last 80 raw items, has_more=true when earlier
//     items exist, and NO more_after (the shape that silently truncated every >80-item session);
//   - with after_seq (0 included): forward paging from seq>after, cut at pageSize, more_after=true while
//     items remain.
func nodeLikeLongSession(t *testing.T, total, pageSize int) (*httptest.Server, *itemQueryRecorder) {
	t.Helper()
	rec := &itemQueryRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r.URL.RawQuery)
		ts := "2026-11-20T10:00:00Z"
		all := make([]map[string]any, 0, total)
		for seq := 1; seq <= total; seq++ {
			all = append(all, map[string]any{
				"id":   fmt.Sprintf("item-%03d", seq),
				"seq":  seq,
				"ts":   ts,
				"role": "user",
				"kind": "text",
				"text": fmt.Sprintf("synthetic long-session turn %03d with placeholder words", seq),
			})
		}
		q := r.URL.Query()
		if !q.Has("after_seq") {
			start := total - 80 // node f.Page(0, 80) / runtime-sdk: the tail 80
			if start < 0 {
				start = 0
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":    all[start:],
				"has_more": start > 0,
			})
			return
		}
		after, _ := strconv.Atoi(q.Get("after_seq"))
		var rest []map[string]any
		for _, it := range all {
			if it["seq"].(int) > after {
				rest = append(rest, it)
			}
		}
		cut := pageSize
		if cut > len(rest) {
			cut = len(rest)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items":      rest[:cut],
			"has_more":   false,
			"more_after": cut < len(rest),
		})
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

// A1 regression: a session with 100 raw items (> the tail-80 cut) is read completely on the first read and on
// a historical rerun: the first request carries after_seq=0, pages advance through every seq, nothing is
// truncated and the earliest and latest turns both come back.
func TestHTTPItemsLongSessionForwardFullRead(t *testing.T) {
	const total = 100
	srv, rec := nodeLikeLongSession(t, total, 25)
	h := &HTTP{Base: srv.URL, Token: "tok-placeholder"}

	// The mock faithfully speaks the real tail branch: a request without after_seq gets only the last 80.
	resp, err := http.Get(srv.URL + "/api/v1/sessions/m1/long/items?fold_work=1")
	if err != nil {
		t.Fatal(err)
	}
	var tail struct {
		Items     []map[string]any `json:"items"`
		HasMore   bool             `json:"has_more"`
		MoreAfter bool             `json:"more_after"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tail); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(tail.Items) != 80 || !tail.HasMore || tail.MoreAfter {
		t.Fatalf("tail mock must return last 80 with has_more and no more_after: n=%d has_more=%v more_after=%v",
			len(tail.Items), tail.HasMore, tail.MoreAfter)
	}
	if firstSeq, ok := tail.Items[0]["seq"].(float64); !ok || int(firstSeq) != 21 {
		t.Fatalf("tail page must start at seq 21, got %v", tail.Items[0]["seq"])
	}

	rec.reset()
	page, err := h.ItemsPaged(context.Background(), "m1", "long", ItemsQuery{Fold: true, After: 0})
	if err != nil {
		t.Fatalf("ItemsPaged first read: %v", err)
	}
	if page.Truncated || page.Pages != 4 || len(page.Items) != total {
		t.Fatalf("long session full read: truncated=%v pages=%d items=%d", page.Truncated, page.Pages, len(page.Items))
	}
	joined := ""
	for _, it := range page.Items {
		joined += it.Text + "\n"
	}
	if !strings.Contains(joined, "turn 001") || !strings.Contains(joined, "turn 100") {
		t.Fatal("the earliest or latest turns are missing: the session was truncated")
	}
	wantAfter := []string{"0", "25", "50", "75"}
	qs := rec.snapshot()
	if len(qs) != len(wantAfter) {
		t.Fatalf("want %d forward requests, got %v", len(wantAfter), qs)
	}
	for i, raw := range qs {
		q, err := url.ParseQuery(raw)
		if err != nil {
			t.Fatal(err)
		}
		if q.Get("fold_work") != "1" || q.Get("after_seq") != wantAfter[i] {
			t.Fatalf("request %d query %q: want fold_work=1 after_seq=%s", i, raw, wantAfter[i])
		}
	}

	// A historical backfill/rerun starts from After=0 again and must pull the whole session too.
	rec.reset()
	page2, err := h.ItemsPaged(context.Background(), "m1", "long", ItemsQuery{Fold: true})
	if err != nil {
		t.Fatalf("ItemsPaged rerun: %v", err)
	}
	if page2.Truncated || len(page2.Items) != total {
		t.Fatalf("rerun full read: truncated=%v items=%d", page2.Truncated, len(page2.Items))
	}
	for _, raw := range rec.snapshot() {
		q, _ := url.ParseQuery(raw)
		if !q.Has("after_seq") {
			t.Fatalf("rerun request omitted after_seq and would hit the tail-80 branch: %q", raw)
		}
	}
}

// Hitting maxItemPages while more_after stays true reports Truncated=true (the pagination cap observability),
// and the forward pages resume after the last seen seq.
func TestHTTPItemsForwardPaginationCap(t *testing.T) {
	rec := &itemQueryRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r.URL.RawQuery)
		after, _ := strconv.Atoi(r.URL.Query().Get("after_seq"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []map[string]any{
				{"id": "x", "seq": after + 1, "ts": "2026-11-20T10:00:00Z", "role": "user", "kind": "text", "text": "long turn"},
			},
			"more_after": true,
		})
	}))
	t.Cleanup(srv.Close)
	h := &HTTP{Base: srv.URL, Token: "tok-placeholder"}

	oldMax := maxItemPages
	maxItemPages = 3
	t.Cleanup(func() { maxItemPages = oldMax })
	trunc, err := h.ItemsPaged(context.Background(), "m1", "s-cap", ItemsQuery{Fold: true, After: 0})
	if err != nil {
		t.Fatalf("ItemsPaged truncate: %v", err)
	}
	if !trunc.Truncated || trunc.Pages != 3 || len(trunc.Items) != 3 {
		t.Fatalf("expected Truncated=true at cap 3, got %+v", trunc)
	}
	qs := rec.snapshot()
	if len(qs) != 3 {
		t.Fatalf("expected 3 requests, got %v", qs)
	}
	q0, _ := url.ParseQuery(qs[0])
	if q0.Get("after_seq") != "0" {
		t.Fatalf("first request must forward from after_seq=0, got %q", qs[0])
	}
	q1, _ := url.ParseQuery(qs[1])
	if q1.Get("after_seq") != "1" {
		t.Fatalf("second page must resume after seq 1, got %q", qs[1])
	}
}

// A4: an empty agent field is no longer hard-coded to claude. An explicit agent wins; runtime/source metadata
// is the fallback; a row with no attribution stays empty so other runtimes are not mis-counted as Claude Code.
func TestHTTPSessionAgentAttributionFallback(t *testing.T) {
	cases := []struct {
		name string
		row  map[string]any
		want string
	}{
		{"explicit agent wins", map[string]any{"machine_id": "m1", "session_id": "a", "agent": "codex", "updated_at": "2026-11-20T10:00:00Z"}, "codex"},
		{"runtime field fallback", map[string]any{"machine_id": "m1", "session_id": "b", "agent": "", "runtime": "dsh", "updated_at": "2026-11-20T10:00:00Z"}, "dsh"},
		{"source field fallback", map[string]any{"machine_id": "m1", "session_id": "c", "source": "runtime", "updated_at": "2026-11-20T10:00:00Z"}, "runtime"},
		{"no attribution stays empty", map[string]any{"machine_id": "m1", "session_id": "d", "updated_at": "2026-11-20T10:00:00Z"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var row hubSession
			raw, _ := json.Marshal(tc.row)
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			if got := row.session().Agent; got != tc.want {
				t.Errorf("agent = %q, want %q", got, tc.want)
			}
		})
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []map[string]any{
			{"machine_id": "m1", "session_id": "e1", "agent": "", "runtime": "agy", "updated_at": "2026-11-20T10:00:00Z"},
			{"machine_id": "m1", "session_id": "e2", "updated_at": "2026-11-20T10:00:00Z"},
		}, "has_more": false})
	}))
	t.Cleanup(srv.Close)
	h := &HTTP{Base: srv.URL, Token: "tok-placeholder"}
	ss, err := h.Sessions(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]string{}
	for _, s := range ss {
		byID[s.ID] = s.Agent
	}
	if byID["e1"] != "agy" || byID["e2"] != "" {
		t.Fatalf("live-list agent attribution = %v, want e1=agy e2=\"\"", byID)
	}
}

// A4 for history rows: an empty agent falls back to history_runtime (the external runtime id) and then
// history_source; a row with neither stays empty.
func TestHTTPHistoryAgentFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sessions": []map[string]any{
				{"machine_id": "m1", "session_id": "h-dsh", "title": "archived dsh session", "updated_at": "2026-11-20T10:00:00Z",
					"history_source": "runtime", "history_runtime": "dsh", "active_at": "2026-11-20T09:00:00Z"},
				{"machine_id": "m1", "session_id": "h-cc", "title": "claude history row", "updated_at": "2026-11-20T10:00:00Z",
					"history_source": "claude"},
				{"machine_id": "m1", "session_id": "h-blank", "title": "row without agent metadata", "updated_at": "2026-11-20T10:00:00Z"},
			},
			"history": map[string]any{"complete": true, "sources": []any{}},
		})
	}))
	t.Cleanup(srv.Close)
	h := &HTTP{Base: srv.URL, Token: "tok-placeholder"}
	got, err := h.History(context.Background(), time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC), time.Time{})
	if err != nil || !got.Offered {
		t.Fatalf("History: offered=%v err=%v", got.Offered, err)
	}
	byID := map[string]string{}
	for _, s := range got.Sessions {
		byID[s.ID] = s.Agent
	}
	if byID["h-dsh"] != "dsh" || byID["h-cc"] != "claude" || byID["h-blank"] != "" {
		t.Fatalf("history agent attribution = %v, want h-dsh=dsh h-cc=claude h-blank=\"\"", byID)
	}
}
