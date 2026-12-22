package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// newStrictArxiv answers like the live API does: a search_query field with an empty term (all:) is HTTP 400.
func newStrictArxiv(t *testing.T) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("search_query")
		mu.Lock()
		queries = append(queries, q)
		mu.Unlock()
		if field, term, ok := strings.Cut(q, ":"); !ok || field == "" || strings.TrimSpace(term) == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/atom+xml")
		fmt.Fprint(w, sampleAtom)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), queries...)
	}
}

// Recent submissions with no topic, the page's first view, used to send all: and turn the connector status red.
func TestRecentWithoutTopicSearchesEveryCategory(t *testing.T) {
	srv, queries := newStrictArxiv(t)
	a := &app{client: newClient(srv.URL)}

	view, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil || len(view.Sections) == 0 || len(view.Sections[0].Items) == 0 || wire.CheckView(view) != nil {
		t.Fatalf("first view: %+v, %v", view, err)
	}
	result, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "recent"}})
	if err != nil || result.View == nil || len(result.View.Sections[0].Items) == 0 {
		t.Fatalf("recent action: %+v, %v", result, err)
	}
	for _, args := range []string{`{"recent":true}`, `{"recent":true,"query":"   "}`} {
		text, err := a.callTool(t.Context(), "arxiv_search", json.RawMessage(args))
		if err != nil || !strings.Contains(text, "Preserving Reading Context") {
			t.Fatalf("%s: %v %s", args, err, text)
		}
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("status: %v", st)
	}
	for _, q := range queries() {
		if q != allCategories {
			t.Fatalf("sent search_query %q, want %q", q, allCategories)
		}
	}

	// A topic is still searched across all fields, newest first.
	if _, err := a.callTool(t.Context(), "arxiv_search", json.RawMessage(`{"recent":true,"query":"reading context"}`)); err != nil {
		t.Fatal(err)
	}
	if got := queries(); got[len(got)-1] != "all:reading context" {
		t.Fatalf("topic query: %q", got[len(got)-1])
	}
}
