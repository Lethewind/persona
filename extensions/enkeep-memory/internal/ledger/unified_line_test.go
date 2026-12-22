package ledger

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthLedgerUnifiedFixture() (*State, *store.State) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	st.Entries["k-global"] = &entry.Entry{
		ID:     "k-global",
		Facet:  entry.Workflow,
		Status: entry.Stable,
		Origin: entry.SelfReport,
		Choice: "烘焙完成后关闭烤箱总电源",
		Count:  1,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/kitchen-rules",
			Day:    "2026-11-10",
			N:      1,
		}},
	}
	st.Entries["k-unstated"] = &entry.Entry{
		ID:        "k-unstated",
		Facet:     entry.Workflow,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Choice:    "烘焙完成后关闭烤箱总电源",
		Situation: "制作酸面团面包时",
		Count:     1,
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/bakery-log",
			Day:          "2026-11-12",
			N:            1,
			Space:        "kitchen",
			Workspace:    "bakery",
			SessionClass: entry.SessionCodingAgent,
		}},
	}
	st.Entries["k-soup"] = &entry.Entry{
		ID:        "k-soup",
		Facet:     entry.Workflow,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Choice:    "炖汤转小火后半掩锅盖",
		Situation: "使用铸铁锅慢炖时",
		Exception: "熬高汤需要敞口收汁时除外",
		Count:     1,
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/soup-log",
			Day:          "2026-11-15",
			N:            1,
			Space:        "kitchen",
			Workspace:    "stove-north",
			SessionClass: entry.SessionCodingAgent,
		}},
	}

	s := &State{
		Rules: map[string]*LedgerRule{
			"lr-bake-1": {
				ID:             "lr-bake-1",
				Kind:           KindRule,
				Scope:          "global",
				Polarity:       PolarityCheck,
				Text:           "烘焙完成后关闭烤箱总电源",
				CompactText:    "烘焙完关总电源",
				Status:         StatusHard,
				Origin:         OriginUserAuthored,
				EvidenceCount:  2,
				EvidenceIDs:    []string{"k-global"},
				LastEvidenceAt: "2026-11-10",
				UserEdited:     true,
			},
			"lr-bake-2": {
				ID:             "lr-bake-2",
				Kind:           KindRule,
				Scope:          "global",
				Polarity:       PolarityCheck,
				Text:           "烘焙完成后关闭烤箱总电源",
				Exception:      "发酵保温模式除外",
				Status:         StatusActive,
				Origin:         OriginUserAuthored,
				EvidenceCount:  2,
				EvidenceIDs:    []string{"k-unstated"},
				LastEvidenceAt: "2026-11-12",
				UserEdited:     true,
			},
			"lr-soup-1": {
				ID:             "lr-soup-1",
				Kind:           KindRule,
				Scope:          "global",
				Polarity:       PolarityAct,
				Text:           "炖汤转小火后半掩锅盖",
				CompactText:    "炖汤半掩锅盖",
				Exception:      "熬高汤需要敞口收汁时除外",
				Poles:          []Pole{{When: "清汤", Choice: "留半指缝"}, {When: "浓汤", Choice: "盖严保温"}},
				Status:         StatusHard,
				Origin:         OriginUserAuthored,
				EvidenceCount:  2,
				EvidenceIDs:    []string{"k-soup"},
				LastEvidenceAt: "2026-11-15",
				UserEdited:     true,
			},
		},
	}
	return s, st
}

func TestLedgerUnifiedLineOffByteIdentical(t *testing.T) {
	s, st := synthLedgerUnifiedFixture()
	pol := DefaultPolicy()

	legacyRes := s.ExportResidentWithPolicy(st, "2026-12-01", pol)
	offRes := s.ExportResidentWithOptions(st, "2026-12-01", pol, ExportOptions{UnifiedLine: false})
	lb, _ := json.Marshal(legacyRes)
	ob, _ := json.Marshal(offRes)
	if string(lb) != string(ob) {
		t.Fatalf("off-mode ExportResidentWithOptions differs from legacy:\nlegacy=%s\noff=%s", lb, ob)
	}

	legacyAll := s.ExportAllWithPolicy(st, "2026-12-01", pol)
	offAll := s.ExportAllWithOptions(st, "2026-12-01", pol, ExportOptions{UnifiedLine: false})
	lab, _ := json.Marshal(legacyAll)
	oab, _ := json.Marshal(offAll)
	if string(lab) != string(oab) {
		t.Fatalf("off-mode ExportAllWithOptions differs from legacy:\nlegacy=%s\noff=%s", lab, oab)
	}
}

