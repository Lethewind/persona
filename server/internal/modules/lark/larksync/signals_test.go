package larksync

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

func searchUnitWithMeta(entity, token, docTypes, url, ownerID string, edited time.Time) map[string]any {
	meta := map[string]any{
		"token":       token,
		"doc_types":   docTypes,
		"url":         url,
		"update_time": secs(edited),
	}
	if ownerID != "" {
		meta["owner_id"] = ownerID
	}
	return map[string]any{
		"entity_type":       entity,
		"title_highlighted": "<h>" + token + "</h>",
		"result_meta":       meta,
	}
}

// Each discovery path maps to the expected native kbwire.Item.Signals, and meetings (minutes) carry no document
// signals.
func TestDocSignalsByDiscoverySource(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	edited := testNow.Add(-10 * time.Minute)
	otherOwner := "ou_other"

	f.handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("folder_token") {
		case "":
			writeData(w, map[string]any{"files": []any{
				map[string]any{"token": "dox000000000011xxxxxxxxxxxx", "name": "Drive Doc", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000011xxxxxxxxxxxx", "modified_time": secs(edited)},
			}})
		case "fldShared":
			writeData(w, map[string]any{"files": []any{
				map[string]any{"token": "dox000000000020xxxxxxxxxxxx", "name": "Folder Other", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000020xxxxxxxxxxxx", "owner_id": otherOwner, "modified_time": secs(edited)},
				map[string]any{"token": "dox000000000019xxxxxxxxxxxx", "name": "Folder Mine", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000019xxxxxxxxxxxx", "owner_id": testOwner, "modified_time": secs(edited)},
			}})
		default:
			writeData(w, map[string]any{"files": []any{}})
		}
	})
	f.data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{
		map[string]any{"space_id": "spPersonal", "space_type": "my_library"},
	}})
	f.data("/open-apis/wiki/v2/spaces/spPersonal/nodes", map[string]any{"items": []any{
		map[string]any{"node_token": "wikPersonal", "obj_token": "doxWiki", "obj_type": "docx", "title": "Personal Wiki", "obj_edit_time": secs(edited)},
	}})
	f.handle("/open-apis/wiki/v2/spaces/get_node", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("token") {
		case "wik000000000016xxxxxxxxxxxx":
			writeData(w, map[string]any{"node": map[string]any{
				"node_token": "wik000000000016xxxxxxxxxxxx", "obj_token": "doxWikiViewed", "obj_type": "docx",
				"title": "Team Wiki Viewed", "owner": otherOwner, "obj_edit_time": secs(edited),
			}})
		case "wik000000000008xxxxxxxxxxxx":
			writeData(w, map[string]any{"node": map[string]any{
				"node_token": "wik000000000008xxxxxxxxxxxx", "obj_token": "doxWikiOwned", "obj_type": "docx",
				"title": "Team Wiki Owned", "owner": testOwner, "obj_edit_time": secs(edited),
			}})
		default:
			t.Errorf("unexpected get_node token %q", r.URL.Query().Get("token"))
			writeData(w, map[string]any{})
		}
	})
	w0Start := testNow.Add(-docSearchWindow).Unix()
	f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		ws, _, mode := docSearchRange(t, body)
		if ws != w0Start {
			writeData(w, map[string]any{"res_units": []any{}})
			return
		}
		if mode == "creator" {
			writeData(w, map[string]any{"res_units": []any{
				searchUnitWithMeta("DOC", "dox000000000009xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000009xxxxxxxxxxxx", testOwner, edited),
			}})
			return
		}
		writeData(w, map[string]any{"res_units": []any{
			searchUnitWithMeta("DOC", "dox000000000053xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000053xxxxxxxxxxxx", otherOwner, edited),
			searchUnitWithMeta("DOC", "dox000000000046xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000046xxxxxxxxxxxx", testOwner, edited),
			searchUnitWithMeta("WIKI", "wik000000000016xxxxxxxxxxxx", "", "https://tenant.feishu.cn/wiki/wik000000000016xxxxxxxxxxxx", otherOwner, edited),
			searchUnitWithMeta("WIKI", "wik000000000008xxxxxxxxxxxx", "", "https://tenant.feishu.cn/wiki/wik000000000008xxxxxxxxxxxx", "", edited),
			searchUnitWithMeta("DOC", "fldShared", "FOLDER", "", otherOwner, edited),
		}})
	})
	f.handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, map[string]any{"metas": []any{
			map[string]any{"doc_token": "dox000000000028xxxxxxxxxxxx", "doc_type": "docx", "title": "Linked Other", "owner_id": otherOwner, "latest_modify_time": secs(edited), "url": "https://tenant.feishu.cn/docx/dox000000000028xxxxxxxxxxxx"},
			map[string]any{"doc_token": "dox000000000027xxxxxxxxxxxx", "doc_type": "docx", "title": "Linked Mine", "owner_id": testOwner, "latest_modify_time": secs(edited), "url": "https://tenant.feishu.cn/docx/dox000000000027xxxxxxxxxxxx"},
		}})
	})
	f.handle(minuteSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Filter map[string]any `json:"filter"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		ct, _ := body.Filter["create_time"].(map[string]any)
		if ct["start_time"] == testNow.Add(-minuteSearchWindow).UTC().Format(time.RFC3339) && body.Filter["owner_ids"] == nil && body.Filter["participant_ids"] == nil {
			writeData(w, map[string]any{"items": []any{
				map[string]any{"token": "obcnM10000000000", "meta_data": map[string]any{"app_link": "https://tenant.feishu.cn/minutes/obcnM10000000000"}},
			}})
			return
		}
		writeData(w, map[string]any{"items": []any{}})
	})
	f.data("/open-apis/minutes/v1/minutes/obcnM10000000000", map[string]any{"minute": map[string]any{
		"title": "Weekly Sync", "create_time": strconv.FormatInt(edited.UnixMilli(), 10), "url": "https://tenant.feishu.cn/minutes/obcnM10000000000",
	}})
	f.handle("/open-apis/minutes/v1/minutes/obcnM10000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("transcript text"))
	})
	for _, tok := range []string{
		"dox000000000011xxxxxxxxxxxx", "doxWiki", "dox000000000009xxxxxxxxxxxx", "dox000000000053xxxxxxxxxxxx", "dox000000000046xxxxxxxxxxxx",
		"doxWikiViewed", "doxWikiOwned", "dox000000000020xxxxxxxxxxxx", "dox000000000019xxxxxxxxxxxx",
		"dox000000000028xxxxxxxxxxxx", "dox000000000027xxxxxxxxxxxx",
	} {
		docxDoc(f, tok, 2, "body "+tok)
	}

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierDocs)
	queueRaw, _ := marshalPendingLinksState("", []pendingLink{
		{Token: "dox000000000028xxxxxxxxxxxx", ObjType: "docx", URL: "https://tenant.feishu.cn/docx/dox000000000028xxxxxxxxxxxx"},
		{Token: "dox000000000027xxxxxxxxxxxx", ObjType: "docx", URL: "https://tenant.feishu.cn/docx/dox000000000027xxxxxxxxxxxx"},
	})
	res, err := s.Run(t.Context(), b, staticToken("tok"), map[string]string{larksyncwire.PendingLinksCursor: queueRaw}, newMemIndex())
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: err=%v errors=%+v", err, res.Errors)
	}

	want := map[string][]string{
		larksyncwire.KeyDoc + "dox000000000011xxxxxxxxxxxx": {kbwire.SignalAuthored},
		larksyncwire.KeyDoc + "doxWiki":                     {kbwire.SignalAuthored},
		larksyncwire.KeyDoc + "dox000000000009xxxxxxxxxxxx": {kbwire.SignalAuthored},
		larksyncwire.KeyDoc + "dox000000000053xxxxxxxxxxxx": {kbwire.SignalViewed},
		larksyncwire.KeyDoc + "dox000000000046xxxxxxxxxxxx": {kbwire.SignalAuthored, kbwire.SignalViewed},
		larksyncwire.KeyDoc + "doxWikiViewed":               {kbwire.SignalViewed},
		larksyncwire.KeyDoc + "doxWikiOwned":                {kbwire.SignalAuthored, kbwire.SignalViewed},
		larksyncwire.KeyDoc + "dox000000000020xxxxxxxxxxxx": {kbwire.SignalViewed},
		larksyncwire.KeyDoc + "dox000000000019xxxxxxxxxxxx": {kbwire.SignalAuthored, kbwire.SignalViewed},
		larksyncwire.KeyDoc + "dox000000000028xxxxxxxxxxxx": {kbwire.SignalMentions},
		larksyncwire.KeyDoc + "dox000000000027xxxxxxxxxxxx": {kbwire.SignalMentions, kbwire.SignalAuthored},
		larksyncwire.KeyMinute + "obcnM10000000000":         nil,
	}
	for key, wantSigs := range want {
		d, ok := docByKey(res.Docs, key)
		if !ok {
			t.Errorf("missing %s in res.Docs", key)
			continue
		}
		if !slices.Equal(d.Signals, wantSigs) {
			t.Errorf("%s signals = %v, want %v", key, d.Signals, wantSigs)
		}
	}
}

// Within a single run, a document sighted across multiple stages carries the canonical union of every valid sighting's
// signals; scope-deferred documents preserve their originating signals across runs instead of turning into mentions.
func TestDocSignalsSingleRunMultiPhaseUnionAndScopeDeferral(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	edited := testNow.Add(-10 * time.Minute)
	otherOwner := "ou_other"

	f.data("/open-apis/drive/v1/files", map[string]any{"files": []any{
		map[string]any{"token": "dox000000000013xxxxxxxxxxxx", "name": "Drive+Open", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000013xxxxxxxxxxxx", "modified_time": secs(edited)},
		map[string]any{"token": "dox000000000012xxxxxxxxxxxx", "name": "Drive+Link", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000012xxxxxxxxxxxx", "modified_time": secs(edited)},
	}})
	f.data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{}})
	w0Start := testNow.Add(-docSearchWindow).Unix()
	allowSheets := false
	f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		ws, _, mode := docSearchRange(t, body)
		if ws != w0Start {
			writeData(w, map[string]any{"res_units": []any{}})
			return
		}
		if mode == "creator" {
			writeData(w, map[string]any{"res_units": []any{
				searchUnitWithMeta("DOC", "dox000000000043xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000043xxxxxxxxxxxx", testOwner, edited),
			}})
			return
		}
		writeData(w, map[string]any{"res_units": []any{
			searchUnitWithMeta("DOC", "dox000000000013xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000013xxxxxxxxxxxx", otherOwner, edited),
			searchUnitWithMeta("DOC", "dox000000000044xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000044xxxxxxxxxxxx", otherOwner, edited),
			searchUnitWithMeta("DOC", "dox000000000043xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000043xxxxxxxxxxxx", "", edited),
			searchUnitWithMeta("DOC", "sht000000000008xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000008xxxxxxx", otherOwner, edited),
		}})
	})
	f.handle("/open-apis/sheets/v3/spreadsheets/sht000000000008xxxxxxx/sheets/query", func(w http.ResponseWriter, _ *http.Request) {
		if !allowSheets {
			writeCode(w, http.StatusForbidden, 99991672, "missing scope sheets:spreadsheet:readonly")
			return
		}
		writeData(w, map[string]any{"sheets": []any{map[string]any{"sheet_id": "s1", "title": "S1", "resource_type": "sheet"}}})
	})
	f.data("/open-apis/sheets/v2/spreadsheets/sht000000000008xxxxxxx/values/s1!A1:T200", map[string]any{
		"valueRange": map[string]any{"values": [][]any{{"A"}, {"1"}}},
	})
	f.handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, map[string]any{"metas": []any{}})
	})
	for _, tok := range []string{"dox000000000013xxxxxxxxxxxx", "dox000000000012xxxxxxxxxxxx", "dox000000000044xxxxxxxxxxxx", "dox000000000043xxxxxxxxxxxx"} {
		docxDoc(f, tok, 3, "body "+tok)
	}

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierDocs)
	b.AuthorizedAt = testNow.Add(-time.Hour)
	idx := newMemIndex()
	queueRaw, _ := marshalPendingLinksState(authEpoch(b), []pendingLink{
		{Token: "dox000000000012xxxxxxxxxxxx", ObjType: "docx", URL: "https://tenant.feishu.cn/docx/dox000000000012xxxxxxxxxxxx"},
		{Token: "dox000000000044xxxxxxxxxxxx", ObjType: "docx", URL: "https://tenant.feishu.cn/docx/dox000000000044xxxxxxxxxxxx"},
	})
	res, err := s.Run(t.Context(), b, staticToken("tok"), map[string]string{larksyncwire.PendingLinksCursor: queueRaw}, idx)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string][]string{
		larksyncwire.KeyDoc + "dox000000000013xxxxxxxxxxxx": {kbwire.SignalAuthored, kbwire.SignalViewed},
		larksyncwire.KeyDoc + "dox000000000012xxxxxxxxxxxx": {kbwire.SignalMentions, kbwire.SignalAuthored},
		larksyncwire.KeyDoc + "dox000000000044xxxxxxxxxxxx": {kbwire.SignalMentions, kbwire.SignalViewed},
		larksyncwire.KeyDoc + "dox000000000043xxxxxxxxxxxx": {kbwire.SignalAuthored, kbwire.SignalViewed},
	}
	for key, wantSigs := range want {
		d, ok := docByKey(res.Docs, key)
		if !ok {
			t.Fatalf("missing %s", key)
		}
		if !slices.Equal(d.Signals, wantSigs) {
			t.Errorf("%s signals = %v, want %v", key, d.Signals, wantSigs)
		}
	}

	// The viewed sheet deferred for missing sheets scope stays tagged as viewed when the scope is later granted,
	// rather than being promoted to mentions just because it waited in links_queue.
	allowSheets = true
	b.AuthorizedAt = testNow.Add(time.Minute)
	clk.advance(2 * time.Minute)
	res2, err := s.Run(t.Context(), b, staticToken("tok"), res.Cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	sht, ok := docByKey(res2.Docs, larksyncwire.KeyDoc+"sht000000000008xxxxxxx")
	if !ok {
		t.Fatalf("expected sht000000000008xxxxxxx after scope grant, got %+v", res2.Docs)
	}
	if !slices.Equal(sht.Signals, []string{kbwire.SignalViewed}) {
		t.Errorf("deferred viewed sheet signals = %v, want [viewed]", sht.Signals)
	}
	if entries := sourceEntries(sht.Sources); !slices.Equal(entries, []string{larksyncwire.EntryDocSearch}) {
		t.Errorf("deferred viewed sheet source entries = %v, want [doc_search]", entries)
	}
}

func sourceEntries(refs []larksyncwire.SourceRef) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		out = append(out, ref.Entry)
	}
	return out
}

// Regression test for scope-deferred non-message documents across later revisions:
//  1. A viewed-only sheet discovered via open_time doc_search and deferred for a missing scope keeps EntryDocSearch
//     (not EntryMessage) in the persisted index once recovered, so a later revision still emits [viewed] without a
//     spurious mentions signal, and a subsequent real message link at the same revision promotes it to [mentions].
//  2. An authored sheet discovered via personal Drive and deferred for a missing scope keeps EntryDrive in the index
//     once recovered, so a later open_time revision preserves [authored viewed] without adding mentions.
//  3. A scope-deferred doc_search sheet that is also referenced in a chat message while waiting keeps both entries
//     and preserves [mentions viewed] on later revisions.
func TestDocSignalsScopeDeferredPreservesSignalsAcrossRevisions(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	otherOwner := "ou_other"
	edited1 := testNow.Add(-10 * time.Minute)
	edited2 := testNow.Add(15 * time.Minute)
	allowSheets := false
	driveEnabled := true
	searchRev := 1
	sheetVal := "v1"

	f.handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		if !driveEnabled || r.URL.Query().Get("folder_token") != "" {
			writeData(w, map[string]any{"files": []any{}})
			return
		}
		writeData(w, map[string]any{"files": []any{
			map[string]any{
				"token": "sht000000000003xxxxxxx", "name": "My Deferred Sheet", "type": "sheet",
				"url": "https://tenant.feishu.cn/sheets/sht000000000003xxxxxxx", "modified_time": secs(edited1),
			},
		}})
	})
	f.data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{}})
	f.handle(minuteSearchPath, func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, map[string]any{"items": []any{}})
	})
	w0Start := testNow.Add(-docSearchWindow).Unix()
	f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		ws, _, mode := docSearchRange(t, body)
		if mode == "creator" {
			writeData(w, map[string]any{"res_units": []any{}})
			return
		}
		if searchRev == 1 {
			if ws != w0Start {
				writeData(w, map[string]any{"res_units": []any{}})
				return
			}
			writeData(w, map[string]any{"res_units": []any{
				searchUnitWithMeta("DOC", "sht000000000008xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000008xxxxxxx", otherOwner, edited1),
				searchUnitWithMeta("DOC", "sht000000000002xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000002xxxxxxx", otherOwner, edited1),
			}})
			return
		}
		if searchRev != 2 {
			writeData(w, map[string]any{"res_units": []any{}})
			return
		}
		// Incremental revision 2 discovered via open_time doc_search for all three sheets.
		writeData(w, map[string]any{"res_units": []any{
			searchUnitWithMeta("DOC", "sht000000000008xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000008xxxxxxx", otherOwner, edited2),
			searchUnitWithMeta("DOC", "sht000000000003xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000003xxxxxxx", otherOwner, edited2),
			searchUnitWithMeta("DOC", "sht000000000002xxxxxxx", "SHEET", "https://tenant.feishu.cn/sheets/sht000000000002xxxxxxx", otherOwner, edited2),
		}})
	})
	f.handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, map[string]any{"metas": []any{
			map[string]any{
				"doc_token": "sht000000000008xxxxxxx", "doc_type": "sheet", "title": "sht000000000008xxxxxxx",
				"owner_id": otherOwner, "latest_modify_time": secs(edited2),
				"url": "https://tenant.feishu.cn/sheets/sht000000000008xxxxxxx",
			},
			map[string]any{
				"doc_token": "sht000000000002xxxxxxx", "doc_type": "sheet", "title": "sht000000000002xxxxxxx",
				"owner_id": otherOwner, "latest_modify_time": secs(edited1),
				"url": "https://tenant.feishu.cn/sheets/sht000000000002xxxxxxx",
			},
		}})
	})
	for _, tok := range []string{"sht000000000008xxxxxxx", "sht000000000003xxxxxxx", "sht000000000002xxxxxxx"} {
		tok := tok
		f.handle("/open-apis/sheets/v3/spreadsheets/"+tok+"/sheets/query", func(w http.ResponseWriter, _ *http.Request) {
			if !allowSheets {
				writeCode(w, http.StatusForbidden, 99991672, "missing scope sheets:spreadsheet:readonly")
				return
			}
			writeData(w, map[string]any{"sheets": []any{map[string]any{"sheet_id": "s1", "title": "S1", "resource_type": "sheet"}}})
		})
		f.handle("/open-apis/sheets/v2/spreadsheets/"+tok+"/values/s1!A1:T200", func(w http.ResponseWriter, _ *http.Request) {
			writeData(w, map[string]any{"valueRange": map[string]any{"values": [][]any{{"Col"}, {sheetVal}}}})
		})
	}

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierDocs)
	b.AuthorizedAt = testNow.Add(-time.Hour)
	idx := newMemIndex()

	// Run 1: sheets scope missing -> all three sheets are deferred via deferForScope; shtDeferredAndLinked is also
	// queued from a message link before recovery.
	seedQueue, _ := marshalPendingLinksState(authEpoch(b), []pendingLink{
		{Token: "sht000000000002xxxxxxx", ObjType: "sheet", URL: "https://tenant.feishu.cn/sheets/sht000000000002xxxxxxx", Status: linkStatusScopeMissing, RetryAfter: testNow.Add(time.Hour).Unix()},
	})
	res1, err := s.Run(t.Context(), b, staticToken("tok"), map[string]string{larksyncwire.PendingLinksCursor: seedQueue}, idx)
	if err != nil {
		t.Fatal(err)
	}
	q1 := parsePendingLinksState(res1.Cursors[larksyncwire.PendingLinksCursor])
	byTok := map[string]pendingLink{}
	for _, it := range q1.Items {
		byTok[it.Token] = it
	}
	if got := pendingLinkEntries(ptr(byTok["sht000000000008xxxxxxx"])); !slices.Equal(got, []string{larksyncwire.EntryDocSearch}) {
		t.Fatalf("run 1 sht000000000008xxxxxxx entries = %v, want [doc_search]", got)
	}
	if got := pendingLinkEntries(ptr(byTok["sht000000000003xxxxxxx"])); !slices.Equal(got, []string{larksyncwire.EntryDrive}) {
		t.Fatalf("run 1 sht000000000003xxxxxxx entries = %v, want [drive]", got)
	}
	if got := pendingLinkEntries(ptr(byTok["sht000000000002xxxxxxx"])); !slices.Equal(got, []string{larksyncwire.EntryMessage, larksyncwire.EntryDocSearch}) {
		t.Fatalf("run 1 sht000000000002xxxxxxx entries = %v, want [message_link doc_search]", got)
	}

	// Run 2: sheets scope granted -> queue drains and recovers all three sheets with their originating entries/signals.
	allowSheets = true
	driveEnabled = false // drive cursor already passed edited1; ensure recovery comes from links_queue
	b.AuthorizedAt = testNow.Add(time.Minute)
	clk.advance(2 * time.Minute)
	cursors := mergeTestCursors(map[string]string{larksyncwire.PendingLinksCursor: seedQueue}, res1.Cursors)
	res2, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res2.Errors) != 0 {
		t.Fatalf("run 2: err=%v errors=%+v", err, res2.Errors)
	}
	if d, ok := docByKey(res2.Docs, larksyncwire.KeyDoc+"sht000000000008xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{kbwire.SignalViewed}) {
		t.Fatalf("run 2 sht000000000008xxxxxxx = %+v (ok=%v), want signals [viewed]", d, ok)
	}
	if got := sourceEntries(idx.recs[larksyncwire.KeyDoc+"sht000000000008xxxxxxx"].Sources); !slices.Equal(got, []string{larksyncwire.EntryDocSearch}) {
		t.Fatalf("run 2 index sht000000000008xxxxxxx sources = %v, want [doc_search]", got)
	}
	if d, ok := docByKey(res2.Docs, larksyncwire.KeyDoc+"sht000000000003xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{kbwire.SignalAuthored}) {
		t.Fatalf("run 2 sht000000000003xxxxxxx = %+v (ok=%v), want signals [authored]", d, ok)
	}
	if got := sourceEntries(idx.recs[larksyncwire.KeyDoc+"sht000000000003xxxxxxx"].Sources); !slices.Equal(got, []string{larksyncwire.EntryDrive}) {
		t.Fatalf("run 2 index sht000000000003xxxxxxx sources = %v, want [drive]", got)
	}
	if d, ok := docByKey(res2.Docs, larksyncwire.KeyDoc+"sht000000000002xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{kbwire.SignalMentions, kbwire.SignalViewed}) {
		t.Fatalf("run 2 sht000000000002xxxxxxx = %+v (ok=%v), want signals [mentions viewed]", d, ok)
	}

	// Run 3: a later revision arrives via incremental open_time doc_search.
	// shtViewedDeferred must stay [viewed] (no spurious mentions);
	// shtDriveDeferred must preserve [authored viewed] (no spurious mentions);
	// shtDeferredAndLinked must preserve [mentions viewed].
	searchRev = 2
	sheetVal = "v2"
	clk.advance(20 * time.Minute)
	cursors = mergeTestCursors(cursors, res2.Cursors)
	res3, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res3.Errors) != 0 {
		t.Fatalf("run 3: err=%v errors=%+v", err, res3.Errors)
	}
	if d, ok := docByKey(res3.Docs, larksyncwire.KeyDoc+"sht000000000008xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{kbwire.SignalViewed}) {
		t.Errorf("run 3 sht000000000008xxxxxxx = %+v (ok=%v), want signals [viewed] (no spurious mentions)", d, ok)
	}
	if got := sourceEntries(idx.recs[larksyncwire.KeyDoc+"sht000000000008xxxxxxx"].Sources); slices.Contains(got, larksyncwire.EntryMessage) {
		t.Errorf("run 3 index sht000000000008xxxxxxx unexpectedly carries message_link: %v", got)
	}
	if d, ok := docByKey(res3.Docs, larksyncwire.KeyDoc+"sht000000000003xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{kbwire.SignalAuthored, kbwire.SignalViewed}) {
		t.Errorf("run 3 sht000000000003xxxxxxx = %+v (ok=%v), want signals [authored viewed]", d, ok)
	}
	if d, ok := docByKey(res3.Docs, larksyncwire.KeyDoc+"sht000000000002xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{kbwire.SignalMentions, kbwire.SignalViewed}) {
		t.Errorf("run 3 sht000000000002xxxxxxx = %+v (ok=%v), want signals [mentions viewed]", d, ok)
	}

	// Run 4: shtViewedDeferred is now genuinely linked in a chat message at the same revision (edited2) and promotes
	// once to [mentions].
	searchRev = 3
	clk.advance(5 * time.Minute)
	cursors = mergeTestCursors(cursors, res3.Cursors)
	msgQueue, _ := marshalPendingLinksState(authEpoch(b), []pendingLink{
		{Token: "sht000000000008xxxxxxx", ObjType: "sheet", URL: "https://tenant.feishu.cn/sheets/sht000000000008xxxxxxx"},
	})
	cursors[larksyncwire.PendingLinksCursor] = msgQueue
	res4, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res4.Errors) != 0 {
		t.Fatalf("run 4: err=%v errors=%+v", err, res4.Errors)
	}
	if d, ok := docByKey(res4.Docs, larksyncwire.KeyDoc+"sht000000000008xxxxxxx"); !ok || !slices.Equal(d.Signals, []string{kbwire.SignalMentions}) {
		t.Errorf("run 4 sht000000000008xxxxxxx = %+v (ok=%v), want promoted signals [mentions]", d, ok)
	}

	// Verify savePendingLinks prunes a scope-deferred doc already fetched in the same run without injecting
	// EntryMessage, and legacy cursors carrying non-mentions Signals without Entries default to EntryDocSearch.
	sameRunQueue, _ := marshalPendingLinksState(authEpoch(b), []pendingLink{
		{Token: "shtSameRun", ObjType: "sheet", Entries: []string{larksyncwire.EntryDocSearch}, Signals: []string{kbwire.SignalViewed}},
	})
	rSame := newRun(s.Syncer, b, staticToken("tok"), map[string]string{larksyncwire.PendingLinksCursor: sameRunQueue}, idx, testNow.Add(time.Minute))
	rSame.docs[larksyncwire.KeyDoc+"shtSameRun"] = &docState{
		kind:    recDoc,
		fetched: true,
		doc:     larksyncwire.Doc{Key: larksyncwire.KeyDoc + "shtSameRun", Revision: 2, Body: "body"},
		sightings: []sighting{{
			resource: larksyncwire.ResDocSearch,
			ref:      rSame.ref(larksyncwire.EntryDocSearch),
			revision: 2,
			signals:  []string{kbwire.SignalViewed},
		}},
	}
	rSame.savePendingLinks()
	if got := sourceEntries(refsOf(rSame.docs[larksyncwire.KeyDoc+"shtSameRun"].sightings)); !slices.Equal(got, []string{larksyncwire.EntryDocSearch}) {
		t.Errorf("savePendingLinks same-run pruned source entries = %v, want [doc_search]", got)
	}

	legacyViewed := &pendingLink{Token: "shtLegacy", ObjType: "sheet", Signals: []string{kbwire.SignalViewed}}
	if got := pendingLinkEntries(legacyViewed); !slices.Equal(got, []string{larksyncwire.EntryDocSearch}) {
		t.Errorf("legacy viewed pendingLink entries = %v, want [doc_search]", got)
	}
	legacyMsg := &pendingLink{Token: "doxMsg", ObjType: "docx"}
	if got := pendingLinkEntries(legacyMsg); !slices.Equal(got, []string{larksyncwire.EntryMessage}) {
		t.Errorf("legacy message pendingLink entries = %v, want [message_link]", got)
	}
}

func ptr[T any](v T) *T { return &v }

// Across runs:
//  1. Updating a document previously seen in Drive or message_link via an incremental open_time search keeps the
//     stronger authored/mentions signal alongside viewed.
//  2. A document previously indexed only via doc_search (viewed) is promoted once at the same revision when later
//     sighted via links_queue (mentions), and is not re-fetched on subsequent runs.
func TestDocSignalsMultiRunPreservationAndPromotion(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	emptyDocs(f)
	edited := testNow.Add(-5 * time.Minute)
	otherOwner := "ou_other"

	docxDoc(f, "dox000000000007xxxxxxxxxxxx", 5, "authored rev 5")
	docxDoc(f, "dox000000000026xxxxxxxxxxxx", 5, "linked rev 5")
	docxDoc(f, "dox000000000054xxxxxxxxxxxx", 4, "viewed rev 4")
	f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _, mode := docSearchRange(t, body)
		if mode == "creator" {
			writeData(w, map[string]any{"res_units": []any{}})
			return
		}
		writeData(w, map[string]any{"res_units": []any{
			searchUnitWithMeta("DOC", "dox000000000007xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000007xxxxxxxxxxxx", otherOwner, edited),
			searchUnitWithMeta("DOC", "dox000000000026xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/docx/dox000000000026xxxxxxxxxxxx", otherOwner, edited),
		}})
	})
	f.handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, map[string]any{"metas": []any{
			map[string]any{"doc_token": "dox000000000054xxxxxxxxxxxx", "doc_type": "docx", "title": "Viewed Then Linked", "owner_id": otherOwner, "latest_modify_time": secs(edited), "url": "https://tenant.feishu.cn/docx/dox000000000054xxxxxxxxxxxx"},
		}})
	})

	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierDocs)
	idx := newMemIndex()
	idx.recs[larksyncwire.KeyDoc+"dox000000000007xxxxxxxxxxxx"] = larksyncwire.IndexRecord{
		Key: larksyncwire.KeyDoc + "dox000000000007xxxxxxxxxxxx", Kind: recDoc, Revision: 4, BodyHash: hashOf("rev 4"),
		Sources: []larksyncwire.SourceRef{{Channel: larksyncwire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: larksyncwire.EntryDrive}},
	}
	idx.recs[larksyncwire.KeyDoc+"dox000000000026xxxxxxxxxxxx"] = larksyncwire.IndexRecord{
		Key: larksyncwire.KeyDoc + "dox000000000026xxxxxxxxxxxx", Kind: recDoc, Revision: 4, BodyHash: hashOf("rev 4"),
		Sources: []larksyncwire.SourceRef{{Channel: larksyncwire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: larksyncwire.EntryMessage}},
	}
	idx.recs[larksyncwire.KeyDoc+"dox000000000054xxxxxxxxxxxx"] = larksyncwire.IndexRecord{
		Key: larksyncwire.KeyDoc + "dox000000000054xxxxxxxxxxxx", Kind: recDoc, Revision: 4, BodyHash: hashOf("viewed rev 4"),
		Sources: []larksyncwire.SourceRef{{Channel: larksyncwire.ConnectorID, Binding: b.Key, Account: b.AccountID, Entry: larksyncwire.EntryDocSearch}},
	}

	searchDone, _ := json.Marshal(docSearchProgress{Version: searchProgressV2, Done: true, Since: testNow.Add(-time.Hour).Unix()})
	queueRaw, _ := marshalPendingLinksState("", []pendingLink{
		{Token: "dox000000000054xxxxxxxxxxxx", ObjType: "docx", URL: "https://tenant.feishu.cn/docx/dox000000000054xxxxxxxxxxxx"},
	})
	cursors := map[string]string{
		larksyncwire.ResDocSearch:       string(searchDone),
		larksyncwire.PendingLinksCursor: queueRaw,
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("run: err=%v errors=%+v", err, res.Errors)
	}
	if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000007xxxxxxxxxxxx"); !ok || !slices.Equal(d.Signals, []string{kbwire.SignalAuthored, kbwire.SignalViewed}) {
		t.Errorf("dox000000000007xxxxxxxxxxxx = %+v (ok=%v), want signals [authored viewed]", d, ok)
	}
	if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000026xxxxxxxxxxxx"); !ok || !slices.Equal(d.Signals, []string{kbwire.SignalMentions, kbwire.SignalViewed}) {
		t.Errorf("dox000000000026xxxxxxxxxxxx = %+v (ok=%v), want signals [mentions viewed]", d, ok)
	}
	if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000054xxxxxxxxxxxx"); !ok || !slices.Equal(d.Signals, []string{kbwire.SignalMentions}) {
		t.Errorf("dox000000000054xxxxxxxxxxxx = %+v (ok=%v), want promoted with [mentions]", d, ok)
	}
	blocksAfterPromotion := f.count("/open-apis/docx/v1/documents/dox000000000054xxxxxxxxxxxx/blocks")
	if blocksAfterPromotion != 1 {
		t.Fatalf("dox000000000054xxxxxxxxxxxx blocks fetched %d times, want 1", blocksAfterPromotion)
	}

	// Re-queuing the already-promoted document at the same revision must not re-fetch or re-emit it.
	clk.advance(time.Hour)
	cursors2 := map[string]string{
		larksyncwire.ResDocSearch:       res.Cursors[larksyncwire.ResDocSearch],
		larksyncwire.PendingLinksCursor: queueRaw,
	}
	res2, err := s.Run(t.Context(), b, staticToken("tok"), cursors2, idx)
	if err != nil {
		t.Fatal(err)
	}
	if _, again := docByKey(res2.Docs, larksyncwire.KeyDoc+"dox000000000054xxxxxxxxxxxx"); again {
		t.Error("already-promoted doc was emitted again at the same revision")
	}
	if got := f.count("/open-apis/docx/v1/documents/dox000000000054xxxxxxxxxxxx/blocks"); got != blocksAfterPromotion {
		t.Errorf("already-promoted doc body re-fetched: %d -> %d", blocksAfterPromotion, got)
	}
}

// outboxRows propagates canonical kbwire.Item.Signals for documents and leaves Signals empty for meetings (minutes).
func TestOutboxRowsPropagateDocSignals(t *testing.T) {
	b := larksyncwire.Binding{Key: "primary~a1", AccountID: testAccount}
	res := larksyncwire.Result{
		Docs: []larksyncwire.Doc{
			{
				Key:      larksyncwire.KeyDoc + "dox000000000001xxxxxxxxxxxx",
				Kind:     "docs",
				ObjToken: "dox000000000001xxxxxxxxxxxx",
				ObjType:  "docx",
				Title:    "Authored And Viewed",
				Revision: 2,
				Body:     "hello",
				At:       testNow,
				Signals:  []string{kbwire.SignalViewed, kbwire.SignalAuthored, kbwire.SignalViewed},
			},
			{
				Key:      larksyncwire.KeyMinute + "obcn100000000000",
				Kind:     "meetings",
				ObjToken: "obcn100000000000",
				ObjType:  "minutes",
				Title:    "Weekly Sync",
				Revision: 1,
				Body:     "transcript",
				At:       testNow,
				Signals:  []string{kbwire.SignalViewed}, // must not leak onto meetings
			},
		},
	}
	rows, _, docs := outboxRows(b, res, testNow)
	if docs != 2 || len(rows) != 2 {
		t.Fatalf("outboxRows = %d rows (%d docs), want 2", len(rows), docs)
	}
	var docItem, meetingItem kbwire.Item
	if err := json.Unmarshal(rows[0].Payload, &docItem); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rows[1].Payload, &meetingItem); err != nil {
		t.Fatal(err)
	}
	if want := []string{kbwire.SignalAuthored, kbwire.SignalViewed}; !slices.Equal(docItem.Signals, want) {
		t.Errorf("docItem.Signals = %v, want %v", docItem.Signals, want)
	}
	if len(meetingItem.Signals) != 0 {
		t.Errorf("meetingItem.Signals = %v, want empty", meetingItem.Signals)
	}
}
