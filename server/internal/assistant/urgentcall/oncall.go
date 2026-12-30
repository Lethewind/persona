package urgentcall

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// maxOncallCardAge limits how old an oncall card may be and still escalate to a phone call (S2).
	// Older or undated cards push only, never ring.
	maxOncallCardAge = 15 * time.Minute
	// oncallCalledRetention keeps called item keys for 7 days to prevent replay calls across day boundaries (S2).
	oncallCalledRetention  = 7 * 24 * time.Hour
	maxCalledKeys          = 256
	maxOncallCandidates    = 16
	maxEscalationAttempts  = 3
	escalationRetryBackoff = 30 * time.Second
	maxObserveRetries      = 3
	maxObserveRetryQueue   = 64
	observeRetryBackoff    = 30 * time.Second
)

// reasonObservedMeanwhile is the log reason of a retry, or its fallback push, that another observation of the same card
// overtook while it ran (observeInFlight).
const reasonObservedMeanwhile = "observed_meanwhile"

// pendingObserveRetry holds an oncall inbox item whose initial observation failed on a transient
// settings or runtime read so it is retried with backoff instead of being silently dropped (MF-2).
type pendingObserveRetry struct {
	input    assistantwire.UrgentCallOncallInput
	nextAt   time.Time
	attempts int
}

// pendingOncallEscalation holds an oncall alert that was pushed first and will escalate to a call
// at EscalateAt unless handled before then or suppressed by presence/quiet/cap gates.
type pendingOncallEscalation struct {
	Key          string                       `json:"key"`
	SenderApp    string                       `json:"sender_app,omitempty"`
	Chat         string                       `json:"chat_id,omitempty"`
	ChatName     string                       `json:"chat"`
	TicketRef    string                       `json:"ticket_ref,omitempty"`
	Title        string                       `json:"title"`
	Summary      string                       `json:"summary"`
	Severity     connectorwire.OncallSeverity `json:"severity"`
	Assigned     bool                         `json:"assigned"`
	Mentioned    bool                         `json:"mentioned"`
	SentAt       time.Time                    `json:"sent_at,omitzero"`
	Machine      wireids.MachineID            `json:"machine,omitempty"`
	Conversation wireids.ConversationID       `json:"conversation,omitempty"`
	PushedAt     time.Time                    `json:"pushed_at"`
	EscalateAt   time.Time                    `json:"escalate_at"`
	Attempts     int                          `json:"attempts,omitempty"`
}

// PresenceOf builds UrgentCallPresence from desktop activity, calendar, active recording, inbox read state and item state.
func PresenceOf(desktop bool, cal *prompts.SnapshotCalendar, activeRec, handled, inboxReady bool, now time.Time) assistantwire.UrgentCallPresence {
	return assistantwire.UrgentCallPresence{
		DesktopActive: desktop,
		InMeeting:     activeRec || ActiveMeeting(cal, now),
		ItemHandled:   handled,
		InboxReady:    inboxReady,
	}
}

// ActiveMeeting reports whether cal contains a non-all-day calendar event in progress at now.
func ActiveMeeting(cal *prompts.SnapshotCalendar, now time.Time) bool {
	if cal == nil {
		return false
	}
	for _, e := range cal.Events {
		if e.Start.IsZero() || e.End.IsZero() {
			continue
		}
		// Exclude all-day events (>= 23h) so an all-day calendar block does not silence calls all day (S3).
		if e.End.Sub(e.Start) >= 23*time.Hour {
			continue
		}
		if !now.Before(e.Start) && now.Before(e.End) {
			return true
		}
	}
	return false
}

// NewOncallInput constructs an UrgentCallOncallInput from an inbox item's structured oncall fields.
func NewOncallInput(key, source, title, summary, preview string, oc *connectorwire.OncallSignal, assigned, mentioned, handled, trusted bool) assistantwire.UrgentCallOncallInput {
	if summary == "" {
		summary = preview
	}
	return assistantwire.UrgentCallOncallInput{
		ItemKey: key, Source: source, Title: title, Summary: summary, Trusted: trusted,
		SenderApp: oc.SenderApp, SenderName: oc.SenderName, Chat: oc.Chat, ChatName: oc.ChatName, TicketRef: oc.TicketRef,
		Severity: oc.Severity, Assigned: oc.Assigned || assigned, Mentioned: oc.Mentioned || mentioned, Handled: handled,
		SentAt: oc.SentAt,
	}
}

func severityAllowed(sev, minSev connectorwire.OncallSeverity) bool {
	if !sev.Known() {
		return false
	}
	if minSev == connectorwire.OncallSeverityP0 {
		return sev == connectorwire.OncallSeverityP0
	}
	return sev == connectorwire.OncallSeverityP0 || sev == connectorwire.OncallSeverityP1
}

