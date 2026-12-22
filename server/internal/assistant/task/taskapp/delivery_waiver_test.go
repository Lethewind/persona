package taskapp

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestOwnerDecisionCurrent(t *testing.T) {
	created := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	decided := created.Add(2 * time.Hour)
	reopened := created.Add(24 * time.Hour)
	afterReopen := reopened.Add(time.Hour)
	for _, tc := range []struct {
		name       string
		decidedAt  time.Time
		reopen     *time.Time
		superseded bool
		want       bool
	}{
		{name: "current card decision", decidedAt: decided, want: true},
		{name: "zero time", want: false},
		{name: "predates task", decidedAt: created.Add(-time.Hour), want: false},
		{name: "before reopen", decidedAt: decided, reopen: &reopened, want: false},
		{name: "after reopen", decidedAt: afterReopen, reopen: &reopened, want: true},
		{name: "superseded", decidedAt: decided, superseded: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwnerDecisionCurrent(tc.decidedAt, created, tc.reopen, tc.superseded); got != tc.want {
				t.Fatalf("OwnerDecisionCurrent=%v want %v", got, tc.want)
			}
		})
	}
}

func TestOwnerDeliveryWaiverDecision(t *testing.T) {
	created := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := created.Add(2 * time.Hour)
	reopen := created.Add(24 * time.Hour)
	rows := []db.TodoDecisionRow{
		{ID: "dec_card", TodoID: "t1", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "conv1", Choice: "通过，结项", CreatedAt: at},
		{ID: "dec_ask", TodoID: "t1", Source: db.DecisionManual, AskID: "todo:decision@round", Choice: "把两个 MR 改成参考链接后关单", CreatedAt: at},
		{ID: "dec_agent", TodoID: "t1", Source: db.DecisionAgent, Choice: "通过，结项", CreatedAt: at},
		{ID: "dec_bare", TodoID: "t1", Source: db.DecisionManual, Choice: "通过，结项", CreatedAt: at},
		{ID: "dec_sup", TodoID: "t1", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "c", Choice: "通过，结项", SupersededBy: "dec_new", CreatedAt: at},
		{ID: "dec_old", TodoID: "t1", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "c", Choice: "通过，结项", CreatedAt: created.Add(-time.Hour)},
		{ID: "dec_reopen", TodoID: "t1", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "c", Choice: "通过，结项", CreatedAt: at},
		{ID: "dec_blank_choice", TodoID: "t1", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "c", CreatedAt: at},
		{ID: "dec_defer", TodoID: "t1", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "c", Choice: "先不合，12-19 复盘", CreatedAt: at},
		{ID: "dec_keep", TodoID: "t1", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "c", Choice: "保持 RESOLVED，等完整回归后再关", CreatedAt: at},
	}
	for _, tc := range []struct {
		name string
		id   string
		reop *time.Time
		want bool
	}{
		{name: "card press", id: "dec_card", want: true},
		{name: "ask-bound manual", id: "dec_ask", want: true},
		{name: "agent row rejected", id: "dec_agent"},
		{name: "bare manual rejected", id: "dec_bare"},
		{name: "superseded rejected", id: "dec_sup"},
		{name: "before task rejected", id: "dec_old"},
		{name: "before reopen rejected", id: "dec_reopen", reop: &reopen},
		{name: "blank choice rejected", id: "dec_blank_choice"},
		{name: "deferring choice rejected", id: "dec_defer"},
		{name: "keep-until-regression choice rejected", id: "dec_keep"},
		{name: "unknown id", id: "dec_missing"},
		{name: "empty id", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwnerDeliveryWaiverDecision(rows, tc.id, created, tc.reop); got != tc.want {
				t.Fatalf("OwnerDeliveryWaiverDecision=%v want %v", got, tc.want)
			}
		})
	}
}

// TestDeliveryWaiverPurposeOKRealSamples pins the two real production
// decisions that must pass and the two same-task high-trust decisions that must
// be refused (the cross-purpose reuse the review flagged).
func TestDeliveryWaiverPurposeOKRealSamples(t *testing.T) {
	for _, tc := range []struct {
		name   string
		choice string
		want   bool
	}{
		// Real positive decisions (verbatim durable Choice).
		{name: "cbcb approved and close", choice: "通过，结项", want: true},
		{name: "c51 reclassify links then close (long sentence)", choice: "把两个 MR 改成参考链接后关单", want: true},
		// Real negative high-trust decisions on the same c51 task.
		{name: "c51 do not merge until review", choice: "先不合，12-19 跟其它 Draft 一起复盘", want: false},
		{name: "c51 keep resolved pending regression", choice: "保持 RESOLVED，等完整回归后再关", want: false},
		{name: "mixed approval but defer merge wins", choice: "通过验收，但先不合，等回归后再关", want: false},
		{name: "chinese cannot close", choice: "不可以关，还要再观察", want: false},
		{name: "english cannot close", choice: "cannot close yet", want: false},
		// Generic boundary cases.
		{name: "empty", choice: "   ", want: false},
		{name: "unrelated execution choice", choice: "加入 ad_effect_workspace", want: false},
		{name: "hide the pages", choice: "隐藏这两页", want: false},
		{name: "english approve", choice: "Approve and close", want: true},
		{name: "english live", choice: "It is live, close it", want: true},
		{name: "english not yet", choice: "Not merged yet, wait", want: false},
		{name: "substring trap alive", choice: "alive status unknown", want: false},
		{name: "substring trap yesterday", choice: "answered yesterday", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeliveryWaiverPurposeOK(tc.choice); got != tc.want {
				t.Fatalf("DeliveryWaiverPurposeOK(%q)=%v want %v", tc.choice, got, tc.want)
			}
		})
	}
}

