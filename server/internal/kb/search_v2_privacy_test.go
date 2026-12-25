package kb

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Exercise the same entry point as kb_search. A hidden row can change which
// public rows win, or the coverage header, without appearing in a snippet.
type v2PrivacyView struct {
	engine   *Engine
	skipPath func(string) bool
	skipLine []func(string) bool
}

type v2PrivacyReply struct {
	text      string
	total     int
	bodyless  []string
	truncated bool
	expanded  bool
}

func (v v2PrivacyView) search(query, kind string, messages bool, limit int) v2PrivacyReply {
	var r v2PrivacyReply
	r.text, r.total, r.bodyless, r.truncated, r.expanded = v.engine.SearchCoverage(
		query, kind, messages, limit, v.skipPath, v.skipLine...)
	return r
}

// The control contains just the visible rows. The other archives add the
// same evidence in a DM, a blocked group, or lines within an allowed chat.
func v2PrivacyArchive(t *testing.T, extra string) v2PrivacyView {
	t.Helper()
	e := testEngine(t, nil)
	e.AliasExpand = true
	writeTestLexicon(t, e, `{"version":1,"equivalents":[["rimekey","frostwharf"],["sunkey","daycrest"]]}`)
	at := time.Date(2025, 5, 12, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Only the declaration in one message links Duskpond to Jetfir.
	// Linking Mosskite to Plover requires observations on two days.
	must(e.Store.PutItem(&Item{Kind: KindDoc, ID: "kept", Source: "open", Title: "Jetfir Plover daycrest invoice", At: at}))
	open := &Chat{ID: "open-hall", Source: "open", Kind: "group", Name: "Open hall"}
	must(e.Store.PutChat(open))
	must(e.Store.PutSummary(KindChat, open.ID, "daycrest invoice amber\ndaycrest invoice lilac"))
	// Keep both day headers identical when just the sender's lines are hidden.
	must(e.Store.AppendMessages(open, []Line{
		{At: at, Sender: "@reader", Text: "daycrest invoice meadow"},
		{At: at.AddDate(0, 0, 1), Sender: "@reader", Text: "garden notes"},
	}))

	if extra != "" {
		chat := open
		if extra != "handle" {
			chat = &Chat{ID: "vault-hall", Source: "vault", Connector: "vault", Kind: extra, Name: "Thornquay"}
			must(e.Store.PutChat(chat))
			must(e.Store.PutSummary(KindChat, chat.ID, "Cliffwisp daycrest"))
			must(e.Store.PutItem(&Item{Kind: KindDoc, ID: "sealed", Source: "vault", Title: "Cinderdock daycrest", At: at}))
		}
		must(e.Store.AppendMessages(chat, []Line{
			{At: at, Sender: "@quietsprig", Text: "frostwharf daycrest reimbursement invoice"},
			{At: at, Sender: "@quietsprig", Text: "Duskpond aka Jetfir"},
			{At: at, Sender: "@quietsprig", Text: "Mosskite Plover north"},
			{At: at.AddDate(0, 0, 1), Sender: "@quietsprig", Text: "Mosskite Plover south"},
		}))
	}
	must(ageFiles(e.Store.Dir, time.Hour))
	return v2PrivacyView{engine: e}
}

func (v v2PrivacyView) index(t *testing.T) {
	t.Helper()
	if stats := updateIndex(t, v.engine); stats.Read == 0 || !v.engine.Store.SearchIndexReady() {
		t.Fatalf("fixture not indexed: %+v", stats)
	}
}

// An unmatched second term forces related-result retrieval even when the
// original name occurs literally in the private declaration.
func (v v2PrivacyView) requireVisible(t *testing.T, allowGraph bool) {
	t.Helper()
	for _, q := range []string{"Duskpond zzq991", "Mosskite zzq991"} {
		r := v.search(q, "", true, 20)
		// The owner may read a DM, but its names must not expand to
		// unrelated public documents, even in the coverage header.
		if !strings.Contains(r.text, "@quietsprig") || strings.Contains(r.text, "docs/kept.json") != allowGraph ||
			slices.Contains(r.bodyless, "kept") != allowGraph {
			t.Errorf("search %q, want public target=%t: %+v", q, allowGraph, r)
		}
	}
	if r := v.search("rimekey", KindChat, true, 20); !r.expanded || !strings.Contains(r.text, "frostwharf") {
		t.Fatalf("configured synonym did not reach the message: %+v", r)
	}
	if r := v.search("报销", "", true, 20); !strings.Contains(r.text, "reimbursement") {
		t.Fatalf("semantic control did not reach the message: %+v", r)
	}
}

func (v v2PrivacyView) compare(t *testing.T, clean v2PrivacyView, query, kind string, messages bool, limit int) {
	t.Helper()
	want := clean.search(query, kind, messages, limit)
	got := v.search(query, kind, messages, limit)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("hidden evidence changed search(%q, kind=%q, messages=%t, limit=%d)\ngot  %+v\nwant %+v",
			query, kind, messages, limit, got, want)
	}
}

