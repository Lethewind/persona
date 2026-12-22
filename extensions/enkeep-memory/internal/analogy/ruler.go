package analogy

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

//go:embed ruler_induce.md
var rulerInduceSystemPrompt string

//go:embed ruler_induce.schema.json
var rulerInduceSchemaBytes []byte

const (
	defaultRulerInduceMaxTokens = 1024
	rulerInduceModelStep        = "analogy_ruler_induce"
	maxFailureBoundaryBytes     = 360
)

// Counterexample captures one independent failure or boundary counterexample
// against a derived Ruler.
type Counterexample struct {
	ID                string // unique counterexample identifier (e.g. frame_id or event_id)
	BoundaryNarrowing string // concrete failure boundary clause to append/narrow
	At                string // RFC 3339 UTC timestamp
}

// RulerAdmissionResult reports the deterministic admission evaluation for a Ruler.
type RulerAdmissionResult struct {
	AdmitActive        bool
	Reason             RejectReason
	SupportingFrames   []string
	DistinctContexts   int
	PrimedFramesDenied int
}

// RulerInduceResult reports the outcome of InduceRulers across allowed domains.
type RulerInduceResult struct {
	Rulers              []*Ruler
	InducedCount        int
	RejectedCount       int
	PrimedExcludedCount int
	EvictedIDs          []string
	ModelCalled         bool
	ModelCallsByID      map[string]int
	InTokens            int
	OutTokens           int
}

// RulerSummaryBytes returns the UTF-8 byte footprint counted against
// MaxActiveRulersBytes (2048 B) for an active Ruler.
func RulerSummaryBytes(r *Ruler) int {
	if r == nil {
		return 0
	}
	return len(strings.TrimSpace(r.Principle)) + len(strings.TrimSpace(r.FailureBoundary))
}

// ActiveRulersBytes returns the total summary byte footprint across all active Rulers.
func ActiveRulersBytes(rulers []*Ruler) int {
	total := 0
	for _, r := range rulers {
		if r != nil && r.Status == RulerStatusActive {
			total += RulerSummaryBytes(r)
		}
	}
	return total
}

// IsIndependentRulerEvidence reports whether a Frame is eligible to vote toward
// a Ruler's cross-context quorum.
//   - Must be active and in work|life (health strictly forbidden).
//   - PrimedBy MUST be empty (primed echo cases NEVER count toward quorum).
//   - Regretted frames do not count as positive support.
func IsIndependentRulerEvidence(f Frame) bool {
	if NormalizeFrameStatus(f.Status) != FrameStatusActive {
		return false
	}
	if !IsAllowedDomain(f.Domain) {
		return false
	}
	if strings.TrimSpace(f.PrimedBy) != "" {
		return false
	}
	if NormalizeOutcome(f.Outcome) == OutcomeRegretted {
		return false
	}
	return true
}

// FrameContextKey builds the canonical context key (sorted projects, space, month)
// used to count distinct cross-context held cases.
func FrameContextKey(f Frame) string {
	projs := make([]string, 0, len(f.OriginProjects))
	for _, p := range f.OriginProjects {
		if t := strings.ToLower(strings.TrimSpace(p)); t != "" {
			projs = append(projs, t)
		}
	}
	slices.Sort(projs)
	projs = slices.Compact(projs)
	space := strings.ToLower(strings.TrimSpace(f.OriginSpace))
	month := strings.TrimSpace(f.OriginMonth)
	return strings.Join(projs, ",") + "|" + space + "|" + month
}

// CountDistinctContexts counts distinct independent contexts (projects/space/month)
// among eligible, non-primed Frames with unique PositionIDs.
func CountDistinctContexts(frames []Frame) int {
	if len(frames) == 0 {
		return 0
	}
	seenFrame := make(map[string]bool, len(frames))
	seenPos := make(map[string]bool, len(frames))
	contexts := make(map[string]bool, len(frames))
	for _, f := range frames {
		if !IsIndependentRulerEvidence(f) {
			continue
		}
		if f.FrameID != "" {
			if seenFrame[f.FrameID] {
				continue
			}
			seenFrame[f.FrameID] = true
		}
		if f.PositionID != "" {
			if seenPos[f.PositionID] {
				continue
			}
			seenPos[f.PositionID] = true
		}
		contexts[FrameContextKey(f)] = true
	}
	return len(contexts)
}

