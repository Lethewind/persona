package models

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// Quota routing of a tier's candidates (docs/assistant/model-profiles.md "Quota routing"). Each candidate is read as
// a quota pool: the pool of a quota/1 document its usage source sent, else one derived from the usage windows the
// earlier headroom reads. The pool's state and routing score R (internal/assistant/quotaroute) then weigh on the
// candidate's measured efficiency:
//
//	Total = (T × (1 + β(1 − FP)) + κ·T/√(n+1)) × (1 + λ(1 − R/100))
//
// What it does with the answer depends on the setting's mode (quota_routing_settings.go): off does not compute it,
// shadow records it next to the earlier chooser's decision, on lets it decide for a tier that is not ordered.

const (
	// quotaAutoCandidatesMost bounds the unlimited pools' launchers an execution tier adds as candidates.
	quotaAutoCandidatesMost = 4
	// quotaRoutingBucketsMost bounds the buckets one candidate's routing detail lists.
	quotaRoutingBucketsMost = 20
	// quotaWaitUnknown is when a blocked candidate with no known recovery time is looked at again.
	quotaWaitUnknown = 15 * time.Minute
)

// Where a candidate's routing score was read from (candidateRouting.Source).
const (
	quotaSourceDocument = "quota/1" // a pool of a usage source's quota document
	quotaSourceWindows  = "windows" // derived from plain usage windows
	quotaSourceNone     = "none"    // nothing says anything about this candidate's quota
)

// tierRouting is what quota routing made of one tier decision (ModelRoutingDetail.Routing, and each candidate's
// routing on GET /api/v1/model-profiles/{id}/candidates).
type tierRouting struct {
	Mode  string `json:"mode"`
	Class string `json:"class"`
	// Decided: quota routing chose the candidate. False in shadow mode and for an ordered tier, where Index is only
	// what it would have chosen.
	Decided bool `json:"decided,omitempty"`
	// Index is the candidate quota routing chose, or would have; -1 when none (Reason says why).
	Index  int    `json:"index"`
	Reason string `json:"reason"`
	// EarlierIndex is the candidate the earlier chooser took, for comparing the two.
	EarlierIndex int                `json:"earlier_index"`
	Candidates   []candidateRouting `json:"candidates"`
}

// candidateRouting is one candidate as quota routing read it. It names pools and buckets by the ids their source
// gave them, never an account, a key or an address.
type candidateRouting struct {
	Index    int    `json:"index"`
	Launcher string `json:"launcher"`
	Model    string `json:"model,omitempty"`
	// Auto: an unlimited pool's launcher added for this decision, not one of the tier's own candidates.
	Auto         bool    `json:"auto,omitempty"`
	Source       string  `json:"source"`
	Pool         string  `json:"pool,omitempty"`
	State        string  `json:"state"`
	RoutingScore float64 `json:"routing_score"`
	// Total is the candidate's total score, lower is better; absent for one that was not ranked.
	Total   *float64 `json:"total,omitempty"`
	Reasons []string `json:"reasons,omitempty"`
	// RecoversAt is, for a blocked pool, when it may take work again; nil when not known.
	RecoversAt *time.Time      `json:"recovers_at,omitempty"`
	Buckets    []bucketRouting `json:"buckets,omitempty"`
	// GuardrailLevel and GuardrailWarning expose the source's coarse protection reading without account identifiers.
	GuardrailLevel   string `json:"guardrail_level,omitempty"`
	GuardrailWarning bool   `json:"guardrail_warning,omitempty"`
}

// bucketRouting is one account bucket of the candidate's pool. The remaining share, days and daily target are of the
// bucket's longest window that applies to the candidate's model.
type bucketRouting struct {
	Bucket         string   `json:"bucket"`
	State          string   `json:"state"`
	RoutingScore   float64  `json:"routing_score"`
	RemainingPct   *float64 `json:"remaining_pct,omitempty"`
	RemainingDays  *float64 `json:"remaining_days,omitempty"`
	DailyTargetPct *float64 `json:"daily_target_pct,omitempty"`
	Reasons        []string `json:"reasons,omitempty"`
}

// quotaSnapshot is one usage source's quota document, checked.
type quotaSnapshot struct {
	source, launcher string
	snap             quotaroute.Snapshot
	stale            bool
}

// quotaDocumentReader is the devices' optional read of the quota documents (devices.Devices.UsageQuotaDocuments).
type quotaDocumentReader interface {
	UsageQuotaDocuments() []devices.UsageQuotaDocument
}

