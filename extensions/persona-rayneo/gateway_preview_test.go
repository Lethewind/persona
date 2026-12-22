package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const previewOwnerID = wire.ViewerDeviceID("dev_0123456789ab")

func previewReq(action string, viewer wire.ViewerDeviceID, tz string, ui int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "rayneo", Placement: "extension_page", Action: action,
		ViewerDeviceID: viewer, UIVersion: ui, TZ: tz,
	}}
}

func previewWindowPage(from, to time.Time, next string, items ...json.RawMessage) transport.Page {
	if items == nil {
		items = []json.RawMessage{}
	}
	p := transport.Page{Items: items, Window: encode(map[string]int64{"start_ms": from.UnixMilli(), "end_ms": to.UnixMilli()})}
	if next != "" {
		p.NextCursor = &next
	}
	return p
}

func previewTestItem(rec, clip, text string, start, end int64) json.RawMessage {
	return encode(map[string]any{
		"type": "lifelog", "record_id": rec, "clip_id": clip,
		"content": text, "start_ms": start, "end_ms": end,
	})
}

func previewTestSetup(t *testing.T, now time.Time, since time.Time) (*importer, *gatewayHub) {
	t.Helper()
	s, h, _ := gateSetup(t)
	s.portal.since = since.UnixMilli()
	s.cfg.GatewaySince = since.Format(time.RFC3339)
	s.portal.noProxy = false
	s.portal.raw = nil
	s.uiPoint = previewMinUI
	s.previewNow = func() time.Time { return now }
	return s, h
}

func installPreviewPages(t *testing.T, s *importer, pages ...transport.Page) *int {
	t.Helper()
	calls := 0
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("preview call lacks a deadline")
		}
		if limit != previewLimit {
			t.Fatalf("preview limit %d", limit)
		}
		if calls >= len(pages) {
			t.Fatal("unexpected extra preview page")
		}
		if (calls == 0 && cursor != nil) || (calls > 0 && (cursor == nil || pages[calls-1].NextCursor == nil || *cursor != *pages[calls-1].NextCursor)) {
			t.Fatal("invalid preview cursor")
		}
		calls++
		return pages[calls-1], nil
	}
	return &calls
}

