// Package decisionbrief enforces and presents the context an owner decision card must carry:
// the owner's earlier position, what changed since it, and the recommendation. Internal
// supervisor decisions and personal action cards are exempt.
//
//persona:layer library
package decisionbrief

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const maxDisplayRunes = 1000

// AskUserRequired reports whether an ask_user call asks the owner to decide rather than the
// internal supervisor or the owner performing a personal action themselves.
func AskUserRequired(decisionScope, ownerAction string) bool {
	return decisionScope != "internal" && strings.TrimSpace(ownerAction) == ""
}

type askUserWire struct {
	Scope         string        `json:"decision_scope"`
	Action        string        `json:"owner_action"`
	Reason        string        `json:"reason"`
	PriorDecision string        `json:"prior_decision"`
	NewContext    string        `json:"new_context"`
	Questions     []askQuestion `json:"questions"`
}

type askQuestion struct {
	Question  string `json:"question"`
	Recommend string `json:"recommend"`
	Options   []struct {
		Label string `json:"label"`
	} `json:"options"`
}

// CheckAskUser validates the raw arguments of an owner-decision ask_user call. Exempt calls pass.
func CheckAskUser(raw []byte, decisionScope, ownerAction string) error {
	return Policy{}.CheckAskUser(raw, decisionScope, ownerAction)
}

