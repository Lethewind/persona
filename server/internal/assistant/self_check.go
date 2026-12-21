package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Daily interruption & stagnation self-check summary (read-only aggregation over trailing 24h).
//
// Reuses confirmation_metrics.go, card_ledger (card_layers.go), model_usage.go, purpose_circuit.go,
// standing_authorizations.go, sent_as_user audit rows, and open supervised todos to answer three factual
// operational questions:
//   1. How many times did the human intervene in the last 24h, and why?
//   2. Which approval type, background model purpose, or stalled task repeated/failed the most?
//   3. What concrete rule or config action is recommended (strictly factual, never suggesting send-as-user or 1:1 DM auto-approval)?

const (
	selfCheckDefaultHours    = 24
	selfCheckMaxHours        = 168
	selfCheckTopLimit        = selfcheck.TopLimit
	selfCheckBotRepeatMin    = 2
	selfCheckRecMaxPerBucket = selfcheck.RecMaxPerBucket
)

type selfCheckSentAsUserArchiveStore interface {
	SentAsUsersForArchive(ctx context.Context, connector string, since, until time.Time) ([]db.SentAsUser, error)
}

func selfCheckSettings(ctx context.Context, s *Service) Settings {
	if s.hub != nil {
		return s.settings(ctx)
	}
	v, _ := s.settingsLastGood(ctx)
	return v
}

func selfCheckLoadTodos(ctx context.Context, s *Service) error {
	if s.hub == nil {
		_, err := s.loadTodoInventory(ctx)
		return err
	}
	return s.ensureTodosLoaded(ctx)
}

// selfCheckAt builds the read-only self-check summary over the trailing half-open window [since, until),
// including observational 24h/7d throughput metrics.
func (s *Service) selfCheckAt(ctx context.Context, now time.Time, loc *time.Location, lang i18n.Lang, windowHours int) assistantwire.SelfCheckReport {
	return s.selfCheckAtOpts(ctx, now, loc, lang, windowHours, true)
}

func (s *Service) selfCheckAtOpts(ctx context.Context, now time.Time, loc *time.Location, lang i18n.Lang, windowHours int, includeThroughput bool) assistantwire.SelfCheckReport {
	if loc == nil {
		loc = time.UTC
	}
	if lang == "" {
		if s.hub != nil {
			lang = s.lang(ctx)
		} else {
			lang = i18n.Default
		}
	}
	if windowHours <= 0 {
		windowHours = selfCheckDefaultHours
	}
	if windowHours > selfCheckMaxHours {
		windowHours = selfCheckMaxHours
	}
	// Align to Postgres timestamptz microsecond precision so half-open bounds and usage span
	// boundaries never collapse to duplicate timestamps on sub-microsecond instants.
	until := now.UTC().Truncate(time.Microsecond)
	since := until.Add(-time.Duration(windowHours) * time.Hour)

	rep := assistantwire.SelfCheckReport{
		WindowHours: windowHours,
		Since:       since,
		Until:       until,
		Language:    string(lang),
		Interventions: assistantwire.SelfCheckInterventions{
			ByCategory: []assistantwire.SelfCheckCategoryCount{},
		},
		Hotspots: assistantwire.SelfCheckHotspots{
			TopManualApprovals: []assistantwire.SelfCheckCategoryCount{},
			FailingPurposes:    []assistantwire.SelfCheckPurposeFailure{},
			StalledTasks: assistantwire.SelfCheckStalledSummary{
				Samples: []assistantwire.SelfCheckStalledTask{},
			},
		},
		Recommendations: []assistantwire.SelfCheckRecommendation{},
		Lines:           []string{},
	}

	nsCards, nsLoaded := s.collectSelfCheckInterventions(ctx, &rep, since, until, loc)
	rep.Hotspots.FailingPurposes = s.collectSelfCheckPurposes(ctx, until, windowHours)
	rep.Hotspots.StalledTasks = s.collectSelfCheckStalled(ctx, until)
	botCandidates := s.collectSelfCheckBotCandidates(ctx, since, until)
	autoReviewBlocked, autoReviewMode := s.collectSelfCheckAutoReviewBlocked(ctx, since, until)
	if includeThroughput {
		reuse7d := nsLoaded && windowHours == selfCheckThroughputDays*24
		rep.Throughput = s.collectSelfCheckThroughput(ctx, until, loc, nsCards, reuse7d)
		if s.hub != nil {
			rep.AutopullStatus = s.collectSelfCheckAutopullStatus(ctx, until)
		}
		rep.InstructionBloat = collectSelfCheckInstructionBloat(ctx, s)
		rep.RuleAudit = s.rulebooks().AuditSummary(ctx, since, until)
	}
	rep.Recommendations = selfcheck.BuildRecommendations(
		lang, &rep, botCandidates, autoReviewBlocked, autoReviewMode,
		models.PurposeCircuitMinSamples, models.PurposeCircuitFailNum, models.PurposeCircuitFailDen,
	)
	rep.Lines = renderSelfCheckLines(lang, rep)
	return rep
}

