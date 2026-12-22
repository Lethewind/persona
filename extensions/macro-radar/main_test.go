package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func fixedClock() time.Time {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	return time.Date(2026, 12, 2, 15, 0, 0, 0, loc)
}

func newTestApp(t *testing.T) *app {
	t.Helper()
	a := newApp()
	a.disableAuto = true
	a.now = fixedClock
	return a
}

func TestConformanceAndConnectors(t *testing.T) {
	a := newTestApp(t)
	exttest.Check(t, manifest, exttest.Serve(t, programWithApp(a)))

	a2 := newTestApp(t)
	h := exttest.CheckConnectors(t, manifest, exttest.Serve(t, programWithApp(a2)))

	var st wire.ConnectorStatus
	if err := h.Call("connector.status", wire.ConnectorParams{Contribution: connectorID}, &st); err != nil {
		t.Fatalf("connector.status: %v", err)
	}
	if st.State != wire.ConnectorStateOk {
		t.Fatalf("want ok status, got %+v", st)
	}

	var tools wire.ConnectorTools
	if err := h.Call("connector.tools.list", wire.ConnectorParams{Contribution: connectorID}, &tools); err != nil {
		t.Fatalf("tools.list: %v", err)
	}
	if len(tools.Tools) != 5 {
		t.Fatalf("want 5 tools, got %d", len(tools.Tools))
	}
	for _, tl := range tools.Tools {
		if !strings.HasPrefix(tl.Name, connectorID+"_") {
			t.Fatalf("tool name %q must start with %s_", tl.Name, connectorID)
		}
	}

	var trendRes wire.ConnectorCallResult
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{
		Contribution: connectorID,
		Name:         connectorID + "_impact_trend",
		Args:         json.RawMessage(`{"month":"2026-12"}`),
	}, &trendRes); err != nil {
		t.Fatalf("tools.call impact_trend: %v", err)
	}
	if !strings.Contains(trendRes.Text, "美股累计") || !strings.Contains(trendRes.Text, "美债累计") {
		t.Fatalf("expected equity/bond summary in impact_trend output, got:\n%s", trendRes.Text)
	}

	var res wire.ConnectorCallResult
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{
		Contribution: connectorID,
		Name:         connectorID + "_upcoming",
		Args:         json.RawMessage(`{"days":30,"watch_only":true}`),
	}, &res); err != nil {
		t.Fatalf("tools.call upcoming: %v", err)
	}
	if !strings.Contains(res.Text, "LPR") || !strings.Contains(res.Text, "PMI") {
		t.Fatalf("expected seeded recurring macro schedule in upcoming output, got:\n%s", res.Text)
	}

	var collect wire.ConnectorCollectResult
	if err := h.Call("connector.inbox.collect", wire.ConnectorParams{Contribution: connectorID}, &collect); err != nil {
		t.Fatalf("inbox.collect: %v", err)
	}
	for _, th := range collect.Things {
		if th.Thread == "" || th.Kind == "" {
			t.Fatalf("invalid inbox thing: %+v", th)
		}
	}

	var settled wire.ConnectorSettled
	if err := h.Call("connector.inbox.settle", wire.ConnectorSettleParams{
		Contribution: connectorID,
		Threads:      []string{"macro_pre_nonexistent_id"},
	}, &settled); err != nil {
		t.Fatalf("inbox.settle: %v", err)
	}
	if settled.Settled["macro_pre_nonexistent_id"] == "" {
		t.Fatalf("expected missing event thread to settle, got %+v", settled)
	}

	imp4 := 4
	pinned := true
	if _, err := a2.getStore().UpsertEvent(CustomEventInput{
		Title:      "美国非农就业数据",
		Date:       "2026-12-08",
		Region:     "US",
		Kind:       kindData,
		Importance: &imp4,
		Themes:     []string{"美债与利率", "黄金与贵金属"},
		Pinned:     &pinned,
	}); err != nil {
		t.Fatalf("seed routine fact event: %v", err)
	}

	var rf wire.RoutineFactsResult
	if err := h.Call("routine_facts.collect", wire.RoutineFactsParams{
		Contribution: routineFactsID,
		Date:         "2026-12-06",
		Language:     "zh-Hans",
	}, &rf); err != nil {
		t.Fatalf("routine_facts.collect: %v", err)
	}
	if len(rf.Facts) == 0 || len(rf.Facts) > 4 {
		t.Fatalf("unexpected routine facts count %d: %+v", len(rf.Facts), rf.Facts)
	}
	if len(rf.Sections) == 0 || len(rf.Sections) > 2 {
		t.Fatalf("unexpected routine sections count %d", len(rf.Sections))
	}
	rawRF, _ := json.Marshal(rf)
	if err := wire.ValidateJSON("RoutineFactsResult", rawRF); err != nil {
		t.Fatalf("routine facts schema validation failed: %v", err)
	}
}

