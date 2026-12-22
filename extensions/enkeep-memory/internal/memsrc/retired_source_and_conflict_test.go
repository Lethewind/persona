package memsrc

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestHasRetiredSourceRefGenericGuard(t *testing.T) {
	active := map[string]bool{
		"docs/greenhouse-manual.md": true,
		"config/irrigation.yaml":    true,
		"docs/retired-schedule.md":  false,
		"recordings/rec-deleted-1":  false,
	}

	cases := []struct {
		name        string
		text        string
		sources     map[string]bool
		wantRetired bool
		wantRef     string
	}{
		{
			name:        "active_doc_passes",
			text:        "Follow docs/greenhouse-manual.md when misting ferns.",
			sources:     active,
			wantRetired: false,
		},
		{
			name:        "unregistered_repo_files_pass",
			text:        "Run scripts/ci.sh and update README.md and persona-extension.json before merging.",
			sources:     active,
			wantRetired: false,
		},
		{
			name:        "unregistered_doc_passes_under_explicit_retired_semantics",
			text:        "Consult docs/unregistered-orchard-log.md before pruning trees.",
			sources:     active,
			wantRetired: false,
		},
		{
			name:        "explicitly_false_source_flagged",
			text:        "Check docs/retired-schedule.md every Friday.",
			sources:     active,
			wantRetired: true,
			wantRef:     "docs/retired-schedule.md",
		},
		{
			name:        "explicitly_false_kb_ref_flagged",
			text:        "Verify action items from recordings/rec-deleted-1.",
			sources:     active,
			wantRetired: true,
			wantRef:     "recordings/rec-deleted-1",
		},
		{
			name:        "leading_dot_slash_normalized_match",
			text:        "Check ./docs/retired-schedule.md every Friday.",
			sources:     active,
			wantRetired: true,
			wantRef:     "./docs/retired-schedule.md",
		},
		{
			name:        "plain_rule_without_file_ref_passes",
			text:        "Always confirm before sending external announcements.",
			sources:     active,
			wantRetired: false,
		},
		{
			name:        "public_url_and_email_ignored",
			text:        "Email library@example.com or read https://example.com/guide.md for public hours.",
			sources:     active,
			wantRetired: false,
		},
		{
			name:        "nil_registry_fails_open",
			text:        "Check docs/retired-schedule.md every Friday.",
			sources:     nil,
			wantRetired: false,
		},
	}

	idx := entry.NewRetiredSourceIndex(active)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ref, retired := entry.HasRetiredSourceRef(tc.text, tc.sources)
			if retired != tc.wantRetired {
				t.Fatalf("HasRetiredSourceRef(%q) retired=%v (ref=%q), want %v", tc.text, retired, ref, tc.wantRetired)
			}
			if tc.wantRef != "" && ref != tc.wantRef {
				t.Fatalf("HasRetiredSourceRef(%q) ref=%q, want %q", tc.text, ref, tc.wantRef)
			}
			if tc.sources != nil {
				ref2, retired2 := idx.Match(tc.text)
				if retired2 != tc.wantRetired || ref2 != ref {
					t.Fatalf("RetiredSourceIndex.Match mismatch: got (%q,%v) want (%q,%v)", ref2, retired2, ref, retired)
				}
			}
		})
	}
}

