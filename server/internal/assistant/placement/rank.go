package placement

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	giB = int64(1) << 30

	// RecommendMinMemoryBytes is the healthy-candidate available memory floor (4 GiB)
	// for automatic selection when no explicit memory floor overrides it.
	RecommendMinMemoryBytes = 4 * giB

	// SlotMemoryBytes is the memory budget per target concurrent Agent slot (2.5 GiB).
	SlotMemoryBytes = int64(2.5 * float64(giB))

	// SlotDiskBytes is the free-disk budget per target concurrent Agent slot (10 GiB)
	// when a node reports disk space, preventing low-disk hosts with large RAM from
	// taking the same concurrency score as hosts with healthy disk headroom.
	SlotDiskBytes = 10 * giB

	// LowDiskHeadroomBytes marks tight free disk space (below 20 GiB).
	LowDiskHeadroomBytes = 20 * giB

	// CriticalDiskHeadroomBytes marks critically low free disk space (below 10 GiB).
	CriticalDiskHeadroomBytes = 10 * giB

	// RatioBucketScale quantizes active/effective_slots to 0.01 steps so near-equal
	// ratios break ties toward more available memory while preserving strict weak ordering.
	RatioBucketScale = 100.0

	// minDiskSlots avoids division by zero when a host reports near-zero disk bytes
	// and no hard free-disk floor excluded it.
	minDiskSlots = 0.1

	admissionProcsKey = "assistant-tasks.admission_procs"
)

// Hit is one machine-level placement filter or exclusion finding.
type Hit struct {
	key  string
	args i18n.Args
}

// NewHit constructs a Hit from a stable key and optional localization arguments.
func NewHit(key string, args i18n.Args) Hit {
	return Hit{key: key, args: args}
}

// CandidateScore is the deterministic ranking tuple for one eligible placement candidate.
type CandidateScore struct {
	machineID            string
	diskTier             int
	manifestMatch        int
	freeSlots            int
	ratioBucket          int64
	slotRatio            float64
	availableMemoryBytes int64
	diskFreeGiB          int64 // -1 when disk metrics are unreported
	loadPerCore          float64
}

// MachineID returns the scored candidate's machine identifier.
func (s CandidateScore) MachineID() string { return s.machineID }

// SlotRatio returns the candidate's active-to-effective-slots ratio.
func (s CandidateScore) SlotRatio() float64 { return s.slotRatio }

// LoadPerCore returns the candidate's 1-minute load per core (0 when unreported).
func (s CandidateScore) LoadPerCore() float64 { return s.loadPerCore }

// FreeSlots returns how many new starts the dynamic headroom rule estimates for this candidate.
func (s CandidateScore) FreeSlots() int { return s.freeSlots }

// WithFreeSlots replaces the estimate after the caller has applied the resolved memory floor,
// swap reading and workload budget.
func (s CandidateScore) WithFreeSlots(n int) CandidateScore {
	s.freeSlots = max(n, 0)
	return s
}

// ManifestMatch reports whether the candidate received a soft manifest constraint match bonus.
func (s CandidateScore) ManifestMatch() bool { return s.manifestMatch > 0 }

// WithManifestMatch marks whether a candidate satisfied declared manifest constraints for soft ranking preference.
func (s CandidateScore) WithManifestMatch(matched bool) CandidateScore {
	if matched {
		s.manifestMatch = 1
	} else {
		s.manifestMatch = 0
	}
	return s
}

// EffectiveDiskFree extracts the bottleneck free disk space from a node's sample.
// When writable per-mount disks are reported (#25916), the disk with the least free space wins;
// otherwise it falls back to the sample's system disk reading. Unreported or ambiguous readings
// return nil so ranking degrades safely.
func EffectiveDiskFree(disks []proto.DiskSpace, diskUsed, diskTotal int64) (free, total *int64, mount string) {
	var low *proto.DiskSpace
	for i := range disks {
		d := &disks[i]
		if d.Total <= 0 {
			continue
		}
		if low == nil || d.Free < low.Free {
			low = d
		}
	}
	if low != nil {
		f := max(low.Free, 0)
		tot := low.Total
		return &f, &tot, low.Mount
	}
	if diskTotal > 0 && diskUsed > 0 && diskUsed <= diskTotal {
		f := diskTotal - diskUsed
		tot := diskTotal
		return &f, &tot, ""
	}
	return nil, nil, ""
}

