package store

import (
	"regexp"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
)

// CurrentSessionBackfillVersion is the independent SeenSessions backfill
// schema version stored on State.SessionBackfillVersion (never mutates State.Version).
const CurrentSessionBackfillVersion = 1

var backfillScheduledTitleRe = regexp.MustCompile(`(?i)\bcron\b|\bscheduled\s+(job|task|run|patrol|export)\b|定时(任务|巡检|导出|拉取|同步|汇总|播报|推送)|每日(导出|巡检|拉取|同步|汇总|用量)`)

// SessionBackfillObservation carries optional per-session platform or replay
// evidence supplied to BackfillSeenSessions. All fields are optional.
type SessionBackfillObservation struct {
	HasAuthoritativeOrigin bool               `json:"has_authoritative_origin,omitempty"`
	StartedByPersona       bool               `json:"started_by_persona,omitempty"`
	FirstMsgOrigin         string             `json:"first_msg_origin,omitempty"` // "user" | "notice"
	FirstMsgRelay          string             `json:"first_msg_relay,omitempty"`  // "persona_strong" | "persona_weak"
	FirstMsgText           string             `json:"first_msg_text,omitempty"`   // never echoed in reports/audits
	Cwd                    string             `json:"cwd,omitempty"`
	SuggestedClass         entry.SessionClass `json:"suggested_class,omitempty"`
	ExplicitOverride       bool               `json:"explicit_override,omitempty"`
	ExplicitClass          entry.SessionClass `json:"explicit_class,omitempty"`
	ExplicitByPersona      bool               `json:"explicit_by_persona,omitempty"`
	ExplicitReason         string             `json:"explicit_reason,omitempty"`
}

// SessionBackfillOptions controls BackfillSeenSessions.
type SessionBackfillOptions struct {
	DryRun       bool
	Observations map[string]SessionBackfillObservation // keyed by SeenSessions key ("<machine>/<session>")
	// RevokeUnverifiedDirectHuman, when true, clears legacy SessionClass=="direct_human"
	// rows on enkeep.ses_* sessions that have no recorded reason or first-message origin.
	RevokeUnverifiedDirectHuman bool
}

// SessionBackfillAudit is a strictly content-free audit row (no quote, title,
// cwd, or message body) emitted whenever a SeenSession's class or ByPersona changes.
type SessionBackfillAudit struct {
	SessionID    string             `json:"session_id"`
	OldClass     entry.SessionClass `json:"old_class,omitempty"`
	NewClass     entry.SessionClass `json:"new_class,omitempty"`
	OldByPersona bool               `json:"old_by_persona,omitempty"`
	NewByPersona bool               `json:"new_by_persona,omitempty"`
	Reason       string             `json:"reason"`
}

// SessionBackfillReport summarizes one historical SeenSessions backfill pass without
// exposing any user content, titles, paths, or message bodies.
type SessionBackfillReport struct {
	DryRun             bool                   `json:"dry_run"`
	VersionFrom        int                    `json:"version_from"`
	VersionTo          int                    `json:"version_to"`
	Scanned            int                    `json:"scanned"`
	Updated            int                    `json:"updated"`
	CorrectedFromValid int                    `json:"corrected_from_valid"` // sessions that already held a valid SessionClass and were corrected
	ByTransition       map[string]int         `json:"by_transition,omitempty"`
	ByReason           map[string]int         `json:"by_reason,omitempty"`
	Audits             []SessionBackfillAudit `json:"audits,omitempty"`
	OwnerQuotesDefault entry.OwnerQuoteCounts `json:"owner_quotes_default"`
	OwnerQuotesStrict  entry.OwnerQuoteCounts `json:"owner_quotes_strict"`
}