func TestLedgerCarrierEmitsRawFieldsWhenUnifiedOn(t *testing.T) {
	s, st := synthLedgerUnifiedFixture()
	pol := DefaultPolicy()

	// Upstream carrier export keeps raw fields (no pre-formatted condition block or citation tail)
	// so the downstream exit layer formats every line once without double formatting.
	items := s.ExportResidentWithOptions(st, "2026-12-01", pol, ExportOptions{UnifiedLine: true})
	if len(items) != 3 {
		t.Fatalf("expected 3 raw carrier ledger items, got %d", len(items))
	}
	for _, it := range items {
		if strings.Contains(it.Text, "适用：") || strings.Contains(it.Text, "〔出自") {
			t.Fatalf("upstream ledger carrier must keep raw Text without pre-formatted clauses: %+v", it)
		}
		if it.ID == "lr-bake-1" {
			if it.CompactText != "烘焙完关总电源" {
				t.Fatalf("carrier must preserve curated CompactText untouched: %+v", it)
			}
			if len(it.Poles) != 0 {
				t.Fatalf("expected no Poles on lr-bake-1, got %+v", it.Poles)
			}
		}
		if it.ID == "lr-soup-1" {
			if it.Exception != "熬高汤需要敞口收汁时除外" {
				t.Fatalf("carrier must preserve raw Exception: %+v", it)
			}
			if it.CompactText != "炖汤半掩锅盖" {
				t.Fatalf("carrier must keep curated CompactText separate from raw Poles: %+v", it)
			}
			if len(it.Poles) != 2 || it.Poles[0].When != "清汤" || it.Poles[0].Choice != "留半指缝" || it.Poles[1].When != "浓汤" || it.Poles[1].Choice != "盖严保温" {
				t.Fatalf("carrier must carry raw structured Poles: %+v", it.Poles)
			}
		}
	}
}

func TestLedgerFormatLinesMergeIdentityAndAudit(t *testing.T) {
	s, st := synthLedgerUnifiedFixture()
	pol := DefaultPolicy()

	var audit exitline.AuditStats
	lines := s.FormatResidentLines(st, "2026-12-01", pol, ExportOptions{
		UnifiedLine: true,
		Audit:       &audit,
	})
	if len(lines) != 2 {
		t.Fatalf("expected same-body bake rules merged into 2 total lines, got %d: %+v", len(lines), lines)
	}
	if audit.MergedGroups != 1 || audit.Emitted != 2 {
		t.Fatalf("unexpected ledger unified audit stats: %+v", audit)
	}

	var bakeLine, soupLine string
	for _, fr := range lines {
		if strings.Contains(fr.Line.Text, "烘焙完成后关闭烤箱总电源") {
			bakeLine = fr.Line.Text
			if fr.Primary.Status != StatusHard || fr.Line.Identity.Tier != exitline.IdentityHard {
				t.Fatalf("hard rule must win primary on merge: %+v", fr)
			}
		}
		if strings.Contains(fr.Line.Text, "炖汤转小火后半掩锅盖") {
			soupLine = fr.Line.Text
		}
	}
	if strings.Contains(bakeLine, "〔出自") {
		t.Fatalf("merged line with unlimited member must not carry citation tail: %q", bakeLine)
	}
	if !strings.Contains(bakeLine, "发酵保温模式除外") || !strings.Contains(bakeLine, "制作酸面团面包时") {
		t.Fatalf("merged line must preserve differing condition and exception: %q", bakeLine)
	}
	for _, want := range []string{"炖汤转小火后半掩锅盖", "清汤时→留半指缝；浓汤时→盖严保温", "熬高汤需要敞口收汁时除外", "〔出自"} {
		if !strings.Contains(soupLine, want) {
			t.Fatalf("unified ledger line missing %q: %q", want, soupLine)
		}
	}
	if !strings.HasSuffix(soupLine, "〕") {
		t.Fatalf("citation tail must appear last: %q", soupLine)
	}

	// Under a tight rune cap, confirmed-hard rules compact to stay within MaxBytes
	// while non-protected active rules drop over budget and increment OverBudgetDropped.
	var tightAudit exitline.AuditStats
	tight := s.FormatResidentLines(st, "2026-12-01", pol, ExportOptions{
		UnifiedLine: true,
		LineOptions: exitline.Options{MaxBytes: 30},
		Audit:       &tightAudit,
	})
	if len(tight) != 2 || tightAudit.HardLineCompacted != 2 {
		t.Fatalf("expected confirmed-hard rules compacted under tight cap, got len=%d audit=%+v", len(tight), tightAudit)
	}
	for _, fr := range tight {
		if utf8.RuneCountInString(fr.Line.Text) > 30 || !fr.Line.HardLineCompacted {
			t.Fatalf("confirmed-hard rule must stay <= 30 runes and mark HardLineCompacted: %+v", fr.Line)
		}
	}

	nonHardState := &State{
		Rules: map[string]*LedgerRule{
			"lr-active-long": {
				ID:             "lr-active-long",
				Kind:           KindRule,
				Scope:          "global",
				Text:           "烘焙完成后关闭烤箱总电源并记录温度检查表",
				Exception:      "发酵保温模式和低温烘干模式除外",
				Status:         StatusActive,
				Origin:         OriginUserAuthored,
				EvidenceCount:  2,
				LastEvidenceAt: "2026-11-12",
			},
		},
	}
	var dropAudit exitline.AuditStats
	dropped := nonHardState.FormatResidentLines(st, "2026-12-01", pol, ExportOptions{
		UnifiedLine: true,
		LineOptions: exitline.Options{MaxBytes: 20},
		Audit:       &dropAudit,
	})
	if len(dropped) != 0 || dropAudit.OverBudgetDropped != 1 {
		t.Fatalf("expected non-protected over-budget ledger line omitted, got len=%d audit=%+v", len(dropped), dropAudit)
	}
}

