package analogy

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
)

// Tension brief response statuses.
const (
	BriefStatusOK          = "ok"
	BriefStatusNoAnalogy   = "no_analogy"
	BriefStatusShadowEmpty = "shadow_empty"
	BriefStatusDegraded    = "degraded"
)

// First-class empty analogy reasons.
const (
	NoAnalogyNone                    = ""
	NoAnalogyNoCandidateFrames       = "no_candidate_frames"
	NoAnalogyDomainHealthBlocked     = "domain_health_blocked"
	NoAnalogyGateAllRejected         = "gate_all_rejected"
	NoAnalogyNegativeTransferBlocked = "negative_transfer_filtered"
	NoAnalogyShadowHoldout           = "shadow_holdout"
)

// Tension brief triggers.
const (
	TriggerTopicOpen  = "topic_open"
	TriggerTopicShift = "topic_shift"
	TriggerForkReopen = "fork_reopen"
)

// KnownEvidenceState carries a platform-supplied Contract 1 body_state snapshot
// for one KB reference relevant to the current fork.
type KnownEvidenceState struct {
	Ref            string `json:"ref"`
	BodyState      string `json:"body_state"`
	StaleFetchedAt string `json:"stale_fetched_at,omitempty"`
}

// TensionBriefRequest matches the memory.tension_brief RPC request contract.
type TensionBriefRequest struct {
	Contribution        string               `json:"contribution"`
	SessionID           string               `json:"session_id,omitempty"`
	Trigger             string               `json:"trigger,omitempty"`
	Domain              string               `json:"domain"`
	Space               string               `json:"space,omitempty"`
	IsOwnerPrivateSpace bool                 `json:"is_owner_private_space,omitempty"`
	Projects            []string             `json:"projects,omitempty"`
	CurrentFork         string               `json:"current_fork"`
	TensionPoles        []string             `json:"tension_poles,omitempty"`
	HardConstraints     []string             `json:"hard_constraints,omitempty"`
	KnownEvidenceStates []KnownEvidenceState `json:"known_evidence_states,omitempty"`
	ExcludeFrameIDs     []string             `json:"exclude_frame_ids,omitempty"`
	MaxBytes            int                  `json:"max_bytes,omitempty"`
	BudgetMS            int                  `json:"budget_ms,omitempty"`
}

// ConflictPair surfaces one active contested position pair relevant to the fork.
type ConflictPair struct {
	PositionAID string `json:"position_a_id"`
	PositionBID string `json:"position_b_id"`
	ClaimA      string `json:"claim_a"`
	ConditionA  string `json:"condition_a,omitempty"`
	AtA         string `json:"at_a,omitempty"`
	ClaimB      string `json:"claim_b"`
	ConditionB  string `json:"condition_b,omitempty"`
	AtB         string `json:"at_b,omitempty"`
	CanAskUser  bool   `json:"can_ask_user"`
}

// EvidenceGap records one Contract 1 incomplete/stale evidence item.
type EvidenceGap struct {
	Ref       string `json:"ref"`
	BodyState string `json:"body_state"`
	Note      string `json:"note,omitempty"`
}

// PairedRuler is a derived cross-context Ruler paired with a gated Frame.
// INVARIANT: Never delivered bare outside GatedAnalogy.PairedRuler.
type PairedRuler struct {
	RulerID         string `json:"ruler_id"`
	Principle       string `json:"principle"`
	FailureBoundary string `json:"failure_boundary"`
}

// GatedAnalogy is one difference-first gated historical analogy.
type GatedAnalogy struct {
	FrameID          string       `json:"frame_id"`
	OriginDomain     string       `json:"origin_domain"` // work | life
	LifePersonalOnly bool         `json:"life_personal_only,omitempty"`
	OriginSpace      string       `json:"origin_space,omitempty"`
	Outcome          string       `json:"outcome"` // unknown | held | regretted
	SharedStructure  string       `json:"shared_structure"`
	MismatchRisk     string       `json:"mismatch_risk"` // REQUIRED non-empty
	DoNotTransferIf  string       `json:"do_not_transfer_if"`
	SourceRefs       []string     `json:"source_refs"` // handles for platform-side re-read & ACL check
	PairedRuler      *PairedRuler `json:"paired_ruler,omitempty"`
}