func trustedSourceAllowed(trig assistantwire.UrgentCallTriggerConfig, senderApp, chat string) (bool, string) {
	if len(trig.TrustedSenders) == 0 {
		return false, SkipNoTrustedSource
	}
	senderApp = strings.TrimSpace(senderApp)
	if senderApp == "" || !slices.Contains(trig.TrustedSenders, senderApp) {
		return false, SkipUntrustedSource
	}
	if len(trig.TrustedChats) > 0 {
		chat = strings.TrimSpace(chat)
		if chat == "" || !slices.Contains(trig.TrustedChats, chat) {
			return false, SkipUntrustedSource
		}
	}
	return true, ""
}

// EvaluateOncall checks every hard gate for escalating a Feishu oncall notice to a phone call.
// It is pure and deterministic so unit tests can exercise every branch directly.
func EvaluateOncall(
	set CallSettings,
	in assistantwire.UrgentCallOncallInput,
	presence assistantwire.UrgentCallPresence,
	recentCalls []db.UrgentCall,
	now time.Time,
	loc *time.Location,
) (bool, string) {
	if !set.Enabled {
		return false, SkipOff
	}
	trig := set.OncallTrigger()
	if !trig.Enabled {
		return false, SkipTriggerOff
	}
	if in.Handled || presence.ItemHandled {
		return false, SkipAlreadyHandled
	}
	if !in.Trusted {
		return false, SkipNoRule
	}
	if ok, reason := trustedSourceAllowed(trig, in.SenderApp, in.Chat); !ok {
		return false, reason
	}
	if in.SentAt.IsZero() || now.Sub(in.SentAt) > maxOncallCardAge {
		return false, SkipStale
	}
	if !severityAllowed(in.Severity, trig.MinSeverity) {
		return false, SkipSeverityFiltered
	}
	if !in.Assigned && !in.Mentioned {
		return false, SkipNotAddressed
	}
	if presence.DesktopActive {
		return false, SkipAtComputer
	}
	if presence.InMeeting {
		return false, SkipInMeeting
	}
	if loc == nil {
		loc = time.UTC
	}
	if set.Quiet.InQuiet(now.In(loc)) {
		if !(in.Severity == connectorwire.OncallSeverityP0 && set.OncallP0BreakQuiet) {
			return false, SkipQuiet
		}
	}
	matter := "oncall:" + in.ItemKey
	for _, c := range recentCalls {
		if c.Why != WhyTest && c.Matter == matter && c.State != CallFailed {
			return false, SkipAlreadyCalled
		}
	}
	localNow := now.In(loc)
	dayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	var todays []db.UrgentCall
	for _, c := range recentCalls {
		if !c.CreatedAt.Before(dayStart) {
			todays = append(todays, c)
		}
	}
	if countedMatters(todays) >= set.DailyCap {
		return false, SkipCap
	}
	for _, c := range recentCalls {
		if urgentCounted(c) && now.Sub(c.CreatedAt) < urgentSpacing {
			return false, SkipSpacing
		}
	}
	return true, ""
}

// RecordOncallCandidates saves recently observed Feishu bot senders that posted structured P0/P1 cards
// so Settings can pre-populate selectable trusted sources without exposing message text (M1).
func (s *Component) RecordOncallCandidates(ctx context.Context, candidates []connectorwire.OncallSourceCandidate) {
	if len(candidates) == 0 {
		return
	}
	_ = s.mutateRuntime(ctx, func(rt *urgentRuntime) bool {
		changed := false
		for _, cand := range candidates {
			cand.SenderApp = strings.TrimSpace(cand.SenderApp)
			if cand.SenderApp == "" {
				continue
			}
			idx := slices.IndexFunc(rt.Candidates, func(existing connectorwire.OncallSourceCandidate) bool {
				return existing.SenderApp == cand.SenderApp && existing.Chat == cand.Chat
			})
			if idx >= 0 {
				if rt.Candidates[idx].SenderName != cand.SenderName || rt.Candidates[idx].ChatName != cand.ChatName {
					rt.Candidates[idx] = cand
					changed = true
				}
				continue
			}
			rt.Candidates = append(rt.Candidates, cand)
			if len(rt.Candidates) > maxOncallCandidates {
				rt.Candidates = rt.Candidates[len(rt.Candidates)-maxOncallCandidates:]
			}
			changed = true
		}
		return changed
	})
}

func (s *Component) redactOncallNotice(ctx context.Context, conv, title, body string) (string, string) {
	if space, _ := s.host.SelfSpace(ctx, conv); s.host.ExitRedacts(ctx, title+"\n"+body, conv, space) {
		return s.host.RedactedNotice(ctx, s.host.Lang(ctx), space)
	}
	return title, body
}

