package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Conclusion cards (#1226, docs/extensions/bots.md "Conclusions"): the owner hands out many tasks and wants one thing of
// each, its conclusion. When the main conversation's review of a supervised task gives a result (task_review accepted, or
// needs_user), the task gets one card: a verdict (done / cannot be done / needs your decision), one sentence of why and
// one link (the PR, the page, the document or the agent's conversation). A decision carries the option the supervisor
// recommends, and "OK" takes it. The conclusion is kept as the task's ask in the acceptance book, the same as a deployed
// task's "Please verify" (acceptance.go), so the briefing, the board and the web app list it the same way, with the same
// verdict line; a deployed task keeps its "Please verify" card, which says the verdict on top of its three lines.

// The verdicts of a conclusion (acceptAsk.Outcome).
const (
	outcomeDone   = "done"
	outcomeCannot = "cannot"
	outcomeDecide = "decide"
)

// decideAsk says a is a conclusion that waits for the owner's decision.
func decideAsk(a *acceptAsk) bool { return a.Conclusion && a.Outcome == outcomeDecide }

// verdictText is an ask's verdict line: the same words on its Lark card, the briefing's card and `brief` item, the board
// and the snapshot. A verification ask (!a.Conclusion) reflects the to-do's effective delivery state.
func verdictText(l i18n.Lang, a *acceptAsk, delivery *TodoDelivery) string {
	label := i18n.T(l, "assistant-reports.verdict_"+cmp.Or(a.Outcome, outcomeDone))
	reason := a.Reason
	switch {
	case !a.Conclusion:
		reason = verifyReason(l, delivery)
	case decideAsk(a):
		reason, _ = decisionHeadlineAndDetail(a)
	}
	if reason == "" {
		return label
	}
	return i18n.T(l, "assistant-reports.verdict_line", i18n.Args{"verdict": label, "reason": reason})
}

// verifyReason picks the verification ask's reason from the to-do's effective delivery state: only explicit live says
// deployed; held states name their gate; none or missing live evidence stays neutral.
func verifyReason(l i18n.Lang, delivery *TodoDelivery) string {
	state := ""
	if delivery != nil {
		state = delivery.State
	}
	switch state {
	case deliveryLive:
		return i18n.T(l, "assistant-reports.verdict_deployed")
	case deliveryPR:
		return i18n.T(l, "assistant-reports.verdict_verify_pr")
	case deliveryMerged:
		return i18n.T(l, "assistant-reports.verdict_verify_merged")
	case deliveryOff:
		return i18n.T(l, "assistant-reports.verdict_verify_off")
	default:
		return i18n.T(l, "assistant-reports.verdict_verify")
	}
}

// recommendText is a decision's recommended option as a line ("" when it is not a decision or recommends nothing).
func recommendText(l i18n.Lang, a *acceptAsk) string {
	if !decideAsk(a) || a.Recommend == "" {
		return ""
	}
	return i18n.T(l, "assistant-reports.verdict_recommend", i18n.Args{"option": a.Recommend})
}

// askSummary is the plain line a card of ask a falls back to, and what the chat list shows of it.
func askSummary(l i18n.Lang, a *acceptAsk) string {
	if a.Conclusion {
		return clip(oneLine(verdictText(l, a, nil)), decisionSummaryMaxRunes)
	}
	return a.Changed
}

// checkOptionTaken identifies a check's recommendation or an explicitly recorded option. Older nonempty Chosen
// text cannot establish an option selection, even if it spells a label.
func checkOptionTaken(a *acceptAsk) bool {
	return a.Check != "" && (a.Chosen == "" || a.OptionTaken)
}

// acceptedNote is what the bot answers under a card the owner passed.
func acceptedNote(l i18n.Lang, a *acceptAsk) string {
	switch {
	case a.OutsideID != "" && !a.WithdrawnAt.IsZero():
		return i18n.T(l, "assistant-reports.outside_withdrawn")
	case a.OutsideID != "" && a.ByDefault:
		return i18n.T(l, "assistant-reports.outside_answered_default")
	case a.OutsideID != "":
		return i18n.T(l, "assistant-reports.outside_answered")
	case decideAsk(a) && a.Superseded:
		if a.SupersededReason != "" {
			return i18n.T(l, "assistant-reports.decision_superseded_reason", i18n.Args{"reason": a.SupersededReason})
		}
		return i18n.T(l, "assistant-reports.decision_superseded")
	case decideAsk(a) && a.AgentReply != nil && a.AgentReply.Handled:
		return i18n.T(l, "assistant-reports.decision_handled_in_agent")
	case decideAsk(a) && a.ByDefault:
		return i18n.T(l, "assistant-reports.verdict_taken_default")
	case decideAsk(a) && a.TextDelivery == decisionTextAgent && a.Chosen != "":
		return i18n.T(l, "assistant-reports.decision_chosen_noted", i18n.Args{"option": a.Chosen})
	case decideAsk(a) && a.TextDelivery == decisionTextRecorded && a.Chosen != "":
		return i18n.T(l, "assistant-reports.decision_chosen_for_supervisor", i18n.Args{"option": a.Chosen})
	case decideAsk(a) && a.TextDelivery != "" && a.Chosen != "": // unknown future outcome: do not invent delivery
		return i18n.T(l, "assistant-reports.decision_chosen_recorded", i18n.Args{"option": a.Chosen})
	case decideAsk(a) && checkOptionTaken(a) && a.Chosen != "": // a check's option went to the supervisor
		return i18n.T(l, "assistant-reports.decision_chosen_supervisor", i18n.Args{"option": a.Chosen})
	case decideAsk(a) && checkOptionTaken(a) && a.Response == "": // its OK: to the supervisor, not the Agent
		return i18n.T(l, "assistant-reports.verdict_taken_supervisor")
	case decideAsk(a) && !a.OptionTaken && a.Chosen != "": // older text has no stored selection or delivery evidence
		return i18n.T(l, "assistant-reports.decision_chosen_recorded", i18n.Args{"option": a.Chosen})
	case decideAsk(a) && a.Chosen != "":
		return i18n.T(l, "assistant-reports.decision_chosen_noted", i18n.Args{"option": a.Chosen})
	case decideAsk(a) && a.Response != "":
		return i18n.T(l, "assistant-reports.decision_response_noted", i18n.Args{"response": i18n.T(l, "assistant-reports.decision_response_"+a.Response)})
	case decideAsk(a):
		return i18n.T(l, "assistant-reports.verdict_taken")
	case a.BySupervisor:
		return i18n.T(l, "assistant-reports.accepted_by_supervisor")
	case a.Conclusion:
		return i18n.T(l, "assistant-reports.verdict_acked")
	}
	return i18n.T(l, "assistant-reports.accepted")
}

// conclusionCard is a conclusion's card: for non-decision outcomes, the verdict line, the link, and "Got it";
// for decisions (outcomeDecide), a dedicated decision header/tag, concise first-screen headline and compact
// options (strictly bounded so primary buttons stay in the mobile first screen), and a collapsed detail panel
// holding evidence_detail, verification metrics, raw URLs, and full source/request context.
func (s *Service) conclusionCard(ctx context.Context, t Todo, a acceptAsk) *botcard.Card {
	if decideAsk(&a) {
		return s.decisionConclusionCard(ctx, t, a)
	}
	l := s.botLang(ctx)
	title := s.feishuDirection(ctx, t, s.feishuDirections(ctx)) + i18n.T(l, "assistant-reports.verdict_title", i18n.Args{"task": clip(oneLine(t.Title), 30)})
	color := botcard.Green
	switch {
	case !a.AcceptedAt.IsZero(): // passed: over
		color = botcard.Grey
	case a.Outcome == outcomeCannot:
		color = botcard.Red
	}
	delivery := currentDelivery(t)
	c := botcard.NewCard(title, color, clip(oneLine(verdictText(l, &a, delivery)), decisionSummaryMaxRunes)).Tag(i18n.T(l, "assistant-reports.tag_conclusion"), botcard.Neutral)
	// The goal, where it is now (with how far the work went out) and the evidence below (#3218).
	now := botcard.EscapeMarkdown(verdictText(l, &a, delivery))
	if live := liveText(l, s.todoStages(ctx)[t.ID]); live != "" {
		now += " · " + botcard.EscapeMarkdown(live)
	}
	c.Markdown(i18n.T(l, "assistant-reports.goal_head", i18n.Args{"goal": botcard.EscapeMarkdown(clip(oneLine(t.Title), 80)), "now": now}))
	// The criteria and how each ended stay on the task's page, not on the card (#10380): the card leads with the result,
	// and names only what was not met, so a shortfall is never hidden behind "Done".
	if line := notMetLine(l, s.resultOfTodo(t.ID)); line != "" {
		c.Markdown(line)
	}
	if a.Link != "" {
		c.Markdown(i18n.T(l, "assistant-reports.verdict_link", i18n.Args{"link": "[" + botcard.EscapeMarkdown(clip(a.Link, 80)) + "](" + a.Link + ")"}))
	}
	if !a.AcceptedAt.IsZero() {
		return c.Note(acceptedNote(l, &a))
	}
	bs := []botcard.Button{botcard.Btn(i18n.T(l, "assistant-reports.verdict_ack"), botcard.Primary, map[string]any{"a": "accept", "id": t.ID})}
	if b := safeLinkButton(i18n.T(l, "assistant-reports.accept_open"), strings.TrimSpace(a.Link)); b != nil {
		bs = append(bs, b)
	}
	c.Buttons(bs...)
	return c.Note(i18n.T(l, "assistant-reports.verdict_reply_hint"))
}

// decisionConclusionCard builds a Feishu/Lark decision card with distinct decision header/tag,
// decoupled first-screen budgets for headline (<= decisionHeadlineMaxRunes), options
// (<= decisionCardOptionsMaxRunes), and compact meta (<= decisionCardMetaMaxRunes) so options are
// never starved into fragments while primary buttons stay reachable on mobile first screen, plus
// a bordered botcard.Panel with chevron icon for evidence_detail, full option details, historical
// request context, and raw evidence URLs.
func (s *Service) decisionConclusionCard(ctx context.Context, t Todo, a acceptAsk) *botcard.Card {
	l := s.botLang(ctx)
	loc := s.location(ctx)
	title := s.feishuDirection(ctx, t, s.feishuDirections(ctx)) + i18n.T(l, "assistant-reports.decision_title", i18n.Args{"task": clipWordSafe(oneLine(t.Title), 28)})
	color, tagColor := botcard.Orange, botcard.Orange
	if !a.AcceptedAt.IsZero() {
		color, tagColor = botcard.Grey, botcard.Neutral
	}
	delivery := currentDelivery(t)
	c := botcard.NewCard(title, color, clipWordSafe(oneLine(verdictText(l, &a, delivery)), decisionSummaryMaxRunes)).
		Tag(i18n.T(l, "assistant-reports.tag_decision"), tagColor)

	headline, evidenceDetail := decisionHeadlineAndDetail(&a)
	labelPrefix := i18n.T(l, "assistant-reports.verdict_decide")
	formatVerdict := func(h string) string {
		if h == "" {
			return labelPrefix
		}
		return i18n.T(l, "assistant-reports.verdict_line", i18n.Args{"verdict": labelPrefix, "reason": h})
	}
	verdictLine := formatVerdict(headline)
	verdictBudget := decisionHeadlineMaxRunes + decisionCardVerdictPrefixMargin
	if utf8.RuneCountInString(verdictLine) > verdictBudget {
		prefixOverhead := utf8.RuneCountInString(formatVerdict("x")) - 1
		headBudget := max(20, verdictBudget-prefixOverhead)
		shortHead, headRest := splitDecisionText(headline, headBudget)
		verdictLine = formatVerdict(shortHead)
		if headRest != "" {
			evidenceDetail = appendDecisionDetail(headRest, evidenceDetail)
		}
	}
	c.Markdown(botcard.EscapeMarkdown(verdictLine))

	optionsNeedDetail := hasOptionLeadsOverflow(&a)
	var clippedRecommend string
	if len(a.Options) > 0 {
		optBlock, trimmed := fitDecisionOptions(l, &a, decisionCardOptionsMaxRunes)
		optionsNeedDetail = optionsNeedDetail || trimmed
		if optBlock != "" {
			c.Markdown(botcard.EscapeMarkdown(optBlock))
		}
	} else if r := recommendText(l, &a); r != "" {
		line := r
		if utf8.RuneCountInString(line) > decisionCardRecommendMaxRunes {
			line = clipWordSafe(line, decisionCardRecommendMaxRunes)
			clippedRecommend = r
		}
		if line != "" {
			c.Markdown(botcard.EscapeMarkdown(line))
		}
	}

	var deadlineLine string
	if a.AcceptedAt.IsZero() {
		if d := a.deadlineText(l, loc, time.Now(), t.Agents); d != "" && a.AgentReply == nil {
			deadlineLine = d
		} else if (neverDefault(a.WhyOwner) || optionFollowUpMessage(&a, 0) != nil || a.OutsideID != "" && !a.DefaultAllowed) && a.Deadline.IsZero() {
			deadlineLine = i18n.T(l, "assistant-reports.decision_never_default")
		}
	}
	var costLine string
	if a.CostOfWaiting != "" {
		costLine = i18n.T(l, "assistant-reports.decision_cost", i18n.Args{"cost": a.CostOfWaiting})
	}
	originShort := decisionOriginShort(l, loc, &a)

	metaRemaining := decisionCardMetaMaxRunes
	var metaParts []string
	tryMeta := func(line string) bool {
		if line == "" {
			return false
		}
		sep := 0
		if len(metaParts) > 0 {
			sep = 3 // " · "
		}
		need := utf8.RuneCountInString(line) + sep
		if need <= metaRemaining {
			metaParts = append(metaParts, botcard.EscapeMarkdown(line))
			metaRemaining -= need
			return true
		}
		return false
	}
	deadlineShownInMeta := tryMeta(deadlineLine)
	costShownInMeta := tryMeta(costLine)
	tryMeta(originShort)
	if len(metaParts) > 0 {
		c.Meta(metaParts...)
	}

	var detailSections []string
	var followUpNotice string
	detailsTitle := i18n.T(l, "assistant-reports.decision_details_title")
	if hasOptionFollowUps(&a) {
		targetDisplayCache := map[string]string{}
		targetDisplay := func(m *compositeBotMessage) string {
			if m == nil {
				return ""
			}
			if disp, ok := targetDisplayCache[m.Target]; ok {
				return disp
			}
			title := s.lookupOutboundChatTitle(ctx, m.Channel, m.Target)
			disp := formatOutboundTarget(l, m.Target, title)
			targetDisplayCache[m.Target] = disp
			return disp
		}
		if sec := formatCompositeFollowUpsSection(l, &a, targetDisplay, true); sec != "" {
			detailSections = append(detailSections, sec)
			detailsTitle = i18n.T(l, "assistant-reports.decision_details_with_send_title")
		}
		if a.AcceptedAt.IsZero() {
			followUpNotice = formatCompositeFollowUpCardNotice(l, &a, targetDisplay)
		}
	}
	if evidenceDetail != "" {
		detailSections = append(detailSections, closeOpenMarkdown(botcard.CardMarkdown(closeOpenMarkdown(evidenceDetail))))
	}
	if clippedRecommend != "" {
		detailSections = append(detailSections, botcard.EscapeMarkdown(clippedRecommend))
	}
	if optionsNeedDetail && len(a.Options) > 0 {
		optLines := make([]string, 0, len(a.Options))
		for i, o := range a.Options {
			leads := fullOptionLeadsTo(&a, i)
			if leads != "" {
				optLines = append(optLines, botcard.EscapeMarkdown(i18n.T(l, "assistant-reports.decision_option",
					i18n.Args{"n": i + 1, "label": o.Label, "leads_to": leads})))
			} else {
				optLines = append(optLines, botcard.EscapeMarkdown(i18n.T(l, "assistant-reports.decision_option_short",
					i18n.Args{"n": i + 1, "label": o.Label})))
			}
		}
		detailSections = append(detailSections,
			i18n.T(l, "assistant-reports.decision_detail_options_heading")+"\n"+strings.Join(optLines, "\n"))
	}
	if fullCost := fullCostOfWaiting(&a); fullCost != "" && (!costShownInMeta || a.CostOfWaitingFull != "") {
		detailSections = append(detailSections, botcard.EscapeMarkdown(
			i18n.T(l, "assistant-reports.decision_cost", i18n.Args{"cost": fullCost})))
	}
	if bg := backgroundText(l, loc, &a); bg != "" {
		detailSections = append(detailSections,
			i18n.T(l, "assistant-reports.decision_detail_context_heading")+"\n"+botcard.EscapeMarkdown(bg))
	}
	if u := validWebURL(a.Link); u != "" {
		detailSections = append(detailSections,
			i18n.T(l, "assistant-reports.verdict_link", i18n.Args{"link": "[" + botcard.EscapeMarkdown(clip(u, 80)) + "](" + u + ")"}))
	}
	appendLinks := func() {
		todoBtn, todoURL := s.todoPageButton(ctx, t.ID)
		c.AppendToLinks(todoBtn)
		if ext := strings.TrimSpace(a.Link); ext != "" && !sameWebURL(ext, todoURL) {
			c.AppendToLinks(safeLinkButton(i18n.T(l, "assistant-reports.accept_open"), ext))
		}
	}

	if !a.AcceptedAt.IsZero() {
		if len(detailSections) > 0 {
			c.Panel(detailsTitle, false, strings.Join(detailSections, "\n\n"))
		}
		c.Note(acceptedNote(l, &a))
		appendLinks()
		return c
	}

	var bs []botcard.Button
	var menu []botcard.MenuItem
	hint := "assistant-reports.verdict_decide_hint_none"
	if a.Recommend != "" {
		bs = append(bs, botcard.Btn(i18n.T(l, "assistant-reports.verdict_take"), botcard.Primary, map[string]any{"a": "accept", "id": t.ID}))
		hint = "assistant-reports.verdict_decide_hint"
	}
	for i, o := range a.Options {
		if i == 0 && a.Recommend != "" && o.Label == a.Recommend {
			continue
		}
		if len(bs) < 3 {
			bs = append(bs, botcard.Btn(clipWordSafe(o.Label, 20), botcard.Default, map[string]any{"a": "accept", "id": t.ID, "opt": o.Label}))
			continue
		}
		menu = append(menu, botcard.MenuItem{Label: clipWordSafe(o.Label, 20), Value: map[string]any{"opt": o.Label}})
	}
	for _, r := range ownerResponses {
		menu = append(menu, botcard.MenuItem{Label: i18n.T(l, "assistant-reports.decision_response_"+r), Value: map[string]any{"resp": r}})
	}
	c.Buttons(append(bs, botcard.Overflow(map[string]any{"a": "accept", "id": t.ID}, menu...))...)
	if followUpNotice != "" {
		c.Note(followUpNotice)
	}
	if deadlineLine != "" && !deadlineShownInMeta {
		c.Note(deadlineLine)
	}
	if len(detailSections) > 0 {
		c.Panel(detailsTitle, false, strings.Join(detailSections, "\n\n"))
	}
	c.Note(i18n.T(l, hint))
	appendLinks()
	return c
}

func formatDecisionOptionLine(l i18n.Lang, idx int, label, leadsTo string, recommended bool) string {
	if leadsTo == "" {
		if recommended {
			return i18n.T(l, "assistant-reports.decision_option_recommended_short", i18n.Args{"n": idx + 1, "label": label})
		}
		return i18n.T(l, "assistant-reports.decision_option_short", i18n.Args{"n": idx + 1, "label": label})
	}
	if recommended {
		return i18n.T(l, "assistant-reports.decision_option_recommended", i18n.Args{"n": idx + 1, "label": label, "leads_to": leadsTo})
	}
	return i18n.T(l, "assistant-reports.decision_option", i18n.Args{"n": idx + 1, "label": label, "leads_to": leadsTo})
}

// fitDecisionOptions formats a decision's options to fit strictly within budget runes without cutting
// mid-word, returning (block, trimmed). Full option labels and up to decisionOptionLeadsToMaxRunes
// runes of each leads_to are preserved whenever they fit; under extreme multi-option or oversized
// inputs, leads_to is fairly shortened via water-filling before labels are ever truncated. Whenever
// any option label or leads_to is shortened or omitted on first screen, trimmed is true so callers
// preserve the full untruncated options inside the collapsible Panel.
func fitDecisionOptions(l i18n.Lang, a *acceptAsk, budget int) (string, bool) {
	if len(a.Options) == 0 {
		return "", false
	}
	if budget <= 0 {
		return "", true
	}
	n := len(a.Options)
	rawLabels := make([]string, n)
	leads := make([]string, n)
	recs := make([]bool, n)
	leadsPreCapped := false
	for i, o := range a.Options {
		rawLabels[i] = oneLine(o.Label)
		recs[i] = i == 0 && a.Recommend != "" && o.Label == a.Recommend
		lt := oneLine(o.LeadsTo)
		if utf8.RuneCountInString(lt) > decisionOptionLeadsToMaxRunes {
			lt = clipWordSafe(lt, decisionOptionLeadsToMaxRunes)
			leadsPreCapped = true
		}
		leads[i] = lt
	}

	fullLines := make([]string, n)
	for i := range a.Options {
		fullLines[i] = formatDecisionOptionLine(l, i, rawLabels[i], leads[i], recs[i])
	}
	if full := strings.Join(fullLines, "\n"); utf8.RuneCountInString(full) <= budget {
		return full, leadsPreCapped
	}

	var smallestShort string
	for _, labelCap := range []int{0, 48, 36, 28, 24, 18, 14, 10, 6} {
		labels := make([]string, n)
		shortLines := make([]string, n)
		for i := range a.Options {
			lbl := rawLabels[i]
			if labelCap > 0 && utf8.RuneCountInString(lbl) > labelCap {
				lbl = clipWordSafe(lbl, labelCap)
			}
			labels[i] = lbl
			shortLines[i] = formatDecisionOptionLine(l, i, lbl, "", recs[i])
		}
		shortJoined := strings.Join(shortLines, "\n")
		smallestShort = shortJoined
		shortRunes := utf8.RuneCountInString(shortJoined)
		if shortRunes > budget {
			continue
		}

		if withLeads, ok := fitOptionLeadsWaterFill(l, labels, leads, recs, shortLines, budget-shortRunes, budget); ok {
			return withLeads, true
		}
		return shortJoined, true
	}

	return clipMultilineWordSafe(smallestShort, budget), true
}

func fitOptionLeadsWaterFill(l i18n.Lang, labels, leads []string, recs []bool, shortLines []string, avail, totalBudget int) (string, bool) {
	n := len(labels)
	want := make([]int, n)
	totalSep := 0
	remCount := 0
	for i := range labels {
		if leads[i] == "" {
			continue
		}
		want[i] = utf8.RuneCountInString(leads[i])
		sep := utf8.RuneCountInString(formatDecisionOptionLine(l, i, labels[i], "x", recs[i])) - utf8.RuneCountInString(shortLines[i]) - 1
		if sep > 0 {
			totalSep += sep
		}
		remCount++
	}
	if remCount == 0 {
		return "", false
	}
	remPool := avail - totalSep
	if remPool <= 0 {
		return "", false
	}

	alloc := make([]int, n)
	done := make([]bool, n)
	for i := range labels {
		if want[i] == 0 {
			done[i] = true
		}
	}
	for remCount > 0 && remPool > 0 {
		share := remPool / remCount
		progressed := false
		for i := range labels {
			if done[i] {
				continue
			}
			if want[i] <= share {
				alloc[i] = want[i]
				done[i] = true
				remPool -= want[i]
				remCount--
				progressed = true
			}
		}
		if !progressed {
			rem := remPool % remCount
			remIdx := 0
			for i := range labels {
				if done[i] {
					continue
				}
				quota := share
				if remIdx < rem {
					quota++
				}
				remIdx++
				alloc[i] = quota
				done[i] = true
			}
			break
		}
	}

	for i := range labels {
		if want[i] == 0 {
			continue
		}
		if alloc[i] < want[i] && alloc[i] < decisionOptionMinLeadsRunes {
			return "", false
		}
	}

	lines := make([]string, n)
	for i := range labels {
		lt := leads[i]
		if want[i] > 0 && alloc[i] < want[i] {
			lt = clipWordSafe(lt, alloc[i])
		}
		lines[i] = formatDecisionOptionLine(l, i, labels[i], lt, recs[i])
	}
	joined := strings.Join(lines, "\n")
	if utf8.RuneCountInString(joined) > totalBudget {
		return "", false
	}
	return joined, true
}

// liveText says how far a task's work went out, from its delivery (delivery.go) or else its stage; "" when not known.
func liveText(l i18n.Lang, st todoStage) string {
	if d := st.Delivery; d != nil {
		switch d.State {
		case deliveryLive:
			return i18n.T(l, "assistant-reports.live_live")
		case deliveryNone:
			return i18n.T(l, "assistant-reports.live_none")
		case deliveryPR, deliveryMerged, deliveryOff:
			return i18n.T(l, "assistant-reports.live_held_"+d.State)
		}
	}
	switch st.Stage {
	case "verify":
		return i18n.T(l, "assistant-reports.live_live")
	case "deploy":
		return i18n.T(l, "assistant-reports.live_unchecked")
	case "review":
		return i18n.T(l, "assistant-reports.live_held_pr")
	case "merge":
		return i18n.T(l, "assistant-reports.live_held_merged")
	}
	return ""
}

// conclusionInput is what a review says of a task's result, for its conclusion card.
type conclusionInput struct {
	AskedAt        time.Time // the review that raised this decision
	Outcome        string    // outcomeDone, outcomeCannot or outcomeDecide
	Headline       string    // concise first-screen decision headline (<= 120 runes)
	Reason         string    // one sentence of why (the review's note when it gave none; legacy decision question)
	EvidenceDetail string    // optional longer rationale / verification numbers (collapsed on Feishu cards)
	Link           string    // the link it gave ("" or not a web address: one is found, see conclusionLink)
	Recommend      string    // a decision's recommended option
	Note           string
	Checks         []ReviewCheck
	// Deadline and Reversible: a decision's deadline and whether it can be undone (#3127, decision_deadline.go).
	Deadline   time.Time
	Reversible bool
	// Decision: a decision's why_owner, options and cost of waiting (#3804, decision.go); the zero value for the rest.
	Decision reviewDecision
	Reviewer string // the supervisor raising this decision, for its pending manual-resume refusal
	// ForBriefing: the decision can wait and is held for the next briefing: no card now (#4930, decision_wait.go).
	ForBriefing bool
	// RaisedBy: the leader conversation or background supervisor that raised it, kept while it is held (acceptAsk).
	RaisedBy string
	// Check: the recurring schedule whose progress check raised the decision (acceptAsk.Check).
	Check string
	// Verified: the supervisor checked the evidence (supervisorVerified): a done or cannot conclusion tells the owner and
	// is not left for them to acknowledge (#3240).
	Verified bool
}

// ownerResultNotice uses the ordinary conversation feed, which keeps notices outside supervision folds.
func (s *Service) ownerResultNotice(ctx context.Context, t Todo, result string) *FeedItem {
	title := i18n.T(s.lang(ctx), "assistant-reports.verdict_title", i18n.Args{"task": clip(oneLine(t.Title), 80)})
	body, _ := json.Marshal(noticeBody{Text: title + "\n" + clip(result, 2000)})
	return &FeedItem{ID: "feed_" + randomHex(8), Conversation: t.Origin, Kind: feedNotice, Ref: t.ID, Body: body}
}

// askConclusion keeps supervised task t's conclusion as its ask and posts its card when the bot can; true when the card
// went out (false: none is due, the bot could not take it yet and retryAcceptance tries it again, or no card was made).
// A later conclusion takes the place of the one before, whose cards are dead from then on (Earlier). A task whose deployed
// work asks to be verified this round gets no second card for a done one: that "Please verify" card says the verdict on
// top (a decision still asks, as its own card).
func (s *Service) askConclusion(ctx context.Context, t Todo, in conclusionInput) bool {
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return false
	}
	var earlier []string
	if old := b.asks[t.ID]; old != nil {
		if in.Outcome != outcomeDecide && (old.AskedAt.IsZero() || !old.Conclusion && !acceptAskStale(old, t)) {
			// A "Please verify" card is going out, or is up for this round: it is this conclusion. A decision is not: it
			// stands in for a "Please verify" still being written, which then gives way (postAsk, #3804).
			b.mu.Unlock()
			return false
		}
		earlier = lastOf(slices.Concat(old.Earlier, old.Messages), acceptEarlierMost)
	}
	b.asks[t.ID] = &acceptAsk{Earlier: earlier} // claimed, as askAcceptance does
	b.mu.Unlock()
	if in.Outcome == outcomeDecide {
		s.revokeCompositeOneShotsForTodo(t.ID)
	}
	l := s.botLang(ctx)
	note, _, _ := strings.Cut(strings.TrimSpace(in.Note), "\n")
	askedAt := in.AskedAt
	if askedAt.IsZero() {
		askedAt = time.Now().UTC()
	}
	rawReason := cmp.Or(strings.TrimSpace(in.Reason), note)
	cleanedReason := clip(oneLine(rawReason), 120)
	var headline, evidenceDetail string
	if in.Outcome == outcomeDecide {
		cleanHead := cleanDecisionText(in.Headline)
		rawDecisionReason := strings.TrimSpace(in.Reason)
		if cleanHead == "" {
			rawDecisionReason = cmp.Or(rawDecisionReason, note)
		}
		cleanedReason = clip(cleanDecisionText(rawDecisionReason), decisionReasonMaxRunes)
		if cleanHead != "" {
			var headOverflow string
			headline, headOverflow = splitDecisionText(cleanHead, decisionHeadlineMaxRunes)
			if cleanedReason == "" {
				if headOverflow != "" {
					cleanedReason = clip(cleanHead, decisionReasonMaxRunes)
				} else {
					cleanedReason = headline
				}
			}
			evidenceDetail = appendDecisionDetail(headOverflow, in.EvidenceDetail)
		} else {
			var reasonOverflow string
			headline, reasonOverflow = splitDecisionText(cleanedReason, decisionHeadlineMaxRunes)
			evidenceDetail = appendDecisionDetail(reasonOverflow, in.EvidenceDetail)
		}
	}
	a := acceptAsk{Conclusion: true, Outcome: in.Outcome, Headline: headline, Reason: cleanedReason,
		EvidenceDetail: evidenceDetail, Recommend: clipWordSafe(oneLine(in.Recommend), 120),
		Link: s.conclusionLink(ctx, t, in), AskedAt: askedAt, Earlier: earlier}
	if in.Outcome == outcomeDecide && a.Recommend != "" {
		a.Deadline, a.Reversible = in.Deadline, in.Reversible
	}
	if in.Outcome == outcomeDecide {
		if in.Check == "" && in.Reviewer != "" {
			a.ResumeTerminal = s.todos.takeResumeTerminal(t.ID, in.Reviewer, a.AskedAt)
		}
		a.WhyOwner, a.Options, a.OptionLeadsFull = in.Decision.WhyOwner, in.Decision.Options, in.Decision.OptionLeadsFull
		a.OptionFollowUps = cloneCompositeBotMessages(in.Decision.OptionFollowUps)
		a.CostOfWaiting, a.CostOfWaitingFull = in.Decision.CostOfWaiting, in.Decision.CostOfWaitingFull
		a.From, a.Stands = s.decisionBackground(ctx, t) // the hub's, not the model's: where it came from, where it stands
		a.ForBriefing, a.Check = in.ForBriefing, in.Check
		if a.ForBriefing {
			a.RaisedBy = in.RaisedBy
		}
	}
	if a.Reason == "" && in.Outcome == outcomeDone {
		a.Reason = i18n.T(l, "assistant-reports.verdict_done_default")
	}
	if in.Verified && in.Outcome != outcomeDecide {
		a.AcceptedAt, a.BySupervisor = a.AskedAt, true
	}
	if ag := lastAgent(t); ag.SessionID != "" {
		a.MachineID, a.SessionID = ag.MachineID, ag.SessionID
	}
	return s.postAsk(ctx, t, a)
}