var invalidBoundaryPlaceholders = map[string]bool{
	"":        true,
	"none":    true,
	"n/a":     true,
	"na":      true,
	"unknown": true,
	"always":  true,
	"never":   true,
	"null":    true,
	"-":       true,
	"无":       true,
	"暂无":      true,
	"通用":      true,
}

func isValidFailureBoundary(s string) bool {
	norm := strings.ToLower(collapseSpaces(s))
	if invalidBoundaryPlaceholders[norm] {
		return false
	}
	return utf8.RuneCountInString(norm) >= 8
}

// EvaluateRulerAdmission deterministically checks all admission invariants for r
// against frameMap. Even when r.OwnerVoteCount > 0, single-context or primed-only
// evidence can NEVER bypass the >=2 cross-context hard gate.
func EvaluateRulerAdmission(r *Ruler, frameMap map[string]Frame) RulerAdmissionResult {
	if r == nil {
		return RulerAdmissionResult{Reason: RejectMissingRequiredSlot}
	}
	if IsHealthDomain(r.Domain) {
		return RulerAdmissionResult{Reason: RejectHealthDomain}
	}
	dom := NormalizeAllowedDomain(r.Domain)
	if dom == "" {
		return RulerAdmissionResult{Reason: RejectInvalidDomain}
	}
	if utf8.RuneCountInString(collapseSpaces(r.Principle)) < 8 {
		return RulerAdmissionResult{Reason: RejectMissingRequiredSlot}
	}
	if !isValidFailureBoundary(r.FailureBoundary) {
		return RulerAdmissionResult{Reason: RejectMissingFailureBound}
	}

	seenID := make(map[string]bool, len(r.SupportingFrames))
	seenPos := make(map[string]bool, len(r.SupportingFrames))
	validFrames := make([]Frame, 0, len(r.SupportingFrames))
	validIDs := make([]string, 0, len(r.SupportingFrames))
	primedDenied := 0

	for _, fid := range r.SupportingFrames {
		id := strings.TrimSpace(fid)
		if id == "" || seenID[id] {
			continue
		}
		seenID[id] = true
		f, ok := frameMap[id]
		if !ok {
			continue
		}
		if NormalizeAllowedDomain(f.Domain) != dom {
			continue
		}
		if strings.TrimSpace(f.PrimedBy) != "" {
			primedDenied++
			continue
		}
		if !IsIndependentRulerEvidence(f) {
			continue
		}
		if f.PositionID != "" {
			if seenPos[f.PositionID] {
				continue
			}
			seenPos[f.PositionID] = true
		}
		validFrames = append(validFrames, f)
		validIDs = append(validIDs, id)
	}
	slices.Sort(validIDs)
	distinct := CountDistinctContexts(validFrames)

	if len(validIDs) < MinRulerContexts || distinct < MinRulerContexts {
		reason := RejectInsufficientContexts
		if primedDenied > 0 && len(validIDs)+primedDenied >= MinRulerContexts {
			reason = RejectPrimedEvidenceOnly
		}
		return RulerAdmissionResult{
			AdmitActive:        false,
			Reason:             reason,
			SupportingFrames:   validIDs,
			DistinctContexts:   distinct,
			PrimedFramesDenied: primedDenied,
		}
	}
	if r.ConsecutiveFails >= RulerFailDemoteThreshold {
		return RulerAdmissionResult{
			AdmitActive:        false,
			Reason:             RejectNone,
			SupportingFrames:   validIDs,
			DistinctContexts:   distinct,
			PrimedFramesDenied: primedDenied,
		}
	}
	if RulerSummaryBytes(r) > MaxActiveRulersBytes {
		return RulerAdmissionResult{
			AdmitActive:        false,
			Reason:             RejectMissingRequiredSlot,
			SupportingFrames:   validIDs,
			DistinctContexts:   distinct,
			PrimedFramesDenied: primedDenied,
		}
	}
	return RulerAdmissionResult{
		AdmitActive:        true,
		Reason:             RejectNone,
		SupportingFrames:   validIDs,
		DistinctContexts:   distinct,
		PrimedFramesDenied: primedDenied,
	}
}

