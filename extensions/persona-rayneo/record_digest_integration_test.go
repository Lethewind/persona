package main

// Integration tests for the whole-record official transcript digest. All
// fixtures are synthetic and all host/model interactions are in-process fakes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type rdClock struct {
	t time.Time
}

func (c *rdClock) now() time.Time { return c.t }
func (c *rdClock) add(d time.Duration) {
	c.t = c.t.Add(d)
}

type rdModelHub struct {
	*gatewayHub
	mu    sync.Mutex
	calls []wire.ModelCompleteParams
	reply func(n int, p wire.ModelCompleteParams) (string, error)
}

func (h *rdModelHub) ModelComplete(ctx context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	if err := wire.Validate("ModelCompleteParams", p); err != nil {
		return wire.ModelCompleteResult{}, err
	}
	h.mu.Lock()
	n := len(h.calls)
	h.calls = append(h.calls, p)
	fn := h.reply
	h.mu.Unlock()
	if fn == nil {
		return wire.ModelCompleteResult{}, errors.New("unexpected synthetic model call")
	}
	text, err := fn(n, p)
	if err != nil {
		return wire.ModelCompleteResult{}, err
	}
	return wire.ModelCompleteResult{Text: text, Model: "synthetic-digest-model", StopReason: "end_turn"}, nil
}

func (h *rdModelHub) callCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func (h *rdModelHub) captured() []wire.ModelCompleteParams {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]wire.ModelCompleteParams(nil), h.calls...)
}

func rdProposalJSON(t *testing.T, d recordDigest) string {
	t.Helper()
	type fact struct {
		Text     string   `json:"text"`
		Evidence []string `json:"evidence"`
	}
	type digest struct {
		Title     string `json:"title"`
		Summary   fact   `json:"summary"`
		Topics    []fact `json:"topics,omitempty"`
		Decisions []fact `json:"decisions,omitempty"`
		Followups []fact `json:"followups,omitempty"`
	}
	conv := func(f digestFact) fact { return fact{Text: f.Text, Evidence: f.Evidence} }
	out := digest{Title: d.Title, Summary: conv(d.Summary)}
	for _, f := range d.Topics {
		out.Topics = append(out.Topics, conv(f))
	}
	for _, f := range d.Decisions {
		out.Decisions = append(out.Decisions, conv(f))
	}
	for _, f := range d.Followups {
		out.Followups = append(out.Followups, conv(f))
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func rdLine(key, text string, at time.Time) line {
	ms := at.UTC().UnixMilli()
	return line{Key: key, Session: "", Speaker: "unknown", At: ms, End: ms + 1000, Text: text}
}

func rdRecordID(raw string) string { return hashID("rayneo/lifelog/v1/" + raw) }
func rdClipKey(recordID, clip string) string {
	return hashID(recordID + "/" + clip)
}

func rdWriteRecord(t *testing.T, s *importer, id string, clips ...line) {
	t.Helper()
	r := gatewayRecord{Clips: map[string]gatewayClip{}}
	for _, x := range clips {
		x.Session = id
		x.Speaker = "unknown"
		r.Clips[x.Key] = gatewayClip{Row: x}
	}
	if err := writePrivate(filepath.Join(s.gatewayBase(), id+".json"), r); err != nil {
		t.Fatal(err)
	}
}

func rdNewRecord(t *testing.T, s *importer, raw string, texts []string, at time.Time) (string, []line) {
	t.Helper()
	id := rdRecordID(raw)
	var clips []line
	for i, text := range texts {
		key := rdClipKey(id, fmt.Sprintf("clip-%d", i))
		clips = append(clips, rdLine(key, text, at.Add(time.Duration(i)*time.Second)))
	}
	rdWriteRecord(t, s, id, clips...)
	return id, clips
}

func rdDigestEnv(t *testing.T) (*importer, *rdModelHub, *rdClock) {
	t.Helper()
	s, base, _ := gateSetup(t)
	clock := &rdClock{t: time.Now().UTC().Truncate(time.Second)}
	s.digest.now = clock.now
	s.portal.kb = true
	s.portal.client = func(context.Context, int, *string) (transport.Page, *ext.Error) {
		return transport.Page{}, nil
	}
	s.models = true
	hub := &rdModelHub{gatewayHub: base}
	s.host = hub
	return s, hub, clock
}

func rdEnableAction(t *testing.T, s *importer) *wire.ActionResult {
	t.Helper()
	res, err := s.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "rayneo", Placement: "extension_page", UIVersion: 14, Action: "record_digest_enable",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res == nil {
		t.Fatal("nil enable result")
	}
	return res
}

func rdDisableAction(t *testing.T, s *importer) *wire.ActionResult {
	t.Helper()
	res, err := s.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "rayneo", Placement: "extension_page", UIVersion: 14, Action: "record_digest_disable",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res == nil {
		t.Fatal("nil disable result")
	}
	return res
}

func rdSectionHasAction(sec wire.Section, action string) bool {
	for _, it := range sec.Items {
		if it.Action != nil && it.Action.ID == action {
			return true
		}
	}
	return false
}

func rdActivate(t *testing.T, s *importer) {
	t.Helper()
	res := rdEnableAction(t, s)
	if !strings.Contains(res.Toast, "已开启") {
		t.Fatalf("enable action failed: %q", res.Toast)
	}
	if s.digest.fault {
		t.Fatalf("unexpected digest fault: %s", s.digest.faultMessage)
	}
	if s.digest.store == nil || !s.digest.store.Active() || !s.digest.enabled.Load() {
		t.Fatal("digest store not active")
	}
}

func rdObserve(t *testing.T, s *importer) {
	t.Helper()
	s.recordDigestObserveAndFeed()
	if s.digest.fault {
		t.Fatalf("unexpected digest fault: %s", s.digest.faultMessage)
	}
}

func rdRunAction(t *testing.T, s *importer) *wire.ActionResult {
	t.Helper()
	res, err := s.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "rayneo", Placement: "extension_page", UIVersion: 14, Action: "record_digest_run",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res == nil {
		t.Fatal("nil action result")
	}
	return res
}

func rdPromptHas(p wire.ModelCompleteParams, needle string) bool {
	for _, m := range p.Messages {
		if strings.Contains(m.Content, needle) {
			return true
		}
		for _, part := range m.Parts {
			if strings.Contains(part.Text, needle) {
				return true
			}
		}
	}
	return false
}

func rdContainsAll(hay string, needles ...string) bool {
	for _, n := range needles {
		if !strings.Contains(hay, n) {
			return false
		}
	}
	return true
}

func rdSetupTagDelivery(t *testing.T, s *importer, ref time.Time) (int64, string) {
	t.Helper()
	s.statusEnabled = true
	s.cfg.Gateway = true
	s.cfg.GatewayTagSetup = true
	s.cfg.GatewayTagRelease = false
	s.cfg.GatewayTaggedInbox = true
	s.cfg.Triage = "合成规则"
	if e := s.startOfficial(ref.Add(-2 * time.Hour)); e != nil {
		t.Fatalf("tag setup start failed: %v", e)
	}
	s.cfg.GatewayTagRelease = true
	if e := s.startOfficial(ref.Add(-time.Hour)); e != nil {
		t.Fatalf("tag release start failed: %v", e)
	}
	epoch, consent := s.contextStamp()
	if epoch <= 0 || consent == "" || !s.contextEnabled() {
		t.Fatalf("tag delivery not active: epoch=%d consent=%q enabled=%v", epoch, consent, s.contextEnabled())
	}
	// Consent alone does not establish the provider window. Confirm it through
	// the same successful poll as production before testing stamped records.
	page := syntheticPage("")
	page.Window = encode(gatewayWindow{From: ref.Add(-time.Hour).UnixMilli(), To: ref.Add(time.Hour).UnixMilli()})
	installPages(t, s, page)
	gateRun(t, s)
	return epoch, consent
}

func rdWriteRecordStamped(t *testing.T, s *importer, id string, clips ...line) {
	t.Helper()
	epoch, consent := s.contextStamp()
	r := gatewayRecord{Clips: map[string]gatewayClip{}}
	for _, x := range clips {
		x.Session = id
		x.Speaker = "unknown"
		c := gatewayClip{Row: x}
		if epoch > 0 && consent != "" && x.At > epoch {
			c.InboxEpoch = epoch
			c.InboxConsent = consent
		}
		r.Clips[x.Key] = c
	}
	if err := writePrivate(filepath.Join(s.gatewayBase(), id+".json"), r); err != nil {
		t.Fatal(err)
	}
}

func rdNewStampedRecord(t *testing.T, s *importer, raw string, texts []string, at time.Time) (string, []line) {
	t.Helper()
	id := rdRecordID(raw)
	var clips []line
	for i, text := range texts {
		key := rdClipKey(id, fmt.Sprintf("clip-%d", i))
		clips = append(clips, rdLine(key, text, at.Add(time.Duration(i)*time.Second)))
	}
	rdWriteRecordStamped(t, s, id, clips...)
	return id, clips
}

func rdRealGatewayThings(rows []wire.ConnectorInboxThing) []wire.ConnectorInboxThing {
	var out []wire.ConnectorInboxThing
	for _, x := range rows {
		if x.Kind == "rayneo_gateway" {
			out = append(out, x)
		}
	}
	return out
}

func TestRecordDigestIntegrationPageAndRestart(t *testing.T) {
	dir := t.TempDir()
	start := func() ext.Page {
		t.Helper()
		p := program()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:    encode(config{Gateway: true}),
			Extension: &wire.ExtensionInfo{DataDir: dir},
			Active:    map[string][]string{"ui": {"rayneo"}},
		}}
		if _, err := p.Init(t.Context(), in, nil); err != nil {
			t.Fatal(err)
		}
		return p.UI["rayneo"]
	}
	req := &ext.UIRequest{UIParams: wire.UIParams{Contribution: "rayneo", Placement: "extension_page", UIVersion: 14}}
	check := func(page ext.Page, key string) string {
		t.Helper()
		view, err := page.Render(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.Validate("View", view); err != nil {
			t.Fatal(err)
		}
		button := rdButtonByKey(view, key)
		if button == nil || button.Action.Confirm == "" {
			t.Fatalf("missing confirmed action %s", key)
		}
		return button.Action.ID
	}
	page := start()
	action := *req
	action.Action = check(page, "record-digest-enable")
	action.Placement = "nav_page"
	if _, err := page.Action(t.Context(), &action); err == nil {
		t.Fatal("accepted consent outside the extension page")
	}
	if _, err := os.Lstat(filepath.Join(dir, recordDigestDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("startup, render or refused consent wrote digest state")
	}
	action.Placement = req.Placement
	if _, err := page.Action(t.Context(), &action); err != nil {
		t.Fatal(err)
	}
	page = start()
	check(page, "record-digest-run")
	action.Action = check(page, "record-digest-disable")
	if _, err := page.Action(t.Context(), &action); err != nil {
		t.Fatal(err)
	}
	check(start(), "record-digest-enable")
}

func TestRecordDigestIntegrationConsentBoundaryAndFreshEpoch(t *testing.T) {
	s, hub, clock := rdDigestEnv(t)
	// Old switches alone never enable the digest feature.
	s.cfg.GatewayInbox, s.cfg.GatewayContextInbox = true, true
	s.cfg.GatewayTagSetup, s.cfg.GatewayTagRelease, s.cfg.GatewayTaggedInbox = true, true, true
	s.recordDigestStart()
	if _, err := os.Lstat(filepath.Join(s.dir, recordDigestDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("digest state created while feature off")
	}
	if sec, ok := s.recordDigestSection(nil); !ok || !rdSectionHasAction(sec, "record_digest_enable") || rdSectionHasAction(sec, "record_digest_run") || !rdSectionHasAction(sec, "record_digest_trial") {
		t.Fatalf("unexpected digest section while off: %+v", sec)
	}
	if ok, _ := s.recordDigestRunOnce(t.Context(), hub); ok || hub.callCount() != 0 {
		t.Fatal("digest ran while off")
	}

	// Fresh consent: existing committed clips are baselined as pre-consent and
	// never sent, even after a long quiet period.
	at := clock.now().Add(-30 * time.Minute)
	id, clips := rdNewRecord(t, s, "consent-record", []string{"同意前合成片段不应发送。"}, at)
	rdActivate(t, s)
	if s.digest.ledger.Records[id] == nil || len(s.digest.ledger.Records[id].Lines) != 1 {
		t.Fatal("activation did not baseline existing record")
	}
	since := s.digest.store.ConsentSince()
	if s.digest.ledger.Records[id].Lines[clips[0].Key].FirstAt != since {
		t.Fatal("pre-consent clip not baselined at consent boundary")
	}
	clock.add(20 * time.Minute)
	res := rdRunAction(t, s)
	if !strings.Contains(res.Toast, "没有到时") || hub.callCount() != 0 {
		t.Fatalf("pre-consent record was analyzed: toast=%q calls=%d", res.Toast, hub.callCount())
	}
	if got := s.inbox(time.UnixMilli(at.Add(30 * time.Minute).UnixMilli())); len(got.Things) != 0 {
		t.Fatalf("unexpected pre-consent inbox card: %+v", got.Things)
	}
	rdSetupTagDelivery(t, s, at)

	// A clip first observed after consent is eligible and only it is sent.
	clock.add(1 * time.Second)
	newKey := rdClipKey(id, "clip-new")
	newLine := rdLine(newKey, "同意后新合成片段可以整理。", at.Add(2*time.Second))
	rdWriteRecordStamped(t, s, id, append(clips, newLine)...)
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		if rdPromptHas(p, "同意前合成片段不应发送") || rdPromptHas(p, clips[0].Key) || !rdPromptHas(p, newKey) || !rdPromptHas(p, "同意后新合成片段可以整理") {
			t.Fatalf("wrong model input: %+v", p)
		}
		return rdProposalJSON(t, recordDigest{
			Title:   "合成记录摘要",
			Summary: digestFact{Text: "同意后新片段提到整理记录。", Evidence: []string{newKey}},
		}), nil
	}
	res = rdRunAction(t, s)
	if !strings.Contains(res.Toast, "已生成") || hub.callCount() != 1 {
		t.Fatalf("post-consent digest failed: %q calls=%d", res.Toast, hub.callCount())
	}
	now := at.Add(20 * time.Minute)
	got := s.inbox(now)
	real := rdRealGatewayThings(got.Things)
	if len(real) != 1 || real[0].Thread != recordDisplayThread(id) || strings.Contains(real[0].Context, "同意前合成片段不应发送") {
		t.Fatalf("unexpected post-consent inbox: %+v", got.Things)
	}

	// Disabling clears private state; re-enabling starts a new epoch and does
	// not send clips that existed before the new consent boundary.
	oldEpoch := s.digest.store.CurrentEpoch()
	if res := rdDisableAction(t, s); res.Toast == "" {
		t.Fatal("disable action returned no toast")
	}
	if _, err := os.Lstat(filepath.Join(s.dir, recordDigestDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("digest state retained after disabling")
	}
	if s.digest.enabled.Load() {
		t.Fatal("digest still enabled after disable")
	}
	rdActivate(t, s)
	_ = oldEpoch
	if len(s.digest.store.EligibleResults()) != 0 {
		t.Fatal("old digest results survived fresh re-enable")
	}
	clock.add(20 * time.Minute)
	res = rdRunAction(t, s)
	if hub.callCount() != 1 || !strings.Contains(res.Toast, "没有到时") {
		t.Fatalf("old post-consent clips resent after fresh consent: calls=%d toast=%q", hub.callCount(), res.Toast)
	}

	// A later newly observed clip is eligible in the new epoch; the prior clips
	// remain excluded.
	clock.add(1 * time.Second)
	newKey2 := rdClipKey(id, "clip-new-2")
	newLine2 := rdLine(newKey2, "重新同意后的第三段合成片段。", at.Add(3*time.Second))
	rdWriteRecordStamped(t, s, id, append(clips, newLine, newLine2)...)
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		if rdPromptHas(p, newKey) || rdPromptHas(p, newKey2) == false {
			t.Fatalf("wrong fresh-epoch model input: %+v", p)
		}
		return rdProposalJSON(t, recordDigest{
			Title:   "新同意摘要",
			Summary: digestFact{Text: "新同意后整理了另一段记录。", Evidence: []string{newKey2}},
		}), nil
	}
	res = rdRunAction(t, s)
	if !strings.Contains(res.Toast, "已生成") || hub.callCount() != 2 {
		t.Fatalf("fresh-epoch digest failed: %q calls=%d", res.Toast, hub.callCount())
	}
}

func TestRecordDigestIntegrationFeedSnapshotChangeDeleteAndReopen(t *testing.T) {
	s, hub, clock := rdDigestEnv(t)
	at := clock.now().Add(-20 * time.Minute)
	rdActivate(t, s)
	clock.add(time.Second)
	id, clips := rdNewRecord(t, s, "snapshot-record", []string{"第一段合成原文甲。", "第二段合成原文乙。"}, at)
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		return rdProposalJSON(t, recordDigest{
			Title:   "合成记录摘要",
			Summary: digestFact{Text: "记录包含两段合成原文。", Evidence: []string{clips[0].Key, clips[1].Key}},
		}), nil
	}
	res := rdRunAction(t, s)
	if !strings.Contains(res.Toast, "已生成") || len(s.digest.store.EligibleResults()) != 1 {
		t.Fatalf("initial digest failed: %q results=%d", res.Toast, len(s.digest.store.EligibleResults()))
	}

	// Authoritative change of one clip invalidates the old digest immediately.
	changed := clips[0]
	changed.Text = "第一段合成原文已更正。"
	rdWriteRecord(t, s, id, changed, clips[1])
	rdObserve(t, s)
	if got := s.digest.store.EligibleResults(); len(got) != 0 {
		t.Fatal("old digest survived changed snapshot")
	}
	if got := s.inbox(at.Add(30 * time.Minute)); len(got.Things) != 0 {
		t.Fatal("stale inbox card survived changed snapshot")
	}
	clock.add(16 * time.Minute)
	callsBefore := hub.callCount()
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		if rdPromptHas(p, "第一段合成原文甲") || !rdPromptHas(p, "第一段合成原文已更正") {
			t.Fatalf("model saw stale changed clip: %+v", p)
		}
		return rdProposalJSON(t, recordDigest{
			Title:   "更正记录摘要",
			Summary: digestFact{Text: "记录已更正为两段合成原文。", Evidence: []string{changed.Key, clips[1].Key}},
		}), nil
	}
	res = rdRunAction(t, s)
	if !strings.Contains(res.Toast, "已生成") || hub.callCount() != callsBefore+1 {
		t.Fatalf("changed digest failed: %q", res.Toast)
	}

	// Removing a clip is authoritative: FeedSnapshot removes it and the old
	// digest no longer displays.
	rdWriteRecord(t, s, id, changed)
	rdObserve(t, s)
	if len(s.digest.store.EligibleResults()) != 0 {
		t.Fatal("digest survived removed clip")
	}

	// Deleting the record removes its live digest, then a recreated record with
	// changed content takes the reclaimed tombstone Reopen path.
	if err := os.Remove(filepath.Join(s.gatewayBase(), id+".json")); err != nil {
		t.Fatal(err)
	}
	rdObserve(t, s)
	if len(s.digest.store.EligibleResults()) != 0 {
		t.Fatal("digest survived deleted record")
	}
	clock.add(1 * time.Second)
	recreatedKey := rdClipKey(id, "clip-recreated")
	recreated := rdLine(recreatedKey, "删除后重新出现的合成片段。", at.Add(5*time.Second))
	rdWriteRecord(t, s, id, recreated)
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	callsBefore = hub.callCount()
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		if !rdPromptHas(p, recreatedKey) {
			t.Fatalf("model missing recreated clip: %+v", p)
		}
		return rdProposalJSON(t, recordDigest{
			Title:   "重建记录摘要",
			Summary: digestFact{Text: "重建后包含一段合成片段。", Evidence: []string{recreatedKey}},
		}), nil
	}
	res = rdRunAction(t, s)
	if !strings.Contains(res.Toast, "已生成") || hub.callCount() != callsBefore+1 || len(s.digest.store.EligibleResults()) != 1 {
		t.Fatalf("recreated record failed: %q results=%d", res.Toast, len(s.digest.store.EligibleResults()))
	}
}