// quotaSnapshots are the quota documents the usage sources last sent, checked and cut to size. A source whose
// document is not quota/1 is left out: its candidates are read from their usage windows.
func (c *Component) quotaSnapshots(now time.Time) []quotaSnapshot {
	// The optional read is asked of the physical devices: a wrapper around them promotes only the base methods.
	reader, ok := c.host.PhysicalDeviceLayer().(quotaDocumentReader)
	if !ok {
		return nil
	}
	var out []quotaSnapshot
	for _, doc := range reader.UsageQuotaDocuments() {
		if snap, ok := quotaroute.Parse(doc.Document(), doc.ReadAt()); ok {
			out = append(out, quotaSnapshot{source: doc.Source(), launcher: doc.Launcher(), snap: snap, stale: snap.Stale(now)})
		}
	}
	return out
}

// quotaPoolFor is the pool of a quota document that carries launcher's work on model. A document speaks only for
// launchers its source is bound to: the launcher whose gateway the source reads, or one whose gateway pool
// (GatewayPoolFor) is that source. A pool naming any other launcher is not believed for it, and neither is one when
// the launcher has no gateway pool or the pool names no source: two missing names are not a match.
func (c *Component) quotaPoolFor(ctx context.Context, snaps []quotaSnapshot, machine, launcher, model string) (quotaroute.Pool, quotaSnapshot, bool) {
	var bound *GatewayQuotaPool
	for _, s := range snaps {
		for _, pool := range s.snap.Pools() {
			if !pool.Serves(launcher, model) {
				continue
			}
			if s.launcher != launcher {
				if bound == nil {
					p, pooled := c.GatewayPoolFor(ctx, machine, launcher)
					if !pooled {
						p = GatewayQuotaPool{}
					}
					bound = &p
				}
				if bound.Source == "" || bound.Source != s.source {
					continue
				}
			}
			return pool, s, true
		}
	}
	return quotaroute.Pool{}, quotaSnapshot{}, false
}

// derivedQuotaPool builds a pool from the usage windows the earlier headroom reads for a candidate (sel), for a
// source that sent no quota document. The accounts, the windows that apply to the model and what makes a window
// readable are exactly the earlier headroom's, so the line at which a candidate is passed over stays where it was:
// a window is past its line when its use reaches 100 less the reserve, or the source's own protection line.
// Accounts are named by their position: a derived bucket never carries an account's id.
func derivedQuotaPool(sel headroomSelection, now time.Time, p quotaroute.Params) (pool quotaroute.Pool, stale bool) {
	seen := map[string]bool{}
	matched, old := 0, 0
	var accounts []quotaroute.SourceAccount
	for _, a := range sel.accounts {
		if canonicalHeadroomProvider(a.Provider) != sel.provider {
			continue
		}
		if key := cmp.Or(a.Ref, a.ID); key != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		matched++
		if accountStale(a, now) {
			old++
			continue
		}
		var windows []quotaroute.SourceWindow
		for _, w := range a.Windows {
			if !accountWindowForModel(a, w, sel.model) {
				continue
			}
			resetsAt := w.ResetsAt
			if resetsAt != nil && resetsAt.Unix() <= 0 {
				resetsAt = nil
			}
			// A reading past either end of the scale is the end of the scale: over 100 is used up, as the earlier
			// headroom takes it. One that is no number at all stays unreadable.
			used := min(max(w.UsedPercent, 0), 100)
			win := quotaroute.NewSourceWindow(usageWindowMinutes(w), used, resetsAt, w.ProtectPercent, w.Model, w.Exclusive && w.Model != "")
			if win.Readable(now, p) {
				windows = append(windows, win)
			}
		}
		// An account none of whose windows can be read says nothing, as it adds nothing to the earlier headroom.
		if len(windows) > 0 {
			accounts = append(accounts, quotaroute.NewSourceAccount(a.Plan, windows).WithCreditsAvailable(a.CreditsAvailable))
		}
	}
	return quotaroute.Derive(sel.provider, accounts), matched > 0 && old == matched
}

// matchEveryModelBucket is the model matcher for a derived pool: its windows were already chosen for the model.
func matchEveryModelBucket([]string, string) bool { return true }