// enqueueObserveRetries keeps fresh qualifying oncall items in a bounded in-memory retry queue
// when ObserveOncallInbox hits a transient settings or runtime read error (MF-2).
// Once maxObserveRetries is reached, it sends a generic body-free P0 fallback push and logs only the reason; so does an
// item the full queue pushes out, rather than vanishing (observeFallback: not one the owner handled meanwhile).
// prior is the attempts of the claimed retries among items (claimDueObserveRetries), nil for a first observation.
// Freshness is judged when a card first enters the queue: an older or undated card never does, while one that entered
// fresh keeps its attempts as it ages past maxOncallCardAge, so it ends in its own push or the fallback push rather than
// vanishing. A card whose claimed retry is running is left to that retry, and a claimed retry whose card another
// observation got through meanwhile is dropped (observeInFlight): either way one card gets one push.
func (s *Component) enqueueObserveRetries(ctx context.Context, items []assistantwire.UrgentCallOncallInput, now time.Time, reason string, prior map[string]int) {
	var exhausted, evicted []assistantwire.UrgentCallOncallInput
	scheduled := 0
	s.observeMu.Lock()
	for _, in := range items {
		if in.ItemKey == "" || in.Handled || !in.Trusted {
			continue
		}
		if !in.Severity.Known() || (!in.Assigned && !in.Mentioned) {
			continue
		}
		_, claimed := prior[in.ItemKey]
		observed, running := s.observeInFlight[in.ItemKey]
		if claimed && observed {
			s.host.Logf("assistant: urgent_call oncall observe retry dropped (severity=%s reason=%s)", in.Severity, reasonObservedMeanwhile)
			continue
		}
		if !claimed && running {
			s.host.Logf("assistant: urgent_call oncall observe retry already running (severity=%s reason=%s)", in.Severity, reason)
			continue
		}
		idx := slices.IndexFunc(s.observeRetry, func(r pendingObserveRetry) bool { return r.input.ItemKey == in.ItemKey })
		if !claimed && idx < 0 && (in.SentAt.IsZero() || now.Sub(in.SentAt) > maxOncallCardAge) {
			continue
		}
		attempts := prior[in.ItemKey] + 1
		if idx >= 0 {
			attempts = max(attempts, s.observeRetry[idx].attempts+1)
		}
		if attempts >= maxObserveRetries {
			if idx >= 0 {
				s.observeRetry = slices.Delete(s.observeRetry, idx, idx+1)
			}
			exhausted = append(exhausted, in)
			continue
		}
		entry := pendingObserveRetry{input: in, nextAt: now.Add(observeRetryBackoff).UTC(), attempts: attempts}
		if idx >= 0 {
			s.observeRetry[idx] = entry
		} else {
			s.observeRetry = append(s.observeRetry, entry)
			if over := len(s.observeRetry) - maxObserveRetryQueue; over > 0 {
				for _, r := range s.observeRetry[:over] {
					evicted = append(evicted, r.input)
				}
				s.observeRetry = slices.Delete(s.observeRetry, 0, over)
			}
		}
		scheduled++
		// Privacy: log only severity, attempt count, and reason, never card text, names, or links.
		s.host.Logf("assistant: urgent_call oncall observe retry scheduled (severity=%s attempts=%d reason=%s)", in.Severity, attempts, reason)
	}
	s.observeMu.Unlock()

	if scheduled > 0 {
		s.wakeUrgent()
	}
	for _, in := range exhausted {
		s.observeFallback(ctx, in, reason, now)
	}
	pushed := 0
	for _, in := range evicted {
		if s.observeFallback(ctx, in, "retry_queue_full", now) {
			pushed++
		}
	}
	if len(evicted) > 0 {
		s.host.Logf("assistant: urgent_call oncall observe retry queue full: %d item(s) left the queue, %d fallback push(es) (reason=%s)", len(evicted), pushed, reason)
	}
}

