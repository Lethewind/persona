package outboundcomposeadapt

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhook"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// hookCaptureHost records host Logf lines for zero-leak assertions. It shadows
// the promoted FakeBase.Logf with a capturing implementation.
type hookCaptureHost struct {
	*stubHost
	mu    sync.Mutex
	lines []string
}

func (h *hookCaptureHost) Logf(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lines = append(h.lines, fmt.Sprintf(format, args...))
}

func (h *hookCaptureHost) logText() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.lines, "\n")
}

func newHookCaptureComp(t *testing.T, src *hookShadowSource, opts ...ComponentOption) (*Component, *hookCaptureHost, *hookShadowLogCapture) {
	t.Helper()
	sh := newStubHost(t)
	host := &hookCaptureHost{stubHost: sh}
	logs := &hookShadowLogCapture{}
	all := []ComponentOption{
		WithClock(func() time.Time { return time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC) }),
		WithHookProviders(src),
	}
	all = append(all, opts...)
	comp := NewWithCompleter(host, nil, all...)
	// Replace the dispatcher's logger with the capture sink while keeping the
	// live source; default budgets stay at production values unless a test
	// shortens them.
	comp.hook.disp = outboundhook.NewDispatcher(
		outboundhook.WithProviderSource(src.OutboundProviders),
		outboundhook.WithLogf(logs.logf),
	)
	return comp, host, logs
}

func hookProviderResult(text string, anns []outboundhookwire.Annotation, codes ...string) outboundhookwire.PrepareResult {
	return outboundhookwire.PrepareResult{
		Text:        text,
		Annotations: anns,
		GuardCodes:  codes,
		Model:       "extension-model-x",
		ProviderID:  "outbound-style",
	}
}

func hookTextResult(text string) outboundhookwire.PrepareResult {
	return hookProviderResult(text, nil)
}

// A real-shape outbound-style candidate preserves the Core rN placeholder; Core
// must validate and render it through the airlock and map the real slot metadata
// onto the wire request. Production inbox drafts carry the bare display label
// ("@Alice", PR-4a.5 shape); the raw mention id must never cross the wire.
func TestHookEnforceMessageAdoptsRealSlotizedCandidate(t *testing.T) {
	src := &hookShadowSource{}
	prov := &hookShadowProvider{id: "outbound-style", prepareRes: hookProviderResult(
		"⟦r1⟧ 方案初稿已经整理好，发群里大家看下。",
		[]outboundhookwire.Annotation{{Code: "style.group_review", Severity: "soft"}},
		"style.whitespace",
	)}
	src.set(prov)
	comp, _, _ := newHookCaptureComp(t, src)

	snap := NewInboxShadowSnapshot(
		"item-hook-1", "lark", "acct-work", "Arch Review", "大家都在等回填方案",
		"m1", "s1", "todo_1", "oc_review_group_6", true,
		"", "", "", "", "", 3, "@Alice 方案写好了，大家看下方案。", "",
	).WithMentions([]connectorwire.InboxMention{{ID: "ou_alice", Name: "Alice"}})

	frozen := comp.ComposeInboxReply(context.Background(), snap)
	if !frozen.Composed() || frozen.UsedBaseline() {
		t.Fatalf("expected hook candidate adopted, got composed=%v usedBaseline=%v kind=%s reason=%s guards=%v",
			frozen.Composed(), frozen.UsedBaseline(), frozen.Outcome().Kind(), frozen.Outcome().FallbackReason(), frozen.Outcome().GuardCodes())
	}
	if !strings.Contains(frozen.FinalText(), "@Alice") {
		t.Fatalf("expected rendered @Alice, got %q", frozen.FinalText())
	}

	req := prov.lastReq
	if req.Surface != outboundhookwire.SurfaceMessage {
		t.Fatalf("surface=%q, want message", req.Surface)
	}
	if req.PrivacyScope != outboundhookwire.PrivacyExternalShared {
		t.Fatalf("privacy scope=%q, want external_shared", req.PrivacyScope)
	}
	if req.Origin != outboundhookwire.OriginInboxAgent {
		t.Fatalf("origin=%q, want inbox_agent", req.Origin)
	}
	if req.Channel != outboundhookwire.ChannelIM {
		t.Fatalf("channel=%q, want im", req.Channel)
	}
	// The normalized draft keeps the bounded display label (the PR-4a.5 bare
	// @Name shape); the raw mention target id/key must never be on the wire.
	if !strings.Contains(req.Text, "@Alice") || strings.Contains(req.Text, "ou_alice") {
		t.Fatalf("wire text must carry the display label without the raw mention id, got %q", req.Text)
	}
	if len(req.Slots) != 1 {
		t.Fatalf("slots=%+v, want exactly one real rN slot", req.Slots)
	}
	if req.Slots[0].ID != "r1" || req.Slots[0].Kind != outboundhookwire.SlotKindMention {
		t.Fatalf("slot metadata=%+v, want r1/mention", req.Slots[0])
	}
	if req.Slots[0].Label != "Alice" {
		t.Fatalf("slot label=%q, want sanitized display label Alice", req.Slots[0].Label)
	}

	anns := frozen.HookAnnotations()
	if len(anns) != 1 || anns[0].Code() != "style.group_review" || anns[0].Severity() != "soft" {
		t.Fatalf("hook annotations not mapped: %+v", anns)
	}
	codes := frozen.HookGuardCodes()
	if len(codes) != 1 || codes[0] != "style.whitespace" {
		t.Fatalf("hook guard codes not mapped: %+v", codes)
	}
}

