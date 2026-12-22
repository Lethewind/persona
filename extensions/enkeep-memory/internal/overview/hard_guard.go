package overview

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// hardSourceRank returns the authority precedence for allowlisted HardSource values:
// user_confirmed > seed_hard > legacy_grandfathered. Unknown or empty values return 0.
func hardSourceRank(src string) int {
	switch strings.TrimSpace(src) {
	case HardSourceUserConfirmed:
		return 3
	case HardSourceSeedHard:
		return 2
	case HardSourceLegacyGrandfathered:
		return 1
	default:
		return 0
	}
}

// mergeHardSource preserves the stronger allowlisted HardSource authority on keep when merging x into keep.
func mergeHardSource(keep, x *Pattern) {
	if keep == nil || x == nil {
		return
	}
	if hardSourceRank(x.HardSource) > hardSourceRank(keep.HardSource) {
		keep.HardSource = x.HardSource
	}
	if hardSourceRank(keep.HardSource) > 0 {
		keep.Hard = true
		keep.Rooted = true
	}
}

func clonePattern(p *Pattern) *Pattern {
	if p == nil {
		return nil
	}
	b, err := json.Marshal(p)
	if err != nil {
		cp := *p
		return &cp
	}
	var cp Pattern
	if err := json.Unmarshal(b, &cp); err != nil {
		cp = *p
	}
	return &cp
}

// applyHardGuard enforces hard-pattern invariants before Holder.Update persists next.
// Patterns whose ID is in allowedIDs (non-nil ONLY from UpdateExplicitUser) are exempted
// and logged with op="explicit_user_update"; ALL other patterns with prev.HardSource != ""
// are guarded:
//   - restores Hard=true, HardSource=prev.HardSource, Kind=prev.Kind, Rooted=true if stripped;
//   - restores Lifecycle & Withdrawn if demoted out of Used() (including gone()/candidate/drifting-retire/era_closed/merged);
//   - restores Text if overwritten by automatic background rewrite.
//
// Emits one text-free entry.FormatHardAuditLog line per guarded pattern.
func applyHardGuard(prev, next *State, allowedIDs map[string]bool, logf func(string, ...any)) (guarded int) {
	return applyHardGuardWithActor(prev, next, "", allowedIDs, logf)
}

func applyHardGuardWithActor(prev, next *State, actor string, allowedIDs map[string]bool, logf func(string, ...any)) (guarded int) {
	if prev == nil || next == nil || len(prev.Patterns) == 0 {
		return 0
	}
	if next.Patterns == nil {
		next.Patterns = map[string]*Pattern{}
	}
	ids := make([]string, 0, len(prev.Patterns))
	for id, pp := range prev.Patterns {
		if pp != nil && pp.HardSource != HardSourceNone {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	emit := func(ev entry.HardAuditEvent) {
		if logf != nil {
			logf("%s", entry.FormatHardAuditLog(ev))
		}
	}
	for _, id := range ids {
		pp := prev.Patterns[id]
		np := next.Patterns[id]
		if allowedIDs != nil && allowedIDs[id] {
			if np != nil && pp.Hard == np.Hard && pp.HardSource == np.HardSource && pp.KindOf() == np.KindOf() &&
				pp.Rooted == np.Rooted && pp.Lifecycle == np.Lifecycle && pp.Text == np.Text &&
				pp.Exception == np.Exception && slices.Equal(pp.Poles, np.Poles) {
				continue
			}
			toLC := "deleted"
			hardAfter := false
			if np != nil {
				toLC = np.Lifecycle
				hardAfter = np.Hard
			}
			reason := strings.TrimSpace(actor)
			if reason == "" {
				reason = "explicit_user"
			}
			emit(entry.HardAuditEvent{
				Layer:      "overview",
				ID:         id,
				Op:         "explicit_user_update",
				From:       pp.Lifecycle,
				To:         toLC,
				HardBefore: pp.Hard,
				HardAfter:  hardAfter,
				Reason:     reason,
			})
			continue
		}
		if np == nil {
			restored := clonePattern(pp)
			restored.Hard = true
			restored.Rooted = true
			next.Patterns[id] = restored
			guarded++
			emit(entry.HardAuditEvent{
				Layer:      "overview",
				ID:         id,
				Op:         "hard_guard_blocked",
				From:       pp.Lifecycle,
				To:         "deleted",
				HardBefore: pp.Hard,
				HardAfter:  true,
				Reason:     "deleted",
			})
			continue
		}
		origLC := np.Lifecycle
		var reasons []string
		if !np.Hard {
			np.Hard = true
			reasons = append(reasons, "hard_stripped")
		}
		if hardSourceRank(np.HardSource) < hardSourceRank(pp.HardSource) || (hardSourceRank(pp.HardSource) > 0 && hardSourceRank(np.HardSource) == 0) {
			np.HardSource = pp.HardSource
			reasons = append(reasons, "hard_source_downgraded")
		}
		if np.KindOf() != pp.KindOf() {
			np.Kind = pp.KindOf()
			if pp.Kind == "" {
				np.Facet = pp.Facet
			}
			reasons = append(reasons, "kind_changed")
		}
		if !np.Rooted {
			np.Rooted = true
			reasons = append(reasons, "rooted_stripped")
		}
		if pp.Used() && !np.Used() {
			np.Lifecycle = pp.Lifecycle
			np.Withdrawn = pp.Withdrawn
			np.Gate = pp.Gate
			np.Reason = pp.Reason
			np.DriftMonths = pp.DriftMonths
			reasons = append(reasons, "lifecycle_demoted")
		}
		if np.Text != pp.Text {
			np.Text = pp.Text
			reasons = append(reasons, "text_overwritten")
		}
		if np.Exception != pp.Exception {
			np.Exception = pp.Exception
			reasons = append(reasons, "exception_overwritten")
		}
		if !slices.Equal(np.Poles, pp.Poles) {
			np.Poles = slices.Clone(pp.Poles)
			reasons = append(reasons, "poles_overwritten")
		}
		if len(reasons) > 0 {
			guarded++
			emit(entry.HardAuditEvent{
				Layer:      "overview",
				ID:         id,
				Op:         "hard_guard_blocked",
				From:       pp.Lifecycle,
				To:         origLC,
				HardBefore: pp.Hard,
				HardAfter:  np.Hard,
				Reason:     strings.Join(reasons, ","),
			})
		}
	}
	return guarded
}