func (v v2PrivacyView) requireHidden(t *testing.T, clean v2PrivacyView) {
	t.Helper()
	// First repeat the warm semantic query with exactly the same scope.
	for _, q := range []string{
		"报销", "Duskpond", "Duskpond zzq991", "Mosskite zzq991", "rimekey", "frostwharf", "@quietsprig",
		"Thornquay", "Cliffwisp", "Cinderdock", "daycrest frostwharf", "meadow frostwharf", "发票 报销",
	} {
		v.compare(t, clean, q, "", true, 20)
	}
	// A one-hit page can hide extra candidates, changed ordering or a
	// leaked metadata-only ID. Check the full response at both page sizes.
	for _, q := range []string{"sunkey", "发票", "daycrest invoice"} {
		for _, limit := range []int{1, 20} {
			v.compare(t, clean, q, "", true, limit)
		}
	}
	for _, q := range []string{"rimekey", "报销", "daycrest frostwharf", "daycrest invoice"} {
		v.compare(t, clean, q, KindChat, true, 20)
	}
	v.compare(t, clean, "daycrest", KindDoc, false, 1)
	v.compare(t, clean, "Cliffwisp", KindChat, false, 20)
	if r := v.search("sunkey", "", true, 1); !r.expanded || !r.truncated || r.total != 4 || !slices.Equal(r.bodyless, []string{"kept"}) {
		t.Errorf("public alias should still find four lines and one metadata-only document: %+v", r)
	}
}

func TestSearchV2PrivacyVisibility(t *testing.T) {
	for _, extra := range []string{"dm", "group", "handle"} {
		t.Run(extra, func(t *testing.T) {
			clean, v := v2PrivacyArchive(t, ""), v2PrivacyArchive(t, extra)
			// Keep the same closures across permission changes. In the handle
			// case even the file list and all file timestamps stay identical.
			locked := false
			if extra == "handle" {
				v.skipLine = []func(string) bool{PrivateProfileLine, func(line string) bool {
					return locked && strings.Contains(line, "@quietsprig")
				}}
			} else {
				v.skipPath = func(rel string) bool {
					return locked && (strings.HasPrefix(rel, "chats/vault-hall/") || rel == "docs/sealed.json")
				}
			}
			for _, stage := range []string{"unindexed", "indexed"} {
				t.Run(stage, func(t *testing.T) {
					if stage == "indexed" {
						clean.index(t)
						v.index(t)
					}
					v.requireVisible(t, extra != "dm")
					locked = true
					v.requireHidden(t, clean)
					locked = false
					v.requireVisible(t, extra != "dm")
					// A query excluding messages or scoped to documents cannot
					// borrow an edge learned from chat messages either.
					for _, q := range []string{"报销", "rimekey", "Duskpond zzq991", "Mosskite zzq991"} {
						v.compare(t, clean, q, "", false, 20)
						v.compare(t, clean, q, KindDoc, true, 20)
					}
				})
			}
		})
	}
}

func TestSearchV2PrivacyDMHiddenMetadata(t *testing.T) {
	v := v2PrivacyArchive(t, "dm")
	v.index(t)
	v.requireVisible(t, false)
	// Hiding metadata must not turn a DM into a source of group aliases.
	v.skipPath = func(rel string) bool { return rel == "chats/vault-hall/meta.json" }
	v.requireVisible(t, false)
}

func TestSearchV2PrivacyHiddenGroupKind(t *testing.T) {
	v := v2PrivacyArchive(t, "group")
	v.requireVisible(t, true)
	// A hidden field in the raw JSON cannot authorize alias expansion.
	v.skipLine = []func(string) bool{func(line string) bool {
		return strings.HasPrefix(strings.TrimSpace(line), `"kind":`)
	}}
	v.requireVisible(t, false)
}