// DiskHeadroomTier classifies free disk headroom:
//   - 0: healthy (>= 20 GiB) or unreported (safe degradation)
//   - 1: tight (10 GiB .. < 20 GiB)
//   - 2: low (< 10 GiB)
func DiskHeadroomTier(diskFree *int64) int {
	if diskFree == nil {
		return 0
	}
	if *diskFree < CriticalDiskHeadroomBytes {
		return 2
	}
	if *diskFree < LowDiskHeadroomBytes {
		return 1
	}
	return 0
}

// ScoreCandidate computes a candidate's score. active is used both for the legacy ratio and as the reservation
// count; callers that know working sessions and unlinked claims separately should use ScoreCandidateWithClaims.
func ScoreCandidate(machineID string, availableMemoryBytes int64, diskFreeBytes *int64, active int, load1M *float64, cores int) (CandidateScore, bool) {
	return scoreCandidate(machineID, availableMemoryBytes, diskFreeBytes, active, active, load1M, cores)
}

// ScoreCandidateWithClaims keeps working agents in the legacy ratio while reserving memory only for claims that
// are not yet visible in the node's memory sample. Counting working agents as reservations would deduct them twice.
func ScoreCandidateWithClaims(machineID string, availableMemoryBytes int64, diskFreeBytes *int64, working, claims int, load1M *float64, cores int) (CandidateScore, bool) {
	return scoreCandidate(machineID, availableMemoryBytes, diskFreeBytes, working+claims, claims, load1M, cores)
}

func scoreCandidate(machineID string, availableMemoryBytes int64, diskFreeBytes *int64, active, reservations int, load1M *float64, cores int) (CandidateScore, bool) {
	memSlots := float64(availableMemoryBytes) / float64(SlotMemoryBytes)
	if memSlots <= 0 {
		return CandidateScore{}, false
	}
	effectiveSlots := memSlots
	diskFreeGiB := int64(-1)
	if diskFreeBytes != nil {
		freeDisk := max(*diskFreeBytes, 0)
		diskFreeGiB = freeDisk / giB
		diskSlots := max(float64(freeDisk)/float64(SlotDiskBytes), minDiskSlots)
		if diskSlots < effectiveSlots {
			effectiveSlots = diskSlots
		}
	}
	act := max(active, 0)
	slotRatio := float64(act) / effectiveSlots
	ratioBucket := int64(math.Round(slotRatio * RatioBucketScale))
	loadRate := 0.0
	if load1M != nil && cores > 0 {
		loadRate = *load1M / float64(cores)
	}
	budget := loadadmit.BudgetFor(loadadmit.WorkloadStandard)
	slotInput := loadadmit.Input{}.WithCores(cores).WithLoad1(load1M).
		WithMemory(availableMemoryBytes, 0).WithMemoryFloor(-1).
		WithReservedMemory(int64(max(reservations, 0)) * budget.MemoryBytes()).
		WithDiskFree(diskFreeBytes).WithWorkload(loadadmit.WorkloadStandard)
	freeSlots := loadadmit.Slots(slotInput)
	return CandidateScore{
		machineID:            machineID,
		diskTier:             DiskHeadroomTier(diskFreeBytes),
		freeSlots:            freeSlots,
		ratioBucket:          ratioBucket,
		slotRatio:            slotRatio,
		availableMemoryBytes: availableMemoryBytes,
		diskFreeGiB:          diskFreeGiB,
		loadPerCore:          loadRate,
	}, true
}