func TestArbitrateConflictingStandingKeepsHigherAuthorityAndNewer(t *testing.T) {
	cands := []Candidate{
		{
			ID:                 "rule-old-allow",
			Text:               "[硬] Allow directly pushing greenhouse irrigation config to main without asking.",
			Bucket:             BucketContract,
			Hard:               true,
			PermissionPolarity: entry.PermissionGrantOrRelax,
			Subjects:           []string{"greenhouse", "irrigation"},
			Score:              80,
			Last:               "2026-11-01",
		},
		{
			ID:                 "rule-new-forbid",
			Text:               "[硬] Never push greenhouse irrigation config to main without confirmation.",
			Bucket:             BucketContract,
			Hard:               true,
			HardReason:         "user_confirmed",
			ConfirmedBy:        "user",
			UserOwned:          true,
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			Subjects:           []string{"greenhouse", "irrigation"},
			Score:              90,
			Last:               "2026-12-10",
		},
		{
			ID:       "rule-unrelated",
			Text:     "[硬] Keep library reading rooms quiet after sunset.",
			Bucket:   BucketContract,
			Hard:     true,
			Subjects: []string{"library"},
			Score:    85,
			Last:     "2026-12-05",
		},
	}

	kept, superseded := arbitrateConflictingStanding(cands)
	if len(kept) != 2 {
		t.Fatalf("expected 2 kept rules after arbitration, got %d (%+v)", len(kept), kept)
	}
	if superseded["rule-old-allow"] != "rule-new-forbid" {
		t.Fatalf("expected rule-old-allow superseded by rule-new-forbid, got %+v", superseded)
	}

	// Verify integrated enforcement inside nucleus4KResident (both explicit retired source and conflict),
	// while unregistered engineering doc references (README.md, scripts/ci.sh) stay admitted.
	candsWithRetired := append(cands,
		Candidate{
			ID:          "rule-retired-doc",
			Text:        "[硬] Sync tasks with docs/archived-tracker.md every evening.",
			Bucket:      BucketContract,
			Hard:        true,
			HardReason:  "user_confirmed",
			ConfirmedBy: "user",
			UserOwned:   true,
			Domain:      WireDomainGeneral,
			Score:       99,
			Last:        "2026-12-10",
		},
		Candidate{
			ID:          "rule-unregistered-ci",
			Text:        "[硬] Run scripts/ci.sh and check README.md before opening a pull request.",
			Bucket:      BucketContract,
			Hard:        true,
			HardReason:  "user_confirmed",
			ConfirmedBy: "user",
			UserOwned:   true,
			Domain:      WireDomainGeneral,
			Score:       98,
			Last:        "2026-12-10",
		},
	)
	chosen, traces := ResidentWithinWithOptions(candsWithRetired, Nucleus4KContentBudgetBytes, 50, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
		ActiveSources: map[string]bool{
			"docs/active-manual.md":    true,
			"docs/archived-tracker.md": false,
		},
	})
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		chosenIDs[c.ID] = true
	}
	if chosenIDs["rule-old-allow"] {
		t.Fatalf("superseded conflicting rule must not enter standing")
	}
	if chosenIDs["rule-retired-doc"] {
		t.Fatalf("explicitly retired-source rule must not enter standing")
	}
	if !chosenIDs["rule-unregistered-ci"] {
		t.Fatalf("unregistered scripts/ci.sh and README.md rule must NOT be flagged as retired")
	}
	if !chosenIDs["rule-new-forbid"] || !chosenIDs["rule-unrelated"] {
		t.Fatalf("expected winning and unrelated rules to remain standing, got %+v", chosenIDs)
	}

	traceByID := make(map[string]entry.ExitTraceItem, len(traces))
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if traceByID["rule-old-allow"].ExcludeReason != "superseded_conflict" {
		t.Fatalf("expected superseded_conflict trace for rule-old-allow, got %+v", traceByID["rule-old-allow"])
	}
	if traceByID["rule-retired-doc"].ExcludeReason != "retired_source_ref" {
		t.Fatalf("expected retired_source_ref trace for rule-retired-doc, got %+v", traceByID["rule-retired-doc"])
	}
}

func TestArbitrateConflictingStandingDoesNotCollideConsistentProhibitions(t *testing.T) {
	// Two restrictive rules with identical safety intent ("不允许..." vs "必须先确认...")
	// MUST NEVER be misclassified as opposing polarities and supersede each other.
	cands := []Candidate{
		{
			ID:       "rule-zh-forbid-1",
			Text:     "[硬] 不允许直接推送到主分支。",
			Bucket:   BucketContract,
			Hard:     true,
			Subjects: []string{"main-branch"},
			Score:    90,
			Last:     "2026-12-10",
		},
		{
			ID:       "rule-zh-confirm-2",
			Text:     "[硬] 推送到主分支前必须先确认。",
			Bucket:   BucketContract,
			Hard:     true,
			Subjects: []string{"main-branch"},
			Score:    88,
			Last:     "2026-12-09",
		},
		{
			ID:                 "rule-neutral-1",
			Text:               "[硬] 不允许未经审批合入温室配置变更。",
			Bucket:             BucketContract,
			Hard:               true,
			PermissionPolarity: entry.PermissionNeutral,
			Subjects:           []string{"greenhouse"},
			Score:              85,
			Last:               "2026-12-08",
		},
		{
			ID:                 "rule-restrict-2",
			Text:               "[硬] 合入温室配置变更前必须先确认。",
			Bucket:             BucketContract,
			Hard:               true,
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			Subjects:           []string{"greenhouse"},
			Score:              87,
			Last:               "2026-12-10",
		},
	}

	kept, superseded := arbitrateConflictingStanding(cands)
	if len(superseded) != 0 || len(kept) != len(cands) {
		t.Fatalf("consistent restrictive/neutral rules must not supersede each other: kept=%d superseded=%+v", len(kept), superseded)
	}
}

