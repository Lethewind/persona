package analogy

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

//go:embed match.md
var matchSystemPrompt string

//go:embed match.schema.json
var matchSchemaBytes []byte

//go:embed gate.md
var gateSystemPrompt string

//go:embed gate.schema.json
var gateSchemaBytes []byte

const (
	analogyMatchModelStep = "analogy_match"
	analogyGateModelStep  = "analogy_gate"
	defaultMatchMaxTokens = 512
	defaultGateMaxTokens  = 1024
	maxGateCandidates     = 4

	// MinRemainingCallBudget is the minimum remaining budget required to attempt
	// a model call; requests with less remaining time degrade immediately.
	MinRemainingCallBudget = 150 * time.Millisecond
)

type fileFP struct {
	exists  bool
	size    int64
	modNano int64
	ino     uint64
}

func statFileFP(path string) fileFP {
	fi, err := os.Stat(path)
	if err != nil {
		return fileFP{}
	}
	fp := fileFP{
		exists:  true,
		size:    fi.Size(),
		modNano: fi.ModTime().UnixNano(),
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st != nil {
		fp.ino = st.Ino
	}
	return fp
}

// ReadOnlySnapshot is an immutable, lock-free view of the analogy and stance-v2
// files needed by online memory.tension_brief calls.
type ReadOnlySnapshot struct {
	Frames            []Frame
	FrameByID         map[string]Frame
	ActiveRulers      []*Ruler
	NegativeTransfers []NegativeTransferRecord
	Positions         map[string]*stancev2.Position
}

// SnapshotCache lazily reloads ReadOnlySnapshot only when any underlying file's
// (size, modNano, ino) fingerprint changes. It NEVER acquires Store.Lock(),
// stance-v2.lock, or analogy.lock.
type SnapshotCache struct {
	mu      sync.RWMutex
	dataDir string
	frames  fileFP
	rulers  fileFP
	neg     fileFP
	pos     fileFP
	snap    *ReadOnlySnapshot
}

// Load returns the current immutable ReadOnlySnapshot for dataDir without
// acquiring any file lock or mutating disk.
func (c *SnapshotCache) Load(dataDir string) (*ReadOnlySnapshot, error) {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		return &ReadOnlySnapshot{
			FrameByID: make(map[string]Frame),
			Positions: make(map[string]*stancev2.Position),
		}, nil
	}
	fFP := statFileFP(FramesPath(dir))
	rFP := statFileFP(RulersPath(dir))
	nFP := statFileFP(NegativeTransfersPath(dir))
	pFP := statFileFP(stancev2.PositionsPath(dir))

	if c != nil {
		c.mu.RLock()
		if c.snap != nil && c.dataDir == dir &&
			c.frames == fFP && c.rulers == rFP && c.neg == nFP && c.pos == pFP {
			s := c.snap
			c.mu.RUnlock()
			return s, nil
		}
		c.mu.RUnlock()
	}

	loaded, err := loadReadOnlySnapshot(dir)
	if err != nil {
		return nil, err
	}

	if c != nil {
		c.mu.Lock()
		c.dataDir = dir
		c.frames = fFP
		c.rulers = rFP
		c.neg = nFP
		c.pos = pFP
		c.snap = loaded
		c.mu.Unlock()
	}
	return loaded, nil
}

func loadReadOnlySnapshot(dataDir string) (*ReadOnlySnapshot, error) {
	frames, _, err := LoadFramesReadOnly(dataDir)
	if err != nil {
		return nil, err
	}
	frameByID := make(map[string]Frame, len(frames))
	for _, f := range frames {
		if f.FrameID != "" {
			frameByID[f.FrameID] = f
		}
	}

	rulSnap, err := LoadRulers(dataDir)
	if err != nil {
		return nil, err
	}
	var activeRulers []*Ruler
	for _, r := range rulSnap.Rulers {
		if r != nil && r.Status == RulerStatusActive && IsAllowedDomain(r.Domain) && isValidFailureBoundary(r.FailureBoundary) {
			activeRulers = append(activeRulers, r.Clone())
		}
	}
	sort.SliceStable(activeRulers, func(i, j int) bool {
		return rulerStrongerThan(activeRulers[i], activeRulers[j])
	})

	negRecs, _, err := LoadNegativeTransfersReadOnly(dataDir)
	if err != nil {
		return nil, err
	}

	posSnap, err := stancev2.LoadPositions(dataDir)
	if err != nil {
		return nil, err
	}
	positions := posSnap.Positions
	if positions == nil {
		positions = make(map[string]*stancev2.Position)
	}

	return &ReadOnlySnapshot{
		Frames:            frames,
		FrameByID:         frameByID,
		ActiveRulers:      activeRulers,
		NegativeTransfers: negRecs,
		Positions:         positions,
	}, nil
}