// lastAgent is the primary agent that worked on t last, falling back to the
// last spawned subagent only when no primary agent is attached (none: zero).
func lastAgent(t Todo) TodoAgent {
	if len(t.Agents) == 0 {
		return TodoAgent{}
	}
	for i := len(t.Agents) - 1; i >= 0; i-- {
		a := t.Agents[i]
		if a.Source != sourceSpawned && a.ReleasedAt == nil && a.DismissedAt == nil {
			return a
		}
	}
	for i := len(t.Agents) - 1; i >= 0; i-- {
		if t.Agents[i].Source != sourceSpawned {
			return t.Agents[i]
		}
	}
	return t.Agents[len(t.Agents)-1]
}

// validWebURL returns raw trimmed when it is a well-formed http(s) URL with a non-empty host; "" otherwise.
func validWebURL(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" || urlRe.FindString(u) != u {
		return ""
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return u
	default:
		return ""
	}
}

// todoRepositoryDeliveryPR returns the first canonical delivery PR/MR URL saved in task id's repository bindings.
// It reads saved bindings without mutating state and skips reference-role links.
func (s *Service) todoRepositoryDeliveryPR(ctx context.Context, id string) string {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return ""
	}
	set, err := st.TodoRepositories(ctx, id)
	if err != nil {
		return ""
	}
	for _, row := range set.Repositories {
		for _, l := range row.Links {
			if l.Kind != "pull_request" {
				continue
			}
			role := l.Role
			if role == "" {
				role = repository.LinkRoleDelivery
			}
			if role != repository.LinkRoleDelivery {
				continue
			}
			if u := validWebURL(l.CanonicalURL); u != "" {
				return u
			}
		}
	}
	return ""
}