func (s *Service) collectSelfCheckInterventions(ctx context.Context, rep *assistantwire.SelfCheckReport, since, until time.Time, loc *time.Location) ([]db.NorthStarCard, bool) {
	// Postgres confirmation/north-star queries use inclusive <= $2 on microsecond timestamptz; subtract 1µs for [since, until).
	inclusiveUntil := until.Add(-time.Microsecond)
	if inclusiveUntil.Before(since) {
		inclusiveUntil = since
	}

	st := s.store()
	loaded := false
	var nsCards []db.NorthStarCard

	// Prefer NorthStarCards as the single source of truth so Manual/AutoAuthorized totals and ByCategory are computed
	// from the exact same probeDir-filtered half-open [since, until) card set.
	if nsStore, hasNS := st.(northStarStore); hasNS {
		cards, err := nsStore.NorthStarCards(ctx, since, inclusiveUntil)
		if err != nil {
			s.logf("self_check: north star cards: %v", err)
		} else {
			loaded = true
			nsCards = cards
			inWindow := func(t *time.Time) bool { return t != nil && !t.Before(since) && t.Before(until) }
			grouped := map[string]*assistantwire.SelfCheckCategoryCount{}
			for _, c := range cards {
				if probeDir(c.Cwd) {
					continue
				}
				manual := inWindow(c.UserNotifiedAt)
				auto := inWindow(c.AutoAuthorizedAt)
				if !manual && !auto {
					continue
				}
				cat := strings.TrimSpace(c.ToolName)
				if cat == "" {
					cat = cmp.Or(c.Kind, "unknown")
				}
				entry := grouped[cat]
				if entry == nil {
					entry = &assistantwire.SelfCheckCategoryCount{Category: cat, Kind: selfcheck.ApprovalKind(c.Kind)}
					grouped[cat] = entry
				}
				if manual {
					rep.Interventions.Manual++
					entry.Manual++
				}
				if auto {
					rep.Interventions.AutoAuthorized++
					entry.AutoAuthorized++
				}
			}
			byCat := make([]assistantwire.SelfCheckCategoryCount, 0, len(grouped))
			for _, entry := range grouped {
				byCat = append(byCat, *entry)
			}
			selfcheck.FinalizeCategories(rep, byCat)
		}
	}

	if !loaded {
		confStore, hasConf := st.(confirmationStore)
		if !hasConf {
			rep.Interventions.Unknown = true
		} else {
			rows, err := confStore.ConfirmationCounts(ctx, since, inclusiveUntil)
			if err != nil {
				s.logf("self_check: confirmation counts: %v", err)
				rep.Interventions.Unknown = true
			} else {
				byKind := map[string]*assistantwire.SelfCheckCategoryCount{}
				for _, row := range rows {
					rep.Interventions.Manual += row.UserNotified
					rep.Interventions.AutoAuthorized += row.AutoAuthorized
					k := cmp.Or(row.Kind, "unknown")
					entry := byKind[k]
					if entry == nil {
						entry = &assistantwire.SelfCheckCategoryCount{Category: k, Kind: selfcheck.ApprovalKind(k)}
						byKind[k] = entry
					}
					entry.Manual += row.UserNotified
					entry.AutoAuthorized += row.AutoAuthorized
				}
				byCat := make([]assistantwire.SelfCheckCategoryCount, 0, len(byKind))
				for _, entry := range byKind {
					byCat = append(byCat, *entry)
				}
				selfcheck.FinalizeCategories(rep, byCat)
			}
		}
	}

	// Card ledger counts across the local date(s) overlapping [since, until).
	daySet := map[string]bool{}
	endDay := dayStart(until.Add(-time.Nanosecond).In(loc))
	for d := dayStart(since.In(loc)); !d.After(endDay); d = d.AddDate(0, 0, 1) {
		daySet[d.Format(time.DateOnly)] = true
		if len(daySet) >= cardLedgerDays {
			break
		}
	}
	bugSources := map[string]int{}
	for day := range daySet {
		rows, ok := s.cardsOnChecked(ctx, day)
		if !ok {
			rep.Interventions.CardsUnknown = true
			rep.Interventions.CardsPushed = 0
			rep.Interventions.CardsHeld = 0
			rep.Interventions.CardBugs = 0
			rep.Interventions.TopCardBug = ""
			rep.Interventions.TopCardBugN = 0
			return nsCards, loaded
		}
		tally := tallyCards(rows)
		rep.Interventions.CardsPushed += tally.Total
		rep.Interventions.CardsHeld += tally.Held
		rep.Interventions.CardBugs += tally.ByKind[cardCatNone]
		for src, n := range tally.Bugs {
			bugSources[src] += n
		}
	}
	for src, n := range bugSources {
		if n > rep.Interventions.TopCardBugN || (n == rep.Interventions.TopCardBugN && (rep.Interventions.TopCardBug == "" || src < rep.Interventions.TopCardBug)) {
			rep.Interventions.TopCardBug = src
			rep.Interventions.TopCardBugN = n
		}
	}
	return nsCards, loaded
}