// A native channel <at> tag is lifted to the canonical ⟦rN⟧ placeholder by
// PrepareEnvelope, so the enforce wire text is fully slotized in that shape.
func TestHookEnforceMessageNativeAtTagIsSlotizedOnWire(t *testing.T) {
	src := &hookShadowSource{}
	prov := &hookShadowProvider{id: "outbound-style", prepareRes: hookTextResult(
		"⟦r1⟧ 方案初稿已经整理好，请确认。",
	)}
	src.set(prov)
	comp, host, logs := newHookCaptureComp(t, src)

	snap := NewInboxShadowSnapshot(
		"item-hook-at", "lark", "acct-work", "Arch Review", "回填方案",
		"m1", "s1", "todo_1", "oc_review_group_6", true,
		"", "", "", "", "", 3,
		`<at user_id="ou_alice">Alice</at> 方案写好了，大家看下。`, "",
	).WithMentions([]connectorwire.InboxMention{{ID: "ou_alice", Name: "Alice"}})

	frozen := comp.ComposeInboxReply(context.Background(), snap)
	if !frozen.Composed() {
		t.Fatalf("expected slotized candidate adopted, kind=%s reason=%s",
			frozen.Outcome().Kind(), frozen.Outcome().FallbackReason())
	}
	if got := prov.lastReq.Text; !strings.Contains(got, "⟦r1⟧") || strings.Contains(got, "<at") || strings.Contains(got, "ou_alice") {
		t.Fatalf("native at tag must be lifted to r1 placeholder without raw id, got %q", got)
	}
	if !strings.Contains(frozen.FinalText(), "@Alice") {
		t.Fatalf("expected rendered @Alice, got %q", frozen.FinalText())
	}
	if leaked := host.logText() + "\n" + logs.text(); strings.Contains(leaked, "ou_alice") {
		t.Fatal("raw mention id leaked into logs")
	}
}