// candidateQuota scores one candidate's quota: its pool in a quota document, else the pool derived from its usage
// windows, else what the earlier headroom knows from a gateway's account list or capacity (no room there is blocked;
// room, or nothing known, competes at the base score).
func (c *Component) candidateQuota(ctx context.Context, in TierRankInput, cand TierCandidate, check TierCandidateCheck,
	snaps []quotaSnapshot, accounts []proto.UsageAccount, cfg quotaroute.Config, now time.Time) (quotaroute.PoolScore, string) {
	query := quotaroute.NewQuery(now, cand.Model, in.QuotaClass, cfg.Params()).ForWorkload(in.workloadClass())
	if pool, snap, ok := c.quotaPoolFor(ctx, snaps, in.Machine, cand.Launcher, cand.Model); ok {
		query = query.WithGuardrails(snap.snap.Guardrails()).WithModelGuardrails(snap.snap.ModelGuardrails())
		return quotaroute.ScorePool(pool, query.Aged(snap.stale)), quotaSourceDocument
	}
	// The launcher with the identity the computer reported for it, as the earlier headroom reads it: a computer's
	// own subscription accounts are matched by the launcher's quota scope and source, not by its name alone.
	target := check.target
	target.Name, target.Agent = cand.Launcher, check.agent
	if sel, ok := c.headroomSelectionFor(ctx, accounts, in.Machine, target, cand.Model); ok {
		pool, stale := derivedQuotaPool(sel, now, cfg.Params())
		if pool.Buckets() > 0 || stale {
			return quotaroute.ScorePool(pool, query.Aged(stale).MatchedBy(matchEveryModelBucket)), quotaSourceWindows
		}
	}
	if h := check.headroom; h.Known && h.H <= 0 {
		return quotaroute.SpentScore(h.RecoversAt), quotaSourceNone
	}
	return quotaroute.UnreadScore(cfg.Params(), check.headroom.Stale), quotaSourceNone
}

// autoQuotaCandidate is a launcher of an unlimited pool that an execution tier may add as a candidate.
type autoQuotaCandidate struct {
	launcher, pool string
}

// autoQuotaCandidates are the launchers of fresh, healthy unlimited pools that a tier of this class and policy may
// add to list: none for a judgment or an ordered tier, none when the setting turns it off, none already listed, at
// most quotaAutoCandidatesMost. Whether a launcher can start on the computer is judged like any other candidate's.
func (c *Component) autoQuotaCandidates(ctx context.Context, cfg quotaroute.Config, class, policy, machine, workload string, list []TierCandidate, now time.Time) []autoQuotaCandidate {
	if cfg.Mode() == quotaroute.ModeOff || !cfg.AutoIncludeUnlimited() || class != quotaroute.ClassExecution ||
		policy == CandidatePolicyOrdered || machine == "" {
		return nil
	}
	var out []autoQuotaCandidate
	for _, s := range c.quotaSnapshots(now) {
		if s.stale {
			continue
		}
		query := quotaroute.NewQuery(now, "", class, cfg.Params()).ForWorkload(workload).
			WithGuardrails(s.snap.Guardrails()).WithModelGuardrails(s.snap.ModelGuardrails())
		for _, pool := range s.snap.Pools() {
			if !pool.Unlimited() || !pool.Healthy() {
				continue
			}
			// A pool none of whose accounts can take work now (all cooling down or not scheduled) adds nothing.
			if quotaroute.ScorePool(pool, query).State() == quotaroute.StateBlocked {
				continue
			}
			for _, launcher := range pool.Launchers() {
				if len(out) >= quotaAutoCandidatesMost {
					return out
				}
				if slices.ContainsFunc(list, func(t TierCandidate) bool { return t.Launcher == launcher }) ||
					slices.ContainsFunc(out, func(a autoQuotaCandidate) bool { return a.launcher == launcher }) {
					continue
				}
				if found, _, ok := c.quotaPoolFor(ctx, []quotaSnapshot{s}, machine, launcher, ""); !ok || found.ID() != pool.ID() {
					continue // the source is not bound to this launcher, or the pool serves only named models
				}
				out = append(out, autoQuotaCandidate{launcher: launcher, pool: pool.ID()})
			}
		}
	}
	return out
}

