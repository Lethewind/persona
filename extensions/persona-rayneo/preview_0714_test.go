package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type previewCandidateHub struct {
	*gatewayHub
	changes int
}

func (h *previewCandidateHub) ConnectorChanged(contribution, scope string) error {
	if contribution != "rayneo" || scope != "inbox" {
		h.t.Fatal("unexpected connector notification")
	}
	h.changes++
	return nil
}

func TestPreviewCandidateGatewayInboxInactive(t *testing.T) {
	if !previewCandidate {
		t.Fatal("preview candidate flag must stay on for 0.7.38")
	}
	var meta struct {
		Version       string `json:"version"`
		Description   string `json:"description"`
		Configuration struct {
			Properties map[string]struct {
				Default     any    `json:"default"`
				Description string `json:"description"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(program().Manifest, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Version != expectedManifestVersion {
		t.Fatalf("version %q", meta.Version)
	}
	inbox := meta.Configuration.Properties["gateway_inbox"]
	if inbox.Default != false || !strings.Contains(inbox.Description, "暂不启用") {
		t.Fatalf("gateway_inbox option must stay compatible and explain preview inactivity: %+v", inbox)
	}
	if !strings.Contains(meta.Description, "暂不启用") {
		t.Fatal("manifest description does not explain preview candidate boundary")
	}
	explanation := meta.Description + "\n"
	for _, prop := range meta.Configuration.Properties {
		explanation += prop.Description + "\n"
	}
	if !strings.Contains(explanation, "暂不启用") || !strings.Contains(explanation, "今日官方原话预览") {
		t.Fatal("manifest configuration descriptions missing preview candidate explanation")
	}

	s, k, at := gateSetup(t)
	h := &previewCandidateHub{gatewayHub: k}
	s.host = h
	s.statusEnabled = true
	s.cfg.GatewayInbox = true
	now := time.Now()
	s.portal.since = now.Add(-6 * 24 * time.Hour).UnixMilli()
	if s.officialEnabled() {
		t.Fatal("gateway inbox became active in preview candidate")
	}
	// A stale official inbox index from a prior preview must be removed and never recreated.
	if err := writePrivate(s.officialPath(), officialIndex{Epoch: now.UnixMilli(), Since: now.Add(-time.Hour).UnixMilli(), Active: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if err := s.startOfficial(now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.officialPath()); !os.IsNotExist(err) {
		t.Fatalf("official inbox index must not be created: %v", err)
	}
	// Gateway synchronization itself still works, but no Inbox epoch is stamped.
	item := syntheticItem("rec-preview-inactive", "clip-1", "明天需要发送测试报告给合成人乙", at)
	installPages(t, s, syntheticPage("", item))
	st := gateRun(t, s)
	if st.Records != 1 || len(k.docs) != 1 {
		t.Fatalf("gateway sync failed: %+v docs=%d", st, len(k.docs))
	}
	entries, err := os.ReadDir(s.gatewayBase())
	if err != nil {
		t.Fatal(err)
	}
	records := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		rec, found, err := loadGatewayRecord(filepath.Join(s.gatewayBase(), entry.Name()), id)
		if err != nil || !found {
			t.Fatalf("load record: %v found=%v", err, found)
		}
		records++
		for _, clip := range rec.Clips {
			if clip.InboxEpoch != 0 {
				t.Fatalf("gateway inbox epoch stamped in preview candidate: %+v", clip)
			}
		}
	}
	if records == 0 {
		t.Fatal("missing gateway record")
	}
	if s.official.epoch != 0 || len(s.inbox(now).Things) != 0 || len(s.collectOfficial(now).Things) != 0 {
		t.Fatal("gateway inbox delivered in preview candidate")
	}
	if h.changes != 0 || s.hasOfficial("明天需要发送测试报告给合成人乙", time.UnixMilli(at)) {
		t.Fatal("gateway inbox notification or match active")
	}
	out, e := s.connector(t.Context(), "inbox.collect", encode(wire.ConnectorParams{Contribution: "rayneo"}))
	if e != nil {
		t.Fatal(e)
	}
	collected, ok := out.(wire.ConnectorCollectResult)
	if !ok || len(collected.Things) != 0 || wire.Validate("ConnectorCollectResult", out) != nil {
		t.Fatalf("connector inbox must stay empty: %v", out)
	}
	// The retained switch is explained in the extension page instead of silently enabling delivery.
	s.rayneoActive = true
	v, err := s.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "rayneo", Placement: "extension_page",
		ViewerDeviceID: previewOwnerID, UIVersion: previewMinUI, TZ: "Asia/Shanghai",
	}})
	if err != nil || wire.CheckView(v) != nil {
		t.Fatalf("render failed: %v", err)
	}
	text := viewText(v)
	if !strings.Contains(text, "本预览候选暂不启用官方智记收件箱投递") || strings.Contains(text, "已同意将新跟进线索交给收件箱") {
		t.Fatalf("UI does not explain inactive gateway inbox: %s", text)
	}
	// Even with gateway sync off, a retained encrypted credential still shows
	// the section and the explanation for a mistakenly enabled inbox switch.
	s.cfg.Gateway = false
	s.cfg.GatewayPeriodic = false
	v, err = s.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "rayneo", Placement: "extension_page",
		ViewerDeviceID: previewOwnerID, UIVersion: previewMinUI, TZ: "Asia/Shanghai",
	}})
	if err != nil || wire.CheckView(v) != nil || !strings.Contains(viewText(v), "本预览候选暂不启用官方智记收件箱投递") || !strings.Contains(viewText(v), "官方导入已关闭") {
		t.Fatalf("UI explanation missing with sync off: %v %s", err, viewText(v))
	}
}

func TestPreviewCandidatePreservesDeviceFollowupAndOldConfig(t *testing.T) {
	s, h := fixture(t)
	s.dir = t.TempDir()
	s.statusEnabled = true
	s.cfg = config{
		Device: "test-device", Import: true, Summarize: true, Review: true,
		GatewayInbox: true, Gateway: true, GatewaySince: time.Now().Add(-time.Hour).Format(time.RFC3339),
	}
	s.granted = true
	r := exampleRecord()
	r.At = time.Now().Add(-time.Minute).UnixMilli()
	r.End = r.At + 6000
	r.Speaker = "self"
	r.Session = "1122aacc"
	r.Text = "我明天整理实验记录"
	if s.officialEnabled() {
		t.Fatal("gateway inbox must be inactive even with gateway_inbox true")
	}
	if !s.publishReview(t.Context(), h, s.cfg.Device, []record{r}, &extraction{Items: []clue{{1, "followup", r.Text}}}) {
		t.Fatal("legacy device followup rejected")
	}
	out := s.inbox(time.Now())
	if len(out.Things) != 1 || out.Things[0].Kind != "rayneo_followup" || !strings.Contains(out.Things[0].Title, r.Text) {
		t.Fatalf("legacy 0.7.7 device followup not preserved: %+v", out)
	}
	if wire.Validate("ConnectorCollectResult", out) != nil {
		t.Fatal("invalid connector result")
	}
	connected, e := s.connector(t.Context(), "inbox.collect", encode(wire.ConnectorParams{Contribution: "rayneo"}))
	if e != nil {
		t.Fatal(e)
	}
	if got := connected.(wire.ConnectorCollectResult); len(got.Things) != 1 || got.Things[0].Kind != "rayneo_followup" {
		t.Fatalf("connector did not return device followup: %+v", got)
	}

	// A config containing only 0.7.7 keys must still initialize on 0.7.38.
	raw := []byte(`{"import_enabled":true,"periodic_enabled":false,"push_enabled":false,"review_enabled":true,"summarize_enabled":true,"triage_rules":"合成规则","voice_enabled":false,"voice_model":""}`)
	p := program()
	var mf wire.Manifest
	if err := json.Unmarshal(p.Manifest, &mf); err != nil {
		t.Fatal(err)
	}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config: raw, Granted: *mf.Permissions,
		Secrets: map[string]string{"gateway_token": "synthetic-placeholder"},
		Active:  map[string][]string{"ui": {"rayneo"}},
	}}
	if _, err := p.Init(t.Context(), in, nil); err != nil {
		t.Fatalf("0.7.7 config rejected by 0.7.38: %v", err)
	}
	v, err := p.UI["rayneo"].Render(t.Context(), nil)
	if err != nil || wire.CheckView(v) != nil {
		t.Fatalf("render with legacy config failed: %v", err)
	}
}

func TestPreviewCandidatePreviewWithoutSyncWritesSchedules(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
	since := time.Date(2026, 12, 15, 8, 0, 0, 0, loc)
	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	var s importer
	dir := t.TempDir()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    encode(config{GatewaySince: since.Format(time.RFC3339)}),
		Hub:       wire.HubInfo{ExtensionPoints: map[string]int{"ui": previewMinUI}},
		Extension: &wire.ExtensionInfo{DataDir: dir},
		Granted:   wire.Permissions{Network: []string{gatewayHost}}, // no kb.write, relay or models grant
		Secrets:   map[string]string{"gateway_token": "synthetic-placeholder"},
		Active:    map[string][]string{"ui": {"rayneo", "journal"}}, // no schedules, no connectors
	}}
	if _, err := s.initialize(t.Context(), in, nil); err != nil {
		t.Fatal(err)
	}
	if s.cfg.Gateway || s.cfg.GatewayPeriodic || s.cfg.GatewayInbox || s.portal.kb || s.portal.scheduled {
		t.Fatal("sync, writes or schedules unexpectedly enabled")
	}
	if s.portal.raw == nil || s.portal.client == nil || s.portal.since != since.UnixMilli() {
		t.Fatal("existing encrypted credential or explicit since not reused for preview")
	}
	s.portal.noProxy = false
	s.previewNow = func() time.Time { return now }
	page := previewWindowPage(dayStart.Add(-24*time.Hour), dayStart.Add(48*time.Hour), "",
		previewTestItem("REC_OFF", "CLIP_OFF", "离线预览合成原话。", now.Add(-time.Minute).UnixMilli(), now.Add(-time.Minute).Add(time.Second).UnixMilli()))
	calls := 0
	s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
		calls++
		return page, nil
	}
	before := snapshotDir(t, dir)
	renderView, err := s.render(t.Context(), previewReq("", previewOwnerID, "Asia/Shanghai", previewMinUI))
	if err != nil || wire.CheckView(renderView) != nil {
		t.Fatalf("render failed: %v", err)
	}
	if !viewHasAction(renderView, "gateway_preview") || !viewHasAction(renderView, "gateway_preflight") || viewHasAction(renderView, "gateway_sync") {
		t.Fatalf("unexpected off-mode controls: %s", viewText(renderView))
	}
	if !strings.Contains(viewText(renderView), "官方导入已关闭") || calls != 0 {
		t.Fatalf("render must be side-effect free and explain sync off: calls=%d", calls)
	}
	res, err := s.action(t.Context(), previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI))
	if err != nil || res == nil || res.View == nil || !res.View.NoCache || res.View.State != "" || calls != 1 {
		t.Fatalf("preview failed with sync/writes/schedules off: %v %+v calls=%d", err, res, calls)
	}
	if !strings.Contains(viewText(res.View), "离线预览合成原话。") || !strings.Contains(viewText(res.View), "REC_OFF") || !strings.Contains(viewText(res.View), "CLIP_OFF") {
		t.Fatalf("preview content missing: %s", viewText(res.View))
	}
	pre, err := s.action(t.Context(), previewReq("gateway_preflight", previewOwnerID, "Asia/Shanghai", previewMinUI))
	if err != nil || pre == nil || pre.Toast != "网络预检："+previewText(previewOK) || calls != 2 {
		t.Fatalf("preflight failed: %v %+v calls=%d", err, pre, calls)
	}
	if after := snapshotDir(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatalf("preview wrote data directory: %#v -> %#v", before, after)
	}
	if _, e := s.gatewayScheduled(t.Context(), nil, wire.ScheduleRunParams{}); e != nil {
		t.Fatalf("schedule runner with schedules off must be inert: %v", e)
	}
}

func TestPreviewCandidateRequiresExplicitSince(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
	for _, value := range []string{"", "2026-12-15", "2026-12-15T14:00:00-00:00", "2026-12-15T14:00:00+08:00"} {
		var s importer
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:    encode(config{GatewaySince: value}),
			Hub:       wire.HubInfo{ExtensionPoints: map[string]int{"ui": previewMinUI}},
			Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
			Granted:   wire.Permissions{Network: []string{gatewayHost}},
			Secrets:   map[string]string{"gateway_token": "synthetic-placeholder"},
			Active:    map[string][]string{"ui": {"rayneo", "journal"}},
		}}
		if _, err := s.initialize(t.Context(), in, nil); err != nil {
			t.Fatal(err)
		}
		s.portal.noProxy = false
		s.previewNow = func() time.Time { return now }
		calls := 0
		page := previewWindowPage(now.Add(-24*time.Hour), now.Add(24*time.Hour), "")
		s.portal.raw = func(ctx context.Context, limit int, cursor *string) (transport.Page, error) {
			calls++
			return page, nil
		}
		valid := value == "2026-12-15T14:00:00+08:00"
		v, err := s.render(t.Context(), previewReq("", previewOwnerID, "Asia/Shanghai", previewMinUI))
		if err != nil || viewHasAction(v, "gateway_preview") != valid || calls != 0 {
			t.Fatalf("since %q: unexpected button state", value)
		}
		res, err := s.action(t.Context(), previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI))
		if err != nil {
			t.Fatal(err)
		}
		if valid {
			if res == nil || res.View == nil || calls != 1 {
				t.Fatalf("valid since failed: %+v calls=%d", res, calls)
			}
		} else if res == nil || res.View != nil || res.Toast != "预览未显示："+previewText(previewScope) || calls != 0 {
			t.Fatalf("invalid since %q did not fail closed: %+v calls=%d", value, res, calls)
		}
	}
}

var _ = os.ErrNotExist

func TestPreviewCandidateFaultText503And401(t *testing.T) {
	if got := previewFaultCode("http_503"); got != previewUnavailable {
		t.Fatalf("HTTP 503 mapped to %s", got)
	}
	if got := previewText(previewUnavailable); !strings.Contains(got, "服务暂不可用") || got == previewText(previewFormat) || got == previewText(previewTransport) {
		t.Fatalf("HTTP 503 text not distinct service-unavailable message: %q", got)
	}
	if got := previewFaultCode("http_502"); got != previewUnavailable {
		t.Fatalf("HTTP 502 mapped to %s", got)
	}
	if got := previewFaultCode("http_504"); got != previewUnavailable {
		t.Fatalf("HTTP 504 mapped to %s", got)
	}
	// HTTP 401 semantics are preserved: fixed authorization text, not a retry or prompt path.
	if got := previewFaultCode("http_401"); got != previewHTTP401 {
		t.Fatalf("HTTP 401 mapped to %s", got)
	}
	if got := previewText(previewHTTP401); got != "HTTP 401，授权被拒绝。" {
		t.Fatalf("HTTP 401 text changed: %q", got)
	}
}