func viewText(v *wire.View) string {
	if v == nil {
		return ""
	}
	var b strings.Builder
	for _, sec := range v.Sections {
		b.WriteString(sec.Title)
		b.WriteByte('\n')
		for _, it := range sec.Items {
			b.WriteString(it.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func viewHasAction(v *wire.View, id string) bool {
	if v == nil {
		return false
	}
	for _, sec := range v.Sections {
		for _, it := range sec.Items {
			if it.Action != nil && it.Action.ID == id {
				return true
			}
		}
	}
	return false
}

func actionByID(v *wire.View, id string) *wire.Action {
	if v == nil {
		return nil
	}
	for _, sec := range v.Sections {
		for _, it := range sec.Items {
			if it.Action != nil && it.Action.ID == id {
				return it.Action
			}
		}
	}
	return nil
}

func sectionText(v *wire.View, contains string) string {
	if v == nil {
		return ""
	}
	var b strings.Builder
	for _, sec := range v.Sections {
		var one strings.Builder
		one.WriteString(sec.Title)
		one.WriteByte('\n')
		for _, it := range sec.Items {
			one.WriteString(it.Text)
			one.WriteByte('\n')
		}
		if strings.Contains(one.String(), contains) {
			b.WriteString(one.String())
		}
	}
	return b.String()
}

func TestGatewayReuseManifestAndCredentialReuse(t *testing.T) {
	var m map[string]any
	if err := json.Unmarshal(program().Manifest, &m); err != nil {
		t.Fatal(err)
	}
	secrets, _ := m["secrets"].([]any)
	if len(secrets) != 1 {
		t.Fatal("expected exactly one secret")
	}
	sec, _ := secrets[0].(map[string]any)
	if sec["name"] != "gateway_token" || sec["required"] != false {
		t.Fatal("secret boundary changed")
	}
	perms, _ := m["permissions"].(map[string]any)
	network, _ := perms["network"].([]any)
	if !reflect.DeepEqual(network, []any{gatewayHost}) {
		t.Fatalf("network grant changed: %v", network)
	}
	hub, _ := perms["hub"].([]any)
	if !reflect.DeepEqual(hub, []any{"device.relay:wearable", "kb.write", "models"}) {
		t.Fatalf("hub grants changed: %v", hub)
	}
	cfg, _ := m["configuration"].(map[string]any)
	props, _ := cfg["properties"].(map[string]any)
	if len(props) != 16 {
		t.Fatalf("configuration count changed: %d", len(props))
	}
	for _, key := range []string{"gateway_since", "gateway_enabled", "gateway_periodic", "gateway_inbox", "gateway_context_inbox", "gateway_tag_setup", "gateway_tag_release", "gateway_tagged_inbox", "push_enabled", "voice_enabled", "voice_model", "import_enabled", "summarize_enabled", "triage_rules", "review_enabled", "periodic_enabled"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("missing configuration %s", key)
		}
	}
	contrib, _ := m["contributes"].(map[string]any)
	sched, _ := contrib["schedules"].([]any)
	if len(sched) != 2 {
		t.Fatal("schedule boundary changed")
	}
	ui, _ := contrib["ui"].([]any)
	if len(ui) != 2 {
		t.Fatal("ui boundary changed")
	}

	fixed := time.Date(2026, 12, 15, 12, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	since := fixed.Add(-4 * time.Hour)
	var s importer
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    encode(config{Gateway: true, GatewaySince: since.Format(time.RFC3339)}),
		Hub:       wire.HubInfo{ExtensionPoints: map[string]int{"ui": previewMinUI}},
		Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
		Granted:   wire.Permissions{Network: []string{gatewayHost}, Hub: []string{"device.relay:wearable", "kb.write", "models"}},
		Secrets:   map[string]string{"gateway_token": "synthetic-placeholder"},
		Active:    map[string][]string{"ui": {"rayneo", "journal"}, "schedules": {"sync"}},
	}}
	if _, err := s.initialize(t.Context(), in, nil); err != nil {
		t.Fatal(err)
	}
	if s.uiPoint != previewMinUI || s.portal.raw == nil || s.portal.client == nil {
		t.Fatal("one token init did not prepare both reuse paths")
	}
	_, h := fixture(t)
	s.host = h
	s.portal.noProxy = false
	s.previewNow = func() time.Time { return fixed }
	rawCalls := 0
	page := previewWindowPage(fixed.Add(-24*time.Hour), fixed.Add(24*time.Hour), "",
		previewTestItem("REC_REUSE", "CLIP_REUSE", "复用的合成原话。", fixed.Add(-time.Minute).UnixMilli(), fixed.Add(-time.Minute).Add(5*time.Second).UnixMilli()))
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		if _, ok := ctx.Deadline(); !ok || limit != previewLimit || cursor != nil {
			t.Fatal("bad preview call")
		}
		rawCalls++
		return page, nil
	}
	syncCalls := 0
	s.portal.client = func(ctx context.Context, n int, cursor *string) (transport.Page, *ext.Error) {
		if _, ok := ctx.Deadline(); !ok || n != 1 || cursor != nil {
			t.Fatal("bad check call")
		}
		syncCalls++
		return previewWindowPage(fixed.Add(-24*time.Hour), fixed.Add(24*time.Hour), ""), nil
	}
	req := previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI)
	for i := 0; i < 2; i++ {
		res, err := s.action(t.Context(), req)
		if err != nil || res == nil || res.View == nil || !res.View.NoCache || rawCalls != i+1 {
			t.Fatalf("preview reuse failed: %v", err)
		}
		if len(req.Values) != 0 {
			t.Fatal("preview required unexpected input")
		}
	}
	check := previewReq("gateway_check", "", "Asia/Shanghai", previewMinUI)
	if res, err := s.action(t.Context(), check); err != nil || res == nil || res.Toast == "" || syncCalls != 1 {
		t.Fatalf("sync reuse failed: %v %+v", err, res)
	}
	if rawCalls != 2 || syncCalls != 1 {
		t.Fatal("unexpected extra source calls")
	}
	// Missing network grant or missing token still disables both paths.
	in.Granted.Network = nil
	s.setupGateway(in)
	if s.portal.raw != nil || s.portal.client != nil {
		t.Fatal("reuse client without network grant")
	}
	in.Granted.Network = []string{gatewayHost}
	in.Secrets = nil
	s.setupGateway(in)
	if s.portal.raw != nil || s.portal.client != nil {
		t.Fatal("reuse client without encrypted secret")
	}
}