func TestRecordDigestIntegrationPrivacyAndMixedEvidenceBothRoutes(t *testing.T) {
	s, hub, clock := rdDigestEnv(t)
	z := zoneOf("Asia/Shanghai")
	day := todayInZone(z)
	base := day.Add(10 * time.Hour)
	s.portal.since = day.UnixMilli()
	rdActivate(t, s)
	rdSetupTagDelivery(t, s, base)
	clock.add(time.Second)
	id := rdRecordID("privacy-record")
	oldKey := rdClipKey(id, "old")
	safeKey := rdClipKey(id, "safe")
	corrKey := rdClipKey(id, "corr")
	splitLabelKey := rdClipKey(id, "split-label")
	splitValueKey := rdClipKey(id, "split-value")
	clips := []line{
		rdLine(oldKey, "原定周五发布合成版本。", base),
		rdLine(safeKey, "上午整理了合成记录。", base.Add(time.Second)),
		rdLine(corrKey, "发布改到周日，短信验证码是 438291。", base.Add(2*time.Second)),
		rdLine(splitLabelKey, "会议安排，密码是", base.Add(3*time.Second)),
		rdLine(splitValueKey, "BluePond987", base.Add(4*time.Second)),
	}
	rdWriteRecordStamped(t, s, id, clips...)
	rdObserve(t, s)

	dLines := make([]digestLine, 0, len(clips))
	for _, x := range clips {
		dLines = append(dLines, digestLine{ID: x.Key, Text: x.Text, At: x.At, End: x.End})
	}
	forbidden, err := recordModelForbiddenEvidenceIDs(dLines)
	if err != nil {
		t.Fatal(err)
	}
	wantForbidden := []string{corrKey, splitLabelKey, splitValueKey}
	slices.Sort(forbidden)
	slices.Sort(wantForbidden)
	if !slices.Equal(forbidden, wantForbidden) {
		t.Fatalf("forbidden=%v want %v", forbidden, wantForbidden)
	}
	clock.add(16 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		for _, secret := range []string{"438291", "BluePond987"} {
			if strings.Contains(fmt.Sprintf("%+v", p), secret) {
				t.Fatalf("secret %q sent to model", secret)
			}
		}
		if !strings.Contains(fmt.Sprintf("%+v", p), recordModelRedacted) {
			t.Fatal("model input missing redaction marker")
		}
		return rdProposalJSON(t, recordDigest{
			Title:   "合成记录摘要",
			Summary: digestFact{Text: "上午整理了合成记录。", Evidence: []string{safeKey}},
			Topics: []digestFact{
				{Text: "上午整理了合成记录。", Evidence: []string{safeKey}},
				{Text: "会议事项已安排。", Evidence: []string{splitLabelKey, splitValueKey}},
			},
			Decisions: []digestFact{
				{Text: "发布改到周日。", Evidence: []string{oldKey, corrKey}},
			},
		}), nil
	}
	res := rdRunAction(t, s)
	if !strings.Contains(res.Toast, "已生成") || hub.callCount() != 1 {
		t.Fatalf("privacy digest failed: %q calls=%d", res.Toast, hub.callCount())
	}

	// Inbox route: forbidden lines are excluded, mixed facts are suppressed as
	// a whole, and no secret or old-only quote survives.
	now := base.Add(20 * time.Minute)
	in := s.inbox(now)
	realIn := rdRealGatewayThings(in.Things)
	if len(realIn) != 1 {
		t.Fatalf("inbox things=%+v", in.Things)
	}
	card := realIn[0]
	if err := wire.Validate("ConnectorInboxThing", card); err != nil {
		t.Fatal(err)
	}
	cardText := card.Title + "\n" + card.Preview + "\n" + card.Context
	for _, banned := range []string{"发布改到周日", "会议事项已安排", "原定周五发布", "438291", "BluePond987", "短信验证码", "密码是"} {
		if strings.Contains(cardText, banned) {
			t.Fatalf("inbox card leaked dropped/forbidden content %q: %s", banned, cardText)
		}
	}
	if !strings.Contains(cardText, "上午整理了合成记录") {
		t.Fatalf("inbox card missing safe fact: %s", cardText)
	}

	// Journal route uses the same ordered snapshot and whole-fact suppression.
	dayView := journalCall(t, s, "android", "", "date", map[string]string{"date": day.Format(time.DateOnly)})
	detail := journalCall(t, s, "android", jump(t, dayView, "detail"), "", nil)
	text := rdDigestJournalText(detail)
	for _, banned := range []string{"发布改到周日", "会议事项已安排", "原定周五发布", "438291", "BluePond987", "短信验证码", "密码是"} {
		if strings.Contains(text, banned) {
			t.Fatalf("journal digest leaked dropped/forbidden content %q: %s", banned, text)
		}
	}
	if !rdContainsAll(text, "记录摘要", "上午整理了合成记录") {
		t.Fatalf("journal missing safe digest content: %s", text)
	}
	if _, ok := pushState(detail, "raw"); !ok {
		t.Fatal("journal digest page lost raw navigation")
	}
}

