package kbsrc

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// FitProfile preserves explicit [转述 · 来自 <SpeakerName>] attribution even when text or basis
// exceeds ProfileStoredMost (200 runes) and gets truncated, while strictly enforcing the Hub hard protocol limits
// (<= 8,000 B rendered size, <= 30 items per part, CheckProfile == nil).
func TestV05FitProfilePreservesReportedTagUnderTruncationAndBounds(t *testing.T) {
	longBody := strings.Repeat("这是很长的背景与工作风格描述内容", 20) // > 300 runes
	var cands []ProfileCandidate

	// 36 reported long facts + 36 reported deep inferences + views + reported commitments.
	for i := 0; i < 36; i++ {
		cands = append(cands, ProfileCandidate{
			Part:       PartFacts,
			Item:       ProfileItem{Text: fmt.Sprintf("事实-%02d %s", i, longBody), Sources: []string{"chats/c1/messages/2026-11-20.md"}},
			ReportedBy: "person-beta",
			Keep:       3_000_000 + i,
		})
		cands = append(cands, ProfileCandidate{
			Part: PartInferences,
			Item: ProfileItem{
				Text:    fmt.Sprintf("决策风格-%02d %s", i, longBody),
				Basis:   fmt.Sprintf("证据 %d 条；方面：decision_style；%s", i+1, strings.Repeat("补充说明依据", 35)),
				Sources: []string{"chats/c2/messages/2026-11-21.md"},
			},
			ReportedBy: "person-beta",
			Keep:       100 + i,
		})
	}
	cands = append(cands, ProfileCandidate{
		Part:       PartCommitments,
		Commitment: ProfileCommitment{Text: "承诺事项 " + longBody, Owes: OwesThem, Due: "2026-12-10", Sources: []string{"recordings/r1"}},
		ReportedBy: "person-alpha",
		Keep:       2_500_000,
	})
	cands = append(cands, ProfileCandidate{
		Part: PartViews,
		Item: ProfileItem{Text: "用户原话评价样本", Sources: []string{"user"}},
		Keep: 4_000_000,
	})

	prof, stats := FitProfile(cands)

	// 1. Hub protocol check MUST pass with zero violations under heavy stress payload.
	if err := CheckProfile(&prof); err != nil {
		t.Fatalf("CheckProfile failed: %v", err)
	}
	if n := ProfileBytes(&prof); n > ProfileBytesMost {
		t.Fatalf("ProfileBytes = %d, exceeds Hub limit %d", n, ProfileBytesMost)
	}
	for name, n := range map[string]int{
		"facts":       len(prof.Facts),
		"views":       len(prof.Views),
		"inferences":  len(prof.Inferences),
		"commitments": len(prof.Commitments),
	} {
		if n > ProfileItemsMost {
			t.Fatalf("part %s has %d items, exceeds Hub limit %d", name, n, ProfileItemsMost)
		}
	}
	if stats.Shortened == 0 || stats.Dropped == 0 {
		t.Fatalf("expected shortening and dropping under stress input, got %+v", stats)
	}

	// 2. Every kept reported fact MUST preserve [转述 · 来自 person-beta] AND stay <= ProfileStoredMost runes.
	if len(prof.Facts) == 0 {
		t.Fatal("expected kept facts")
	}
	for i, f := range prof.Facts {
		if !strings.Contains(f.Text, "[转述 · 来自 person-beta]") {
			t.Errorf("fact[%d] lost [转述 · 来自 person-beta] after truncation: %q", i, f.Text)
		}
		if r := utf8.RuneCountInString(f.Text); r > ProfileStoredMost {
			t.Errorf("fact[%d] rune count %d > %d", i, r, ProfileStoredMost)
		}
	}

	// 3. Verify reported fact, inference basis, and commitment all preserve [转述 · 来自 <SpeakerName>] after >200 rune truncation.
	smallProf, smallStats := FitProfile([]ProfileCandidate{
		{
			Part:       PartFacts,
			Item:       ProfileItem{Text: "长期负责平台发布 " + longBody, Sources: []string{"chats/c1/messages/2026-11-20.md"}},
			ReportedBy: "person-beta",
			Keep:       3_000_000,
		},
		{
			Part: PartInferences,
			Item: ProfileItem{
				Text:    "挑选果苗时要求先看根系长度照片",
				Basis:   "证据 2 条；只来自转述；" + strings.Repeat("非常详细的推理依据文字内容", 20),
				Sources: []string{"chats/c2/messages/2026-11-21.md"},
			},
			ReportedBy: "person-beta",
			Keep:       100,
		},
		{
			Part:       PartCommitments,
			Commitment: ProfileCommitment{Text: "周五前发出灰度方案 " + longBody, Owes: OwesThem, Due: "2026-12-10", Sources: []string{"recordings/r1"}},
			ReportedBy: "person-alpha",
			Keep:       2_500_000,
		},
	})
	if err := CheckProfile(&smallProf); err != nil {
		t.Fatalf("smallProf CheckProfile failed: %v", err)
	}
	if smallStats.Shortened < 3 {
		t.Fatalf("expected all 3 long fields shortened, stats=%+v", smallStats)
	}
	if len(smallProf.Facts) != 1 || !strings.Contains(smallProf.Facts[0].Text, "[转述 · 来自 person-beta]") {
		t.Fatalf("fact lost [转述 · 来自 person-beta] after truncation: %+v", smallProf.Facts)
	}
	if len(smallProf.Inferences) != 1 || !strings.Contains(smallProf.Inferences[0].Basis, "[转述 · 来自 person-beta]") {
		t.Fatalf("inference Basis lost [转述 · 来自 person-beta] after truncation: %+v", smallProf.Inferences)
	}
	if r := utf8.RuneCountInString(smallProf.Inferences[0].Basis); r > ProfileStoredMost {
		t.Fatalf("inference Basis rune count %d > %d", r, ProfileStoredMost)
	}
	if len(smallProf.Commitments) != 1 || !strings.Contains(smallProf.Commitments[0].Text, "[转述 · 来自 person-alpha]") {
		t.Fatalf("commitment lost [转述 · 来自 person-alpha] after truncation: %+v", smallProf.Commitments)
	}
	if r := utf8.RuneCountInString(smallProf.Commitments[0].Text); r > ProfileStoredMost {
		t.Fatalf("commitment Text rune count %d > %d", r, ProfileStoredMost)
	}
	rendered := RenderProfile(&smallProf)
	if !strings.Contains(rendered, "[转述 · 来自 person-beta]") || !strings.Contains(rendered, "[转述 · 来自 person-alpha]") || len(rendered) != ProfileBytes(&smallProf) {
		t.Fatalf("RenderProfile mismatch: len=%d bytes=%d\n%s", len(rendered), ProfileBytes(&smallProf), rendered)
	}
}