// conclusionLink is the one link of a conclusion: the one the review gave, when it is a web address; else the task's
// stage PR (or PRURL); else a canonical saved repository delivery PR/MR link; else the first web address in the
// review's note and evidence; else the agent's conversation; else the task's page.
func (s *Service) conclusionLink(ctx context.Context, t Todo, in conclusionInput) string {
	if u := validWebURL(in.Link); u != "" {
		return u
	}
	if pr := validWebURL(cmp.Or(s.todoStages(ctx)[t.ID].PR, t.PRURL)); pr != "" {
		return pr
	}
	if pr := s.todoRepositoryDeliveryPR(ctx, t.ID); pr != "" {
		return pr
	}
	texts := []string{in.Note}
	for _, c := range in.Checks {
		texts = append(texts, c.Evidence)
	}
	if u := validWebURL(strings.TrimRight(urlRe.FindString(strings.Join(texts, "\n")), ".,;:!?")); u != "" {
		return u
	}
	web := s.webBase(ctx)
	if ag := lastAgent(t); web != "" && ag.SessionID != "" {
		return sessionLink(web, ag.MachineID, ag.SessionID, false)
	}
	return todoLink(web, t.ID)
}

// dropDecision ends task id's decision still waiting, once its review moved on (rework, cancelled): it is no longer
// listed, its button takes nothing, and a reply to its card is answered "already handled".
func (s *Service) dropDecision(ctx context.Context, id string) {
	s.supersedeDecision(ctx, id, "")
}

