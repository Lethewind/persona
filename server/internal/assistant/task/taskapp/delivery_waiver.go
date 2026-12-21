package taskapp

import (
	"context"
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
	compact := compactWaiverChoice(choice)
	if compact == "" {
		return false
	}
	tokens := waiverChoiceTokens(choice)
	// Deferral/refusal wins: an affirmative word inside a conditional "later"
	// plan is not the current close confirmation.
	if waiverChoiceHasAny(compact, tokens, deliveryWaiverNegativePhrases, deliveryWaiverNegativeWords) {
		return false
	}
	return waiverChoiceHasAny(compact, tokens, deliveryWaiverAffirmativePhrases, deliveryWaiverAffirmativeWords)
}

// waiverChoiceHasAny matches CJK/mixed phrases as compact substrings and pure
// ASCII words as whole tokens, avoiding substring false positives such as
// "live" inside "alive" or "yes" inside "yesterday".
func waiverChoiceHasAny(compact string, tokens map[string]struct{}, phrases, words []string) bool {
	for _, p := range phrases {
		if strings.Contains(compact, compactWaiverChoice(p)) {
			return true
		}
	}
	for _, w := range words {
		if _, ok := tokens[w]; ok {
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

// waiverChoiceTokens returns the lowercased ASCII alphanumeric words of a choice.
func waiverChoiceTokens(s string) map[string]struct{} {
	out := map[string]struct{}{}
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out[b.String()] = struct{}{}
			b.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		if r < 128 && ((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			b.WriteRune(r)
			continue
		}
		flush()
	}
	flush()
	return out
}

// deliveryWaiverNegativePhrases are CJK/mixed phrases that withhold or defer the
// close/delivery confirmation; matched after compacting.
var deliveryWaiverNegativePhrases = []string{ // i18n-ignore: literal owner decision data matched by original text
	"先不", "暂不", "暂时不", "先别", "不要合", "不合", "不合并", "别合", "别并", // i18n-ignore
	"不通过", "未通过", "不同意", "不可以", "不能", "不准", "不可", "拒绝", "暂缓", "推迟", "延后", "延期", "等等再", // i18n-ignore
	"再看", "再观察", "再复盘", "复盘", "保持现状", "保持resolved", "保持resolv", // i18n-ignore
	"保持", "别关", "不要关", "不关闭", "先不关", "等回归", "等完整", "等完整回归", "未完成", // i18n-ignore
}

// deliveryWaiverNegativeWords are whole ASCII tokens that refuse or defer.
var deliveryWaiverNegativeWords = []string{
	"no", "not", "never", "cannot", "cant", "wont", "dont", "wait", "waiting", "waits", "later", "hold", "defer", "deferred",
	"reject", "rejected", "cancel", "cancelled", "canceled", "keep",
}

// deliveryWaiverAffirmativePhrases are CJK/mixed phrases that close the task or
// confirm the delivery/deployment. Literal decision data, not product copy.
var deliveryWaiverAffirmativePhrases = []string{ // i18n-ignore: literal owner decision data matched by original text
	"结项", "关单", "关闭任务", "任务关闭", "可以关", "直接关", "确认关", "同意关", // i18n-ignore
	"通过", "验收", "同意", "确认", "可以", "没问题", // i18n-ignore
	"已上线", "上线完成", "确认上线", "可以上线", "部署完成", "已部署", "确认部署", "已经上线", // i18n-ignore
	"参考链接后关", "改成参考链接", "改参考链接", "参考链接", // i18n-ignore
}

// deliveryWaiverAffirmativeWords are whole ASCII tokens affirming close/live.
var deliveryWaiverAffirmativeWords = []string{
	"lgtm", "pass", "passed", "approved", "approve", "accept", "accepted",
	"close", "closed", "confirm", "confirmed", "yes", "done",
	"live", "deployed", "deploy", "ship", "shipped",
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