func TestLedgerFormatLinesActiveBeatsProposedAndDifferentLanesStaySeparate(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	s := &State{
		Rules: map[string]*LedgerRule{
			// Proposed rule sorts before Active by ID, yet Active MUST win primary on merge.
			"lr-01-proposed": {
				ID:     "lr-01-proposed",
				Kind:   KindRule,
				Scope:  "global",
				Text:   "图书借阅卡每月底统一盘点",
				Status: StatusProposed,
			},
			"lr-02-active": {
				ID:     "lr-02-active",
				Kind:   KindRule,
				Scope:  "global",
				Text:   "图书借阅卡每月底统一盘点",
				Status: StatusActive,
			},
			// Same text in a different lane (guardrail vs rule) must NOT merge.
			"lg-03-guard": {
				ID:              "lg-03-guard",
				Kind:            KindGuardrail,
				Scope:           "global",
				Text:            "图书借阅卡每月底统一盘点",
				Status:          StatusActive,
				GuardrailExempt: true,
			},
		},
	}

	lines := s.FormatAllLines(st, "2026-12-01", DefaultPolicy(), ExportOptions{UnifiedLine: true})
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines (rule lane merged, guardrail lane kept separate), got %d: %+v", len(lines), lines)
	}
	var rulePrimary, guardPrimary *LedgerRule
	for _, fr := range lines {
		switch fr.Line.Lane {
		case "rule":
			rulePrimary = fr.Primary
		case "guardrail":
			guardPrimary = fr.Primary
		}
	}
	if rulePrimary == nil || rulePrimary.ID != "lr-02-active" || rulePrimary.Status != StatusActive {
		t.Fatalf("active rule must win over proposed on same-lane merge, got %+v", rulePrimary)
	}
	if guardPrimary == nil || guardPrimary.ID != "lg-03-guard" {
		t.Fatalf("guardrail in separate lane must not be merged into rule lane, got %+v", guardPrimary)
	}
}