func (s *Service) collectSelfCheckPurposes(ctx context.Context, until time.Time, windowHours int) []assistantwire.SelfCheckPurposeFailure {
	byPurpose := map[string]assistantwire.SelfCheckPurposeFailure{}
	liveHealthy := map[string]bool{}

	for _, snap := range s.models().PurposeHealthSnapshots() {
		if snap.State == assistantwire.PurposeCircuitClosed && snap.WindowCalls >= models.PurposeCircuitMinSamples && snap.WindowFailures == 0 {
			liveHealthy[snap.Purpose] = true
			continue
		}
		if snap.WindowFailures == 0 && snap.TotalFailures == 0 && snap.State == assistantwire.PurposeCircuitClosed {
			continue
		}
		calls := int64(snap.WindowCalls)
		failures := int64(snap.WindowFailures)
		rate := snap.FailureRate
		if calls == 0 && snap.TotalCalls > 0 {
			calls = snap.TotalCalls
			failures = snap.TotalFailures
			rate = float64(failures) / float64(calls)
		}
		cand := assistantwire.SelfCheckPurposeFailure{
			Purpose:        snap.Purpose,
			Provider:       snap.Provider,
			Model:          snap.Model,
			Calls:          calls,
			Failures:       failures,
			FailureRate:    rate,
			CircuitState:   snap.State,
			ActiveFallback: snap.ActiveFallback,
		}
		if prev, ok := byPurpose[snap.Purpose]; !ok || selfcheck.PurposeFailureMoreSevere(cand, prev) {
			byPurpose[snap.Purpose] = cand
		}
	}

	if st := s.models().ModelUsageStore(); st != nil {
		days := max(2, (windowHours+23)/24+1)
		usageMap, err := st.ModelUsageByPurpose(ctx, until, days)
		if err != nil {
			s.logf("self_check: model usage: %v", err)
		} else {
			for purpose, u := range usageMap {
				if u.Calls <= 0 || u.Failures <= 0 {
					continue
				}
				// If the current live binding has already proven healthy (>= minSamples with 0 failures),
				// do not resurrect stale pre-switch DB failures from a previously replaced provider.
				if liveHealthy[purpose] {
					continue
				}
				rate := float64(u.Failures) / float64(u.Calls)
				existing, exists := byPurpose[purpose]
				if !exists {
					byPurpose[purpose] = assistantwire.SelfCheckPurposeFailure{
						Purpose:      purpose,
						Calls:        u.Calls,
						Failures:     u.Failures,
						FailureRate:  rate,
						CircuitState: assistantwire.PurposeCircuitClosed,
					}
					continue
				}
				// Preserve live tripped window stats when circuit is open/half-open; when adopting larger cross-provider
				// DB totals on a closed entry, clear Provider/Model so older failures are never misattributed.
				if existing.CircuitState == assistantwire.PurposeCircuitClosed && u.Calls > existing.Calls {
					existing.Provider = ""
					existing.Model = ""
					existing.Calls = u.Calls
					existing.Failures = u.Failures
					existing.FailureRate = rate
					byPurpose[purpose] = existing
				}
			}
		}
	}

	out := make([]assistantwire.SelfCheckPurposeFailure, 0, len(byPurpose))
	for _, item := range byPurpose {
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b assistantwire.SelfCheckPurposeFailure) int {
		if selfcheck.PurposeFailureMoreSevere(a, b) {
			return -1
		}
		if selfcheck.PurposeFailureMoreSevere(b, a) {
			return 1
		}
		return strings.Compare(a.Purpose, b.Purpose)
	})
	if len(out) > selfCheckTopLimit {
		out = out[:selfCheckTopLimit]
	}
	return out
}

