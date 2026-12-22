package taskapp

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type deliveryWaiverDecisionKey struct{}

// WithDeliveryWaiverDecision carries the exact owner decision id a task_review
// call names as its delivery-form confirmation through the qualification path.
func WithDeliveryWaiverDecision(ctx context.Context, decisionID string) context.Context {
	if decisionID == "" {
		return ctx
	}
	return context.WithValue(ctx, deliveryWaiverDecisionKey{}, decisionID)
}

// DeliveryWaiverDecisionID returns the named owner decision, if any.
func DeliveryWaiverDecisionID(ctx context.Context) string {
	id, _ := ctx.Value(deliveryWaiverDecisionKey{}).(string)
	return id
}

// OwnerDecisionCurrent reports whether an owner decision still belongs to the
// delivery round it is invoked for: it must be in effect (not superseded),
// carry a timestamp, postdate task creation and any reopen. A decision made
// before the task or before a reopen cannot authorize the current delivery.
func OwnerDecisionCurrent(decidedAt, taskCreatedAt time.Time, reopenedAt *time.Time, superseded bool) bool {
	if superseded || decidedAt.IsZero() {
		return false
	}
	if decidedAt.Before(taskCreatedAt.Truncate(time.Microsecond)) {
		return false
	}
	if reopenedAt != nil && decidedAt.Before(reopenedAt.Truncate(time.Microsecond)) {
		return false
	}
	return true
}

// OwnerDeliveryWaiverDecision validates the exact owner decision the supervisor
// names as the delivery-form confirmation. The supervisor supplies the task's
// current decision rows (already scoped to this task); no caller text or claim
// is trusted. The decision must be the named row, current for this round, and
// carry high-trust provenance:
//
//   - a card press ("card") with the answering machine/session, the same proof
//     GrantsExecute and the deploy attestation rely on; or
//   - a manual row bound to an exact ask round (AskID). AskID is written only by
//     the owner card/accept answer commit transaction, which checks the ask
//     round and choice; agent tools and the plain decisions API never set it.
//
// Agent-written rows and bare manual rows without that proof never waive.
// Provenance alone is insufficient: a current high-trust card can decide an
// unrelated or opposite action on the same task ("do not merge yet", "keep it
// RESOLVED pending a regression run"). The named choice must therefore also
// affirm a delivery-form change or closeout (DeliveryWaiverPurposeOK).
func OwnerDeliveryWaiverDecision(rows []db.TodoDecisionRow, id string, taskCreatedAt time.Time, reopenedAt *time.Time) bool {
	if id == "" {
		return false
	}
	for _, d := range rows {
		if d.ID != id {
			continue
		}
		if !OwnerDecisionCurrent(d.CreatedAt, taskCreatedAt, reopenedAt, d.SupersededBy != "") {
			return false
		}
		proven := false
		switch d.Source {
		case db.DecisionCard:
			proven = d.SourceMachine != "" && d.SourceSession != ""
		case db.DecisionManual:
			proven = d.AskID != ""
		}
		return proven && DeliveryWaiverPurposeOK(d.Choice)
	}
	return false
}

