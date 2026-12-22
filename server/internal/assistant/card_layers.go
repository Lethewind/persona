package assistant

import (
	"cmp"
	"context"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"strings"
	"sync"
	"time"
)

// The card ledger records the decision rights behind each card or push. The owner decides only six
const (
	cardCatNone         = 0 // none of the six: every such push is a bug
	cardCatDirection    = 1
	cardCatOwnerKnows   = 2
	cardCatOutward      = 3
	cardCatMoney        = 4
	cardCatIrreversible = 5
	cardCatInPerson     = 6
	cardCatSubscribed   = 7 // owner-subscribed alerts and reminders: neither a decision nor a platform defect
	cardCatCount        = 8
)

// The sources: one constant per code point that pushes to the owner. Each has its kind in cardCategories, and the
const (
	cardSecretForm         = "secret_form"        // the manager's own secret or form card (secret_run, secret_store, secret_handoff)
	cardAgentSecretForm    = "agent_secret_form"  // an Agent's card asking for a password, fields or an MCP form (elicitation)
	cardConfirmOutbound    = "confirm_outbound"   // health.go confirmOutbound: a conversation hands sensitive words to another Agent
	cardOutboundWrite      = "outbound_write"     // a connector's write the gate left to the owner (mail_send, a chat message, a comment)
	cardLeaderNeedsUser    = "leader_needs_user"  // a task waited on the owner (needs_user); before decision rights it was pushed straight to them, kept for the history it counts
	cardDecision           = "decision"           // todo_ask.go pushDecision: legacy/fallback decision source kept for historical rows
	cardTodoRemind         = "todo_remind"        // todo_plan.go: a reminder the owner set
	cardHealthWater        = "health_water"       // health_water.go: the water reminders the owner switched on
	cardPageAlert          = "page_alert"         // views/pages_alert.go: a watch page's alert rule newly tripped
	cardExternalWatch      = "external_watch"     // inbox_external_watch.go: a deterministic external watch rule matched
	cardMinutesReady       = "minutes_ready"      // kb_minutes.go: a recording's minutes
	cardWeeklyReview       = "weekly_review"      // a saved weekly review notification
	cardDayRecap           = "day_recap"          // kb_day.go: the day's recap
	cardBriefFallback      = "brief_fallback"     // briefing_fallback.go: the briefing itself, when its run failed
	cardNodeUpdateFailed   = "node_update_failed" // main.go, nodeupdate.FailedNotice: an automatic update failed (#24921)
	cardAgentDone          = "agent_done"         // fleet_push.go: a turn finished (the devices' "done" pushes setting)
	cardAskEscalated       = "ask_escalated"      // ask_route.go: legacy/fallback ask_escalate source kept for historical rows and untagged escalations
	cardPlanWaiting        = "plan_waiting"       // tasks_plan.go: a plan waits for Start
	cardPlanMoney          = "plan_money"         // tasks_plan.go: a plan waits for Start: a task spends money
	cardPlanOutward        = "plan_outward"       // tasks_plan.go: a plan waits for Start: a task speaks outward as the owner
	cardPlanIrreversible   = "plan_irreversible"  // tasks_plan.go: a plan waits for Start: an irreversible step not agreed
	cardAgentPlan          = "agent_plan"         // an Agent's plan approval card
	cardTaskFailed         = "task_failed"        // supervise_events.go notifyTaskFailed
	cardAgentPermission    = "agent_permission"   // an Agent's tool approval
	cardAgentQuestion      = "agent_question"     // an Agent's question or screen dialog
	cardAgentReply         = "agent_reply"        // agents_reply.go: an Agent still waits for an answer
	cardRelayRefusal       = "relay_refusal"      // relay_refusal.go
	cardAskHeld            = "ask_held"           // ask_route.go quietRemind
	cardAskUser            = "ask_user"           // a conversation's ask_user question
	cardManagerQuestion    = "manager_question"   // another question card of the manager's own tools
	cardToolPermission     = "tool_permission"    // an approval card of the manager's own tools (ask)
	cardTier1Fallback      = "tier1_fallback_tainted"
	cardSettingsChange     = "settings_change"                   // persona_settings (settings_tool.go, extmgr self_settings.go)
	cardRepositoryAdd      = "repository_add"                    // repository_add_tool.go
	cardSubscriptionSave   = "subscription_save"                 // extmgr subscription_tools.go
	cardDeviceControl      = "device_control"                    // extmgr: iPhone, computer or browser control asked on the phone
	cardExtensionApproval  = "extension_approval"                // extmgr: any other approval of an extension in this process
	cardParkWatchApproval  = "park_watch_approval"               // park_watch_route.go: a watch command a task's internal reviewer checks first
	cardNotifyUser         = "notify_user"                       // tools.go: notify_user
	cardNotifyScheduled    = "notify_scheduled"                  // tools.go: notify_user from an owner-subscribed scheduled or watch task
	cardNotifyOwnerAsked   = "notify_owner_asked"                // tools.go: notify_user verified by a one-time owner_quote in the conversation
	cardUrgentCall         = "urgent_call"                       // urgentcall/urgent_call_tool.go
	cardDecisionDeadline   = "decision_deadline"                 // decision_deadline.go: an ask_user decision past its deadline
	cardScheduleFailed     = "schedule_failed"                   // schedule.go: a scheduled run failed
	cardScheduleSkipped    = "schedule_skipped"                  // schedule.go tellWaitingSkip
	cardScheduleStreak     = "schedule_streak"                   // schedule_streak.go
	cardScheduleRecovered  = "schedule_recovered"                // schedule_failure_notices.go
	cardScheduleLimitRetry = "schedule_limit_retry"              // schedule_limit_retry.go
	cardStaleTodoOwner     = "stale_todo_owner"                  // stale_todo_owner.go: the configurable stale-to-do owner escalation (#25944)
	cardOwnerAccepted      = "owner_accepted"                    // supervise_review.go pushOwnerAccepted: work the owner asked for is accepted (#27015)
	cardMemoryMerge        = "memory_merge"                      // memorymerge_wire.go TellMerged (memorymerge/memory_merge.go)
	cardCaptureSorted      = "capture_sorted"                    // capture_sort.go
	cardKBHistory          = "kb_history"                        // kbhistory_service.go
	cardKBOutage           = "kb_outage"                         // knowledge_wire.go: a prolonged knowledge base outage
	cardSpendingCap        = platform.CardSourceSpendingCap      // models/spending_cap.go: global spending-cap threshold crossed (#32095)
	cardTerminalCooldown   = platform.CardSourceTerminalCooldown // models/terminal_cooldown_notify.go: opt-in terminal model cooldown alert (#32524)
	cardExternalReceipt    = "external_receipt"                  // notifylog_wire.go: deterministic receipt for an owner-resolved outward-write approval
	cardLarkUndelivered    = "lark_undelivered"                  // lark_chat.go: an inbound Lark message could not be delivered
	cardUntagged           = "untagged"                          // a push no source was named for
	// Per-why_owner decision and ask_escalate sources.
	cardDecisionDirection        = "decision_direction"         // todo_ask.go pushDecision: why_owner priority or acceptance
	cardDecisionOwnerKnows       = "decision_owner_knows"       // todo_ask.go pushDecision: why_owner only_owner_knows
	cardDecisionOutward          = "decision_outward"           // todo_ask.go pushDecision: why_owner visible_to_others
	cardDecisionIrreversible     = "decision_irreversible"      // todo_ask.go pushDecision: why_owner irreversible
	cardAskEscalatedDirection    = "ask_escalated_direction"    // ask_route.go: ask_escalate with why_owner priority or acceptance
	cardAskEscalatedOwnerKnows   = "ask_escalated_owner_knows"  // ask_route.go: ask_escalate with why_owner only_owner_knows
	cardAskEscalatedOutward      = "ask_escalated_outward"      // ask_route.go: ask_escalate with why_owner visible_to_others
	cardAskEscalatedIrreversible = "ask_escalated_irreversible" // ask_route.go: ask_escalate with why_owner irreversible
	// Producer-stamped decision-class sources (untagged legacy sources above stay category 0).
	cardHealthTellFailed     = "health_tell_failed"    // healthtell_wire.go: isolated Health track unconfirmed failure; owner must inspect in person
	cardSettingsDirection    = "settings_direction"    // persona_settings: goals, direction, delivery bar or autonomy rules
	cardSettingsOwnerKnows   = "settings_owner_knows"  // persona_settings: personal facts, triage rules, notification or privacy preferences
	cardSettingsOutward      = "settings_outward"      // persona_settings: outward identity or reply-relay settings
	cardSettingsMoney        = "settings_money"        // persona_settings: launcher, model or subscription tier selection
	cardSettingsIrreversible = "settings_irreversible" // persona_settings: data retention, module disable or mail account removal
	cardSettingsInPerson     = "settings_in_person"    // persona_settings: password or secret form typed by the owner on the phone
	cardOwnerDirection       = "owner_direction"       // trusted server-produced owner decision card: goals and direction
	cardOwnerKnows           = "owner_knows"           // trusted server-produced owner decision card: only the owner knows
	cardOwnerMoney           = "owner_money"           // trusted server-produced owner decision card: money
	cardOwnerIrreversible    = "owner_irreversible"    // trusted server-produced owner decision card: irreversible, never said
	cardOwnerInPerson        = "owner_in_person"       // trusted server-produced owner decision card: only the owner in person
	cardOwnerTurnQuestion    = "owner_turn_question"   // an Agent's question in a turn the owner started, with no task supervising the session
	cardAgentCardsToOwner    = "agent_cards_to_owner"  // ask_owner.go: owner switched on "Agents' cards come straight to me" (#20354)
)