func TestGatewayPreviewHostAuthorizationAndCacheGate(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	s, _ := previewTestSetup(t, now, now.Add(-4*time.Hour))
	page := previewWindowPage(now.Add(-24*time.Hour), now.Add(24*time.Hour), "",
		previewTestItem("REC_GATE", "CLIP_GATE", "权限页面合成原话。", now.Add(-time.Minute).UnixMilli(), now.Add(-time.Minute).Add(time.Second).UnixMilli()))
	calls := 0
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		calls++
		return page, nil
	}
	for _, tc := range []struct {
		name   string
		viewer wire.ViewerDeviceID
		ui     int
	}{
		{"missing-device", "", previewMinUI},
		{"paired-or-extension", "ext_0123456789ab", previewMinUI},
		{"short-device", "dev_abc", previewMinUI},
		{"uppercase-device", "dev_0123456789AB", previewMinUI},
		{"device-role-marker", "phone_0123456789ab", previewMinUI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := previewReq("gateway_preview", tc.viewer, "Asia/Shanghai", tc.ui)
			_, err := s.action(t.Context(), req)
			xe, ok := err.(*ext.Error)
			if !ok || xe.Code != "permission_denied" || calls != 0 {
				t.Fatalf("expected permission denial without source call: %v calls=%d", err, calls)
			}
		})
	}
	req := previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI)
	s.uiPoint = previewMinUI - 1
	if _, err := s.action(t.Context(), req); err == nil || calls != 0 {
		t.Fatalf("old hub ui point allowed preview: %v calls=%d", err, calls)
	}
	s.uiPoint = previewMinUI
	req.UIVersion = previewMinUI - 1
	if _, err := s.action(t.Context(), req); err == nil || calls != 0 {
		t.Fatalf("old client ui version allowed preview: %v calls=%d", err, calls)
	}
	req.UIVersion = previewMinUI
	req.Values = map[string]string{"unexpected": "1"}
	if _, err := s.action(t.Context(), req); err == nil || calls != 0 {
		t.Fatalf("values action allowed: %v", err)
	}
	req.Values = nil
	req.Contribution = "journal"
	if _, err := s.action(t.Context(), req); err == nil || calls != 0 {
		t.Fatalf("wrong contribution allowed: %v", err)
	}
	req.Contribution = "rayneo"
	// Rendering exposes the owner-only action but never reads the source.
	renderReq := previewReq("", previewOwnerID, "Asia/Shanghai", previewMinUI)
	v, err := s.render(t.Context(), renderReq)
	if err != nil || wire.CheckView(v) != nil || !viewHasAction(v, "gateway_preview") || !viewHasAction(v, "gateway_preflight") || calls != 0 {
		t.Fatalf("owner render missing preview controls: %v calls=%d", err, calls)
	}
	if a := actionByID(v, "gateway_preview"); a == nil || !strings.Contains(a.Confirm, "不缓存") || !strings.Contains(a.Confirm, "不写入") {
		t.Fatal("preview lacks explicit confirmation boundary")
	}
	renderReq.UIVersion = previewMinUI - 1
	v, err = s.render(t.Context(), renderReq)
	if err != nil || viewHasAction(v, "gateway_preview") || calls != 0 {
		t.Fatalf("old client saw preview button: %v", err)
	}
	renderReq.ViewerDeviceID = ""
	v, err = s.render(t.Context(), renderReq)
	if err != nil || viewHasAction(v, "gateway_preview") || viewHasAction(v, "gateway_preflight") || calls != 0 {
		t.Fatalf("non-owner saw owner controls: %v", err)
	}
	res, err := s.action(t.Context(), req)
	if err != nil || res == nil || res.View == nil || !res.View.NoCache || res.View.State != "" || calls != 1 || wire.CheckView(res.View) != nil {
		t.Fatalf("owner preview failed: %v", err)
	}
	encoded := encode(res.View)
	if !strings.Contains(string(encoded), `"no_cache":true`) {
		t.Fatal("preview view did not carry no_cache")
	}
	// The existing transcript reader is also protected from client caching.
	readerView, err := s.reader(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{TZ: "Asia/Shanghai", Platform: "ios"}}, false)
	if err != nil || readerView == nil || !readerView.NoCache || wire.CheckView(readerView) != nil {
		t.Fatalf("journal view lacks no_cache: %v", err)
	}
}