// observeFallback ends an observation retry that will not run again with a body-free P0 push: settings or the exit
// policy could not be read, so it never carries card text or names. A queued item holds the inbox state from when the
// read failed, so it is looked up again first: one the owner handled while it waited gets no push. So does one whose
// retry another observation of the card overtook (observedWhileRunning), checked last, once the look-ups are done. It
// reports whether it pushed.
func (s *Component) observeFallback(ctx context.Context, in assistantwire.UrgentCallOncallInput, reason string, now time.Time) bool {
	if s.host.Presence(ctx, now, in.ItemKey).ItemHandled {
		s.host.Logf("assistant: urgent_call oncall observe fallback skipped (severity=%s reason=%s)", in.Severity, SkipAlreadyHandled)
		return false
	}
	machine, conv := string(in.Machine), string(in.Conversation)
	if machine == "" || conv == "" {
		m, mainConv := s.host.MainConversation(ctx)
		if machine == "" {
			machine = m
		}
		if conv == "" {
			conv = mainConv
		}
	}
	// Body-free generic P0 fallback push: we could not read settings/exit-policy, so never leak card text or names.
	title := textfmt.Cut(i18n.T(s.host.Lang(ctx), "assistant-urgent_call.oncall_title", i18n.Args{
		"severity": string(in.Severity),
		"chat":     "Oncall",
	}), TitleMax)
	if s.observedWhileRunning(in.ItemKey) {
		s.host.Logf("assistant: urgent_call oncall observe fallback skipped (severity=%s reason=%s)", in.Severity, reasonObservedMeanwhile)
		return false
	}
	s.host.NorthStarNoted()
	s.host.WorkEvent(machine, conv, SkippedEvent, map[string]any{
		"reason": reason,
		"rule":   string(assistantwire.UrgentTriggerOncall),
	})
	s.host.Logf("assistant: urgent_call oncall observe fallback (severity=%s reason=%s)", in.Severity, reason)
	_, _ = s.host.PushResult(ctx, assistantwire.Notification{
		Subtitle:   "Persona",
		DeviceID:   machine,
		SessionID:  conv,
		Title:      title,
		Body:       "",
		Level:      assistantwire.LevelP0,
		RelatedKey: "oncall:observe_fallback:" + in.ItemKey,
	})
	return true
}

// clearObserveRetries ends the queued retries of items an observation got through with (or found handled), and marks
// a claimed retry of one of them that is running as observed, so it makes no push of its own: it drops itself should
// its own read fail (enqueueObserveRetries), and skips its push or fallback push should it get that far (observeOncall,
// observeFallback). deferred are the items the observation left to an escalation already pending, which may be the
// running retry's own: those are not marked, so the retry still sends the push that goes with it.
func (s *Component) clearObserveRetries(items []assistantwire.UrgentCallOncallInput, deferred []string) {
	if len(items) == 0 {
		return
	}
	s.observeMu.Lock()
	defer s.observeMu.Unlock()
	for _, in := range items {
		if in.ItemKey == "" {
			continue
		}
		if _, running := s.observeInFlight[in.ItemKey]; running && !slices.Contains(deferred, in.ItemKey) {
			s.observeInFlight[in.ItemKey] = true
		}
		s.observeRetry = slices.DeleteFunc(s.observeRetry, func(r pendingObserveRetry) bool { return r.input.ItemKey == in.ItemKey })
	}
}

// observedWhileRunning: another observation of the card got through while the card's claimed retry ran
// (clearObserveRetries).
func (s *Component) observedWhileRunning(key string) bool {
	s.observeMu.Lock()
	defer s.observeMu.Unlock()
	return s.observeInFlight[key]
}

// claimDueObserveRetries takes the due observation retries out of the queue, with their attempts, and returns the
// earliest nextAt among the rest. A claimed retry is not in the queue while it runs, so cards that fill the queue
// meanwhile cannot push it out (a fallback push, and then its own push or a second fallback), and one that fails again
// is queued with its own attempts (enqueueObserveRetries), not as a first one. Its key stays in observeInFlight until
// retryObservations releases it, so an observation of the same card meanwhile does not queue it a second time.
func (s *Component) claimDueObserveRetries(now time.Time) ([]pendingObserveRetry, time.Time) {
	s.observeMu.Lock()
	defer s.observeMu.Unlock()
	var due []pendingObserveRetry
	var next time.Time
	s.observeRetry = slices.DeleteFunc(s.observeRetry, func(r pendingObserveRetry) bool {
		if r.nextAt.After(now) {
			next = earliestTime(next, r.nextAt)
			return false
		}
		due = append(due, r)
		return true
	})
	if len(due) > 0 && s.observeInFlight == nil {
		s.observeInFlight = map[string]bool{}
	}
	for _, r := range due {
		s.observeInFlight[r.input.ItemKey] = false
	}
	return due, next
}

// dropHandledObserveRetries takes the items the owner handled while they waited out of due, and out of the queue should
// a later failed observation have queued one again: a claimed retry holds the inbox state from when the read failed, so
// the item is looked up again once the retry has read the settings and the day's calls, just before the runtime write
// (those reads can be slow, and the owner may handle the card during them). observeOncall looks it up once more just
// before the push.
func (s *Component) dropHandledObserveRetries(ctx context.Context, due []assistantwire.UrgentCallOncallInput, now time.Time) []assistantwire.UrgentCallOncallInput {
	var handled []assistantwire.UrgentCallOncallInput
	due = slices.DeleteFunc(due, func(in assistantwire.UrgentCallOncallInput) bool {
		if s.host.Presence(ctx, now, in.ItemKey).ItemHandled {
			handled = append(handled, in)
			return true
		}
		return false
	})
	s.clearObserveRetries(handled, nil)
	for _, in := range handled {
		s.host.Logf("assistant: urgent_call oncall observe retry dropped (severity=%s reason=%s)", in.Severity, SkipAlreadyHandled)
	}
	return due
}