// TensionBriefResponse strictly enforces <= max_bytes (<=1536 B) and ZERO
// summary/digest/overview fields.
type TensionBriefResponse struct {
	SchemaVersion   string         `json:"schema_version"`
	Mode            string         `json:"mode"`
	Status          string         `json:"status"`
	NoAnalogyReason string         `json:"no_analogy_reason,omitempty"`
	TraceID         string         `json:"trace_id"`
	Bytes           int            `json:"bytes"`
	Fork            string         `json:"fork"`
	ConflictPairs   []ConflictPair `json:"conflict_pairs,omitempty"`
	OpenSlots       []string       `json:"open_slots,omitempty"`
	EvidenceGaps    []EvidenceGap  `json:"evidence_gaps,omitempty"`
	Analogies       []GatedAnalogy `json:"analogies"`
	Warnings        []string       `json:"warnings,omitempty"`
}

var validKnownBodyStates = map[string]bool{
	kbsrc.BodyStateComplete:         true,
	kbsrc.BodyStatePendingSync:      true,
	kbsrc.BodyStateTruncated:        true,
	kbsrc.BodyStateDeniedPermission: true,
	kbsrc.BodyStateRestrictedL4:     true,
	kbsrc.BodyStateUnsupportedType:  true,
	kbsrc.BodyStateNoMinutes:        true,
	kbsrc.BodyStateNotFound:         true,
	kbsrc.BodyStateTooLarge:         true,
}