// BackfillSeenSessions runs the historical session-level backfill over
// st.SeenSessions.
//
// Invariants:
//   - NEVER mutates st.Entries or any entry.Evidence row.
//   - NEVER bumps st.Version (only updates st.SessionBackfillVersion when !DryRun).
//   - CAN correct sessions that already hold a valid but mislabeled SessionClass
//     (for example legacy migrate_v05 "direct_human" sessions backed by strong
//     automated signals, or false "dispatched_task" rows revoked by authoritative
//     platform origin or explicit override).
//   - Strictly idempotent and dry-run safe (zero state mutation when DryRun==true).
//   - Content-free report and audits (zero quotes, titles, or bodies).
func BackfillSeenSessions(st *State, opts SessionBackfillOptions) SessionBackfillReport {
	rep := SessionBackfillReport{
		DryRun:       opts.DryRun,
		ByTransition: map[string]int{},
		ByReason:     map[string]int{},
	}
	if st == nil {
		return rep
	}
	rep.VersionFrom = st.SessionBackfillVersion
	rep.VersionTo = st.SessionBackfillVersion

	// Operate on a shadow copy of SeenSessions during dry-run so we can compute
	// exact post-backfill bucketed owner-quote counts without mutating st.
	workSessions := st.SeenSessions
	if opts.DryRun {
		workSessions = make(map[string]*SeenSession, len(st.SeenSessions))
		for k, v := range st.SeenSessions {
			if v != nil {
				cp := *v
				workSessions[k] = &cp
			}
		}
	}

	keys := make([]string, 0, len(workSessions))
	for k := range workSessions {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, sid := range keys {
		ss := workSessions[sid]
		if ss == nil {
			continue
		}
		rep.Scanned++
		obs := opts.Observations[sid]
		old := *ss
		changed, reason := applySessionBackfillOne(sid, ss, obs, opts.RevokeUnverifiedDirectHuman)
		if !changed {
			continue
		}
		rep.Updated++
		if old.SessionClass.Valid() && old.SessionClass != ss.SessionClass {
			rep.CorrectedFromValid++
		}
		trans := sessionClassLabel(old.SessionClass) + "->" + sessionClassLabel(ss.SessionClass)
		rep.ByTransition[trans]++
		if reason != "" {
			rep.ByReason[reason]++
		}
		if old.SessionClass != ss.SessionClass || old.ByPersona != ss.ByPersona {
			rep.Audits = append(rep.Audits, SessionBackfillAudit{
				SessionID:    sid,
				OldClass:     old.SessionClass,
				NewClass:     ss.SessionClass,
				OldByPersona: old.ByPersona,
				NewByPersona: ss.ByPersona,
				Reason:       reason,
			})
		}
	}

	if !opts.DryRun && st.SessionBackfillVersion < CurrentSessionBackfillVersion {
		st.SessionBackfillVersion = CurrentSessionBackfillVersion
	}
	if opts.DryRun {
		if rep.VersionTo < CurrentSessionBackfillVersion {
			rep.VersionTo = CurrentSessionBackfillVersion
		}
	} else {
		rep.VersionTo = st.SessionBackfillVersion
	}

	// Compute bucketed owner-quote counts over live entries using the post-backfill SeenSessions view.
	view := &State{SeenSessions: workSessions}
	rep.OwnerQuotesDefault, rep.OwnerQuotesStrict = countStateOwnerQuotes(st, view.QuoteHintLookup())

	if len(rep.ByTransition) == 0 {
		rep.ByTransition = nil
	}
	if len(rep.ByReason) == 0 {
		rep.ByReason = nil
	}
	return rep
}

func sessionClassLabel(c entry.SessionClass) string {
	if c == "" {
		return "unclassified"
	}
	return string(c)
}

func isExplicitOverrideBackfillReason(reason string) bool {
	r := strings.TrimSpace(reason)
	return r == "explicit_override" || strings.HasPrefix(r, "explicit_override:")
}

func isProtectedBackfillReason(reason string) bool {
	r := strings.TrimSpace(reason)
	return isExplicitOverrideBackfillReason(r) || r == "platform_started_by_persona_false_user_first"
}

func normalizeBackfillOverrideReason(reason string) string {
	r := strings.TrimSpace(reason)
	if r == "" || r == "explicit_override" {
		return "explicit_override"
	}
	if strings.HasPrefix(r, "explicit_override:") {
		return r
	}
	return "explicit_override:" + r
}

func applySessionBackfillOne(sid string, ss *SeenSession, obs SessionBackfillObservation, revokeUnverified bool) (bool, string) {
	before := *ss
	prevProtected := isProtectedBackfillReason(before.SessionClassReason)
	prevProtectedHuman := prevProtected && !before.ByPersona &&
		before.SessionClass != entry.SessionDispatchedTask &&
		before.SessionClass != entry.SessionScheduled

	// 1. Copy observational metadata (cwd, first_msg_origin, first_msg_relay) when supplied.
	if cwd := strings.TrimSpace(obs.Cwd); cwd != "" && ss.Cwd == "" {
		ss.Cwd = cwd
	}
	obsOrigin := strings.TrimSpace(obs.FirstMsgOrigin)
	hasFirstText := strings.TrimSpace(obs.FirstMsgText) != ""
	obsRelay := strings.TrimSpace(obs.FirstMsgRelay)
	if obsRelay == "" && hasFirstText {
		obsRelay = relay.FirstMsgRelayTag(obs.FirstMsgText)
	}
	if !prevProtectedHuman || obs.ExplicitOverride {
		if obsOrigin != "" && (ss.FirstMsgOrigin == "" || hasFirstText || obs.HasAuthoritativeOrigin || obs.ExplicitOverride) {
			ss.FirstMsgOrigin = obsOrigin
		}
		if hasFirstText {
			// Fresh first-message text observed: allow RelayNone ("") to clear a stale FirstMsgRelay.
			ss.FirstMsgRelay = obsRelay
		} else if obsRelay != "" && (ss.FirstMsgRelay == "" || (obsRelay == relay.RelayPersonaStrong && ss.FirstMsgRelay != relay.RelayPersonaStrong)) {
			ss.FirstMsgRelay = obsRelay
		}
	}

	effOrigin := strings.ToLower(strings.TrimSpace(ss.FirstMsgOrigin))
	if obsOrigin != "" {
		effOrigin = strings.ToLower(obsOrigin)
	}
	effRelay := strings.ToLower(strings.TrimSpace(ss.FirstMsgRelay))
	if hasFirstText || obsRelay != "" {
		effRelay = strings.ToLower(obsRelay)
	}

	var reason string

	// 2. Explicit operator/supervisor override always wins (correction exit 1).
	if obs.ExplicitOverride {
		reason = normalizeBackfillOverrideReason(obs.ExplicitReason)
		ss.SessionClass = obs.ExplicitClass
		ss.ByPersona = obs.ExplicitByPersona
		ss.SessionClassReason = reason
		// Clear stale automated first-message markers when overriding to a non-automated human class.
		if !ss.ByPersona && ss.SessionClass != entry.SessionDispatchedTask && ss.SessionClass != entry.SessionScheduled {
			if strings.EqualFold(strings.TrimSpace(ss.FirstMsgOrigin), "notice") {
				ss.FirstMsgOrigin = ""
			}
			if r := strings.ToLower(strings.TrimSpace(ss.FirstMsgRelay)); r == relay.RelayPersonaStrong || r == relay.Persona {
				ss.FirstMsgRelay = ""
			}
		}
		return *ss != before, reason
	}

	// 3. Authoritative platform origin started_by_persona=false + user first message
	// without a strong Persona relay revokes false dispatched/ByPersona (correction exit 2),
	// unless the session was explicitly overridden by an operator/supervisor.
	if !isExplicitOverrideBackfillReason(before.SessionClassReason) &&
		obs.HasAuthoritativeOrigin && !obs.StartedByPersona &&
		effOrigin == "user" && effRelay != relay.RelayPersonaStrong && effRelay != relay.Persona {
		hadAutomatedSignal := before.ByPersona ||
			before.SessionClass == entry.SessionDispatchedTask ||
			strings.EqualFold(strings.TrimSpace(before.FirstMsgOrigin), "notice") ||
			strings.EqualFold(strings.TrimSpace(before.FirstMsgRelay), relay.RelayPersonaStrong) ||
			strings.EqualFold(strings.TrimSpace(before.FirstMsgRelay), relay.Persona)
		if hadAutomatedSignal {
			ss.ByPersona = false
			ss.FirstMsgOrigin = "user"
			if r := strings.ToLower(strings.TrimSpace(ss.FirstMsgRelay)); r == relay.RelayPersonaStrong || r == relay.Persona {
				ss.FirstMsgRelay = ""
			}
			newCls := obs.SuggestedClass
			if newCls == entry.SessionDispatchedTask {
				newCls = ""
			}
			ss.SessionClass = newCls
			reason = "platform_started_by_persona_false_user_first"
			ss.SessionClassReason = reason
			return *ss != before, reason
		}
	}

	// Protected corrected sessions must not be reverted by subsequent non-override strong signals.
	if prevProtected {
		ss.ByPersona = before.ByPersona
		ss.SessionClass = before.SessionClass
		ss.SessionClassReason = before.SessionClassReason
		if prevProtectedHuman {
			ss.FirstMsgOrigin = before.FirstMsgOrigin
			ss.FirstMsgRelay = before.FirstMsgRelay
		}
		if *ss == before {
			return false, ""
		}
		return true, "metadata_enriched"
	}

	// 4. Strong automated signals override even previously valid SessionClass (e.g. mislabeled direct_human).
	switch {
	case backfillScheduledTitleRe.MatchString(strings.TrimSpace(ss.Title)):
		if ss.SessionClass != entry.SessionScheduled || ss.SessionClassReason == "" {
			ss.SessionClass = entry.SessionScheduled
			reason = "scheduled_title"
			ss.SessionClassReason = reason
		}
	case obs.HasAuthoritativeOrigin && obs.StartedByPersona:
		ss.ByPersona = true
		if ss.SessionClass != entry.SessionScheduled {
			if ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason == "" {
				ss.SessionClass = entry.SessionDispatchedTask
				reason = "platform_registry"
				ss.SessionClassReason = reason
			}
		}
	case ss.ByPersona:
		if ss.SessionClass != entry.SessionScheduled {
			if ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason == "" {
				ss.SessionClass = entry.SessionDispatchedTask
				reason = "by_persona"
				ss.SessionClassReason = reason
			}
		}
	case effOrigin == "notice":
		if ss.SessionClass != entry.SessionScheduled {
			if ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason == "" {
				ss.SessionClass = entry.SessionDispatchedTask
				reason = "first_msg_notice"
				ss.SessionClassReason = reason
			}
		}
	case effRelay == relay.RelayPersonaStrong || effRelay == relay.Persona:
		if ss.SessionClass != entry.SessionScheduled {
			if ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason == "" {
				ss.SessionClass = entry.SessionDispatchedTask
				reason = "first_msg_relay_strong"
				ss.SessionClassReason = reason
			}
		}
	case revokeUnverified && ss.SessionClass == entry.SessionDirectHuman && ss.SessionClassReason == "" && effOrigin == "" &&
		strings.Contains(strings.ToLower(sid), "enkeep.ses_"):
		// Legacy unverified direct_human stamped by earlier migrate_v05 defaults on enkeep.ses_* -> revert to unclassified.
		ss.SessionClass = ""
		reason = "revoke_unverified_legacy_direct_human"
	}

	if *ss == before {
		return false, ""
	}
	if reason == "" {
		reason = "metadata_enriched"
	}
	return true, reason
}

func countStateOwnerQuotes(st *State, lookup entry.SessionHintLookup) (defCounts, strictCounts entry.OwnerQuoteCounts) {
	if st == nil {
		return
	}
	st.ForEachEntryEvidence(
		func(e *entry.Entry) bool { return e.Live() },
		func(_ *entry.Entry, evs []entry.Evidence) {
			for _, ev := range evs {
				hint := entry.LookupSessionHint(lookup, ev.Ref)
				defCounts.Add(entry.ClassifyOwnerQuote(ev, hint, entry.ProfileDefault))
				strictCounts.Add(entry.ClassifyOwnerQuote(ev, hint, entry.ProfileStrict))
			}
		},
	)
	return defCounts, strictCounts
}