func (s *Component) nextObserveRetryAt() time.Time {
	s.observeMu.Lock()
	defer s.observeMu.Unlock()
	var next time.Time
	for _, r := range s.observeRetry {
		next = earliestTime(next, r.nextAt)
	}
	return next
}

// ObserveOncallInbox inspects newly collected built-in larkcli inbox items for trusted structured oncall P0/P1 alerts.
// Qualifying alerts push immediately and schedule escalation to a call after the configured 2-5 minute window
// (default 3 min). Handled items cancel any pending escalation. Stale or undated cards push only without scheduling a call.
// Transient settings or runtime read failures keep fresh items in a bounded retry queue instead of dropping them (MF-2).
func (s *Component) ObserveOncallInbox(ctx context.Context, items []assistantwire.UrgentCallOncallInput, now time.Time) {
	s.observeOncall(ctx, items, now, nil)
}

// retryObservations runs claimed observation retries (claimDueObserveRetries) again, then releases their keys.
func (s *Component) retryObservations(ctx context.Context, claimed []pendingObserveRetry, now time.Time) {
	items := make([]assistantwire.UrgentCallOncallInput, 0, len(claimed))
	prior := make(map[string]int, len(claimed))
	for _, r := range claimed {
		items = append(items, r.input)
		prior[r.input.ItemKey] = r.attempts
	}
	defer func() {
		s.observeMu.Lock()
		defer s.observeMu.Unlock()
		for key := range prior {
			delete(s.observeInFlight, key)
		}
	}()
	s.observeOncall(ctx, items, now, prior)
}