func (s *Service) collectSelfCheckStalled(ctx context.Context, now time.Time) assistantwire.SelfCheckStalledSummary {
	summary := assistantwire.SelfCheckStalledSummary{Samples: []assistantwire.SelfCheckStalledTask{}}
	if err := selfCheckLoadTodos(ctx, s); err != nil {
		s.logf("self_check: load todos: %v", err)
		summary.Unknown = true
		return summary
	}
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.CancelledAt != nil || t.SomedayUntil != nil || t.isConcern() {
			continue
		}
		if t.Supervision == nil {
			continue
		}
		var stalledState assistantwire.StalledTodoState
		switch t.Supervision.State {
		case reviewParked:
			summary.Parked++
			stalledState = assistantwire.StalledStateParked
		case reviewNeedsUser:
			summary.NeedsUser++
			stalledState = assistantwire.StalledStateNeedsUser
		case reviewPending:
			summary.PendingReview++
			continue
		default:
			continue
		}
		refAt := t.Supervision.UpdatedAt
		if refAt.IsZero() {
			refAt = t.UpdatedAt
		}
		if refAt.IsZero() {
			refAt = t.CreatedAt
		}
		ageHours := 0
		if !refAt.IsZero() && now.After(refAt) {
			ageHours = int(now.Sub(refAt) / time.Hour)
		}
		summary.Samples = append(summary.Samples, assistantwire.SelfCheckStalledTask{
			TodoID:   wireids.TodoID(t.ID),
			Title:    textfmt.Clip(textfmt.OneLine(t.Title), 60),
			State:    stalledState,
			AgeHours: ageHours,
		})
	}
	s.todos.mu.RUnlock()

	summary.Total = summary.Parked + summary.NeedsUser
	unattended := s.unattendedHandedOut()
	ownerless, _ := unattendedOwnerless(unattended, selfCheckSettings(ctx, s))
	summary.Unattended, summary.Unassigned = len(unattended), len(ownerless)
	slices.SortFunc(summary.Samples, func(a, b assistantwire.SelfCheckStalledTask) int {
		return cmp.Or(b.AgeHours-a.AgeHours, strings.Compare(string(a.TodoID), string(b.TodoID)))
	})
	if len(summary.Samples) > selfCheckTopLimit {
		summary.Samples = summary.Samples[:selfCheckTopLimit]
	}
	return summary
}

// verifyBotGroupCandidate performs a fail-closed read-only check via AppInbox to ensure target is an active,
// visibility-permitted group chat (never a 1:1 bot_dm/owner_dm, disabled, or excluded chat) for bot-identity sends.
func (s *Service) verifyBotGroupCandidate(ctx context.Context, channel, target string) bool {
	if s.hub == nil {
		return false
	}
	options := s.prepareOutboundOptions(ctx, channel, target, parsedOutboundMessage{}, "bot")
	for _, opt := range options {
		if opt.Connector == channel &&
			opt.Identity == connectorwire.OutboundIdentityBot &&
			!opt.Disabled &&
			opt.ChatScope == connectorwire.OutboundChatScopeGroup {
			return true
		}
	}
	return false
}