func TestRecordDigestIntegrationDayListReadsStoredTitles(t *testing.T) {
	for _, count := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("chaptered=%d", count), func(t *testing.T) {
			s, hub, clock := rdDigestEnv(t)
			day := todayInZone(zoneOf("Asia/Shanghai"))
			s.portal.since = day.UnixMilli()
			rdActivate(t, s)
			clock.add(time.Second)
			digests := make(map[string]recordDigest)
			var ids []string
			for i := 0; i < max(1, count); i++ {
				id, clips := rdNewRecord(t, s, fmt.Sprintf("day-title-%d", i), []string{"先核对时间。", "回归测试结果已整理。"}, day.Add(time.Duration(10+i)*time.Hour))
				keys := []string{clips[0].Key, clips[1].Key}
				d := recordDigest{Title: fmt.Sprintf("版本验收进度%d", i+1), Summary: digestFact{Text: "已整理回归测试结果。", Evidence: keys}}
				if count > 0 {
					d.Chapters = []recordChapter{{Title: "回归测试", Summary: d.Summary.Text, StartID: keys[0], EndID: keys[1], Evidence: keys}}
				}
				digests[id] = d
				ids = append(ids, id)
			}
			rdObserve(t, s)
			clock.add(16 * time.Minute)
			store := s.digest.store
			for range digests {
				claim := recordStateTestClaim(t, store)
				recordStateTestComplete(t, store, claim, digests[claim.RecordKey])
			}

			for _, platform := range []string{"android", "web", "ios", "mac"} {
				t.Run(platform, func(t *testing.T) {
					// journalCall checks wire.CheckView and the serialized view.
					v := journalCall(t, s, platform, "", "", nil)
					if len(v.Sections) < 2 || v.Sections[len(v.Sections)-1].Key != "manage" {
						t.Fatal("missing day list or trailing management section")
					}
					for i, id := range ids {
						want := digests[id].Title
						if platform != "android" {
							want = fmt.Sprintf("%02d:00    %s", 10+i, want)
						}
						row := rdButtonByKey(v, timeKey(id, i)+"-topic")
						if row == nil || row.Title != want {
							t.Fatalf("missing original session row titled %q", want)
						}
					}
					if hub.callCount() != 0 {
						t.Fatalf("browsing the day list made %d model calls", hub.callCount())
					}
					head := slices.IndexFunc(v.Sections, func(sec wire.Section) bool { return sec.Title == "智记时间线" })
					if count == 0 {
						if head != -1 {
							t.Fatal("unexpected timeline without chapters")
						}
						return
					}
					if head < 0 || head+2 != len(v.Sections)-1 || len(v.Sections[head].Items) != 1 || v.Sections[head].Items[0].Text == "" {
						t.Fatal("missing timeline header, note or day section before management")
					}
					items := v.Sections[head+1].Items
					if len(items) != 2*count {
						t.Fatalf("timeline has %d items, want %d time/card pairs", len(items), count)
					}
					for i := 0; i < len(items); i += 2 {
						stamp, card := items[i], items[i+1]
						if stamp.Type != "text" || stamp.Text == "" || !strings.HasSuffix(stamp.Key, "-time") ||
							card.Type != "row" || !strings.HasSuffix(card.Key, "-row") || card.Badge != nil ||
							card.Action == nil || card.Action.ID != "detail" || !strings.Contains(card.Subtitle, "1 章") ||
							card.Title != digests[ids[i/2]].Title {
							t.Fatalf("damaged timeline pair %d: %q, %q, %q", i/2, stamp.Text, card.Title, card.Subtitle)
						}
						t.Logf("%s | %s | %s | %s | action=%s | model calls=%d", v.Sections[head].Title, stamp.Text, card.Title, card.Subtitle, card.Action.ID, hub.callCount())
					}
				})
			}
		})
	}
}

func TestRecordDigestModelCallBudget(t *testing.T) {
	hub := &rdModelHub{reply: func(_ int, p wire.ModelCompleteParams) (string, error) {
		if p.MaxTokens != 8192 || p.TimeoutSeconds != 90 {
			t.Fatalf("model request budget: tokens=%d, timeout=%d", p.MaxTokens, p.TimeoutSeconds)
		}
		return "{}", nil
	}}
	if _, err := newRecordDigestCall(hub)(t.Context(), recordModelInstructions+recordModelDataMarker+"{}"); err != nil {
		t.Fatal(err)
	}
}

func TestFitJournalTopicWithoutBadge(t *testing.T) {
	v := &wire.View{Filter: &wire.Filter{}, Sections: []wire.Section{{Items: []wire.Component{
		{Type: "text", Key: "session-time", Text: "10:00"},
		{Type: "row", Key: "session-topic", Title: "验收", Subtitle: "2 条原文", Action: nav("detail", "会话详情", readerState{})},
	}}}}
	fitJournal(v, "web")
	items := v.Sections[0].Items
	if len(items) != 1 || items[0].Title != "10:00    验收" || items[0].Subtitle != "2 条原文" {
		t.Fatal("badge-free day topic did not retain its title and subtitle")
	}
}

func TestRecordDigestIntegrationJournalPaginationReachable(t *testing.T) {
	s, hub, clock := rdDigestEnv(t)
	z := zoneOf("Asia/Shanghai")
	day := todayInZone(z)
	base := day.Add(10 * time.Hour)
	s.portal.since = day.UnixMilli()
	rdActivate(t, s)
	clock.add(time.Second)
	_, clips := rdNewRecord(t, s, "pagination-record", []string{"今天整理了合成记录第一段。", "今天整理了合成记录第二段。"}, base)
	rdObserve(t, s)
	keys := []string{clips[0].Key, clips[1].Key}
	topics := make([]digestFact, 0, 45)
	for i := 0; i < 45; i++ {
		topics = append(topics, digestFact{
			Text:     fmt.Sprintf("话题要点第%02d项：整理合成记录。", i),
			Evidence: []string{keys[i%2]},
		})
	}
	clock.add(16 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		return rdProposalJSON(t, recordDigest{
			Title:   "分页合成摘要",
			Summary: digestFact{Text: "今天整理了两段合成记录。", Evidence: keys},
			Topics:  topics,
		}), nil
	}
	res := rdRunAction(t, s)
	if !strings.Contains(res.Toast, "已生成") {
		t.Fatalf("digest failed: %q", res.Toast)
	}
	dayView := journalCall(t, s, "android", "", "date", map[string]string{"date": day.Format(time.DateOnly)})
	page := journalCall(t, s, "android", jump(t, dayView, "detail"), "", nil)
	seen := map[int]bool{}
	var pages []string
	for i := 0; i < 10; i++ {
		txt := allText(page)
		if !strings.Contains(txt, "记录摘要") {
			t.Fatalf("page %d missing digest sections: %s", i+1, txt)
		}
		for k := 0; k < 45; k++ {
			needle := fmt.Sprintf("话题要点第%02d项", k)
			if strings.Contains(txt, needle) {
				if seen[k] {
					t.Fatalf("topic %d repeated across pages", k)
				}
				seen[k] = true
			}
		}
		pages = append(pages, txt)
		if next := rdButtonByKey(page, "rd-digest-next"); next != nil {
			page = journalCall(t, s, "android", page.State, next.Action.ID, nil)
			continue
		}
		break
	}
	if len(pages) < 2 {
		t.Fatalf("pagination not reachable: pages=%d", len(pages))
	}
	for k := 0; k < 45; k++ {
		if !seen[k] {
			t.Fatalf("topic %d missing from all pages", k)
		}
	}
	// Previous navigation returns to the prior page and carries the truthful raw link.
	prev := rdButtonByKey(page, "rd-digest-prev")
	if prev == nil {
		t.Fatal("last page missing previous button")
	}
	back := journalCall(t, s, "android", page.State, prev.Action.ID, nil)
	if !strings.Contains(allText(back), "第 2/") {
		t.Fatalf("previous page navigation wrong: %s", allText(back))
	}
	if _, ok := pushState(back, "raw"); !ok {
		t.Fatal("paged journal page missing raw navigation")
	}
	if strings.Contains(allText(back), "438291") {
		t.Fatal("unexpected synthetic secret")
	}
}

func rdDigestJournalText(v *wire.View) string {
	var b strings.Builder
	started := false
	for _, sec := range v.Sections {
		if strings.HasPrefix(sec.Title, "记录摘要 · ") {
			started = true
		}
		if !started {
			continue
		}
		b.WriteString(sec.Title)
		b.WriteByte('\n')
		b.WriteString(sec.Footer)
		b.WriteByte('\n')
		for _, c := range sec.Items {
			b.WriteString(c.Text)
			b.WriteByte('\n')
			b.WriteString(c.Title)
			b.WriteByte('\n')
			b.WriteString(c.Subtitle)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func rdButtonByKey(v *wire.View, key string) *wire.Component {
	for si := range v.Sections {
		for ci := range v.Sections[si].Items {
			c := &v.Sections[si].Items[ci]
			if c.Key == key && c.Action != nil {
				return c
			}
		}
	}
	return nil
}

func TestRecordDigestIntegrationModelFailureRecoveryAndTrialIsolation(t *testing.T) {
	s, hub, clock := rdDigestEnv(t)
	at := clock.now().Add(-20 * time.Minute)
	rdActivate(t, s)
	clock.add(time.Second)
	_, clips := rdNewRecord(t, s, "recovery-record", []string{"合成原文用于失败恢复测试。"}, at)
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		return "", errors.New("synthetic model failure " + clips[0].Key)
	}
	res := rdRunAction(t, s)
	if !strings.Contains(res.Toast, "未能生成摘要") || strings.Contains(res.Toast, "合成原文") || strings.Contains(res.Toast, clips[0].Key) {
		t.Fatalf("unsafe failure toast: %q", res.Toast)
	}
	if hub.callCount() != 1 || len(s.digest.store.EligibleResults()) != 0 {
		t.Fatal("failure path did not stay failed closed")
	}
	// Default retry delay is 1 minute; the next bounded run recovers.
	clock.add(2 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		return rdProposalJSON(t, recordDigest{
			Title:   "恢复后的摘要",
			Summary: digestFact{Text: "失败后恢复生成合成摘要。", Evidence: []string{clips[0].Key}},
		}), nil
	}
	res = rdRunAction(t, s)
	if !strings.Contains(res.Toast, "已生成") || hub.callCount() != 2 || len(s.digest.store.EligibleResults()) != 1 {
		t.Fatalf("recovery failed: %q calls=%d results=%d", res.Toast, hub.callCount(), len(s.digest.store.EligibleResults()))
	}

	// Historical trial is explicit, isolated, and never automatic: the default
	// page only shows a confirmed button and no model call happens until the
	// bounded action is invoked.
	before := hub.callCount()
	if sec, ok := s.recordDigestSection(nil); !ok || !rdSectionHasAction(sec, "record_digest_trial") {
		t.Fatalf("trial action not exposed with confirmation: %+v", sec)
	}
	if hub.callCount() != before {
		t.Fatal("render triggered model call")
	}

	// Fresh isolated directory with only oversized historical records.
	sTrial, baseTrial, _ := gateSetup(t)
	hubTrial := &rdModelHub{gatewayHub: baseTrial}
	sTrial.host = hubTrial
	sTrial.models = true
	sTrial.portal.since = time.Now().Add(-48 * time.Hour).UnixMilli()
	trialAt := time.Now().Add(-2 * time.Hour)
	// 65 clips exceeds the 64-clip trial cap.
	var tooMany []line
	tooManyID := rdRecordID("trial-too-many")
	for i := 0; i < 65; i++ {
		tooMany = append(tooMany, rdLine(rdClipKey(tooManyID, fmt.Sprintf("c-%d", i)), "短合成片段。", trialAt.Add(time.Duration(i)*time.Second)))
	}
	rdWriteRecord(t, sTrial, tooManyID, tooMany...)
	// One long clip exceeds the serialized 16 KiB trial cap.
	longID := rdRecordID("trial-too-long")
	longText := strings.Repeat("长", 6000) // >16 KiB UTF-8
	rdWriteRecord(t, sTrial, longID, rdLine(rdClipKey(longID, "long"), longText, trialAt))
	resTrial, err := sTrial.recordDigestAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "rayneo", Placement: "extension_page", Action: "record_digest_trial"}})
	if err != nil || resTrial == nil || !strings.Contains(resTrial.Toast, "没有符合历史试用上限") || hubTrial.callCount() != 0 {
		t.Fatalf("oversized trial not refused before model: %+v calls=%d err=%v", resTrial, hubTrial.callCount(), err)
	}
	if _, err := os.Lstat(filepath.Join(sTrial.dir, recordDigestDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("trial created digest state")
	}
	// Add one bounded record within both limits: it is selected deterministically
	// and uses exactly one model call, without creating digest state.
	smallAt := trialAt.Add(10 * time.Second)
	smallID, smallClips := rdNewRecord(t, sTrial, "trial-small", []string{"历史合成试用片段，仅本次显示。"}, smallAt)
	hubTrial.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		if !rdPromptHas(p, smallClips[0].Key) || rdPromptHas(p, longID) {
			t.Fatalf("trial model input wrong: %+v", p)
		}
		return rdProposalJSON(t, recordDigest{
			Title:   "试用合成摘要",
			Summary: digestFact{Text: "历史试用整理了一段合成片段。", Evidence: []string{smallClips[0].Key}},
		}), nil
	}
	resTrial, err = sTrial.recordDigestAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "rayneo", Placement: "extension_page", Action: "record_digest_trial", TZ: "Asia/Shanghai"}})
	if err != nil || resTrial == nil || resTrial.View == nil {
		t.Fatalf("trial failed: %+v err=%v", resTrial, err)
	}
	if err := wire.Validate("ActionResult", resTrial); err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(resTrial.View); err != nil {
		t.Fatal(err)
	}
	viewText := allText(resTrial.View)
	if !strings.Contains(viewText, "历史记录试用（未保存）") || !strings.Contains(viewText, "仅本次内存显示") || !strings.Contains(viewText, "历史试用整理了一段合成片段") {
		t.Fatalf("trial view missing disclosure/content: %s", viewText)
	}
	if hubTrial.callCount() != 1 {
		t.Fatalf("trial model calls=%d want 1", hubTrial.callCount())
	}
	if _, err := os.Lstat(filepath.Join(sTrial.dir, recordDigestDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("trial wrote digest state")
	}
	if len(sTrial.inbox(time.Now()).Things) != 0 {
		t.Fatal("trial produced inbox content")
	}
	_ = smallID
}