// CompareScores defines a strict total ordering between two eligible candidates, best first:
//  1. Disk headroom tier ascending (healthy/unreported before tight/low disk)
//  2. New slots the dynamic headroom rule supports, descending
//  3. Available memory descending
//  4. Free disk GiB descending (unreported = -1; keeps the existing disk tie-break stable)
//  5. 1-minute load per core ascending
//  6. Machine ID ascending
func CompareScores(a, b CandidateScore) int {
	if c := cmp.Compare(a.diskTier, b.diskTier); c != 0 {
		return c
	}
	if c := cmp.Compare(b.manifestMatch, a.manifestMatch); c != 0 {
		return c
	}
	if c := cmp.Compare(b.freeSlots, a.freeSlots); c != 0 {
		return c
	}
	if c := cmp.Compare(b.availableMemoryBytes, a.availableMemoryBytes); c != 0 {
		return c
	}
	if c := cmp.Compare(b.diskFreeGiB, a.diskFreeGiB); c != 0 {
		return c
	}
	if c := cmp.Compare(a.loadPerCore, b.loadPerCore); c != 0 {
		return c
	}
	return cmp.Compare(a.machineID, b.machineID)
}

// CompareLegacyScores is the pre-dynamic ordering: disk tier, working-to-slot ratio, available
// memory, free disk, load and machine id. Shadow/off admission keeps this order so observation
// cannot move existing placement decisions.
func CompareLegacyScores(a, b CandidateScore) int {
	if c := cmp.Compare(a.diskTier, b.diskTier); c != 0 {
		return c
	}
	if c := cmp.Compare(b.manifestMatch, a.manifestMatch); c != 0 {
		return c
	}
	if c := cmp.Compare(a.ratioBucket, b.ratioBucket); c != 0 {
		return c
	}
	if c := cmp.Compare(b.availableMemoryBytes, a.availableMemoryBytes); c != 0 {
		return c
	}
	if c := cmp.Compare(b.diskFreeGiB, a.diskFreeGiB); c != 0 {
		return c
	}
	if c := cmp.Compare(a.loadPerCore, b.loadPerCore); c != 0 {
		return c
	}
	return cmp.Compare(a.machineID, b.machineID)
}

// CompareScoresForMode uses slot ordering only when dynamic enforcement is on; shadow and off
// preserve the legacy ratio ordering.
func CompareScoresForMode(mode string, a, b CandidateScore) int {
	if mode == admissionline.DynamicSlotsOn {
		return CompareScores(a, b)
	}
	return CompareLegacyScores(a, b)
}

func argString(args i18n.Args, key, fallback string) string {
	if args == nil {
		return fallback
	}
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
		return s
	}
	return fallback
}

func argInt(args i18n.Args, key string) (int, bool) {
	if args == nil {
		return 0, false
	}
	switch v := args[key].(type) {
	case int:
		return v, true
	case int32:
		return int(v), true
	case int64:
		return int(v), true
	default:
		return 0, false
	}
}

func argFloat(args i18n.Args, key string) (float64, bool) {
	if args == nil {
		return 0, false
	}
	switch v := args[key].(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	default:
		return 0, false
	}
}

func exclusionArgs(args i18n.Args) *assistantwire.MachinePlacementExclusionArgs {
	if len(args) == 0 {
		return nil
	}
	var out assistantwire.MachinePlacementExclusionArgs
	var set bool
	setStr := func(dst *string, key string) {
		if s := argString(args, key, ""); s != "" {
			*dst = s
			set = true
		}
	}
	setInt := func(dst **int, key string) {
		if v, ok := argInt(args, key); ok {
			*dst = &v
			set = true
		}
	}
	setFloat := func(dst **float64, key string) {
		if v, ok := argFloat(args, key); ok {
			*dst = &v
			set = true
		}
	}
	setStr(&out.Available, "available")
	setStr(&out.Free, "free")
	setStr(&out.Used, "used")
	setStr(&out.Total, "total")
	setStr(&out.Memory, "memory")
	setStr(&out.Limit, "limit")
	setStr(&out.Mount, "mount")
	setStr(&out.Load, "load")
	setInt(&out.Percent, "percent")
	setInt(&out.Count, "count")
	setInt(&out.Busy, "busy")
	setInt(&out.Cores, "cores")
	setFloat(&out.Multiplier, "multiplier")
	setStr(&out.Culprit, "culprit")
	setInt(&out.CulpritCount, "culprit_count")
	setStr(&out.Launcher, "launcher")
	setStr(&out.HealthReason, "kind")
	setStr(&out.Actual, "actual")
	setStr(&out.Required, "required")
	setStr(&out.Capability, "capability")
	setStr(&out.Capabilities, "capabilities")
	if !set {
		return nil
	}
	return &out
}