// cardCategories is the pure source-to-bucket table in cardpolicy (kinds 1-6 owner decisions, 7 alerts/reminders, 0 none);
var cardCategories = cardpolicy.CategoryTable

// cardCategoryOf is source's kind, 0 for none of the six or a source the table does not know.
func cardCategoryOf(source string) int { return cardCategories[source] }

// cardGateClass derives the default decision-rights gate class from a server-assigned card source
func cardGateClass(source string, n Notification) assistantwire.PushGateClass {
	tool := ""
	if n.Interaction != nil {
		tool = n.Interaction.ToolName
	}
	return cardpolicy.GateClass(source, cardCategoryOf(source), n.GateClass, n.GateClass.Valid(), n.Kind, n.Level, tool)
}
func cardPushLevel(ix proto.Interaction) string {
	return cardPushLevelForSource(inputCardSourceWithWhy(ix, false, ""), ix)
}
func cardPushLevelForSource(source string, ix proto.Interaction) string {
	return cardpolicy.PushLevelForSource(source, cardCategoryOf(source), ix)
}
func decisionCardSource(whyOwner string) string  { return cardpolicy.DecisionCardSource(whyOwner) }
func escalatedCardSource(whyOwner string) string { return cardpolicy.EscalatedCardSource(whyOwner) }

