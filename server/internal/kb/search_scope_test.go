package kb

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func scopeSearch(e *Engine, q, kind string, messages bool, limit int, path func(string) bool, lines ...func(string) bool) v2PrivacyReply {
	return (v2PrivacyView{engine: e, skipPath: path, skipLine: lines}).search(q, kind, messages, limit)
}

func (r v2PrivacyReply) check(t *testing.T, total int, ids []string, truncated, expanded bool, want, forbidden []string) {
	t.Helper()
	if r.total != total || !slices.Equal(r.bodyless, ids) || r.truncated != truncated || r.expanded != expanded {
		t.Errorf("want total=%d ids=%v truncated=%t expanded=%t, got %+v", total, ids, truncated, expanded, r)
	}
	for _, token := range want {
		if !strings.Contains(r.text, token) {
			t.Errorf("missing %q in %+v", token, r)
		}
	}
	for _, token := range forbidden {
		if strings.Contains(r.text, token) {
			t.Errorf("unexpected %q in %+v", token, r)
		}
	}
	if total == 0 && r.text != "" {
		t.Errorf("expected empty response, got %+v", r)
	}
}

func scopeIndex(t *testing.T, e *Engine, minFiles int) {
	t.Helper()
	if err := ageFiles(e.Store.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	if stats := updateIndex(t, e); stats.Read < minFiles || !e.Store.SearchIndexReady() {
		t.Fatalf("incomplete fixture index: %+v", stats)
	}
}

// Four equally sized views of one store. A path change need not change the
// line mask and vice versa. Revisit earlier views with the very same callbacks.
func TestSearchScopeAlternatingSlots(t *testing.T) {
	e, dir := tierTestEngine(t)
	const day = "chats/bay/messages/2025-05-10.md"
	tierWrite(t, dir, day, "@larch reimbursement\n@birch reimbursement\n")
	docs := []string{"north", "south"}
	senders := []string{"@larch", "@birch"}
	for _, id := range docs {
		tierWrite(t, dir, "docs/"+id+".json", fmt.Sprintf(`{"id":%q,"title":"reimbursement"}`, id))
	}
	scopeIndex(t, e, 3)
	var doc, row int
	skipPath := func(rel string) bool { return rel == "docs/"+docs[1-doc]+".json" }
	skipLine := func(line string) bool { return strings.Contains(line, senders[1-row]) }
	// No literal Chinese match. A stale semantic result can expose either
	// a sender or a metadata-only document even if the page has just one hit.
	for step, slot := range []int{0, 1, 0, 2, 3, 1, 2, 0, 3, 0} {
		doc, row = slot/2, slot%2
		t.Run(fmt.Sprintf("step%d_slot%d", step, slot), func(t *testing.T) {
			search := func(kind string, messages bool, limit int) v2PrivacyReply {
				return scopeSearch(e, "报销", kind, messages, limit, skipPath, skipLine)
			}
			id := []string{docs[doc]}
			docPath := "docs/" + docs[doc] + ".json"
			blocked := []string{docs[1-doc], senders[1-row]}
			mixed := search("", true, 10)
			mixed.check(t, 2, id, false, false, []string{docPath, day, senders[row]}, blocked)
			search("", true, 1).check(t, 2, id, true, false, []string{"reimbursement"}, blocked)
			search(KindChat, true, 10).check(t, 1, nil, false, false, []string{senders[row]}, []string{senders[1-row], "docs/"})
			search("", false, 10).check(t, 1, id, false, false, []string{docPath}, []string{docs[1-doc], day})
			if again := search("", true, 10); !reflect.DeepEqual(again, mixed) {
				t.Errorf("scope switch changed reply: first %+v, then %+v", mixed, again)
			}
		})
	}
}

// A hidden heading must not lend its topic to a visible sibling. A hidden
// declaration must not link a sibling to a query or promote a public document.
// Compare the whole reply with a second archive where those lines never existed.
func TestSearchScopeSameFileFeatures(t *testing.T) {
	const (
		page        = "projects/brook/summary.md"
		day         = "chats/hill/messages/2025-05-11.md"
		heading     = "# reimbursement"
		declaration = "Duskpond aka Jetfir"
	)
	build := func(extra bool) *Engine {
		e, dir := tierTestEngine(t)
		body, chat := "marblepond minutes\n", "Jetfir oakpanel\n"
		if extra {
			body = heading + "\n" + body
			chat = declaration + "\n" + chat
		}
		tierWrite(t, dir, page, body)
		tierWrite(t, dir, "chats/hill/meta.json", `{"kind":"group"}`)
		tierWrite(t, dir, day, chat)
		tierWrite(t, dir, "docs/summit.json", `{"id":"summit","title":"Jetfir"}`)
		scopeIndex(t, e, 4)
		return e
	}
	full, clean := build(true), build(false)
	locked := false
	skip := func(line string) bool { return locked && (line == heading || line == declaration) }
	search := func(q string, limit int) v2PrivacyReply {
		return scopeSearch(full, q, "", true, limit, nil, skip)
	}
	const alias = "Duskpond zzq991"
	open := func() {
		t.Helper()
		if r := search("报销", 10); !strings.Contains(r.text, "marblepond") {
			t.Fatalf("visible heading did not reach its sibling: %+v", r)
		}
		if r := search(alias, 10); !strings.Contains(r.text, "oakpanel") || !slices.Contains(r.bodyless, "summit") {
			t.Fatalf("visible alias did not reach sibling and document: %+v", r)
		}
		if r := search("Duskpond oakpanel", 10); !strings.Contains(r.text, declaration+" | Jetfir oakpanel") {
			t.Fatalf("visible proximity control failed: %+v", r)
		}
	}
	open()
	locked = true
	for _, q := range []string{"报销", alias, "Duskpond oakpanel", "marblepond", "Jetfir", "oakpanel"} {
		for _, limit := range []int{1, 10} {
			got := search(q, limit)
			want := scopeSearch(clean, q, "", true, limit, nil)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("hidden lines changed %q limit=%d: got %+v, clean %+v", q, limit, got, want)
			}
		}
	}
	search("报销", 10).check(t, 0, nil, false, false, nil, nil)
	search(alias, 10).check(t, 0, nil, false, false, nil, nil)
	search("marblepond", 10).check(t, 1, nil, false, false, []string{page}, []string{heading})
	search("oakpanel", 10).check(t, 1, nil, false, false, []string{day}, []string{declaration})
	locked = false
	open()
}