// ValidateAndNormalizeTensionBriefRequest validates and clamps req bounds.
// Note: domain=="health" is accepted here so the engine can return a first-class
// status="no_analogy", no_analogy_reason="domain_health_blocked" response with
// zero model calls rather than an RPC transport error.
func ValidateAndNormalizeTensionBriefRequest(req *TensionBriefRequest) error {
	if req == nil {
		return errors.New("request is nil")
	}
	req.Contribution = strings.TrimSpace(req.Contribution)
	req.SessionID = TruncateUTF8Bytes(strings.TrimSpace(req.SessionID), 128)
	req.Trigger = strings.ToLower(strings.TrimSpace(req.Trigger))
	if req.Trigger == "" {
		req.Trigger = TriggerTopicOpen
	}
	switch req.Trigger {
	case TriggerTopicOpen, TriggerTopicShift, TriggerForkReopen:
	default:
		return fmt.Errorf("invalid trigger %q", req.Trigger)
	}

	req.Domain = strings.ToLower(strings.TrimSpace(req.Domain))
	switch req.Domain {
	case DomainWork, DomainLife, DomainGeneral, DomainHealth:
	default:
		return fmt.Errorf("invalid domain %q (want work|life|general)", req.Domain)
	}

	req.Space = TruncateUTF8Bytes(strings.TrimSpace(req.Space), 128)
	req.CurrentFork = collapseSpaces(req.CurrentFork)
	if utf8.RuneCountInString(req.CurrentFork) < 4 {
		return errors.New("current_fork must be at least 4 characters")
	}
	if len(req.CurrentFork) > 240 {
		req.CurrentFork = TruncateUTF8Bytes(req.CurrentFork, 240)
	}

	if len(req.Projects) > 8 {
		return errors.New("projects exceeds max 8 items")
	}
	req.Projects = cleanUniqueStrings(req.Projects, 8)

	if len(req.TensionPoles) > 2 {
		return errors.New("tension_poles exceeds max 2 items")
	}
	for i := range req.TensionPoles {
		req.TensionPoles[i] = TruncateUTF8Bytes(collapseSpaces(req.TensionPoles[i]), 96)
	}
	req.TensionPoles = cleanUniqueStrings(req.TensionPoles, 2)

	if len(req.HardConstraints) > 5 {
		return errors.New("hard_constraints exceeds max 5 items")
	}
	for i := range req.HardConstraints {
		req.HardConstraints[i] = TruncateUTF8Bytes(collapseSpaces(req.HardConstraints[i]), 120)
	}
	req.HardConstraints = cleanUniqueStrings(req.HardConstraints, 5)

	if len(req.KnownEvidenceStates) > 16 {
		return errors.New("known_evidence_states exceeds max 16 items")
	}
	for i := range req.KnownEvidenceStates {
		req.KnownEvidenceStates[i].Ref = TruncateUTF8Bytes(strings.TrimSpace(req.KnownEvidenceStates[i].Ref), 160)
		req.KnownEvidenceStates[i].BodyState = strings.ToLower(strings.TrimSpace(req.KnownEvidenceStates[i].BodyState))
		req.KnownEvidenceStates[i].StaleFetchedAt = strings.TrimSpace(req.KnownEvidenceStates[i].StaleFetchedAt)
		if req.KnownEvidenceStates[i].Ref == "" {
			return fmt.Errorf("known_evidence_states[%d].ref is required", i)
		}
		if !validKnownBodyStates[req.KnownEvidenceStates[i].BodyState] {
			return fmt.Errorf("known_evidence_states[%d].body_state %q is invalid", i, req.KnownEvidenceStates[i].BodyState)
		}
	}

	if len(req.ExcludeFrameIDs) > 32 {
		return errors.New("exclude_frame_ids exceeds max 32 items")
	}
	req.ExcludeFrameIDs = cleanUniqueStrings(req.ExcludeFrameIDs, 32)

	if req.MaxBytes == 0 {
		req.MaxBytes = TensionBriefMaxBytes
	} else if req.MaxBytes < TensionBriefMinBytes || req.MaxBytes > TensionBriefMaxBytes {
		return fmt.Errorf("max_bytes must be between %d and %d", TensionBriefMinBytes, TensionBriefMaxBytes)
	}

	if req.BudgetMS == 0 {
		req.BudgetMS = DefaultBriefBudgetMS
	} else if req.BudgetMS < MinBriefBudgetMS || req.BudgetMS > MaxBriefBudgetMS {
		return fmt.Errorf("budget_ms must be between %d and %d", MinBriefBudgetMS, MaxBriefBudgetMS)
	}
	return nil
}

// BuildEvidenceGaps extracts up to 3 Contract 1 evidence gaps (any non-complete
// body_state, or a complete entry explicitly flagged stale via stale_fetched_at).
func BuildEvidenceGaps(states []KnownEvidenceState) []EvidenceGap {
	if len(states) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(states))
	var gaps []EvidenceGap
	for _, st := range states {
		ref := TruncateUTF8Bytes(strings.TrimSpace(st.Ref), 128)
		bs := strings.ToLower(strings.TrimSpace(st.BodyState))
		if ref == "" || bs == "" || seen[ref] {
			continue
		}
		note := ""
		if bs == kbsrc.BodyStateComplete {
			if strings.TrimSpace(st.StaleFetchedAt) == "" {
				continue
			}
			note = TruncateUTF8Bytes("stale_since:"+strings.TrimSpace(st.StaleFetchedAt), 64)
		} else if strings.TrimSpace(st.StaleFetchedAt) != "" {
			note = TruncateUTF8Bytes("stale_since:"+strings.TrimSpace(st.StaleFetchedAt), 64)
		}
		seen[ref] = true
		gaps = append(gaps, EvidenceGap{
			Ref:       ref,
			BodyState: bs,
			Note:      note,
		})
		if len(gaps) >= 3 {
			break
		}
	}
	return gaps
}