// withCard is ctx for a push (push, pushResult) or a card (ask) made at source, shared via platform.
func withCard(ctx context.Context, source string) context.Context {
	return platform.WithCardSource(ctx, source)
}

// cardSourceOf is the source withCard put on ctx, "" for none.
func cardSourceOf(ctx context.Context) string { return platform.CardSource(ctx) }
func settingsDecisionCardSource(class proto.DecisionClass) string {
	return cardpolicy.SettingsDecisionCardSource(class)
}
func decisionClassCardSource(class proto.DecisionClass) string {
	return cardpolicy.DecisionClassCardSource(class)
}

// ownCardSource is the source of a card the manager asks itself (ask) when its caller named none.
func ownCardSource(ix proto.Interaction) string {
	if ix.ToolName == "persona_settings" {
		return hubCardSource(ix)
	}
	switch {
	case secretOrForm(ix):
		return cardSecretForm
	case ix.ToolName == "ask_user":
		if src := questionOwnerSource(ix); src != "" {
			return src
		}
		if src := decisionClassCardSource(ix.DecisionClass); src != "" {
			return src
		}
		return cardAskUser
	case hubCardSource(ix) != "":
		return hubCardSource(ix)
	case ix.Kind == proto.IxPermission:
		return cardToolPermission
	}
	return cardManagerQuestion
}

