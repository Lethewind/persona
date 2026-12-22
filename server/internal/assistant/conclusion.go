package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/visualevidence"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Conclusion cards (#1226, docs/extensions/bots.md "Conclusions"): the owner hands out many tasks and wants one thing of
// each, its conclusion. When the main conversation's review of a supervised task gives a result (task_review accepted, or
// needs_user), the task gets one card: a verdict (done / cannot be done / needs your decision), one sentence of why and
// labeled links (PRs, pages, documents or the agent's conversation). A decision carries the option the supervisor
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
	case decideAsk(a) && a.Answer != nil && (a.Answer.Delivery == decisionAnswerPending || a.Answer.Delivery == decisionAnswerBlocked) && a.Chosen != "":
		return i18n.T(l, "assistant-reports.decision_chosen_pending_delivery", i18n.Args{"option": a.Chosen})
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
	notice := acceptedDeliveryNotice(l, t)
	if notice == "" || delivery != nil && delivery.State == deliveryLive {
		if live := liveText(l, s.todoStages(ctx)[t.ID]); live != "" {
			now += " · " + botcard.EscapeMarkdown(live)
		}
	}
	c.Markdown(i18n.T(l, "assistant-reports.goal_head", i18n.Args{"goal": botcard.EscapeMarkdown(clip(oneLine(t.Title), 80)), "now": now}))
	// The criteria and how each ended stay on the task's page, not on the card (#10380): the card leads with the result,
	// and names only what was not met, so a shortfall is never hidden behind "Done".
	if line := notMetLine(l, s.resultOfTodo(t.ID)); line != "" {
		c.Markdown(line)
	}
	if notice != "" {
		c.Markdown(botcard.EscapeMarkdown(strings.TrimSpace(notice)))
	}
	var openRepairTodo Todo
	if r := triageLatestReview(t.Supervision); r != nil && r.FollowUpMode == taskapp.FollowUpModeDecide && r.FollowUpTodoID != "" {
		if f, ok := s.todoNow(r.FollowUpTodoID); ok && f.DoneAt == nil {
			openRepairTodo = f
			c.Markdown(botcard.EscapeMarkdown(i18n.T(l, "assistant-reports.conclusion_repair_decision_open", i18n.Args{"task": clip(oneLine(f.Title), 80)})))
		}
	}
	if len(a.Links) == 0 && a.Link != "" {
		c.Markdown(i18n.T(l, "assistant-reports.verdict_link", i18n.Args{"link": "[" + botcard.EscapeMarkdown(clip(a.Link, 80)) + "](" + a.Link + ")"}))
	} else {
		for _, link := range normalizedCardLinks(a.Link, a.Links) {
			c.Markdown("[" + botcard.EscapeMarkdown(link.Label) + "](" + link.URL + ")")
		}
	}
	if !a.AcceptedAt.IsZero() {
		return c.Note(acceptedNote(l, &a))
	}
	bs := []botcard.Button{botcard.Btn(i18n.T(l, "assistant-reports.verdict_ack"), botcard.Primary, map[string]any{"a": "accept", "id": t.ID})}
	for _, link := range normalizedCardLinks(a.Link, a.Links) {
		label := link.Label
		if len(a.Links) == 0 {
			label = i18n.T(l, "assistant-reports.accept_open")
		}
		bs = append(bs, safeLinkButton(label, link.URL))
	}
	if openRepairTodo.ID != "" {
		if u := todoLink(s.webBase(ctx), openRepairTodo.ID); u != "" {
			bs = append(bs, safeLinkButton(i18n.T(l, "assistant-reports.decide"), u))
		}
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
	var visualCue string
	visual := a.VisualEvidence
	if visual.HasAny() && s.askPolicyBlocked(ctx, t, &a) {
		visual = nil
	}
	hasVisual := visual.HasAny() && visualEvidenceSummary(l, visual) != ""
	if hasVisual {
		visualCue = visualevidence.MetaCue(l, visualEvidenceSummary(l, visual))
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
	tryMeta(visualCue)
	tryMeta(originShort)
	if len(metaParts) > 0 {
		c.Meta(metaParts...)
	}

	var detailSections []string
	var followUpNotice string
	detailsTitle := i18n.T(l, "assistant-reports.decision_details_title")
	hasFollowUpSection := false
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
			disp := outboundtext.FormatTarget(l, m.Target, title)
			targetDisplayCache[m.Target] = disp
			return disp
		}
		if sec := formatCompositeFollowUpsSection(l, &a, targetDisplay, true); sec != "" {
			detailSections = append(detailSections, sec)
			hasFollowUpSection = true
		}
		if a.AcceptedAt.IsZero() {
			followUpNotice = formatCompositeFollowUpCardNotice(l, &a, targetDisplay)
		}
	}
	switch {
	case hasVisual:
		detailsTitle = visualevidence.PanelTitle(l, visualEvidenceSummary(l, visual), hasFollowUpSection)
	case hasFollowUpSection:
		detailsTitle = i18n.T(l, "assistant-reports.decision_details_with_send_title")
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
	appendLinksTo := func(dst *botcard.Card) {
		todoBtn, todoURL := s.todoPageButton(ctx, t.ID)
		dst.AppendToLinks(todoBtn)
		for _, link := range normalizedCardLinks(a.Link, a.Links) {
			if !outboundtext.SameWebURL(link.URL, todoURL) {
				label := link.Label
				if len(a.Links) == 0 {
					label = i18n.T(l, "assistant-reports.accept_open")
				}
				dst.AppendToLinks(safeLinkButton(label, link.URL))
			}
		}
	}

	if !a.AcceptedAt.IsZero() {
		noteText := acceptedNote(l, &a)
		appendTail := func(dst *botcard.Card) {
			dst.Note(noteText)
			appendLinksTo(dst)
		}
		appendBoundedDecisionPanel(c, l, detailsTitle, visual, detailSections, appendTail)
		appendTail(c)
		return c
	}

	hint := "assistant-reports.verdict_decide_hint_none"
	if a.Recommend != "" {
		hint = "assistant-reports.verdict_decide_hint"
	}
	c.Buttons(decisionformat.CardActions(l, t.ID, a.Recommend, a.Options, ownerResponses)...)
	if followUpNotice != "" {
		c.Note(followUpNotice)
	}
	if deadlineLine != "" && !deadlineShownInMeta {
		c.Note(deadlineLine)
	}
	hintText := i18n.T(l, hint)
	appendTail := func(dst *botcard.Card) {
		dst.Note(hintText)
		appendLinksTo(dst)
	}
	appendBoundedDecisionPanel(c, l, detailsTitle, visual, detailSections, appendTail)
	appendTail(c)
	return c
}