func rdRunHistoricalFallback(t *testing.T, texts []string) (recordDigest, []line) {
	t.Helper()
	s, hub, clock := rdDigestEnv(t)
	at := clock.now().Add(-20 * time.Minute)
	rdActivate(t, s)
	clock.add(time.Second)
	_, clips := rdNewRecord(t, s, "historical-fallback", texts, at)
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	hub.reply = func(int, wire.ModelCompleteParams) (string, error) {
		return "", errors.New("synthetic final model timeout")
	}
	for attempt := 1; attempt <= 3; attempt++ {
		res := rdRunAction(t, s)
		if attempt < 3 {
			if !strings.Contains(res.Toast, "未能生成摘要") || len(s.digest.store.EligibleResults()) != 0 {
				t.Fatalf("attempt %d did not remain fail-closed: toast=%q results=%d", attempt, res.Toast, len(s.digest.store.EligibleResults()))
			}
			clock.add(2 * time.Minute)
			continue
		}
		if !strings.Contains(res.Toast, "本地分段摘要") {
			t.Fatalf("final attempt did not use local fallback: %q", res.Toast)
		}
	}
	if hub.callCount() != 3 {
		t.Fatalf("model calls=%d want 3 bounded attempts", hub.callCount())
	}
	results := s.digest.store.EligibleResults()
	if len(results) != 1 {
		t.Fatalf("fallback result count=%d want 1", len(results))
	}
	return results[0].Digest, clips
}

func TestRecordDigestIntegrationHistoricalFallbackAfterFinalModelFailure(t *testing.T) {
	d, clips := rdRunHistoricalFallback(t, []string{
		"讨论项目立项和范围。",
		"记录测试计划与离线回归。",
		"安排发布包和校验文件。",
		"记录收尾验收和章节顺序。",
	})
	if d.Title == "" || d.Summary.Text == "" || len(d.Chapters) == 0 || len(d.Decisions) != 0 || len(d.Followups) != 0 {
		t.Fatalf("fallback digest shape is unsafe: %+v", d)
	}
	if len(d.Chapters[0].Evidence) == 0 || d.Chapters[0].StartID != clips[0].Key || d.Chapters[len(d.Chapters)-1].EndID != clips[len(clips)-1].Key {
		t.Fatalf("fallback chapters do not cover the safe record: %+v", d.Chapters)
	}
	serialized, err := json.Marshal(d)
	if err != nil || strings.Contains(string(serialized), "密码") || strings.Contains(string(serialized), "令牌") || strings.Contains(string(serialized), "synthetic") {
		t.Fatalf("fallback digest contains unsafe content: %s", serialized)
	}
}

func TestRecordDigestIntegrationHistoricalFallbackRedactedBoundaries(t *testing.T) {
	d, clips := rdRunHistoricalFallback(t, []string{
		"短信验证码是 438291。", "测试结果等待复核。", "密码是 BluePond987。",
	})
	if d.Title == "" || d.Summary.Text == "" || len(d.Chapters) != 0 || !slices.Equal(d.Summary.Evidence, []string{clips[1].Key}) {
		t.Fatalf("expected a chapterless digest citing only the safe clip: %+v", d)
	}
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"438291", "BluePond987", clips[0].Key, clips[2].Key} {
		if strings.Contains(string(data), banned) {
			t.Fatal("stored fallback contains a credential or forbidden clip ID")
		}
	}
}

func TestRecordDigestIntegrationHistoricalFallbackAttribution(t *testing.T) {
	d, _ := rdRunHistoricalFallback(t, []string{"同事说明天提交方案。", "同事说明天提交方案。", "同事说明天提交方案。"})
	check := func(title, summary string) {
		t.Helper()
		if _, err := recordModelCheckOutputText(title, recordModelMaxTitleRunes, true, nil); err != nil {
			t.Fatalf("unsafe fallback title %q", title)
		}
		if _, err := recordModelCheckOutputText(summary, recordModelMaxFactRunes, false, nil); err != nil {
			t.Fatalf("unsafe fallback summary %q", summary)
		}
	}
	check(d.Title, d.Summary.Text)
	if len(d.Chapters) == 0 {
		t.Fatal("missing safe chapter replacement")
	}
	for _, chapter := range d.Chapters {
		check(chapter.Title, chapter.Summary)
	}
}

func TestRecordDigestHistoricalFallbackRechecksNeutralText(t *testing.T) {
	lines := []digestLine{{ID: "clip-1", Text: "同事负责方案。", At: 60000, End: 120000}}
	d, ok := recordDigestHistoricalFallback(lines)
	if !ok || len(d.Chapters) != 1 || d.Chapters[0].Title != "片段回顾 · 00:01" || d.Chapters[0].Summary != "该时段覆盖 00:01 至 00:02，原文可展开查看。" {
		t.Fatalf("unsafe attribution did not fall back to time labels: %+v", d)
	}
	if _, ok := recordDigestHistoricalFallbackWithSecrets(lines, []string{"该时段覆盖"}); ok {
		t.Fatal("accepted replacement chapter containing a known secret")
	}
	d, ok = recordDigestHistoricalFallbackWithSecrets(lines, []string{"记录主要围绕"})
	if !ok || d.Title != "全天智记回顾" || d.Summary.Text != "记录已按时间整理，原文可展开查看。" {
		t.Fatalf("unsafe summary did not replace both record fields: %+v", d)
	}
	if _, ok := recordDigestHistoricalFallbackWithSecrets(lines, []string{"记录主要围绕", "全天智记回顾"}); ok {
		t.Fatal("accepted replacement digest containing a known secret")
	}
}

func TestRecordDigestFallbackErrorCategoriesRemainFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "deadline", err: context.DeadlineExceeded, want: true},
		{name: "model call", err: errRecordModelCall, want: true},
		{name: "budget", err: errRecordModelBudget, want: true},
		{name: "output", err: errRecordModelOutput, want: true},
		{name: "canceled", err: context.Canceled, want: false},
		{name: "credential", err: errRecordModelCredential, want: false},
		{name: "input", err: errRecordModelInput, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := recordDigestFallbackEligibleError(tc.err); got != tc.want {
				t.Fatalf("eligible=%v want %v for %v", got, tc.want, tc.err)
			}
		})
	}
}

func TestRecordDigestIntegrationInboxStabilityMonotonicAndDuplicateSuppression(t *testing.T) {
	s, hub, clock := rdDigestEnv(t)
	at := clock.now().Add(-30 * time.Minute)
	rdActivate(t, s)
	rdSetupTagDelivery(t, s, at)
	clock.add(time.Second)
	id, clips := rdNewStampedRecord(t, s, "inbox-record", []string{"第一段合成原文。", "第二段合成原文。"}, at)
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		return rdProposalJSON(t, recordDigest{
			Title:   "稳定卡片摘要",
			Summary: digestFact{Text: "记录包含两段合成原文。", Evidence: []string{clips[0].Key, clips[1].Key}},
		}), nil
	}
	if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") {
		t.Fatalf("digest failed: %q", res.Toast)
	}
	now := at.Add(10 * time.Minute)
	first := s.inbox(now)
	second := s.inbox(now)
	firstReal, secondReal := rdRealGatewayThings(first.Things), rdRealGatewayThings(second.Things)
	if len(firstReal) != 1 || len(secondReal) != 1 {
		t.Fatalf("inbox count first=%d second=%d", len(firstReal), len(secondReal))
	}
	c1, c2 := firstReal[0], secondReal[0]
	if c1.Thread == "" || c1.Thread != c2.Thread || c1.Last != c2.Last || !c1.At.Equal(c2.At) {
		t.Fatalf("card not stable: %+v vs %+v", c1, c2)
	}
	if !c1.At.Equal(time.UnixMilli(clips[1].At).UTC()) {
		t.Fatalf("card At=%s want truthful max source time %s", c1.At, time.UnixMilli(clips[1].At).UTC())
	}
	if err := wire.Validate("ConnectorInboxThing", c1); err != nil {
		t.Fatal(err)
	}
	if c1.CanReply || c1.URL != "" || c1.OpenURL != "" || c1.OwnerAssigned || c1.OwnerPromise != nil || c1.Tier != "" || c1.Label != "雷鸟官方智记" || c1.Sender != "说话人未知" || c1.Kind != "rayneo_gateway" {
		t.Fatalf("unsafe card fields: %+v", c1)
	}
	if len(c1.Tags) != 1 || c1.Tags[0].Key != wire.ConnectorTagKeyChat || c1.Tags[0].Value != officialFeedTagValue {
		t.Fatalf("card tags=%+v", c1.Tags)
	}

	// Duplicate official/context/setup threads: digest suppresses legacy/context
	// rows for the same record and keeps unrelated setup/manual rows.
	out := wire.ConnectorCollectResult{Things: []wire.ConnectorInboxThing{
		{Thread: recordDigestLegacyThread(id), Last: "legacy"},
		{Thread: recordDigestContextThread(id), Last: "context"},
		{Thread: "rng-setup", Last: "setup"},
		{Thread: c1.Thread, Last: c1.Last},
	}}
	merged := s.recordDigestAppendInbox(out, now)
	if len(merged.Things) != 2 || merged.Things[0].Thread != "rng-setup" || merged.Things[1].Thread != c1.Thread {
		t.Fatalf("duplicate suppression wrong: %+v", merged.Things)
	}

	// Newer source content update: same thread, new Last, truthful later At.
	clock.add(1 * time.Second)
	newKey := rdClipKey(id, "clip-newer")
	newer := rdLine(newKey, "第三段更新的合成原文。", at.Add(20*time.Minute))
	rdObserveAfterWrite := func() {
		rdWriteRecordStamped(t, s, id, append(clips, newer)...)
		rdObserve(t, s)
	}
	rdObserveAfterWrite()
	clock.add(16 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		return rdProposalJSON(t, recordDigest{
			Title:   "更新后的摘要",
			Summary: digestFact{Text: "更新后包含第三段合成原文。", Evidence: []string{newKey}},
		}), nil
	}
	if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") {
		t.Fatalf("update digest failed: %q", res.Toast)
	}
	now2 := at.Add(40 * time.Minute)
	updated := s.inbox(now2)
	updatedReal := rdRealGatewayThings(updated.Things)
	if len(updatedReal) != 1 {
		t.Fatalf("updated inbox=%+v", updated.Things)
	}
	u := updatedReal[0]
	if u.Thread != c1.Thread || u.Last == c1.Last || !u.At.Equal(time.UnixMilli(newer.At).UTC()) || u.At.Before(c1.At) {
		t.Fatalf("update semantics wrong: old=%+v new=%+v", c1, u)
	}

	// A subsequent digest update whose displayed evidence is older must not
	// regress the host-facing update timestamp, while the quote keeps the
	// truthful original source time.
	clock.add(1 * time.Second)
	rdWriteRecordStamped(t, s, id, clips...)
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		return rdProposalJSON(t, recordDigest{
			Title:   "回退证据摘要",
			Summary: digestFact{Text: "摘要仅引用较早的合成原文。", Evidence: []string{clips[0].Key}},
		}), nil
	}
	if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") {
		t.Fatalf("rollback digest failed: %q", res.Toast)
	}
	now3 := at.Add(80 * time.Minute)
	rolled := s.inbox(now3)
	rolledReal := rdRealGatewayThings(rolled.Things)
	if len(rolledReal) != 1 {
		t.Fatalf("rolled inbox=%+v", rolled.Things)
	}
	r := rolledReal[0]
	if r.Thread != c1.Thread || r.Last == u.Last || r.At.Before(u.At) {
		t.Fatalf("inbox time regressed or Last stuck: prev=%+v next=%+v", u, r)
	}
	if !strings.Contains(r.Context, "第一段合成原文。") {
		t.Fatalf("rolled card lost truthful source quote: %s", r.Context)
	}
}

func TestRecordDigestIntegrationGatewaySyncHookAndNoModelOnInbox(t *testing.T) {
	s, hub, clock := rdDigestEnv(t)
	at := clock.now().Add(-20 * time.Minute)
	rdActivate(t, s)
	rdSetupTagDelivery(t, s, at)
	clock.add(time.Second)
	_, clips := rdNewStampedRecord(t, s, "sync-hook-record", []string{"同步钩子合成原文。"}, at)
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	installPages(t, s, syntheticPage(""))
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		if !rdPromptHas(p, clips[0].Key) {
			t.Fatalf("sync-hook model input missing clip: %+v", p)
		}
		return rdProposalJSON(t, recordDigest{
			Title:   "同步钩子摘要",
			Summary: digestFact{Text: "同步后生成了一段合成摘要。", Evidence: []string{clips[0].Key}},
		}), nil
	}
	if _, err := s.gatewayScheduled(t.Context(), nil, wire.ScheduleRunParams{}); err != nil {
		t.Fatal(err)
	}
	if hub.callCount() != 1 || len(s.digest.store.EligibleResults()) != 1 {
		t.Fatalf("sync hook did not process due record: calls=%d results=%d", hub.callCount(), len(s.digest.store.EligibleResults()))
	}
	now := at.Add(30 * time.Minute)
	before := hub.callCount()
	v1 := s.inbox(now)
	v2 := s.inbox(now)
	if hub.callCount() != before {
		t.Fatal("inbox collect called model")
	}
	v1Real, v2Real := rdRealGatewayThings(v1.Things), rdRealGatewayThings(v2.Things)
	if len(v1Real) != 1 || len(v2Real) != 1 || v1Real[0].Thread != v2Real[0].Thread || v1Real[0].Last != v2Real[0].Last {
		t.Fatalf("sync-hook inbox unstable: %+v / %+v", v1.Things, v2.Things)
	}
}