// BuildConflictPairs aggregates up to 2 active contested position pairs from a
// lock-free read-only stancev2 positions snapshot relevant to req. Optional
// privateKeywords re-check both sides of every contested pair at read time so
// newly added privacy filters never leak into online tension briefs.
func BuildConflictPairs(req TensionBriefRequest, positions map[string]*stancev2.Position, privateKeywords ...string) []ConflictPair {
	if len(positions) == 0 || IsHealthDomain(req.Domain) {
		return nil
	}
	queryTokens := tokenizeBriefTerms(req.CurrentFork, strings.Join(req.TensionPoles, " "), strings.Join(req.HardConstraints, " "))
	reqSpace := strings.ToLower(strings.TrimSpace(req.Space))
	reqProjs := make(map[string]bool, len(req.Projects))
	for _, p := range req.Projects {
		if k := strings.ToLower(strings.TrimSpace(p)); k != "" {
			reqProjs[k] = true
		}
	}

	type scoredPair struct {
		pair  ConflictPair
		score int
		key   string
	}
	seenPairs := make(map[string]bool)
	var scored []scoredPair

	// Deterministic iteration order over positions.
	ids := make([]string, 0, len(positions))
	for id := range positions {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		pa := positions[id]
		if pa == nil || !strings.EqualFold(pa.Status, stancev2.PosContested) {
			continue
		}
		if IsHealthDomain(pa.Domain) {
			continue
		}
		if len(privateKeywords) > 0 && positionMatchesPrivacy(pa, privateKeywords) {
			continue
		}
		// Life domain positions require owner private space.
		if strings.EqualFold(pa.Domain, DomainLife) && !req.IsOwnerPrivateSpace {
			continue
		}
		if req.Domain != "" && req.Domain != DomainGeneral &&
			pa.Domain != "" && pa.Domain != DomainGeneral &&
			!strings.EqualFold(pa.Domain, req.Domain) {
			continue
		}

		for _, otherID := range pa.ContestedWithIDs {
			pb := positions[otherID]
			if pb == nil || !strings.EqualFold(pb.Status, stancev2.PosContested) {
				continue
			}
			if IsHealthDomain(pb.Domain) {
				continue
			}
			if len(privateKeywords) > 0 && positionMatchesPrivacy(pb, privateKeywords) {
				continue
			}
			if strings.EqualFold(pb.Domain, DomainLife) && !req.IsOwnerPrivateSpace {
				continue
			}
			a, b := pa, pb
			if a.PositionID > b.PositionID {
				a, b = b, a
			}
			key := a.PositionID + "|" + b.PositionID
			if seenPairs[key] {
				continue
			}
			seenPairs[key] = true

			sc := scoreConflictRelevance(a, b, reqSpace, reqProjs, queryTokens)
			if sc <= 0 {
				continue
			}
			cp := ConflictPair{
				PositionAID: a.PositionID,
				PositionBID: b.PositionID,
				ClaimA:      TruncateUTF8Bytes(collapseSpaces(a.Proposition), 120),
				ConditionA:  TruncateUTF8Bytes(collapseSpaces(a.Condition), 80),
				AtA:         strings.TrimSpace(a.UpdatedAt),
				ClaimB:      TruncateUTF8Bytes(collapseSpaces(b.Proposition), 120),
				ConditionB:  TruncateUTF8Bytes(collapseSpaces(b.Condition), 80),
				AtB:         strings.TrimSpace(b.UpdatedAt),
				CanAskUser:  a.ContestAskedCnt < 1 && b.ContestAskedCnt < 1,
			}
			scored = append(scored, scoredPair{pair: cp, score: sc, key: key})
		}
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].key < scored[j].key
	})
	if len(scored) > 2 {
		scored = scored[:2]
	}
	if len(scored) == 0 {
		return nil
	}
	out := make([]ConflictPair, len(scored))
	for i, s := range scored {
		out[i] = s.pair
	}
	return out
}