func TestLedgerRawPolesWithSemicolonAndScopeWithoutInternalPrefix(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	s := &State{
		Rules: map[string]*LedgerRule{
			"lr-semi-1": {
				ID:          "lr-semi-1",
				Kind:        KindRule,
				Scope:       "project:orchard-east",
				Text:        "炖汤转小火后按汤型处理锅盖",
				CompactText: "炖汤按汤型控盖",
				Poles: []Pole{
					{When: "清汤", Choice: "先撇浮油；再留半指缝"},
					{When: "浓汤", Choice: "转最小火；盖严保温"},
				},
				Status:         StatusHard,
				Origin:         OriginUserAuthored,
				EvidenceCount:  2,
				LastEvidenceAt: "2026-11-20",
				UserEdited:     true,
			},
			"lr-runtime-1": {
				ID:             "lr-runtime-1",
				Kind:           KindRule,
				Scope:          "runtime:greenhouse-cli",
				Text:           "记录温度前先校对传感器时间",
				Status:         StatusHard,
				Origin:         OriginUserAuthored,
				EvidenceCount:  2,
				LastEvidenceAt: "2026-11-21",
				UserEdited:     true,
			},
		},
	}

	// Carrier keeps raw Poles with embedded semicolons intact and keeps CompactText untouched.
	carrier := s.ExportResidentWithOptions(st, "2026-12-01", DefaultPolicy(), ExportOptions{UnifiedLine: true})
	var foundCarrier bool
	for _, it := range carrier {
		if it.ID == "lr-semi-1" {
			foundCarrier = true
			if it.CompactText != "炖汤按汤型控盖" {
				t.Fatalf("expected curated CompactText untouched, got %q", it.CompactText)
			}
			if len(it.Poles) != 2 || it.Poles[0].Choice != "先撇浮油；再留半指缝" || it.Poles[1].Choice != "转最小火；盖严保温" {
				t.Fatalf("raw Poles with embedded semicolons altered on carrier: %+v", it.Poles)
			}
		}
	}
	if !foundCarrier {
		t.Fatalf("expected lr-semi-1 in raw carrier export")
	}

	// Standalone formatted lines preserve semicolons inside pole choices and strip internal scope prefixes.
	lines := s.FormatResidentLines(st, "2026-12-01", DefaultPolicy(), ExportOptions{UnifiedLine: true})
	if len(lines) != 2 {
		t.Fatalf("expected 2 formatted ledger lines, got %d: %+v", len(lines), lines)
	}
	for _, fr := range lines {
		if strings.Contains(fr.Line.Text, "project:") || strings.Contains(fr.Line.Text, "runtime:") {
			t.Fatalf("internal scope prefix leaked into formatted line: %q", fr.Line.Text)
		}
		switch fr.Primary.ID {
		case "lr-semi-1":
			for _, want := range []string{"orchard-east", "清汤时→先撇浮油；再留半指缝；浓汤时→转最小火；盖严保温"} {
				if !strings.Contains(fr.Line.Text, want) {
					t.Fatalf("formatted pole line missing %q: %q", want, fr.Line.Text)
				}
			}
		case "lr-runtime-1":
			if !strings.Contains(fr.Line.Text, "greenhouse-cli") {
				t.Fatalf("expected human scope name without runtime: prefix, got %q", fr.Line.Text)
			}
		}
	}
}

func TestLedgerRuleToExitItemFlags(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	cases := []struct {
		name      string
		rule      *LedgerRule
		wantSynth bool
		wantProt  bool
		wantConf  bool
	}{
		{
			name: "confirmed_hard",
			rule: &LedgerRule{
				ID: "lr-conf-hard", Kind: KindRule, Status: StatusHard,
				Origin: OriginUserAuthored, UserEdited: true, Text: "Always run checksums before release",
			},
			wantSynth: true, wantProt: true, wantConf: true,
		},
		{
			name: "auto_hard",
			rule: &LedgerRule{
				ID: "lr-auto-hard", Kind: KindRule, Status: StatusHard,
				Origin: OriginExtracted, ConfirmedBy: "evidence_auto", HardReason: "violation_promoted", Text: "Verify staging backups weekly",
			},
			wantSynth: true, wantProt: true, wantConf: false,
		},
		{
			name: "active_guardrail",
			rule: &LedgerRule{
				ID: "lg-guard", Kind: KindGuardrail, Status: StatusActive,
				Origin: OriginUserAuthored, Text: "Do not treat dry-run errors as production incidents",
			},
			wantSynth: true, wantProt: true, wantConf: false,
		},
		{
			name: "active_normal_rule",
			rule: &LedgerRule{
				ID: "lr-normal", Kind: KindRule, Status: StatusActive,
				Origin: OriginExtracted, Text: "Keep release notes sorted by subsystem",
			},
			wantSynth: true, wantProt: false, wantConf: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			it := ruleToExitItem(st, tc.rule, settle.ClaimsContext{})
			if it.IsSynthesizedCarrier != tc.wantSynth || it.ProtectedCore != tc.wantProt || it.IsConfirmedHard != tc.wantConf {
				t.Fatalf("ruleToExitItem(%s) = (synth=%v prot=%v conf=%v), want (%v %v %v)",
					tc.name, it.IsSynthesizedCarrier, it.ProtectedCore, it.IsConfirmedHard,
					tc.wantSynth, tc.wantProt, tc.wantConf)
			}
		})
	}
}