// observeOncall is ObserveOncallInbox. prior is non-nil when items are claimed observation retries, with their
// attempts: their Handled is from when the read failed, so each is looked up again before the runtime write, once the
// settings and the day's calls are read (dropHandledObserveRetries), and again just before its push and its log line,
// after the write (the reads and the write can be slow, and the owner may handle the card meanwhile); one handled by
// then gets no push and no escalation, and neither does one another observation of the card got through with while
// the retry ran (observedWhileRunning). Only a first observation clears queued retries and marks running ones.
func (s *Component) observeOncall(ctx context.Context, items []assistantwire.UrgentCallOncallInput, now time.Time, prior map[string]int) {
	if len(items) == 0 {
		return
	}
	retry := prior != nil
	set, err := s.Settings(ctx)
	if err != nil {
		s.enqueueObserveRetries(ctx, items, now, "settings_read_failed", prior)
		return
	}
	trig := set.OncallTrigger()
	var recent []db.UrgentCall
	if st := s.CallStore(); st != nil {
		recent, _ = st.UrgentCallsSince(ctx, s.startOfDay(ctx, now).Add(-24*time.Hour))
	}
	if retry {
		if items = s.dropHandledObserveRetries(ctx, items, now); len(items) == 0 {
			return
		}
	}

	// oncallPush is one push with its log line: a stale card is pushed and never rung, any other is queued for its
	// escalation window.
	type oncallPush struct {
		key       string
		severity  connectorwire.OncallSeverity
		windowMin int
		stale     bool
		n         assistantwire.Notification
	}
	var toPush []oncallPush
	var deferred []string // items left to an escalation already pending (clearObserveRetries)
	wake := false
	err = s.mutateRuntime(ctx, func(rt *urgentRuntime) bool {
		// Reset attempt-local side effects on every CAS retry so retries never duplicate pushes or logs (R7).
		toPush = nil
		deferred = nil
		wake = false
		changed := false
		pruneCalledKeys(rt, now)
		for _, in := range items {
			if in.ItemKey == "" {
				continue
			}
			if in.Handled {
				before := len(rt.Pending)
				rt.Pending = slices.DeleteFunc(rt.Pending, func(p pendingOncallEscalation) bool { return p.Key == in.ItemKey })
				if len(rt.Pending) != before {
					changed = true
				}
				continue
			}
			if !set.Enabled || !trig.Enabled || !in.Trusted {
				continue
			}
			if ok, _ := trustedSourceAllowed(trig, in.SenderApp, in.Chat); !ok {
				continue
			}
			if !severityAllowed(in.Severity, trig.MinSeverity) || (!in.Assigned && !in.Mentioned) {
				continue
			}
			if slices.ContainsFunc(rt.Pending, func(p pendingOncallEscalation) bool { return p.Key == in.ItemKey }) {
				deferred = append(deferred, in.ItemKey)
				continue
			}
			if calledAt, seen := rt.CalledKeys[in.ItemKey]; seen && now.Sub(calledAt) < oncallCalledRetention {
				continue
			}
			matter := "oncall:" + in.ItemKey
			if slices.ContainsFunc(recent, func(c db.UrgentCall) bool { return c.Matter == matter && c.State != CallFailed }) {
				continue
			}

			machine, conv := string(in.Machine), string(in.Conversation)
			if machine == "" || conv == "" {
				m, mainConv := s.host.MainConversation(ctx)
				if machine == "" {
					machine = m
				}
				if conv == "" {
					conv = mainConv
				}
			}
			windowMin := trig.PushWindowMinutes
			if windowMin < OncallPushWindowMin || windowMin > OncallPushWindowMax {
				windowMin = OncallPushWindowDefault
			}
			l := s.host.Lang(ctx)
			chatLabel := sanitizeSpoken(in.ChatName, 30)
			if chatLabel == "" {
				chatLabel = "Oncall"
			}
			title := textfmt.Cut(i18n.T(l, "assistant-urgent_call.oncall_title", i18n.Args{
				"severity": string(in.Severity),
				"chat":     chatLabel,
			}), TitleMax)
			// Stale or undated card (S2, R9): push only, never schedule a call.
			if in.SentAt.IsZero() || now.Sub(in.SentAt) > maxOncallCardAge {
				redTitle, redBody := s.redactOncallNotice(ctx, conv, title, sanitizeSpoken(in.Summary, 180))
				toPush = append(toPush, oncallPush{key: in.ItemKey, severity: in.Severity, stale: true, n: assistantwire.Notification{
					Subtitle: "Persona", DeviceID: machine, SessionID: conv,
					Title: redTitle, Body: redBody, Level: assistantwire.LevelP0, RelatedKey: "oncall:stale:" + in.ItemKey,
				}})
				continue
			}
			pushBody := i18n.T(l, "assistant-urgent_call.oncall_push_body", i18n.Args{
				"severity": string(in.Severity),
				"chat":     chatLabel,
				"minutes":  windowMin,
			})
			redTitle, redPushBody := s.redactOncallNotice(ctx, conv, title, pushBody)
			toPush = append(toPush, oncallPush{key: in.ItemKey, severity: in.Severity, windowMin: windowMin, n: assistantwire.Notification{
				Subtitle:   "Persona",
				DeviceID:   machine,
				SessionID:  conv,
				Title:      redTitle,
				Body:       redPushBody,
				Level:      assistantwire.LevelP0,
				RelatedKey: "oncall:" + in.ItemKey,
			}})
			rt.Pending = append(rt.Pending, pendingOncallEscalation{
				Key:          in.ItemKey,
				SenderApp:    strings.TrimSpace(in.SenderApp),
				Chat:         strings.TrimSpace(in.Chat),
				ChatName:     chatLabel,
				TicketRef:    sanitizeSpoken(in.TicketRef, 48),
				Title:        title,
				Summary:      sanitizeSpoken(in.Summary, 180),
				Severity:     in.Severity,
				Assigned:     in.Assigned,
				Mentioned:    in.Mentioned,
				SentAt:       in.SentAt,
				Machine:      wireids.MachineID(machine),
				Conversation: wireids.ConversationID(conv),
				PushedAt:     now.UTC(),
				EscalateAt:   now.Add(time.Duration(windowMin) * time.Minute).UTC(),
			})
			if len(rt.Pending) > maxPendingEscalations {
				rt.Pending = rt.Pending[len(rt.Pending)-maxPendingEscalations:]
			}
			changed = true
			wake = true
		}
		return changed
	})
	if err != nil {
		s.enqueueObserveRetries(ctx, items, now, "runtime_read_failed", prior)
		return
	}
	if !retry {
		// A retry's own items are out of the queue, and are not marked as overtaken by themselves.
		s.clearObserveRetries(items, deferred)
	}
	for _, p := range toPush {
		if retry {
			reason := ""
			if s.host.Presence(ctx, now, p.key).ItemHandled {
				reason = SkipAlreadyHandled
			} else if s.observedWhileRunning(p.key) {
				reason = reasonObservedMeanwhile
			}
			if reason != "" {
				if !p.stale {
					s.removePendingEscalation(ctx, p.key, false, now)
				}
				s.host.Logf("assistant: urgent_call oncall observe retry dropped (severity=%s reason=%s)", p.severity, reason)
				continue
			}
		}
		if p.stale {
			s.host.Logf("assistant: urgent_call oncall skipped (severity=%s reason=%s)", p.severity, SkipStale)
		} else {
			// Privacy: log only severity and window, never message text, names, or links.
			s.host.Logf("assistant: urgent_call oncall queued (severity=%s window_min=%d)", p.severity, p.windowMin)
		}
		_, _ = s.host.PushResult(ctx, p.n)
	}
	if wake {
		s.wakeUrgent()
	}
}