// secretOrForm: ix asks for a password, for fields or is an MCP server's form (projection cardKind's secret and form).
func secretOrForm(ix proto.Interaction) bool {
	return ix.Secret || len(ix.Fields) > 0 || ix.Kind == proto.IxElicitation
}

// outboundVerbs are the write verbs (connector.WriteVerb) of a connector's tool that put words out under the owner's
var outboundVerbs = ownercard.OutboundVerbs

// hubCardSource is the source of a permission card one of the manager's own tools or extensions made outside ask
func hubCardSource(ix proto.Interaction) string {
	if ix.ToolName == "persona_settings" {
		if cardpolicy.TaintedFallback(ix.ToolInput) {
			return cardTier1Fallback
		}
		return cmp.Or(settingsDecisionCardSource(ix.DecisionClass), cardSettingsChange)
	}
	if !secretOrForm(ix) {
		if src := decisionClassCardSource(ix.DecisionClass); src != "" {
			return src
		}
	}
	switch ix.ToolName {
	case "park_watch":
		return cardParkWatchApproval
	case "repository_add":
		return cardRepositoryAdd
	case "subscription_save":
		return cardSubscriptionSave
	}
	if ix.Kind != proto.IxPermission {
		return ""
	}
	if devicecontrol.IsTool(ix.ToolName) && !ix.OutwardWrite && !secretOrForm(ix) {
		return cardDeviceControl
	}
	if ix.SessionTitle != "Persona" {
		return ""
	}
	if ix.OutwardWrite || slices.Contains(outboundVerbs, connector.WriteVerb(ix.ToolName)) {
		return cardOutboundWrite
	}
	return cardExtensionApproval
}

// inputCardSource is the source of card ix's push (notifyInteractionAt): the manager's own card by what ask was told
func (s *Service) inputCardSource(ix proto.Interaction, escalated bool) string {
	return s.inputCardSourceWithWhy(ix, escalated, "")
}

// inputCardSourceWithWhy is inputCardSource with an escalation's why_owner when known. It first checks the ask cache
func (s *Service) inputCardSourceWithWhy(ix proto.Interaction, escalated bool, whyOwner string) string {
	if v, ok := s.cardAsks.Load(ix.ID); ok {
		return v.(string)
	}
	return inputCardSourceWithWhy(ix, escalated, whyOwner)
}

// inputCardSourceWithWhy derives the source without Service-owned ask state. It remains the single classification path
func inputCardSourceWithWhy(ix proto.Interaction, escalated bool, whyOwner string) string {
	if ix.ToolName == "ask_user" { // ask_user with wait false (ask_later.go) does not go through ask
		if src := questionOwnerSource(ix); src != "" {
			return src
		}
		if src := decisionClassCardSource(ix.DecisionClass); src != "" {
			return src
		}
		return cardAskUser
	}
	if src := hubCardSource(ix); src != "" { // before the form check: persona_settings may carry fields
		return src
	}
	switch {
	case secretOrForm(ix):
		return cardAgentSecretForm
	case ownerAuthLinkQuestion(ix):
		return cardOwnerInPerson
	case ix.Kind == proto.IxPermission && ix.OutwardWrite:
		return cardOutboundWrite
	case escalated:
		return escalatedCardSource(whyOwner)
	case ix.Kind == proto.IxPermission:
		return cardAgentPermission
	case ix.Kind == proto.IxPlan:
		return cardAgentPlan
	}
	return cardAgentQuestion
}

// cardLedgerKey keeps the counts (Store.Setting), cardLedgerDays days of them; cardLedgerToldKey the last day told to
const (
	cardLedgerKey     = "assistant.card_ledger"
	cardLedgerToldKey = "assistant.card_ledger_told"
	cardLedgerDays    = 8
)