// EngineOptions controls one RunTensionBrief execution.
type EngineOptions struct {
	Mode              string // shadow | on
	ColdScanThreshold int    // <=0 defaults to DefaultColdScanThreshold (120)
	CoarseTopK        int    // <=0 defaults to DefaultCoarseTopK (20)
	PrivateKeywords   []string
	MemoryGuard       *history.MemoryGuard
	YieldFunc         func() bool
	Cache             *SnapshotCache
	Now               func() time.Time
	StartTime         time.Time // optional caller entry timestamp (t0) for end-to-end latency and budget tracking
	Deadline          time.Time // optional caller entry deadline (t0 + budget_ms) so queued time is deducted
	PersistTrace      bool
}

// TensionBriefRunResult returns the assembled brief, its exact serialized bytes,
// and the content-free audit trace record.
type TensionBriefRunResult struct {
	Response TensionBriefResponse
	RawJSON  []byte
	Trace    AnalogyTraceRecord
}

type matchInputPayload struct {
	Domain          string                `json:"domain"`
	CurrentFork     string                `json:"current_fork"`
	TensionPoles    []string              `json:"tension_poles,omitempty"`
	HardConstraints []string              `json:"hard_constraints,omitempty"`
	Stage           string                `json:"stage"`
	Candidates      []matchCandidateBrief `json:"candidates"`
}

type matchCandidateBrief struct {
	FrameID           string       `json:"frame_id"`
	Domain            string       `json:"domain"`
	Outcome           string       `json:"outcome"`
	CompactSummary    string       `json:"compact_summary"`
	TensionA          string       `json:"tension_a"`
	TensionB          string       `json:"tension_b"`
	BindingConstraint string       `json:"binding_constraint"`
	Soft              SoftFeatures `json:"soft"`
}

type matchOutputPayload struct {
	Candidates []struct {
		FrameID string `json:"frame_id"`
		Reason  string `json:"reason"`
	} `json:"candidates"`
}

type gateInputPayload struct {
	Domain          string           `json:"domain"`
	CurrentFork     string           `json:"current_fork"`
	TensionPoles    []string         `json:"tension_poles,omitempty"`
	HardConstraints []string         `json:"hard_constraints,omitempty"`
	Candidates      []gateFrameBrief `json:"candidates"`
}

type gateFrameBrief struct {
	FrameID           string       `json:"frame_id"`
	Domain            string       `json:"domain"`
	Outcome           string       `json:"outcome"`
	Actors            []string     `json:"actors"`
	TensionA          string       `json:"tension_a"`
	TensionB          string       `json:"tension_b"`
	BindingConstraint string       `json:"binding_constraint"`
	Move              string       `json:"move"`
	Because           string       `json:"because"`
	WouldFlipIf       string       `json:"would_flip_if"`
	Soft              SoftFeatures `json:"soft"`
}

type gateOutputPayload struct {
	Evaluations []gateEvalItem `json:"evaluations"`
	OpenSlots   []string       `json:"open_slots,omitempty"`
}

type gateEvalItem struct {
	FrameID                string `json:"frame_id"`
	Pass                   bool   `json:"pass"`
	HardConstraintConflict bool   `json:"hard_constraint_conflict"`
	SharedStructure        string `json:"shared_structure"`
	MismatchRisk           string `json:"mismatch_risk"`
	DoNotTransferIf        string `json:"do_not_transfer_if"`
}

// HasUnknownSoftFeature reports whether any soft feature cue on sf is "unknown".
func HasUnknownSoftFeature(sf SoftFeatures) bool {
	n := NormalizeSoftFeatures(sf)
	return n.Reversibility == SoftUnknown ||
		n.IncentiveMismatch == SoftUnknown ||
		n.ProxyMetricRisk == SoftUnknown ||
		n.TimeHorizon == SoftUnknown
}

