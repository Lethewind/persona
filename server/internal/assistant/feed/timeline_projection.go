package feed

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

// Timeline feed projection (#37328): one metadata record for every item the caller already made visible. It never
// reads the store, the to-do ledger or the extension scope. The root supplies the authoritative plan states and one
// TaskCard-shaped evidence row per plan task; absent evidence is unknown, never assumed settled.

const (
	timelineFeedRank     = 20
	timelineFeedAnswered = "answered"
)

// TimelineMetaQuery is the opt-in query parameter for timeline metadata.
const TimelineMetaQuery = timelinewire.MetaQuery

// TimelineEntries projects items already filtered by the caller. The caller also supplies the authoritative plans
// and task cards that survived the same visibility filter; absent evidence is unknown, never assumed settled.
func TimelineEntries[P any](items []assistantwire.FeedItem, plans map[string]P,
	todoCards []assistantwire.TaskCard) []timelinewire.TimelineEntryMeta {
	planEvidence := timelineDecodePlans(plans)
	planCards := map[string]map[int]assistantwire.TaskCard{}
	byTodo := map[string][]assistantwire.TaskCard{}
	for _, c := range todoCards {
		if c.TodoID != "" {
			byTodo[c.TodoID] = append(byTodo[c.TodoID], c)
		}
		if c.PlanID != "" && c.Index != nil {
			if planCards[c.PlanID] == nil {
				planCards[c.PlanID] = map[int]assistantwire.TaskCard{}
			}
			planCards[c.PlanID][*c.Index] = c
		}
	}

	out := make([]timelinewire.TimelineEntryMeta, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		if it.ID == "" || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		class, facts := timelineItemFacts(it, planEvidence, planCards, byTodo)
		out = append(out, timelineEntryMeta(it, class, facts))
	}
	return out
}

// TrayTimelineEntries projects the settled receipt and report summaries named by tray task cards. It never creates a
// feed row or changes the tray entry: the returned id and anchor.item_id are the original receipt/report dedup ids, so
// a native summary can locate the same record without copying the task's audit stream into the main conversation.
// Items is the visible feed evidence available to this read; a referenced body that is absent stays an unknown-locked,
// still-locatable summary rather than being guessed safe. Duplicate card references yield one entry.
func TrayTimelineEntries(cards []assistantwire.TaskCard, items []assistantwire.FeedItem) []timelinewire.TimelineEntryMeta {
	byID := make(map[string]assistantwire.FeedItem, len(items))
	for _, it := range items {
		if it.ID != "" {
			byID[it.ID] = it
		}
	}
	out := make([]timelinewire.TimelineEntryMeta, 0, len(cards)*2)
	seen := map[string]bool{}
	add := func(id, kind, todoID string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		it, ok := byID[id]
		if !ok {
			it = assistantwire.FeedItem{ID: id, Kind: kind, Ref: todoID}
		}
		class, facts := timelineItemFacts(it, nil, nil, nil)
		out = append(out, timelineEntryMeta(it, class, facts))
	}
	for _, card := range cards {
		add(card.ReceiptID, feedReceipt, card.TodoID)
		add(card.ReportID, feedReport, card.TodoID)
	}
	return out
}

func timelineEntryMeta(it assistantwire.FeedItem, class timelinewire.TimelineEntryClass,
	facts timelinewire.SafetyFacts) timelinewire.TimelineEntryMeta {
	if it.At.IsZero() {
		facts.Incomplete = true
	}
	anchor := timelinewire.TimelineAnchor{
		SourceKind: timelinewire.TimelineSourceKindFeed,
		At:         it.At,
		ItemID:     timelinewire.TimelineItemID(it.ID),
		SourceRank: timelineFeedRank,
	}
	return timelinewire.Meta("feed:"+it.ID, class, anchor, facts)
}