func pruneCalledKeys(rt *urgentRuntime, now time.Time) {
	if len(rt.CalledKeys) == 0 {
		return
	}
	for k, at := range rt.CalledKeys {
		if now.Sub(at) >= oncallCalledRetention {
			delete(rt.CalledKeys, k)
		}
	}
	for len(rt.CalledKeys) > maxCalledKeys {
		var oldestKey string
		var oldestAt time.Time
		for k, at := range rt.CalledKeys {
			if oldestKey == "" || at.Before(oldestAt) {
				oldestKey, oldestAt = k, at
			}
		}
		delete(rt.CalledKeys, oldestKey)
	}
}

func earliestTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	if b.IsZero() || a.Before(b) {
		return a
	}
	return b
}

// removePendingEscalation deletes key from rt.Pending (and optionally records it in rt.CalledKeys).
func (s *Component) removePendingEscalation(ctx context.Context, key string, markCalled bool, now time.Time) {
	_ = s.mutateRuntime(ctx, func(rt *urgentRuntime) bool {
		changed := false
		before := len(rt.Pending)
		rt.Pending = slices.DeleteFunc(rt.Pending, func(p pendingOncallEscalation) bool { return p.Key == key })
		if len(rt.Pending) != before {
			changed = true
		}
		if markCalled {
			if rt.CalledKeys == nil {
				rt.CalledKeys = map[string]time.Time{}
			}
			rt.CalledKeys[key] = now.UTC()
			pruneCalledKeys(rt, now)
			changed = true
		}
		return changed
	})
}

// deferOrFallbackDue keeps a due escalation in rt.Pending with backoff after a transient read or dial error,
// or removes it and sends a redacted P0 fallback push once maxEscalationAttempts is reached (R3).
// If the owner already handled the alert or another path removed it from rt.Pending concurrently, it neither
// resurrects the entry nor sends a fallback push.
func (s *Component) deferOrFallbackDue(ctx context.Context, p pendingOncallEscalation, reason string, now time.Time) time.Time {
	presence := s.host.Presence(ctx, now, p.Key)
	if presence.InboxReady && presence.ItemHandled {
		s.removePendingEscalation(ctx, p.Key, false, now)
		s.host.Logf("assistant: urgent_call oncall skipped (severity=%s reason=%s)", p.Severity, SkipAlreadyHandled)
		return time.Time{}
	}
	attempts := p.Attempts + 1
	if attempts < maxEscalationAttempts {
		retryAt := now.Add(escalationRetryBackoff).UTC()
		kept := false
		err := s.mutateRuntime(ctx, func(rt *urgentRuntime) bool {
			kept = false
			idx := slices.IndexFunc(rt.Pending, func(cur pendingOncallEscalation) bool { return cur.Key == p.Key })
			if idx < 0 {
				return false
			}
			rt.Pending[idx].Attempts = attempts
			rt.Pending[idx].EscalateAt = retryAt
			kept = true
			return true
		})
		if err == nil && !kept {
			return time.Time{}
		}
		s.host.Logf("assistant: urgent_call oncall escalation retry scheduled (severity=%s attempts=%d reason=%s)", p.Severity, attempts, reason)
		return retryAt
	}
	existed := false
	err := s.mutateRuntime(ctx, func(rt *urgentRuntime) bool {
		existed = false
		before := len(rt.Pending)
		rt.Pending = slices.DeleteFunc(rt.Pending, func(cur pendingOncallEscalation) bool { return cur.Key == p.Key })
		existed = len(rt.Pending) != before
		return existed
	})
	if err == nil && !existed {
		return time.Time{}
	}
	s.host.NorthStarNoted()
	s.host.WorkEvent(string(p.Machine), string(p.Conversation), SkippedEvent, map[string]any{
		"reason": reason,
		"rule":   string(assistantwire.UrgentTriggerOncall),
	})
	s.host.Logf("assistant: urgent_call oncall escalation exhausted (severity=%s reason=%s)", p.Severity, reason)
	redTitle, redBody := s.redactOncallNotice(ctx, string(p.Conversation), p.Title, p.Summary)
	_, _ = s.host.PushResult(ctx, assistantwire.Notification{
		Subtitle:   "Persona",
		DeviceID:   string(p.Machine),
		SessionID:  string(p.Conversation),
		Title:      redTitle,
		Body:       redBody,
		Level:      assistantwire.LevelP0,
		RelatedKey: "oncall:fallback:" + p.Key,
	})
	return time.Time{}
}

