package portrait

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthPortraitUnifiedFixture() (*Portrait, *store.State) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	st.Entries["pt-e-global"] = &entry.Entry{
		ID:     "pt-e-global",
		Facet:  entry.Workflow,
		Status: entry.Stable,
		Origin: entry.SelfReport,
		Choice: "图书编目先写分类号再写著者号",
		Count:  1,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/library-guide",
			Day:    "2026-11-01",
			N:      1,
		}},
	}
	st.Entries["pt-e-unstated"] = &entry.Entry{
		ID:        "pt-e-unstated",
		Facet:     entry.Workflow,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Choice:    "图书编目先写分类号再写著者号",
		Situation: "整理外文期刊合订本时",
		Exception: "地图册单独按地区编号",
		Count:     1,
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/lib-stacks",
			Day:          "2026-11-04",
			N:            1,
			Space:        "library",
			Workspace:    "stacks-b2",
			SessionClass: entry.SessionCodingAgent,
		}},
	}
	st.Entries["pt-e-garden"] = &entry.Entry{
		ID:        "pt-e-garden",
		Facet:     entry.Workflow,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Choice:    "苗圃灌溉优先选用雨水桶储水",
		Exception: "连续干旱超过十天改用井水",
		Count:     1,
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/garden-rain",
			Day:          "2026-11-06",
			N:            1,
			Space:        "garden",
			Workspace:    "rain-barrel",
			SessionClass: entry.SessionCodingAgent,
		}},
	}

	p := &Portrait{
		Version:     CurrentVersion,
		GeneratedAt: "2026-12-01T00:00:00Z",
		DataThrough: "2026-11-30",
		BioOverview: "花房与图书室日常维护记录摘要。",
		Sections: []DimensionSection{
			{
				Dimension: entry.PortraitDimValuesBeliefs,
				Group:     GroupGeneral,
				Claims: []PortraitClaim{
					{
						ID:          "pc-1",
						Dimension:   entry.PortraitDimValuesBeliefs,
						Text:        "图书编目先写分类号再写著者号",
						Status:      entry.PortraitStatusConfirmed,
						SourceKind:  SourceSelfStatement,
						Confidence:  ConfidenceHigh,
						EvidenceIDs: []string{"pt-e-global"},
						UpdatedAt:   "2026-11-01",
					},
					{
						ID:          "pc-2",
						Dimension:   entry.PortraitDimValuesBeliefs,
						Text:        "图书编目先写分类号再写著者号",
						Status:      entry.PortraitStatusConfirmed,
						SourceKind:  SourceMultiScene,
						Confidence:  ConfidenceHigh,
						EvidenceIDs: []string{"pt-e-unstated"},
						UpdatedAt:   "2026-11-04",
					},
					{
						ID:          "pc-3",
						Dimension:   entry.PortraitDimValuesBeliefs,
						Text:        "苗圃灌溉优先选用雨水桶储水",
						Status:      entry.PortraitStatusConfirmed,
						SourceKind:  SourceMultiScene,
						Confidence:  ConfidenceHigh,
						EvidenceIDs: []string{"pt-e-garden"},
						UpdatedAt:   "2026-11-06",
					},
				},
			},
		},
	}
	return p, st
}

func TestPortraitUnifiedLineOffByteIdentical(t *testing.T) {
	p, st := synthPortraitUnifiedFixture()
	legacy := p.ExportView()
	off := p.ExportViewWithOptions(st, ExportOptions{UnifiedLine: false})
	lb, _ := json.Marshal(legacy)
	ob, _ := json.Marshal(off)
	if string(lb) != string(ob) {
		t.Fatalf("off-mode ExportViewWithOptions differs from legacy:\nlegacy=%s\noff=%s", lb, ob)
	}
}

func TestPortraitCarrierEmitsRawFieldsWhenUnifiedOn(t *testing.T) {
	p, st := synthPortraitUnifiedFixture()
	view := p.ExportViewWithOptions(st, ExportOptions{UnifiedLine: true})
	if len(view.Claims) != 3 {
		t.Fatalf("upstream portrait carrier must preserve all 3 raw claims for downstream formatting, got %d", len(view.Claims))
	}
	for _, cl := range view.Claims {
		if strings.Contains(cl.Text, "〔出自") || strings.Contains(cl.Text, "适用：") || strings.Contains(cl.Text, "例外：") {
			t.Fatalf("upstream portrait carrier must keep raw Text without pre-formatted clauses or tails: %q", cl.Text)
		}
	}
}