// CoarseFilterFrames runs an O(N) soft-feature + tension-term coarse filter to
// select up to topK (default 20) candidates when active Frames exceed
// DefaultColdScanThreshold (120).
//
// Invariants:
//   - SoftFeatures equal to "unknown" NEVER receive a mismatch penalty and ALWAYS
//     pass every soft-feature predicate.
//   - Dedicated fallback slots ensure unknown-soft-feature candidates and
//     recent/held candidates are never starved out by distractors with populated
//     known soft features.
func CoarseFilterFrames(candidates []Frame, req TensionBriefRequest, topK int) []Frame {
	if topK <= 0 {
		topK = DefaultCoarseTopK
	}
	if len(candidates) <= topK {
		out := make([]Frame, len(candidates))
		copy(out, candidates)
		return out
	}

	queryToks := tokenizeBriefTerms(
		req.CurrentFork,
		strings.Join(req.TensionPoles, " "),
		strings.Join(req.HardConstraints, " "),
	)
	queryIrreversible := hasIrreversibleCue(req.CurrentFork, req.HardConstraints)
	queryIncentive := hasIncentiveCue(req.CurrentFork, req.TensionPoles)
	queryProxy := hasProxyMetricCue(req.CurrentFork, req.TensionPoles)

	type scoredFrame struct {
		frame       Frame
		score       int
		tensionHits int
		hasUnknown  bool
		isHeld      bool
	}
	scored := make([]scoredFrame, 0, len(candidates))
	for _, f := range candidates {
		sf := NormalizeSoftFeatures(f.Soft)
		hasUnk := HasUnknownSoftFeature(sf)

		// O(1) token set lookup against tension terms and compact structural cues.
		frameToks := tokenizeBriefTerms(
			strings.Join(sf.TensionTerms, " "),
			f.TensionA,
			f.TensionB,
			f.CompactSummary,
			f.BindingConstraint,
		)
		hits := 0
		for tok := range queryToks {
			if frameToks[tok] {
				hits++
			}
		}

		sc := hits * 20
		// Soft-feature compatibility: "unknown" is scored identically to a known match
		// so unknown-soft frames never suffer a score disadvantage against populated
		// distractors, while known non-matches are never hard-dropped.
		if queryIrreversible {
			switch sf.Reversibility {
			case ReversibilityIrreversible, ReversibilityCostly, SoftUnknown:
				sc += 10
			}
		} else if sf.Reversibility == SoftUnknown {
			sc += 2
		}
		if queryIncentive {
			switch sf.IncentiveMismatch {
			case SoftYes, SoftUnknown:
				sc += 10
			}
		} else if sf.IncentiveMismatch == SoftUnknown {
			sc += 2
		}
		if queryProxy {
			switch sf.ProxyMetricRisk {
			case SoftYes, SoftUnknown:
				sc += 10
			}
		} else if sf.ProxyMetricRisk == SoftUnknown {
			sc += 2
		}

		if f.Domain == req.Domain {
			sc += 4
		}
		isHeld := NormalizeOutcome(f.Outcome) == OutcomeHeld
		if isHeld {
			sc += 5
		}

		scored = append(scored, scoredFrame{
			frame:       f,
			score:       sc,
			tensionHits: hits,
			hasUnknown:  hasUnk,
			isHeld:      isHeld,
		})
	}

	// Primary ranking: score desc, tensionHits desc, UpdatedAt desc, FrameID asc.
	byScore := make([]scoredFrame, len(scored))
	copy(byScore, scored)
	sort.SliceStable(byScore, func(i, j int) bool {
		if byScore[i].score != byScore[j].score {
			return byScore[i].score > byScore[j].score
		}
		if byScore[i].tensionHits != byScore[j].tensionHits {
			return byScore[i].tensionHits > byScore[j].tensionHits
		}
		if byScore[i].frame.UpdatedAt != byScore[j].frame.UpdatedAt {
			return byScore[i].frame.UpdatedAt > byScore[j].frame.UpdatedAt
		}
		return byScore[i].frame.FrameID < byScore[j].frame.FrameID
	})

	selected := make([]Frame, 0, topK)
	picked := make(map[string]bool, topK)
	add := func(f Frame) bool {
		if len(selected) >= topK || picked[f.FrameID] {
			return false
		}
		picked[f.FrameID] = true
		selected = append(selected, f)
		return true
	}

	// Slot budget:
	//  - Primary top structural/tension-scored pool (protected at 60% of topK = 12)
	//    so top-ranked known-match frames are never displaced by low-scoring unknown frames
	//  - Guaranteed unknown-soft-feature pool (scales from 20% up to 30% of topK = 6
	//    when >4 unknown-soft frames exist)
	//  - Guaranteed newest / highest-verification (held) fallback pool (remaining 10-20%)
	//  - Fill any unused slots from primary ranked pool.
	unknownCount := 0
	for _, s := range scored {
		if s.hasUnknown {
			unknownCount++
		}
	}
	primaryFloor := (topK * 6) / 10
	unknownCap := max(2, (topK*3)/10)
	unknownSlots := max(2, topK/5)
	if unknownCount > unknownSlots {
		unknownSlots = min(unknownCount, unknownCap)
	}
	fallbackSlots := max(2, topK-primaryFloor-unknownSlots)
	if unknownSlots > topK-fallbackSlots {
		unknownSlots = max(0, topK-fallbackSlots)
	}
	primarySlots := topK - unknownSlots - fallbackSlots
	if primarySlots < 1 {
		primarySlots = topK
		unknownSlots = 0
		fallbackSlots = 0
	}

	for _, s := range byScore {
		if len(selected) >= primarySlots {
			break
		}
		add(s.frame)
	}

	if unknownSlots > 0 {
		added := 0
		for _, s := range byScore {
			if added >= unknownSlots {
				break
			}
			if s.hasUnknown && add(s.frame) {
				added++
			}
		}
	}

	if fallbackSlots > 0 {
		byFreshHeld := make([]scoredFrame, len(scored))
		copy(byFreshHeld, scored)
		sort.SliceStable(byFreshHeld, func(i, j int) bool {
			if byFreshHeld[i].isHeld != byFreshHeld[j].isHeld {
				return byFreshHeld[i].isHeld
			}
			if byFreshHeld[i].frame.UpdatedAt != byFreshHeld[j].frame.UpdatedAt {
				return byFreshHeld[i].frame.UpdatedAt > byFreshHeld[j].frame.UpdatedAt
			}
			return byFreshHeld[i].frame.FrameID < byFreshHeld[j].frame.FrameID
		})
		added := 0
		for _, s := range byFreshHeld {
			if added >= fallbackSlots {
				break
			}
			if add(s.frame) {
				added++
			}
		}
	}

	for _, s := range byScore {
		if len(selected) >= topK {
			break
		}
		add(s.frame)
	}

	return selected
}