// collectSelfCheckBotCandidates finds strictly verified bot-channel group targets (channel=larkcli, identity=bot,
// let_through.kind=card, outcome=sent|already_delivered, non-recalled, verified active group scope) manually approved
// >= selfCheckBotRepeatMin times in [since, until) without an existing standing authorization.
// Owner-identity (send-as-user) rows and 1:1 DMs are ALWAYS excluded.
func (s *Service) collectSelfCheckBotCandidates(ctx context.Context, since, until time.Time) []selfcheck.BotRuleCandidate {
	st, ok := s.store().(selfCheckSentAsUserArchiveStore)
	if !ok {
		return nil
	}
	rows, err := st.SentAsUsersForArchive(ctx, "larkcli", since, until)
	if err != nil {
		s.logf("self_check: sent_as_user: %v", err)
		return nil
	}
	type key struct {
		target   string
		scenario string
	}
	counts := map[key]int{}
	for _, row := range rows {
		if row.At.Before(since) || !row.At.Before(until) || row.RecalledAt != nil ||
			row.Connector != "larkcli" || row.Action != "message_send" {
			continue
		}
		var target struct {
			Chat          string `json:"chat"`
			Identity      string `json:"identity"`
			ReplyTo       string `json:"reply_to"`
			ReplyInThread string `json:"reply_in_thread"`
		}
		if json.Unmarshal(row.Target, &target) != nil {
			continue
		}
		// Hard safety boundary: NEVER suggest standing authorization for send-as-user (identity != "bot")
		// or for message/thread replies (standing grants only cover plain bot group sends).
		if target.Identity != "bot" || !validMessageChat(target.Chat) ||
			strings.TrimSpace(target.ReplyTo) != "" ||
			(strings.TrimSpace(target.ReplyInThread) != "" && strings.TrimSpace(target.ReplyInThread) != "false") {
			continue
		}
		var through struct {
			Kind     string `json:"kind"`
			Scenario string `json:"scenario"`
			Outcome  string `json:"outcome"`
		}
		if json.Unmarshal(row.LetThrough, &through) != nil {
			continue
		}
		if through.Kind != "card" {
			continue
		}
		if through.Outcome != "sent" && through.Outcome != "already_delivered" {
			continue
		}
		if through.Scenario != "assistant_message" && through.Scenario != "inbox_reply" {
			continue
		}
		counts[key{target: target.Chat, scenario: through.Scenario}]++
	}

	var preverified []selfcheck.BotRuleCandidate
	for k, n := range counts {
		if n < selfCheckBotRepeatMin {
			continue
		}
		grant, err := s.messageGrant(ctx, "larkcli", k.target, k.scenario, "bot")
		if err != nil || grant != nil {
			continue
		}
		preverified = append(preverified, selfcheck.NewBotRuleCandidate("larkcli", k.target, k.scenario, n))
	}
	slices.SortFunc(preverified, func(a, b selfcheck.BotRuleCandidate) int {
		return cmp.Or(b.Count()-a.Count(), strings.Compare(a.Target(), b.Target()), strings.Compare(a.Scenario(), b.Scenario()))
	})

	verifiedGroup := map[string]bool{}
	var out []selfcheck.BotRuleCandidate
	for _, cand := range preverified {
		allowed, checked := verifiedGroup[cand.Target()]
		if !checked {
			allowed = s.verifyBotGroupCandidate(ctx, cand.Channel(), cand.Target())
			verifiedGroup[cand.Target()] = allowed
		}
		if !allowed {
			continue
		}
		out = append(out, cand)
		if len(out) >= selfCheckRecMaxPerBucket {
			break
		}
	}
	return out
}

// collectSelfCheckAutoReviewBlocked counts hidden independent reviews that fast-failed due to unapprovable permission
// blocking or auto-mode degradation within [since, until) while agents.review is still enabled on a non-bypass mode.
// Strictly fail-open and low-noise: returns (0, "") when agents.review is off, already on bypassPermissions, todos
// cannot be loaded, no recent permission-blocked fast-fail occurred, or a newer successful review (autoClean or
// autoBlocking) completed after the latest blocked failure in the same window.
func (s *Service) collectSelfCheckAutoReviewBlocked(ctx context.Context, since, until time.Time) (int, string) {
	if s.hub == nil {
		return 0, ""
	}
	target := s.autoReviewConfigTarget(ctx)
	mode := target.Permission
	if !target.Configured || mode == proto.ModeBypass {
		return 0, ""
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return 0, ""
	}
	count := 0
	var latestBlocked, latestSuccess time.Time
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.isConcern() || t.Supervision == nil || t.Supervision.AutoReview == nil {
			continue
		}
		a := t.Supervision.AutoReview
		if a.EndedAt == nil || a.EndedAt.Before(since) || !a.EndedAt.Before(until) {
			continue
		}
		switch {
		case a.State == autoFailed && codereview.IsAutoReviewPermissionBlockError(a.Error):
			count++
			if a.EndedAt.After(latestBlocked) {
				latestBlocked = *a.EndedAt
			}
		case a.State == autoClean || a.State == autoBlocking:
			if a.EndedAt.After(latestSuccess) {
				latestSuccess = *a.EndedAt
			}
		}
	}
	s.todos.mu.RUnlock()
	if count == 0 || (!latestSuccess.IsZero() && latestSuccess.After(latestBlocked)) {
		return 0, ""
	}
	return count, mode
}