func TestGatewayPreviewScopeDayRelationAndOriginalText(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	since := time.Date(2026, 12, 15, 8, 0, 0, 0, loc)
	s, h := previewTestSetup(t, now, since)
	winFrom, winTo := dayStart.Add(-24*time.Hour), dayStart.Add(48*time.Hour)
	at := func(day, hour, min, sec int) int64 {
		return time.Date(2026, 12, day, hour, min, sec, 0, loc).UnixMilli()
	}
	c1 := previewTestItem("rec-A", "c1", "早上好，第一段原话。", at(15, 9, 0, 0), at(15, 9, 0, 12))
	c2 := previewTestItem("rec-A", "c2", "第二段，同一记录。", at(15, 9, 1, 0), at(15, 9, 1, 10))
	c3 := previewTestItem("rec-A", "c3", "第三段原话。", at(15, 9, 2, 0), at(15, 9, 2, 5))
	b1 := previewTestItem("rec-B", "b1", "另一条记录的原话。", at(15, 10, 0, 0), at(15, 10, 0, 5))
	old := previewTestItem("rec-old", "o1", "起点之前不应出现。", at(15, 7, 59, 0), at(15, 7, 59, 30))
	yesterday := previewTestItem("rec-y", "y1", "昨天的原话。", at(14, 23, 59, 0), at(14, 23, 59, 30))
	cross := previewTestItem("rec-cross", "x1", "跨午夜的片段。", at(14, 23, 59, 50), at(15, 0, 0, 10))
	tomorrow := previewTestItem("rec-tom", "t1", "明天的原话。", at(16, 0, 30, 0), at(16, 0, 30, 5))
	page1 := previewWindowPage(winFrom, winTo, "p1", c2, c1, b1, old, yesterday, cross, tomorrow)
	page2 := previewWindowPage(winFrom, winTo, "", c1, c3)
	calls := installPreviewPages(t, s, page1, page2)
	req := previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI)
	v, code := s.previewToday(t.Context(), req, now)
	if code != previewOK || v == nil || !v.NoCache || v.State != "" || wire.CheckView(v) != nil {
		t.Fatalf("bad preview result: %s %v", code, v)
	}
	if *calls != 2 {
		t.Fatalf("preview pages %d", *calls)
	}
	all := viewText(v)
	for _, want := range []string{"早上好，第一段原话。", "第二段，同一记录。", "第三段原话。", "另一条记录的原话。", "rec-A", "c1", "c2", "c3", "rec-B", "b1", "09:00:00–09:00:12", fmt.Sprintf("%d–%d ms", at(15, 9, 0, 0), at(15, 9, 0, 12))} {
		if !strings.Contains(all, want) {
			t.Fatalf("missing preview field %q in %q", want, all)
		}
	}
	for _, bad := range []string{"起点之前不应出现。", "昨天的原话。", "跨午夜的片段。", "明天的原话。"} {
		if strings.Contains(all, bad) {
			t.Fatalf("out-of-scope text leaked: %s", bad)
		}
	}
	if strings.Count(all, "早上好，第一段原话。") != 1 {
		t.Fatal("duplicate clip was not deduplicated")
	}
	secA, secB := sectionText(v, "rec-A"), sectionText(v, "rec-B")
	for _, want := range []string{"c1", "c2", "c3"} {
		if !strings.Contains(secA, want) {
			t.Fatalf("record relation lost %s", want)
		}
	}
	if strings.Contains(secA, "b1") || !strings.Contains(secB, "b1") || strings.Contains(secB, "c1") {
		t.Fatal("record/clip grouping crossed records")
	}
	if !strings.Contains(sectionText(v, "记录 R1"), "3 个片段") || !strings.Contains(sectionText(v, "记录 R2"), "1 个片段") {
		t.Fatal("record grouping counts wrong")
	}
	if len(h.docs) != 0 || h.putCalls != 0 || len(h.trace) != 0 {
		t.Fatal("preview wrote hub content")
	}

	// Day boundary follows the request timezone, not a hard-coded UTC+8.
	tzNow := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
	tzSince := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	tzS, _ := previewTestSetup(t, tzNow, tzSince)
	tzAt := time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)
	tzItem := previewTestItem("tz-rec", "tz-clip", "时区样本。", tzAt.UnixMilli(), tzAt.Add(time.Second).UnixMilli())
	tzCalls := installPreviewPages(t, tzS, previewWindowPage(tzNow.Add(-48*time.Hour), tzNow.Add(48*time.Hour), "", tzItem))
	shanghai, code := tzS.previewToday(t.Context(), previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI), tzNow)
	if code != previewOK || !strings.Contains(viewText(shanghai), "时区样本。") {
		t.Fatalf("shanghai preview failed: %s", code)
	}
	*tzCalls = 0
	newYork, code := tzS.previewToday(t.Context(), previewReq("gateway_preview", previewOwnerID, "America/New_York", previewMinUI), tzNow)
	if code != previewEmpty || strings.Contains(viewText(newYork), "时区样本。") {
		t.Fatalf("new york day boundary failed: %s", code)
	}
}