// HitText renders one placement exclusion or filter hit in lang.
func HitText(lang i18n.Lang, key string, args i18n.Args) string {
	if strings.HasPrefix(key, "assistant-tasks.") {
		return strings.TrimRightFunc(i18n.T(lang, key, args), func(r rune) bool {
			return r == '.' || r == '\u3002'
		})
	}
	switch key {
	case "offline":
		return i18n.T(lang, "assistant-tasks.placement_hit_offline")
	case "unresponsive":
		return i18n.T(lang, "assistant-tasks.placement_hit_unresponsive")
	case "pending":
		return i18n.T(lang, "assistant-tasks.placement_hit_pending")
	case "machine_blocked_by_scheduler":
		return i18n.T(lang, "assistant-tasks.placement_hit_blocked")
	case "hub_excluded":
		return i18n.T(lang, "assistant-tasks.placement_hit_hub_excluded")
	case "hub_required":
		return i18n.T(lang, "assistant-tasks.placement_hit_hub_required")
	case "not_candidate":
		return i18n.T(lang, "assistant-tasks.placement_hit_not_candidate")
	case "os_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_os_mismatch", i18n.Args{
			"actual":   argString(args, "actual", "unknown"),
			"required": argString(args, "required", "unknown"),
		})
	case "capability_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_capability_mismatch", i18n.Args{
			"capability": argString(args, "capability", "unknown"),
		})
	case admissionline.DedicatedHitKey:
		return i18n.T(lang, "assistant-tasks.placement_hit_dedicated_machine", i18n.Args{
			"capabilities": argString(args, "capabilities", "unknown"),
		})
	case "assistant_workspace":
		return i18n.T(lang, "assistant-tasks.placement_hit_assistant_workspace")
	case "directory_missing":
		return i18n.T(lang, "assistant-tasks.placement_hit_directory_missing")
	case "directory_unknown":
		return i18n.T(lang, "assistant-tasks.placement_hit_directory_unknown")
	case "scratch_unsupported":
		return i18n.T(lang, "assistant-tasks.placement_hit_scratch_unsupported")
	case "launcher_missing":
		return i18n.T(lang, "assistant-tasks.placement_hit_launcher_missing", i18n.Args{
			"launcher": argString(args, "launcher", "unknown"),
		})
	case "launcher_unhealthy":
		return i18n.T(lang, "assistant-tasks.placement_hit_launcher_unhealthy", i18n.Args{
			"launcher": argString(args, "launcher", "unknown"),
			"kind":     argString(args, "kind", "unhealthy"),
		})
	case "no_resources":
		return i18n.T(lang, "assistant-tasks.placement_hit_no_resources")
	case "manifest_unavailable":
		return i18n.T(lang, "assistant-tasks.placement_hit_manifest_unavailable")
	case "cli_missing":
		return i18n.T(lang, "assistant-tasks.placement_hit_cli_missing", i18n.Args{
			"required": argString(args, "required", "unknown"),
		})
	case "cli_version_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_cli_version_mismatch", i18n.Args{
			"required": argString(args, "required", "unknown"),
			"actual":   argString(args, "actual", "unknown"),
		})
	case "repo_missing":
		return i18n.T(lang, "assistant-tasks.placement_hit_repo_missing", i18n.Args{
			"required": argString(args, "required", "unknown"),
		})
	case "egress_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_egress_mismatch", i18n.Args{
			"required": argString(args, "required", "unknown"),
			"actual":   argString(args, "actual", "unspecified"),
		})
	case "skill_fingerprint_mismatch":
		return i18n.T(lang, "assistant-tasks.placement_hit_skill_fingerprint_mismatch", i18n.Args{
			"required": argString(args, "required", "unknown"),
			"actual":   argString(args, "actual", "none"),
		})
	default:
		return key
	}
}