func TestFetcherAndMergePreservesUserEdits(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")

	fomcTS := time.Date(2026, 12, 10, 3, 0, 0, 0, loc).Unix()
	pmiTS := time.Date(2026, 12, 1, 9, 45, 0, 0, loc).Unix()
	euDupTS := time.Date(2026, 12, 1, 18, 0, 0, 0, loc).Unix()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/wscn"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 20000,
				"data": map[string]any{
					"items": []map[string]any{
						{
							"id": 101, "public_date": fomcTS, "country": "美国", "country_id": "US",
							"title": "FOMC利率决策(上限)", "unit": "%", "importance": 3,
							"calendar_key": "us-fomc-upper", "actual": "", "forecast": "4.25", "previous": "4.0",
							"calendar_type": "FD", "uri": "https://wallstreetcn.com/calendar/us-fomc",
						},
						{
							"id": 102, "public_date": pmiTS, "country": "中国", "country_id": "CH",
							"title": "11月制造业PMI", "unit": "", "importance": 3,
							"calendar_key": "cn-pmi-nov", "actual": "51.6", "forecast": "51.0", "previous": "52.0",
							"calendar_type": "FD",
						},
						// Duplicate pair from WSCN should be deduplicated
						{
							"id": 103, "public_date": euDupTS, "country": "欧元区", "country_id": "TE",
							"title": "11月调和CPI同比初值", "unit": "%", "importance": 3,
							"calendar_key": "eu-cpi-1", "actual": "3.7", "forecast": "3.8", "previous": "4.0",
							"calendar_type": "FD",
						},
						{
							"id": 104, "public_date": euDupTS, "country": "欧元区", "country_id": "TE",
							"title": "11月调和CPI同比初值", "unit": "%", "importance": 3,
							"calendar_key": "eu-cpi-2", "actual": "3.7", "forecast": "3.8", "previous": "4.0",
							"calendar_type": "FD",
						},
						// Unwatched region should be filtered out
						{
							"id": 105, "public_date": pmiTS, "country": "澳大利亚", "country_id": "AU",
							"title": "澳洲联储利率决议", "importance": 3, "calendar_key": "au-rba", "calendar_type": "FD",
						},
					},
				},
			})
		case r.URL.Path == "/ff":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"title": "Non-Farm Employment Change", "country": "USD",
					"date": "2026-12-04T08:30:00-05:00", "impact": "High", "forecast": "86K", "previous": "165K",
				},
			})
		case r.URL.Path == "/fed.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Minutes of the Board's discount rate meetings</title>
    <link>https://www.federalreserve.gov/newsevents/pressreleases/monetary20261201a.htm</link>
    <guid>https://www.federalreserve.gov/newsevents/pressreleases/monetary20261201a.htm</guid>
    <description>Official monetary policy release.</description>
    <pubDate>Tue, 01 Dec 2026 19:00:00 GMT</pubDate>
  </item>