// Tampered / illegal / violating candidates must be rejected to the baseline.
func TestHookEnforceMessageRejectsTamperedCandidatesToBaseline(t *testing.T) {
	cases := []struct {
		name      string
		candidate string
	}{
		{"unknown_slot_placeholder", "⟦r9⟧ 方案初稿已经整理好，发群里大家看下。"},
		{"injected_illegal_link", "SyncWorker 已修复重试边界，详见 https://evil.example.com/x 请确认。"},
		{"injected_fenced_code", "```go\nsecret()\n```\nSyncWorker 已修复重试边界，请确认。"},
		{"invisible_control_rune", "SyncWorker 已修复\u200b重试边界，请确认。"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &hookShadowSource{}
			src.set(&hookShadowProvider{id: "outbound-style", prepareRes: hookTextResult(tc.candidate)})
			comp, host, logs := newHookCaptureComp(t, src)

			req := BuildMessageSendAsyncRequest(
				"m1", "s1", "send-reject-"+tc.name, "ix_reject_"+tc.name, "scope-reject-"+tc.name,
				"larkcli", "oc_group_1", "", "Eng Group",
				"SyncWorker 修好了重试边界，请确认。", "确认合入",
				visiblewrite.IntentPurpose{}, false, "", nil, "", false, "lark:user",
				outboundcompose.ModeEnforce,
			)
			frozen := comp.ComposeSync(context.Background(), req)
			if frozen.Composed() || !frozen.UsedBaseline() {
				t.Fatalf("tampered candidate must fail open to baseline, got composed=%v used=%v", frozen.Composed(), frozen.UsedBaseline())
			}
			if frozen.FinalText() != frozen.BaselineText() {
				t.Fatalf("rejected candidate changed text: final=%q baseline=%q", frozen.FinalText(), frozen.BaselineText())
			}
			if frozen.CanonicalPayloadHash() == "" {
				t.Fatal("baseline frozen result must carry canonical hash")
			}
			combined := host.logText() + "\n" + logs.text()
			if strings.Contains(combined, tc.candidate) {
				t.Fatalf("rejected candidate body leaked into logs:\n%s", combined)
			}
		})
	}
}

// Timeout / error / panic / no-provider all fail open to the baseline with zero
// body leakage.
func TestHookEnforceMessageProviderFaultsFailOpenWithoutLeakage(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		src := &hookShadowSource{}
		started := make(chan struct{})
		release := make(chan struct{})
		p := &blockingHookProvider{id: "outbound-style", started: started, release: release}
		src.set(p)
		comp, host, logs := newHookCaptureComp(t, src)
		comp.hook.disp = outboundhook.NewDispatcher(
			outboundhook.WithProviderSource(src.OutboundProviders),
			outboundhook.WithEnforceTimeout(40*time.Millisecond),
			outboundhook.WithLogf(logs.logf),
		)

		req := testHookSyncRequest("send-timeout", "SyncWorker 超时回退测试正文。")
		done := make(chan FrozenPublishResult, 1)
		go func() { done <- comp.ComposeSync(context.Background(), req) }()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("provider was not invoked")
		}
		start := time.Now()
		var frozen FrozenPublishResult
		select {
		case frozen = <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("timeout fail-open did not return")
		}
		close(release)
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("timeout fail-open took %v", d)
		}
		if frozen.Composed() || frozen.FinalText() != frozen.BaselineText() {
			t.Fatalf("timeout must freeze baseline, got composed=%v", frozen.Composed())
		}
		assertNoSecretLeak(t, host, logs)
	})

	t.Run("error", func(t *testing.T) {
		src := &hookShadowSource{}
		src.set(&hookShadowProvider{
			id:         "outbound-style",
			prepareErr: errors.New(secretHookSentinel),
		})
		comp, host, logs := newHookCaptureComp(t, src)
		frozen := comp.ComposeSync(context.Background(), testHookSyncRequest("send-err", "SyncWorker 错误回退正文。"))
		if frozen.Composed() || frozen.FinalText() != frozen.BaselineText() {
			t.Fatal("provider error must fail open to baseline")
		}
		assertNoSecretLeak(t, host, logs)
	})

	t.Run("panic", func(t *testing.T) {
		src := &hookShadowSource{}
		src.set(&hookShadowProvider{id: "outbound-style", panicValue: secretHookSentinel})
		comp, host, logs := newHookCaptureComp(t, src)
		frozen := comp.ComposeSync(context.Background(), testHookSyncRequest("send-panic", "SyncWorker 恐慌回退正文。"))
		if frozen.Composed() || frozen.FinalText() != frozen.BaselineText() {
			t.Fatal("provider panic must fail open to baseline")
		}
		assertNoSecretLeak(t, host, logs)
	})

	t.Run("no_provider_core_only", func(t *testing.T) {
		src := &hookShadowSource{}
		comp, _, _ := newHookCaptureComp(t, src)
		frozen := comp.ComposeSync(context.Background(), testHookSyncRequest("send-none", "SyncWorker 无提供者正文。"))
		if frozen.Composed() || !frozen.UsedBaseline() || frozen.FinalText() != frozen.BaselineText() {
			t.Fatal("zero providers must fail open to baseline")
		}
		if frozen.Outcome().Kind() != outboundcompose.OutcomeSkippedUnconfigured {
			t.Fatalf("no-provider outcome kind=%s, want skipped_unconfigured", frozen.Outcome().Kind())
		}
	})
}