// Keep each newer day indexable. Even with both ACLs active, 17 * 256 KiB
// of visible, nonmatching days precede both targets in newest-first order.
// Exercise the V1 literal and configured-alias scans as well as a two-word
// query that would miss the targets if only the recent tier were searched.
func TestSearchScopeOldDaysBeyondBudget(t *testing.T) {
	e, dir := tierTestEngine(t)
	e.AliasExpand = true
	writeTestLexicon(t, e, `{"version":1,"equivalents":[["reedtoken","cedarquay"],["sealedkey","vaultpin"]]}`)
	const (
		shared = "chats/bay/messages/2024-01-01.md"
		sealed = "chats/cove/messages/2024-01-02.md"
		stub   = "docs/shore.json"
		newer  = 17
	)
	padding := strings.Repeat(strings.Repeat("x", 255)+"\n", 1024)
	for i := 1; i <= newer; i++ {
		tierWrite(t, dir, fmt.Sprintf("chats/bay/messages/2025-02-%02d.md", i), padding)
	}
	tierWrite(t, dir, shared, "@reader cedarquay pebble riverpin\n@muted cedarquay pebble riverpin vaultpin\n")
	tierWrite(t, dir, sealed, "@closed cedarquay pebble riverpin vaultpin\n")
	tierWrite(t, dir, stub, `{
"id":"shore",
"title":"cedarquay pebble riverpin vaultpin"
}`)
	scopeIndex(t, e, newer+3)

	var hidePath, hideLine bool
	skipPath := func(rel string) bool { return hidePath && (rel == sealed || rel == stub) }
	skipLine := func(line string) bool { return hideLine && strings.Contains(line, "@muted") }
	search := func(q string, limit int) v2PrivacyReply {
		return scopeSearch(e, q, "", true, limit, skipPath, skipLine)
	}
	for _, tc := range []struct {
		name       string
		path, line bool
		count      int
	}{
		{"open", false, false, 4},
		{"path_only", true, false, 2},
		{"line_only", false, true, 3},
		{"both", true, true, 1},
		{"restored", false, false, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hidePath, hideLine = tc.path, tc.line
			var ids, visible, denied []string
			if tc.path {
				denied = append(denied, sealed, "@closed", stub, "shore")
			} else {
				visible = append(visible, sealed, "@closed", stub)
				ids = []string{"shore"}
			}
			if tc.line {
				denied = append(denied, "@muted")
			} else {
				visible = append(visible, "@muted")
			}
			// A private-only synonym loses even the expansion flag after
			// the last matching row disappears. The public sibling survives.
			search("sealedkey", 10).check(t, tc.count-1, ids, false, tc.count > 1, visible, denied)
			visible = append(visible, shared, "@reader")
			for _, q := range []string{"pebble", "reedtoken", "pebble riverpin"} {
				expanded := q == "reedtoken"
				search(q, 10).check(t, tc.count, ids, false, expanded, visible, denied)
				search(q, 1).check(t, tc.count, ids, tc.count > 1, expanded, []string{"cedarquay"}, denied)
			}
		})
	}
	x := e.Store.search.hybrid.slots[0]
	if x == nil || len(x.files) == 0 || slices.ContainsFunc(x.files, func(f v2File) bool { return f.rel == shared || f.rel == sealed }) {
		t.Fatal("expected a live view with both target days outside it")
	}
	// Keep the title readable but remove the matching document's ID line.
	// Neither the filename nor the unfiltered JSON may supply the header ID.
	hidePath, hideLine = false, true
	hideID := func(line string) bool { return strings.Contains(line, `"id"`) }
	for _, q := range []string{"pebble", "reedtoken"} {
		scopeSearch(e, q, "", true, 10, skipPath, skipLine, hideID).check(t, 3, nil, false, q == "reedtoken",
			[]string{shared, "@reader", sealed, stub}, []string{"@muted"})
	}
}