func scoreConflictRelevance(a, b *stancev2.Position, reqSpace string, reqProjs map[string]bool, queryTokens map[string]bool) int {
	score := 0
	if reqSpace != "" {
		if strings.EqualFold(strings.TrimSpace(a.OriginSpace), reqSpace) || strings.EqualFold(strings.TrimSpace(b.OriginSpace), reqSpace) {
			score += 12
		}
	}
	for _, list := range [][]string{a.Projects, b.Projects} {
		for _, p := range list {
			if reqProjs[strings.ToLower(strings.TrimSpace(p))] {
				score += 15
			}
		}
	}
	pairTokens := tokenizeBriefTerms(a.Topic, a.Proposition, a.Condition, b.Topic, b.Proposition, b.Condition)
	overlap := 0
	for tok := range queryTokens {
		if pairTokens[tok] {
			overlap++
		}
	}
	score += overlap * 8
	return score
}

// AssembleTensionBrief clamps all fields to schema limits, enforces the hard
// serialized JSON byte cap (<= maxBytes <= 1536 B) using the deterministic
// priority trimming order, guarantees analogies serializes as [] when empty,
// stamps resp.Bytes == len(serialized), and verifies ZERO forbidden summary keys.
//
// Deterministic priority order (highest to lowest):
//  1. fork + evidence_gaps
//  2. conflict_pairs[0]
//  3. analogies[0] (mismatch_risk and source_refs[0] are NEVER truncated)
//  4. analogies[1]
//  5. open_slots
//  6. paired_ruler
func AssembleTensionBrief(resp *TensionBriefResponse, maxBytes int) ([]byte, error) {
	if resp == nil {
		return nil, errors.New("response is nil")
	}
	if maxBytes <= 0 || maxBytes > TensionBriefMaxBytes {
		maxBytes = TensionBriefMaxBytes
	}
	if maxBytes < TensionBriefMinBytes {
		maxBytes = TensionBriefMinBytes
	}

	if resp.SchemaVersion == "" {
		resp.SchemaVersion = TensionBriefSchemaVersion
	}
	if resp.Analogies == nil {
		resp.Analogies = []GatedAnalogy{}
	}

	// Enforce per-field schema bounds first.
	resp.TraceID = TruncateUTF8Bytes(strings.TrimSpace(resp.TraceID), 64)
	resp.Fork = TruncateUTF8Bytes(collapseSpaces(resp.Fork), 160)
	if len(resp.ConflictPairs) > 2 {
		resp.ConflictPairs = resp.ConflictPairs[:2]
	}
	for i := range resp.ConflictPairs {
		resp.ConflictPairs[i].ClaimA = TruncateUTF8Bytes(collapseSpaces(resp.ConflictPairs[i].ClaimA), 120)
		resp.ConflictPairs[i].ConditionA = TruncateUTF8Bytes(collapseSpaces(resp.ConflictPairs[i].ConditionA), 80)
		resp.ConflictPairs[i].ClaimB = TruncateUTF8Bytes(collapseSpaces(resp.ConflictPairs[i].ClaimB), 120)
		resp.ConflictPairs[i].ConditionB = TruncateUTF8Bytes(collapseSpaces(resp.ConflictPairs[i].ConditionB), 80)
	}
	if len(resp.OpenSlots) > 4 {
		resp.OpenSlots = resp.OpenSlots[:4]
	}
	for i := range resp.OpenSlots {
		resp.OpenSlots[i] = TruncateUTF8Bytes(collapseSpaces(resp.OpenSlots[i]), 96)
	}
	resp.OpenSlots = cleanUniqueStrings(resp.OpenSlots, 4)

	if len(resp.EvidenceGaps) > 3 {
		resp.EvidenceGaps = resp.EvidenceGaps[:3]
	}
	for i := range resp.EvidenceGaps {
		resp.EvidenceGaps[i].Ref = TruncateUTF8Bytes(strings.TrimSpace(resp.EvidenceGaps[i].Ref), 128)
		resp.EvidenceGaps[i].Note = TruncateUTF8Bytes(collapseSpaces(resp.EvidenceGaps[i].Note), 64)
	}

	if len(resp.Analogies) > MaxDeliveredAnalogies {
		resp.Analogies = resp.Analogies[:MaxDeliveredAnalogies]
	}
	for i := range resp.Analogies {
		a := &resp.Analogies[i]
		a.SharedStructure = TruncateUTF8Bytes(collapseSpaces(a.SharedStructure), 160)
		a.MismatchRisk = TruncateUTF8Bytes(collapseSpaces(a.MismatchRisk), 160)
		a.DoNotTransferIf = TruncateUTF8Bytes(collapseSpaces(a.DoNotTransferIf), 120)
		a.SourceRefs = cleanUniqueStrings(a.SourceRefs, 3)
		for j := range a.SourceRefs {
			a.SourceRefs[j] = TruncateUTF8Bytes(a.SourceRefs[j], 128)
		}
		if a.PairedRuler != nil {
			a.PairedRuler.Principle = TruncateUTF8Bytes(collapseSpaces(a.PairedRuler.Principle), 120)
			a.PairedRuler.FailureBoundary = TruncateUTF8Bytes(collapseSpaces(a.PairedRuler.FailureBoundary), 100)
		}
	}

	if len(resp.Warnings) > 3 {
		resp.Warnings = resp.Warnings[:3]
	}
	for i := range resp.Warnings {
		resp.Warnings[i] = TruncateUTF8Bytes(collapseSpaces(resp.Warnings[i]), 80)
	}
	resp.Warnings = cleanUniqueStrings(resp.Warnings, 3)

	raw, n, err := stampBriefBytes(resp)
	if err != nil {
		return nil, err
	}

	// Priority trimming loop until len(raw) <= maxBytes.
	// Step 1: drop paired_ruler (lowest priority — analogies[1] first, then analogies[0]).
	for i := len(resp.Analogies) - 1; i >= 0 && n > maxBytes; i-- {
		if resp.Analogies[i].PairedRuler != nil {
			resp.Analogies[i].PairedRuler = nil
			raw, n, err = stampBriefBytes(resp)
			if err != nil {
				return nil, err
			}
		}
	}

	// Step 2: trim open_slots from tail.
	for len(resp.OpenSlots) > 0 && n > maxBytes {
		resp.OpenSlots = resp.OpenSlots[:len(resp.OpenSlots)-1]
		raw, n, err = stampBriefBytes(resp)
		if err != nil {
			return nil, err
		}
	}

	// Step 3: drop analogies[1] before EVER touching analogies[0].mismatch_risk.
	if len(resp.Analogies) > 1 && n > maxBytes {
		resp.Analogies = resp.Analogies[:1]
		raw, n, err = stampBriefBytes(resp)
		if err != nil {
			return nil, err
		}
	}

	// Step 4: drop conflict_pairs[1] (retain conflict_pairs[0]).
	if len(resp.ConflictPairs) > 1 && n > maxBytes {
		resp.ConflictPairs = resp.ConflictPairs[:1]
		raw, n, err = stampBriefBytes(resp)
		if err != nil {
			return nil, err
		}
	}

	// Step 5: trim extra warnings (keep at most 1 if status is degraded).
	minWarnings := 0
	if resp.Status == BriefStatusDegraded {
		minWarnings = 1
	}
	for len(resp.Warnings) > minWarnings && n > maxBytes {
		resp.Warnings = resp.Warnings[:len(resp.Warnings)-1]
		raw, n, err = stampBriefBytes(resp)
		if err != nil {
			return nil, err
		}
	}

	// Step 6: trim secondary fields on analogies[0] WITHOUT truncating mismatch_risk or source_refs[0].
	if len(resp.Analogies) == 1 && n > maxBytes {
		for len(resp.Analogies[0].SourceRefs) > 1 && n > maxBytes {
			resp.Analogies[0].SourceRefs = resp.Analogies[0].SourceRefs[:len(resp.Analogies[0].SourceRefs)-1]
			raw, n, err = stampBriefBytes(resp)
			if err != nil {
				return nil, err
			}
		}
		if n > maxBytes && len(resp.Analogies[0].SharedStructure) > 64 {
			resp.Analogies[0].SharedStructure = TruncateUTF8Bytes(resp.Analogies[0].SharedStructure, 64)
			raw, n, err = stampBriefBytes(resp)
			if err != nil {
				return nil, err
			}
		}
		if n > maxBytes && len(resp.Analogies[0].DoNotTransferIf) > 64 {
			resp.Analogies[0].DoNotTransferIf = TruncateUTF8Bytes(resp.Analogies[0].DoNotTransferIf, 64)
			raw, n, err = stampBriefBytes(resp)
			if err != nil {
				return nil, err
			}
		}
	}

	// Step 7: if still over maxBytes (e.g. tight caller max_bytes=512 with heavy conflict+gaps),
	// drop analogies[0] cleanly rather than truncating mismatch_risk.
	if len(resp.Analogies) > 0 && n > maxBytes {
		resp.Analogies = []GatedAnalogy{}
		if resp.Status == BriefStatusOK {
			resp.Status = BriefStatusNoAnalogy
			if resp.NoAnalogyReason == "" {
				resp.NoAnalogyReason = NoAnalogyGateAllRejected
			}
		}
		raw, n, err = stampBriefBytes(resp)
		if err != nil {
			return nil, err
		}
	}

	// Step 8: trim conflict_pairs[0] optional fields, then claims, then drop if needed.
	if len(resp.ConflictPairs) > 0 && n > maxBytes {
		resp.ConflictPairs[0].ConditionA = ""
		resp.ConflictPairs[0].ConditionB = ""
		resp.ConflictPairs[0].AtA = ""
		resp.ConflictPairs[0].AtB = ""
		raw, n, err = stampBriefBytes(resp)
		if err != nil {
			return nil, err
		}
		if n > maxBytes {
			resp.ConflictPairs[0].ClaimA = TruncateUTF8Bytes(resp.ConflictPairs[0].ClaimA, 64)
			resp.ConflictPairs[0].ClaimB = TruncateUTF8Bytes(resp.ConflictPairs[0].ClaimB, 64)
			raw, n, err = stampBriefBytes(resp)
			if err != nil {
				return nil, err
			}
		}
		if n > maxBytes {
			resp.ConflictPairs = nil
			raw, n, err = stampBriefBytes(resp)
			if err != nil {
				return nil, err
			}
		}
	}

	// Step 9: trim evidence_gaps notes / tail and warnings / fork as final safety valve.
	for i := range resp.EvidenceGaps {
		if n <= maxBytes {
			break
		}
		if resp.EvidenceGaps[i].Note != "" {
			resp.EvidenceGaps[i].Note = ""
			raw, n, err = stampBriefBytes(resp)
			if err != nil {
				return nil, err
			}
		}
	}
	for len(resp.EvidenceGaps) > 0 && n > maxBytes {
		resp.EvidenceGaps = resp.EvidenceGaps[:len(resp.EvidenceGaps)-1]
		raw, n, err = stampBriefBytes(resp)
		if err != nil {
			return nil, err
		}
	}
	for len(resp.Warnings) > 0 && n > maxBytes {
		resp.Warnings = resp.Warnings[:len(resp.Warnings)-1]
		raw, n, err = stampBriefBytes(resp)
		if err != nil {
			return nil, err
		}
	}
	if n > maxBytes && len(resp.Fork) > 32 {
		excess := n - maxBytes
		target := len(resp.Fork) - excess - 4
		if target < 16 {
			target = 16
		}
		resp.Fork = TruncateUTF8Bytes(resp.Fork, target)
		raw, n, err = stampBriefBytes(resp)
		if err != nil {
			return nil, err
		}
	}

	if resp.Analogies == nil {
		resp.Analogies = []GatedAnalogy{}
		raw, n, err = stampBriefBytes(resp)
		if err != nil {
			return nil, err
		}
	}
	if n > maxBytes {
		return nil, fmt.Errorf("tension brief serialized size %d exceeds hard cap %d", n, maxBytes)
	}
	if HasForbiddenSummaryKey(raw) {
		return nil, errors.New("tension brief violated zero-summary invariant")
	}
	return raw, nil
}