// processPendingEscalations checks due observation retries and due push-first oncall escalations and returns the next due time.
// Pending entries remain stored until evaluation or dialing finishes; transient read/dial errors keep the
// entry with backoff and fall back to a P0 push after maxEscalationAttempts (R3, MF-2).
func (s *Component) processPendingEscalations(ctx context.Context, now time.Time) time.Time {
	claimed, obsNext := s.claimDueObserveRetries(now)
	if len(claimed) > 0 {
		s.retryObservations(ctx, claimed, now)
		obsNext = s.nextObserveRetryAt()
	}
	rt, err := s.loadRuntime(ctx)
	if err != nil {
		return earliestTime(obsNext, now.Add(escalationRetryBackoff).UTC())
	}
	if len(rt.Pending) == 0 {
		return obsNext
	}
	var due []pendingOncallEscalation
	next := obsNext
	for _, p := range rt.Pending {
		if !p.EscalateAt.After(now) {
			due = append(due, p)
			continue
		}
		next = earliestTime(next, p.EscalateAt)
	}
	if len(due) == 0 {
		return next
	}
	set, err := s.Settings(ctx)
	if err != nil {
		for _, p := range due {
			next = earliestTime(next, s.deferOrFallbackDue(ctx, p, "settings_read_failed", now))
		}
		return next
	}
	st := s.CallStore()
	if st == nil {
		for _, p := range due {
			next = earliestTime(next, s.deferOrFallbackDue(ctx, p, "store_unavailable", now))
		}
		return next
	}
	loc := s.host.Location(ctx)
	for _, p := range due {
		presence := s.host.Presence(ctx, now, p.Key)
		if !presence.InboxReady {
			// The inbox was not read successfully, so a missing item is not proof it was handled. Keep the escalation
			// and retry with the existing backoff instead of deleting it (the restart missed-call bug).
			next = earliestTime(next, s.deferOrFallbackDue(ctx, p, "inbox_unread", now))
			continue
		}
		recent, rerr := st.UrgentCallsSince(ctx, s.startOfDay(ctx, now).Add(-24*time.Hour))
		if rerr != nil {
			next = earliestTime(next, s.deferOrFallbackDue(ctx, p, "calls_read_failed", now))
			continue
		}
		in := assistantwire.UrgentCallOncallInput{
			ItemKey:      p.Key,
			Trusted:      true,
			Title:        p.Title,
			Summary:      p.Summary,
			SenderApp:    p.SenderApp,
			Chat:         p.Chat,
			ChatName:     p.ChatName,
			TicketRef:    p.TicketRef,
			Severity:     p.Severity,
			Assigned:     p.Assigned,
			Mentioned:    p.Mentioned,
			Handled:      presence.ItemHandled,
			SentAt:       p.SentAt,
			Conversation: p.Conversation,
			Machine:      p.Machine,
		}
		ok, reason := EvaluateOncall(set, in, presence, recent, now, loc)
		if !ok {
			s.removePendingEscalation(ctx, p.Key, false, now)
			s.host.NorthStarNoted()
			s.host.WorkEvent(string(p.Machine), string(p.Conversation), SkippedEvent, map[string]any{
				"reason": reason,
				"rule":   string(assistantwire.UrgentTriggerOncall),
			})
			// Privacy: log only reason and severity, never message text, names, or links.
			s.host.Logf("assistant: urgent_call oncall skipped (severity=%s reason=%s)", p.Severity, reason)
			if reason == SkipAtComputer || reason == SkipInMeeting || reason == SkipQuiet || reason == SkipCap || reason == SkipSpacing || reason == SkipStale {
				redTitle, redBody := s.redactOncallNotice(ctx, string(p.Conversation), p.Title, p.Summary)
				_, _ = s.host.PushResult(ctx, assistantwire.Notification{
					Subtitle:   "Persona",
					DeviceID:   string(p.Machine),
					SessionID:  string(p.Conversation),
					Title:      redTitle,
					Body:       redBody,
					Level:      assistantwire.LevelP0,
					RelatedKey: "oncall:suppressed:" + p.Key,
				})
			}
			continue
		}
		callTitle, callBody := s.redactOncallNotice(ctx, string(p.Conversation), p.Title, p.Summary)
		packet := assistantwire.OutboundCallContextPacket{
			Kind:            assistantwire.UrgentCallKindUrgent,
			Purpose:         assistantwire.OutboundPurposeOncall,
			Rule:            string(assistantwire.UrgentTriggerOncall),
			RuleText:        "Feishu oncall " + string(p.Severity),
			Title:           callTitle,
			OpeningLine:     s.defaultOpeningLine(ctx, callTitle, callBody, p.Severity, p.ChatName),
			Reason:          callBody,
			Body:            callBody,
			Severity:        p.Severity,
			SourceRef:       p.TicketRef,
			ConversationID:  p.Conversation,
			MachineID:       p.Machine,
			FallbackAfterMS: DefaultRealtimeFallbackMS,
		}
		call, _, res, cerr := s.StartOutboundCall(ctx, st, packet, WhyRule, "oncall:"+p.Key, now)
		if cerr != nil {
			next = earliestTime(next, s.deferOrFallbackDue(ctx, p, "dial_failed", now))
			continue
		}
		if res.Devices == 0 {
			s.removePendingEscalation(ctx, p.Key, false, now)
			s.urgentPush(ctx, call, call.Title, call.Body)
		} else {
			s.removePendingEscalation(ctx, p.Key, true, now)
		}
	}
	return next
}