func TestCanonicalScopeNameRejectsGenericProjectWordsPreservesRuntimeObjectTerms(t *testing.T) {
	generic := []string{
		"project", "projects",
		"runtime", "runtimes",
		"workspace", "workspaces",
		"repo", "repos", "repository", "repositories",
		"system", "systems",
		"default", "defaults",
		"general",
		"tool", "tools",
		"work",
		"object", "objects",
		"global",
		"main",
		"project:workspace",
		"project:main",
		"scope:project:repositories",
		"  RUNTIME  ",
	}
	for _, raw := range generic {
		if got := canonicalScopeName(raw); got != "" {
			t.Errorf("canonicalScopeName(%q) = %q, want empty", raw, got)
		}
		if terms := ledgerScopeSubjects("project:" + raw); len(terms) != 0 {
			t.Errorf("ledgerScopeSubjects(%q) = %v, want empty", "project:"+raw, terms)
		}
		if terms := entryScopeSubjects(entry.Scope{Kind: entry.ScopeProject, Name: raw}); len(terms) != 0 {
			t.Errorf("entryScopeSubjects(project:%q) = %v, want empty", raw, terms)
		}
	}
	if got := canonicalScopeName("  Orchard   App \t "); got != "orchard app" {
		t.Errorf("canonicalScopeName whitespace collapse = %q, want %q", got, "orchard app")
	}

	// Non-project runtime/object scopes preserve recall terms such as tools, system, default, repo, work.
	for _, tc := range []struct {
		scope entry.Scope
		want  string
	}{
		{scope: entry.Scope{Kind: entry.ScopeObject, Name: "tools"}, want: "object:tools"},
		{scope: entry.Scope{Kind: entry.ScopeRuntime, Name: "system"}, want: "runtime:system"},
		{scope: entry.Scope{Kind: entry.ScopeRuntime, Name: "default"}, want: "runtime:default"},
		{scope: entry.Scope{Kind: entry.ScopeObject, Name: "repo"}, want: "object:repo"},
		{scope: entry.Scope{Kind: entry.ScopeObject, Name: "work"}, want: "object:work"},
	} {
		terms := entryScopeSubjects(tc.scope)
		found := false
		for _, term := range terms {
			if term == tc.want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("entryScopeSubjects(%+v) = %v, missing %q", tc.scope, terms, tc.want)
		}
	}
	for _, raw := range []string{"runtime:system", "object:tools", "object:repo"} {
		if terms := ledgerScopeSubjects(raw); len(terms) == 0 {
			t.Errorf("ledgerScopeSubjects(%q) returned empty, want preserved recall terms", raw)
		}
	}
	for _, raw := range []string{"runtime:runtime", "object:object", "runtime:global"} {
		if terms := ledgerScopeSubjects(raw); len(terms) != 0 {
			t.Errorf("ledgerScopeSubjects(%q) = %v, want empty for bare placeholder", raw, terms)
		}
	}
}