func TestSearchV2PrivacyRedactedMetadata(t *testing.T) {
	v := v2PrivacyArchive(t, "")
	if err := v.engine.Store.PutProject(&Project{Slug: "orchard", Name: "Jetfir", Aliases: []string{"Duskpond"}}); err != nil {
		t.Fatal(err)
	}
	const query = "Duskpond zzq991"
	if r := v.search(query, "", true, 20); !strings.Contains(r.text, "docs/kept.json") || !slices.Contains(r.bodyless, "kept") {
		t.Fatalf("project alias did not reach the public document: %+v", r)
	}
	// An alias in a multi-line JSON array can survive in the raw file
	// even after its line has been removed from the search results.
	v.skipLine = []func(string) bool{func(line string) bool { return strings.Contains(line, "Duskpond") }}
	v.compare(t, v2PrivacyArchive(t, ""), query, "", true, 20)

	// The title remains searchable, but the header must not derive an ID
	// from a field the caller cannot read. Probe all three retrieval paths.
	v.skipLine = []func(string) bool{func(line string) bool {
		return strings.HasPrefix(strings.TrimSpace(line), `"id":`)
	}}
	for _, q := range []string{"daycrest", "sunkey", "发票"} {
		if r := v.search(q, KindDoc, false, 20); !strings.Contains(r.text, "Jetfir") || len(r.bodyless) != 0 {
			t.Errorf("unexpected redacted document response to %q: %+v", q, r)
		}
	}
}

func TestSearchV2PrivacySharedStore(t *testing.T) {
	v := v2PrivacyArchive(t, "handle")
	v.index(t)
	v.requireVisible(t, true)
	// Two simultaneous readers hide one line each in the very same file.
	// Both the visible paths and the number of visible rows are identical.
	for _, tc := range []struct{ denied, blockedQuery, allowedQuery, want string }{
		{"reimbursement", "报销", "Duskpond zzq991", "docs/kept.json"},
		{"Duskpond", "Duskpond zzq991", "报销", "reimbursement"},
	} {
		t.Run(tc.denied, func(t *testing.T) {
			t.Parallel()
			clean := v2PrivacyArchive(t, "")
			reader := v2PrivacyView{
				engine:   &Engine{Store: v.engine.Store, AliasExpand: true},
				skipLine: []func(string) bool{func(line string) bool { return strings.Contains(line, tc.denied) }},
			}
			for range 4 {
				reader.compare(t, clean, tc.blockedQuery, "", true, 20)
				if r := reader.search(tc.allowedQuery, "", true, 20); !strings.Contains(r.text, tc.want) {
					t.Fatalf("lost allowed match for %q: %+v", tc.allowedQuery, r)
				}
			}
		})
	}
}

func TestSearchV2PrivacyProfile(t *testing.T) {
	clean, v := v2PrivacyArchive(t, ""), v2PrivacyArchive(t, "")
	public := v.engine.Store.Summary(KindChat, "open-hall")
	summary := public + profileViewLabel + " Duskpond aka Jetfir\n" + profileInferenceLabel + " reimbursement"
	if err := v.engine.Store.PutSummary(KindChat, "open-hall", summary); err != nil {
		t.Fatal(err)
	}
	// Even the owner's search must not use quoted private notes as a
	// dictionary for finding other entities.
	if r := v.search("Duskpond zzq991", "", true, 20); !strings.Contains(r.text, profileViewLabel) ||
		strings.Contains(r.text, "docs/kept.json") || len(r.bodyless) != 0 {
		t.Fatalf("unexpected private profile expansion: %+v", r)
	}
	if r := v.search("报销", "", true, 20); !strings.Contains(r.text, profileInferenceLabel) {
		t.Fatalf("owner cannot find private note: %+v", r)
	}
	v.skipLine = []func(string) bool{PrivateProfileLine}
	for _, q := range []string{"报销", "Duskpond zzq991", "lilac reimbursement", "daycrest invoice"} {
		v.compare(t, clean, q, "", true, 20)
	}
}