func stampBriefBytes(resp *TensionBriefResponse) ([]byte, int, error) {
	if resp.Analogies == nil {
		resp.Analogies = []GatedAnalogy{}
	}
	var raw []byte
	var err error
	for i := 0; i < 4; i++ {
		raw, err = json.Marshal(resp)
		if err != nil {
			return nil, 0, err
		}
		if resp.Bytes == len(raw) {
			return raw, len(raw), nil
		}
		resp.Bytes = len(raw)
	}
	return raw, len(raw), nil
}

var forbiddenSummaryKeys = map[string]bool{
	"summary":  true,
	"digest":   true,
	"overview": true,
}

// HasForbiddenSummaryKey recursively checks a serialized JSON payload for any
// forbidden summary, digest, or overview object key.
func HasForbiddenSummaryKey(rawJSON []byte) bool {
	if len(rawJSON) == 0 {
		return false
	}
	var v any
	if err := json.Unmarshal(rawJSON, &v); err != nil {
		return false
	}
	return walkHasForbiddenSummaryKey(v)
}

func walkHasForbiddenSummaryKey(v any) bool {
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			if forbiddenSummaryKeys[strings.ToLower(strings.TrimSpace(k))] {
				return true
			}
			if walkHasForbiddenSummaryKey(child) {
				return true
			}
		}
	case []any:
		for _, item := range node {
			if walkHasForbiddenSummaryKey(item) {
				return true
			}
		}
	}
	return false
}