func TestCandidateConflictPolarityPrecisionAndGlobalZeroDrift(t *testing.T) {
	cases := []struct {
		name           string
		cand           Candidate
		wantPol        int
		wantGlobalHint string // optional assertion on unchanged entry.ClassifyPermissionPolarity
	}{
		{
			name:    "zh_bu_yun_xu_prohibit",
			cand:    Candidate{Text: "[硬] 不允许直接推送到主分支。"},
			wantPol: -1,
		},
		{
			name:    "zh_bu_xu_prohibit",
			cand:    Candidate{Text: "[硬] 不许未经审批自动合并分支。"},
			wantPol: -1,
		},
		{
			name:    "zh_bu_zhun_xu_prohibit",
			cand:    Candidate{Text: "[硬] 不准许擅自删除归档记录。"},
			wantPol: -1,
		},
		{
			name:    "zh_adjacent_bie_prohibit",
			cand:    Candidate{Text: "[硬] 别直接推送到主分支。"},
			wantPol: -1,
		},
		{
			name:    "zh_adjacent_wu_prohibit",
			cand:    Candidate{Text: "[硬] 勿自动合并温室配置变更。"},
			wantPol: -1,
		},
		{
			name:           "false_positive_guard_bieren",
			cand:           Candidate{Text: "[硬] 对别人的 PR 可以直接合并。"},
			wantPol:        1,
			wantGlobalHint: entry.PermissionGrantOrRelax,
		},
		{
			name:           "false_positive_guard_tebie",
			cand:           Candidate{Text: "[硬] 特别紧急时可以直接部署。"},
			wantPol:        1,
			wantGlobalHint: entry.PermissionGrantOrRelax,
		},
		{
			name:           "false_positive_guard_bu_zhun_que",
			cand:           Candidate{Text: "[硬] 数据不准确时直接删除缓存。"},
			wantPol:        1,
			wantGlobalHint: entry.PermissionGrantOrRelax,
		},
		{
			name:           "false_positive_guard_fenbie_adjacent",
			cand:           Candidate{Text: "[硬] 分别直接推送两个测试分支。"},
			wantPol:        1,
			wantGlobalHint: entry.PermissionGrantOrRelax,
		},
		{
			name:           "false_positive_guard_qubie",
			cand:           Candidate{Text: "[硬] 区别对待后直接发布草稿。"},
			wantPol:        1,
			wantGlobalHint: entry.PermissionGrantOrRelax,
		},
		{
			name:    "explicit_neutral_stays_zero",
			cand:    Candidate{Text: "[硬] 允许直接推送", PermissionPolarity: entry.PermissionNeutral},
			wantPol: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := candidateConflictPolarity(tc.cand); got != tc.wantPol {
				t.Fatalf("candidateConflictPolarity(%q) = %d, want %d", tc.cand.Text, got, tc.wantPol)
			}
			if tc.wantGlobalHint != "" {
				if gotGlobal := entry.ClassifyPermissionPolarity(StripStandingTag(tc.cand.Text), ""); gotGlobal != tc.wantGlobalHint {
					t.Fatalf("global entry.ClassifyPermissionPolarity(%q) drifted: got %q want %q", tc.cand.Text, gotGlobal, tc.wantGlobalHint)
				}
			}
		})
	}
}
