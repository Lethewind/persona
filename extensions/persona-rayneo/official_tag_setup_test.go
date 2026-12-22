package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newTagFixture(t *testing.T) (*importer, *contextHub, int64) {
	t.Helper()
	s, k, _ := gateSetup(t)
	h := &contextHub{gatewayHub: k}
	s.host = h
	s.cfg = config{Gateway: true, GatewayPeriodic: true, Triage: "合成规则"}
	s.granted, s.models, s.statusEnabled = false, false, true
	s.portal.since = time.Now().Add(-6 * 24 * time.Hour).UnixMilli()
	s.portal.client = func(context.Context, int, *string) (transport.Page, *ext.Error) { panic("unexpected query") }
	return s, h, time.Now().Add(-30 * time.Minute).UnixMilli()
}

func tagCollect(t *testing.T, s *importer) wire.ConnectorCollectResult {
	t.Helper()
	result, e := s.connector(t.Context(), "inbox.collect", encode(wire.ConnectorParams{Contribution: "rayneo"}))
	if e != nil {
		t.Fatal(e)
	}
	if wire.Validate("ConnectorCollectResult", result) != nil {
		t.Fatal("invalid connector result")
	}
	return result.(wire.ConnectorCollectResult)
}

func setupRows(rows []wire.ConnectorInboxThing) []wire.ConnectorInboxThing {
	var out []wire.ConnectorInboxThing
	for _, x := range rows {
		if x.Kind == "rayneo_setup" {
			out = append(out, x)
		}
	}
	return out
}

func realRows(rows []wire.ConnectorInboxThing) []wire.ConnectorInboxThing {
	var out []wire.ConnectorInboxThing
	for _, x := range rows {
		if x.Kind == "rayneo_gateway" {
			out = append(out, x)
		}
	}
	return out
}

func requireFixedSetupRow(t *testing.T, rows []wire.ConnectorInboxThing) wire.ConnectorInboxThing {
	t.Helper()
	setup := setupRows(rows)
	if len(setup) != 1 {
		t.Fatalf("wanted exactly one setup row, got %d: %+v", len(setup), rows)
	}
	x := setup[0]
	if x.Thread != officialSetupThread || !strings.HasPrefix(x.Thread, "rng-setup-") || x.Last != officialSetupLast ||
		x.Kind != "rayneo_setup" || x.Label != "接入检查" || x.Title != tagSetupTitle || x.Preview != tagSetupTitle ||
		x.Context != tagSetupContext || x.Tier != wire.ConnectorTierFyi || x.Why != tagSetupWhy ||
		x.Sender != "" || x.URL != "" || x.OpenURL != "" || x.ReplyTo != "" || x.CanReply || x.OwnerAssigned ||
		x.OwnerPromise != nil || x.OwnerResponse != nil || x.Rules != "" || x.Done != "" || x.Read ||
		len(x.PreviewMedia) != 0 || x.Extra != nil || x.Group != nil || x.ID != "" || len(x.Meta) != 0 ||
		x.Parent != nil || x.ReleaseEntity != nil || len(x.ReleaseLegacyThreads) != 0 || x.Channel != nil || x.LastText != "" ||
		x.At.IsZero() || x.At.After(time.Now()) {
		t.Fatalf("setup row violates fixed non-personal contract: %+v", x)
	}
	if len(x.Tags) != 1 || x.Tags[0].Key != wire.ConnectorTagKeyChat || x.Tags[0].Value != officialFeedTagValue || x.Tags[0].Name != officialFeedName {
		t.Fatalf("setup row tag wrong: %+v", x.Tags)
	}
	return x
}

func requireRealRowContract(t *testing.T, x wire.ConnectorInboxThing) {
	t.Helper()
	if x.Kind != "rayneo_gateway" || x.Tier != "" || x.OwnerPromise != nil || x.OwnerResponse != nil || x.OwnerAssigned ||
		x.CanReply || x.ReplyTo != "" || x.URL != "" || x.OpenURL != "" || x.Done != "" || x.Read ||
		x.Extra != nil || x.Group != nil || x.LastText != "" || x.Sender != "说话人未知" ||
		len(x.Tags) != 1 || x.Tags[0].Key != wire.ConnectorTagKeyChat || x.Tags[0].Value != officialFeedTagValue || x.Tags[0].Name != officialFeedName {
		t.Fatalf("real row violates tag/attribution/no-fixed-tier contract: %+v", x)
	}
}