</channel></rss>`))
		case strings.HasPrefix(r.URL.Path, "/yahoo/"):
			t1 := time.Date(2026, 11, 28, 16, 0, 0, 0, time.UTC).Unix()
			t2 := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC).Unix()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"chart": map[string]any{
					"result": []map[string]any{{
						"timestamp": []int64{t1, t2},
						"indicators": map[string]any{
							"quote": []map[string]any{{"close": []float64{100.0, 98.5}}},
						},
					}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := newTestApp(t)
	a.fetcher = &Fetcher{
		Client:         srv.Client(),
		WSCNBaseURL:    srv.URL + "/wscn",
		FaireconomyURL: srv.URL + "/ff",
		FedRSSURL:      srv.URL + "/fed.xml",
		YahooBaseURL:   srv.URL + "/yahoo",
		UserAgent:      "test-agent",
	}
	dir := t.TempDir()
	if err := a.setup(dir, loc, defaultConfig(), nil); err != nil {
		t.Fatalf("setup: %v", err)
	}

	added, updated, stats := a.syncNow(context.Background())
	if added < 4 || updated != 0 {
		t.Fatalf("expected >=4 added and 0 updated, got added=%d updated=%d stats=%+v", added, updated, stats)
	}
	if stats[sourceWSCN].ItemCount != 3 { // 101, 102, deduplicated 103 (104 deduped, 105 filtered)
		t.Fatalf("expected 3 deduplicated WSCN items, got %+v", stats[sourceWSCN])
	}
	if stats[sourceFedRSS].ItemCount != 1 {
		t.Fatalf("expected 1 Fed RSS item, got %+v", stats[sourceFedRSS])
	}
	if stats[sourceYahooMarkets].ItemCount != 6 {
		t.Fatalf("expected 6 benchmark market series (incl. Gold), got %+v", stats[sourceYahooMarkets])
	}
	snap := a.getStore().Snapshot()
	if len(snap.Markets) != 6 {
		t.Fatalf("expected 6 cached market series, got %d", len(snap.Markets))
	}
	overlay := buildMarketOverlay(snap.Markets, snap.Events, fixedClock(), loc, 35)
	if len(overlay) < 2 {
		t.Fatalf("expected >=2 aligned overlay points, got %d", len(overlay))
	}

	// Verify auto-tagging matched FOMC to 美债与利率 and 黄金与贵金属
	fomc, ok := a.getStore().GetEvent("wscn_us_fomc_upper")
	if !ok {
		t.Fatalf("missing synced wscn_us_fomc_upper")
	}
	if !strings.Contains(strings.Join(fomc.Themes, ","), "美债与利率") {
		t.Fatalf("expected FOMC tagged with 美债与利率, got %+v", fomc.Themes)
	}

	// User adds a custom note and pins the synced event; resync must preserve both.
	note := "重点观察 2027 点阵图是否见顶"
	pinned := true
	if _, err := a.getStore().UpsertEvent(CustomEventInput{
		ID:     "wscn_us_fomc_upper",
		Note:   &note,
		Pinned: &pinned,
	}); err != nil {
		t.Fatalf("upsert note/pin: %v", err)
	}
	if _, _, _ = a.syncNow(context.Background()); true {
		after, _ := a.getStore().GetEvent("wscn_us_fomc_upper")
		if !after.Pinned || after.Note != note {
			t.Fatalf("resync overwrote user edits: %+v", after)
		}
	}

	// Verify inbox picks up the released PMI and Fed RSS and upcoming NFP (Dec 4, T-2).
	inbox, err := a.connInboxCollect(context.Background(), wire.ConnectorParams{Contribution: connectorID})
	if err != nil {
		t.Fatalf("inbox collect: %v", err)
	}
	hasPre, hasRel := false, false
	for _, th := range inbox.Things {
		if th.Kind == "macro_reminder" {
			hasPre = true
		}
		if th.Kind == "macro_release" {
			hasRel = true
		}
	}
	if !hasPre || !hasRel {
		t.Fatalf("expected both pre-event reminder and release in inbox, got %+v", inbox.Things)
	}
}

func TestStoreCorruptRefusesOverwriteAndRecurringShift(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	dir := t.TempDir()
	corruptPath := filepath.Join(dir, dataFileName)
	if err := os.WriteFile(corruptPath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(dir, loc, fixedClock); err == nil {
		t.Fatalf("expected openStore to fail on corrupt file")
	}
	raw, _ := os.ReadFile(corruptPath)
	if string(raw) != "{corrupt json" {
		t.Fatalf("corrupt file was modified!")
	}

	// Verify 2026-12-20 is Sunday -> LPR shifts to Monday 2026-12-21
	dir2 := t.TempDir()
	st, err := openStore(dir2, loc, fixedClock)
	if err != nil {
		t.Fatalf("openStore fresh: %v", err)
	}
	ev, ok := st.GetEvent("recur_cn_monthly_lpr_202612")
	if !ok {
		t.Fatalf("missing materialized recurring LPR event")
	}
	if ev.Date != "2026-12-21" {
		t.Fatalf("expected Sunday 2026-12-20 LPR shifted to Monday 2026-12-21, got %s", ev.Date)
	}
}

func TestHTTPServerAuthAndRoutes(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	a := newTestApp(t)
	if err := a.setup(t.TempDir(), loc, defaultConfig(), nil); err != nil {
		t.Fatalf("setup: %v", err)
	}
	h := a.httpHandler()

	// Unauthorized request rejected
	req := httptest.NewRequest(http.MethodGet, "/summary", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without token, got %d", rec.Code)
	}

	// Authorized GET /summary
	req = httptest.NewRequest(http.MethodGet, "/summary", nil)
	req.Header.Set("Authorization", "Bearer "+a.token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("GET /summary failed: %d %s", rec.Code, rec.Body.String())
	}

	// Strict JSON rejects unknown field
	req = httptest.NewRequest(http.MethodPost, "/events", bytes.NewBufferString(`{"title":"test","date":"2026-12-20","bad_field":1}`))
	req.Header.Set("Authorization", "Bearer "+a.token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("want 400 for unknown field, got %d %s", rec.Code, rec.Body.String())
	}

	// Valid POST /events creates event, then POST /events/<id>/archive archives it
	req = httptest.NewRequest(http.MethodPost, "/events", bytes.NewBufferString(`{"title":"美联储季度点阵图窗口","date":"2027-03-18","region":"US","kind":"policy","importance":4,"themes":["美债与利率"],"pinned":true}`))
	req.Header.Set("Authorization", "Bearer "+a.token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /events failed: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		OK    bool  `json:"ok"`
		Event Event `json:"event"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || !created.OK || created.Event.ID == "" {
		t.Fatalf("bad create response: %s", rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/events/"+created.Event.ID+"/archive", bytes.NewBufferString(`{}`))
	req.Header.Set("Authorization", "Bearer "+a.token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /archive failed: %d %s", rec.Code, rec.Body.String())
	}
	ev, _ := a.getStore().GetEvent(created.Event.ID)
	if !ev.Archived {
		t.Fatalf("expected archived=true")
	}
}

func TestUIActionsAndViewsValidate(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	a := newTestApp(t)
	if err := a.setup(t.TempDir(), loc, defaultConfig(), nil); err != nil {
		t.Fatalf("setup: %v", err)
	}
	// Populate mock benchmark markets so every overlay chart mode renders and gets schema-checked!
	mockMarkets := map[string]MarketSeries{}
	for _, spec := range defaultBenchmarks {
		mockMarkets[spec.Key] = MarketSeries{
			Key: spec.Key, Symbol: spec.Symbol, Name: spec.Name, Unit: spec.Unit,
			Latest: 100.0, ChangePct: -1.2,
			Points: []MarketPoint{
				{Date: "2026-11-28", Close: 101.2},
				{Date: "2026-12-01", Close: 100.5},
				{Date: "2026-12-02", Close: 100.0},
			},
		}
	}
	if _, _, err := a.getStore().MergeSynced(nil, mockMarkets, nil); err != nil {
		t.Fatalf("seed mock markets: %v", err)
	}

	// Test calendar month view (all 5 real-axis arrow charts), trend gallery tab, selected day, detail & edit subpages validate cleanly under CheckView.
	for _, ps := range []pageState{
		{},
		{Tab: "calendar", Month: "2026-12", ChartMode: marketUS10Y},
		{Tab: "calendar", Month: "2026-12", ChartMode: marketUSEquity},
		{Tab: "calendar", Month: "2026-12", ChartMode: marketGold},
		{Tab: "calendar", Month: "2026-12", ChartMode: marketHKEquity},
		{Tab: "calendar", Month: "2026-12", ChartMode: marketAShare},
		{Tab: "calendar", Month: "2026-12", SelectedDay: "2026-12-10"},
		{Tab: "trend", Month: "2026-12"},
		{Tab: "watch", Region: "HK"},
		{Tab: "custom"},
		{Tab: "releases"},
		{Page: "detail", ID: "recur_cn_monthly_lpr_202612"},
		{Page: "edit"},
		{Page: "edit", ID: "recur_cn_monthly_lpr_202612"},
	} {
		for _, ver := range []int{10, 6, 3, 2} {
			v, err := a.renderHome(context.Background(), &ext.UIRequest{
				UIParams: wire.UIParams{
					Contribution: uiNavID,
					State:        ext.EncodeState(ps),
					UIVersion:    ver,
				},
			})
			if err != nil {
				t.Fatalf("render %+v (v%d): %v", ps, ver, err)
			}
			raw, _ := json.Marshal(v)
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("CheckView failed for %+v (v%d): %v", ps, ver, err)
			}
		}
	}

	// Test month navigation (next -> 2027-01, select_day, clear_day).
	navReq := &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: uiNavID,
			Action:       "month_nav",
			State:        ext.EncodeState(pageState{Month: "2026-12"}),
			Values:       map[string]string{"month_nav": "next"},
		},
	}
	if _, err := a.homeAction(context.Background(), navReq); err != nil {
		t.Fatalf("month_nav next: %v", err)
	}
	var nextPS pageState
	_ = navReq.DecodeState(&nextPS)
	if nextPS.Month != "2027-01" {
		t.Fatalf("want month 2027-01, got %q", nextPS.Month)
	}

	selReq := &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: uiNavID,
			Action:       "select_day:2026-12-10",
			State:        ext.EncodeState(pageState{Month: "2026-12"}),
		},
	}
	if _, err := a.homeAction(context.Background(), selReq); err != nil {
		t.Fatalf("select_day: %v", err)
	}
	var selPS pageState
	_ = selReq.DecodeState(&selPS)
	if selPS.SelectedDay != "2026-12-10" {
		t.Fatalf("want selected_day 2026-12-10, got %q", selPS.SelectedDay)
	}

	// Test saving a custom event via UI action.
	res, err := a.homeAction(context.Background(), &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: uiNavID,
			Action:       "save_event",
			State:        ext.EncodeState(pageState{Page: "edit"}),
			Values: map[string]string{
				"title":      "美联储一月议息会议",
				"date":       "2027-01-28",
				"region":     "US",
				"kind":       kindPolicy,
				"importance": "4",
				"themes":     "美债与利率",
				"note":       "观察利率决议与政策声明措辞变化",
				"pinned":     "true",
			},
		},
	})
	if err != nil || res == nil || !res.Pop {
		t.Fatalf("save_event action failed: res=%+v err=%v", res, err)
	}

	// Verify ui.image renders valid 1280x720 PNGs for all 5 markets (current rolling month + past month review) and passes hub CheckImage.
	for _, mk := range []string{marketUS10Y, marketUSEquity, marketGold, marketHKEquity, marketAShare} {
		for _, mo := range []string{"2026-12", "2026-11"} {
			ref := chartImageRef(mk, mo, "", "2026-12-02")
			if got := parseChartMonthFromRef(ref); got != mo {
				t.Fatalf("parseChartMonthFromRef(%s) = %q, want %q", ref, got, mo)
			}
			img, err := a.serveChartImage(context.Background(), &ext.ImageRequest{
				UIImageParams: wire.UIImageParams{
					Contribution: uiNavID,
					Ref:          ref,
					Width:        1280,
				},
			})
			if err != nil {
				t.Fatalf("serveChartImage(%s, %s): %v", mk, mo, err)
			}
			checked, err := wire.CheckImage(img)
			if err != nil {
				t.Fatalf("CheckImage(%s, %s): %v", mk, mo, err)
			}
			if checked.Mime != "image/png" || checked.Width != 1280 || checked.Height != 720 {
				t.Fatalf("unexpected chart image dimensions for %s/%s: %+v", mk, mo, checked)
			}
		}
	}
}