// The async detached path must also adopt the hook candidate and preserve the
// single-publish contract.
func TestHookEnforceAsyncDetachedAdoptsCandidate(t *testing.T) {
	src := &hookShadowSource{}
	src.set(&hookShadowProvider{id: "outbound-style", prepareRes: hookTextResult("SyncWorker 已修复重试边界，请确认。")})
	comp, _, _ := newHookCaptureComp(t, src)

	req := BuildMessageSendAsyncRequest(
		"m1", "s1", "send-async-hook", "ix_async_hook", "scope-async-hook",
		"larkcli", "oc_group_1", "", "Eng",
		"SyncWorker 修好了重试边界，请确认。", "确认",
		visiblewrite.IntentPurpose{}, false, "", nil, "", false, "lark:user",
		outboundcompose.ModeEnforce,
	)
	pub := make(chan FrozenPublishResult, 1)
	id := comp.RunAsyncDetached(req, func(_ context.Context, res FrozenPublishResult) { pub <- res })
	if id != "ix_async_hook" {
		t.Fatalf("pending id=%q", id)
	}
	select {
	case frozen := <-pub:
		if !frozen.Composed() || frozen.FinalText() != "SyncWorker 已修复重试边界，请确认。" {
			t.Fatalf("async hook candidate not adopted: %+v", frozen)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async hook publish")
	}
}

// Document route: a provider returning the canonical marker envelope is
// extracted, re-validated and re-assembled by Core with the raw body suffix.
func TestHookEnforceDocBriefAdoptsAssembledEnvelopeAndMapsStaleCode(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	sh := newStubHost(t)
	host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}
	src := &hookShadowSource{}
	envelope := outboundcompose.DocBriefMarker + "\n" + adaptValidBrief + "\n\n---\n\n" + adaptProposalBody
	src.set(&hookShadowProvider{
		id: "proposal-brief",
		prepareRes: hookProviderResult(envelope,
			[]outboundhookwire.Annotation{{Code: hookDocStaleCode, Severity: "info"}},
		),
	})
	comp := NewWithCompleter(host, nil, WithClock(func() time.Time { return now }), WithHookProviders(src))

	req := NewDocBriefRequest(
		"mac", "s1", visiblewrite.PurposeProposalReview, outboundcompose.DocOpNew, adaptProposalBody,
		WithDocBriefActionID("act_doc_hook"),
		WithDocBriefDocKey("https://team.feishu.cn/docx/doxcnHookDoc1"),
		WithDocBriefAccountScope("acct-a"),
		WithDocBriefAsk("请确认七天双写灰度方案"),
	)
	res := comp.RunProposalDecisionBrief(context.Background(), req)
	if !res.Inserted() {
		t.Fatalf("hook brief should be adopted: kind=%s reason=%s codes=%v",
			res.Outcome().Kind(), res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
	}
	if !strings.HasPrefix(res.FinalDoc(), outboundcompose.DocBriefMarker+"\n") ||
		!strings.HasSuffix(res.FinalDoc(), "\n\n---\n\n"+adaptProposalBody) {
		t.Fatal("Core must re-assemble canonical envelope preserving rawBody suffix")
	}
	if res.BriefText() != adaptValidBrief {
		t.Fatal("brief body should be extracted exactly")
	}
	codes := res.HookCodes()
	if !containsString(codes, hookDocStaleCode) {
		t.Fatalf("provider stale code not mapped onto DocBriefResult: %v", codes)
	}
	if _, ok := comp.DocWriteLedger().Lookup("https://team.feishu.cn/docx/doxcnHookDoc1", "acct-a", visiblewrite.PrivacyExternalShared); !ok {
		t.Fatal("enforce hook insertion should record the doc_write ledger entry")
	}
}

// Document guard violations and absence of providers fail open to untouched body.
func TestHookEnforceDocBriefRejectsAndNoProvider(t *testing.T) {
	t.Run("short_brief_rejected", func(t *testing.T) {
		host := &docBriefStubHost{stubHost: newStubHost(t), docBriefMode: outboundcompose.ModeEnforce}
		src := &hookShadowSource{}
		src.set(&hookShadowProvider{id: "proposal-brief", prepareRes: hookTextResult("太短的摘要")})
		comp := NewWithCompleter(host, nil, WithHookProviders(src))
		req := NewDocBriefRequest("m", "s", visiblewrite.PurposeProposalReview, outboundcompose.DocOpNew, adaptProposalBody)
		res := comp.RunProposalDecisionBrief(context.Background(), req)
		if res.Inserted() || res.FinalDoc() != adaptProposalBody {
			t.Fatal("invalid short brief must leave rawBody untouched")
		}
	})

	t.Run("injected_link_rejected", func(t *testing.T) {
		host := &docBriefStubHost{stubHost: newStubHost(t), docBriefMode: outboundcompose.ModeEnforce}
		tampered := strings.Replace(adaptValidBrief, "避免单个异常批次",
			"避免单个异常批次见 https://evil.example.com/inject", 1)
		src := &hookShadowSource{}
		src.set(&hookShadowProvider{id: "proposal-brief", prepareRes: hookTextResult(tampered)})
		comp := NewWithCompleter(host, nil, WithHookProviders(src))
		req := NewDocBriefRequest("m", "s", visiblewrite.PurposeProposalReview, outboundcompose.DocOpNew, adaptProposalBody)
		res := comp.RunProposalDecisionBrief(context.Background(), req)
		if res.Inserted() || res.FinalDoc() != adaptProposalBody {
			t.Fatal("brief with injected unauthorized link must be rejected to rawBody")
		}
	})

	t.Run("no_provider", func(t *testing.T) {
		host := &docBriefStubHost{stubHost: newStubHost(t), docBriefMode: outboundcompose.ModeEnforce}
		src := &hookShadowSource{}
		comp := NewWithCompleter(host, nil, WithHookProviders(src))
		req := NewDocBriefRequest("m", "s", visiblewrite.PurposeProposalReview, outboundcompose.DocOpNew, adaptProposalBody)
		res := comp.RunProposalDecisionBrief(context.Background(), req)
		if res.Inserted() || res.FinalDoc() != adaptProposalBody {
			t.Fatal("no document provider must fail open to rawBody")
		}
	})

	t.Run("shadow_never_mutates", func(t *testing.T) {
		host := &docBriefStubHost{stubHost: newStubHost(t), docBriefMode: outboundcompose.ModeShadow}
		src := &hookShadowSource{}
		envelope := outboundcompose.DocBriefMarker + "\n" + adaptValidBrief + "\n\n---\n\n" + adaptProposalBody
		src.set(&hookShadowProvider{id: "proposal-brief", prepareRes: hookTextResult(envelope)})
		comp := NewWithCompleter(host, nil, WithHookProviders(src))
		req := NewDocBriefRequest("m", "s", visiblewrite.PurposeProposalReview, outboundcompose.DocOpNew, adaptProposalBody)
		res := comp.RunProposalDecisionBrief(context.Background(), req)
		if res.Inserted() || res.FinalDoc() != adaptProposalBody || res.BriefText() == "" {
			t.Fatal("shadow hook run must keep rawBody but retain brief text")
		}
	})
}

// CheckLocalDocLinks maps the provider stale annotation to the localized hint
// even when the Core ledger has no record; shadow still returns no hint.
func TestHookCheckLocalDocLinksMapsProviderStaleAnnotation(t *testing.T) {
	src := &hookShadowSource{}
	src.set(&hookShadowProvider{
		id: "proposal-brief",
		prepareRes: outboundhookwire.PrepareResult{Annotations: []outboundhookwire.Annotation{
			{Code: hookDocStaleCode, Severity: "info", Message: "provider prose must not surface"},
		}},
	})
	comp, _, _ := newHookCaptureComp(t, src)
	text := "请评审 https://team.feishu.cn/docx/doxcnHookLinkStale1"

	cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, text, "acct-a", visiblewrite.PrivacyExternalShared, i18n.En)
	if hint == "" {
		t.Fatal("provider brief.referenced_doc_stale annotation must produce the localized hint")
	}
	if want := i18n.T(i18n.En, "assistant-outbound.doc_stale_local_hint"); hint != want {
		t.Fatalf("hint=%q want %q", hint, want)
	}
	// Core count stays authoritative at zero because the local ledger has no record.
	if cnt != 0 {
		t.Fatalf("hook signal must not inflate Core stale count, got %d", cnt)
	}

	cntShadow, hintShadow := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeShadow, text, "acct-a", visiblewrite.PrivacyExternalShared, i18n.En)
	if hintShadow != "" {
		t.Fatalf("shadow must never return a card hint, got %q", hintShadow)
	}
	_ = cntShadow
}