func TestGatewayPreviewCapsAndBoundedPagination(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	s, _ := previewTestSetup(t, now, dayStart)
	var items []json.RawMessage
	seq := 0
	for i := 0; i < 10; i++ {
		n := 1
		if i < 5 {
			n = 2
		}
		for j := 0; j < n; j++ {
			start := dayStart.Add(9*time.Hour + time.Duration(seq)*time.Second).UnixMilli()
			items = append(items, previewTestItem(fmt.Sprintf("cap-rec-%02d", i), fmt.Sprintf("cap-clip-%02d-%d", i, j), fmt.Sprintf("上限样本 %d-%d。", i, j), start, start+100))
			seq++
		}
	}
	installPreviewPages(t, s, previewWindowPage(dayStart.Add(-time.Hour), dayStart.Add(24*time.Hour), "", items...))
	v, code := s.previewToday(t.Context(), previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI), now)
	if err := wire.CheckView(v); code != previewOK || v == nil || err != nil {
		t.Fatalf("cap preview failed: %s %v", code, err)
	}
	all := viewText(v)
	if !strings.Contains(all, "共 10 条记录、15 个片段") || !strings.Contains(all, "已截断显示（最多 8 条记录、12 个片段）") {
		t.Fatalf("missing truncation summary: %q", all)
	}
	recordSections, clipMetas := 0, 0
	for _, sec := range v.Sections {
		if strings.HasPrefix(sec.Title, "记录 R") {
			recordSections++
		}
		for _, it := range sec.Items {
			if strings.Contains(it.Text, "clip_id cap-clip-") {
				clipMetas++
			}
		}
	}
	if recordSections > previewMaxRecords || clipMetas > previewMaxClips {
		t.Fatalf("display cap exceeded records=%d clips=%d", recordSections, clipMetas)
	}

	// Four pages maximum; a continuation cursor stops the scan without a fifth call.
	pageCalls := 0
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		pageCalls++
		if pageCalls > previewPages {
			t.Fatal("unbounded preview pages")
		}
		next := fmt.Sprintf("page-%d", pageCalls)
		var batch []json.RawMessage
		if pageCalls == 1 {
			batch = append(batch, previewTestItem("bounded", "one", "分页上限样本。", dayStart.Add(9*time.Hour).UnixMilli(), dayStart.Add(9*time.Hour+time.Second).UnixMilli()))
		}
		return previewWindowPage(dayStart.Add(-time.Hour), dayStart.Add(24*time.Hour), next, batch...), nil
	}
	v, code = s.previewToday(t.Context(), previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI), now)
	if code != previewOK || pageCalls != previewPages || v == nil || !strings.Contains(viewText(v), "仅扫描前 4 页") {
		t.Fatalf("page cap not enforced: code=%s calls=%d", code, pageCalls)
	}
}