func TestImpactScoringAndTrend(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	events := []Event{
		{
			ID: "e1", Title: "11月ISM制造业指数", Region: "US", Date: "2026-12-01",
			Importance: 3, Actual: "55.4", Forecast: "55.0", Previous: "55.5",
		},
		{
			ID: "e2", Title: "11月非农就业人口变动(万人)", Region: "US", Date: "2026-12-04",
			Importance: 4, Forecast: "8.6", Previous: "16.5",
		},
		{
			ID: "e3", Title: "FOMC利率决策(上限)", Region: "US", Date: "2026-12-10",
			Importance: 4, Forecast: "4.25", Previous: "4.00", Unit: "%",
		},
		{
			ID: "e4", Title: "12月11日：美国政府拨款到期日", Region: "US", Date: "2026-12-11",
			Importance: 4,
		},
		{
			ID: "e5", Title: "中央经济工作会议窗口", Region: "CN", Date: "2026-12-12",
			Importance: 4,
		},
		{
			ID: "e6", Title: "中国出口退税政策调整窗口", Region: "CN", Date: "2027-01-01",
			Importance: 4,
		},
	}

	ism := assessEventImpact(events[0])
	if ism.USEquity <= 0 || ism.USBond >= 0 {
		t.Fatalf("ISM beat should be equity+ / bond-, got %+v", ism)
	}
	nfp := assessEventImpact(events[1])
	if nfp.USBond <= 0 || nfp.USEquity <= 0 || nfp.HKEquity <= 0 {
		t.Fatalf("Moderate NFP cooling should be bond+ / equity+ / hk+, got %+v", nfp)
	}
	fomc := assessEventImpact(events[2])
	if fomc.USEquity >= 0 || fomc.USBond >= 0 || fomc.Gold >= 0 || fomc.HKEquity >= 0 || fomc.AShare >= 0 {
		t.Fatalf("FOMC hike should be negative across all 5 markets, got %+v", fomc)
	}
	// US fiscal shutdown risk hurts equities/bonds but boosts Gold as a safe haven!
	shutdown := assessEventImpact(events[3])
	if shutdown.USEquity >= 0 || shutdown.USBond >= 0 || shutdown.Gold <= 0 {
		t.Fatalf("US shutdown risk should hurt equity/bond and boost Gold, got %+v", shutdown)
	}
	cewc := assessEventImpact(events[4])
	if cewc.HKEquity <= 0 || cewc.AShare <= 0 {
		t.Fatalf("CEWC should be bullish for HK & A-shares, got %+v", cewc)
	}
	rebate := assessEventImpact(events[5])
	if rebate.AShare >= 0 || rebate.HKEquity >= 0 {
		t.Fatalf("Battery rebate cancellation should be bearish for A-shares & HK, got %+v", rebate)
	}

	tr := buildImpactTrend(events, loc)
	if len(tr.Points) != 6 {
		t.Fatalf("expected 6 daily points, got %d", len(tr.Points))
	}
	last := tr.Points[len(tr.Points)-1]
	if last.CumUSEquity != tr.TotalUSEquity || last.CumUSBond != tr.TotalUSBond || last.CumGold != tr.TotalGold || last.CumHKEquity != tr.TotalHKEquity || last.CumAShare != tr.TotalAShare {
		t.Fatalf("cumulative mismatch: last=%+v total=(%.1f, %.1f, %.1f, %.1f, %.1f)",
			last, tr.TotalUSEquity, tr.TotalUSBond, tr.TotalGold, tr.TotalHKEquity, tr.TotalAShare)
	}
}