func TestTagSetupInitializeAcceptsConfigAndEmitsOnlySetup(t *testing.T) {
	dir := t.TempDir()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    encode(config{GatewayTagSetup: true}),
		Extension: &wire.ExtensionInfo{DataDir: dir},
		Active:    map[string][]string{"connectors": {"rayneo"}},
	}}
	var s importer
	if _, e := s.initialize(t.Context(), in, nil); e != nil {
		t.Fatal(e)
	}
	rows := tagCollect(t, &s).Things
	requireFixedSetupRow(t, rows)
	if len(realRows(rows)) != 0 {
		t.Fatalf("initialization emitted real rows: %+v", rows)
	}
	if _, err := os.Stat(filepath.Join(dir, tagSetupFile)); err != nil {
		t.Fatalf("setup state not created through initialize: %v", err)
	}
}

func TestTagSetupOffByDefaultFixedNonPersonalAndReplaySafe(t *testing.T) {
	s, h, at := newTagFixture(t)
	if e := s.startOfficial(time.UnixMilli(at - 1000)); e != nil {
		t.Fatal(e)
	}
	if rows := tagCollect(t, s).Things; len(rows) != 0 {
		t.Fatalf("default emitted rows: %+v", rows)
	}
	// Old switches and stale legacy state cannot emit anything or unlock real rows.
	ctx := contextIndex{Epoch: at - 5000, Since: s.portal.since, Consent: hashID("stale-legacy"), Active: map[string]string{}}
	if err := writePrivate(filepath.Join(s.dir, legacyContextFile), ctx); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(s.contextPath(), contextIndex{Epoch: at - 5000, Since: s.portal.since, Consent: hashID("stale-new"), Active: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	s.cfg.GatewayInbox, s.cfg.GatewayContextInbox = true, true
	if e := s.startOfficial(time.UnixMilli(at - 500)); e != nil {
		t.Fatal(e)
	}
	if rows := tagCollect(t, s).Things; len(rows) != 0 {
		t.Fatalf("old settings emitted rows: %+v", rows)
	}
	if info, err := os.Lstat(filepath.Join(s.dir, legacyContextFile)); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 == 0 {
		t.Fatal("legacy r1 context file was not locked for rollback fail-closed")
	}
	if _, err := os.Stat(s.contextPath()); !os.IsNotExist(err) {
		t.Fatal("tagged context state remains while disabled")
	}
	// Explicit stage 1: fixed non-personal setup status only.
	s.cfg.GatewayInbox, s.cfg.GatewayContextInbox = false, false
	s.cfg.GatewayTagSetup = true
	if e := s.startOfficial(time.UnixMilli(at - 400)); e != nil {
		t.Fatal(e)
	}
	if _, err := os.Stat(filepath.Join(s.dir, legacyContextFile)); !os.IsNotExist(err) {
		t.Fatal("legacy state not removed after old switch off")
	}
	first := requireFixedSetupRow(t, tagCollect(t, s).Things)
	if len(realRows(tagCollect(t, s).Things)) != 0 {
		t.Fatal("setup stage emitted real rows")
	}
	if strings.Contains(string(encode(first)), contextSpeech) || strings.Contains(string(encode(first)), "docs/rayneo-gateway-") {
		t.Fatal("setup row leaked content or record pointer")
	}
	// Replay and restart are stable and never unlock real content.
	if again := requireFixedSetupRow(t, tagCollect(t, s).Things); again.Last != first.Last || again.Thread != first.Thread || !again.At.Equal(first.At) {
		t.Fatalf("setup row changed on replay: %+v vs %+v", again, first)
	}
	s = restartContext(t, s)
	if again := requireFixedSetupRow(t, tagCollect(t, s).Things); again.Last != first.Last || again.Thread != first.Thread || !again.At.Equal(first.At) {
		t.Fatalf("setup row changed on restart: %+v vs %+v", again, first)
	}
	// The state file carries only metadata, never excerpts, records or tags.
	raw, err := os.ReadFile(s.tagSetupPath())
	if err != nil || strings.Contains(string(raw), "测试报告") || strings.Contains(string(raw), "rec-") || !strings.Contains(string(raw), officialFeedTagValue) {
		t.Fatalf("setup state privacy/format wrong: %v %s", err, raw)
	}
	info, err := os.Stat(s.tagSetupPath())
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("setup state permissions wrong")
	}
	// Turning setup off removes the status and state.
	s.cfg.GatewayTagSetup = false
	if e := s.startOfficial(time.UnixMilli(at)); e != nil {
		t.Fatal(e)
	}
	if rows := tagCollect(t, s).Things; len(rows) != 0 {
		t.Fatalf("disabled setup emitted rows: %+v", rows)
	}
	if _, err := os.Stat(s.tagSetupPath()); !os.IsNotExist(err) {
		t.Fatal("setup state persisted after disable")
	}
	_ = h
}

func TestTagTwoStageOrderingActivationBoundaryRevisionsAndReset(t *testing.T) {
	// Enabling every switch at once on a fresh directory cannot skip setup-first
	// or auto-release: the release switch is observed but inactive.
	s, _, at := newTagFixture(t)
	s.cfg.GatewayTagSetup, s.cfg.GatewayTagRelease, s.cfg.GatewayTaggedInbox = true, true, true
	if e := s.startOfficial(time.UnixMilli(at - 2000)); e != nil {
		t.Fatal(e)
	}
	if s.tagContextReady() || s.contextEnabled() {
		t.Fatal("simultaneous first enable activated release")
	}
	requireFixedSetupRow(t, tagCollect(t, s).Things)
	old := syntheticItem("rec-stage", "old", contextSpeech, at)
	contextPoll(t, s, old)
	if len(realRows(tagCollect(t, s).Things)) != 0 {
		t.Fatal("release activated without prior setup stage")
	}

	// Correct two-stage flow in a fresh directory.
	s, h, at := newTagFixture(t)
	s.cfg.GatewayTagSetup, s.cfg.GatewayTaggedInbox = true, true
	if e := s.startOfficial(time.UnixMilli(at - 2000)); e != nil {
		t.Fatal(e)
	}
	requireFixedSetupRow(t, tagCollect(t, s).Things)
	old = syntheticItem("rec-stage", "old", contextSpeech, at)
	contextPoll(t, s, old)
	if len(realRows(tagCollect(t, s).Things)) != 0 {
		t.Fatal("setup+consent without release emitted real rows")
	}
	// Release must happen on a distinct later transition after prior setup exists.
	s.cfg.GatewayTagRelease = true
	if e := s.startOfficial(time.UnixMilli(at + 1000)); e != nil {
		t.Fatal(e)
	}
	if !s.tagContextReady() || !s.contextEnabled() {
		t.Fatal("valid release did not enable tagged projection")
	}
	bound := syntheticItem("rec-stage", "bound", "明天需要提交演示方案", at+1000)
	active := syntheticItem("rec-stage", "active", "明天需要提交设计方案", at+2000)
	contextPoll(t, s, old, bound, active)
	rows := tagCollect(t, s).Things
	requireFixedSetupRow(t, rows)
	real := realRows(rows)
	if len(real) != 1 {
		t.Fatalf("wanted one real row, got %d", len(real))
	}
	x := real[0]
	requireRealRowContract(t, x)
	if !strings.Contains(x.Context, "设计方案") || strings.Contains(x.Context, "测试报告") || strings.Contains(x.Context, "演示方案") {
		t.Fatalf("activation boundary leaked: %s", x.Context)
	}
	if x.Thread != contextThreadFor("rec-stage") {
		t.Fatal("real thread identity changed")
	}
	// Another record gets the same tag on a distinct thread.
	other := syntheticItem("rec-other", "one", "后天下午交一下合同", at+2500)
	contextPoll(t, s, old, bound, active, other)
	real = realRows(tagCollect(t, s).Things)
	if len(real) != 2 {
		t.Fatalf("wanted two real rows, got %d", len(real))
	}
	for _, r := range real {
		requireRealRowContract(t, r)
	}
	// A revision keeps the thread and tag, changes Last, and replaces evidence.
	revised := syntheticItem("rec-stage", "active", "明天需要提交演示稿", at+3000)
	contextPoll(t, s, old, bound, revised, other)
	real = realRows(tagCollect(t, s).Things)
	var revisedRow wire.ConnectorInboxThing
	for _, r := range real {
		if r.Thread == contextThreadFor("rec-stage") {
			revisedRow = r
		}
	}
	requireRealRowContract(t, revisedRow)
	if revisedRow.Last == x.Last || !strings.Contains(revisedRow.Context, "演示稿") || strings.Contains(revisedRow.Context, "设计方案") {
		t.Fatalf("revision did not replace evidence: %+v", revisedRow)
	}
	changes := h.changes
	contextPoll(t, s, old, bound, revised, other)
	if h.changes != changes {
		t.Fatal("replay woke the host")
	}
	s = restartContext(t, s)
	restored := realRows(tagCollect(t, s).Things)
	if len(restored) != 2 {
		t.Fatalf("restart lost rows: %d", len(restored))
	}
	for _, r := range restored {
		requireRealRowContract(t, r)
		if r.Thread == revisedRow.Thread && r.Last != revisedRow.Last {
			t.Fatal("restart changed revision")
		}
	}
	// Disabling release clears projection; re-enabling with consent still on
	// creates a fresh activation and excludes clips from before it.
	s.cfg.GatewayTagRelease = false
	if e := s.startOfficial(time.UnixMilli(at + 3500)); e != nil {
		t.Fatal(e)
	}
	if len(realRows(tagCollect(t, s).Things)) != 0 {
		t.Fatal("release off still emitted real rows")
	}
	if _, err := os.Stat(s.contextPath()); !os.IsNotExist(err) {
		t.Fatal("context state persisted after release off")
	}
	offClip := syntheticItem("rec-stage", "off", "明天需要整理资料", at+4000)
	contextPoll(t, s, old, bound, revised, other, offClip)
	if len(realRows(tagCollect(t, s).Things)) != 0 {
		t.Fatal("clip committed off-period leaked")
	}
	s.cfg.GatewayTagRelease = true
	if e := s.startOfficial(time.UnixMilli(at + 4500)); e != nil {
		t.Fatal(e)
	}
	fresh := syntheticItem("rec-new", "one", "明天需要核对清单", at+5000)
	contextPoll(t, s, old, bound, revised, other, offClip, fresh)
	real = realRows(tagCollect(t, s).Things)
	if len(real) != 1 || !strings.Contains(real[0].Context, "清单") {
		t.Fatalf("fresh release leaked old content: %+v", real)
	}
	requireRealRowContract(t, real[0])
	// Disabling consent clears release; re-enabling consent alone does not auto-release.
	s.cfg.GatewayTaggedInbox = false
	if e := s.startOfficial(time.UnixMilli(at + 5500)); e != nil {
		t.Fatal(e)
	}
	if len(realRows(tagCollect(t, s).Things)) != 0 {
		t.Fatal("consent off still emitted real rows")
	}
	s.cfg.GatewayTaggedInbox = true
	if e := s.startOfficial(time.UnixMilli(at + 5600)); e != nil {
		t.Fatal(e)
	}
	if s.tagContextReady() || len(realRows(tagCollect(t, s).Things)) != 0 {
		t.Fatal("consent re-enable auto-released stale state")
	}
	// Disabling setup resets all stages; re-enabling with release still true
	// requires a fresh release off/on transition.
	s.cfg.GatewayTagSetup = false
	if e := s.startOfficial(time.UnixMilli(at + 5700)); e != nil {
		t.Fatal(e)
	}
	if rows := tagCollect(t, s).Things; len(rows) != 0 {
		t.Fatalf("setup off emitted: %+v", rows)
	}
	s.cfg.GatewayTagSetup = true
	if e := s.startOfficial(time.UnixMilli(at + 5800)); e != nil {
		t.Fatal(e)
	}
	requireFixedSetupRow(t, tagCollect(t, s).Things)
	if s.tagContextReady() || len(realRows(tagCollect(t, s).Things)) != 0 {
		t.Fatal("re-enabled setup auto-released stale release switch")
	}
}

func TestTagSetupStaleCorruptFailureAndLegacyGuard(t *testing.T) {
	s, _, at := newTagFixture(t)
	s.cfg.GatewayTagSetup, s.cfg.GatewayTaggedInbox = true, true
	if e := s.startOfficial(time.UnixMilli(at - 2000)); e != nil {
		t.Fatal(e)
	}
	// Stale future epoch or wrong tag is rejected and fails closed.
	saved, err := os.ReadFile(s.tagSetupPath())
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*tagSetupIndex){
		"future": func(x *tagSetupIndex) { x.Epoch = time.Now().Add(time.Hour).UnixMilli() },
		"tag":    func(x *tagSetupIndex) { x.Tag = "other-feed" },
		"consent": func(x *tagSetupIndex) {
			x.Consent = "not-hex"
		},
		"release-before-setup": func(x *tagSetupIndex) {
			x.ReleaseEpoch = x.Epoch - 1
			x.ReleaseConsent = hashID("r")
			x.ReleaseSeen = true
		},
	} {
		t.Run(name, func(t *testing.T) {
			var idx tagSetupIndex
			if json.Unmarshal(saved, &idx) != nil {
				t.Fatal("state decode")
			}
			mutate(&idx)
			if err := writePrivate(s.tagSetupPath(), idx); err != nil {
				t.Fatal(err)
			}
			other := &importer{cfg: s.cfg, dir: s.dir, host: s.host, statusEnabled: s.statusEnabled}
			other.portal = gateway{kb: true, scheduled: true, since: s.portal.since, client: s.portal.client}
			if e := other.startOfficial(time.UnixMilli(at)); e == nil || e.Code != "gateway_storage" {
				t.Fatalf("invalid state accepted: %v", e)
			}
			if len(realRows(tagCollect(t, other).Things)) != 0 || other.tagContextReady() || other.tagSetupActive() {
				t.Fatal("invalid state left an active stage")
			}
		})
	}
	if err := os.WriteFile(s.tagSetupPath(), saved, 0600); err != nil {
		t.Fatal(err)
	}
	// A valid state whose permissions are too open is rejected.
	if err := os.Chmod(s.tagSetupPath(), 0644); err != nil {
		t.Fatal(err)
	}
	other := &importer{cfg: s.cfg, dir: s.dir, host: s.host, statusEnabled: s.statusEnabled}
	other.portal = gateway{kb: true, scheduled: true, since: s.portal.since, client: s.portal.client}
	if e := other.startOfficial(time.UnixMilli(at)); e == nil || e.Code != "gateway_storage" {
		t.Fatalf("open state permissions accepted: %v", e)
	}
	if err := os.Chmod(s.tagSetupPath(), 0600); err != nil {
		t.Fatal(err)
	}
	// With release active, deleting the setup/release state while switches stay
	// on creates only a fresh unreleased setup state and emits no real rows.
	s.cfg.GatewayTagRelease = true
	if e := s.startOfficial(time.UnixMilli(at + 1000)); e != nil {
		t.Fatal(e)
	}
	if !s.tagContextReady() {
		t.Fatal("setup+consent+release did not activate")
	}
	if err := os.Remove(s.tagSetupPath()); err != nil {
		t.Fatal(err)
	}
	restarted := restartContext(t, s)
	if restarted.tagContextReady() || len(realRows(tagCollect(t, restarted).Things)) != 0 {
		t.Fatal("deleted state silently re-released")
	}
	requireFixedSetupRow(t, tagCollect(t, restarted).Things)
	// Missing state for release-only config fails closed without creating setup.
	s2, _, at2 := newTagFixture(t)
	s2.cfg.GatewayTagRelease, s2.cfg.GatewayTaggedInbox = true, true
	if e := s2.startOfficial(time.UnixMilli(at2 - 1000)); e != nil {
		t.Fatal(e)
	}
	if s2.tagContextReady() || s2.tagSetupActive() || len(tagCollect(t, s2).Things) != 0 {
		t.Fatal("release without setup emitted or activated")
	}
	// Legacy r1 state with old switch on is locked; old switch off removes it.
	s3, _, at3 := newTagFixture(t)
	legacy := filepath.Join(s3.dir, legacyContextFile)
	if err := writePrivate(legacy, contextIndex{Epoch: at3 - 5000, Since: s3.portal.since, Consent: hashID("stale-r1"), Active: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	s3.cfg.GatewayContextInbox = true
	if e := s3.startOfficial(time.UnixMilli(at3 - 1000)); e != nil {
		t.Fatal(e)
	}
	if info, err := os.Lstat(legacy); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 == 0 {
		t.Fatal("legacy state not locked while old switch on")
	}
	if rows := tagCollect(t, s3).Things; len(rows) != 0 {
		t.Fatalf("old switch emitted: %+v", rows)
	}
	s3.cfg.GatewayContextInbox = false
	if e := s3.startOfficial(time.UnixMilli(at3)); e != nil {
		t.Fatal(e)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("legacy state not removed after old switch off")
	}
}

func tagGatewayText(t *testing.T, s *importer) string {
	t.Helper()
	sec := s.gatewaySection()
	var b strings.Builder
	b.WriteString(sec.Title)
	b.WriteByte('\n')
	for _, it := range sec.Items {
		if it.Type == wire.ComponentText {
			b.WriteString(it.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func TestTagSetupUIStatesMutuallyExclusiveAndCardTruthfulAcrossStages(t *testing.T) {
	s, _, at := newTagFixture(t)
	s.rayneoActive = true
	if tagSetupTitle != "雷鸟智记接入检查" || tagSetupPreview != "雷鸟智记接入检查" ||
		tagSetupContext != "此卡仅用于设置收件箱规则，不含智记原文。传送状态见插件设置。" {
		t.Fatalf("setup card copy is not stage-neutral: %q %q %q", tagSetupTitle, tagSetupPreview, tagSetupContext)
	}
	requireState := func(want, wantText string, bad ...string) {
		t.Helper()
		got, _ := s.tagSetupStage()
		if got != want {
			t.Fatalf("tag setup stage = %q, want %q", got, want)
		}
		text := tagGatewayText(t, s)
		if !strings.Contains(text, wantText) {
			t.Fatalf("UI note missing %q: %s", wantText, text)
		}
		for _, banned := range append([]string{"尚未开始传送"}, bad...) {
			if strings.Contains(text, banned) {
				t.Fatalf("UI note claims contradictory state %q: %s", banned, text)
			}
		}
	}

	// Not established: switches may be saved without initialized state.
	s.cfg.GatewayTagSetup = true
	requireState("not_established", "带标签接入状态尚未建立", "两阶段已放行")
	if rows := tagCollect(t, s).Things; len(rows) != 0 {
		t.Fatalf("not-established state emitted rows: %+v", rows)
	}

	// Waiting for explicit release after setup exists.
	s.cfg.GatewayTaggedInbox = true
	if e := s.startOfficial(time.UnixMilli(at - 2000)); e != nil {
		t.Fatal(e)
	}
	requireState("waiting", "接入检查已建立，尚未放行", "两阶段已放行")
	first := requireFixedSetupRow(t, tagCollect(t, s).Things)

	// Missing sync prerequisites after release are their own state, not "released".
	s.cfg.GatewayTagRelease = true
	if e := s.startOfficial(time.UnixMilli(at + 1000)); e != nil {
		t.Fatal(e)
	}
	if !s.tagContextReady() || !s.contextEnabled() {
		t.Fatal("valid release did not establish context")
	}
	s.portal.kb = false
	requireState("missing_prereq", "缺少同步前提", "两阶段已放行且")
	if s.contextEnabled() {
		t.Fatal("missing prerequisite still enabled context")
	}

	// Blocked sync health is the paused state, not released.
	s.portal.kb = true
	if err := writePrivate(s.statusPath(), gatewayStatus{Blocked: true, Failures: 1}); err != nil {
		t.Fatal(err)
	}
	requireState("paused", "已暂停", "两阶段已放行且", "缺少同步前提")
	if err := os.Remove(s.statusPath()); err != nil {
		t.Fatal(err)
	}

	// Healthy released state shows only the active disclosure and never the stale card claim.
	requireState("released", "两阶段已放行且独立同意已开启", "缺少同步前提", "已暂停", "尚未放行")
	text := tagGatewayText(t, s)
	for _, want := range []string{"关闭不撤回", "外部监视", "任务链接", "禁回复不能阻止", "暂缓", "无法撤回", "不是原子事务"} {
		if !strings.Contains(text, want) {
			t.Fatalf("released UI missing %q: %s", want, text)
		}
	}
	again := requireFixedSetupRow(t, tagCollect(t, s).Things)
	if again.Title != tagSetupTitle || again.Context != tagSetupContext || again.Last != first.Last || again.Thread != first.Thread {
		t.Fatalf("setup card changed after release: %+v vs %+v", again, first)
	}
	if strings.Contains(string(encode(again)), "尚未开始传送") {
		t.Fatalf("stored/replayed setup card claims stale state: %+v", again)
	}
}