// tokenizeBriefTerms extracts normalized ASCII words (>=2 chars) and CJK
// 2-gram/token cues for fast O(1) lexical overlap scoring.
func tokenizeBriefTerms(parts ...string) map[string]bool {
	out := make(map[string]bool)
	for _, raw := range parts {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		var asciiBuf []rune
		var cjkRunes []rune
		flushASCII := func() {
			if len(asciiBuf) >= 2 {
				tok := string(asciiBuf)
				if !briefStopWords[tok] {
					out[tok] = true
				}
			}
			asciiBuf = asciiBuf[:0]
		}
		flushCJK := func() {
			if len(cjkRunes) >= 2 {
				for i := 0; i+1 < len(cjkRunes); i++ {
					out[string(cjkRunes[i:i+2])] = true
				}
			}
			cjkRunes = cjkRunes[:0]
		}
		for _, r := range s {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
				flushCJK()
				asciiBuf = append(asciiBuf, r)
			case unicode.Is(unicode.Han, r):
				flushASCII()
				cjkRunes = append(cjkRunes, r)
			default:
				flushASCII()
				flushCJK()
			}
		}
		flushASCII()
		flushCJK()
	}
	return out
}

var briefStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true,
	"that": true, "this": true, "into": true, "over": true, "when": true,
	"what": true, "where": true, "which": true, "should": true, "could": true,
	"would": true, "will": true, "have": true, "has": true, "are": true,
	"not": true, "but": true, "can": true, "our": true, "your": true,
}

func cloneStringSlice(in []string) []string {
	return slices.Clone(in)
}