func TestLedgerBackingProjectScopeIsolationGuards(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-orchard": {
			ID:     "e-orchard",
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Verify synthetic migration logs before cutting over orchard-app.",
			Object: "orchard-app",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-app"}},
		},
		"e-orchard-2": {
			ID:     "e-orchard-2",
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Archive synthetic migration logs after orchard-app cutover.",
			Object: "orchard-app",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-app"}},
		},
		"e-kiln": {
			ID:     "e-kiln",
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Verify synthetic kiln telemetry before cutover.",
			Object: "kiln-service",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "kiln-service"}},
		},
		"e-unscoped": {
			ID:     "e-unscoped",
			Facet:  entry.Tools,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Check synthetic batch daemon heartbeat.",
			Object: "batch-daemon",
			Scopes: []entry.Scope{{Kind: entry.ScopeRuntime, Name: "batch-daemon"}},
		},
	}}

	// Global, project:global, scope:project:global, and generic project:workspace never inherit project scopes.
	for _, scope := range []string{"global", "", "project:global", "scope:project:global", "project:workspace"} {
		rule := &LedgerRule{
			ID:          "lr-global-" + scope,
			Kind:        KindRule,
			Scope:       scope,
			Text:        "Always verify synthetic migration logs before cutover.",
			Status:      StatusProposed,
			EvidenceIDs: []string{"e-orchard"},
		}
		proj := projectLedgerBacking(rule, st)
		for _, s := range proj.InheritedSubjects {
			low := strings.ToLower(s)
			if strings.HasPrefix(low, "scope:project:") || strings.HasPrefix(low, "project:") {
				t.Fatalf("scope %q inherited project subject %q: %v", scope, s, proj.InheritedSubjects)
			}
		}
		merged := proj.MergeSubjects([]string{"migration-check", "scope:project:orchard-app", "scope:project:workspace"})
		for _, s := range merged {
			if strings.HasPrefix(strings.ToLower(s), "scope:project:") {
				t.Fatalf("scope %q MergeSubjects retained project scope marker %q: %v", scope, s, merged)
			}
		}
	}

	// Project-scoped rule strips foreign backing project markers while keeping its own.
	scopedRule := &LedgerRule{
		ID:          "lr-scoped-keep",
		Kind:        KindRule,
		Scope:       "project:orchard-app",
		Text:        "Verify synthetic migration logs before orchard-app cutover.",
		Status:      StatusProposed,
		EvidenceIDs: []string{"e-orchard", "e-kiln"},
	}
	scopedProj := projectLedgerBacking(scopedRule, st)
	scopedMerged := scopedProj.MergeSubjects([]string{"scope:project:workspace", "scope:project:kiln-service"})
	foundOrchard := false
	for _, s := range scopedMerged {
		if s == "scope:project:workspace" || s == "scope:project:kiln-service" {
			t.Fatalf("scoped rule leaked disallowed project marker %q: %v", s, scopedMerged)
		}
		if s == "scope:project:orchard-app" {
			foundOrchard = true
		}
	}
	if !foundOrchard {
		t.Fatalf("scoped rule missing scope:project:orchard-app after MergeSubjects: %v", scopedMerged)
	}

	// Runtime rule with mixed or conflicting backing inherits zero project markers.
	for _, tc := range []struct {
		name string
		ids  []string
	}{
		{name: "unscoped_plus_project", ids: []string{"e-unscoped", "e-kiln"}},
		{name: "two_projects", ids: []string{"e-orchard", "e-kiln"}},
	} {
		rtRule := &LedgerRule{
			ID:          "lr-rt-" + tc.name,
			Kind:        KindRule,
			Scope:       "runtime:batch-daemon",
			Text:        "Check synthetic daemon metrics before restart.",
			Status:      StatusProposed,
			EvidenceIDs: tc.ids,
		}
		proj := projectLedgerBacking(rtRule, st)
		merged := proj.MergeSubjects([]string{"scope:project:kiln-service"})
		for _, s := range merged {
			if strings.HasPrefix(strings.ToLower(s), "scope:project:") {
				t.Fatalf("mixed-backing runtime rule (%s) inherited %q: %v", tc.name, s, merged)
			}
		}
	}

	// Runtime rule whose backing entries unanimously share one project inherits that project.
	unanimousRule := &LedgerRule{
		ID:          "lr-rt-unanimous",
		Kind:        KindRule,
		Scope:       "runtime:batch-daemon",
		Text:        "Check synthetic daemon metrics for orchard-app.",
		Status:      StatusProposed,
		EvidenceIDs: []string{"e-orchard", "e-orchard-2"},
	}
	unanimousMerged := projectLedgerBacking(unanimousRule, st).MergeSubjects(nil)
	foundUnanimous := false
	for _, s := range unanimousMerged {
		if s == "scope:project:orchard-app" {
			foundUnanimous = true
		}
	}
	if !foundUnanimous {
		t.Fatalf("unanimous-backing runtime rule missing scope:project:orchard-app: %v", unanimousMerged)
	}
}