func TestPortraitFormatViewLinesMergeAndAudit(t *testing.T) {
	p, st := synthPortraitUnifiedFixture()
	var audit exitline.AuditStats
	lines := p.FormatViewLines(st, ExportOptions{
		UnifiedLine: true,
		LineOptions: exitline.Options{Now: "2026-12-01"},
		Audit:       &audit,
	})
	if len(lines) != 2 {
		t.Fatalf("expected same-body portrait claims merged into 2, got %d: %+v", len(lines), lines)
	}
	if audit.MergedGroups != 1 || audit.Emitted != 2 {
		t.Fatalf("unexpected portrait unified audit stats: %+v", audit)
	}

	var libText, gardenText string
	for _, fc := range lines {
		if strings.Contains(fc.Line.Text, "图书编目先写分类号再写著者号") {
			libText = fc.Line.Text
		}
		if strings.Contains(fc.Line.Text, "苗圃灌溉优先选用雨水桶储水") {
			gardenText = fc.Line.Text
		}
	}
	// Merged claim has unlimited member -> no citation tail, preserves backing condition & exception.
	if strings.Contains(libText, "〔出自") {
		t.Fatalf("merged portrait claim with unlimited member must not carry tail: %q", libText)
	}
	if !strings.Contains(libText, "整理外文期刊合订本时") || !strings.Contains(libText, "地图册单独按地区编号") {
		t.Fatalf("merged portrait claim must preserve backing condition and exception: %q", libText)
	}
	// Unstated garden claim carries backing exception and citation tail at the end.
	if !strings.Contains(gardenText, "连续干旱超过十天改用井水") || !strings.Contains(gardenText, "〔出自") || !strings.HasSuffix(gardenText, "〕") {
		t.Fatalf("expected backing exception and trailing citation on unstated portrait claim: %q", gardenText)
	}

	// Over-budget omits full claim and increments OverBudgetDropped.
	var tightAudit exitline.AuditStats
	tight := p.FormatViewLines(st, ExportOptions{
		UnifiedLine: true,
		LineOptions: exitline.Options{Now: "2026-12-01", MaxBytes: 20},
		Audit:       &tightAudit,
	})
	if len(tight) != 0 || tightAudit.OverBudgetDropped == 0 {
		t.Fatalf("expected over-budget portrait claims omitted, got len=%d audit=%+v", len(tight), tightAudit)
	}
}

