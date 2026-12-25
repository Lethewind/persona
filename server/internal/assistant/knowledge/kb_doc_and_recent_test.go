package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// kb.recent by modification and the documents' writes and sensitivity gating over RPC and HTTP, moved from the root
// package (#22701). The root keeps its own parts: the grants it gives by the extensions' trust and its kb tools'
// gating (TestKBSensitiveDocsThroughTheRoot there).

func TestKBRPCRecentByModifiedAndBackwardCompat(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	histStart := now.Add(-15 * 24 * time.Hour)
	histRedone := now.Add(-20 * time.Minute)
	recentStart := now.Add(-2 * time.Hour)
	chatAt := now.Add(-3 * time.Hour)
	docPeriod := now.Add(-20 * 24 * time.Hour)
	docUpdated := now.Add(-10 * time.Minute)

	// Historical meeting recording whose minutes were redone recently.
	histRecID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	recentRecID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	legacyRecID := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	for _, r := range []*kb.Recording{
		{ID: recordingwire.ID(histRecID), Name: "Historical Kickoff", Kind: kb.RecordingMeeting, StartedAt: histStart, Updated: histRedone, Revision: 3, MinutesVersion: 2, Complete: true},
		{ID: recordingwire.ID(recentRecID), Name: "Today Sync", Kind: kb.RecordingMeeting, StartedAt: recentStart, Updated: recentStart, Revision: 1, MinutesVersion: 1, Complete: true},
		{ID: recordingwire.ID(legacyRecID), Name: "Legacy Recent", Kind: kb.RecordingNote, StartedAt: now.Add(-4 * time.Hour), Complete: true}, // zero Updated -> fallback
	} {
		p := e.Store.Path(kb.KindRecording, string(r.ID), "meta.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Store.PutChat(&kb.Chat{ID: "lark-a", Source: "lark", Name: "Team", LastAt: chatAt}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PutUserDoc(kb.DocWrite{
		ID:    "weekly-digest-2026-w45",
		Title: "Public Weekly Digest",
		Body:  "Non-sensitive historical digest refreshed today.",
		At:    docPeriod,
	}, docUpdated); err != nil {
		t.Fatal(err)
	}

	since := now.Add(-24 * time.Hour).Format(time.RFC3339)

	// 1. Default kb.recent (by_modified omitted/false): strictly backward compatible (uses Updated / StartedAt).
	out, ok, err := s.Request(context.Background(), assistantwire.MethodKBRecent, json.RawMessage(`{"since":"`+since+`"}`))
	if !ok || err != nil {
		t.Fatalf("default kb.recent: ok=%v err=%v", ok, err)
	}
	def := out.(assistantwire.KBRecentResult)
	var defIDs []string
	for _, en := range def.Items {
		defIDs = append(defIDs, en.Kind+"/"+en.ID)
	}
	wantDef := "recordings/" + recentRecID + ",chats/lark-a,recordings/" + legacyRecID
	if strings.Join(defIDs, ",") != wantDef || def.Total != 3 {
		t.Fatalf("default kb.recent = %v (total=%d), want %s", defIDs, def.Total, wantDef)
	}
	// Verify recording entry carries new metadata while preserving Updated == StartedAt.
	if !def.Items[0].Updated.Equal(recentStart) || !def.Items[0].ModifiedAt.Equal(recentStart) ||
		def.Items[0].Revision != 1 || def.Items[0].MinutesVersion != 1 {
		t.Fatalf("recent recording metadata = %+v", def.Items[0])
	}

	// 2. kb.recent with by_modified=true: discovers historical redone recording & refreshed historical doc first!
	out, ok, err = s.Request(context.Background(), assistantwire.MethodKBRecent, json.RawMessage(`{"since":"`+since+`","by_modified":true}`))
	if !ok || err != nil {
		t.Fatalf("by_modified kb.recent: ok=%v err=%v", ok, err)
	}
	mod := out.(assistantwire.KBRecentResult)
	var modIDs []string
	for _, en := range mod.Items {
		modIDs = append(modIDs, en.Kind+"/"+en.ID)
	}
	wantMod := "docs/weekly-digest-2026-w45,recordings/" + histRecID + ",recordings/" + recentRecID + ",chats/lark-a,recordings/" + legacyRecID
	if strings.Join(modIDs, ",") != wantMod || mod.Total != 5 {
		t.Fatalf("by_modified kb.recent = %v (total=%d), want %s", modIDs, mod.Total, wantMod)
	}
	histEntry := mod.Items[1]
	if histEntry.ID != histRecID || !histEntry.Updated.Equal(histStart) || !histEntry.ModifiedAt.Equal(histRedone) ||
		histEntry.Revision != 3 || histEntry.MinutesVersion != 2 {
		t.Fatalf("historical recording entry mismatch: %+v", histEntry)
	}

	// 3. by_modified=true respects until upper bound.
	until := now.Add(-15 * time.Minute).Format(time.RFC3339) // excludes docUpdated (-10m), keeps histRedone (-20m)
	out, _, err = s.Request(context.Background(), assistantwire.MethodKBRecent, json.RawMessage(`{"since":"`+since+`","until":"`+until+`","kinds":["recordings","docs"],"by_modified":true}`))
	if err != nil {
		t.Fatalf("by_modified with until: %v", err)
	}
	bounded := out.(assistantwire.KBRecentResult)
	if bounded.Total != 3 || bounded.Items[0].ID != histRecID {
		t.Fatalf("by_modified with until = %+v, want histRecID first (total 3)", bounded)
	}
}