func timelineItemFacts(it assistantwire.FeedItem, plans map[string]*timelinePlanEvidence,
	planCards map[string]map[int]assistantwire.TaskCard,
	byTodo map[string][]assistantwire.TaskCard) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	facts := timelineOwnerSourceFacts(it.Body)
	switch it.Kind {
	case feedPlan:
		return timelinePlanFacts(it, plans, planCards, &facts)
	case feedTask:
		return timelineTaskFacts(it, byTodo, &facts)
	case feedReceipt:
		return timelineReceiptFacts(it, &facts)
	case timelineFeedAnswered:
		return timelineAnsweredFacts(it, &facts)
	case feedRouted:
		return timelineRoutedFacts(it, byTodo, &facts)
	case feedReport:
		return timelineReportFacts(it, &facts)
	case feedReview:
		return timelineReviewFacts(it, &facts)
	case feedStartRemedy:
		// A start remedy records keys, typed words and the owner's answer at the computer. Keep the whole record
		// outside even when its task later settled.
		facts.OwnerContent = true
		return timelinewire.TimelineEntryClassActiveTaskCard, facts
	case feedToday:
		return timelineTodayFacts(it, &facts)
	case modapi.FeedKindBrief:
		return timelineBriefFacts(it, &facts)
	case feedInboxSuggestion:
		return timelineInboxSuggestionFacts(it, &facts)
	case feedMessage:
		return timelineMessageFacts(it, &facts)
	case assistantwire.FeedView:
		return timelineViewFacts(it, &facts)
	case assistantwire.MachineHandoffFeedKind:
		return timelineHandoffFacts(it, &facts)
	case feedNotice:
		return timelineNoticeFacts(it, &facts)
	default:
		facts.Unknown = true
		return timelinewire.TimelineEntryClassUnknown, facts
	}
}

// timelinePlanEvidence is the part of the root plan's JSON the projection needs. Decoding it here keeps the root
// adapter at one response call; unknown future fields do not make an otherwise known state safe.
type timelinePlanEvidence struct {
	State string `json:"state"`
	Tasks []struct {
		Skipped            bool   `json:"skipped"`
		PermissionDeferred bool   `json:"permission_deferred"`
		Error              string `json:"error"`
	} `json:"tasks"`
}

func timelineDecodePlans[P any](plans map[string]P) map[string]*timelinePlanEvidence {
	out := make(map[string]*timelinePlanEvidence, len(plans))
	for id, plan := range plans {
		raw, err := json.Marshal(plan)
		if err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			out[id] = nil
			continue
		}
		var evidence timelinePlanEvidence
		if json.Unmarshal(raw, &evidence) != nil {
			out[id] = nil
			continue
		}
		out[id] = &evidence
	}
	return out
}

func timelinePlanFacts(it assistantwire.FeedItem, plans map[string]*timelinePlanEvidence,
	planCards map[string]map[int]assistantwire.TaskCard,
	facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassActiveTaskCard
	plan, ok := plans[it.Ref]
	if !ok || plan == nil {
		facts.Unknown = true
		return class, *facts
	}
	switch plan.State {
	case "open":
		// Approval, permission and Start These Directly all wait for the owner. A plan whose state a future hub
		// renamed must not be assumed settled.
		facts.Pending = true
	case "dismissed", "started":
		expected := 0
		settled := true
		cards := planCards[it.Ref]
		for index, task := range plan.Tasks {
			if task.Skipped {
				continue
			}
			expected++
			card, present := cards[index]
			if !present {
				// Every non-skipped task needs current evidence. In particular a reused todo omitted from this plan's
				// cards cannot be declared settled merely because the plan was dismissed.
				facts.Unknown = true
				settled = false
				continue
			}
			if !timelineApplyTaskState(facts, card.State) {
				settled = false
			}
			if task.Error != "" {
				facts.FailureOrAlert = true
				settled = false
			}
		}
		if expected == 0 {
			facts.Unknown = true
			settled = false
		}
		if settled && !facts.Blocked() {
			class = timelinewire.TimelineEntryClassSettledDispatch
		}
	default:
		facts.Unknown = true
	}
	return class, *facts
}