func TestDeliveryWaiverPurposeOKReviewFindings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		choice string
		want   bool
	}{
		{name: "straight apostrophe refusal", choice: "can't close"},
		{name: "curly apostrophe refusal", choice: "Can’t close the task"},
		{name: "other contracted refusal", choice: "Shouldn’t close the task"},
		{name: "chinese close refusal", choice: "不结项"},
		{name: "chinese approval followed by refusal", choice: "验收通过，但不结项"},
		{name: "chinese deployment withheld", choice: "确认交付，但不上线"},
		{name: "unrelated chinese confirmation", choice: "确认这个调查结论"},
		{name: "unrelated chinese investigation", choice: "通过日志排查"},
		{name: "unrelated chinese agreement", choice: "同意这个排查方向"},
		{name: "unrelated chinese permission", choice: "可以调整样式"},
		{name: "unrelated reference links", choice: "附上参考链接"},
		{name: "unrelated chinese deployment mention", choice: "查看已上线版本"},
		{name: "bare english approval", choice: "Approved"},
		{name: "unrelated english approval", choice: "Approve the investigation"},
		{name: "unrelated english close", choice: "Close the browser tab"},
		{name: "unrelated task manager close", choice: "Close task manager"},
		{name: "unrelated english live", choice: "Review the live logs"},
		{name: "english explicit close", choice: "Close the task.", want: true},
		{name: "existing close task label", choice: "Close task", want: true},
		{name: "english explicit deploy", choice: "It’s live!", want: true},
		{name: "deployment to production", choice: "Deployed to production.", want: true},
		{name: "deployment to a named test target", choice: "Deployed to the local hub", want: true},
		{name: "negated qualified deployment", choice: "Not deployed to production"},
		{name: "deployment mentioned in another action", choice: "Review what was deployed to production"},
		{name: "deployment with no target", choice: "Deployed to ..."},
		{name: "english explicit delivery change", choice: "Change delivery form", want: true},
		{name: "chinese explicit delivery", choice: "确认交付", want: true},
		{name: "chinese explicit close", choice: "关单", want: true},
		{name: "chinese explicit deploy", choice: "确认上线", want: true},
		{name: "chinese explicit link change", choice: "把两个 PR 改成参考链接", want: true},
		{name: "japanese established close label", choice: " 承認してクローズ。 ", want: true},
		{name: "japanese established deploy label", choice: "デプロイ済み", want: true},
		{name: "japanese generic approval", choice: "承認"},
		{name: "japanese close refusal", choice: "承認してクローズしない"},
		{name: "japanese deploy followed by refusal", choice: "デプロイ済み, クローズしません"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeliveryWaiverPurposeOK(tc.choice); got != tc.want {
				t.Fatalf("DeliveryWaiverPurposeOK(%q)=%v want %v", tc.choice, got, tc.want)
			}
		})
	}
}

func TestDeliveryWaiverAllowsMissingPR(t *testing.T) {
	for _, mode := range []assistantwire.CompletionMode{
		assistantwire.CompletionModeDraft,
		assistantwire.CompletionModeReady,
		assistantwire.CompletionModeLanded,
		assistantwire.CompletionModeVerified,
	} {
		if !DeliveryWaiverAllowsMissingPR(mode, true) {
			t.Fatalf("valid waiver must allow missing PR for %s", mode)
		}
		if DeliveryWaiverAllowsMissingPR(mode, false) {
			t.Fatalf("invalid waiver must not allow missing PR for %s", mode)
		}
	}
	// inherit/zero keep the global gate and never reach the PR requirement.
	for _, mode := range []assistantwire.CompletionMode{"", assistantwire.CompletionModeInherit} {
		if DeliveryWaiverAllowsMissingPR(mode, true) {
			t.Fatalf("waiver must not change the non-PR-requiring mode %q", mode)
		}
	}
}

func TestDeliveryWaiverLiftsUnverifiedUsesSameBoundaryAsAttestation(t *testing.T) {
	// The decision-ID waiver is an equivalent owner confirmation, so it must
	// share LiftableUnverified's exact boundary: explicit verified contract,
	// merged PR, unverifiable deployment target only.
	for _, tc := range []struct {
		name   string
		mode   assistantwire.CompletionMode
		state  string
		merged bool
		valid  bool
		want   bool
	}{
		{name: "verified merged unverified", mode: assistantwire.CompletionModeVerified, state: "unverified", merged: true, valid: true, want: true},
		{name: "draft not lifted by decision waiver", mode: assistantwire.CompletionModeDraft, state: "unverified", merged: true, valid: true, want: false},
		{name: "unmerged stays hard", mode: assistantwire.CompletionModeVerified, state: "unmerged", merged: false, valid: true, want: false},
		{name: "measured out stays hard", mode: assistantwire.CompletionModeVerified, state: "out", merged: true, valid: true, want: false},
		{name: "invalid decision stays hard", mode: assistantwire.CompletionModeVerified, state: "unverified", merged: true, valid: false, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := DeliveryWaiverLiftsUnverified(tc.mode, tc.state, tc.merged, tc.valid)
			if got != tc.want {
				t.Fatalf("DeliveryWaiverLiftsUnverified=%v want %v", got, tc.want)
			}
			if got != LiftableUnverified(tc.mode, tc.state, tc.merged, tc.valid) {
				t.Fatalf("waiver boundary diverged from LiftableUnverified")
			}
		})
	}
}
