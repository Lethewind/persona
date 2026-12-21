package permconfirm

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// NormalizeDecisionTexts cleans and splits headline, reason, detail, and cost-of-waiting fields for a decision spec.
func NormalizeDecisionTexts(
	headline, reason, detail, cost string,
	headlineMax, reasonMax, costMax, costFullMax int,
	cleanText, oneLine func(string) string,
	clip, clipWord func(string, int) string,
	splitText func(string, int) (string, string),
	appendDetail func(...string) string,
) (head, storedReason, costShort, costFull, evidenceDetail string) {
	cleanHead := cleanText(headline)
	cleanReason := clip(cleanText(reason), reasonMax)
	cleanDetail := cleanText(detail)
	var detailParts []string
	switch {
	case cleanHead != "":
		var headOverflow string
		head, headOverflow = splitText(cleanHead, headlineMax)
		switch {
		case cleanReason != "":
			storedReason = cleanReason
		case headOverflow != "":
			storedReason = clip(cleanHead, reasonMax)
		default:
			storedReason = head
		}
		if headOverflow != "" {
			detailParts = append(detailParts, headOverflow)
		}
		if cleanReason != "" && cleanReason != head && cleanReason != cleanHead {
			detailParts = append(detailParts, cleanReason)
		}
		if cleanDetail != "" {
			detailParts = append(detailParts, cleanDetail)
		}
	case cleanReason != "":
		var reasonOverflow string
		head, reasonOverflow = splitText(cleanReason, headlineMax)
		storedReason = cleanReason
		if reasonOverflow != "" {
			detailParts = append(detailParts, reasonOverflow)
		}
		if cleanDetail != "" {
			detailParts = append(detailParts, cleanDetail)
		}
	}
	costCandidate := clipWord(oneLine(cost), costFullMax)
	var costOverflow string
	costShort, costOverflow = splitText(costCandidate, costMax)
	if costOverflow != "" {
		costFull = costCandidate
	}
	evidenceDetail = appendDetail(detailParts...)
	return head, storedReason, costShort, costFull, evidenceDetail
}

// ValidateDecisionSpec enforces option, recommendation, why_owner, and grants_execute invariants.
// When moveToFront > 0, the caller should rotate that option index to position 0.
func ValidateDecisionSpec(
	options []assistantwire.TodoDecisionOption,
	whyOwner, headline, recommend, costOfWaiting string,
	briefMissing []string,
	modelLed bool,
	whyOwners []string,
	decisionElse string,
) (moveToFront int, resolvedRecommend, resolvedCost string, err error) {
	resolvedRecommend, resolvedCost = recommend, costOfWaiting
	if modelLed && resolvedRecommend == "" && len(options) >= 2 && options[0].Label != "" {
		resolvedRecommend = options[0].Label
	}
	if modelLed && resolvedCost == "" {
		resolvedCost = "Delayed until decided."
	}
	missing := briefMissing
	if !slices.Contains(whyOwners, whyOwner) {
		missing = append(missing, "why_owner (why only the user can decide: "+strings.Join(whyOwners, ", ")+")")
	}
	if headline == "" {
		missing = append(missing, "headline or reason (one sentence, <= 120 chars: what is to be decided)")
	}
	if resolvedRecommend == "" && briefMissing == nil {
		missing = append(missing, "recommend (the option you recommend)")
	}
	hasDup := false
	seen := make(map[string]struct{}, len(options))
	for _, o := range options {
		if o.Label == "" {
			continue
		}
		if _, dup := seen[o.Label]; dup {
			hasDup = true
			break
		}
		seen[o.Label] = struct{}{}
	}
	switch n := len(options); {
	case n < 2 || n > 4:
		missing = append(missing, "options (2 to 4, the recommended first, each {label, leads_to})")
	case slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool { return o.Label == "" || (!modelLed && o.LeadsTo == "") }):
		missing = append(missing, "options (each needs a label and leads_to: what choosing it leads to)")
	case hasDup:
		missing = append(missing, "options (each option label must be distinct)")
	case resolvedRecommend != "":
		i := slices.IndexFunc(options, func(o assistantwire.TodoDecisionOption) bool { return o.Label == resolvedRecommend })
		if i < 0 {
			missing = append(missing, "options (recommend must be the label of one of them)")
		} else if i > 0 {
			moveToFront = i
		}
	}
	if resolvedCost == "" {
		missing = append(missing, "cost_of_waiting (one sentence, <= 80 chars: what waiting costs)")
	}
	if len(missing) > 0 {
		return 0, "", "", fmt.Errorf("needs_user is refused: it is not yet a decision the user can answer. Missing: %s. %s",
			strings.Join(missing, "; "), decisionElse)
	}
	if slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool { return o.GrantsExecute }) {
		labels := make(map[string]bool, len(options))
		for _, o := range options {
			if labels[o.Label] {
				return 0, "", "", errors.New("options with grants_execute require distinct labels")
			}
			labels[o.Label] = true
		}
	}
	return moveToFront, resolvedRecommend, resolvedCost, nil
}