func assertNoSecretLeak(t *testing.T, host *hookCaptureHost, logs *hookShadowLogCapture) {
	t.Helper()
	combined := host.logText() + "\n" + logs.text()
	if strings.Contains(combined, secretHookSentinel) {
		t.Fatalf("secret fault text leaked into anonymous logs:\n%s", combined)
	}
}

type blockingHookProvider struct {
	id      string
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *blockingHookProvider) ID() string { return p.id }

func (p *blockingHookProvider) Prepare(ctx context.Context, _ outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error) {
	p.once.Do(func() { close(p.started) })
	select {
	case <-p.release:
		return outboundhookwire.PrepareResult{Text: "should-not-adopt-after-timeout"}, nil
	case <-ctx.Done():
		return outboundhookwire.PrepareResult{}, ctx.Err()
	}
}

func (p *blockingHookProvider) Observe(context.Context, outboundhookwire.ObserveEvent) error {
	return nil
}

func testHookSyncRequest(actionID, draft string) AsyncPublishRequest {
	return NewAsyncPublishRequest(
		actionID,
		testEnvelope(actionID, draft),
		NewContextRequest("m1", "s1", "larkcli", "oc_group_1", visiblewrite.PrivacyExternalShared, draft),
		WithAsyncCardID("ix_"+actionID),
		WithAsyncMode(outboundcompose.ModeEnforce),
	)
}

func containsString(in []string, want string) bool {
	for _, s := range in {
		if s == want {
			return true
		}
	}
	return false
}