func (p Policy) CheckAskUser(raw []byte, decisionScope, ownerAction string) error {
	if errs := p.CheckAskUserFindings(raw, decisionScope, ownerAction); len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// CheckAskUserFindings returns every decision-brief problem in one call: the missing prior/new/recommend fields as
// one grouped error (its text already lists each field) and every recommendation that is not an exact option label
// as its own error. Each returned error keeps the policy's stale-schema classification. Callers aggregate these with
// the independent argument-parser checks so the model retries once.
func (p Policy) CheckAskUserFindings(raw []byte, decisionScope, ownerAction string) []error {
	if !AskUserRequired(decisionScope, ownerAction) {
		return nil
	}
	var a askUserWire
	if err := json.Unmarshal(raw, &a); err != nil {
		// parseAskUserArgs reports malformed arguments before this point
		// except for brief-only fields that its wire shape does not decode.
		return []error{p.Required(fmt.Errorf("invalid decision brief: use text for prior_decision, new_context, reason and recommend"))}
	}
	recommends := make([]string, len(a.Questions))
	for i := range a.Questions {
		recommends[i] = a.Questions[i].Recommend
	}
	var errs []error
	missing := p.missing(a.PriorDecision, a.NewContext, recommends, true, true)
	if a.Reason != "" && isPlaceholder(a.Reason) {
		missing = append(missing, "reason (explain the decision)")
	}
	contextReported := invalidContext(a.PriorDecision, a.NewContext)
	for i, q := range a.Questions {
		if isPlaceholder(q.Question) {
			missing = append(missing, fmt.Sprintf("questions[%d].question (state the decision clearly)", i))
		}
		if !contextReported && repeats(a.NewContext, q.Question) {
			contextReported = true
			missing = append(missing, fmt.Sprintf("new_context (add facts beyond questions[%d].question)", i))
		}
		for _, o := range q.Options {
			if isPlaceholder(o.Label) {
				missing = append(missing, fmt.Sprintf("questions[%d].options (give each choice a meaningful label)", i))
				break
			}
		}
	}
	if len(missing) > 0 {
		if err := p.Required(refuse(missing)); err != nil {
			errs = append(errs, err)
		}
	}
	return append(errs, p.recommendationFindings(a.Questions)...)
}

// CheckRoutineAskFindings checks an ordinary owner decision after scope and personal-action exemptions.
// Raw fields distinguish omission from explicit empty strings and null, which carry no context.
func (p Policy) CheckRoutineAskFindings(raw []byte) []error {
	var a struct {
		PriorDecision json.RawMessage `json:"prior_decision"`
		NewContext    json.RawMessage `json:"new_context"`
		Questions     []askQuestion   `json:"questions"`
	}
	var prior, changed string
	if json.Unmarshal(raw, &a) != nil ||
		a.PriorDecision != nil && json.Unmarshal(a.PriorDecision, &prior) != nil ||
		a.NewContext != nil && json.Unmarshal(a.NewContext, &changed) != nil {
		return []error{p.Required(fmt.Errorf("invalid decision brief: use text for prior_decision, new_context and recommend"))}
	}
	var missing []string
	if a.PriorDecision != nil && invalidPriorDecision(prior) {
		missing = append(missing, priorHint)
	}
	if a.NewContext != nil {
		if invalidContext(prior, changed) {
			missing = append(missing, changeHint)
		} else {
			for i, q := range a.Questions {
				if repeats(changed, q.Question) {
					missing = append(missing, fmt.Sprintf("new_context (add facts beyond questions[%d].question)", i))
					break
				}
			}
		}
	}
	var errs []error
	if len(missing) > 0 {
		errs = append(errs, p.Required(refuse(missing)))
	}
	return append(errs, p.recommendationFindings(a.Questions)...)
}

func (p Policy) recommendationFindings(questions []askQuestion) []error {
	var errs []error
	for i, q := range questions {
		rec := strings.TrimSpace(q.Recommend)
		if rec == "" || len(q.Options) == 0 {
			continue
		}
		matched := false
		for _, o := range q.Options {
			if strings.TrimSpace(o.Label) == rec {
				matched = true
				break
			}
		}
		if !matched {
			if err := p.Required(fmt.Errorf("questions[%d].recommend must be the exact label of one of its options, so the card can mark it", i)); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errs
}

// WithAskUserContext appends the raw call's prior decision and new context to question text.
func WithAskUserContext(l i18n.Lang, existing string, raw []byte) string {
	var a askUserWire
	if json.Unmarshal(raw, &a) != nil {
		return existing
	}
	return WithContext(l, existing, a.PriorDecision, a.NewContext)
}

// Check validates one decision recommendation. It names every missing item at once.
func Check(priorDecision, newContext, recommend string) error {
	return refuse(Policy{}.missing(priorDecision, newContext, []string{recommend}, false, false))
}

// Missing returns the same missing-item explanations for a caller that aggregates validation errors.
// Task-review recommendations are exact option labels.
func Missing(priorDecision, newContext, recommend string) []string {
	return Policy{}.missing(priorDecision, newContext, []string{recommend}, false, true)
}

// CheckQuestions validates an ask_user call's recommendations, one per question.
func CheckQuestions(priorDecision, newContext string, recommends []string) error {
	return refuse(Policy{}.missing(priorDecision, newContext, recommends, true, true))
}

func refuse(missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("owner decision is missing required context: %s. Supply every listed field and retry", strings.Join(missing, "; "))
}

const (
	priorHint  = `prior_decision (the owner's earlier decision or position and its date; say "none" or "not previously discussed" when there is none)`
	changeHint = `new_context (what changed, or why the earlier decision does not cover this; e.g. "this request now covers production data")`
)

func invalidPriorDecision(prior string) bool {
	return isNoSubstanceContext(prior) && !noHistory(prior)
}

func invalidContext(prior, changed string) bool {
	return isNoSubstanceContext(changed) || repeats(changed, prior)
}

func (p Policy) missing(priorDecision, newContext string, recommends []string, questions, label bool) []string {
	out := []string{}
	badPrior := invalidPriorDecision(priorDecision)
	badChange := invalidContext(priorDecision, newContext)
	if badPrior {
		out = append(out, priorHint)
	}
	if badChange {
		out = append(out, changeHint)
	}
	// A stale schema can omit the new fields. Supplied placeholders are still invalid.
	invalidPrior := priorDecision != "" && badPrior
	invalidChange := newContext != "" && badChange
	if len(out) > 0 && !invalidPrior && !invalidChange && p.ctx != nil && p.contextFields.Resolve(p.ctx, p.tool, refuse(out)) == nil {
		out = out[:0]
	}
	for i, recommend := range recommends {
		if !isPlaceholder(recommend) {
			continue
		}
		field := "recommend"
		if questions {
			field = fmt.Sprintf("questions[%d].recommend", i)
		}
		if label {
			out = append(out, field+` (exact option label, e.g. "Approve"; put the reason in new_context or the option description)`)
		} else {
			out = append(out, field+` (recommended option or short advice, e.g. "Approve with a canary")`)
		}
	}
	return out
}

// CheckEscalation applies the shared rule to the cards an ask_escalate call hands to the owner.
// A batch made only of personal action, credential, secret/form or spending cards is exempt;
// one ordinary decision card makes the batch an owner decision.
func CheckEscalation(cards []proto.Interaction, priorDecision, newContext, recommend string) error {
	return Policy{}.CheckEscalation(cards, priorDecision, newContext, recommend)
}

func (p Policy) CheckEscalation(cards []proto.Interaction, priorDecision, newContext, recommend string) error {
	for _, ix := range cards {
		if !PersonalAction(ix) {
			return p.Required(refuse(p.missing(priorDecision, newContext, []string{recommend}, false, false)))
		}
	}
	return nil
}

// PersonalAction reports whether ix asks the owner to act personally rather than choose a
// course of work: unlock, sign in, provide a second factor or secret, fill a form, verify an
// experience or spend money.
func PersonalAction(ix proto.Interaction) bool {
	if ix.Secret || len(ix.Fields) > 0 || ix.Kind == proto.IxElicitation ||
		ix.OwnerProposal || ix.ApprovalBatchID != "" {
		return true
	}
	if ix.DecisionClass == proto.DecisionInPerson || ix.DecisionClass == proto.DecisionMoney {
		return true
	}
	if ix.ToolName == proto.SecretHandoffTool || proto.SecretRunEnvInteraction(ix) {
		return true
	}
	if ix.ToolName == "ask_user" {
		var rights struct {
			OwnerAction string `json:"owner_action"`
		}
		if json.Unmarshal(ix.ToolInput, &rights) == nil && strings.TrimSpace(rights.OwnerAction) != "" {
			return true
		}
	}
	return false
}

// ContextText renders the two context items in the owner's language. Empty values are omitted,
// so historical cards without them keep their original text unchanged.
func ContextText(l i18n.Lang, priorDecision, newContext string) string {
	var parts []string
	if priorDecision = strings.TrimSpace(priorDecision); priorDecision != "" {
		parts = append(parts, i18n.T(l, "assistant-decision_brief.prior", i18n.Args{"text": clipRunes(priorDecision)}))
	}
	if newContext = strings.TrimSpace(newContext); newContext != "" {
		parts = append(parts, i18n.T(l, "assistant-decision_brief.changed", i18n.Args{"text": clipRunes(newContext)}))
	}
	return strings.Join(parts, "\n\n")
}

// WithContext appends the rendered context to an existing card or question text. It returns
// existing unchanged for an empty brief, which keeps old records and non-decision cards as they were.
func WithContext(l i18n.Lang, existing, priorDecision, newContext string) string {
	block := ContextText(l, priorDecision, newContext)
	if block == "" {
		return existing
	}
	if existing = strings.TrimSpace(existing); existing == "" {
		return block
	}
	return existing + "\n\n" + block
}

func clipRunes(s string) string {
	r := []rune(s)
	if len(r) <= maxDisplayRunes {
		return s
	}
	return string(r[:maxDisplayRunes]) + "…"
}