func TestKBPutDocRPCAndHTTPAndSensitivityGating(t *testing.T) {
	f := newFakeHub()
	// The grants the root gives by the extensions' trust (extensionGrantOf; its part is TestKBSensitiveDocsThroughTheRoot).
	f.grants = map[string]DocGrant{
		"enkeep-memory": docGrant{owner: true},
		"health-reader": docGrant{categories: []string{"health"}},
		"plain-reader":  docGrant{},
	}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	ctx := context.Background()

	rpcCode := func(err error) string {
		var re *rpc.Error
		if errors.As(err, &re) {
			return re.Code
		}
		return ""
	}
	callRPC := func(readerExt, method string, raw string) (any, error) {
		c := ctx
		if readerExt != "" {
			c = assistantwire.WithEntriesReader(c, readerExt)
		}
		out, ok, err := s.Request(c, method, json.RawMessage(raw))
		if !ok {
			t.Fatalf("%s not handled", method)
		}
		return out, err
	}
	putDocRPC := func(ext, params string) (any, error) {
		env, _ := json.Marshal(assistantwire.KBExtensionUpdate{Extension: ext, Params: json.RawMessage(params)})
		return callRPC("", assistantwire.MethodKBExtensionPutDoc, string(env))
	}

	// Un-enveloped kb.put_doc is refused.
	if _, err := callRPC("", assistantwire.MethodKBPutDoc, `{"id":"x","title":"T","body":"B"}`); rpcCode(err) != bus.CodeInvalidParams {
		t.Fatalf("un-enveloped kb.put_doc: %v", err)
	}

	// Extension writes a sensitive health summary via kb.put_doc RPC.
	healthParams := `{"id":"wearable-weekly-2000-w01","title":"Wearable Weekly 2000-W01","summary":"Recovery 50%","body":"HealthTokenSecret HRV 50ms","category":"health","tags":["wearable","weekly"]}`
	out, err := putDocRPC("wearable-sync", healthParams)
	if err != nil {
		t.Fatalf("put health doc: %v", err)
	}
	res := out.(kb.DocWriteResult)
	if !res.Created || res.Revision != 1 || !res.Sensitive || res.Category != "health" {
		t.Fatalf("health create result: %+v", res)
	}
	// Idempotent replay via RPC.
	out, err = putDocRPC("wearable-sync", healthParams)
	if err != nil || !out.(kb.DocWriteResult).Unchanged || out.(kb.DocWriteResult).Revision != 1 {
		t.Fatalf("health replay: %+v %v", out, err)
	}
	// Another extension cannot overwrite it.
	if _, err := putDocRPC("other-ext", healthParams); rpcCode(err) != assistantwire.CodeKBNotWriter {
		t.Fatalf("cross-extension overwrite: %v", err)
	}
	// Invalid path traversal ID rejected.
	if _, err := putDocRPC("wearable-sync", `{"id":"../escape","title":"Bad","body":"Bad"}`); rpcCode(err) != bus.CodeInvalidParams {
		t.Fatalf("traversal id: %v", err)
	}
	// Revision mismatch returns conflict.
	if _, err := putDocRPC("wearable-sync", `{"id":"wearable-weekly-2000-w01","title":"Wearable Weekly 2000-W01","body":"Updated","category":"health","expected_revision":99}`); rpcCode(err) != assistantwire.CodeKBConflict {
		t.Fatalf("conflict revision: %v", err)
	}

	// Authorized HTTP PUT /api/v1/kb/docs/{id}/content: user writes finance, private (no category), and public docs.
	httpPut := func(id, role, ext, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/kb/docs/"+id+"/content", bytes.NewBufferString(body))
		if role != "" {
			req.Header.Set(assistantwire.RoleHeader, role)
		}
		if ext != "" {
			req.Header.Set(assistantwire.ExtensionHeader, ext)
		}
		rec := httptest.NewRecorder()
		serveHTTP(s, rec, req)
		return rec
	}
	if rec := httpPut("finance-2026-11", "full", "", `{"title":"Monthly Bills 2026-11","summary":"Fixed spend stable","body":"FinanceTokenSecret total 1200","category":"finance"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sensitive":true`) {
		t.Fatalf("http put finance: %d %s", rec.Code, rec.Body.String())
	}
	if rec := httpPut("private-note", "full", "", `{"title":"Private Reflection","body":"PrivateTokenSecret personal reflection","sensitive":true}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sensitive":true`) {
		t.Fatalf("http put private: %d %s", rec.Code, rec.Body.String())
	}
	if rec := httpPut("public-notes", "full", "", `{"title":"Team Notes","body":"PublicTokenOpen sprint retro","category":"notes"}`); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"sensitive":true`) {
		t.Fatalf("http put public: %d %s", rec.Code, rec.Body.String())
	}
	// Unauthorized HTTP write checks: non-full non-extension rejected; missing extension header rejected; cross-owner rejected; conflict 409; id mismatch 400.
	if rec := httpPut("nope", "scoped", "", `{"title":"X","body":"Y"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("scoped role put: %d, want 403", rec.Code)
	}
	if rec := httpPut("nope", roleExtension, "", `{"title":"X","body":"Y"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("extension without header put: %d, want 403", rec.Code)
	}
	if rec := httpPut("finance-2026-11", roleExtension, "other-ext", `{"title":"Hijack","body":"Bad"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("extension overwriting user doc: %d, want 403", rec.Code)
	}
	if rec := httpPut("finance-2026-11", "full", "", `{"title":"Monthly Bills 2026-11","body":"New","category":"finance","expected_revision":5}`); rec.Code != http.StatusConflict {
		t.Fatalf("http conflict: %d, want 409", rec.Code)
	}
	if rec := httpPut("finance-2026-11", "full", "", `{"id":"other-id","title":"Mismatched","body":"X"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("http id mismatch: %d, want 400", rec.Code)
	}

	// ---- Sensitivity gating verification across RPC ----
	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	recentIDs := func(ext string) []string {
		out, err := callRPC(ext, assistantwire.MethodKBRecent, `{"since":"`+since+`","kinds":["docs"],"by_modified":true}`)
		if err != nil {
			t.Fatalf("kb.recent(%q): %v", ext, err)
		}
		var ids []string
		for _, en := range out.(assistantwire.KBRecentResult).Items {
			ids = append(ids, en.ID)
		}
		return ids
	}
	containsAll := func(got []string, want ...string) bool {
		if len(got) != len(want) {
			return false
		}
		for _, w := range want {
			found := false
			for _, g := range got {
				if g == w {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}

	// Unnamed RPC reader & plain third-party extension: see ONLY public-notes.
	for _, ext := range []string{"", "plain-reader"} {
		if got := recentIDs(ext); !containsAll(got, "public-notes") {
			t.Fatalf("kb.recent(%q) = %v, want [public-notes]", ext, got)
		}
		for _, secretID := range []string{"wearable-weekly-2000-w01", "finance-2026-11", "private-note"} {
			if _, err := callRPC(ext, assistantwire.MethodKBGet, `{"kind":"docs","id":"`+secretID+`"}`); rpcCode(err) != "not_found" {
				t.Fatalf("kb.get(%q, %s) = %v, want not_found", ext, secretID, err)
			}
		}
		if out, err := callRPC(ext, assistantwire.MethodKBSearch, `{"query":"HealthTokenSecret","messages":false}`); err != nil || len(out.(assistantwire.KBSearchResult).Hits) != 0 {
			t.Fatalf("kb.search(%q) leaked health doc: %+v %v", ext, out, err)
		}
	}
	// Plain third-party extension cannot probe/mutate a sensitive doc via kb.update.
	updEnv, _ := json.Marshal(assistantwire.KBExtensionUpdate{
		Extension: "plain-reader",
		Params:    json.RawMessage(`{"kind":"docs","id":"wearable-weekly-2000-w01","note":"probe"}`),
	})
	if _, err := callRPC("plain-reader", assistantwire.MethodKBExtensionUpdate, string(updEnv)); rpcCode(err) != "not_found" {
		t.Fatalf("plain-reader kb.update on health doc = %v, want not_found", err)
	}

	// Third-party extension granted "health": sees health + public, NOT finance or private-note.
	for _, reader := range []string{"", "plain-reader", "health-reader"} {
		batch, err := callRPC(reader, assistantwire.MethodKBGet, `{"kind":"docs","ids":["wearable-weekly-2000-w01","finance-2026-11","missing","public-notes"],"include_body":true}`)
		if err != nil {
			t.Fatal(err)
		}
		rows := batch.(assistantwire.KBGetResult).Documents
		for i, row := range rows {
			if i == 3 || i == 0 && reader == "health-reader" {
				if row.Status != "ok" || row.Body == "" {
					t.Fatalf("missing row %d for %q", i, reader)
				}
			} else if row.Status != "not_found" || row.Body != "" || row.Title != "" || row.Revision != 0 {
				t.Fatalf("disclosed row %d for %q", i, reader)
			}
		}
	}
	for _, raw := range []string{`{"kind":"docs","ids":[]}`, `{"kind":"docs","ids":["a"],"id":"b"}`, `{"kind":"chats","ids":["a"]}`, `{"kind":"docs","ids":[` + strings.Repeat(`"a",`, 32) + `"a"]}`} {
		if _, err := callRPC("", assistantwire.MethodKBGet, raw); rpcCode(err) != bus.CodeInvalidParams {
			t.Fatalf("invalid batch: %v", err)
		}
	}
	if got := recentIDs("health-reader"); !containsAll(got, "wearable-weekly-2000-w01", "public-notes") {
		t.Fatalf("kb.recent(health-reader) = %v, want health + public", got)
	}
	if _, err := callRPC("health-reader", assistantwire.MethodKBGet, `{"kind":"docs","id":"wearable-weekly-2000-w01"}`); err != nil {
		t.Fatalf("kb.get(health-reader, health): %v", err)
	}
	if _, err := callRPC("health-reader", assistantwire.MethodKBGet, `{"kind":"docs","id":"finance-2026-11"}`); rpcCode(err) != "not_found" {
		t.Fatalf("kb.get(health-reader, finance) = %v, want not_found", err)
	}
	if _, err := callRPC("health-reader", assistantwire.MethodKBGet, `{"kind":"docs","id":"private-note"}`); rpcCode(err) != "not_found" {
		t.Fatalf("kb.get(health-reader, private) = %v, want not_found", err)
	}
	if out, err := callRPC("health-reader", assistantwire.MethodKBSearch, `{"query":"HealthTokenSecret","messages":false}`); err != nil || len(out.(assistantwire.KBSearchResult).Hits) != 1 {
		t.Fatalf("kb.search(health-reader, health): %+v %v", out, err)
	}
	if out, err := callRPC("health-reader", assistantwire.MethodKBSearch, `{"query":"FinanceTokenSecret","messages":false}`); err != nil || len(out.(assistantwire.KBSearchResult).Hits) != 0 {
		t.Fatalf("kb.search(health-reader, finance) leaked: %+v %v", out, err)
	}

	// Owner-trusted extension (enkeep-memory): sees ALL 4 documents!
	if got := recentIDs("enkeep-memory"); !containsAll(got, "wearable-weekly-2000-w01", "finance-2026-11", "private-note", "public-notes") {
		t.Fatalf("kb.recent(enkeep-memory) = %v, want all 4 docs", got)
	}
	if out, err := callRPC("enkeep-memory", assistantwire.MethodKBSearch, `{"query":"FinanceTokenSecret","messages":false}`); err != nil || len(out.(assistantwire.KBSearchResult).Hits) != 1 {
		t.Fatalf("kb.search(enkeep-memory, finance): %+v %v", out, err)
	}

	// ---- Sensitivity gating verification across HTTP ----
	httpGet := func(path, role, ext string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if role != "" {
			req.Header.Set(assistantwire.RoleHeader, role)
		}
		if ext != "" {
			req.Header.Set(assistantwire.ExtensionHeader, ext)
		}
		rec := httptest.NewRecorder()
		serveHTTP(s, rec, req)
		return rec
	}
	if rec := httpGet("/api/v1/kb/docs/wearable-weekly-2000-w01", roleExtension, "plain-reader"); rec.Code != http.StatusNotFound {
		t.Fatalf("http ext plain-reader get health = %d, want 404", rec.Code)
	}
	if rec := httpGet("/api/v1/kb/docs/wearable-weekly-2000-w01", roleExtension, "enkeep-memory"); rec.Code != http.StatusOK {
		t.Fatalf("http ext owner get health = %d, want 200", rec.Code)
	}
	if rec := httpGet("/api/v1/kb/docs", roleExtension, "plain-reader"); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "wearable-weekly-2000-w01") || !strings.Contains(rec.Body.String(), "public-notes") {
		t.Fatalf("http ext plain-reader list = %d %s", rec.Code, rec.Body.String())
	}
	if rec := httpGet("/api/v1/kb-search?q=HealthTokenSecret&messages=0", roleExtension, "plain-reader"); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "wearable-weekly-2000-w01") {
		t.Fatalf("http ext plain-reader search leaked: %d %s", rec.Code, rec.Body.String())
	}
	if rec := httpGet("/api/v1/kb-search?q=HealthTokenSecret&results=1", roleExtension, "plain-reader"); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "wearable-weekly-2000-w01") {
		t.Fatalf("http ext plain-reader find leaked: %d %s", rec.Code, rec.Body.String())
	}
	if rec := httpGet("/api/v1/kb/docs/wearable-weekly-2000-w01", "full", ""); rec.Code != http.StatusOK {
		t.Fatalf("http full user get health = %d, want 200", rec.Code)
	}
}

func TestDocSkipPathFailsClosed(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: store}
	skip := kb.DocSkipPath(e, DocSensitive)
	const rel = "docs/sample.json"
	if !skip(rel) || !skip("/"+rel) || skip("projects/sample/summary.md") {
		t.Fatal("only the missing document should be blocked")
	}
	for _, tc := range []struct {
		body string
		deny bool
	}{
		{`{"content":"shared"}`, false},
		{`{"sensitive":true,"content":"blocked"}`, true},
		{`{"sensitive_categories":["health"],"content":"blocked"}`, true},
		{`{"content":"unfinished"`, true},
		{`{"content":"shared"}`, false},
	} {
		if err := os.WriteFile(filepath.Join(store.Dir, rel), []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if skip(rel) != tc.deny || skip("/"+rel) != tc.deny || skip("docs/sample.md") != tc.deny {
			t.Fatalf("expected deny=%t for %s", tc.deny, tc.body)
		}
	}

	// Single-category grants must fail closed when a document spans multiple sensitive categories.
	healthOnly := kb.DocSkipPath(e, func(sensitive bool, category string) bool {
		return sensitive && category != "health"
	})
	if err := os.WriteFile(filepath.Join(store.Dir, rel), []byte(`{"sensitive_categories":["health"],"content":"ok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if healthOnly(rel) {
		t.Fatal("single-category health grant should allow single-category health doc")
	}
	if err := os.WriteFile(filepath.Join(store.Dir, rel), []byte(`{"category":"health","sensitive_categories":["health","finance"],"content":"multi"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !healthOnly(rel) {
		t.Fatal("single-category health grant must reject multi-category doc")
	}
}