func timelineTaskFacts(it assistantwire.FeedItem, byTodo map[string][]assistantwire.TaskCard,
	facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassActiveTaskCard
	var body struct {
		Reason string `json:"reason"`
	}
	if len(it.Body) > 0 && json.Unmarshal(it.Body, &body) != nil {
		facts.Unknown = true
	}
	if body.Reason == "handover" {
		// A carried-over task card has separate handoff provenance; terminal state alone cannot prove it belongs
		// in a background group.
		facts.Unknown = true
	}
	cards := byTodo[it.Ref]
	if it.Ref == "" || len(cards) == 0 {
		facts.Unknown = true
		return class, *facts
	}
	settled := true
	for _, c := range cards {
		if !timelineApplyTaskState(facts, c.State) {
			settled = false
		}
	}
	if settled && !facts.Blocked() {
		class = timelinewire.TimelineEntryClassSettledDispatch
	}
	return class, *facts
}

const (
	timelineStateUnknown = iota
	timelineStateSettled
	timelineStatePending
	timelineStateFailure
)

// timelineApplyTaskState maps the card/todo states the hub actually projects. Unknown and future states fail closed;
// in particular "not_started" is not proof that a dispatch settled.
func timelineClassifyTaskState(state string) int {
	switch strings.TrimSpace(state) {
	case "done", "accepted", "cancelled", "auto_done":
		return timelineStateSettled
	case "failed", "interrupted", "timed_out", "stopped", "usage_limit", "refused", "error",
		"pr_conflicts", "pr_changes_requested", "pr_checks_failed":
		return timelineStateFailure
	case "not_started", "working", "waiting", "needs_you", "owner_wait", "awaiting_review", "user_check",
		"unread", "followup", "starting", "queued", "seen_open", "parked", "tracking", "blocked",
		"pending", "pending_review", "timeout_closing", "rework", "pr_in_review", "pr_checks_pending",
		"pr_waiting_merge", "can_wait":
		return timelineStatePending
	default:
		return timelineStateUnknown
	}
}

func timelineApplyTaskState(facts *timelinewire.SafetyFacts, state string) bool {
	switch timelineClassifyTaskState(state) {
	case timelineStateSettled:
		return true
	case timelineStateFailure:
		facts.FailureOrAlert = true
	case timelineStatePending:
		facts.Pending = true
	default:
		facts.Unknown = true
	}
	return false
}

func timelineReceiptFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassTaskDoneNotice
	var body struct {
		State      string `json:"state"`
		Summary    string `json:"summary"`
		Resolution string `json:"resolution"`
		Review     *struct {
			State string `json:"state"`
		} `json:"review"`
		Batch *struct {
			Total   int `json:"total"`
			Pending int `json:"pending"`
			Tasks   []struct {
				Resolution string `json:"resolution"`
			} `json:"tasks"`
		} `json:"batch"`
		Criteria []struct {
			State string `json:"state"`
		} `json:"criteria"`
		CriteriaMore int `json:"criteria_more"`
		Reroute      any `json:"reroute"`
	}
	if len(it.Body) == 0 || json.Unmarshal(it.Body, &body) != nil {
		facts.Unknown = true
		return class, *facts
	}
	switch body.State {
	case "done":
		if assistantwire.CutOff(body.Summary) {
			facts.FailureOrAlert = true
		}
	case "failed", "interrupted":
		facts.FailureOrAlert = true
	case "":
		facts.Unknown = true
	default:
		facts.Unknown = true
	}
	if body.Resolution == "pending" {
		facts.Pending = true
	}
	if timelineJSONPresent(body.Reroute) {
		// A machine detour records a failed or unavailable launch even when the retry later produced a receipt.
		facts.FailureOrAlert = true
	}
	if body.CriteriaMore > 0 {
		facts.Incomplete = true
	}
	for _, criterion := range body.Criteria {
		switch criterion.State {
		case "met", "dropped":
		case "unchecked", "":
			facts.Pending = true
		case "not_met":
			facts.FailureOrAlert = true
		default:
			facts.Unknown = true
		}
	}
	if body.Review != nil {
		switch body.Review.State {
		case "checking", "awaiting":
			facts.Pending = true
		case "":
			facts.Unknown = true
		default:
			facts.Unknown = true
		}
	}
	if body.Batch != nil {
		if body.Batch.Pending > 0 {
			facts.Pending = true
		}
		if body.Batch.Total > 0 && len(body.Batch.Tasks) < body.Batch.Total {
			facts.Incomplete = true
		}
		for _, task := range body.Batch.Tasks {
			if task.Resolution == "" || task.Resolution == "pending" {
				facts.Pending = true
			}
		}
	}
	return class, *facts
}

func timelineAnsweredFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassAnsweredReceipt
	var body assistantwire.FeedAnsweredBody
	if len(it.Body) == 0 || json.Unmarshal(it.Body, &body) != nil {
		facts.Unknown = true
		return class, *facts
	}
	if body.By != "" && body.By != "assistant" {
		facts.Unknown = true
	}
	answer := strings.TrimSpace(body.Answer)
	if answer == "" {
		for _, item := range body.Items {
			if strings.TrimSpace(item.Answer) != "" {
				answer = item.Answer
				break
			}
		}
	}
	if strings.TrimSpace(body.Question) == "" && len(body.Items) == 0 || answer == "" {
		// A card with neither its question nor a recorded answer cannot prove the owner dealt with it.
		facts.Unconfirmed = true
	}
	return class, *facts
}

func timelineRoutedFacts(it assistantwire.FeedItem, byTodo map[string][]assistantwire.TaskCard,
	facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	var body struct {
		Text            string `json:"text"`
		From            string `json:"from"`
		Relay           string `json:"relay"`
		NewAgent        string `json:"new_agent"`
		NewAgentMachine string `json:"new_agent_machine"`
		InboxItem       string `json:"inbox_item"`
		ForwardStatus   string `json:"todo_forward_status"`
		Interrupted     bool   `json:"interrupted"`
		StillRunning    bool   `json:"still_running"`
		OwnerQuoted     bool   `json:"owner_quoted"`
		OwnerSubscribed bool   `json:"owner_subscribed"`
		OwnerReferenced bool   `json:"owner_referenced"`
	}
	if len(it.Body) == 0 || json.Unmarshal(it.Body, &body) != nil || bytes.Equal(bytes.TrimSpace(it.Body), []byte("null")) {
		facts.Unknown = true
		return timelinewire.TimelineEntryClassUnknown, *facts
	}
	if body.OwnerQuoted || body.OwnerSubscribed || body.OwnerReferenced {
		facts.OwnerContent = true
	}
	if timelineIsInboxForward(body.ForwardStatus, body.InboxItem, body.Text) {
		return timelineForwardFacts(body.ForwardStatus, body.Text, facts)
	}
	if body.From != "" && body.From != "assistant" {
		facts.Unknown = true
		return timelinewire.TimelineEntryClassUnknown, *facts
	}
	// Words without from=assistant are the owner's own or a relayed owner answer. A new_agent body is the hub's
	// dispatch to a run it just started, and is the one assistant-written routed shape that omits from.
	personaWrote := body.From == "assistant" || body.From == "" && (body.NewAgent != "" || body.NewAgentMachine != "")
	if !personaWrote || body.Relay == "answer" {
		facts.OwnerContent = true
		return timelinewire.TimelineEntryClassProtected, *facts
	}
	class := timelinewire.TimelineEntryClassSettledDispatch
	if strings.TrimSpace(body.Text) == "" && body.NewAgent == "" {
		facts.Incomplete = true
	}
	if body.Interrupted {
		facts.FailureOrAlert = true
	}
	if body.StillRunning {
		facts.Pending = true
	}
	cards := byTodo[it.Ref]
	if it.Ref == "" || len(cards) == 0 {
		facts.Unknown = true
		return class, *facts
	}
	settled := true
	for _, c := range cards {
		if !timelineApplyTaskState(facts, c.State) {
			settled = false
		}
	}
	if !settled || facts.Blocked() {
		class = timelinewire.TimelineEntryClassActiveTaskCard
	}
	return class, *facts
}