func TestGatewayPreviewPrivacyNoDeviceAndNoStorage(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	s, h := previewTestSetup(t, now, dayStart)
	sentinel := filepath.Join(s.dir, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("synthetic-sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	before := snapshotDir(t, s.dir)
	base := dayStart.Add(9 * time.Hour)
	longText := strings.Repeat("长", previewTextMost+80)
	items := []json.RawMessage{
		previewTestItem("SYNTH_REC_1", "SYNTH_CLIP_1", "SYNTH_PERSONAL_原话_保留", base.UnixMilli(), base.Add(time.Second).UnixMilli()),
		previewTestItem("SYNTH_REC_1", "SYNTH_CLIP_2", "我的密码是 SYNTH_SECRET_PASSWORD_42", base.Add(2*time.Second).UnixMilli(), base.Add(3*time.Second).UnixMilli()),
		previewTestItem("SYNTH_REC_1", "SYNTH_CLIP_3", "Authorization: Bearer SYNTH_BEARER_TOKEN_999", base.Add(4*time.Second).UnixMilli(), base.Add(5*time.Second).UnixMilli()),
		previewTestItem("SYNTH_REC_1", "SYNTH_CLIP_4", "打开 https://files.example.invalid/a?X-Amz-Signature=SYNTH_SIGNATURE_123", base.Add(6*time.Second).UnixMilli(), base.Add(7*time.Second).UnixMilli()),
		previewTestItem("SYNTH_REC_1", "SYNTH_CLIP_5", longText, base.Add(8*time.Second).UnixMilli(), base.Add(9*time.Second).UnixMilli()),
	}
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		return previewWindowPage(dayStart, dayStart.Add(24*time.Hour), "", items...), nil
	}
	req := previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI)
	res, err := s.action(t.Context(), req)
	if err != nil || res == nil || res.View == nil || res.Toast != "" || !res.View.NoCache || res.View.State != "" {
		t.Fatalf("privacy preview failed: %v %+v", err, res)
	}
	encoded := string(encode(res.View))
	if !strings.Contains(encoded, "SYNTH_PERSONAL_原话_保留") || !strings.Contains(encoded, "SYNTH_REC_1") || !strings.Contains(encoded, "SYNTH_CLIP_1") {
		t.Fatal("owner original text/relation missing")
	}
	for _, leak := range []string{"SYNTH_SECRET_PASSWORD_42", "SYNTH_BEARER_TOKEN_999", "SYNTH_SIGNATURE_123", "files.example.invalid", "synthetic-placeholder", `"type":"link"`, `"url"`, "open_url"} {
		if strings.Contains(encoded, leak) {
			t.Fatalf("forbidden content leaked into preview view: %s", leak)
		}
	}
	if !strings.Contains(encoded, "原文已隐藏") || !strings.Contains(encoded, "…") {
		t.Fatal("privacy placeholders or truncation missing")
	}
	// Long text is capped by runes.
	for _, sec := range res.View.Sections {
		for _, it := range sec.Items {
			if strings.HasPrefix(it.Text, "长长长") && utf8.RuneCountInString(it.Text) > previewTextMost {
				t.Fatalf("long clip not capped: %d", utf8.RuneCountInString(it.Text))
			}
		}
	}
	if after := snapshotDir(t, s.dir); !reflect.DeepEqual(before, after) {
		t.Fatalf("preview modified plugin data directory: %#v -> %#v", before, after)
	}
	if h.putCalls != 0 || len(h.docs) != 0 || h.pullCalls != 0 || h.ackCalls != 0 || len(h.trace) != 0 {
		t.Fatalf("preview touched hub/device: %+v", h.trace)
	}
	if got := encode(s.inbox(now)); strings.Contains(string(got), "SYNTH_PERSONAL_原话_保留") || len(s.inbox(now).Things) != 0 {
		t.Fatalf("preview content entered inbox: %s", got)
	}
	// A raw transport error is never echoed; one call only, no storage effects.
	rawMarker := "SYNTH_RAW_ERROR_MARKER SYNTH_SECRET_TOKEN"
	calls := 0
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		calls++
		return transport.Page{}, errors.New(rawMarker)
	}
	res, err = s.action(t.Context(), req)
	if err != nil || res == nil || res.View != nil || res.Toast != "预览未显示："+previewText(previewFormat) || strings.Contains(res.Toast, "SYNTH_") || calls != 1 {
		t.Fatalf("error path leaked or retried: %v %+v calls=%d", err, res, calls)
	}
	if after := snapshotDir(t, s.dir); !reflect.DeepEqual(before, after) {
		t.Fatal("failed preview modified plugin data directory")
	}
	// A revoked/blocked sync state is not reset by the read-only preview.
	if err := os.WriteFile(s.statusPath(), []byte(`{"Blocked":true,"Failures":6}`), 0600); err != nil {
		t.Fatal(err)
	}
	blocked, _ := os.ReadFile(s.statusPath())
	previewBlocked := previewWindowPage(dayStart, dayStart.Add(24*time.Hour), "",
		previewTestItem("REC_BLOCK", "CLIP_BLOCK", "暂停状态下的只读预览。", base.UnixMilli(), base.Add(time.Second).UnixMilli()))
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		calls++
		return previewBlocked, nil
	}
	if res, err := s.action(t.Context(), req); err != nil || res == nil || res.View == nil {
		t.Fatalf("blocked state preview failed: %v", err)
	}
	afterBlocked, _ := os.ReadFile(s.statusPath())
	if !reflect.DeepEqual(blocked, afterBlocked) {
		t.Fatal("preview changed sync health state")
	}
}

func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			t.Fatal("unexpected subdirectory in preview test")
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Join(dir, e.Name())] = string(b)
	}
	return out
}