// routeTier is quota routing's reading of a tier decision: every candidate's pool score and total, and the candidate
// it chooses. inputs are the candidates as the earlier chooser saw them (ScoreInput), in the same order as in.List
// followed by in.shadowAuto; prior is the tier's pooled efficiency.
func (c *Component) routeTier(ctx context.Context, in TierRankInput, inputs []ScoreInput, prior CandidateStats, cfg quotaroute.Config, now time.Time) (*tierRouting, quotaroute.Ranking) {
	tPrior, fpPrior := scorePriorMinutes, scorePriorPass
	if prior.N > 0 {
		tPrior, fpPrior = prior.MinutesP50, prior.FirstPass
	}
	snaps := c.quotaSnapshots(now)
	accounts := c.UsageAccounts(ctx)
	list := slices.Concat(in.List, in.shadowAuto)
	checks := slices.Concat(in.Checks, in.shadowChecks)
	out := &tierRouting{Mode: cfg.Mode(), Class: in.QuotaClass, Index: -1, EarlierIndex: -1, Candidates: make([]candidateRouting, len(list))}
	cands := make([]quotaroute.Candidate, len(list))
	for i, cand := range list {
		var check TierCandidateCheck
		if i < len(checks) {
			check = checks[i]
		}
		var stats CandidateStats
		if i < len(inputs) {
			stats = inputs[i].Stats
		}
		score, source := c.candidateQuota(ctx, in, cand, check, snaps, accounts, cfg, now)
		if score.State() == quotaroute.StateOK {
			key := strings.Join([]string{in.Tier, cand.Launcher, cand.Model}, "\x00")
			held := c.quotaRouting.quality.Peek
			if !in.preview {
				held = c.quotaRouting.quality.Held
			}
			if held(key, stats.N, stats.FirstPass, now, cfg.Params()) {
				score = score.Held()
			}
		}
		t := shrink(stats.N, stats.MinutesP50, tPrior)
		fp := shrink(stats.N, stats.FirstPass, fpPrior)
		cands[i] = quotaroute.NewCandidate(i, check.Available, t*(1+scoreBeta*(1-fp))+ShortagePenalty(stats.N, t), score)
		line := candidateRouting{Index: i, Launcher: cand.Launcher, Model: cand.Model, Auto: i >= len(in.List) || in.auto[i] != "",
			Source: source, Pool: score.Pool(), State: score.State(), RoutingScore: score.R(), Reasons: score.Reasons(), RecoversAt: score.RecoversAt()}
		if decision, ok := score.Guardrail(); ok {
			line.GuardrailLevel, line.GuardrailWarning = decision.Level(), decision.Warning()
		}
		for _, b := range score.Buckets() {
			if len(line.Buckets) >= quotaRoutingBucketsMost {
				break
			}
			row := bucketRouting{Bucket: b.Bucket(), State: b.State(), RoutingScore: b.R(), Reasons: b.Reasons()}
			if long, ok := b.Longest(); ok {
				left := long.RemainingPct()
				row.RemainingPct, row.RemainingDays, row.DailyTargetPct = &left, long.RemainingDays(), long.DailyTargetPct()
			}
			line.Buckets = append(line.Buckets, row)
		}
		out.Candidates[i] = line
	}
	ranking := quotaroute.Rank(cands, in.QuotaClass, cfg.Params())
	out.Index, out.Reason = ranking.Index(), ranking.Reason()
	for i, total := range ranking.Totals() {
		if !math.IsNaN(total) {
			out.Candidates[i].Total = &total
		}
	}
	return out, ranking
}

// quotaChoice turns quota routing's ranking into the chooser's answer, for a tier it decides. The lines are the
// earlier chooser's with the total as their score and a skip for a candidate that was not ranked. When every usable
// candidate is out of quota the answer chooses none and names when each may be looked at again (wait), so the start
// queues instead of running on quota that is gone.
func quotaChoice(in TierRankInput, earlier CandidateChoice, routing *tierRouting, ranking quotaroute.Ranking, now time.Time) CandidateChoice {
	out := CandidateChoice{Index: -1, Reason: DispatchUnavailable, Scores: slices.Clone(earlier.Scores), routing: routing}
	firstRanked := -1
	for i := range out.Scores {
		line, route := &out.Scores[i], routing.Candidates[i]
		line.Score, line.Skip = route.Total, ""
		usable := i < len(in.Checks) && in.Checks[i].Available
		switch {
		case !usable:
			line.Skip = cmp.Or(earlier.Scores[i].Skip, DispatchUnavailable)
		case route.Total == nil:
			line.Skip = DispatchQuota
		case firstRanked < 0:
			firstRanked = i
		}
	}
	switch ranking.Reason() {
	case quotaroute.RankChosen:
		out.Index, out.Reason = ranking.Index(), choiceReason(out.Scores, ranking.Index(), firstRanked)
	case quotaroute.RankFallback:
		out.Index, out.Reason = ranking.Index(), DispatchOverPace
	case quotaroute.RankWait:
		out.Reason, out.wait = DispatchQuota, map[int]time.Time{}
		for i, route := range routing.Candidates {
			if i >= len(in.Checks) || !in.Checks[i].Available {
				continue
			}
			at := now.Add(quotaWaitUnknown)
			if route.RecoversAt != nil && route.RecoversAt.After(now) {
				at = *route.RecoversAt
			}
			out.wait[i] = at
		}
	}
	return out
}

// QuotaClassOf is the quota class of the tier stored under name (assistantwire.ModelTier.QuotaClassFor).
func QuotaClassOf(name string, t ModelTier) string { return t.QuotaClassFor(name) }

// CandidateFamily is the model family a candidate runs: its model's (proto.ModelFamily), else the family its
// launcher's agent runs by default; "" when neither says.
func CandidateFamily(agent, model string) string {
	if family := proto.ModelFamily(proto.ChannelModel{}, strings.TrimSpace(model)); family != "" {
		return family
	}
	switch canonicalHeadroomProvider(agent) {
	case "claude":
		return "claude"
	case "codex":
		return "gpt"
	case "gemini":
		return "gemini"
	}
	return ""
}