func timelineIsInboxForward(status, inboxItem, text string) bool {
	if strings.TrimSpace(status) != "" || inboxItem != "" {
		return true
	}
	return strings.HasPrefix(strings.TrimSpace(text), "Inbox auto-forward (")
}

func timelineForwardFacts(status, text string, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassInboxAutoForward
	status = strings.ToLower(strings.TrimSpace(status))
	if status == "" {
		// Older rows keep the status only in their fixed English audit sentence.
		const prefix = "inbox auto-forward ("
		lower := strings.ToLower(text)
		if rest, ok := strings.CutPrefix(lower, prefix); ok {
			if raw, _, found := strings.Cut(rest, ")"); found {
				status = strings.TrimSpace(raw)
			}
		}
	}
	switch status {
	case "forwarded", "queued", "resumed":
		// The hub confirmed the send, queued it to a working Agent or resumed the session.
	case "failed":
		facts.FailureOrAlert = true
	case "fallback", "uncertain":
		// A supervisor fallback and an ambiguous send are not confirmed delivery to the intended run.
		facts.Unconfirmed = true
	case "":
		facts.Unconfirmed = true
	default:
		facts.Unknown = true
	}
	return class, *facts
}

func timelineReportFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassDynamicViewReport
	var body assistantwire.FeedReportBody
	if len(it.Body) == 0 || json.Unmarshal(it.Body, &body) != nil {
		facts.Unknown = true
		return class, *facts
	}
	switch body.Kind {
	case "done":
		if strings.TrimSpace(body.Text) == "" {
			facts.Incomplete = true
		}
		if body.Steps > 0 && body.Step != body.Steps {
			facts.Incomplete = true
		}
	case "question", "blocked":
		facts.Pending = true
	case "progress":
		facts.Pending = true
	case "failed", "error":
		facts.FailureOrAlert = true
	case "":
		facts.Unknown = true
	default:
		facts.Unknown = true
	}
	return class, *facts
}

func timelineReviewFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassSettledApproval
	var body struct {
		Verdict string `json:"verdict"`
	}
	if len(it.Body) == 0 || json.Unmarshal(it.Body, &body) != nil {
		facts.Unknown = true
		return class, *facts
	}
	switch body.Verdict {
	case "accepted", "cancelled":
	case "needs_user", "rework", "parked", "pending_review", "timeout_closing":
		facts.Pending = true
	case "timed_out":
		facts.FailureOrAlert = true
	case "":
		facts.Unknown = true
	default:
		facts.Unknown = true
	}
	return class, *facts
}

func timelineTodayFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassTodayBriefing
	var body assistantwire.TodayBody
	if len(it.Body) == 0 || json.Unmarshal(it.Body, &body) != nil || strings.TrimSpace(body.Date) == "" {
		facts.Unknown = true
		return class, *facts
	}
	if it.Ref != "" && body.Date != it.Ref {
		facts.Incomplete = true
	}
	if len(body.Failed) > 0 || body.FailedTotal > 0 {
		facts.FailureOrAlert = true
	}
	if len(body.PendingReview) > 0 || len(body.Waiting) > 0 || body.Working > 0 || len(body.AtMe) > 0 || body.Unread > 0 {
		facts.Pending = true
	}
	return class, *facts
}

func timelineBriefFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassTodayBriefing
	var body ExtBriefBody
	if len(it.Body) == 0 || json.Unmarshal(it.Body, &body) != nil || body.Title == "" && body.At.IsZero() {
		facts.Unknown = true
		return class, *facts
	}
	if len(body.Failed) > 0 || body.FailedTotal > 0 {
		facts.FailureOrAlert = true
	}
	if len(body.Waiting) > 0 || len(body.Progress) > 0 || body.ProgressTotal > 0 ||
		len(body.Later) > 0 || body.LaterTotal > 0 || len(body.DeferredSupervision) > 0 || len(body.PRFollowups) > 0 {
		facts.Pending = true
	}
	for _, row := range body.Accept {
		if !row.Handled {
			facts.Pending = true
			break
		}
	}
	for _, d := range body.Directions {
		if d.Open > 0 || d.Active > 0 || d.Undispatched > 0 || len(d.Waits) > 0 {
			facts.Pending = true
		}
	}
	if body.WaitingUnknown || body.Confirmations.Unknown || body.NorthStar.Partial || strings.TrimSpace(body.Notice) != "" {
		facts.Incomplete = true
	}
	if body.NorthStar.Interruptions != nil && *body.NorthStar.Interruptions > 0 {
		facts.FailureOrAlert = true
	}
	return class, *facts
}

func timelineMessageFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassDraftSuggestion
	var body assistantwire.MessageCard
	if len(it.Body) == 0 || json.Unmarshal(it.Body, &body) != nil {
		facts.Unknown = true
		return class, *facts
	}
	if strings.TrimSpace(body.Draft) == "" && body.SentAt == nil && body.DismissedAt == nil && body.DismissalUpdatedAt == nil {
		facts.Unknown = true
	}
	if body.SentAt == nil && body.DismissedAt == nil {
		timelinePendingCardFacts(body.Card, facts)
	}
	return class, *facts
}

func timelineInboxSuggestionFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassDraftSuggestion
	var body struct {
		Kind    string `json:"kind"`
		Outcome string `json:"outcome"`
		Text    string `json:"text"`
		Title   string `json:"title"`
		Card    *struct {
			CardClass string `json:"card_class"`
		} `json:"card"`
	}
	if len(it.Body) == 0 || json.Unmarshal(it.Body, &body) != nil {
		facts.Unknown = true
		return class, *facts
	}
	if (body.Kind != "reply" && body.Kind != "conclusion") || (strings.TrimSpace(body.Text) == "" && strings.TrimSpace(body.Title) == "") {
		facts.Unknown = true
	}
	if body.Kind == "conclusion" && body.Outcome != "" && body.Outcome != "fyi" && body.Outcome != "done" {
		facts.Unknown = true
	}
	if body.Card != nil {
		timelinePendingCardClass(body.Card.CardClass, facts)
	}
	return class, *facts
}

func timelinePendingCardFacts(card *proto.PendingCard, facts *timelinewire.SafetyFacts) {
	if card != nil {
		timelinePendingCardClass(string(card.CardClass), facts)
	}
}

func timelinePendingCardClass(class string, facts *timelinewire.SafetyFacts) {
	switch class {
	case "", "tell":
	case "answer", "approve", "confirm_send":
		facts.Pending = true
	default:
		facts.Unknown = true
	}
}

func timelineNoticeFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassTaskDoneNotice
	var body struct {
		Text    string `json:"text"`
		State   string `json:"state"`
		IsError bool   `json:"is_error"`
	}
	if len(it.Body) > 0 && json.Unmarshal(it.Body, &body) != nil {
		facts.Unknown = true
		return class, *facts
	}
	if body.IsError {
		facts.FailureOrAlert = true
	}
	switch body.State {
	case "done":
	case "needs", "pending", "waiting", "running", "working":
		facts.Pending = true
	case "failed", "error", "interrupted", "refused":
		facts.FailureOrAlert = true
	case "":
		// The ordinary notice body is free text. Without explicit state there is no proof that it is a completion
		// rather than an alert, an owner result or an incomplete provider digest.
		facts.Unknown = true
	default:
		facts.Unknown = true
	}
	return class, *facts
}

func timelineHandoffFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassDeviceHandoff
	var job assistantwire.MachineHandoffJob
	if len(it.Body) == 0 || json.Unmarshal(it.Body, &job) != nil {
		facts.Unknown = true
		return class, *facts
	}
	for _, item := range job.Items {
		switch item.State {
		case assistantwire.MachineHandoffItemStateMoved:
		case assistantwire.MachineHandoffItemStateQueued, assistantwire.MachineHandoffItemStateWaitingForSource,
			assistantwire.MachineHandoffItemStateMoving:
			facts.Pending = true
		case assistantwire.MachineHandoffItemStateFailed:
			facts.FailureOrAlert = true
		case assistantwire.MachineHandoffItemStateUnconfirmed:
			facts.Unconfirmed = true
		default:
			facts.Unknown = true
		}
	}
	if job.Failed > 0 {
		facts.FailureOrAlert = true
	}
	if job.Unconfirmed > 0 {
		facts.Unconfirmed = true
	}
	switch job.State {
	case assistantwire.MachineHandoffStatePending:
		facts.Pending = true
	case assistantwire.MachineHandoffStateFinished:
		if job.Total <= 0 || len(job.Items) != job.Total || job.Moved != job.Total || job.Failed != 0 || job.Unconfirmed != 0 {
			if !facts.Blocked() {
				// A finished job whose item list or counts disagree is incomplete evidence, not a pending transfer.
				facts.Incomplete = true
			}
		}
	case "":
		facts.Unknown = true
	default:
		facts.Unknown = true
	}
	return class, *facts
}