// listSep joins the parts of a summary the user reads (headroom metrics, exclusion reasons) in the request's language.
func listSep(lang i18n.Lang) string {
	return i18n.T(lang, "assistant-tasks.placement_part_sep")
}

// FormatHeadroomSummary renders a concise localized summary of a machine's key headroom metrics.
func FormatHeadroomSummary(lang i18n.Lang, h *assistantwire.MachinePlacementHeadroom) string {
	if h == nil {
		return ""
	}
	var parts []string
	if h.MemoryAvailableBytes != nil {
		parts = append(parts, i18n.T(lang, "assistant-tasks.placement_headroom_memory", i18n.Args{
			"free": admissionline.HumanBytes(max(*h.MemoryAvailableBytes, 0)),
		}))
	}
	if h.DiskFreeBytes != nil {
		parts = append(parts, i18n.T(lang, "assistant-tasks.placement_headroom_disk", i18n.Args{
			"free": admissionline.HumanBytes(max(*h.DiskFreeBytes, 0)),
		}))
	}
	if h.WorkingAgents != nil {
		active := max(*h.WorkingAgents, 0) + max(h.InFlightClaims, 0)
		parts = append(parts, i18n.T(lang, "assistant-tasks.placement_headroom_active", i18n.Args{
			"count": active,
		}))
	} else if h.InFlightClaims > 0 {
		parts = append(parts, i18n.T(lang, "assistant-tasks.placement_headroom_active", i18n.Args{
			"count": h.InFlightClaims,
		}))
	}
	if h.Load1M != nil && h.Cores != nil && *h.Cores > 0 {
		parts = append(parts, i18n.T(lang, "assistant-tasks.placement_headroom_load", i18n.Args{
			"load":  fmt.Sprintf("%.1f", *h.Load1M),
			"cores": *h.Cores,
		}))
	}
	return strings.Join(parts, listSep(lang))
}

// FormatAutoSelectionReason formats a concrete headroom-based reason for automatic placement outcomes.
func FormatAutoSelectionReason(lang i18n.Lang, hubFallback bool, h *assistantwire.MachinePlacementHeadroom) string {
	headroom := FormatHeadroomSummary(lang, h)
	if headroom == "" {
		if hubFallback {
			return i18n.T(lang, "assistant-tasks.placement_auto_selected_hub_bare")
		}
		return i18n.T(lang, "assistant-tasks.placement_auto_selected_bare")
	}
	key := "assistant-tasks.placement_auto_selected"
	if hubFallback {
		key = "assistant-tasks.placement_auto_selected_hub"
	}
	return i18n.T(lang, key, i18n.Args{"headroom": headroom})
}

// DiagnosticCandidate is one candidate's machine id and hits for diagnostic log formatting.
type DiagnosticCandidate struct {
	machine string
	hits    []Hit
}

// NewDiagnosticCandidate constructs a DiagnosticCandidate for compact hub logging.
func NewDiagnosticCandidate(machine string, hits []Hit) DiagnosticCandidate {
	return DiagnosticCandidate{machine: machine, hits: hits}
}

// FormatHits formats one candidate's placement filter hits as a compact comma-separated list.
func FormatHits(hits []Hit) string {
	if len(hits) == 0 {
		return "no_hits"
	}
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		if len(h.args) == 0 {
			out = append(out, h.key)
			continue
		}
		keys := slices.Sorted(maps.Keys(h.args))
		kvs := make([]string, 0, len(keys))
		for _, k := range keys {
			kvs = append(kvs, fmt.Sprintf("%s=%v", k, h.args[k]))
		}
		out = append(out, fmt.Sprintf("%s(%s)", h.key, strings.Join(kvs, ",")))
	}
	return strings.Join(out, ",")
}