func renderSelfCheckLines(lang i18n.Lang, rep assistantwire.SelfCheckReport) []string {
	return selfcheck.RenderLines(lang, rep, confirmationKind)
}

// selfCheckReportText returns the daily self-check block appended quietly to the once-a-day card ledger digest
// (reportCardLedger); empty when there are no actionable findings to report.
func (s *Service) selfCheckReportText(ctx context.Context, now time.Time) string {
	rep := s.selfCheckAtOpts(ctx, now, s.location(ctx), s.lang(ctx), selfCheckDefaultHours, false)
	if !rep.Actionable() {
		return ""
	}
	return strings.Join(rep.Lines, "\n")
}

// selfCheckBriefLines returns concise highlight lines for the daily briefing's confirmation section only when
// notable operational issues exist (tripped/failing background model, stalled tasks, or a bot standing-rule candidate).
func (s *Service) selfCheckBriefLines(ctx context.Context, lang i18n.Lang, now time.Time, loc *time.Location) []string {
	if loc == nil {
		loc = s.location(ctx)
	}
	rep := s.selfCheckAtOpts(ctx, now, loc, lang, selfCheckDefaultHours, false)
	var out []string
	for _, fp := range rep.Hotspots.FailingPurposes {
		tripped := fp.CircuitState == assistantwire.PurposeCircuitOpen || fp.CircuitState == assistantwire.PurposeCircuitHalfOpen
		highRate := fp.Calls >= models.PurposeCircuitMinSamples && fp.Failures*models.PurposeCircuitFailDen > fp.Calls*models.PurposeCircuitFailNum
		if !tripped && !highRate {
			continue
		}
		if fp.ActiveFallback != "" {
			out = append(out, i18n.T(lang, "assistant-self_check.brief_purpose_fallback", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls,
				"rate": percent(fp.FailureRate), "fallback": fp.ActiveFallback,
			}))
		} else {
			out = append(out, i18n.T(lang, "assistant-self_check.brief_purpose_tripped", i18n.Args{
				"purpose": fp.Purpose, "failures": fp.Failures, "calls": fp.Calls,
				"rate": percent(fp.FailureRate), "state": selfcheck.CircuitLabel(lang, fp.CircuitState),
			}))
		}
		break
	}
	if st := rep.Hotspots.StalledTasks; !st.Unknown && st.Total > 0 {
		out = append(out, i18n.T(lang, "assistant-self_check.brief_stalled", i18n.Args{
			"total": st.Total, "parked": st.Parked, "needs_user": st.NeedsUser,
		}))
	}
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecStandingAuthBot {
			out = append(out, i18n.T(lang, "assistant-self_check.brief_bot_rule", i18n.Args{
				"channel":  "larkcli",
				"target":   rec.Target,
				"scenario": selfcheck.ScenarioLabel(lang, rec.Scenario),
				"count":    rec.Count,
				"hours":    rep.WindowHours,
			}))
			break
		}
	}
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecAutoReviewBlocked {
			if s.hub == nil {
				break
			}
			cfg := s.reviewConfig(ctx)
			mode := cfg.PermissionMode()
			if !cfg.On() || mode == proto.ModeBypass {
				break
			}
			out = append(out, i18n.T(lang, "assistant-self_check.brief_auto_review_blocked", i18n.Args{
				"count": rec.Count,
				"mode":  mode,
				"hours": rep.WindowHours,
			}))
			break
		}
	}
	return out
}

// selfCheckRoutes registers GET /api/v1/assistant/self-check (full credentials only).
func (s *Service) selfCheckRoutes() {
	s.handle("GET /api/v1/assistant/self-check", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		hours := selfCheckDefaultHours
		if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > selfCheckMaxHours {
				apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-north_star.bad_query"))
				return
			}
			hours = n
		}
		var lang i18n.Lang
		if rawLang := strings.TrimSpace(r.URL.Query().Get("lang")); rawLang != "" {
			lang = i18n.Match(rawLang)
		}
		if lang == "" && s.hub != nil {
			lang = s.models().RequestCtxLang(r.Context())
		}
		rep := s.selfCheckAt(r.Context(), time.Now(), zoneOf(selfCheckSettings(r.Context(), s).Timezone), lang, hours)
		apierr.WriteJSON(w, rep)
	})
}
