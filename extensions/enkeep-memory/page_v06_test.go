package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Synthetic placeholders only: the v0.6 light UI (promotion basis, [硬·再犯升格] badge and one-tap step-down,
// standing_auto_promote shadow state on the ledger and health pages) in both languages.
func TestV06LedgerUI_BasisEscalationAndShadow(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	a, _, _ := v05UIApp(t)
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-esc-1"] = &ledger.LedgerRule{
			ID: "lr-esc-1", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
			Text: "Verify primary records before reporting metrics", Status: ledger.StatusHard, Origin: ledger.OriginExtracted,
			ConfirmedBy: "evidence_auto", ConfirmedAt: "2026-11-20", HardReason: ledger.HardViolationPromoted,
			EvidenceCount: 4, DistinctDays: []string{"2026-11-10"}, ViolationCount: 2, RecentViol14d: 2,
			FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28", LastViolationAt: "2026-11-28",
			PromotionBasis: &ledger.PromotionBasis{ISOWeeks: 3, SceneTypes: []string{"assistant_chat", "decision_card"},
				QuoteIDs: []string{"q-1", "q-2"}, Method: ledger.PromotionMethod1107Strict},
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, loc := range []string{"zh-Hans", "en"} {
		render(t, a, page{Tab: tabStart, Open: "ledger"}, loc)
		render(t, a, page{Tab: tabStart, Open: "lr:lr-esc-1"}, loc)
	}
	_, list := render(t, a, page{Tab: tabStart, Open: "ledger"}, "zh-Hans")
	for _, want := range []string{"[多次纠正后调整]", "依据 3 周 · 2 类场景 · 原话 2", "仅记录建议，暂不自动生效", "条建议正在观察"} {
		if !strings.Contains(list, want) {
			t.Errorf("ledger page missing %q", want)
		}
	}
	_, detail := render(t, a, page{Tab: tabStart, Open: "lr:lr-esc-1"}, "zh-Hans")
	if !strings.Contains(detail, "ledger:unhard:lr-esc-1") || !strings.Contains(detail, "因近期多次不符合而自动调整为必须遵守") {
		t.Fatalf("detail page lacks the escalation line or step-down button: %s", detail)
	}

	res, _ := act(t, a, page{Tab: tabStart, Open: "lr:lr-esc-1"}, "ledger:unhard:lr-esc-1", nil, "zh-Hans")
	if res.Toast != "已改回日常要求" {
		t.Fatalf("unhard toast = %q", res.Toast)
	}
	if r := a.ledgerSnapshot().Rules["lr-esc-1"]; r.Status != ledger.StatusActive || r.HardReason != "" {
		t.Fatalf("step-down result: %+v", r)
	}
	_, detail = render(t, a, page{Tab: tabStart, Open: "lr:lr-esc-1"}, "zh-Hans")
	if strings.Contains(detail, "ledger:unhard:") {
		t.Fatal("step-down button still offered on an active rule")
	}

	hv, err := a.health(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(hv); err != nil {
		t.Fatalf("health view failed CheckView: %v", err)
	}
	hb, _ := json.Marshal(hv)
	if !strings.Contains(string(hb), "仅记录建议，暂不自动生效") {
		t.Fatal("health page lacks the shadow mode state")
	}

	// Hot switch through the hub's config update: active shows the open gate and drops cached extras.
	if err := a.UpdateConfig(json.RawMessage(`{"standing_auto_promote":"active"}`)); err != nil {
		t.Fatal(err)
	}
	if a.standingPromoteMode() != ledger.StandingAutoPromoteActive {
		t.Fatalf("mode after update = %q", a.standingPromoteMode())
	}
	_, list = render(t, a, page{Tab: tabStart, Open: "ledger"}, "zh-Hans")
	if !strings.Contains(list, "自动提高要求：已开启") {
		t.Fatal("ledger page lacks the active state after the config update")
	}
	if err := a.UpdateConfig(json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if a.standingPromoteMode() != ledger.StandingAutoPromoteShadow {
		t.Fatalf("an absent setting must fall back to shadow, got %q", a.standingPromoteMode())
	}
}