// DiagnosticLog formats per-machine placement filter hits for compact hub logging.
func DiagnosticLog(candidates []DiagnosticCandidate) string {
	if len(candidates) == 0 {
		return "no_candidates"
	}
	parts := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if len(c.hits) == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s[%s]", c.machine, FormatHits(c.hits)))
	}
	if len(parts) == 0 {
		return "no_hits"
	}
	return strings.Join(parts, " ")
}

// BuildHeadroomAndScore constructs structured headroom metrics and, when eligible, a placement score.
func BuildHeadroomAndScore(machineID string, availMem, totalMem int64, diskFree, diskTotal *int64, diskMount string, working *int, claims, cores int, load1M *float64) (*assistantwire.MachinePlacementHeadroom, *CandidateScore) {
	avail, total, coreCount := availMem, totalMem, cores
	h := &assistantwire.MachinePlacementHeadroom{
		MemoryAvailableBytes: &avail,
		MemoryTotalBytes:     &total,
		DiskFreeBytes:        diskFree,
		DiskTotalBytes:       diskTotal,
		DiskMount:            diskMount,
		WorkingAgents:        working,
		InFlightClaims:       claims,
		Cores:                &coreCount,
		Load1M:               load1M,
	}
	workingCount := 0
	if working != nil {
		workingCount = *working
	}
	score, ok := ScoreCandidateWithClaims(machineID, avail, diskFree, workingCount, claims, load1M, cores)
	if !ok {
		return h, nil
	}
	ratio, loadRate := score.slotRatio, score.loadPerCore
	h.SlotRatio = &ratio
	if load1M != nil && cores > 0 {
		h.LoadPerCore = &loadRate
	}
	return h, &score
}

// ApplyFreeSlots records the resolved dynamic-slot estimate on a recommendation headroom and
// returns a score carrying the same value for ranking. A nil score stays nil (an ineligible
// machine), while its headroom can still expose the observation.
func ApplyFreeSlots(h *assistantwire.MachinePlacementHeadroom, score *CandidateScore, slots int) *CandidateScore {
	slots = max(slots, 0)
	if h != nil {
		h.FreeSlots = &slots
	}
	if score == nil {
		return nil
	}
	updated := score.WithFreeSlots(slots)
	return &updated
}

// RecommendationInput holds one machine's facts and admission findings for read-only recommendation ranking.
type RecommendationInput struct {
	machineID  string
	name       string
	isHub      bool
	headroom   *assistantwire.MachinePlacementHeadroom
	score      *CandidateScore
	exclusions []Hit
}

// NewRecommendationInput constructs one machine's recommendation input.
func NewRecommendationInput(machineID, name string, isHub bool, headroom *assistantwire.MachinePlacementHeadroom, score *CandidateScore, exclusions []Hit) RecommendationInput {
	return RecommendationInput{
		machineID:  machineID,
		name:       name,
		isHub:      isHub,
		headroom:   headroom,
		score:      score,
		exclusions: exclusions,
	}
}

func formatExclusionHit(lang i18n.Lang, h Hit, excludeSpaces bool) (string, *assistantwire.MachinePlacementExclusionArgs) {
	if !excludeSpaces || h.key != admissionProcsKey {
		return HitText(lang, h.key, h.args), exclusionArgs(h.args)
	}
	if limit := argString(h.args, "limit", ""); limit != "" {
		scopedArgs := i18n.Args{"limit": limit}
		return HitText(lang, "assistant-tasks.admission_procs_scoped", scopedArgs), exclusionArgs(scopedArgs)
	}
	return HitText(lang, "assistant-tasks.admission_procs_scoped_no_limit", nil), nil
}

// BuildRecommendations ranks eligible machines best-first, appends ineligible machines with structured
// localized exclusion reasons, and formats concise headroom summaries for every entry.
func BuildRecommendations(inputs []RecommendationInput, lang i18n.Lang) []assistantwire.MachinePlacementRecommendation {
	return BuildScopedRecommendations(inputs, lang, false)
}