// cardCount is one source's push/held count for one owner in a day; the pure tally/report live in cardpolicy.
type cardCount = cardpolicy.LedgerCount

// cardLedger is the counts by the owner's local day (2006-01-02). Without a database they are kept in memory only and
type cardLedger struct {
	mu     sync.Mutex
	loaded bool
	days   map[string][]cardCount
	told   string // the last day told to the main conversation (reportCardLedger)
}

// noteCard records push n going to the owner: its source (source, else the one on ctx, else untagged), the kind the
func (s *Service) noteCard(ctx context.Context, source string, n Notification) {
	s.noteCardOwner(ctx, source, n.SessionID)
}

// noteCardResult records the outcome of a successful NotifyRequest (err == nil): pushed to the owner's phone when
func (s *Service) noteCardResult(ctx context.Context, source string, n Notification, res NotifyResult) {
	s.noteCardOwnerResult(ctx, source, n.SessionID, res)
}

// noteCardOwnerResult is noteCardResult with an explicit owner.
func (s *Service) noteCardOwnerResult(ctx context.Context, source, owner string, res NotifyResult) {
	if res.Held {
		s.noteCardHeld(ctx, source, owner, res.Reason)
		return
	}
	s.noteCardOwner(ctx, source, owner)
}

// supervisingOwner is the owner of an Agent's push n (deliverCard): the conversation supervising the task of the
func (s *Service) supervisingOwner(ctx context.Context, n Notification) string {
	if n.DeviceID != "" && n.SessionID != "" {
		if t, ok := s.todoOfSession(ctx, n.DeviceID, n.SessionID); ok && t.Supervision != nil && t.Supervision.Supervisor != "" {
			return t.Supervision.Supervisor
		}
	}
	return n.SessionID
}

// noteCardOwner is noteCard with the owner given.
func (s *Service) noteCardOwner(ctx context.Context, source, owner string) {
	source = cmp.Or(source, cardSourceOf(ctx), cardUntagged)
	cat := cardCategoryOf(source)
	if s.logf != nil {
		s.logf("assistant: card to the owner: kind %d, source %s, owner %q", cat, source, owner)
	}
	s.countCard(ctx, time.Now().In(s.location(ctx)), cardCount{Source: source, Category: cat, Owner: owner, N: 1})
}

// noteCardHeld records a push held by hub push grading (not pushed to the owner's phone).
func (s *Service) noteCardHeld(ctx context.Context, source, owner, reason string) {
	source = cmp.Or(source, cardSourceOf(ctx), cardUntagged)
	cat := cardCategoryOf(source)
	if s.logf != nil {
		s.logf("assistant: card held by push grading: kind %d, source %s, owner %q, reason %q", cat, source, owner, reason)
	}
	s.countCard(ctx, time.Now().In(s.location(ctx)), cardCount{Source: source, Category: cat, Owner: owner, Held: 1})
}

// countCard adds c to the day of at, drops the days past cardLedgerDays and saves.
func (s *Service) countCard(ctx context.Context, at time.Time, c cardCount) {
	b := &s.cards
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.cardsLoadedLocked(ctx) {
		return
	}
	day := at.Format(time.DateOnly)
	rows := b.days[day]
	if i := slices.IndexFunc(rows, func(r cardCount) bool { return r.Source == c.Source && r.Owner == c.Owner }); i >= 0 {
		rows[i].N += c.N
		rows[i].Held += c.Held
		rows[i].Category = c.Category // the table may have changed since
	} else {
		rows = append(rows, c)
	}
	b.days[day] = rows
	oldest := at.AddDate(0, 0, -cardLedgerDays).Format(time.DateOnly)
	for d := range b.days {
		if d < oldest {
			delete(b.days, d)
		}
	}
	if st := s.cardStore(); st != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := st.PutSetting(ctx, cardLedgerKey, b.days); err != nil && s.logf != nil {
			s.logf("assistant: save the card ledger: %v", err)
		}
	}
}