// AdmitRuler evaluates a candidate Ruler against frameMap and updates its
// SupportingFrames, DistinctContexts, and Status. When admitted, it appends/merges
// into rulers and enforces the active <=12 slot and <=2048 B budget.
func AdmitRuler(rulers []*Ruler, cand *Ruler, frameMap map[string]Frame, now string) ([]*Ruler, RulerAdmissionResult, []string) {
	if cand == nil {
		return rulers, RulerAdmissionResult{Reason: RejectMissingRequiredSlot}, nil
	}
	cp := cand.Clone()
	cp.Domain = NormalizeAllowedDomain(cp.Domain)
	cp.Principle = collapseSpaces(cp.Principle)
	cp.FailureBoundary = collapseSpaces(cp.FailureBoundary)
	if cp.RulerID == "" && cp.Domain != "" && cp.Principle != "" {
		cp.RulerID = DeterministicRulerID(cp.Domain, cp.Principle)
	}
	if cp.CreatedAt == "" {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now

	eval := EvaluateRulerAdmission(cp, frameMap)
	cp.SupportingFrames = eval.SupportingFrames
	cp.DistinctContexts = eval.DistinctContexts

	if IsHealthDomain(cand.Domain) || cp.Domain == "" {
		return rulers, eval, nil
	}
	if eval.Reason == RejectMissingFailureBound || eval.Reason == RejectMissingRequiredSlot {
		return rulers, eval, nil
	}

	if eval.AdmitActive {
		cp.Status = RulerStatusActive
		cp.RetiredReason = ""
	} else if cp.ConsecutiveFails >= RulerFailDemoteThreshold {
		cp.Status = RulerStatusChallenged
	} else {
		cp.Status = RulerStatusCandidate
	}

	merged := mergeRulerIntoSlice(rulers, cp)
	evicted := EnforceActiveRulerBudget(merged)
	return merged, eval, evicted
}

// EnforceActiveRulerBudget enforces both hard caps on active Rulers:
//   - count(active) <= MaxActiveRulers (12)
//   - sum(RulerSummaryBytes(active)) <= MaxActiveRulersBytes (2048 B)
//
// Excess slots are deterministically evicted weakest-first back to "candidate".
func EnforceActiveRulerBudget(rulers []*Ruler) []string {
	var active []*Ruler
	for _, r := range rulers {
		if r != nil && r.Status == RulerStatusActive {
			active = append(active, r)
		}
	}
	if len(active) == 0 {
		return nil
	}

	// Deterministic strength order: strongest first, weakest last.
	sort.SliceStable(active, func(i, j int) bool {
		return rulerStrongerThan(active[i], active[j])
	})

	var evicted []string
	// Drop any single oversized ruler first.
	kept := active[:0]
	for _, r := range active {
		if RulerSummaryBytes(r) > MaxActiveRulersBytes {
			r.Status = RulerStatusCandidate
			evicted = append(evicted, r.RulerID)
			continue
		}
		kept = append(kept, r)
	}
	active = kept

	// Evict weakest beyond MaxActiveRulers slot cap.
	for len(active) > MaxActiveRulers {
		weak := active[len(active)-1]
		active = active[:len(active)-1]
		weak.Status = RulerStatusCandidate
		evicted = append(evicted, weak.RulerID)
	}

	// Evict weakest until total summary bytes <= MaxActiveRulersBytes.
	totalBytes := 0
	for _, r := range active {
		totalBytes += RulerSummaryBytes(r)
	}
	for len(active) > 0 && totalBytes > MaxActiveRulersBytes {
		weak := active[len(active)-1]
		active = active[:len(active)-1]
		totalBytes -= RulerSummaryBytes(weak)
		weak.Status = RulerStatusCandidate
		evicted = append(evicted, weak.RulerID)
	}

	return evicted
}

func rulerStrongerThan(a, b *Ruler) bool {
	if a.NetUtilityScore != b.NetUtilityScore {
		return a.NetUtilityScore > b.NetUtilityScore
	}
	if a.DistinctContexts != b.DistinctContexts {
		return a.DistinctContexts > b.DistinctContexts
	}
	if len(a.SupportingFrames) != len(b.SupportingFrames) {
		return len(a.SupportingFrames) > len(b.SupportingFrames)
	}
	if a.OwnerVoteCount != b.OwnerVoteCount {
		return a.OwnerVoteCount > b.OwnerVoteCount
	}
	// Prefer earlier CreatedAt on ties so routine reconciliation touching UpdatedAt
	// does not cause daily churn across equally strong active slots.
	if a.CreatedAt != b.CreatedAt {
		if a.CreatedAt == "" {
			return false
		}
		if b.CreatedAt == "" {
			return true
		}
		return a.CreatedAt < b.CreatedAt
	}
	return a.RulerID < b.RulerID
}

// ApplyRulerCounterexample handles a new independent counterexample against r:
//  1. Deduplicates by ce.ID so the same failure is never double-counted.
//  2. First narrows FailureBoundary with the concrete boundary condition.
//  3. Increments ConsecutiveFails and automatically demotes active/candidate
//     rulers to "challenged" once ConsecutiveFails reaches 2.
//
// Callers MUST invoke EnforceActiveRulerBudget afterwards because narrowing
// FailureBoundary can increase an active Ruler's byte footprint.
func ApplyRulerCounterexample(r *Ruler, ce Counterexample) bool {
	if r == nil {
		return false
	}
	ceID := strings.TrimSpace(ce.ID)
	if ceID != "" && slices.Contains(r.CounterexampleIDs, ceID) {
		return false
	}
	if ceID != "" {
		r.CounterexampleIDs = append(r.CounterexampleIDs, ceID)
	}

	narrow := collapseSpaces(ce.BoundaryNarrowing)
	if narrow != "" && !strings.Contains(strings.ToLower(r.FailureBoundary), strings.ToLower(narrow)) {
		if strings.TrimSpace(r.FailureBoundary) == "" {
			r.FailureBoundary = TruncateUTF8Bytes(narrow, maxFailureBoundaryBytes)
		} else {
			combined := strings.TrimRight(strings.TrimSpace(r.FailureBoundary), ";. ") + "; " + narrow
			r.FailureBoundary = TruncateUTF8Bytes(combined, maxFailureBoundaryBytes)
		}
	}

	r.ConsecutiveFails++
	if r.ConsecutiveFails >= RulerFailDemoteThreshold &&
		(r.Status == RulerStatusActive || r.Status == RulerStatusCandidate) {
		r.Status = RulerStatusChallenged
	}
	if strings.TrimSpace(ce.At) != "" {
		r.UpdatedAt = strings.TrimSpace(ce.At)
	}
	return true
}

// RecordRulerSuccess resets consecutive failure streaks and updates utility score.
func RecordRulerSuccess(r *Ruler, utilityDelta float64, at string) {
	if r == nil {
		return
	}
	r.ConsecutiveFails = 0
	r.NetUtilityScore += utilityDelta
	if strings.TrimSpace(at) != "" {
		r.UpdatedAt = strings.TrimSpace(at)
	}
}

// ReconcileRulersWithFrames recomputes every Ruler's valid independent supporting
// frames and DistinctContexts against frameMap, demoting any active Ruler that
// drops below MinRulerContexts (or loses its FailureBoundary / allowed domain)
// to "retired", and re-enforcing active slot and byte budgets.
func ReconcileRulersWithFrames(rulers []*Ruler, frameMap map[string]Frame, now string, byForget bool) bool {
	changed := false
	for _, r := range rulers {
		if r == nil {
			continue
		}
		if IsHealthDomain(r.Domain) || !IsAllowedDomain(r.Domain) {
			if r.Status != RulerStatusRetired {
				r.Status = RulerStatusRetired
				r.RetiredReason = RetiredReasonInvalidDomain
				r.UpdatedAt = now
				changed = true
			}
			continue
		}

		eval := EvaluateRulerAdmission(r, frameMap)
		if !slices.Equal(r.SupportingFrames, eval.SupportingFrames) {
			r.SupportingFrames = eval.SupportingFrames
			changed = true
		}
		if r.DistinctContexts != eval.DistinctContexts {
			r.DistinctContexts = eval.DistinctContexts
			changed = true
		}

		if r.Status == RulerStatusActive {
			if r.ConsecutiveFails >= RulerFailDemoteThreshold {
				r.Status = RulerStatusChallenged
				r.UpdatedAt = now
				changed = true
			} else if !eval.AdmitActive {
				r.Status = RulerStatusRetired
				if byForget {
					r.RetiredReason = RetiredReasonForget
				} else {
					r.RetiredReason = RetiredReasonInsufficientContexts
				}
				r.UpdatedAt = now
				changed = true
			}
		} else if byForget && (r.Status == RulerStatusCandidate || r.Status == RulerStatusChallenged) && len(r.SupportingFrames) == 0 {
			r.Status = RulerStatusRetired
			r.RetiredReason = RetiredReasonForget
			r.UpdatedAt = now
			changed = true
		}
	}

	if evicted := EnforceActiveRulerBudget(rulers); len(evicted) > 0 {
		changed = true
	}
	return changed
}

// SummarizeRulers aggregates Ruler status counts and active byte footprint.
func SummarizeRulers(rulers []*Ruler) RulerSummary {
	var s RulerSummary
	for _, r := range rulers {
		if r == nil {
			continue
		}
		s.Total++
		switch r.Status {
		case RulerStatusActive:
			s.Active++
			s.ActiveBytes += RulerSummaryBytes(r)
		case RulerStatusCandidate:
			s.Candidate++
		case RulerStatusChallenged:
			s.Challenged++
		case RulerStatusRetired:
			s.Retired++
		}
	}
	return s
}

type rulerInduceInputPayload struct {
	Domain         string                  `json:"domain"`
	Frames         []rulerInduceFrameView  `json:"frames"`
	ExistingRulers []rulerInduceRulerBrief `json:"existing_rulers,omitempty"`
}

type rulerInduceFrameView struct {
	FrameID           string   `json:"frame_id"`
	Domain            string   `json:"domain"`
	OriginMonth       string   `json:"origin_month"`
	ContextTag        string   `json:"context_tag"`
	Actors            []string `json:"actors"`
	TensionA          string   `json:"tension_a"`
	TensionB          string   `json:"tension_b"`
	BindingConstraint string   `json:"binding_constraint"`
	Move              string   `json:"move"`
	Because           string   `json:"because"`
	WouldFlipIf       string   `json:"would_flip_if"`
}

type rulerInduceRulerBrief struct {
	RulerID         string `json:"ruler_id"`
	Principle       string `json:"principle"`
	FailureBoundary string `json:"failure_boundary"`
	Status          string `json:"status"`
}

type rulerInduceOutputPayload struct {
	Rulers []rulerDraftView `json:"rulers"`
}

type rulerDraftView struct {
	Domain           string   `json:"domain"`
	Principle        string   `json:"principle"`
	FailureBoundary  string   `json:"failure_boundary"`
	SupportingFrames []string `json:"supporting_frames"`
}

// InduceRulers induces cross-context Rulers strictly from eligible active Frames
// (work and life separately; health strictly excluded). Domains lacking at least
// 2 distinct independent contexts make zero model calls.
func InduceRulers(
	ctx context.Context,
	m model.Model,
	rt *model.Route,
	frames []Frame,
	existing []*Ruler,
	privateKeywords []string,
	now time.Time,
) (RulerInduceResult, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := now.UTC().Format(time.RFC3339)

	// Deep copy existing rulers so callers get clean immutable results.
	working := make([]*Ruler, 0, len(existing))
	for _, r := range existing {
		if r != nil {
			working = append(working, r.Clone())
		}
	}

	frameMap := make(map[string]Frame, len(frames))
	byDomain := map[string][]Frame{
		DomainWork: nil,
		DomainLife: nil,
	}
	for _, f := range frames {
		if f.FrameID == "" {
			continue
		}
		frameMap[f.FrameID] = f
		if IsIndependentRulerEvidence(f) {
			dom := NormalizeAllowedDomain(f.Domain)
			if dom != "" {
				byDomain[dom] = append(byDomain[dom], f)
			}
		}
	}

	res := RulerInduceResult{
		Rulers:         working,
		ModelCallsByID: make(map[string]int),
	}

	for _, dom := range []string{DomainWork, DomainLife} {
		domFrames := byDomain[dom]
		if CountDistinctContexts(domFrames) < MinRulerContexts {
			continue
		}
		if m == nil {
			return res, model.ErrUnavailable
		}
		if rt == nil {
			return res, stance.ErrNoAllowedModel
		}

		// Stable ordering and opaque context tags (ctx-1, ctx-2, ...) so
		// project/space identifiers are never leaked into Ruler prompts.
		sort.SliceStable(domFrames, func(i, j int) bool {
			if domFrames[i].UpdatedAt != domFrames[j].UpdatedAt {
				return domFrames[i].UpdatedAt > domFrames[j].UpdatedAt
			}
			return domFrames[i].FrameID < domFrames[j].FrameID
		})
		if len(domFrames) > 32 {
			domFrames = domFrames[:32]
		}
		ctxTags := make(map[string]string)
		views := make([]rulerInduceFrameView, 0, len(domFrames))
		for _, f := range domFrames {
			ck := FrameContextKey(f)
			tag, ok := ctxTags[ck]
			if !ok {
				tag = fmt.Sprintf("ctx-%d", len(ctxTags)+1)
				ctxTags[ck] = tag
			}
			views = append(views, rulerInduceFrameView{
				FrameID:           f.FrameID,
				Domain:            dom,
				OriginMonth:       f.OriginMonth,
				ContextTag:        tag,
				Actors:            f.Actors,
				TensionA:          f.TensionA,
				TensionB:          f.TensionB,
				BindingConstraint: f.BindingConstraint,
				Move:              f.Move,
				Because:           f.Because,
				WouldFlipIf:       f.WouldFlipIf,
			})
		}

		var existingViews []rulerInduceRulerBrief
		for _, r := range working {
			if r != nil && r.Domain == dom && r.Status != RulerStatusRetired {
				existingViews = append(existingViews, rulerInduceRulerBrief{
					RulerID:         r.RulerID,
					Principle:       r.Principle,
					FailureBoundary: r.FailureBoundary,
					Status:          r.Status,
				})
			}
		}

		payload := rulerInduceInputPayload{
			Domain:         dom,
			Frames:         views,
			ExistingRulers: existingViews,
		}
		userJSON, err := json.Marshal(payload)
		if err != nil {
			return res, fmt.Errorf("marshal ruler induce input: %w", err)
		}

		timeout := rt.Timeout
		if timeout <= 0 {
			timeout = 180
		}
		req := model.Request{
			Step:         rulerInduceModelStep,
			Tier:         model.Small,
			System:       rulerInduceSystemPrompt,
			User:         string(userJSON),
			MaxTokens:    defaultRulerInduceMaxTokens,
			Schema:       json.RawMessage(rulerInduceSchemaBytes),
			Timeout:      timeout,
			StrictModels: true,
			CacheSystem:  true,
		}

		resp, err := completeNoGPT(ctx, m, rt, req)
		if err != nil {
			return res, err
		}
		res.ModelCalled = true
		if resp.Model != "" {
			res.ModelCallsByID[resp.Model]++
		}
		res.InTokens += resp.InTokens
		res.OutTokens += resp.OutTokens

		parsed, err := parseRulerInduceOutput(resp.Text)
		if err != nil {
			return res, fmt.Errorf("%w: %v", model.ErrUnreadableOutput, err)
		}

		for _, draft := range parsed.Rulers {
			if IsHealthDomain(draft.Domain) || NormalizeAllowedDomain(draft.Domain) != dom {
				res.RejectedCount++
				continue
			}
			if len(privateKeywords) > 0 && (triage.PrivateLine(draft.Principle, privateKeywords) || triage.PrivateLine(draft.FailureBoundary, privateKeywords)) {
				res.RejectedCount++
				continue
			}
			cand := &Ruler{
				Domain:           dom,
				Principle:        collapseSpaces(draft.Principle),
				FailureBoundary:  collapseSpaces(draft.FailureBoundary),
				SupportingFrames: draft.SupportingFrames,
				CreatedAt:        nowStr,
				UpdatedAt:        nowStr,
			}
			var eval RulerAdmissionResult
			var evicted []string
			working, eval, evicted = AdmitRuler(working, cand, frameMap, nowStr)
			res.PrimedExcludedCount += eval.PrimedFramesDenied
			if eval.AdmitActive {
				res.InducedCount++
			} else {
				res.RejectedCount++
			}
			if len(evicted) > 0 {
				res.EvictedIDs = append(res.EvictedIDs, evicted...)
			}
		}
	}

	ReconcileRulersWithFrames(working, frameMap, nowStr, false)
	sortRulersDeterministic(working)
	res.Rulers = working
	return res, nil
}

func mergeRulerIntoSlice(rulers []*Ruler, incoming *Ruler) []*Ruler {
	for i, cur := range rulers {
		if cur == nil {
			continue
		}
		if cur.RulerID == incoming.RulerID {
			merged := cur.Clone()
			merged.SupportingFrames = cleanUniqueStrings(append(slices.Clone(cur.SupportingFrames), incoming.SupportingFrames...), 32)
			slices.Sort(merged.SupportingFrames)
			merged.DistinctContexts = incoming.DistinctContexts
			merged.UpdatedAt = incoming.UpdatedAt
			// Never auto-promote a challenged ruler back to active via induction alone,
			// and preserve narrowed failure boundaries already recorded on challenged rulers.
			if cur.Status != RulerStatusChallenged {
				if incoming.FailureBoundary != "" && !strings.Contains(strings.ToLower(cur.FailureBoundary), strings.ToLower(incoming.FailureBoundary)) {
					if cur.FailureBoundary == "" || len(cur.CounterexampleIDs) == 0 {
						merged.FailureBoundary = incoming.FailureBoundary
					}
				}
				merged.Status = incoming.Status
				if merged.Status == RulerStatusActive {
					merged.RetiredReason = ""
				}
			}
			rulers[i] = merged
			return rulers
		}
	}
	return append(rulers, incoming)
}

func sortRulersDeterministic(rulers []*Ruler) {
	sort.SliceStable(rulers, func(i, j int) bool {
		a, b := rulers[i], rulers[j]
		if a == nil || b == nil {
			return a != nil
		}
		if a.Status != b.Status {
			return rulerStatusOrder(a.Status) < rulerStatusOrder(b.Status)
		}
		return rulerStrongerThan(a, b)
	})
}

func rulerStatusOrder(st string) int {
	switch st {
	case RulerStatusActive:
		return 0
	case RulerStatusCandidate:
		return 1
	case RulerStatusChallenged:
		return 2
	default:
		return 3
	}
}

func parseRulerInduceOutput(raw string) (rulerInduceOutputPayload, error) {
	s := stripJSONCodeFence(raw)
	if s == "" {
		return rulerInduceOutputPayload{}, errors.New("empty model response")
	}
	var out rulerInduceOutputPayload
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return rulerInduceOutputPayload{}, err
	}
	return out, nil
}