// BuildScopedRecommendations behaves like BuildRecommendations and, when excludeSpaces is true,
// redacts global working-session counts from process-limit exclusions so extension and scoped
// callers cannot infer private-space session counts while preserving real admission eligibility.
func BuildScopedRecommendations(inputs []RecommendationInput, lang i18n.Lang, excludeSpaces bool) []assistantwire.MachinePlacementRecommendation {
	type eligibleRow struct {
		in    RecommendationInput
		score CandidateScore
	}
	var eligible []eligibleRow
	var ineligible []RecommendationInput
	for _, in := range inputs {
		if len(in.exclusions) == 0 && in.score != nil {
			eligible = append(eligible, eligibleRow{in: in, score: *in.score})
		} else {
			ineligible = append(ineligible, in)
		}
	}
	slices.SortFunc(eligible, func(a, b eligibleRow) int {
		return CompareLegacyScores(a.score, b.score)
	})
	out := make([]assistantwire.MachinePlacementRecommendation, 0, len(inputs))
	for i, row := range eligible {
		h := cloneHeadroom(row.in.headroom)
		if h != nil {
			ratio := row.score.slotRatio
			loadPerCore := row.score.loadPerCore
			h.SlotRatio = &ratio
			if h.Load1M != nil && h.Cores != nil && *h.Cores > 0 {
				h.LoadPerCore = &loadPerCore
			}
		}
		out = append(out, assistantwire.MachinePlacementRecommendation{
			MachineID: wireids.MachineID(row.in.machineID),
			Name:      row.in.name,
			Eligible:  true,
			Rank:      i + 1,
			IsHub:     row.in.isHub,
			Summary:   FormatHeadroomSummary(lang, h),
			Headroom:  h,
		})
	}
	for _, in := range ineligible {
		exclusions := make([]assistantwire.MachinePlacementExclusion, 0, len(in.exclusions))
		reasonTexts := make([]string, 0, len(in.exclusions))
		seen := make(map[string]bool, len(in.exclusions))
		for _, h := range in.exclusions {
			if h.key == "" || seen[h.key] {
				continue
			}
			seen[h.key] = true
			text, args := formatExclusionHit(lang, h, excludeSpaces)
			exclusions = append(exclusions, assistantwire.MachinePlacementExclusion{
				Key:    h.key,
				Reason: text,
				Args:   args,
			})
			reasonTexts = append(reasonTexts, text)
		}
		out = append(out, assistantwire.MachinePlacementRecommendation{
			MachineID:  wireids.MachineID(in.machineID),
			Name:       in.name,
			Eligible:   false,
			IsHub:      in.isHub,
			Summary:    strings.Join(reasonTexts, listSep(lang)),
			Headroom:   cloneHeadroom(in.headroom),
			Exclusions: exclusions,
		})
	}
	return out
}

func cloneHeadroom(h *assistantwire.MachinePlacementHeadroom) *assistantwire.MachinePlacementHeadroom {
	if h == nil {
		return nil
	}
	cp := *h
	if h.MemoryAvailableBytes != nil {
		v := *h.MemoryAvailableBytes
		cp.MemoryAvailableBytes = &v
	}
	if h.MemoryTotalBytes != nil {
		v := *h.MemoryTotalBytes
		cp.MemoryTotalBytes = &v
	}
	if h.DiskFreeBytes != nil {
		v := *h.DiskFreeBytes
		cp.DiskFreeBytes = &v
	}
	if h.DiskTotalBytes != nil {
		v := *h.DiskTotalBytes
		cp.DiskTotalBytes = &v
	}
	if h.WorkingAgents != nil {
		v := *h.WorkingAgents
		cp.WorkingAgents = &v
	}
	if h.Cores != nil {
		v := *h.Cores
		cp.Cores = &v
	}
	if h.Load1M != nil {
		v := *h.Load1M
		cp.Load1M = &v
	}
	if h.LoadPerCore != nil {
		v := *h.LoadPerCore
		cp.LoadPerCore = &v
	}
	if h.SlotRatio != nil {
		v := *h.SlotRatio
		cp.SlotRatio = &v
	}
	if h.FreeSlots != nil {
		v := *h.FreeSlots
		cp.FreeSlots = &v
	}
	return &cp
}