func TestRecordDigestIntegrationRestartKeepsConsentAndLedger(t *testing.T) {
	s, hub, clock := rdDigestEnv(t)
	at := clock.now().Add(-30 * time.Minute)
	preID, preClips := rdNewRecord(t, s, "restart-record", []string{"重启前已存在的合成片段。"}, at)
	rdActivate(t, s)
	clock.add(time.Second)
	postKey := rdClipKey(preID, "post")
	post := rdLine(postKey, "启动后新观察到的合成片段。", at.Add(time.Second))
	rdWriteRecord(t, s, preID, append(preClips, post)...)
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		return rdProposalJSON(t, recordDigest{
			Title:   "重启前摘要",
			Summary: digestFact{Text: "新观察片段整理出摘要。", Evidence: []string{postKey}},
		}), nil
	}
	if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") {
		t.Fatalf("pre-restart digest failed: %q", res.Toast)
	}
	epoch := s.digest.store.CurrentEpoch()
	since := s.digest.store.ConsentSince()

	s2, base2, _ := gateSetup(t)
	s2.dir = s.dir
	s2.digest.now = clock.now
	s2.portal.kb = true
	s2.portal.client = s.portal.client
	s2.portal.since = s.portal.since
	s2.cfg = s.cfg
	s2.models = true
	hub2 := &rdModelHub{gatewayHub: base2}
	s2.host = hub2
	s2.recordDigestStart()
	if s2.digest.fault || s2.digest.store == nil || !s2.digest.store.Active() {
		t.Fatalf("restart failed to reopen state: %s", s2.digest.faultMessage)
	}
	if s2.digest.store.CurrentEpoch() != epoch || s2.digest.store.ConsentSince() != since {
		t.Fatal("restart changed consent epoch/boundary")
	}
	if len(s2.digest.store.EligibleResults()) != 1 {
		t.Fatal("restart lost completed digest")
	}
	snap, ok := func() ([]digestLine, bool) {
		s2.digest.Lock()
		defer s2.digest.Unlock()
		return s2.recordDigestSnapshotLocked(preID)
	}()
	if !ok || len(snap) != 1 || snap[0].ID != postKey {
		t.Fatalf("restart snapshot wrong: ok=%v lines=%+v", ok, snap)
	}
	// New post-restart clip remains eligible under the preserved consent, while
	// the pre-consent clip stays excluded from the model input.
	clock.add(2 * time.Second)
	newKey := rdClipKey(preID, "after-restart")
	newLine := rdLine(newKey, "重启后追加的合成片段。", at.Add(3*time.Second))
	rdWriteRecord(t, s2, preID, append(preClips, post, newLine)...)
	s2.recordDigestObserveAndFeed()
	clock.add(16 * time.Minute)
	callsBefore := hub2.callCount()
	hub2.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		if rdPromptHas(p, preClips[0].Key) || !rdPromptHas(p, postKey) || !rdPromptHas(p, newKey) {
			t.Fatalf("post-restart model input wrong: %+v", p)
		}
		return rdProposalJSON(t, recordDigest{
			Title:   "重启后摘要",
			Summary: digestFact{Text: "重启后追加片段已整理。", Evidence: []string{newKey}},
		}), nil
	}
	res, err := s2.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "rayneo", Placement: "extension_page", UIVersion: 14, Action: "record_digest_run"}})
	if err != nil || res == nil || !strings.Contains(res.Toast, "已生成") || hub2.callCount() != callsBefore+1 {
		t.Fatalf("post-restart digest failed: %+v calls=%d err=%v", res, hub2.callCount(), err)
	}
}