// supersedeDecision clears task id's open needs_user decision ask when supervision transitions the review via
// task_review, recording the natural-language reason (never fabricating an owner selection), notifying clients so it
// leaves "Needs you", and redrawing any Lark cards to remove buttons and display the supersession note (#13112).
func (s *Service) supersedeDecision(ctx context.Context, id, reason string) {
	reason = clip(oneLine(strings.TrimSpace(reason)), 300)
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return
	}
	a := b.asks[id]
	if a == nil || !decideAsk(a) || !a.AcceptedAt.IsZero() {
		b.mu.Unlock()
		return
	}
	now := time.Now().UTC()
	a.AcceptedAt = now
	if !a.Deadline.IsZero() && a.DueAt.IsZero() {
		a.DueAt = now
	}
	a.Superseded = true
	a.SupersededReason = reason
	s.saveAcceptLocked(ctx)
	cp := *a
	b.mu.Unlock()
	s.askChanged(ctx)
	s.todoPushOver(id) // a later decision of the task rings again
	s.revokeCompositeOneShotsForTodo(id)
	if len(cp.Messages) > 0 {
		s.updateAskCards(ctx, id, cp)
	}
}

// askCopy is task id's ask as it is now (false: none, or a claim still going out).
func (s *Service) askCopy(id string) (acceptAsk, bool) {
	a, _, ok := s.askCopyReadable(id)
	return a, ok
}