// timelineViewFacts accepts only a complete view snapshot whose components offer no pending action and carry no
// error. It scans the stored component JSON rather than guessing from the view's age or title.
func timelineViewFacts(it assistantwire.FeedItem, facts *timelinewire.SafetyFacts) (timelinewire.TimelineEntryClass, timelinewire.SafetyFacts) {
	class := timelinewire.TimelineEntryClassDynamicViewReport
	if it.Ref == "" || len(it.Body) == 0 {
		facts.Unknown = true
		return class, *facts
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(it.Body, &envelope) != nil {
		facts.Unknown = true
		return class, *facts
	}
	raw, ok := envelope["view"]
	if !ok || len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		facts.Unknown = true
		return class, *facts
	}
	var view any
	if json.Unmarshal(raw, &view) != nil {
		facts.Unknown = true
		return class, *facts
	}
	timelineScanView(view, facts)
	return class, *facts
}

func timelineScanView(value any, facts *timelinewire.SafetyFacts) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			switch key {
			case "error":
				if timelineJSONPresent(child) {
					facts.FailureOrAlert = true
				}
			case "failed":
				if failed, ok := child.(bool); ok && failed {
					facts.FailureOrAlert = true
				}
			case "status":
				if status, ok := child.(string); ok {
					switch strings.ToLower(status) {
					case "failed", "error", "unhealthy":
						facts.FailureOrAlert = true
					case "pending", "queued", "running", "working", "waiting":
						facts.Pending = true
					}
				}
			case "actions", "buttons":
				if list, ok := child.([]any); ok && len(list) > 0 {
					facts.Pending = true
				}
			case "action", "control", "submit", "draft", "composer", "comment_thread", "reply", "expand", "load":
				if timelineJSONPresent(child) {
					facts.Pending = true
				}
			case "type":
				if kind, ok := child.(string); ok {
					switch kind {
					case "button", "field", "segmented", "composer", "comment_thread":
						facts.Pending = true
					}
				}
			}
			timelineScanView(child, facts)
		}
	case []any:
		for _, child := range v {
			timelineScanView(child, facts)
		}
	}
}

func timelineJSONPresent(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	case map[string]any:
		return len(v) > 0
	case []any:
		return len(v) > 0
	default:
		return true
	}
}

// timelineOwnerSourceFacts reads optional provenance flags when a feed body carries them. Most feed kinds have no
// source object; absence says nothing, and the kind-specific evidence still has to prove safety.
func timelineOwnerSourceFacts(raw []byte) timelinewire.SafetyFacts {
	var facts timelinewire.SafetyFacts
	if len(raw) == 0 {
		return facts
	}
	var value any
	if json.Unmarshal(raw, &value) == nil {
		timelineScanOwnerProvenance(value, &facts)
	}
	return facts
}

func timelineScanOwnerProvenance(value any, facts *timelinewire.SafetyFacts) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			switch key {
			case "owner_quoted", "owner_subscribed", "owner_referenced":
				if marked, ok := child.(bool); ok && marked {
					facts.OwnerContent = true
				}
			case "owner_reference":
				if timelineJSONPresent(child) {
					facts.OwnerContent = true
				}
			}
			timelineScanOwnerProvenance(child, facts)
		}
	case []any:
		for _, child := range v {
			timelineScanOwnerProvenance(child, facts)
		}
	}
}