func TestRecordDigestIntegrationCorruptStateFailsClosed(t *testing.T) {
	s, hub, clock := rdDigestEnv(t)
	at := clock.now().Add(-10 * time.Minute)
	rdActivate(t, s)
	clock.add(time.Second)
	id, clips := rdNewRecord(t, s, "corrupt-record", []string{"损坏测试合成原文。"}, at)
	rdObserve(t, s)
	// Corrupt the observation ledger and reload a fresh importer over the same dir.
	ledgerPath := filepath.Join(s.dir, recordDigestDirName, recordDigestLedgerName)
	if err := os.WriteFile(ledgerPath, []byte(`{"version":1,"epoch":1,"records":{"x":{"lines":{}},"extra":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s2, _, _ := gateSetup(t)
	s2.dir = s.dir
	s2.digest.now = clock.now
	s2.cfg = s.cfg
	s2.models = true
	hub2 := &rdModelHub{gatewayHub: hub.gatewayHub}
	s2.host = hub2
	clock.add(16 * time.Minute)
	s2.recordDigestStart()
	if !s2.digest.fault || s2.digest.store != nil {
		t.Fatal("corrupt ledger did not fail closed")
	}
	ok, note := s2.recordDigestRunOnce(t.Context(), hub2)
	if ok || hub2.callCount() != 0 || !strings.Contains(note, "未调用模型") || strings.Contains(note, "损坏测试") || strings.Contains(note, clips[0].Key) {
		t.Fatalf("corrupt state model gate wrong: ok=%v note=%q calls=%d", ok, note, hub2.callCount())
	}
	if got := s2.inbox(at.Add(30 * time.Minute)); len(got.Things) != 0 {
		t.Fatalf("corrupt state emitted inbox: %+v", got.Things)
	}
	// Official raw record remains intact and readable.
	if _, found, err := loadGatewayRecord(filepath.Join(s2.gatewayBase(), id+".json"), id); err != nil || !found {
		t.Fatalf("official raw record damaged: found=%v err=%v", found, err)
	}
	if _, ok := s2.recordDigestDisplayInputFor(id); ok {
		t.Fatal("display input available after fault")
	}
}

func TestRecordDigestIntegrationManifestDisclosureAndGates(t *testing.T) {
	var meta struct {
		Version       string `json:"version"`
		Description   string `json:"description"`
		Configuration struct {
			Properties map[string]struct {
				Type        string `json:"type"`
				Default     any    `json:"default"`
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"properties"`
		} `json:"configuration"`
		SetupGuide struct {
			Steps []struct {
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"steps"`
		} `json:"setup_guide"`
	}
	if err := json.Unmarshal(program().Manifest, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Version != expectedManifestVersion {
		t.Fatalf("version=%q", meta.Version)
	}
	// Keep the original 16 keys in 0.7.38 so older binaries can still read
	// the saved configuration after a rollback.
	if len(meta.Configuration.Properties) != 16 {
		t.Fatalf("configuration keys=%d want 16", len(meta.Configuration.Properties))
	}
	for _, key := range []string{"gateway_record_digest", "gateway_record_digest_trial"} {
		if _, ok := meta.Configuration.Properties[key]; ok {
			t.Fatalf("unexpected new config key %s breaks rollback", key)
		}
	}
	guide := ""
	for _, step := range meta.SetupGuide.Steps {
		guide += step.Title + " " + step.Description + "\n"
	}
	for _, want := range []string{"整份记录摘要（独立同意，默认关闭）", "扩展页明确确认", "同意界线", "同意前记录不会发送", "凭据", "模型用途", "费用", "仅供核对", "不创建待办", "历史试用", "≤64 片段", "≤16 KiB", "不保存", "不补发", "带标签放行", "入箱同意", "暂停后立即停投", "恢复不会补发未授权内容", "不能自行核验", "自动动作"} {
		if !strings.Contains(guide, want) {
			t.Errorf("setup guide missing %q", want)
		}
	}
	for _, want := range []string{"暂不启用", "独立", "两阶段", "扩展页明确确认", "≤64 片段", "带标签放行", "暂停后立即停投", "自动动作"} {
		if !strings.Contains(meta.Description, want) {
			t.Errorf("manifest description lost phrase %q", want)
		}
	}
	// Render disclosure is side-effect free and always visible with an explicit
	// default-off enable action carrying the full disclosure/limits.
	s, _, _ := gateSetup(t)
	s.rayneoActive = true
	sec, ok := s.recordDigestSection(nil)
	if !ok || !strings.Contains(sec.Items[0].Text, "独立、默认关闭") || !strings.Contains(sec.Items[0].Text, "同意前的记录不会发送") {
		t.Fatalf("missing disclosure section: %+v", sec)
	}
	found := false
	for _, it := range sec.Items {
		if it.Action != nil && it.Action.ID == "record_digest_enable" {
			found = true
			confirm := it.Action.Confirm
			for _, want := range []string{"同意界线", "同意前已有记录不发送", "凭据", "模型用途", "费用", "仅供核对", "不是指令", "不会创建待办", "执行操作", "旧收件箱开关", "带标签放行", "入箱同意", "暂停后立即停投", "恢复不补发未授权内容", "不能自行核验", "自动动作"} {
				if !strings.Contains(confirm, want) {
					t.Errorf("enable confirmation missing %q", want)
				}
			}
		}
	}
	if !found {
		t.Fatal("missing explicit enable action")
	}
	if _, err := os.Lstat(filepath.Join(s.dir, recordDigestDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("render created digest state")
	}
	// Enabling via the confirmed action displays exact limits and manual run /
	// disable controls; disabling clears the private state.
	res := rdEnableAction(t, s)
	if !strings.Contains(res.Toast, "已开启") {
		t.Fatalf("enable failed: %q", res.Toast)
	}
	sec, ok = s.recordDigestSection(nil)
	if !ok || !rdSectionHasAction(sec, "record_digest_run") || !rdSectionHasAction(sec, "record_digest_disable") || rdSectionHasAction(sec, "record_digest_enable") {
		t.Fatalf("active section controls wrong: %+v", sec)
	}
	text := allText(&wire.View{Sections: []wire.Section{sec}})
	for _, want := range []string{"15 分钟", "60 分钟", "单次调用超时 90 秒", "单次整体上限 240 秒", "MaxTokens=8192", "≤4096 片段", "16 MiB", "64 KiB", "≤80 字", "≤2000 字", "≤64 条"} {
		if !strings.Contains(text, want) {
			t.Errorf("active section missing limit %q", want)
		}
	}
	rdDisableAction(t, s)
	if _, err := os.Lstat(filepath.Join(s.dir, recordDigestDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("disable did not clear state")
	}
}

func TestRecordDigestIntegrationPreconsentPendingRemoveReplayHistory(t *testing.T) {
	const text = "同意前已经存在的合成原文不得发送给模型。"
	t.Run("pending_then_restore", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		at := clock.now().Add(-30 * time.Minute)
		id, _ := rdNewRecord(t, s, "pending-record", []string{text}, at)
		rdActivate(t, s)
		src := filepath.Join(s.gatewayBase(), id+".json")
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		pending := strings.TrimSuffix(src, ".json") + ".pending"
		if err := os.WriteFile(pending, raw, 0600); err != nil {
			t.Fatal(err)
		}
		rdObserve(t, s)
		if err := os.Remove(pending); err != nil {
			t.Fatal(err)
		}
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		res := rdRunAction(t, s)
		if hub.callCount() != 0 || !strings.Contains(res.Toast, "没有到时") {
			t.Fatalf("pending restore leaked pre-consent content: calls=%d toast=%q", hub.callCount(), res.Toast)
		}
	})
	t.Run("remove_replay_same_json", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		at := clock.now().Add(-30 * time.Minute)
		id, _ := rdNewRecord(t, s, "remove-record", []string{text}, at)
		rdActivate(t, s)
		src := filepath.Join(s.gatewayBase(), id+".json")
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(src); err != nil {
			t.Fatal(err)
		}
		rdObserve(t, s)
		if err := os.WriteFile(src, raw, 0600); err != nil {
			t.Fatal(err)
		}
		rdObserve(t, s)
		// Replaying the byte-identical JSON again is also ignored.
		if err := os.WriteFile(src, raw, 0600); err != nil {
			t.Fatal(err)
		}
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		res := rdRunAction(t, s)
		if hub.callCount() != 0 || !strings.Contains(res.Toast, "没有到时") {
			t.Fatalf("removed/replayed pre-consent content leaked: calls=%d toast=%q", hub.callCount(), res.Toast)
		}
		// Real deletion invalidates any prior live digest and never revives it.
		led := s.digest.ledger.Records[id]
		if led == nil || len(led.History) == 0 || len(s.digest.store.EligibleResults()) != 0 {
			t.Fatal("deletion did not keep history or live digest survived")
		}
	})
	t.Run("pending_at_consent_and_pending_only", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		at := clock.now().Add(-30 * time.Minute)
		id, _ := rdNewRecord(t, s, "pending-consent", []string{text}, at)
		src := filepath.Join(s.gatewayBase(), id+".json")
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		pending := strings.TrimSuffix(src, ".json") + ".pending"
		if err := os.WriteFile(pending, raw, 0600); err != nil {
			t.Fatal(err)
		}
		rdActivate(t, s)
		if err := os.Remove(pending); err != nil {
			t.Fatal(err)
		}
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		if res := rdRunAction(t, s); hub.callCount() != 0 || !strings.Contains(res.Toast, "没有到时") {
			t.Fatalf("pending-at-consent leaked: calls=%d toast=%q", hub.callCount(), res.Toast)
		}

		s2, hub2, clock2 := rdDigestEnv(t)
		id2, _ := rdNewRecord(t, s2, "pending-only-consent", []string{text}, clock2.now().Add(-30*time.Minute))
		src2 := filepath.Join(s2.gatewayBase(), id2+".json")
		raw2, err := os.ReadFile(src2)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(src2); err != nil {
			t.Fatal(err)
		}
		pending2 := strings.TrimSuffix(src2, ".json") + ".pending"
		if err := os.WriteFile(pending2, raw2, 0600); err != nil {
			t.Fatal(err)
		}
		rdActivate(t, s2)
		if err := os.Rename(pending2, src2); err != nil {
			t.Fatal(err)
		}
		rdObserve(t, s2)
		clock2.add(16 * time.Minute)
		if res := rdRunAction(t, s2); hub2.callCount() != 0 || !strings.Contains(res.Toast, "没有到时") {
			t.Fatalf("pending-only-at-consent leaked: calls=%d toast=%q", hub2.callCount(), res.Toast)
		}
	})
	t.Run("clip_removed_reappears_and_restart", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		at := clock.now().Add(-30 * time.Minute)
		id, clips := rdNewRecord(t, s, "clip-reappear", []string{text, "同意前第二段合成原文。"}, at)
		rdActivate(t, s)
		rdWriteRecord(t, s, id, clips[0])
		rdObserve(t, s)
		rdWriteRecord(t, s, id, clips...)
		rdObserve(t, s)
		// Restart another importer over the same directory and see history retained.
		s2, _, _ := gateSetup(t)
		s2.dir = s.dir
		s2.digest.now = clock.now
		s2.cfg = s.cfg
		s2.portal.kb = true
		s2.portal.client = s.portal.client
		s2.portal.since = s.portal.since
		s2.models = true
		hub2 := &rdModelHub{gatewayHub: hub.gatewayHub}
		s2.host = hub2
		s2.recordDigestStart()
		if s2.digest.fault || s2.digest.store == nil || !s2.digest.store.Active() {
			t.Fatalf("restart failed: %s", s2.digest.faultMessage)
		}
		led := s2.digest.ledger.Records[id]
		if led == nil || len(led.History) != 2 || len(led.Lines) != 2 {
			t.Fatalf("restart lost fingerprint history: %+v", led)
		}
		clock.add(16 * time.Minute)
		if res := rdRunAction(t, s2); hub2.callCount() != 0 || !strings.Contains(res.Toast, "没有到时") {
			t.Fatalf("clip reappear/restart leaked: calls=%d toast=%q", hub2.callCount(), res.Toast)
		}
	})
	t.Run("capacity_exhaustion_fails_closed", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		rdActivate(t, s)
		clock.add(time.Second)
		baseAt := clock.now().Add(-5 * time.Minute)
		for i := 0; i < 130; i++ {
			id := rdRecordID(fmt.Sprintf("capacity-%d", i))
			rdWriteRecord(t, s, id, rdLine(rdClipKey(id, "one"), "容量合成片段。", baseAt))
		}
		s.recordDigestObserveAndFeed()
		if !s.digest.fault || s.digest.enabled.Load() {
			t.Fatal("capacity exhaustion did not fail closed")
		}
		clock.add(16 * time.Minute)
		ok, note := s.recordDigestRunOnce(t.Context(), hub)
		if ok || hub.callCount() != 0 || strings.Contains(note, "容量合成") {
			t.Fatalf("capacity path called model or leaked: ok=%v note=%q calls=%d", ok, note, hub.callCount())
		}
	})
}

func TestRecordDigestIntegrationDisableCancelsRunsAndGenerations(t *testing.T) {
	t.Run("close_during_first_chunk_prevents_next_and_synthesis", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		at := clock.now().Add(-30 * time.Minute)
		rdActivate(t, s)
		clock.add(time.Second)
		texts := make([]string, 660)
		for i := range texts {
			texts[i] = fmt.Sprintf("第%03d段合成记录原文，用于验证关闭后不再请求下一分段或合成分段。", i)
		}
		id, clips := rdNewRecord(t, s, "disable-chunk", texts, at)
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			if n == 0 {
				res := rdDisableAction(t, s)
				if !strings.Contains(res.Toast, "已关闭") {
					t.Fatalf("disable toast=%q", res.Toast)
				}
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "首段合成摘要",
				Summary: digestFact{Text: "首段记录了合成内容。", Evidence: []string{clips[0].Key}},
			}), nil
		}
		res := rdRunAction(t, s)
		if strings.Contains(res.Toast, "已生成") {
			t.Fatalf("disabled run reported success: %q", res.Toast)
		}
		if hub.callCount() != 1 {
			t.Fatalf("after close during first chunk made %d model calls, want 1", hub.callCount())
		}
		if s.digest.enabled.Load() {
			t.Fatal("digest still enabled after close")
		}
		if _, err := os.Lstat(filepath.Join(s.dir, recordDigestDirName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("digest state survived close")
		}
		_ = id
	})
	t.Run("close_reopen_old_complete_and_fail_cannot_apply_or_resurrect", func(t *testing.T) {
		for _, fail := range []bool{false, true} {
			name := "complete"
			if fail {
				name = "fail"
			}
			t.Run(name, func(t *testing.T) {
				s, hub, clock := rdDigestEnv(t)
				at := clock.now().Add(-30 * time.Minute)
				rdActivate(t, s)
				clock.add(time.Second)
				_, clips := rdNewRecord(t, s, "reopen-"+name, []string{"重开代次测试合成原文。"}, at)
				rdObserve(t, s)
				clock.add(16 * time.Minute)
				s.digest.Lock()
				oldStore := s.digest.store
				oldGen := s.digest.generation
				s.digest.Unlock()
				hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
					if n == 0 {
						rdDisableAction(t, s)
						rdActivate(t, s)
					}
					if fail {
						return "", errors.New("synthetic old failure")
					}
					return rdProposalJSON(t, recordDigest{
						Title:   "旧代次摘要",
						Summary: digestFact{Text: "旧代次合成内容。", Evidence: []string{clips[0].Key}},
					}), nil
				}
				res := rdRunAction(t, s)
				if strings.Contains(res.Toast, "已生成") {
					t.Fatalf("old generation reported success: %q", res.Toast)
				}
				if hub.callCount() != 1 {
					t.Fatalf("model calls=%d want 1", hub.callCount())
				}
				if oldStore.Active() {
					t.Fatal("old store still active after disable")
				}
				if err := oldStore.Revoke(); err == nil {
					t.Fatal("retired old store accepted Revoke mutation")
				}
				if _, err := oldStore.FeedSnapshot(clips[0].Session, nil); err == nil {
					t.Fatal("retired old store accepted feed mutation")
				}
				if s.digest.store == oldStore || s.digest.store == nil || !s.digest.store.Active() {
					t.Fatal("reopen did not install a fresh store")
				}
				s.digest.Lock()
				newGen := s.digest.generation
				s.digest.Unlock()
				if newGen == oldGen {
					t.Fatal("reopen reused old generation")
				}
				if len(s.digest.store.EligibleResults()) != 0 {
					t.Fatal("old result overwrote new state")
				}
				// Restart must not resurrect the old result or state.
				s2, _, _ := gateSetup(t)
				s2.dir = s.dir
				s2.digest.now = clock.now
				s2.cfg = s.cfg
				s2.portal.kb = true
				s2.portal.client = s.portal.client
				s2.portal.since = s.portal.since
				s2.models = true
				hub2 := &rdModelHub{gatewayHub: hub.gatewayHub}
				s2.host = hub2
				s2.recordDigestStart()
				if s2.digest.fault || s2.digest.store == nil || len(s2.digest.store.EligibleResults()) != 0 {
					t.Fatalf("restart resurrected old state: fault=%v msg=%s", s2.digest.fault, s2.digest.faultMessage)
				}
				if inputs := s2.recordDigestDisplayInputs(); len(inputs) != 0 {
					t.Fatalf("restart resurrected old digest display: %+v", inputs)
				}
			})
		}
	})
	t.Run("clear_failure_reports_failure_and_fails_closed", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		at := clock.now().Add(-30 * time.Minute)
		rdActivate(t, s)
		clock.add(time.Second)
		_, clips := rdNewRecord(t, s, "clear-failure", []string{"清除失败测试合成原文。"}, at)
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			return rdProposalJSON(t, recordDigest{
				Title:   "清除前摘要",
				Summary: digestFact{Text: "清除前生成的合成摘要。", Evidence: []string{clips[0].Key}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") {
			t.Fatalf("setup digest failed: %q", res.Toast)
		}
		dir := filepath.Join(s.dir, recordDigestDirName)
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
		res := rdDisableAction(t, s)
		if strings.Contains(res.Toast, "已关闭并清除") || res.Toast == "" || !strings.Contains(res.Toast, "未能") {
			t.Fatalf("clear failure reported success: %q", res.Toast)
		}
		if s.digest.enabled.Load() || !s.digest.fault {
			t.Fatal("clear failure did not fail closed in memory")
		}
		// A restart over the still-unclearable directory also fails closed.
		s2, _, _ := gateSetup(t)
		s2.dir = s.dir
		s2.digest.now = clock.now
		s2.cfg = s.cfg
		s2.models = true
		hub2 := &rdModelHub{gatewayHub: hub.gatewayHub}
		s2.host = hub2
		s2.recordDigestStart()
		if !s2.digest.fault || s2.digest.store != nil || s2.digest.enabled.Load() {
			t.Fatal("restart over non-private leftover did not fail closed")
		}
		if ok, _ := s2.recordDigestRunOnce(t.Context(), hub2); ok || hub2.callCount() != 0 {
			t.Fatal("restart after clear failure called model")
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		res = rdDisableAction(t, s)
		if !strings.Contains(res.Toast, "已关闭并清除") {
			t.Fatalf("retry clear failed: %q", res.Toast)
		}
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("retry clear left state: %v", err)
		}
	})
}

func rdTagDigestEnv(t *testing.T) (*importer, *rdModelHub, *rdClock) {
	t.Helper()
	s, hub, clock := rdDigestEnv(t)
	s.cfg = config{Gateway: true, GatewayPeriodic: true, Triage: "合成规则", GatewayTagSetup: true, GatewayTagRelease: false, GatewayTaggedInbox: true}
	s.statusEnabled = true
	s.rayneoActive = true
	s.cfg.Review = false
	s.portal.since = clock.now().Add(-6 * 24 * time.Hour).UnixMilli()
	if e := s.startOfficial(clock.now().Add(-2 * time.Hour)); e != nil {
		t.Fatalf("setup stage failed: %v", e)
	}
	s.cfg.GatewayTagRelease = true
	if e := s.startOfficial(clock.now().Add(-time.Hour)); e != nil {
		t.Fatalf("release stage failed: %v", e)
	}
	if !s.contextEnabled() || !s.tagContextReady() {
		t.Fatal("tagged context not ready in fixture")
	}
	res := rdEnableAction(t, s)
	if !strings.Contains(res.Toast, "已开启") || s.digest.fault {
		t.Fatalf("digest enable failed: %q fault=%s", res.Toast, s.digest.faultMessage)
	}
	clock.add(time.Second)
	return s, hub, clock
}

func TestRecordDigestIntegrationInboxRequiresTaggedReleaseAndStableThread(t *testing.T) {
	t.Run("digest_only_with_tag_switches_off_emits_nothing", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		s.statusEnabled = true
		at := clock.now().Add(-30 * time.Minute)
		rdActivate(t, s)
		clock.add(time.Second)
		id, clips := rdNewRecord(t, s, "digest-only", []string{"仅摘要同意合成原文。"}, at)
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			return rdProposalJSON(t, recordDigest{
				Title:   "仅摘要同意摘要",
				Summary: digestFact{Text: "仅摘要同意生成合成摘要。", Evidence: []string{clips[0].Key}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") {
			t.Fatalf("digest failed: %q", res.Toast)
		}
		rows := tagCollect(t, s).Things
		if len(rows) != 0 {
			t.Fatalf("digest-only with tag switches off emitted %d rows: %+v", len(rows), rows)
		}
		// The digest journal remains available independently of inbox delivery.
		if _, ok := s.recordDigestDisplayInputFor(id); !ok {
			t.Fatal("independent digest display unavailable while tagged inbox off")
		}
	})
	t.Run("two_stage_waiting_then_single_updatable_main_thread", func(t *testing.T) {
		s, hub, clock := rdTagDigestEnv(t)
		rec := "tag-digest-record"
		clip := "active"
		id := rdRecordID(rec)
		clipKey := rdClipKey(id, clip)
		itemAt := time.Now().Add(-10 * time.Minute).UnixMilli()
		contextPoll(t, s, syntheticItem(rec, clip, "明天需要提交设计方案", itemAt))
		rows := tagCollect(t, s).Things
		requireFixedSetupRow(t, rows)
		if len(realRows(rows)) != 0 {
			t.Fatalf("waiting period old path preempted digest thread: %+v", rows)
		}
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			if !rdPromptHas(p, clipKey) || !rdPromptHas(p, "设计方案") {
				t.Fatalf("digest model input missing fed clip: %+v", p)
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "提交设计方案摘要",
				Summary: digestFact{Text: "记录提到明天需要提交设计方案。", Evidence: []string{clipKey}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") {
			t.Fatalf("digest generate failed: %q", res.Toast)
		}
		rows = tagCollect(t, s).Things
		requireFixedSetupRow(t, rows)
		real := realRows(rows)
		if len(real) != 1 {
			t.Fatalf("post-generation rows=%d want 1: %+v", len(real), rows)
		}
		card := real[0]
		requireRealRowContract(t, card)
		if card.Thread != recordDisplayThread(id) || card.Thread == recordDigestContextThread(id) {
			t.Fatalf("digest card thread wrong: got=%q display=%q context=%q", card.Thread, recordDisplayThread(id), recordDigestContextThread(id))
		}
		again := realRows(tagCollect(t, s).Things)
		if len(again) != 1 || again[0].Thread != card.Thread || again[0].Last != card.Last {
			t.Fatalf("repeat collect unstable: %+v vs %+v", card, again)
		}
		// Journal remains available while inbox has one stable main thread.
		if _, ok := s.recordDigestDisplayInputFor(id); !ok {
			t.Fatal("digest journal input missing after delivery")
		}
	})
	t.Run("pause_stops_immediately_and_resume_does_not_backfill", func(t *testing.T) {
		s, hub, clock := rdTagDigestEnv(t)
		rec := "tag-pause-record"
		clip := "active"
		id := rdRecordID(rec)
		clipKey := rdClipKey(id, clip)
		itemAt := time.Now().Add(-10 * time.Minute).UnixMilli()
		contextPoll(t, s, syntheticItem(rec, clip, "明天需要提交设计方案", itemAt))
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			return rdProposalJSON(t, recordDigest{
				Title:   "暂停前摘要",
				Summary: digestFact{Text: "记录提到明天需要提交设计方案。", Evidence: []string{clipKey}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") {
			t.Fatalf("initial digest failed: %q", res.Toast)
		}
		if real := realRows(tagCollect(t, s).Things); len(real) != 1 {
			t.Fatalf("initial delivery rows=%d", len(real))
		}
		// Turning release off stops delivery immediately.
		s.cfg.GatewayTagRelease = false
		if e := s.startOfficial(clock.now()); e != nil {
			t.Fatal(e)
		}
		rows := tagCollect(t, s).Things
		if len(realRows(rows)) != 0 {
			t.Fatalf("paused delivery leaked rows: %+v", rows)
		}
		requireFixedSetupRow(t, rows)
		// Journal digest stays visible independently while inbox is paused.
		if _, ok := s.recordDigestDisplayInputFor(id); !ok {
			t.Fatal("journal digest disappeared on inbox pause")
		}
		// Resume: old digest must not backfill.
		resumeAt := time.Now().Add(-5 * time.Minute)
		s.cfg.GatewayTagRelease = true
		if e := s.startOfficial(resumeAt); e != nil {
			t.Fatal(e)
		}
		rows = tagCollect(t, s).Things
		if len(realRows(rows)) != 0 {
			t.Fatalf("resume backfilled unauthorized content: %+v", rows)
		}
		// Newly fed authorized content on a new record is delivered after consent/quiet.
		newRec := "tag-resume-new"
		newClip := "one"
		newID := rdRecordID(newRec)
		newKey := rdClipKey(newID, newClip)
		newAt := time.Now().Add(-time.Minute).UnixMilli()
		contextPoll(t, s, syntheticItem(newRec, newClip, "明天需要整理资料", newAt))
		if real := realRows(tagCollect(t, s).Things); len(real) != 0 {
			t.Fatalf("new waiting period leaked old path: %+v", real)
		}
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			if rdPromptHas(p, "设计方案") || !rdPromptHas(p, newKey) {
				t.Fatalf("resume digest input wrong: %+v", p)
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "恢复后摘要",
				Summary: digestFact{Text: "记录提到明天需要整理资料。", Evidence: []string{newKey}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") {
			t.Fatalf("resume digest failed: %q", res.Toast)
		}
		rows = tagCollect(t, s).Things
		requireFixedSetupRow(t, rows)
		real := realRows(rows)
		if len(real) != 1 || real[0].Thread != recordDisplayThread(newID) || strings.Contains(real[0].Context, "设计方案") {
			t.Fatalf("resume delivery wrong: %+v", rows)
		}
	})
}

func rdPromptText(p wire.ModelCompleteParams) string {
	var b strings.Builder
	b.WriteString(p.System)
	for _, m := range p.Messages {
		b.WriteString("\n")
		b.WriteString(m.Content)
		for _, part := range m.Parts {
			b.WriteString("\n")
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

func rdGatewayClipCount(t *testing.T, s *importer, id string) int {
	t.Helper()
	r, found, err := loadGatewayRecord(filepath.Join(s.gatewayBase(), id+".json"), id)
	if err != nil || !found {
		t.Fatalf("load record %s: found=%v err=%v", id, found, err)
	}
	return len(r.Clips)
}

func rdRestartDigestImporter(t *testing.T, s *importer, clock *rdClock) (*importer, *rdModelHub) {
	t.Helper()
	s2, base2, _ := gateSetup(t)
	s2.dir = s.dir
	s2.digest.now = clock.now
	s2.portal.kb = true
	s2.portal.client = s.portal.client
	s2.portal.since = s.portal.since
	s2.cfg = s.cfg
	s2.statusEnabled = s.statusEnabled
	s2.rayneoActive = s.rayneoActive
	s2.models = true
	hub2 := &rdModelHub{gatewayHub: base2}
	s2.host = hub2
	s2.recordDigestStart()
	if s2.digest.fault || s2.digest.store == nil || !s2.digest.store.Active() {
		t.Fatalf("restart failed: fault=%s", s2.digest.faultMessage)
	}
	return s2, hub2
}

func TestRecordDigestIntegrationClockShiftKeepsPreconsentIneligible(t *testing.T) {
	t.Run("preconsent_retimed_and_restart_replay_stay_ineligible", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		clock.add(-30 * time.Minute)
		at := clock.now().Add(-5 * time.Minute)
		rec, clip, text := "clock", "a", "这份是旧资料。"
		contextPoll(t, s, syntheticItem(rec, clip, text, at.UnixMilli()))
		id := rdRecordID(rec)
		if n := rdGatewayClipCount(t, s, id); n != 1 {
			t.Fatalf("local clips=%d want 1", n)
		}
		rdActivate(t, s)
		clock.add(time.Minute)
		// Same record, clip, and text with only start/end shifted by +1000ms.
		contextPoll(t, s, syntheticItem(rec, clip, text, at.Add(time.Second).UnixMilli()))
		if n := rdGatewayClipCount(t, s, id); n != 1 {
			t.Fatalf("after retime local clips=%d want 1", n)
		}
		if lines, ok := func() ([]digestLine, bool) {
			s.digest.Lock()
			defer s.digest.Unlock()
			return s.recordDigestSnapshotLocked(id)
		}(); ok {
			t.Fatalf("retimed pre-consent clip became eligible: %+v", lines)
		}
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			t.Fatalf("pre-consent retimed text sent to model: %s", rdPromptText(p))
			return "", nil
		}
		if res := rdRunAction(t, s); hub.callCount() != 0 || strings.Contains(res.Toast, "已生成") {
			t.Fatalf("clock-shifted pre-consent digest ran: %q calls=%d", res.Toast, hub.callCount())
		}
		// Restart and replay observation: retained history still blocks the old text.
		s2, hub2 := rdRestartDigestImporter(t, s, clock)
		s2.recordDigestObserveAndFeed()
		if s2.digest.fault {
			t.Fatalf("restart observe fault: %s", s2.digest.faultMessage)
		}
		if lines, ok := func() ([]digestLine, bool) {
			s2.digest.Lock()
			defer s2.digest.Unlock()
			return s2.recordDigestSnapshotLocked(id)
		}(); ok {
			t.Fatalf("restart made pre-consent retimed clip eligible: %+v", lines)
		}
		hub2.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			t.Fatalf("restart/replay sent pre-consent retimed text: %s", rdPromptText(p))
			return "", nil
		}
		if res := rdRunAction(t, s2); hub2.callCount() != 0 || strings.Contains(res.Toast, "已生成") {
			t.Fatalf("restart/replay digest ran: %q calls=%d", res.Toast, hub2.callCount())
		}
	})

	t.Run("genuinely_new_clip_after_consent_is_sent", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		clock.add(-30 * time.Minute)
		at := clock.now().Add(-5 * time.Minute)
		rec, clip, oldText := "clock-new", "a", "这份是旧资料。"
		contextPoll(t, s, syntheticItem(rec, clip, oldText, at.UnixMilli()))
		id := rdRecordID(rec)
		newKey := rdClipKey(id, "new")
		newText := "这是新增的合成资料。"
		rdActivate(t, s)
		clock.add(time.Minute)
		contextPoll(t, s, syntheticItem(rec, "new", newText, clock.now().UnixMilli()))
		if n := rdGatewayClipCount(t, s, id); n != 2 {
			t.Fatalf("local clips=%d want 2", n)
		}
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			pt := rdPromptText(p)
			if strings.Contains(pt, oldText) || rdPromptHas(p, rdClipKey(id, "a")) {
				t.Fatalf("old pre-consent text/key sent: %s", pt)
			}
			if !rdPromptHas(p, newKey) || !strings.Contains(pt, newText) {
				t.Fatalf("new eligible clip missing from request: %s", pt)
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "新增合成摘要",
				Summary: digestFact{Text: "收到新增合成资料。", Evidence: []string{newKey}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") || hub.callCount() != 1 {
			t.Fatalf("new clip digest failed: %q calls=%d", res.Toast, hub.callCount())
		}
	})

	t.Run("authorized_content_change_and_retime_stay_eligible", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		rdActivate(t, s)
		clock.add(time.Second)
		id, clips := rdNewRecord(t, s, "clock-change", []string{"初始合成版本。"}, clock.now().Add(-time.Minute))
		key := clips[0].Key
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			return rdProposalJSON(t, recordDigest{
				Title:   "初始摘要",
				Summary: digestFact{Text: "初始内容。", Evidence: []string{key}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") || hub.callCount() != 1 {
			t.Fatalf("initial digest failed: %q calls=%d", res.Toast, hub.callCount())
		}
		// Authorized post-consent timestamp correction of the same text remains eligible.
		retimedAt := clock.now().Add(-time.Minute).Add(time.Second)
		rdWriteRecord(t, s, id, rdLine(key, "初始合成版本。", retimedAt))
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			if !rdPromptHas(p, key) || !strings.Contains(rdPromptText(p), "初始合成版本。") {
				t.Fatalf("post-consent retime missing from request: %s", rdPromptText(p))
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "校时摘要",
				Summary: digestFact{Text: "校时后内容仍可整理。", Evidence: []string{key}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") || hub.callCount() != 2 {
			t.Fatalf("post-consent retime failed: %q calls=%d", res.Toast, hub.callCount())
		}
		// Authorized content change of the same clip is a genuine update.
		changedAt := clock.now().Add(-time.Minute).Add(2 * time.Second)
		rdWriteRecord(t, s, id, rdLine(key, "已授权的更新合成版本。", changedAt))
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			pt := rdPromptText(p)
			if !strings.Contains(pt, "已授权的更新合成版本。") || strings.Contains(pt, "初始合成版本。") {
				t.Fatalf("changed snapshot wrong: %s", pt)
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "更新合成摘要",
				Summary: digestFact{Text: "已授权的更新内容。", Evidence: []string{key}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") || hub.callCount() != 3 {
			t.Fatalf("authorized content change failed: %q calls=%d", res.Toast, hub.callCount())
		}
	})
}

func TestRecordDigestIntegrationPreconsentChangedTextPositive(t *testing.T) {
	t.Run("preconsent_same_clip_changed_text_is_authorized_change", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		clock.add(-30 * time.Minute)
		at := clock.now().Add(-5 * time.Minute)
		rec, clip := "clock-change-pre", "a"
		oldText := "同意前的旧合成内容。"
		contextPoll(t, s, syntheticItem(rec, clip, oldText, at.UnixMilli()))
		id := rdRecordID(rec)
		key := rdClipKey(id, clip)
		rdActivate(t, s)
		clock.add(time.Minute)
		newText := "授权后更新的合成内容。"
		contextPoll(t, s, syntheticItem(rec, clip, newText, at.Add(3*time.Second).UnixMilli()))
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			pt := rdPromptText(p)
			if strings.Contains(pt, oldText) || !strings.Contains(pt, newText) || !rdPromptHas(p, key) {
				t.Fatalf("authorized change snapshot wrong: %s", pt)
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "授权变更摘要",
				Summary: digestFact{Text: "授权后内容已更新。", Evidence: []string{key}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") || hub.callCount() != 1 {
			t.Fatalf("pre-consent same-clip change failed: %q calls=%d", res.Toast, hub.callCount())
		}
	})
}

func TestRecordDigestIntegrationCrossClipSensitiveBoundaryProtection(t *testing.T) {
	t.Run("preconsent_label_and_postconsent_value_never_enter_request_or_result", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		clock.add(-30 * time.Minute)
		at := clock.now().Add(-5 * time.Minute)
		rec := "cross-boundary"
		id := rdRecordID(rec)
		aKey := rdClipKey(id, "a")
		bKey := rdClipKey(id, "b")
		cKey := rdClipKey(id, "c")
		contextPoll(t, s, syntheticItem(rec, "a", "门禁密码是", at.UnixMilli()))
		rdActivate(t, s)
		clock.add(time.Minute)
		contextPoll(t, s,
			syntheticItem(rec, "b", "杏仁樱桃七号", at.Add(3*time.Second).UnixMilli()),
			syntheticItem(rec, "c", "明天需要提交设计方案", clock.now().UnixMilli()),
		)
		if n := rdGatewayClipCount(t, s, id); n != 3 {
			t.Fatalf("local clips=%d want 3", n)
		}
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			pt := rdPromptText(p)
			for _, banned := range []string{"门禁密码是", "杏仁樱桃七号"} {
				if strings.Contains(pt, banned) {
					t.Fatalf("sensitive boundary content %q sent to model: %s", banned, pt)
				}
			}
			if rdPromptHas(p, aKey) {
				t.Fatalf("pre-consent label clip key sent to model: %s", pt)
			}
			if !strings.Contains(pt, "明天需要提交设计方案") || !rdPromptHas(p, cKey) {
				t.Fatalf("safe new clip missing from model request: %s", pt)
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "合成记录摘要",
				Summary: digestFact{Text: "明天需要提交设计方案。", Evidence: []string{cKey}},
				Topics: []digestFact{
					{Text: "杏仁樱桃七号需要核对。", Evidence: []string{bKey}},
					{Text: "杏仁樱桃七号需要提交设计方案。", Evidence: []string{cKey}},
					{Text: "明天需要提交设计方案。", Evidence: []string{cKey}},
				},
			}), nil
		}
		res := rdRunAction(t, s)
		if !strings.Contains(res.Toast, "已生成") || hub.callCount() != 1 {
			t.Fatalf("safe digest failed: %q calls=%d", res.Toast, hub.callCount())
		}
		stored := s.digest.store.EligibleResults()
		if len(stored) != 1 {
			t.Fatalf("stored results=%d want 1", len(stored))
		}
		storedText := fmt.Sprintf("%+v", stored[0].Digest)
		for _, banned := range []string{"门禁密码是", "杏仁樱桃七号", bKey} {
			if strings.Contains(storedText, banned) {
				t.Fatalf("stored digest leaked %q: %s", banned, storedText)
			}
		}
		if len(stored[0].Digest.Topics) != 1 || !strings.Contains(stored[0].Digest.Topics[0].Text, "明天需要提交设计方案") {
			t.Fatalf("stored topics not sanitized: %+v", stored[0].Digest.Topics)
		}
		input, ok := s.recordDigestDisplayInputFor(id)
		if !ok {
			t.Fatal("safe display input missing")
		}
		if len(input.Lines) != 1 || input.Lines[0].ID != cKey {
			t.Fatalf("display lines=%+v want only safe c clip", input.Lines)
		}
		displayText := fmt.Sprintf("%+v", input)
		for _, banned := range []string{"门禁密码是", "杏仁樱桃七号", aKey, bKey} {
			if strings.Contains(displayText, banned) {
				t.Fatalf("display input leaked %q: %s", banned, displayText)
			}
		}
		card, ok := recordDigestBuildCard(id, input.Digest, input.Lines, "")
		if !ok {
			t.Fatal("safe inbox card missing")
		}
		cardText := fmt.Sprintf("%+v", card)
		for _, banned := range []string{"门禁密码是", "杏仁樱桃七号", bKey} {
			if strings.Contains(cardText, banned) {
				t.Fatalf("card leaked %q: %s", banned, cardText)
			}
		}
		if !strings.Contains(cardText, "明天需要提交设计方案") {
			t.Fatalf("card missing safe result: %s", cardText)
		}
		sections, _ := recordDigestBuildJournalPage(id, input.Digest, input.Lines, time.UTC, "", "", 1)
		if len(sections) == 0 {
			t.Fatal("safe journal detail missing")
		}
		journalText := fmt.Sprintf("%+v", sections)
		for _, banned := range []string{"门禁密码是", "杏仁樱桃七号", bKey} {
			if strings.Contains(journalText, banned) {
				t.Fatalf("journal detail leaked %q: %s", banned, journalText)
			}
		}
		if !strings.Contains(journalText, "明天需要提交设计方案") {
			t.Fatalf("journal detail missing safe result: %s", journalText)
		}
	})

	t.Run("privacy_check_error_stops_without_model_call", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		rdActivate(t, s)
		clock.add(time.Second)
		id := rdRecordID("privacy-error")
		key := rdClipKey(id, "bad")
		rdWriteRecord(t, s, id, rdLine(key, "密码是：", clock.now().Add(-time.Minute)))
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			t.Fatalf("model called despite privacy preparation error: %s", rdPromptText(p))
			return "", nil
		}
		res := rdRunAction(t, s)
		if hub.callCount() != 0 || strings.Contains(res.Toast, "已生成") {
			t.Fatalf("privacy error did not stop: toast=%q calls=%d", res.Toast, hub.callCount())
		}
		if strings.Contains(res.Toast, "密码") || len(s.digest.store.EligibleResults()) != 0 {
			t.Fatalf("privacy error leaked or stored result: %q results=%d", res.Toast, len(s.digest.store.EligibleResults()))
		}
	})

	t.Run("same_record_new_non_sensitive_control_passes", func(t *testing.T) {
		s, hub, clock := rdDigestEnv(t)
		clock.add(-30 * time.Minute)
		at := clock.now().Add(-5 * time.Minute)
		rec, clip, oldText := "control", "a", "这份是旧资料。"
		contextPoll(t, s, syntheticItem(rec, clip, oldText, at.UnixMilli()))
		id := rdRecordID(rec)
		bKey := rdClipKey(id, "b")
		cKey := rdClipKey(id, "c")
		rdActivate(t, s)
		clock.add(time.Minute)
		bText := "整理了新的合成资料。"
		cText := "明天需要提交设计方案"
		contextPoll(t, s,
			syntheticItem(rec, "b", bText, at.Add(3*time.Second).UnixMilli()),
			syntheticItem(rec, "c", cText, clock.now().UnixMilli()),
		)
		clock.add(16 * time.Minute)
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			pt := rdPromptText(p)
			if strings.Contains(pt, oldText) {
				t.Fatalf("pre-consent old text sent: %s", pt)
			}
			if !strings.Contains(pt, bText) || !strings.Contains(pt, cText) || !rdPromptHas(p, bKey) || !rdPromptHas(p, cKey) {
				t.Fatalf("new authorized clips missing: %s", pt)
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "正常新增摘要",
				Summary: digestFact{Text: "收到新的合成资料与设计方案安排。", Evidence: []string{bKey, cKey}},
			}), nil
		}
		if res := rdRunAction(t, s); !strings.Contains(res.Toast, "已生成") || hub.callCount() != 1 {
			t.Fatalf("control digest failed: %q calls=%d", res.Toast, hub.callCount())
		}
	})
}

func rdDigestBulkRecord(t *testing.T, s *importer, raw string) (string, []line) {
	t.Helper()
	const count = 660
	id := rdRecordID(raw)
	base := time.Now().UTC().Add(-30 * time.Minute).Truncate(time.Second)
	clips := make([]line, 0, count)
	for i := 0; i < count; i++ {
		key := rdClipKey(id, fmt.Sprintf("line-%03d", i))
		text := fmt.Sprintf("这是第%d行的设计草稿与合成测试内容，有关设计方案。", i+1)
		clips = append(clips, rdLine(key, text, base.Add(time.Duration(i)*time.Millisecond)))
	}
	rdWriteRecord(t, s, id, clips...)
	return id, clips
}

func TestRecordDigestIntegrationSingleThreadCloseStopsLaterChunks(t *testing.T) {
	old := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(old)
	for round := 0; round < 3; round++ {
		t.Run(fmt.Sprintf("round_%d", round+1), func(t *testing.T) {
			s, hub, clock := rdDigestEnv(t)
			rdActivate(t, s)
			clock.add(time.Second)
			_, clips := rdDigestBulkRecord(t, s, fmt.Sprintf("bulk-single-%d", round))
			rdObserve(t, s)
			clock.add(16 * time.Minute)
			var closed bool
			var note string
			hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
				if n == 0 {
					closed, note = s.recordDigestResetOff()
				}
				return rdProposalJSON(t, recordDigest{
					Title:   "单线程关闭摘要",
					Summary: digestFact{Text: "首段设计草稿摘要。", Evidence: []string{clips[0].Key}},
				}), nil
			}
			res := rdRunAction(t, s)
			if !closed || !strings.Contains(note, "已关闭并清除") {
				t.Fatalf("ResetOff in first chunk failed: closed=%v note=%q", closed, note)
			}
			if hub.callCount() != 1 {
				t.Fatalf("round %d model calls=%d want 1", round+1, hub.callCount())
			}
			captured := hub.captured()
			for _, p := range captured {
				pt := rdPromptText(p)
				if strings.Contains(pt, clips[len(clips)-1].Text) || rdPromptHas(p, clips[len(clips)-1].Key) {
					t.Fatalf("later chunk text/key sent after close: %s", pt)
				}
				if !strings.Contains(pt, clips[0].Text) {
					t.Fatalf("first chunk request missing first line: %s", pt)
				}
			}
			if strings.Contains(res.Toast, "已生成") {
				t.Fatalf("closed run reported success: %q", res.Toast)
			}
		})
	}
}

func TestRecordDigestIntegrationSingleThreadCloseReopenRounds(t *testing.T) {
	old := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(old)
	s, hub, clock := rdDigestEnv(t)
	for round := 0; round < 3; round++ {
		rdActivate(t, s)
		clock.add(time.Second)
		_, clips := rdDigestBulkRecord(t, s, fmt.Sprintf("bulk-reopen-%d", round))
		rdObserve(t, s)
		clock.add(16 * time.Minute)
		before := hub.callCount()
		var closed bool
		hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
			if n == before {
				s.recordDigestResetOff()
				closed = true
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "重开轮次摘要",
				Summary: digestFact{Text: "首段设计草稿摘要。", Evidence: []string{clips[0].Key}},
			}), nil
		}
		res := rdRunAction(t, s)
		if !closed || hub.callCount() != before+1 {
			t.Fatalf("round %d closed=%v calls=%d want %d", round+1, closed, hub.callCount(), before+1)
		}
		all := hub.captured()
		latest := all[len(all)-1]
		if pt := rdPromptText(latest); strings.Contains(pt, clips[len(clips)-1].Text) || rdPromptHas(latest, clips[len(clips)-1].Key) {
			t.Fatalf("round %d later chunk text sent: %s", round+1, pt)
		}
		if strings.Contains(res.Toast, "已生成") {
			t.Fatalf("round %d closed run reported success: %q", round+1, res.Toast)
		}
	}
}

func TestRecordDigestIntegrationSingleThreadCloseStopsBeforeSynthesis(t *testing.T) {
	old := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(old)
	s, hub, clock := rdDigestEnv(t)
	rdActivate(t, s)
	clock.add(time.Second)
	_, clips := rdDigestBulkRecord(t, s, "bulk-synthesis")
	rdObserve(t, s)
	clock.add(16 * time.Minute)
	var chunkTotal int
	var closed bool
	var synthesisCalled bool
	hub.reply = func(n int, p wire.ModelCompleteParams) (string, error) {
		var pl rmTestPayload
		if err := json.Unmarshal([]byte(p.Messages[0].Content), &pl); err != nil {
			t.Fatalf("payload parse: %v", err)
		}
		switch pl.Mode {
		case "chunk":
			got := rmTestLines(t, pl)
			if len(got) == 0 {
				t.Fatal("empty chunk")
			}
			chunkTotal = pl.Total
			if pl.Index == pl.Total {
				s.recordDigestResetOff()
				closed = true
			}
			return rdProposalJSON(t, recordDigest{
				Title:   "分段摘要",
				Summary: digestFact{Text: "分段设计草稿摘要。", Evidence: []string{got[0].ID}},
			}), nil
		case "synthesis":
			synthesisCalled = true
			return rdProposalJSON(t, recordDigest{
				Title:   "整份摘要",
				Summary: digestFact{Text: "整份设计草稿摘要。", Evidence: []string{clips[0].Key}},
			}), nil
		default:
			t.Fatalf("unexpected model mode %q", pl.Mode)
			return "", nil
		}
	}
	res := rdRunAction(t, s)
	if !closed || chunkTotal < 2 {
		t.Fatalf("last chunk close not exercised: closed=%v chunks=%d", closed, chunkTotal)
	}
	if synthesisCalled || hub.callCount() != chunkTotal {
		t.Fatalf("synthesis called or calls mismatch: synthesis=%v calls=%d chunks=%d", synthesisCalled, hub.callCount(), chunkTotal)
	}
	if strings.Contains(res.Toast, "已生成") {
		t.Fatalf("closed run reported success: %q", res.Toast)
	}
}