func TestGatewayPreflightDiagnostics(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	s, _ := previewTestSetup(t, now, dayStart)
	req := previewReq("gateway_preflight", previewOwnerID, "Asia/Shanghai", previewMinUI)
	calls := 0
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		calls++
		return transport.Page{}, nil
	}
	s.portal.noProxy = true
	res, err := s.action(t.Context(), req)
	if err != nil || res == nil || res.Toast != "网络预检："+previewText(previewProxy) || calls != 0 {
		t.Fatalf("proxy path wrong: %v %+v calls=%d", err, res, calls)
	}
	s.portal.noProxy = false
	s.portal.raw = nil
	res, err = s.action(t.Context(), req)
	if err != nil || res == nil || res.Toast != "网络预检："+previewText(previewMissing) || calls != 0 {
		t.Fatalf("missing auth path wrong: %v %+v", err, res)
	}
	previewReqMissing := previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI)
	res, err = s.action(t.Context(), previewReqMissing)
	if err != nil || res == nil || res.View != nil || res.Toast != "预览未显示："+previewText(previewMissing) || calls != 0 {
		t.Fatalf("preview missing auth wrong: %v %+v", err, res)
	}
	setRaw := func(p transport.Page, e error) {
		s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
			if _, ok := ctx.Deadline(); !ok || limit != 1 || cursor != nil {
				t.Fatal("bad preflight call shape")
			}
			calls++
			return p, e
		}
	}
	setRaw(previewWindowPage(dayStart, dayStart.Add(24*time.Hour), ""), nil)
	res, err = s.action(t.Context(), req)
	if err != nil || res == nil || res.Toast != "网络预检："+previewText(previewEmpty) || calls != 1 {
		t.Fatalf("empty preflight wrong: %v %+v calls=%d", err, res, calls)
	}
	one := previewTestItem("REC_PRE", "CLIP_PRE", "预检合成原话。", now.Add(-time.Minute).UnixMilli(), now.Add(-time.Minute).Add(time.Second).UnixMilli())
	setRaw(previewWindowPage(dayStart, dayStart.Add(24*time.Hour), "", one), nil)
	res, err = s.action(t.Context(), req)
	if err != nil || res == nil || res.Toast != "网络预检："+previewText(previewOK) || calls != 2 {
		t.Fatalf("success preflight wrong: %v %+v calls=%d", err, res, calls)
	}
	if strings.Contains(res.Toast, "预检合成原话") {
		t.Fatal("preflight echoed transcript")
	}
	setRaw(transport.Page{}, errors.New("SYNTH_RAW_PREFLIGHT_ERROR"))
	res, err = s.action(t.Context(), req)
	if err != nil || res == nil || strings.Contains(res.Toast, "SYNTH_RAW_PREFLIGHT_ERROR") || calls != 3 {
		t.Fatalf("preflight error leaked: %v %+v", err, res)
	}
	// Page/size invalid fails closed.
	setRaw(previewWindowPage(dayStart, dayStart.Add(24*time.Hour), "", one, one), nil)
	res, err = s.action(t.Context(), req)
	if err != nil || res == nil || res.Toast != "网络预检："+previewText(previewFormat) {
		t.Fatalf("oversized preflight not rejected: %v %+v", err, res)
	}
	// Non-owner cannot run diagnostics and triggers no source call.
	before := calls
	if _, err := s.action(t.Context(), previewReq("gateway_preflight", "", "Asia/Shanghai", previewMinUI)); err == nil || calls != before {
		t.Fatalf("non-owner preflight allowed: %v", err)
	}
}

func TestGatewayPreviewFaultClassificationAndDistinctStatus(t *testing.T) {
	cases := []struct {
		code string
		want previewCode
	}{
		{"http_401", previewHTTP401}, {"tool_unauthorized", previewHTTP401}, {"tool_invalid_token", previewHTTP401},
		{"http_403", previewHTTP403}, {"tool_scope_denied", previewHTTP403}, {"tool_forbidden", previewHTTP403},
		{"tool_token_expired", previewExpired},
		{"dns_error", previewDNS}, {"tls_error", previewTLS}, {"tls_eof", previewTLSEOF},
		{"transport_error", previewTransport}, {"timeout", previewTimeout}, {"canceled", previewTimeout},
		{"http_429", previewRate}, {"tool_rate_limited", previewRate},
		{"http_502", previewUnavailable}, {"http_503", previewUnavailable}, {"http_504", previewUnavailable},
		{"invalid_page", previewFormat}, {"unsupported_protocol", previewFormat},
		{"invalid_token", previewMissing}, {"proxy_required", previewProxy},
		{"", previewOK},
	}
	for _, tc := range cases {
		if got := previewFaultCode(tc.code); got != tc.want {
			t.Fatalf("fault %s -> %s want %s", tc.code, got, tc.want)
		}
	}
	// These statuses must remain distinguishable in owner-facing output.
	seen := map[string]string{}
	for _, code := range []previewCode{previewMissing, previewProxy, previewDNS, previewTLS, previewTLSEOF, previewTransport, previewUnavailable, previewTimeout, previewHTTP401, previewHTTP403, previewExpired, previewRate, previewFormat, previewEmpty, previewOK} {
		msg := previewText(code)
		if prev, ok := seen[msg]; ok {
			t.Fatalf("status %s collides with %s: %s", code, prev, msg)
		}
		seen[msg] = string(code)
	}
}

