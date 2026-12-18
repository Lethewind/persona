package selfcheck

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestRenderEfficiencyAndBloatAcrossAllLocales(t *testing.T) {
	rep := assistantwire.SelfCheckReport{
		WindowHours: 24,
		Throughput: &assistantwire.SelfCheckThroughput{
			Efficiency: &assistantwire.SelfCheckEfficiency{
				TodosCompleted24h:        3,
				TodosCompleted7d:         12,
				PRDeliverables24h:        2,
				PRDeliverables7d:         9,
				AutoReviewClean7d:        6,
				AutoReviewBlocking7d:     2,
				AutoReviewFailed7d:       1,
				AutoReviewCleanRate7d:    0.75,
				TokensPerCompletedTodo7d: 125_000,
			},
		},
		InstructionBloat: &assistantwire.SelfCheckInstructionBloat{
			WarnCount:     1,
			CriticalCount: 1,
			Items: []assistantwire.SelfCheckBloatItem{
				{
					Kind:          assistantwire.SelfCheckBloatRepoInstruction,
					Target:        "persona/AGENTS.md",
					Bytes:         36 * 1024,
					Lines:         0, // exercises bytes-only formatter
					WarnBytes:     RepoInstructionWarnBytes,
					CriticalBytes: RepoInstructionCriticalBytes,
					Severity:      assistantwire.SelfCheckBloatCritical,
				},
				{
					Kind:          assistantwire.SelfCheckBloatAssistantNotes,
					Target:        "assistant.notes",
					Bytes:         14 * 1024,
					Lines:         220,
					WarnBytes:     AssistantNotesWarnBytes,
					CriticalBytes: AssistantNotesCriticalBytes,
					Severity:      assistantwire.SelfCheckBloatWarn,
				},
			},
		},
	}

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		r := rep
		r.Recommendations = BuildRecommendations(lang, &r, nil, 0, "", 10, 1, 5)
		r.Lines = RenderLines(lang, r, nil)
		joined := strings.Join(r.Lines, "\n")

		if strings.Contains(joined, "assistant-self_check.") ||
			strings.Contains(joined, "{") || strings.Contains(joined, "}") ||
			strings.Contains(joined, "()") || strings.Contains(joined, "\uff08\uff09") {
			t.Fatalf("[%s] invalid rendered output:\n%s", lang, joined)
		}
		for _, want := range []string{"125K", "75%", "persona/AGENTS.md", "36.0 KiB", "assistant.notes", "14.0 KiB", "220"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("[%s] missing %q in rendered lines:\n%s", lang, want, joined)
			}
		}
	}

	// Failed-only auto-review line renders cleanly across all locales without rate NaN or missing placeholders.
	failedOnly := &assistantwire.SelfCheckThroughput{
		Efficiency: &assistantwire.SelfCheckEfficiency{AutoReviewFailed7d: 2},
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		line := RenderEfficiencyLine(lang, failedOnly)
		if line == "" || strings.Contains(line, "{") || strings.Contains(line, "assistant-self_check.") {
			t.Fatalf("[%s] bad failed-only efficiency line: %q", lang, line)
		}
	}

	// Zero or unknown efficiency produces empty line.
	if got := RenderEfficiencyLine(i18n.En, nil); got != "" {
		t.Fatalf("nil throughput line = %q, want empty", got)
	}
	if got := RenderEfficiencyLine(i18n.En, &assistantwire.SelfCheckThroughput{
		Efficiency: &assistantwire.SelfCheckEfficiency{Unknown: true},
	}); got != "" {
		t.Fatalf("unknown efficiency line = %q, want empty", got)
	}

	// Honest M12 metrics: unique PRs, effective pass rate alongside decided rate, and PR coverage.
	effRate := 6.0 / 9.0
	covRate := 0.8
	honest := &assistantwire.SelfCheckThroughput{
		Efficiency: &assistantwire.SelfCheckEfficiency{
			TodosCompleted24h:             3,
			TodosCompleted7d:              10,
			PRDeliverables24h:             4,
			PRDeliverables7d:              12,
			UniquePRDeliverables24h:       1,
			UniquePRDeliverables7d:        5,
			AutoReviewClean7d:             6,
			AutoReviewBlocking7d:          2,
			AutoReviewFailed7d:            1,
			AutoReviewCleanRate7d:         0.75,
			AutoReviewEffectivePassRate7d: &effRate,
			AutoReviewCoverage7d:          &covRate,
		},
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		line := RenderEfficiencyLine(lang, honest)
		if strings.Contains(line, "assistant-self_check.") || strings.Contains(line, "{") || strings.Contains(line, "}") {
			t.Fatalf("[%s] bad honest efficiency line: %q", lang, line)
		}
		for _, want := range []string{"75%", "66.7%", "80%"} {
			if !strings.Contains(line, want) {
				t.Fatalf("[%s] missing %q in honest efficiency line: %q", lang, want, line)
			}
		}
	}
	if enLine := RenderEfficiencyLine(i18n.En, honest); !strings.Contains(enLine, "1 unique PRs") || !strings.Contains(enLine, "5 unique PRs") {
		t.Fatalf("expected unique PR counts in en line, got %q", enLine)
	}

	// Failed-only with explicit 0.0 effective pass rate renders 0% across all locales.
	zero := 0.0
	failedOnlyEff := &assistantwire.SelfCheckThroughput{
		Efficiency: &assistantwire.SelfCheckEfficiency{
			AutoReviewFailed7d:            3,
			AutoReviewEffectivePassRate7d: &zero,
		},
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		line := RenderEfficiencyLine(lang, failedOnlyEff)
		if !strings.Contains(line, "0%") || strings.Contains(line, "{") || strings.Contains(line, "assistant-self_check.") {
			t.Fatalf("[%s] bad failed-only effective efficiency line: %q", lang, line)
		}
	}
}

