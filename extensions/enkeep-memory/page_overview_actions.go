package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const overviewProvenancePrefix = "overview:"

type overviewLedgerSyncResult struct {
	RuleID           string
	Changed          bool
	Revived          bool
	TombstoneCleared bool
	EvidenceIDs      []string
	Text             string
}

// overviewAction handles explicit user hard/unhard toggles on the periodic overview page.
// Every overview mutation goes through Holder.UpdateExplicitUser scoped strictly to the single
// targeted pattern ID, and mirrors the transition to the corresponding overview:<id> ledger rule.
func (a *app) overviewAction(_ context.Context, _ *page, act string, _ map[string]string, t tr) (string, bool, error) {
	var verb, id string
	switch {
	case strings.HasPrefix(act, "overview:hard:"):
		verb = "hard"
		id = strings.TrimSpace(strings.TrimPrefix(act, "overview:hard:"))
	case strings.HasPrefix(act, "overview:unhard:"):
		verb = "unhard"
		id = strings.TrimSpace(strings.TrimPrefix(act, "overview:unhard:"))
	default:
		return "", false, nil
	}
	if id == "" {
		return "", true, fmt.Errorf("%s", t.s("找不到这条总览契约", "overview contract not found"))
	}
	if a.ov == nil {
		return "", true, fmt.Errorf("%s", t.s("总览状态未就绪", "overview state unavailable"))
	}

	wantHard := verb == "hard"
	actor := "user_unhard"
	op := "user_unhard"
	if wantHard {
		actor = "user_mark_hard"
		op = "user_mark_hard"
	}
	nowUTC := time.Now().UTC().Format(time.RFC3339)
	var (
		patSnap          *overview.Pattern
		lcBefore         string
		hardBefore       bool
		rootedBefore     bool
		hardSourceBefore string
		updatedAtBefore  string
	)
	err := a.ov.UpdateExplicitUser(actor, []string{id}, func(osState *overview.State) (bool, error) {
		p := osState.Patterns[id]
		if p == nil || p.Lifecycle == overview.Retired {
			return false, fmt.Errorf("%s", t.s("找不到这条总览契约", "overview contract not found"))
		}
		if wantHard && (!p.Used() || p.KindOf() != overview.KindContract) {
			return false, fmt.Errorf("%s", t.s("只有正在使用的要求可以设为必须遵守", "only active requirements can be marked required"))
		}
		lcBefore = p.Lifecycle
		hardBefore = p.Hard
		rootedBefore = p.Rooted
		hardSourceBefore = p.HardSource
		updatedAtBefore = p.UpdatedAt
		if wantHard {
			p.Hard = true
			p.Rooted = true
			p.HardSource = overview.HardSourceUserConfirmed
		} else {
			p.Hard = false
			p.HardSource = overview.HardSourceNone
		}
		p.UpdatedAt = nowUTC
		cp := *p
		cp.EvidenceIDs = slices.Clone(p.EvidenceIDs)
		cp.Categories = slices.Clone(p.Categories)
		cp.Subjects = slices.Clone(p.Subjects)
		cp.Poles = slices.Clone(p.Poles)
		patSnap = &cp
		return true, nil
	})
	if err != nil {
		return "", true, err
	}

	var syncRes overviewLedgerSyncResult
	today := a.localDay()
	if h := a.ensureLedger(); h != nil && patSnap != nil {
		var lerr error
		if rerr := h.Reload(); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			lerr = rerr
		} else {
			lerr = h.Update(func(ls *ledger.State) (bool, error) {
				syncRes = syncOverviewHardToLedger(ls, patSnap, wantHard, today)
				return syncRes.Changed, nil
			})
		}
		if lerr != nil {
			rbErr := a.ov.UpdateExplicitUser(actor+"_rollback", []string{id}, func(osState *overview.State) (bool, error) {
				p := osState.Patterns[id]
				if p == nil {
					return false, nil
				}
				p.Hard = hardBefore
				p.Rooted = rootedBefore
				p.HardSource = hardSourceBefore
				p.UpdatedAt = updatedAtBefore
				return true, nil
			})
			if rbErr != nil {
				log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
					Layer:      "overview",
					ID:         id,
					Op:         op + "_rollback_failed",
					From:       lcBefore,
					To:         patSnap.Lifecycle,
					HardBefore: hardBefore,
					HardAfter:  patSnap.Hard,
					Reason:     "ledger_sync_and_overview_rollback_failed",
				}))
				a.invalidateMemoryCaches("rule_update")
				return "", true, fmt.Errorf("ledger sync failed (%w); overview rollback failed (%v)", lerr, rbErr)
			}
			log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
				Layer:      "overview",
				ID:         id,
				Op:         op + "_rolled_back",
				From:       patSnap.Lifecycle,
				To:         lcBefore,
				HardBefore: patSnap.Hard,
				HardAfter:  hardBefore,
				Reason:     "ledger_sync_failed",
			}))
			a.invalidateMemoryCaches("rule_update")
			return "", true, lerr
		}
	}

	if syncRes.Revived || syncRes.TombstoneCleared {
		_ = a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
			return pt.RemoveLineageTombstone(syncRes.RuleID, syncRes.EvidenceIDs, syncRes.Text) > 0, nil
		})
	}

	log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
		Layer:      "overview",
		ID:         id,
		Op:         op,
		From:       lcBefore,
		To:         patSnap.Lifecycle,
		HardBefore: hardBefore,
		HardAfter:  patSnap.Hard,
		Reason:     actor,
	}))

	a.invalidateMemoryCaches("rule_update")
	a.warmMemoryPoolAsync()
	if wantHard {
		return t.s("已设为必须遵守，并同步到助手规则", "Marked required and synced to the rules"), true, nil
	}
	return t.s("已取消必须遵守，仍保留日常使用", "Removed required status; the requirement stays active"), true, nil
}