func TestGatewayPreviewNoRetryCursorConflictAndRepeatedUse(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	s, _ := previewTestSetup(t, now, dayStart)
	req := previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI)
	calls := 0
	good := previewWindowPage(dayStart, dayStart.Add(24*time.Hour), "",
		previewTestItem("RETRY_REC", "RETRY_CLIP", "显式重试后的原话。", now.Add(-time.Minute).UnixMilli(), now.Add(-time.Minute).Add(time.Second).UnixMilli()))
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		calls++
		if calls == 1 {
			return transport.Page{}, errors.New("synthetic-network-error")
		}
		return good, nil
	}
	res, err := s.action(t.Context(), req)
	if err != nil || res == nil || res.View != nil || res.Toast != "预览未显示："+previewText(previewFormat) || calls != 1 {
		t.Fatalf("failed preview retried automatically: %v %+v calls=%d", err, res, calls)
	}
	if _, err := os.Stat(s.statusPath()); err == nil {
		t.Fatal("failed preview created health state")
	}
	// Explicit repeated owner action works with the same credential state.
	res, err = s.action(t.Context(), req)
	if err != nil || res == nil || res.View == nil || !strings.Contains(viewText(res.View), "显式重试后的原话。") || calls != 2 {
		t.Fatalf("explicit retry failed: %v %+v calls=%d", err, res, calls)
	}

	// Cursor replay/loop stops closed in two exchanges.
	s, _ = previewTestSetup(t, now, dayStart)
	loopCalls := 0
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		loopCalls++
		if loopCalls > 2 {
			t.Fatal("cursor loop was retried")
		}
		return previewWindowPage(dayStart, dayStart.Add(24*time.Hour), "loop-cursor"), nil
	}
	res, err = s.action(t.Context(), req)
	if err != nil || res == nil || res.View != nil || res.Toast != "预览未显示："+previewText(previewFormat) || loopCalls != 2 {
		t.Fatalf("cursor loop not bounded: %v %+v calls=%d", err, res, loopCalls)
	}

	// Same record/clip with a different version fails closed.
	s, _ = previewTestSetup(t, now, dayStart)
	conflictCalls := 0
	old := previewTestItem("CONFLICT_REC", "CONFLICT_CLIP", "版本一。", now.Add(-2*time.Minute).UnixMilli(), now.Add(-2*time.Minute).Add(time.Second).UnixMilli())
	changed := previewTestItem("CONFLICT_REC", "CONFLICT_CLIP", "版本二。", now.Add(-2*time.Minute).UnixMilli(), now.Add(-2*time.Minute).Add(time.Second).UnixMilli())
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		conflictCalls++
		switch conflictCalls {
		case 1:
			return previewWindowPage(dayStart, dayStart.Add(24*time.Hour), "next", old), nil
		case 2:
			return previewWindowPage(dayStart, dayStart.Add(24*time.Hour), "", changed), nil
		default:
			t.Fatal("conflict retried")
			return transport.Page{}, nil
		}
	}
	res, err = s.action(t.Context(), req)
	if err != nil || res == nil || res.View != nil || res.Toast != "预览未显示："+previewText(previewFormat) || conflictCalls != 2 {
		t.Fatalf("conflict not rejected: %v %+v calls=%d", err, res, conflictCalls)
	}

	// A canceled/expired context stops before any new source call.
	s, _ = previewTestSetup(t, now, dayStart)
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		t.Fatal("expired context called source")
		return transport.Page{}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, code := s.previewToday(ctx, req, now); code != previewTimeout {
		t.Fatalf("canceled preview code %s", code)
	}
}

func TestGatewayReuseStaticRouteAndSourceBoundary(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, banned := range []string{"39.105.", "IP_BOUND_IF", "if_nametoindex", "InsecureSkipVerify", "net.Dial", "DialContext", "en0"} {
			if strings.Contains(src, banned) {
				t.Fatalf("plugin source uses forbidden direct route marker %q in %s", banned, e.Name())
			}
		}
		if e.Name() == "gateway_preview.go" {
			for _, banned := range []string{"transport.New", "s.host", "KBPutDoc", "collectOfficial", "s.inbox", "log.", "os.WriteFile", "os.Mkdir"} {
				if strings.Contains(src, banned) {
					t.Fatalf("preview has forbidden side effect or transport marker %q", banned)
				}
			}
		}
	}
	trEntries, err := os.ReadDir("transport")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range trEntries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join("transport", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, banned := range []string{"39.105.", "IP_BOUND_IF", "if_nametoindex", "InsecureSkipVerify", "net.Dial", "DialContext", "en0"} {
			if strings.Contains(src, banned) {
				t.Fatalf("transport uses forbidden direct route marker %q in %s", banned, e.Name())
			}
		}
	}
	clientSrc, err := os.ReadFile(filepath.Join("transport", "client.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"https://memory-mcp.rayneo.cn/mcp"`, "Proxy:", "requiredProxy"} {
		if !strings.Contains(string(clientSrc), want) {
			t.Fatalf("transport route policy missing %q", want)
		}
	}
}