// fitDecisionOptions formats a decision's options to fit within budget runes (decisionformat.FitOptions).
func fitDecisionOptions(l i18n.Lang, a *acceptAsk, budget int) (string, bool) {
	return decisionformat.FitOptions(l, a.Options, a.Recommend, budget)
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
	AskedAt        time.Time       // the review that raised this decision
	Outcome        string          // outcomeDone, outcomeCannot or outcomeDecide
	Headline       string          // concise first-screen decision headline (<= 120 runes)
	Reason         string          // one sentence of why (the review's note when it gave none; legacy decision question)
	EvidenceDetail string          // optional longer rationale / verification numbers (collapsed on Feishu cards)
	VisualEvidence *visualEvidence // optional structured screenshots, before/after metrics, and preview links
	Links          []visualLink    // individually actionable deliverables, separate from folded evidence
	Link           string          // the link it gave ("" or not a web address: one is found, see conclusionLink)
	Recommend      string          // a decision's recommended option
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
	Verified    bool
	KeepOffChat bool // the notification for this result was held, dropped or not confirmed
}

// ownerResultNotice uses the ordinary conversation feed, which keeps notices outside supervision folds.
func (s *Service) ownerResultNotice(ctx context.Context, t Todo, result string) *FeedItem {
	title := i18n.T(s.lang(ctx), "assistant-reports.verdict_title", i18n.Args{"task": clip(oneLine(t.Title), 80)})
	body, _ := json.Marshal(noticeBody{Text: title + "\n" + clip(result, 2000)})
	return &FeedItem{ID: "feed_" + randomHex(8), Conversation: cmp.Or(t.Origin, supervisorOf(t)), Kind: feedNotice, Ref: t.ID, Body: body}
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
		EvidenceDetail: evidenceDetail, Recommend: clipWordSafe(oneLine(in.Recommend), 120), NoCard: in.KeepOffChat,
		Link: s.conclusionLink(ctx, t, in), AskedAt: askedAt, Earlier: earlier}
	if len(in.Links) > 0 {
		a.Links = normalizedCardLinks(in.Link, in.Links)
	}
	if in.Outcome == outcomeDecide && a.Recommend != "" {
		a.Deadline, a.Reversible = in.Deadline, in.Reversible
	}
	if in.Outcome == outcomeDecide {
		if in.Check == "" && in.Reviewer != "" {
			a.ResumeTerminal = s.todos.takeResumeTerminal(t.ID, in.Reviewer, a.AskedAt)
		}
		a.WhyOwner, a.Options, a.OptionLeadsFull = in.Decision.WhyOwner, in.Decision.Options, in.Decision.OptionLeadsFull
		if in.Check == "" && slices.ContainsFunc(a.Options, func(option DecisionOption) bool { return option.GrantsExecute }) {
			a.Options = slices.Clone(a.Options)
			offer := s.executionOffer(ctx, t)
			for index, option := range a.Options {
				if option.GrantsExecute {
					a.Options[index].ExecutionPermission = offer
				}
			}
		}
		a.OptionFollowUps = cloneCompositeBotMessages(in.Decision.OptionFollowUps)
		a.VisualEvidence = in.VisualEvidence.Clone()
		if a.VisualEvidence == nil {
			a.VisualEvidence = in.Decision.VisualEvidence.Clone()
		}
		// Include the to-do's own attachments before the ask is saved: risk=open and batch
		// exclusion apply even while the decision is held for a briefing or the bot is off.
		s.prepareDecisionTodoImages(t, &a)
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

func validWebURL(raw string) string { return textfmt.ValidWebURL(raw) }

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
	msg := decisionformat.RelayRecommended(l, cmp.Or(a.Headline, a.Reason), a.Recommend, a.WhyOwner, a.Options, a.OptionLeadsFull, a.ByDefault)
	row := db.TodoDecisionRow{Question: cmp.Or(a.Reason, i18n.T(l, "assistant-reports.verdict_decide")), Choice: decisionText(a.Recommend),
		Source: db.DecisionManual, SourceMachine: relayedDecisionRef(ctx).MachineID, SourceSession: relayedDecisionRef(ctx).SessionID}
	if a.ByDefault {
		// The hub's call at the deadline, not the owner's: an agent's source, with the reason saying so.
		row.Reason, row.Source = defaultReason(l, s.location(ctx), a.Deadline), db.DecisionAgent
	}
	var sendErr error
	if a.Check == "" && a.OutsideID == "" && !a.ByDefault && !a.AskedAt.IsZero() {
		return s.takeRecordedRecommendation(ctx, id, t, &a, row, msg)
	}
	if a.Check == "" && a.OutsideID == "" {
		if !a.AskedAt.IsZero() {
			if err := s.requireUnrecordedDecision(ctx, id, a.AskedAt); err != nil {
				return acceptResult{}, err
			}
		}
		sendCtx := withTaskDecisionSend(ctx, a.AskedAt)
		if _, err := s.relayToTask(sendCtx, cmp.Or(t.Origin, supervisorOf(t)), id, msg, a.Recommend, func(cur Todo) bool {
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
		var selected DecisionOption
		if index := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == a.Recommend }); index >= 0 {
			selected = a.Options[index]
		}
		if ok, err := s.insertDecision(ctx, st, ownerDecisionProvenance(ctx, t, a, selected, row)); err != nil {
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
		if n := len(v.Reviews); n > 0 && v.Reviews[n-1].DecisionKey != "" {
			v.Reviews[n-1].OwnerResponseAt = time.Now().UTC()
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