func TestPortraitFormatViewLinesConfirmedBeatsProposedAndDimensionsStaySeparate(t *testing.T) {
	_, st := synthPortraitUnifiedFixture()
	p := &Portrait{
		Version:     CurrentVersion,
		GeneratedAt: "2026-12-01T00:00:00Z",
		DataThrough: "2026-11-30",
		Sections: []DimensionSection{
			{
				Dimension: entry.PortraitDimValuesBeliefs,
				Group:     GroupGeneral,
				Claims: []PortraitClaim{
					{
						ID:          "pc-proposed",
						Dimension:   entry.PortraitDimValuesBeliefs,
						Text:        "图书编目先写分类号再写著者号",
						Status:      entry.PortraitStatusProposed,
						SourceKind:  SourceMultiScene,
						Confidence:  ConfidenceMedium,
						EvidenceIDs: []string{"pt-e-unstated"},
						UpdatedAt:   "2026-11-04",
					},
					{
						ID:          "pc-confirmed",
						Dimension:   entry.PortraitDimValuesBeliefs,
						Text:        "图书编目先写分类号再写著者号",
						Status:      entry.PortraitStatusConfirmed,
						SourceKind:  SourceSelfStatement,
						Confidence:  ConfidenceHigh,
						EvidenceIDs: []string{"pt-e-global"},
						UpdatedAt:   "2026-11-05",
					},
				},
			},
			{
				Dimension: entry.PortraitDimGuardrails,
				Group:     GroupGuardrails,
				Claims: []PortraitClaim{
					{
						ID:              "pc-guard",
						Dimension:       entry.PortraitDimGuardrails,
						Text:            "图书编目先写分类号再写著者号",
						Status:          entry.PortraitStatusConfirmed,
						GuardrailExempt: true,
						SourceKind:      SourceSelfStatement,
						Confidence:      ConfidenceHigh,
						EvidenceIDs:     []string{"pt-e-global"},
						UpdatedAt:       "2026-11-05",
					},
				},
			},
		},
	}

	lines := p.FormatViewLines(st, ExportOptions{
		UnifiedLine: true,
		LineOptions: exitline.Options{Now: "2026-12-01"},
	})
	if len(lines) != 2 {
		t.Fatalf("expected same-dimension claims merged and cross-dimension guardrail kept separate (2 lines), got %d: %+v", len(lines), lines)
	}
	var gotValues, gotGuard bool
	for _, fc := range lines {
		switch fc.Dimension {
		case entry.PortraitDimValuesBeliefs:
			gotValues = true
			if fc.Primary.ID != "pc-confirmed" || fc.Primary.Status != entry.PortraitStatusConfirmed {
				t.Fatalf("expected confirmed claim to beat proposed as primary, got %+v", fc.Primary)
			}
			if len(fc.Line.MergedIDs) != 2 {
				t.Fatalf("expected proposed claim merged into confirmed primary, got %v", fc.Line.MergedIDs)
			}
		case entry.PortraitDimGuardrails:
			gotGuard = true
			if fc.Primary.ID != "pc-guard" || len(fc.Line.MergedIDs) != 1 {
				t.Fatalf("different dimension must not merge with values_beliefs, got %+v", fc)
			}
		}
	}
	if !gotValues || !gotGuard {
		t.Fatalf("expected both values_beliefs (%v) and guardrails (%v)", gotValues, gotGuard)
	}
}

func TestPortraitClaimToExitItemFlags(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	cases := []struct {
		name      string
		claim     PortraitClaim
		wantSynth bool
		wantProt  bool
		wantConf  bool
	}{
		{
			name: "confirmed_guardrail",
			claim: PortraitClaim{
				ID: "pc-guard-ok", Dimension: entry.PortraitDimGuardrails,
				Status: entry.PortraitStatusConfirmed, Text: "Do not mistake draft notes for final specs",
			},
			wantSynth: true, wantProt: true, wantConf: false,
		},
		{
			name: "proposed_guardrail",
			claim: PortraitClaim{
				ID: "pc-guard-prop", Dimension: entry.PortraitDimGuardrails,
				Status: entry.PortraitStatusProposed, Text: "Tentative boundary awaiting confirmation",
			},
			wantSynth: true, wantProt: false, wantConf: false,
		},
		{
			name: "identity_stage",
			claim: PortraitClaim{
				ID: "pc-ident", Dimension: entry.PortraitDimIdentityStage,
				Status: entry.PortraitStatusConfirmed, Text: "Synthetic botanical archive curator",
			},
			wantSynth: true, wantProt: true, wantConf: false,
		},
		{
			name: "normal_values_beliefs",
			claim: PortraitClaim{
				ID: "pc-val", Dimension: entry.PortraitDimValuesBeliefs,
				Status: entry.PortraitStatusConfirmed, Text: "Prefers concise release checklists",
			},
			wantSynth: true, wantProt: false, wantConf: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, _ := DimSpecOf(tc.claim.Dimension)
			it := claimToExitItem(st, spec, tc.claim, settle.ClaimsContext{})
			if it.IsSynthesizedCarrier != tc.wantSynth || it.ProtectedCore != tc.wantProt || it.IsConfirmedHard != tc.wantConf {
				t.Fatalf("claimToExitItem(%s) = (synth=%v prot=%v conf=%v), want (%v %v %v)",
					tc.name, it.IsSynthesizedCarrier, it.ProtectedCore, it.IsConfirmedHard,
					tc.wantSynth, tc.wantProt, tc.wantConf)
			}
		})
	}
}