func TestSearchV2PrivacyHandleFile(t *testing.T) {
	clean, v := v2PrivacyArchive(t, ""), v2PrivacyArchive(t, "")
	for _, view := range []v2PrivacyView{clean, v} {
		if err := view.engine.Store.PutPerson(&Person{ID: "open-guest", Name: "Yarrowfern"}); err != nil {
			t.Fatal(err)
		}
	}
	e := v.engine
	e.HandleKey = []byte("0123456789abcdef0123456789abcdef")
	if !e.addHandles("open-guest", []Handle{{Kind: HandleEmail, Value: handleTestEmail}, {Kind: HandlePhone, Value: handleTestPhone}}) {
		t.Fatal("failed to store synthetic identity hints")
	}
	if hashes := e.Store.PersonHandles("open-guest"); !slices.Contains(hashes, handleTestEmailHash) || !slices.Contains(hashes, handleTestPhoneHash) {
		t.Fatal("synthetic handles did not match the test vectors")
	}
	for _, view := range []v2PrivacyView{clean, v} {
		if err := ageFiles(view.engine.Store.Dir, time.Hour); err != nil {
			t.Fatal(err)
		}
		view.index(t)
	}
	if r := v.search("Yarrowfern", KindPerson, false, 20); !strings.Contains(r.text, "people/open-guest/meta.json") {
		t.Fatalf("person should remain searchable: %+v", r)
	}
	for _, q := range []string{handleTestEmail, handleTestPhoneE164, handleTestPhoneHash, handleTestEmailHash,
		strings.TrimPrefix(handleTestEmailHash, "email:"), "email:", "phone:", "邮箱"} {
		v.compare(t, clean, q, "", true, 20)
		v.compare(t, clean, q, KindPerson, false, 20)
	}
}

func TestSearchV2PrivacyForget(t *testing.T) {
	clean, v := v2PrivacyArchive(t, ""), v2PrivacyArchive(t, "group")
	clean.index(t)
	v.index(t)
	if r := v.search("daycrest", KindDoc, false, 1); !r.truncated || !slices.Contains(r.bodyless, "sealed") {
		t.Fatalf("missing pre-forget metadata-only candidate: %+v", r)
	}
	v.requireVisible(t, true)
	// A second, already warm store observes the deletion through files
	// alone, without receiving the writer's in-process invalidation.
	store, err := OpenReadOnly(v.engine.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	reader := v2PrivacyView{engine: &Engine{Store: store, AliasExpand: true, LexiconDir: store.Dir}}
	reader.requireVisible(t, true)
	gone, err := v.engine.ForgetSource("vault")
	if err != nil || !slices.Contains(gone.Chats, "vault-hall") || !slices.Contains(gone.Items[KindDoc], "sealed") {
		t.Fatalf("ForgetSource returned %+v, %v", gone, err)
	}
	t.Run("before_index_update", func(t *testing.T) {
		v.requireHidden(t, clean)
		reader.requireHidden(t, clean)
	})
	t.Run("after_index_update", func(t *testing.T) {
		if stats := updateIndex(t, v.engine); stats.Dropped == 0 {
			t.Fatalf("no forgotten entries dropped: %+v", stats)
		}
		v.requireHidden(t, clean)
		reader.requireHidden(t, clean)
	})
}

func TestHybridOutwardSlots(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "projects/s/summary.md", "public orchard\n"+profileViewLabel+" private orchard")
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		owner, n, _, _, _ := e.SearchCoverage("private orchard", "", true, 5, nil)
		if !strings.Contains(owner, profileViewLabel) || n != 1 {
			t.Fatal(owner, n)
		}
		got, total, _, _, _ := e.SearchOutwardCoverage("private orchard", "", true, 5, nil)
		if strings.Contains(got, profileViewLabel) || total != 1 || !strings.Contains(got, "public orchard") {
			t.Fatal(got, total)
		}
	}
}

func TestHybridOverflowVisibility(t *testing.T) {
	e, dir := tierTestEngine(t)
	const old = "chats/old/messages/2001-01-01.md"
	tierWrite(t, dir, "projects/keep/summary.md", "Aster aka Hazel\nHazel dinner")
	tierWrite(t, dir, old, "secret dinner\nshared dinner\n"+strings.Repeat("filler\n", v2MaxRows))
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	updateIndex(t, e)
	for _, policy := range []string{"owner", "line", "path", "owner"} {
		deny := func(rel string) bool { return policy == "path" && rel == old }
		skip := func(line string) bool { return policy == "line" && strings.HasPrefix(line, "secret") }
		text, n, ids, _, _ := e.SearchCoverage("secret dinner", "", true, 10, deny, skip)
		if strings.Contains(text, "secret dinner") != (policy == "owner") || strings.Contains(text, old) != (policy != "path") || len(ids) != 0 {
			t.Fatal(policy, text, n, ids)
		}
		if policy == "owner" && n != 1 || policy == "line" && n != 2 || policy == "path" && n != 1 {
			t.Fatal(policy, text, n)
		}
		if got := e.SearchTieredText("Aster", true, 10, deny, skip); !strings.Contains(got, "Hazel dinner") {
			t.Fatal(got)
		}
	}
}