// DecisionOriginShort renders a concise source title + date reference for a decision card.
func DecisionOriginShort(l i18n.Lang, loc *time.Location, outsideID, outsideKind, outsideSource string, from *assistantwire.TodoDecisionOrigin, clipWord func(string, int) string) string {
	if outsideID != "" {
		return i18n.T(l, "assistant-reports.decision_outside_source_"+outsideKind, i18n.Args{"source": outsideSource})
	}
	if from == nil {
		return ""
	}
	where := i18n.T(l, "assistant-reports.decision_where_other")
	switch {
	case from.Main:
		where = i18n.T(l, "assistant-reports.decision_where_main")
	case from.Title != "":
		where = i18n.T(l, "assistant-reports.decision_where_named", i18n.Args{"title": clipWord(from.Title, 24)})
	}
	return i18n.T(l, "assistant-reports.decision_origin_short", i18n.Args{
		"where": where,
		"date":  from.At.In(loc).Format("2006-01-02"),
	})
}

// DecisionBackgroundText renders a decision's full one-line background including origin and status.
func DecisionBackgroundText(l i18n.Lang, loc *time.Location, outsideID, outsideKind, outsideSource, outsideBg, stands string, from *assistantwire.TodoDecisionOrigin, byLeader, byRoutine, byHub string) string {
	if outsideID != "" {
		line := i18n.T(l, "assistant-reports.decision_outside_source_"+outsideKind, i18n.Args{"source": outsideSource})
		if outsideBg != "" {
			line += " · " + outsideBg
		}
		return line
	}
	if from == nil {
		return ""
	}
	where := i18n.T(l, "assistant-reports.decision_where_other")
	switch {
	case from.Main:
		where = i18n.T(l, "assistant-reports.decision_where_main")
	case from.Title != "":
		where = i18n.T(l, "assistant-reports.decision_where_named", i18n.Args{"title": from.Title})
	}
	args := i18n.Args{"where": where, "date": from.At.In(loc).Format("2006-01-02"), "message": from.Message}
	origin := "assistant-reports.decision_from_assistant"
	switch from.StartedBy {
	case byLeader:
		origin = "assistant-reports.decision_from_leader"
	case byRoutine:
		origin = "assistant-reports.decision_from_routine"
	case byHub:
		origin = "assistant-reports.decision_from_hub"
	}
	line := i18n.T(l, origin, args)
	if !from.ByAssistant && from.Message != "" {
		line = i18n.T(l, "assistant-reports.decision_from_owner", args)
	}
	if stands != "" {
		line += " · " + i18n.T(l, "assistant-reports.decision_stands", i18n.Args{"stands": stands})
	}
	return line
}

// DecisionLines renders the structured lines appended to a decision push or card.
func DecisionLines(
	l i18n.Lang,
	background string,
	options []assistantwire.TodoDecisionOption,
	costOfWaiting string,
	neverDefault bool,
	followUpLine func(i int) string,
	visualPlain string,
) []string {
	var out []string
	if background != "" {
		out = append(out, background)
	}
	for i, o := range options {
		out = append(out, i18n.T(l, "assistant-reports.decision_option", i18n.Args{"n": i + 1, "label": o.Label, "leads_to": o.LeadsTo}))
		if fu := followUpLine(i); fu != "" {
			out = append(out, fu)
		}
	}
	if costOfWaiting != "" {
		out = append(out, i18n.T(l, "assistant-reports.decision_cost", i18n.Args{"cost": costOfWaiting}))
	}
	if neverDefault {
		out = append(out, i18n.T(l, "assistant-reports.decision_never_default"))
	}
	if visualPlain != "" {
		out = append(out, visualPlain)
	}
	return out
}

// NormalizeDecisionOptions strips reviewer-supplied execution offers, validates follow-ups,
// normalizes option labels and leads_to text, and compacts non-empty option slices.
func NormalizeDecisionOptions[F any](
	inOptions []assistantwire.TodoDecisionOption,
	inFollowUps []*F,
	modelLed bool,
	leadsToMax, leadsFullMax int,
	validateFollowUp func(*F) (*F, error),
	oneLine func(string) string,
	clipWord func(string, int) string,
	splitText func(string, int) (string, string),
) (options []assistantwire.TodoDecisionOption, leadsFullOut []string, followUpsOut []*F, err error) {
	var anyLeadsOverflow, anyFollowUp bool
	for idx, o := range inOptions {
		o.ExecutionPermission = nil // A reviewer supplies the choice. Its permission offer belongs to the manager.
		var rawFollowUp *F
		if idx < len(inFollowUps) {
			rawFollowUp = inFollowUps[idx]
		}
		validFollowUp, vErr := validateFollowUp(rawFollowUp)
		if vErr != nil {
			return nil, nil, nil, fmt.Errorf("needs_user is refused: options[%d]: %w", idx, vErr)
		}
		label := clipWord(oneLine(o.Label), 120)
		leadsFull := clipWord(oneLine(o.LeadsTo), leadsFullMax)
		leadsShort, leadsOverflow := splitText(leadsFull, leadsToMax)
		o.Label, o.LeadsTo = label, leadsShort
		if modelLed && o.Label != "" && o.LeadsTo == "" {
			o.LeadsTo = o.Label
		}
		if o.Label != "" || o.LeadsTo != "" || validFollowUp != nil {
			options = append(options, o)
			if leadsOverflow != "" {
				leadsFullOut = append(leadsFullOut, leadsFull)
				anyLeadsOverflow = true
			} else {
				leadsFullOut = append(leadsFullOut, "")
			}
			followUpsOut = append(followUpsOut, validFollowUp)
			if validFollowUp != nil {
				anyFollowUp = true
			}
		}
	}
	if !anyLeadsOverflow {
		leadsFullOut = nil
	}
	if !anyFollowUp {
		followUpsOut = nil
	}
	return options, leadsFullOut, followUpsOut, nil
}
