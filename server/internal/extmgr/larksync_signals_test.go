package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// End-to-end integration across extmgr -> modules/lark/larksync -> outbox -> larkSyncConnector -> kb.Engine +
// kb.Selection:
//  1. viewed=off drops pure viewed documents while keeping authored (personal Drive + owner-matched open_time),
//     mentions (links_queue), and meetings.
//  2. viewed=on with days=30 prunes old unlinked viewed documents, keeps recent viewed documents, keeps old
//     authored/mentions documents, and permanently exempts old viewed documents linked to a project.
func TestLarkSyncSignalsWithKBSelectionAndRetention(t *testing.T) {
	needsLarkModule(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	oldAt := now.AddDate(0, 0, -45)
	recentAt := now.AddDate(0, 0, -5)
	const ownerOpenID = "ou_owner"
	const otherOpenID = "ou_other"

	secs := func(tm time.Time) string { return strconv.FormatInt(tm.Unix(), 10) }
	docSearchUnit := func(tok, ownerID string, edited time.Time) map[string]any {
		return map[string]any{
			"entity_type":       "DOC",
			"title_highlighted": "<h>" + tok + "</h>",
			"result_meta": map[string]any{
				"token":       tok,
				"doc_types":   "DOCX",
				"url":         "https://tenant.feishu.cn/docx/" + tok,
				"owner_id":    ownerID,
				"update_time": secs(edited),
			},
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.Header.Get("User-Agent") == "persona-ports" {
			http.NotFound(w, r)
			return
		}
		switch {
		case r.URL.Path == "/open-apis/drive/v1/files":
			suiteAData(w, map[string]any{"files": []any{
				map[string]any{
					"token": "testtokenaaaaaaaaaaaaaaaaaa", "name": "My Old Spec", "type": "docx",
					"url": "https://tenant.feishu.cn/docx/testtokenaaaaaaaaaaaaaaaaaa", "modified_time": secs(oldAt),
				},
			}})
		case r.URL.Path == "/open-apis/wiki/v2/spaces":
			suiteAData(w, map[string]any{"items": []any{}})
		case r.URL.Path == "/open-apis/search/v2/doc_wiki/search":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			df, _ := body["doc_filter"].(map[string]any)
			if df["creator_ids"] != nil {
				suiteAData(w, map[string]any{"res_units": []any{}})
				return
			}
			rng, _ := df["open_time"].(map[string]any)
			ws := int64(rng["start"].(float64))
			we := int64(rng["end"].(float64))
			switch {
			case ws <= recentAt.Unix() && recentAt.Unix() <= we:
				suiteAData(w, map[string]any{"res_units": []any{
					docSearchUnit("doxViewedRecent", otherOpenID, recentAt),
				}})
			case ws <= oldAt.Unix() && oldAt.Unix() <= we:
				suiteAData(w, map[string]any{"res_units": []any{
					docSearchUnit("doxViewedOld", otherOpenID, oldAt),
					docSearchUnit("doxViewedProj", otherOpenID, oldAt),
					docSearchUnit("doxOwnedOld", ownerOpenID, oldAt),
				}})
			default:
				suiteAData(w, map[string]any{"res_units": []any{}})
			}
		case r.URL.Path == "/open-apis/minutes/v1/minutes/search":
			suiteAData(w, map[string]any{"items": []any{}})
		case r.URL.Path == "/open-apis/drive/v1/metas/batch_query":
			suiteAData(w, map[string]any{"metas": []any{
				map[string]any{
					"doc_token": "testtokenbbbbbbbbbbbbbbbbbb", "doc_type": "docx", "title": "Chat Linked Old",
					"owner_id": otherOpenID, "latest_modify_time": secs(oldAt),
					"url": "https://tenant.feishu.cn/docx/testtokenbbbbbbbbbbbbbbbbbb",
				},
			}})
		case strings.HasPrefix(r.URL.Path, "/open-apis/docx/v1/documents/") && strings.HasSuffix(r.URL.Path, "/blocks"):
			tok := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/open-apis/docx/v1/documents/"), "/blocks")
			suiteAData(w, map[string]any{"items": []any{
				map[string]any{"block_id": tok, "block_type": 1, "children": []string{"p"}},
				map[string]any{"block_id": "p", "parent_id": tok, "block_type": 2, "text": map[string]any{
					"elements": []any{map[string]any{"text_run": map[string]any{"content": "body " + tok}}},
				}},
			}})
		case strings.HasPrefix(r.URL.Path, "/open-apis/docx/v1/documents/"):
			tok := strings.TrimPrefix(r.URL.Path, "/open-apis/docx/v1/documents/")
			suiteAData(w, map[string]any{"document": map[string]any{"revision_id": 2, "title": "Title " + tok}})
		default:
			t.Errorf("unexpected platform call: %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	h := newTestManager(t)
	store := newLarkSyncMemStore(func() time.Time { return now })
	h.store = store
	h.cfg.Bots.Feishu = FeishuBotConfig{AppID: "cli_primary", AppSecret: "primary-secret", Domain: srv.URL}

	seal := func(plain string) string {
		s, err := h.sealKey(plain)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	const accID = "feishu:t1:" + ownerOpenID
	const key = "primary~acct_owner"
	expAt := now.Add(30 * 24 * time.Hour)
	if err := store.PutSetting(ctx, larksyncwire.SettingAccounts, []map[string]any{
		{"account_id": accID, "label": "Owner", "brand": "feishu", "tenant_key": "t1", "open_id": ownerOpenID, "name": "Owner"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, larksyncwire.SettingBindings, []map[string]any{{
		"key": key, "bot_id": larksyncwire.PrimaryBot, "account_id": accID,
		"tier": larksyncwire.TierDocs, "enabled": true,
		"access_token_enc": seal("tok-owner"), "refresh_token_enc": seal("ref-owner"),
		"token_expires_at": expAt, "authorized_at": now,
		"granted_scopes": larksyncwire.ScopesFor(larksyncwire.TierDocs),
		"health":         larksyncwire.HealthOK,
	}}); err != nil {
		t.Fatal(err)
	}
	// Seed links_queue with an old chat-linked document.
	queuePayload, _ := json.Marshal(map[string]any{
		"items": []map[string]any{{
			"token":    "testtokenbbbbbbbbbbbbbbbbbb",
			"obj_type": "docx",
			"url":      "https://tenant.feishu.cn/docx/testtokenbbbbbbbbbbbbbbbbbb",
		}},
	})
	if err := store.CommitLarkSyncRun(ctx, key, map[string]string{
		larksyncwire.PendingLinksCursor: string(queuePayload),
	}, nil, nil); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	h.botRoutes(mux)
	if code, body := doSyncReq(t, mux, http.MethodPost, "/api/v1/bots/feishu/sync/bindings/"+key+"/run", ""); code != 200 {
		t.Fatalf("start run: %d %v", code, body)
	}
	deadline := time.After(15 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		_, view := doSyncReq(t, mux, http.MethodGet, "/api/v1/bots/feishu/sync", "")
		b := view["bindings"].([]any)[0].(map[string]any)
		if running, _ := b["running"].(bool); !running {
			if health, _ := b["health"].(string); health != larksyncwire.HealthOK {
				t.Fatalf("sync finished with health=%s error=%v", health, b["error"])
			}
			break
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("sync run timed out")
		}
	}

	conn := h.larkSyncConnector()
	itemsSrc := conn.(connector.Items).ItemSource()
	items, err := itemsSrc.Items(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gotSigs := map[string][]string{}
	for _, it := range items {
		gotSigs[it.ID] = it.Signals
	}
	for id, want := range map[string][]string{
		"testtokenaaaaaaaaaaaaaaaaaa": {kbwire.SignalAuthored},
		"doxOwnedOld":                 {kbwire.SignalAuthored, kbwire.SignalViewed},
		"testtokenbbbbbbbbbbbbbbbbbb": {kbwire.SignalMentions},
		"doxViewedRecent":             {kbwire.SignalViewed},
		"doxViewedOld":                {kbwire.SignalViewed},
		"doxViewedProj":               {kbwire.SignalViewed},
	} {
		if !slices.Equal(gotSigs[id], want) {
			t.Errorf("connector item %s signals = %v, want %v", id, gotSigs[id], want)
		}
	}

	// Case 1: viewed=off keeps authored (including owner-matched open_time) and mentions, and skips pure viewed docs.
	selOff := kb.Defaults()
	selOff.Docs.Rules[kbwire.SignalViewed] = kb.DocRule{On: false}
	stOff, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engOff := &kb.Engine{Store: stOff, TextDays: 365, Selection: func() *kb.Selection { return &selOff }}
	if err := engOff.CollectItems(ctx, itemsSrc, larksyncwire.ConnectorID); err != nil {
		t.Fatal(err)
	}
	for id, wantStored := range map[string]bool{
		"testtokenaaaaaaaaaaaaaaaaaa": true,
		"doxOwnedOld":                 true,
		"testtokenbbbbbbbbbbbbbbbbbb": true,
		"doxViewedRecent":             false,
		"doxViewedOld":                false,
		"doxViewedProj":               false,
	} {
		if _, ok := stOff.Item(kb.KindDoc, id); ok != wantStored {
			t.Errorf("viewed=off: doc %s stored=%v, want %v", id, ok, wantStored)
		}
	}

	// Case 2: viewed=on with days=30 prunes old unlinked viewed docs, keeps recent viewed docs, keeps old
	// authored/mentions docs, and permanently exempts old viewed docs linked to a project.
	stRet, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	selAll := kb.Defaults()
	engRet := &kb.Engine{Store: stRet, TextDays: 365, Selection: func() *kb.Selection { return &selAll }}
	if err := engRet.CollectItems(ctx, itemsSrc, larksyncwire.ConnectorID); err != nil {
		t.Fatal(err)
	}
	if err := stRet.PutProject(&kb.Project{
		Slug:  "launch",
		Name:  "Launch",
		Items: []string{kb.KindDoc + "/doxViewedProj"},
	}); err != nil {
		t.Fatal(err)
	}

	days30 := 30
	sel30 := kb.Defaults()
	sel30.Docs.Rules[kbwire.SignalViewed] = kb.DocRule{On: true, Days: &days30}
	engRet.Selection = func() *kb.Selection { return &sel30 }

	if pruned := engRet.Prune(now); pruned != 1 {
		t.Fatalf("pruned %d docs, want 1 (only unlinked doxViewedOld)", pruned)
	}
	for id, wantKept := range map[string]bool{
		"testtokenaaaaaaaaaaaaaaaaaa": true,
		"doxOwnedOld":                 true,
		"testtokenbbbbbbbbbbbbbbbbbb": true,
		"doxViewedRecent":             true,
		"doxViewedProj":               true, // permanently exempt via project link
		"doxViewedOld":                false,
	} {
		if _, ok := stRet.Item(kb.KindDoc, id); ok != wantKept {
			t.Errorf("viewed=30d after prune: doc %s kept=%v, want %v", id, ok, wantKept)
		}
	}

	// Subsequent collection under viewed=30d does not re-write the expired unlinked viewed doc.
	if err := engRet.CollectItems(ctx, itemsSrc, larksyncwire.ConnectorID); err != nil {
		t.Fatal(err)
	}
	if _, ok := stRet.Item(kb.KindDoc, "doxViewedOld"); ok {
		t.Error("expired unlinked viewed doc was re-written on subsequent CollectItems")
	}
}