// RunTensionBrief executes the adaptive two-stage analogy engine and difference-first
// Analogy Gate, assembling a pure unresolved tension brief strictly <= max_bytes (1536 B)
// with zero summary fields.
//
// Model timeouts, rate limits, ErrPaused, and VmRSS yield conditions NEVER return
// a blocking error: they immediately degrade to status="degraded" while preserving
// deterministic conflict_pairs and evidence_gaps.
func RunTensionBrief(
	ctx context.Context,
	dataDir string,
	m model.Model,
	rt *model.Route,
	req TensionBriefRequest,
	opts EngineOptions,
) (TensionBriefRunResult, error) {
	if err := ValidateAndNormalizeTensionBriefRequest(&req); err != nil {
		return TensionBriefRunResult{}, err
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	entryStart := opts.StartTime.UTC()
	if entryStart.IsZero() {
		entryStart = nowFn().UTC()
	}
	nowStr := entryStart.Format(time.RFC3339)

	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode != "on" {
		mode = "shadow"
	}
	traceID := DeterministicTraceID(entryStart, req.SessionID, req.Domain, req.CurrentFork)
	trace := AnalogyTraceRecord{
		TraceID:     traceID,
		RecordedAt:  nowStr,
		Day:         entryStart.Format("2006-01-02"),
		SessionHash: hashSessionID(req.SessionID),
		Trigger:     req.Trigger,
		Mode:        mode,
		Domain:      req.Domain,
		Stage:       "none",
	}

	resp := TensionBriefResponse{
		SchemaVersion: TensionBriefSchemaVersion,
		Mode:          mode,
		TraceID:       traceID,
		Fork:          req.CurrentFork,
		EvidenceGaps:  BuildEvidenceGaps(req.KnownEvidenceStates),
		Analogies:     []GatedAnalogy{},
	}

	finalize := func() (TensionBriefRunResult, error) {
		raw, err := AssembleTensionBrief(&resp, req.MaxBytes)
		if err != nil {
			return TensionBriefRunResult{}, err
		}
		trace.Status = resp.Status
		trace.NoAnalogyReason = resp.NoAnalogyReason
		trace.DeliveredCount = len(resp.Analogies)
		trace.DeliveredFrameIDs = nil
		trace.PairedRulerIDs = nil
		for _, a := range resp.Analogies {
			trace.DeliveredFrameIDs = append(trace.DeliveredFrameIDs, a.FrameID)
			if a.PairedRuler != nil && a.PairedRuler.RulerID != "" {
				trace.PairedRulerIDs = append(trace.PairedRulerIDs, a.PairedRuler.RulerID)
			}
		}
		trace.BareRulerCount = 0
		trace.ConflictPairsCount = len(resp.ConflictPairs)
		trace.EvidenceGapsCount = len(resp.EvidenceGaps)
		trace.Bytes = resp.Bytes
		trace.SummaryFieldLeak = HasForbiddenSummaryKey(raw)
		trace.LatencyMS = max(int64(0), nowFn().UTC().Sub(entryStart).Milliseconds())
		trace.Warnings = cloneStringSlice(resp.Warnings)

		if opts.PersistTrace && strings.TrimSpace(dataDir) != "" {
			_, _ = AppendTraceNonBlocking(dataDir, trace)
		}
		return TensionBriefRunResult{
			Response: resp,
			RawJSON:  raw,
			Trace:    trace,
		}, nil
	}

	// Hard Domain Wall: health domain returns first-class no_analogy with ZERO model calls.
	if IsHealthDomain(req.Domain) {
		resp.Status = BriefStatusNoAnalogy
		resp.NoAnalogyReason = NoAnalogyDomainHealthBlocked
		return finalize()
	}

	// Lock-free read-only snapshot load.
	var snap *ReadOnlySnapshot
	var snapErr error
	if opts.Cache != nil {
		snap, snapErr = opts.Cache.Load(dataDir)
	} else if strings.TrimSpace(dataDir) != "" {
		snap, snapErr = loadReadOnlySnapshot(dataDir)
	} else {
		snap = &ReadOnlySnapshot{
			FrameByID: make(map[string]Frame),
			Positions: make(map[string]*stancev2.Position),
		}
	}
	if snapErr != nil {
		resp.Status = BriefStatusDegraded
		resp.Warnings = append(resp.Warnings, "analogy_snapshot_read_error")
		return finalize()
	}

	// Deterministic conflict pairs from stance-shadow-v2/positions.json (always populated
	// and re-checked against current private keywords on both sides).
	resp.ConflictPairs = BuildConflictPairs(req, snap.Positions, opts.PrivateKeywords...)

	// Filter eligible active Frames.
	excludeSet := make(map[string]bool, len(req.ExcludeFrameIDs))
	for _, id := range req.ExcludeFrameIDs {
		excludeSet[id] = true
	}

	activeTotal := 0
	var eligibleBeforeNeg []Frame
	for _, f := range snap.Frames {
		if NormalizeFrameStatus(f.Status) != FrameStatusActive {
			continue
		}
		if IsHealthDomain(f.Domain) || !IsAllowedDomain(f.Domain) {
			continue
		}
		activeTotal++
		if excludeSet[f.FrameID] {
			continue
		}
		// Life domain Frames participate ONLY in owner-private spaces.
		if NormalizeAllowedDomain(f.Domain) == DomainLife && !req.IsOwnerPrivateSpace {
			continue
		}
		if len(f.SourceRefs) == 0 {
			continue
		}
		eligibleBeforeNeg = append(eligibleBeforeNeg, f)
	}
	trace.ActiveFramesTotal = activeTotal
	trace.CandidatesScanned = len(eligibleBeforeNeg)

	if len(eligibleBeforeNeg) == 0 {
		if activeTotal == 0 && mode == "shadow" {
			resp.Status = BriefStatusShadowEmpty
		} else {
			resp.Status = BriefStatusNoAnalogy
		}
		resp.NoAnalogyReason = NoAnalogyNoCandidateFrames
		return finalize()
	}

	// Negative-transfer pre-filter: 100% block matching (frame_id, target_tension).
	var candidates []Frame
	negFiltered := 0
	for _, f := range eligibleBeforeNeg {
		if blocked, _ := IsNegativeTransferBlocked(snap.NegativeTransfers, f.FrameID, req.CurrentFork, req.TensionPoles); blocked {
			negFiltered++
			continue
		}
		candidates = append(candidates, f)
	}
	trace.NegTransferFiltered = negFiltered
	trace.CandidatesAfterNegFilter = len(candidates)

	if len(candidates) == 0 {
		resp.Status = BriefStatusNoAnalogy
		resp.NoAnalogyReason = NoAnalogyNegativeTransferBlocked
		return finalize()
	}

	// Check budget, VmRSS guard, pause/yield, and model/route availability BEFORE calling models.
	budget := time.Duration(req.BudgetMS) * time.Millisecond
	deadline := opts.Deadline.UTC()
	if deadline.IsZero() {
		deadline = entryStart.Add(budget)
	}
	shouldDegrade := func() (bool, string) {
		if ctx != nil && ctx.Err() != nil {
			return true, "analogy_context_canceled"
		}
		if opts.YieldFunc != nil && opts.YieldFunc() {
			return true, "analogy_background_yielded"
		}
		if opts.MemoryGuard != nil {
			if y, _ := opts.MemoryGuard.ShouldYield(); y {
				return true, "analogy_memory_rss_yielded"
			}
		}
		if deadline.Sub(nowFn().UTC()) < MinRemainingCallBudget {
			return true, "analogy_budget_exhausted"
		}
		return false, ""
	}
	degradeWith := func(warn string) (TensionBriefRunResult, error) {
		resp.Status = BriefStatusDegraded
		resp.NoAnalogyReason = ""
		resp.Analogies = []GatedAnalogy{}
		if warn != "" {
			resp.Warnings = append(resp.Warnings, warn)
		}
		return finalize()
	}

	if d, reason := shouldDegrade(); d {
		return degradeWith(reason)
	}
	if m == nil {
		return degradeWith("analogy_model_unavailable")
	}
	if rt == nil {
		trace.ForbiddenGPTBlocked++
		return degradeWith("analogy_no_allowed_model")
	}
	cleanRoute, rerr := stance.SanitizeNoGPTRoute(rt)
	if rerr != nil {
		trace.ForbiddenGPTBlocked++
		return degradeWith("analogy_no_allowed_model")
	}

	// Adaptive two-stage candidate selection.
	threshold := opts.ColdScanThreshold
	if threshold <= 0 {
		threshold = DefaultColdScanThreshold
	}
	topK := opts.CoarseTopK
	if topK <= 0 {
		topK = DefaultCoarseTopK
	}

	stage1Frames := candidates
	if len(candidates) <= threshold {
		trace.Stage = "full_scan"
		trace.CandidatesAfterCoarse = len(candidates)
	} else {
		trace.Stage = "coarse_rerank"
		stage1Frames = CoarseFilterFrames(candidates, req, topK)
		trace.CandidatesAfterCoarse = len(stage1Frames)
	}

	// Build allowed map strictly from stage1Frames.
	allowedStage1 := make(map[string]Frame, len(stage1Frames))
	for _, f := range stage1Frames {
		allowedStage1[f.FrameID] = f
	}

	// Bound all model calls strictly inside the remaining budget from entryStart (t0).
	remBudget := deadline.Sub(nowFn().UTC())
	if remBudget < MinRemainingCallBudget {
		return degradeWith("analogy_budget_exhausted")
	}
	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(baseCtx, remBudget)
	defer cancel()

	recordModel := func(resp model.Response) {
		if resp.Model != "" {
			if trace.ModelCallsByID == nil {
				trace.ModelCallsByID = make(map[string]int)
			}
			trace.ModelCallsByID[resp.Model]++
		}
		trace.InTokens += resp.InTokens
		trace.OutTokens += resp.OutTokens
	}

	classifyModelDegrade := func(err error) string {
		if errors.Is(err, errForbiddenModelResponse) {
			trace.ForbiddenGPTCalls++
			return "analogy_no_allowed_model"
		}
		if errors.Is(err, stance.ErrNoAllowedModel) {
			trace.ForbiddenGPTBlocked++
			return "analogy_no_allowed_model"
		}
		if errors.Is(err, model.ErrPaused) {
			return "analogy_model_paused"
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return "analogy_model_timeout"
		}
		if errors.Is(err, model.ErrUnavailable) {
			return "analogy_model_unavailable"
		}
		return "analogy_model_timeout_or_yielded"
	}

	// Stage 1: Compact structural match call.
	matchViews := make([]matchCandidateBrief, 0, len(stage1Frames))
	for _, f := range stage1Frames {
		matchViews = append(matchViews, matchCandidateBrief{
			FrameID:           f.FrameID,
			Domain:            f.Domain,
			Outcome:           NormalizeOutcome(f.Outcome),
			CompactSummary:    TruncateUTF8Bytes(f.CompactSummary, MaxCompactSummaryBytes),
			TensionA:          TruncateUTF8Bytes(f.TensionA, 96),
			TensionB:          TruncateUTF8Bytes(f.TensionB, 96),
			BindingConstraint: TruncateUTF8Bytes(f.BindingConstraint, 96),
			Soft:              NormalizeSoftFeatures(f.Soft),
		})
	}
	matchPayload := matchInputPayload{
		Domain:          req.Domain,
		CurrentFork:     req.CurrentFork,
		TensionPoles:    req.TensionPoles,
		HardConstraints: req.HardConstraints,
		Stage:           trace.Stage,
		Candidates:      matchViews,
	}
	matchJSON, err := json.Marshal(matchPayload)
	if err != nil {
		return degradeWith("analogy_marshal_error")
	}

	remSec := max(1, int(deadline.Sub(nowFn().UTC()).Seconds())+1)
	matchResp, merr := completeNoGPT(callCtx, m, cleanRoute, model.Request{
		Step:         analogyMatchModelStep,
		Tier:         model.Small,
		System:       matchSystemPrompt,
		User:         string(matchJSON),
		MaxTokens:    defaultMatchMaxTokens,
		Schema:       json.RawMessage(matchSchemaBytes),
		Timeout:      remSec,
		StrictModels: true,
		CacheSystem:  true,
	})
	if merr != nil {
		return degradeWith(classifyModelDegrade(merr))
	}
	recordModel(matchResp)

	parsedMatch, perr := parseMatchOutput(matchResp.Text)
	if perr != nil {
		return degradeWith("analogy_match_unreadable")
	}

	var gateFrames []Frame
	seenGateID := make(map[string]bool, maxGateCandidates)
	for _, cand := range parsedMatch.Candidates {
		fid := strings.TrimSpace(cand.FrameID)
		if fid == "" || seenGateID[fid] {
			continue
		}
		fr, ok := allowedStage1[fid]
		if !ok {
			continue
		}
		seenGateID[fid] = true
		gateFrames = append(gateFrames, fr)
		if len(gateFrames) >= maxGateCandidates {
			break
		}
	}
	if len(gateFrames) == 0 {
		resp.Status = BriefStatusNoAnalogy
		if negFiltered > 0 && len(candidates) == 0 {
			resp.NoAnalogyReason = NoAnalogyNegativeTransferBlocked
		} else {
			resp.NoAnalogyReason = NoAnalogyGateAllRejected
		}
		return finalize()
	}

	// Re-check budget and VmRSS before Stage 2 (Analogy Gate).
	if d, reason := shouldDegrade(); d {
		return degradeWith(reason)
	}

	// Stage 2: Difference-First Analogy Gate.
	gateViews := make([]gateFrameBrief, 0, len(gateFrames))
	gateByID := make(map[string]Frame, len(gateFrames))
	for _, f := range gateFrames {
		gateByID[f.FrameID] = f
		gateViews = append(gateViews, gateFrameBrief{
			FrameID:           f.FrameID,
			Domain:            f.Domain,
			Outcome:           NormalizeOutcome(f.Outcome),
			Actors:            f.Actors,
			TensionA:          f.TensionA,
			TensionB:          f.TensionB,
			BindingConstraint: f.BindingConstraint,
			Move:              f.Move,
			Because:           f.Because,
			WouldFlipIf:       f.WouldFlipIf,
			Soft:              NormalizeSoftFeatures(f.Soft),
		})
	}
	gatePayload := gateInputPayload{
		Domain:          req.Domain,
		CurrentFork:     req.CurrentFork,
		TensionPoles:    req.TensionPoles,
		HardConstraints: req.HardConstraints,
		Candidates:      gateViews,
	}
	gateJSON, err := json.Marshal(gatePayload)
	if err != nil {
		return degradeWith("analogy_marshal_error")
	}

	remSec = max(1, int(deadline.Sub(nowFn().UTC()).Seconds())+1)
	gateResp, gerr := completeNoGPT(callCtx, m, cleanRoute, model.Request{
		Step:         analogyGateModelStep,
		Tier:         model.Small,
		System:       gateSystemPrompt,
		User:         string(gateJSON),
		MaxTokens:    defaultGateMaxTokens,
		Schema:       json.RawMessage(gateSchemaBytes),
		Timeout:      remSec,
		StrictModels: true,
		CacheSystem:  true,
	})
	if gerr != nil {
		return degradeWith(classifyModelDegrade(gerr))
	}
	recordModel(gateResp)

	parsedGate, pgerr := parseGateOutput(gateResp.Text)
	if pgerr != nil {
		return degradeWith("analogy_gate_unreadable")
	}

	// Collect privacy-checked open_slots from gate (optional).
	for _, slot := range parsedGate.OpenSlots {
		s := TruncateUTF8Bytes(collapseSpaces(slot), 96)
		if s == "" {
			continue
		}
		if len(opts.PrivateKeywords) > 0 && triage.PrivateLine(s, opts.PrivateKeywords) {
			continue
		}
		resp.OpenSlots = append(resp.OpenSlots, s)
		if len(resp.OpenSlots) >= 4 {
			break
		}
	}

	// Deterministic Code Gate over model gate evaluations.
	var delivered []GatedAnalogy
	seenDelivered := make(map[string]bool, MaxDeliveredAnalogies)
	for _, ev := range parsedGate.Evaluations {
		fid := strings.TrimSpace(ev.FrameID)
		if fid == "" || seenDelivered[fid] {
			continue
		}
		fr, ok := gateByID[fid]
		if !ok {
			continue
		}
		trace.GateEvaluated++

		// Re-verify negative transfer blocklist deterministically.
		if blocked, _ := IsNegativeTransferBlocked(snap.NegativeTransfers, fr.FrameID, req.CurrentFork, req.TensionPoles); blocked {
			trace.GateRejected++
			trace.NegTransferFiltered++
			continue
		}
		if !ev.Pass || ev.HardConstraintConflict {
			trace.GateRejected++
			continue
		}
		shared := TruncateUTF8Bytes(collapseSpaces(ev.SharedStructure), 160)
		mismatch := TruncateUTF8Bytes(collapseSpaces(ev.MismatchRisk), 160)
		doNot := TruncateUTF8Bytes(collapseSpaces(ev.DoNotTransferIf), 120)

		// Hard gate: mismatch_risk is REQUIRED and cannot be blank or placeholder.
		if !isConcreteGateField(mismatch) {
			trace.GateRejected++
			trace.MissingMismatchDropped++
			continue
		}
		if !isConcreteGateField(doNot) || !isConcreteGateField(shared) {
			trace.GateRejected++
			continue
		}
		// Deterministic hard constraint contradiction safeguard.
		if hasObviousHardConstraintConflict(req.HardConstraints, fr) {
			trace.GateRejected++
			continue
		}
		// Life domain privacy re-verification.
		dom := NormalizeAllowedDomain(fr.Domain)
		if dom == "" || (dom == DomainLife && !req.IsOwnerPrivateSpace) {
			trace.GateRejected++
			continue
		}
		// Privacy keyword check on all emitted text.
		if len(opts.PrivateKeywords) > 0 &&
			(triage.PrivateLine(shared, opts.PrivateKeywords) ||
				triage.PrivateLine(mismatch, opts.PrivateKeywords) ||
				triage.PrivateLine(doNot, opts.PrivateKeywords)) {
			trace.GateRejected++
			continue
		}
		refs := cleanUniqueStrings(fr.SourceRefs, 3)
		if len(refs) == 0 {
			trace.GateRejected++
			continue
		}

		outcome := NormalizeOutcome(fr.Outcome)
		if outcome == OutcomeRegretted {
			resp.Warnings = append(resp.Warnings, "regretted_analogy_caution:"+fr.FrameID)
			if !strings.Contains(strings.ToLower(mismatch), "regret") && !strings.Contains(mismatch, "后悔") {
				mismatch = TruncateUTF8Bytes("Caution (regretted precedent): "+mismatch, 160)
			}
		}

		ga := GatedAnalogy{
			FrameID:         fr.FrameID,
			OriginDomain:    dom,
			Outcome:         outcome,
			SharedStructure: shared,
			MismatchRisk:    mismatch,
			DoNotTransferIf: doNot,
			SourceRefs:      refs,
		}
		if dom == DomainLife {
			ga.LifePersonalOnly = true
			ga.OriginSpace = strings.TrimSpace(fr.OriginSpace)
		}

		// Attach strongest matching active PairedRuler (NEVER delivered bare).
		if pr := findPairedRulerForFrame(fr, snap.ActiveRulers); pr != nil {
			ga.PairedRuler = pr
		}

		seenDelivered[fid] = true
		trace.GatePassed++
		delivered = append(delivered, ga)
		if len(delivered) >= MaxDeliveredAnalogies {
			break
		}
	}

	if len(delivered) == 0 {
		resp.Status = BriefStatusNoAnalogy
		if trace.NegTransferFiltered > 0 && trace.GatePassed == 0 && trace.GateEvaluated == 0 {
			resp.NoAnalogyReason = NoAnalogyNegativeTransferBlocked
		} else {
			resp.NoAnalogyReason = NoAnalogyGateAllRejected
		}
		resp.Analogies = []GatedAnalogy{}
		return finalize()
	}

	resp.Status = BriefStatusOK
	resp.NoAnalogyReason = ""
	resp.Analogies = delivered
	return finalize()
}

var invalidGatePlaceholders = map[string]bool{
	"":                true,
	"none":            true,
	"n/a":             true,
	"na":              true,
	"unknown":         true,
	"null":            true,
	"-":               true,
	"no risk":         true,
	"no mismatch":     true,
	"context differs": true,
	"无":               true,
	"暂无":              true,
	"没有":              true,
}

func isConcreteGateField(s string) bool {
	norm := strings.ToLower(collapseSpaces(s))
	if invalidGatePlaceholders[norm] {
		return false
	}
	return utf8.RuneCountInString(norm) >= 4
}

func hasObviousHardConstraintConflict(reqConstraints []string, fr Frame) bool {
	if len(reqConstraints) == 0 {
		return false
	}
	moveLower := strings.ToLower(fr.Move)
	for _, hc := range reqConstraints {
		h := strings.ToLower(strings.TrimSpace(hc))
		if h == "" {
			continue
		}
		// Block obvious regulatory/compliance/irreversible bypasses.
		if (strings.Contains(h, "never bypass") || strings.Contains(h, "prohibited") || strings.Contains(h, "forbidden") || strings.Contains(h, "mandatory compliance")) &&
			(strings.Contains(moveLower, "bypass") || strings.Contains(moveLower, "skip compliance") || strings.Contains(moveLower, "ignore audit")) {
			return true
		}
		if (strings.Contains(h, "no external") || strings.Contains(h, "data residency") || strings.Contains(h, "cannot outsource")) &&
			(strings.Contains(moveLower, "outsource") || strings.Contains(moveLower, "third-party vendor")) {
			return true
		}
	}
	return false
}

func findPairedRulerForFrame(fr Frame, activeRulers []*Ruler) *PairedRuler {
	dom := NormalizeAllowedDomain(fr.Domain)
	if dom == "" || fr.FrameID == "" {
		return nil
	}
	for _, r := range activeRulers {
		if r == nil || r.Status != RulerStatusActive || NormalizeAllowedDomain(r.Domain) != dom {
			continue
		}
		if !isValidFailureBoundary(r.FailureBoundary) {
			continue
		}
		if slices.Contains(r.SupportingFrames, fr.FrameID) {
			return &PairedRuler{
				RulerID:         r.RulerID,
				Principle:       TruncateUTF8Bytes(collapseSpaces(r.Principle), 120),
				FailureBoundary: TruncateUTF8Bytes(collapseSpaces(r.FailureBoundary), 100),
			}
		}
	}
	return nil
}

func hasIrreversibleCue(fork string, constraints []string) bool {
	s := strings.ToLower(fork + " " + strings.Join(constraints, " "))
	for _, cue := range []string{"irreversible", "lock-in", "lock in", "migration", "contract", "outsource", "compliance", "regulatory", "不可逆", "锁定", "合规"} {
		if strings.Contains(s, cue) {
			return true
		}
	}
	return false
}

func hasIncentiveCue(fork string, poles []string) bool {
	s := strings.ToLower(fork + " " + strings.Join(poles, " "))
	for _, cue := range []string{"incentive", "vendor", "partner", "commission", "misalign", "agency", "激励", "博弈", "外包"} {
		if strings.Contains(s, cue) {
			return true
		}
	}
	return false
}

func hasProxyMetricCue(fork string, poles []string) bool {
	s := strings.ToLower(fork + " " + strings.Join(poles, " "))
	for _, cue := range []string{"metric", "kpi", "proxy", "vanity", "score", "gaming", "指标", "考核"} {
		if strings.Contains(s, cue) {
			return true
		}
	}
	return false
}

func parseMatchOutput(raw string) (matchOutputPayload, error) {
	s := stripJSONCodeFence(raw)
	if s == "" {
		return matchOutputPayload{}, errors.New("empty match model response")
	}
	var out matchOutputPayload
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return matchOutputPayload{}, err
	}
	return out, nil
}

func parseGateOutput(raw string) (gateOutputPayload, error) {
	s := stripJSONCodeFence(raw)
	if s == "" {
		return gateOutputPayload{}, errors.New("empty gate model response")
	}
	var out gateOutputPayload
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return gateOutputPayload{}, err
	}
	return out, nil
}