// askCopyReadable is the three-state form of askCopy. readable is false when the acceptance book could not be read
// (a transient settings-store failure), which is not evidence that no owner card exists: callers that would spend a
// once-per-round marker on that conclusion must hold off and retry rather than treat an unreadable ledger as card-less.
// ok is false both for an unreadable book and for a readable one with no ask; the distinction is readable.
func (s *Service) askCopyReadable(id string) (ask acceptAsk, readable, ok bool) {
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(context.Background()) {
		return acceptAsk{}, false, false
	}
	a := b.asks[id]
	if a == nil || a.AskedAt.IsZero() {
		return acceptAsk{}, true, false
	}
	return *a, true, true
}

// takeRecommendation: the owner took decision a's recommended option for task id (or, a.ByDefault, nobody answered by its
// deadline and the hub took it, #3127): it is kept in the todo's decisions and sent to the task's agent, whose next stop
// comes back to the supervisor (userDecided). With no Agent to receive an explicit owner choice, the choice is recorded
// and handed to the supervisor instead. Any other delivery error takes nothing and leaves the round retryable. A
// failed automatic default keeps the old rollback and owner-reminder behavior. A decision a recurring check raised
// (a.Check) is about the supervisor's approach, not the Agent's work: it is recorded and goes to the supervisor with
// what the option leads to, and the Agent hears only what the supervisor then tells it (checkDecided, #11587).
func (s *Service) takeRecommendation(ctx context.Context, id string, a acceptAsk) (acceptResult, error) {
	t, ok := s.todoNow(id)
	if !ok {
		return acceptResult{}, db.ErrTodoNotFound
	}
	l := s.botLang(ctx)
	msg := i18n.T(l, "assistant-reports.verdict_take_to_agent", i18n.Args{"option": a.Recommend})
	row := db.TodoDecisionRow{Question: cmp.Or(a.Reason, i18n.T(l, "assistant-reports.verdict_decide")), Choice: decisionText(a.Recommend),
		Source: db.DecisionManual, SourceMachine: relayedDecisionRef(ctx).MachineID, SourceSession: relayedDecisionRef(ctx).SessionID}
	if a.ByDefault {
		msg = i18n.T(l, "assistant-reports.verdict_default_to_agent", i18n.Args{"option": a.Recommend})
		// The hub's call at the deadline, not the owner's: an agent's source, with the reason saying so.
		row.Reason, row.Source = defaultReason(l, s.location(ctx), a.Deadline), db.DecisionAgent
	}
	var sendErr error
	if a.Check == "" && a.OutsideID == "" {
		if _, err := s.relayToTask(ctx, t.Origin, id, msg, a.Recommend, func(cur Todo) bool {
			return cur.DoneAt == nil && !acceptAskStale(&a, cur)
		}); err != nil {
			s.logf("task %s: conclusion to agent: %v", id, err)
			if a.ByDefault || !decisionWaitsForSupervisor(err) {
				return acceptResult{}, err // a retryable failure or an automatic default takes nothing
			}
			sendErr = err
		}
	}
	decisionID := projection.DecisionAskID(a.AskedAt)
	if st := s.todoDB(); st != nil {
		at := decisionNow()
		row.ID, row.TodoID, row.CreatedAt = "dec_"+randomHex(8), id, at
		if ok, err := s.insertDecision(ctx, st, row); err != nil {
			s.logf("task %s: conclusion decision: %v", id, err)
		} else if ok {
			decisionID = row.ID
			if !a.ByDefault {
				s.ownerDecided(id, row.ID, a.WhyOwner)
			}
			s.decisionsChanged(ctx, id, at)
		}
	}
	result := acceptSucceeded()
	switch {
	case a.OutsideID != "":
		// An outside caller polls the answer; there is no Agent or supervisor to relay to.
	case a.Check != "":
		if err := s.checkDecided(ctx, t, &a, a.Recommend, false); err != nil {
			return acceptResult{}, err
		}
	case sendErr != nil:
		var err error
		result, err = s.decisionNotDelivered(ctx, id, a.AskedAt, a.Recommend, sendErr)
		if err != nil {
			return acceptResult{}, err
		}
	default:
		if err := s.userDecided(ctx, id, a.AskedAt); err != nil {
			return acceptResult{}, wordsSent{err}
		}
	}
	if !a.ByDefault && a.OutsideID == "" {
		if idx := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == a.Recommend }); idx >= 0 {
			s.issueCompositeOneShot(ctx, t, &a, idx, decisionID)
		}
	}
	return result, nil
}

// userDecided: the owner answered supervised task id's decision, and the answer went to its agent or its supervisor for
// delivery. The task no longer waits for them, so its agent's next stop comes back to the supervisor as any stop does
// (superviseJudged), whether it finished or not, and the supervision messages are about it again.
func (s *Service) userDecided(ctx context.Context, id string, askedAt time.Time) error {
	_, _, err := s.updateSupervisionGuarded(ctx, id, nil, func(v *Supervision) bool {
		if v.State != reviewNeedsUser {
			return false
		}
		v.State = ""
		if v.Round > 0 {
			v.State = reviewRework
		}
		return true
	}, db.TodoSupervisionGuard{AnswerAskID: projection.DecisionAskID(askedAt)})
	if errors.Is(err, db.ErrTodoStateConflict) {
		return errAskStale
	}
	return err
}