// findOverviewLedgerRule locates an existing unmerged ledger rule carrying Provenance == "overview:" + patternID.
// When multiple rules share the provenance, the lowest canonical ID is returned deterministically.
func findOverviewLedgerRule(ls *ledger.State, patternID string) *ledger.LedgerRule {
	if ls == nil || strings.TrimSpace(patternID) == "" {
		return nil
	}
	wantProv := overviewProvenancePrefix + strings.TrimSpace(patternID)
	var liveMatch, retiredMatch *ledger.LedgerRule
	for _, r := range ls.Rules {
		if r == nil || r.Provenance != wantProv {
			continue
		}
		resolved := ls.Resolve(r.ID)
		if resolved == nil {
			continue
		}
		if resolved.Status != ledger.StatusRetired {
			if liveMatch == nil || resolved.ID < liveMatch.ID {
				liveMatch = resolved
			}
		} else {
			if retiredMatch == nil || resolved.ID < retiredMatch.ID {
				retiredMatch = resolved
			}
		}
	}
	if liveMatch != nil {
		return liveMatch
	}
	return retiredMatch
}

// syncOverviewHardToLedger mirrors an explicit user mark-hard or unhard action on an overview pattern
// into the ledger state by reusing or creating the rule with Provenance == "overview:" + p.ID.
// New KindRule records keep Categories and OriginSpace empty to uphold payload-first sensitivity isolation.
func syncOverviewHardToLedger(ls *ledger.State, p *overview.Pattern, wantHard bool, today string) overviewLedgerSyncResult {
	var res overviewLedgerSyncResult
	if ls == nil || p == nil || strings.TrimSpace(p.ID) == "" {
		return res
	}
	if ls.Rules == nil {
		ls.Rules = map[string]*ledger.LedgerRule{}
	}
	prov := overviewProvenancePrefix + p.ID
	r := findOverviewLedgerRule(ls, p.ID)
	if !wantHard {
		if r == nil || r.Status != ledger.StatusHard {
			return res
		}
		res.RuleID = r.ID
		res.EvidenceIDs = r.BaseEvidenceIDs()
		res.Text = r.EffectiveText()
		res.Changed = ls.StepDownHard(r.ID, today)
		return res
	}

	wasRetired := false
	created := false
	var retiredEvIDs []string
	if r == nil {
		text := strings.TrimSpace(p.Text)
		if text == "" {
			return res
		}
		ruleID := ledger.RuleID(ledger.KindRule, "global", text)
		if existing := ls.Resolve(ruleID); existing != nil && existing.Status != ledger.StatusRetired {
			r = existing
			if r.Provenance == "" {
				r.Provenance = prov
			}
		} else {
			if existing != nil && existing.Status == ledger.StatusRetired {
				wasRetired = true
				retiredEvIDs = existing.BaseEvidenceIDs()
			}
			firstSeen := dayPart(p.Created, today)
			lastEv := dayPart(p.LastEvidence, firstSeen)
			var poles []ledger.Pole
			for _, pole := range p.Poles {
				poles = append(poles, ledger.Pole{When: pole.When, Choice: pole.Choice})
			}
			r = &ledger.LedgerRule{
				ID:             ruleID,
				Kind:           ledger.KindRule,
				Scope:          "global",
				Polarity:       ledger.NormalizePolarity(p.Polarity),
				Text:           text,
				Exception:      strings.TrimSpace(p.Exception),
				Poles:          poles,
				Status:         ledger.StatusActive,
				Origin:         ledger.OriginOverviewSynth,
				ConfirmedBy:    "user",
				ConfirmedAt:    today,
				EvidenceIDs:    slices.Clone(p.EvidenceIDs),
				EvidenceCount:  len(p.EvidenceIDs),
				Subjects:       slices.Clone(p.Subjects),
				FirstSeen:      firstSeen,
				LastEvidenceAt: lastEv,
				Provenance:     prov,
			}
			ls.Rules[r.ID] = r
			created = true
		}
	} else if r.Status == ledger.StatusRetired {
		wasRetired = true
		r.Status = ledger.StatusActive
	}

	evIDs := r.BaseEvidenceIDs()
	for _, eid := range retiredEvIDs {
		if !slices.Contains(evIDs, eid) {
			evIDs = append(evIDs, eid)
		}
	}
	removed := ls.RemoveLineageTombstone(r.ID, evIDs)
	res.RuleID = r.ID
	res.EvidenceIDs = evIDs
	res.Text = r.EffectiveText()
	res.Revived = wasRetired
	res.TombstoneCleared = removed > 0

	if !created && !wasRetired && removed == 0 &&
		r.Status == ledger.StatusHard && r.HardReason == ledger.HardUserConfirmed && r.ConfirmedBy == "user" {
		return res
	}
	r.ConfirmedBy = "user"
	promoted := ls.PromoteHard(r.ID, ledger.HardUserConfirmed, today)
	res.Changed = created || wasRetired || removed > 0 || promoted
	return res
}

func dayPart(s, fallback string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 10 {
		return s[:10]
	}
	return fallback
}