// cardsLoadedLocked reads the counts once; b.mu is held. False while they cannot be read (nothing is saved over them).
func (s *Service) cardsLoadedLocked(ctx context.Context) bool {
	b := &s.cards
	if b.loaded {
		return true
	}
	m := map[string][]cardCount{}
	var told string
	if st := s.cardStore(); st != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := st.Setting(ctx, cardLedgerKey, &m); err != nil {
			if s.logf != nil {
				s.logf("assistant: load the card ledger: %v", err)
			}
			return false
		}
		if _, err := st.Setting(ctx, cardLedgerToldKey, &told); err != nil {
			if s.logf != nil {
				s.logf("assistant: load the card ledger's last report: %v", err)
			}
			return false
		}
	}
	if m == nil {
		m = map[string][]cardCount{}
	}
	b.days, b.told, b.loaded = m, told, true
	return true
}

// cardStore is the database the counts are kept in, nil for none.
func (s *Service) cardStore() Store {
	return s.store()
}

// cardsOn is a copy of the counts of day (2006-01-02).
func (s *Service) cardsOn(ctx context.Context, day string) []cardCount {
	rows, _ := s.cardsOnChecked(ctx, day)
	return rows
}

// cardsOnChecked is cardsOn paired with whether the card ledger store loaded cleanly.
func (s *Service) cardsOnChecked(ctx context.Context, day string) ([]cardCount, bool) {
	b := &s.cards
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.cardsLoadedLocked(ctx) {
		return nil, false
	}
	return slices.Clone(b.days[day]), true
}

// cardTally is one day's count; the pure aggregation lives in cardpolicy.
type cardTally = cardpolicy.LedgerTally

// tallyCards counts rows by the source's current kind table.
func tallyCards(rows []cardCount) cardTally {
	return cardpolicy.TallyLedger(rows, cardCategoryOf)
}

// cardLedgerReport is the main conversation's message on day's pushes to the owner; "" when none was pushed or held.
func cardLedgerReport(day string, rows []cardCount) string {
	return cardpolicy.FormatLedgerReport(day, rows, cardCategoryOf)
}

// cardLedgerFrom is where the report comes from (relayMsg.From and Tool), cardLedgerTitle its label above the main
const (
	cardLedgerFrom  = "card_ledger"
	cardLedgerTitle = "Card ledger"
)

// reportCardLedger tells the main conversation, once a day from the morning briefing's time in the owner's zone, the
func (s *Service) reportCardLedger(ctx context.Context, now time.Time) {
	loc := s.location(ctx)
	local := now.In(loc)
	hh, mm := s.briefingClock(ctx)
	if local.Hour()*60+local.Minute() < hh*60+mm {
		return
	}
	day := local.AddDate(0, 0, -1).Format(time.DateOnly)
	main := s.settings(ctx).Main
	b := &s.cards
	b.mu.Lock()
	if !s.cardsLoadedLocked(ctx) || b.told >= day {
		b.mu.Unlock()
		return
	}
	rows := slices.Clone(b.days[day])
	b.mu.Unlock()
	text := cardLedgerReport(day, rows)
	if u := unattendedReport(s.unattendedBySupervisor(ctx, s.unattendedHandedOut())); u != "" {
		text = strings.TrimSpace(text + "\n\n" + u)
	}
	if sc := s.selfCheckReportText(ctx, now); sc != "" {
		text = strings.TrimSpace(text + "\n\n" + sc)
	}
	if text != "" {
		if main == "" {
			return // nobody to tell yet: tried again on the next tick
		}
		if _, ok := s.keepRelayLater(main, relayMsg{From: cardLedgerFrom, FromTitle: cardLedgerTitle, Tool: cardLedgerFrom, Text: text, At: now.UTC(), Internal: true}); !ok {
			return // the relay state could not be saved: tried again on the next tick
		}
		s.publish(ctx) // shown waiting above the main conversation's composer
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.told = day
	if st := s.cardStore(); st != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := st.PutSetting(ctx, cardLedgerToldKey, day); err != nil && s.logf != nil {
			s.logf("assistant: save the card ledger's last report: %v", err)
		}
	}
}