// DeliveryWaiverPurposeOK reports whether an owner's recorded choice actually
// affirms the delivery confirmation this waiver authorizes: closing the task,
// accepting the deployed result, or changing the delivery form (for example
// reclassifying superseded MR links as references before close). It is a
// fail-closed textual guard over the durable Choice: an unrelated or deferring
// high-trust decision on the same task must not waive the gate. Negation and
// deferral phrases win over affirmative words, because a choice such as
// "keep RESOLVED until the regression run, then close" still withholds the
// close confirmation. The Question background is intentionally not scanned: it
// often describes unfinished work or unmerged MRs that merely motivate the card.
//
// The phrases are protocol/decision data (matched, not shown), so CJK literals
// carry an i18n-ignore annotation.
func DeliveryWaiverPurposeOK(choice string) bool {
	choice = strings.ReplaceAll(strings.ToLower(choice), "’", "'")
	compact := compactWaiverChoice(choice)
	if compact == "" || waiverChoiceHasPhrase(compact, deliveryWaiverNegativePhrases) {
		return false
	}
	// Keep apostrophes inside words so a contracted refusal survives tokenization.
	for _, word := range strings.FieldsFunc(choice, func(r rune) bool {
		return r != '\'' && (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) {
		word = strings.Trim(word, "'")
		if strings.HasSuffix(word, "n't") || slices.Contains(deliveryWaiverNegativeWords, word) {
			return false
		}
	}
	if _, ok := deliveryAttestationLabels[normalizeAttestationLabel(choice)]; ok {
		return true
	}
	// Longer labels can include several clauses or end in a close instruction.
	for _, clause := range strings.FieldsFunc(choice, func(r rune) bool { return r == ',' || r == '，' }) {
		label := normalizeAttestationLabel(clause)
		if _, ok := deliveryAttestationLabels[label]; ok {
			return true
		}
		if slices.Contains(deliveryWaiverActions, label) || strings.HasSuffix(label, " and close") {
			return true
		}
		if target, ok := strings.CutPrefix(label, "deployed to "); ok && strings.ContainsFunc(target, func(r rune) bool {
			return unicode.IsLetter(r) || unicode.IsDigit(r)
		}) {
			return true
		}
		if slices.ContainsFunc(deliveryWaiverClosingPhrases, func(phrase string) bool {
			return strings.HasSuffix(label, phrase)
		}) {
			return true
		}
	}
	return false
}

// waiverChoiceHasPhrase matches CJK/mixed phrases as compact substrings.
func waiverChoiceHasPhrase(compact string, phrases []string) bool {
	for _, p := range phrases {
		if strings.Contains(compact, compactWaiverChoice(p)) {
			return true
		}
	}
	return false
}

// compactWaiverChoice lowercases and removes whitespace and punctuation so CJK
// phrase matching tolerates spacing and CJK/ASCII punctuation.
func compactWaiverChoice(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// deliveryWaiverNegativePhrases are CJK/mixed phrases that withhold or defer the
// close/delivery confirmation; matched after compacting.
var deliveryWaiverNegativePhrases = []string{ // i18n-ignore: literal owner decision data matched by original text
	"先不", "暂不", "暂时不", "先别", "不要合", "不合", "不合并", "别合", "别并", // i18n-ignore
	"不通过", "未通过", "不同意", "不可以", "不能", "不准", "不可", "拒绝", "暂缓", "推迟", "延后", "延期", "等等再", // i18n-ignore
	"再看", "再观察", "再复盘", "复盘", "保持现状", "保持resolved", "保持resolv", // i18n-ignore
	"保持", "别关", "不要关", "不关闭", "先不关", "等回归", "等完整", "等完整回归", "未完成", // i18n-ignore
	"不结项", "不予结项", "不要结项", "别结项", "不关单", "不验收", "未验收", "不接受", // i18n-ignore
	"不交付", "不上线", "未上线", "不部署", "未部署", "不改成参考链接", "不改参考链接", // i18n-ignore
	"再结项", "再关单", "是否", "クローズしない", "クローズしません", "クローズ不可", // i18n-ignore
}

// deliveryWaiverNegativeWords are whole ASCII tokens that refuse or defer.
var deliveryWaiverNegativeWords = []string{
	"no", "not", "never", "cannot", "cant", "wont", "dont", "wait", "waiting", "waits", "later", "hold", "defer", "deferred",
	"reject", "rejected", "cancel", "cancelled", "canceled", "keep", "pending", "until",
}

// deliveryWaiverActions are exact clauses that confirm a delivery action.
var deliveryWaiverActions = []string{
	"close task", "accept delivery", "confirm delivery", "confirm deployment", "confirmed live", "go live", "change delivery form",
	"关单", "关闭任务", "任务关闭", "同意关单", "确认关单", "可以关单", // i18n-ignore: literal decision data
	"确认交付", "接受交付", "可以上线", "已部署", "确认部署", "已经上线", // i18n-ignore: literal decision data
}

// deliveryWaiverClosingPhrases can follow the object being delivered or changed.
var deliveryWaiverClosingPhrases = []string{ // i18n-ignore: literal owner decision data matched by original text
	"并结项", "后结项", "并关单", "后关单", "参考链接后关", "改成参考链接", "改参考链接",
}

// DeliveryDecisionLister is the narrow store read the waiver needs; the root
// service's todo store satisfies it structurally.
type DeliveryDecisionLister interface {
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
}

// ValidOwnerDeliveryWaiver reads the task's in-effect decisions and validates
// the named owner decision. A missing store or a read error fails closed.
func ValidOwnerDeliveryWaiver(ctx context.Context, st DeliveryDecisionLister, decisionID, todoID string, createdAt time.Time, reopenedAt *time.Time) bool {
	if st == nil || decisionID == "" {
		return false
	}
	rows, err := st.ListTodoDecisions(ctx, todoID, false)
	if err != nil {
		return false
	}
	return OwnerDeliveryWaiverDecision(rows, decisionID, createdAt, reopenedAt)
}

// OwnerDeliveryWaiver resolves the ctx-bound decision id and validates it in
// one call, returning the auditable id only when the waiver is genuine.
func OwnerDeliveryWaiver(ctx context.Context, st DeliveryDecisionLister, todoID string, createdAt time.Time, reopenedAt *time.Time) (string, bool) {
	id := DeliveryWaiverDecisionID(ctx)
	if !ValidOwnerDeliveryWaiver(ctx, st, id, todoID, createdAt, reopenedAt) {
		return "", false
	}
	return id, true
}

// DeliveryWaiverAllowsMissingPR reports whether a valid owner delivery waiver
// may close a task whose explicit completion contract still commits to a PR
// but which currently has no delivery PR link. The owner must have decided the
// delivery form changed (configuration release, deployed worker, or a cancelled
// PR replaced by another delivery). Modes that do not require a PR never reach
// this rule.
func DeliveryWaiverAllowsMissingPR(mode assistantwire.CompletionMode, waiverValid bool) bool {
	return waiverValid && RequiresDeliveryPR(mode)
}

// DeliveryWaiverLiftsUnverified is the decision-ID counterpart of
// LiftableUnverified for an owner-confirmed merged PR whose deployment target
// has no verifier. The observable merge must already be proven; only the
// unverifiable deployment leg is covered, matching the exact rejection
// CheckPRWithoutDeploymentTarget emits for explicit verified contracts.
func DeliveryWaiverLiftsUnverified(mode assistantwire.CompletionMode, state string, merged, waiverValid bool) bool {
	return waiverValid && LiftableUnverified(mode, state, merged, true)
}

// DecisionWaiverAttestation records the exact owner decision that authorized a
// delivery-form waiver in the existing owner-attestation audit slot. It carries
// only the decision reference: freshness and provenance are re-validated on
// every qualification, so a stale or forged id never authorizes anything.
func DecisionWaiverAttestation(decisionID string) *assistantwire.TodoOwnerAttestation {
	if decisionID == "" {
		return nil
	}
	return &assistantwire.TodoOwnerAttestation{DecisionID: decisionID}
}