func TestAutopullRecommendationsAcrossLocales(t *testing.T) {
	until := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	future := until.Add(time.Hour)
	expired := until.Add(-time.Minute)

	cases := []struct {
		name     string
		status   *assistantwire.SelfCheckAutopullStatus
		wantCode assistantwire.SelfCheckRecCode
		wantSub  string
	}{
		{
			name: "inactive_policy",
			status: &assistantwire.SelfCheckAutopullStatus{
				Enabled: true, Active: false, OrchestrationPolicy: "guided", SupervisionMode: "all",
			},
			wantCode: assistantwire.SelfCheckRecAutopullInactive,
			wantSub:  "guided",
		},
		{
			name: "inactive_supervision",
			status: &assistantwire.SelfCheckAutopullStatus{
				Enabled: true, Active: false, OrchestrationPolicy: "autonomous", SupervisionMode: "off",
			},
			wantCode: assistantwire.SelfCheckRecAutopullInactive,
			wantSub:  "off",
		},
		{
			name: "inactive_standby_suppressed",
			status: &assistantwire.SelfCheckAutopullStatus{
				Enabled: true, Active: false, OrchestrationPolicy: "autonomous", SupervisionMode: "all",
			},
			wantCode: "",
		},
		{
			name: "quota_limit_detail",
			status: &assistantwire.SelfCheckAutopullStatus{
				Enabled: true, Active: true, LastSweepOutcome: assistantwire.SelfCheckAutopullQuotaLimit,
				QuotaLimitDetail: &assistantwire.SelfCheckAutopullQuotaLimitDetail{
					Launcher: " relay ", Model: " provider/deprecated-model ", ResetAt: future,
				},
			},
			wantCode: assistantwire.SelfCheckRecAutopullQuotaLimit,
			wantSub:  "relay/provider/deprecated-model",
		},
		{
			name: "quota_limit_target_only",
			status: &assistantwire.SelfCheckAutopullStatus{
				Enabled: true, Active: true, LastSweepOutcome: assistantwire.SelfCheckAutopullNotYetSwept,
				QuotaLimitDetail: &assistantwire.SelfCheckAutopullQuotaLimitDetail{Launcher: "claude"},
			},
			wantCode: assistantwire.SelfCheckRecAutopullQuotaLimit,
			wantSub:  "claude",
		},
		{
			name: "quota_limit_generic",
			status: &assistantwire.SelfCheckAutopullStatus{
				Enabled: true, Active: true, LastSweepOutcome: assistantwire.SelfCheckAutopullQuotaLimit,
			},
			wantCode: assistantwire.SelfCheckRecAutopullQuotaLimit,
		},
		{
			name: "quota_limit_expired_suppressed",
			status: &assistantwire.SelfCheckAutopullStatus{
				Enabled: true, Active: true, LastSweepOutcome: assistantwire.SelfCheckAutopullQuotaLimit,
				QuotaLimitDetail: &assistantwire.SelfCheckAutopullQuotaLimitDetail{
					Launcher: "relay", Model: "provider/deprecated-model", ResetAt: expired,
				},
			},
			wantCode: "",
		},
		{
			name: "quota_limit_live_recovered_suppressed",
			status: &assistantwire.SelfCheckAutopullStatus{
				Enabled: true, Active: true, LastSweepAt: until.Add(-time.Minute),
				LastSweepOutcome: assistantwire.SelfCheckAutopullQuotaLimit,
				Directions:       []assistantwire.SelfCheckAutopullDirection{{DirectionID: "d1", LastOutcome: assistantwire.SelfCheckAutopullQuotaLimit}},
			},
			wantCode: "",
		},
		{
			name: "nil_status_suppressed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
				rep := assistantwire.SelfCheckReport{
					WindowHours:    24,
					Until:          until,
					AutopullStatus: tc.status,
				}
				rep.Recommendations = BuildRecommendations(lang, &rep, nil, 0, "", 10, 1, 5)
				if rep.Actionable() {
					t.Fatalf("[%s] autopull advisory must not flip Actionable(): %+v", lang, rep.Recommendations)
				}
				if len(rep.Recommendations) == 0 || rep.Recommendations[0].Code != assistantwire.SelfCheckRecHealthyDay {
					t.Fatalf("[%s] healthy_day must be preserved first, got %+v", lang, rep.Recommendations)
				}
				if tc.wantCode == "" {
					if len(rep.Recommendations) != 1 {
						t.Fatalf("[%s] expected only healthy_day, got %+v", lang, rep.Recommendations)
					}
					continue
				}
				if len(rep.Recommendations) != 2 || rep.Recommendations[1].Code != tc.wantCode {
					t.Fatalf("[%s] got recs %+v, want second code %q", lang, rep.Recommendations, tc.wantCode)
				}
				msg := rep.Recommendations[1].Message
				if strings.Contains(msg, "assistant-self_check.") || strings.Contains(msg, "{") || strings.Contains(msg, "}") ||
					strings.Contains(msg, "()") || strings.Contains(msg, "\uff08\uff09") {
					t.Fatalf("[%s] malformed rendered message: %q", lang, msg)
				}
				if tc.wantSub != "" && !strings.Contains(msg, tc.wantSub) {
					t.Fatalf("[%s] message %q missing %q", lang, msg, tc.wantSub)
				}
			}
		})
	}
}
