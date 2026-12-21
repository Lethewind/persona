package placement

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// EnvManifestPlacementMode configures whether declared manifest placement constraints
// operate in observe mode (default: soft ranking bonus + manifest_would_exclude log, zero exclusion)
// or enforce mode (hard filter on explicitly declared manifest constraints).
const EnvManifestPlacementMode = "PERSONA_MANIFEST_PLACEMENT_MODE"

// ParseManifestPlacementMode parses raw into a closed ManifestPlacementMode, defaulting to observe.
func ParseManifestPlacementMode(raw string) assistantwire.ManifestPlacementMode {
	if strings.EqualFold(strings.TrimSpace(raw), string(assistantwire.ManifestPlacementEnforce)) {
		return assistantwire.ManifestPlacementEnforce
	}
	return assistantwire.ManifestPlacementObserve
}

// ManifestPlacementModeFromEnv resolves the active manifest placement mode from the environment.
func ManifestPlacementModeFromEnv() assistantwire.ManifestPlacementMode {
	return ParseManifestPlacementMode(os.Getenv(EnvManifestPlacementMode))
}

// ManifestNodeObservation holds one machine's online state and optional cached capability manifest.
type ManifestNodeObservation struct {
	machineID string
	name      string
	online    bool
	supported bool
	manifest  *proto.MachineCapabilityManifest
}

// NewManifestNodeObservation constructs one observation for fleet drift calculation.
func NewManifestNodeObservation(machineID, name string, online, supported bool, manifest *proto.MachineCapabilityManifest) ManifestNodeObservation {
	return ManifestNodeObservation{
		machineID: machineID,
		name:      name,
		online:    online,
		supported: supported,
		manifest:  manifest,
	}
}

// ComputeFleetDrift computes a deterministic, strictly report-only summary of capability drift
// across online nodes that have reported a capability manifest.
func ComputeFleetDrift(nodes []ManifestNodeObservation, mode assistantwire.ManifestPlacementMode, now time.Time) assistantwire.FleetCapabilityDriftSummary {
	if !mode.Valid() {
		mode = assistantwire.ManifestPlacementObserve
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	sorted := slices.Clone(nodes)
	slices.SortFunc(sorted, func(a, b ManifestNodeObservation) int {
		return cmp.Compare(a.machineID, b.machineID)
	})

	var reported []ManifestNodeObservation
	onlineCount := 0
	for _, n := range sorted {
		if !n.online {
			continue
		}
		onlineCount++
		if n.manifest != nil {
			reported = append(reported, n)
		}
	}
	summary := assistantwire.FleetCapabilityDriftSummary{
		Mode:          mode,
		NodesOnline:   onlineCount,
		NodesReported: len(reported),
		NodesMissing:  onlineCount - len(reported),
		ComputedAt:    now.UTC(),
	}
	if len(reported) < 2 {
		return summary
	}

	var items []assistantwire.CapabilityDriftItem

	// 1. CLI drift across union of observed CLI names.
	cliNames := map[string]bool{}
	for _, n := range reported {
		for _, cli := range n.manifest.CLIs {
			if cli.Name != "" {
				cliNames[cli.Name] = true
			}
		}
	}
	for _, cliName := range sortedKeys(cliNames) {
		groups := map[string][]wireids.MachineID{}
		for _, n := range reported {
			val := cliDriftSignature(n.manifest.CLIs, cliName)
			groups[val] = append(groups[val], wireids.MachineID(n.machineID))
		}
		if len(groups) > 1 {
			variants := buildDriftVariants(groups)
			items = append(items, assistantwire.CapabilityDriftItem{
				Kind:     assistantwire.CapabilityDriftCLI,
				Subject:  cliName,
				Variants: variants,
				Summary:  formatDriftVariantsSummary(variants),
			})
		}
	}

	// 2. Shared skill fingerprint drift.
	skillGroups := map[string][]wireids.MachineID{}
	for _, n := range reported {
		fp := strings.TrimSpace(n.manifest.Skills.Fingerprint)
		if fp == "" {
			fp = "none"
		}
		skillGroups[fp] = append(skillGroups[fp], wireids.MachineID(n.machineID))
	}
	if len(skillGroups) > 1 {
		variants := buildDriftVariants(skillGroups)
		items = append(items, assistantwire.CapabilityDriftItem{
			Kind:     assistantwire.CapabilityDriftSkills,
			Subject:  "shared_skills",
			Variants: variants,
			Summary:  formatDriftVariantsSummary(variants),
		})
	}

	// 3. Egress label / proxy configuration drift.
	egressGroups := map[string][]wireids.MachineID{}
	for _, n := range reported {
		sig := egressDriftSignature(n.manifest.Egress)
		egressGroups[sig] = append(egressGroups[sig], wireids.MachineID(n.machineID))
	}
	if len(egressGroups) > 1 {
		variants := buildDriftVariants(egressGroups)
		items = append(items, assistantwire.CapabilityDriftItem{
			Kind:     assistantwire.CapabilityDriftEgress,
			Subject:  "egress",
			Variants: variants,
			Summary:  formatDriftVariantsSummary(variants),
		})
	}

	// 4. Canonical repo availability drift across union of observed repos.
	repoOrigins := map[string]bool{}
	for _, n := range reported {
		for _, r := range n.manifest.Repos {
			if key := canonicalRepoOriginKey(r.Origin); key != "" {
				repoOrigins[key] = true
			}
		}
	}
	for _, origin := range sortedKeys(repoOrigins) {
		groups := map[string][]wireids.MachineID{}
		for _, n := range reported {
			if manifestHasRepo(n.manifest, origin) {
				groups["present"] = append(groups["present"], wireids.MachineID(n.machineID))
			} else {
				groups["missing"] = append(groups["missing"], wireids.MachineID(n.machineID))
			}
		}
		if len(groups) > 1 {
			variants := buildDriftVariants(groups)
			items = append(items, assistantwire.CapabilityDriftItem{
				Kind:     assistantwire.CapabilityDriftRepo,
				Subject:  origin,
				Variants: variants,
				Summary:  formatDriftVariantsSummary(variants),
			})
		}
	}

	slices.SortFunc(items, func(a, b assistantwire.CapabilityDriftItem) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Subject, b.Subject))
	})
	summary.Items = items
	summary.Drifted = len(items) > 0
	return summary
}

func cliDriftSignature(clis []proto.CapabilityCLI, name string) string {
	for _, c := range clis {
		if c.Name != name {
			continue
		}
		if !c.Found || c.State == proto.CapabilityCLIMissing {
			return "missing"
		}
		if c.State != proto.CapabilityCLIReady {
			if c.Version != "" {
				return c.Version + " (" + string(c.State) + ")"
			}
			return string(c.State)
		}
		if c.Version != "" {
			return c.Version
		}
		return "present"
	}
	return "missing"
}

func egressDriftSignature(e proto.CapabilityEgress) string {
	label := strings.TrimSpace(e.Class)
	if region := strings.TrimSpace(e.Region); region != "" {
		if label != "" {
			label += "/" + region
		} else {
			label = region
		}
	}
	if label == "" {
		label = "unspecified"
	}
	if e.ProxyConfigured {
		label += "+proxy"
	}
	return label
}

func buildDriftVariants(groups map[string][]wireids.MachineID) []assistantwire.CapabilityDriftVariant {
	vals := make([]string, 0, len(groups))
	for v := range groups {
		vals = append(vals, v)
	}
	slices.Sort(vals)
	out := make([]assistantwire.CapabilityDriftVariant, 0, len(vals))
	for _, v := range vals {
		ids := slices.Clone(groups[v])
		slices.Sort(ids)
		out = append(out, assistantwire.CapabilityDriftVariant{
			Value:      v,
			MachineIDs: ids,
		})
	}
	return out
}

func formatDriftVariantsSummary(variants []assistantwire.CapabilityDriftVariant) string {
	parts := make([]string, 0, len(variants))
	for _, v := range variants {
		ids := make([]string, len(v.MachineIDs))
		for i, id := range v.MachineIDs {
			ids[i] = string(id)
		}
		parts = append(parts, fmt.Sprintf("%s=[%s]", v.Value, strings.Join(ids, ",")))
	}
	return strings.Join(parts, "; ")
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// ManifestConstraintResult captures the pure evaluation outcome of declarative manifest constraints.
type ManifestConstraintResult struct {
	hasConstraints bool
	matched        bool
	exclude        bool
	wouldExclude   bool
	hits           []Hit
}

// HasConstraints reports whether the request declared any manifest constraint.
func (r ManifestConstraintResult) HasConstraints() bool { return r.hasConstraints }

// Matched reports whether the candidate manifest satisfied all declared manifest constraints.
func (r ManifestConstraintResult) Matched() bool { return r.matched }

// Exclude reports whether the candidate must be hard-excluded (true only in enforce mode on mismatch).
func (r ManifestConstraintResult) Exclude() bool { return r.exclude }

// WouldExclude reports whether the candidate failed a declared constraint (logged in observe mode).
func (r ManifestConstraintResult) WouldExclude() bool { return r.wouldExclude }

// Hits returns the structured constraint mismatch hits, if any.
func (r ManifestConstraintResult) Hits() []Hit { return slices.Clone(r.hits) }

// HasManifestConstraints reports whether c declares at least one manifest-backed constraint.
func HasManifestConstraints(c *assistantwire.PlacementConstraints) bool {
	if c == nil {
		return false
	}
	for _, cli := range c.RequiredCLIs {
		if strings.TrimSpace(cli) != "" {
			return true
		}
	}
	return strings.TrimSpace(c.RequiredRepoOrigin) != "" ||
		strings.TrimSpace(c.RequiredEgressClass) != "" ||
		strings.TrimSpace(c.RequiredSkillFingerprint) != ""
}

type manifestConstraintsCtxKey struct{}

// WithManifestConstraints attaches declarative manifest constraints to ctx so admission
// candidate ranking applies the same soft match bonus as placement/recommend.
func WithManifestConstraints(ctx context.Context, c *assistantwire.PlacementConstraints) context.Context {
	if !HasManifestConstraints(c) {
		return ctx
	}
	return context.WithValue(ctx, manifestConstraintsCtxKey{}, c)
}

// ApplyContextManifestBonus marks score with a soft manifest-match bonus when ctx carries
// declarative manifest constraints satisfied by machineID's cached capability manifest.
func ApplyContextManifestBonus(ctx context.Context, devs any, machineID string, score CandidateScore) CandidateScore {
	c, _ := ctx.Value(manifestConstraintsCtxKey{}).(*assistantwire.PlacementConstraints)
	if !HasManifestConstraints(c) {
		return score
	}
	if eval := EvaluateManifestConstraints(CachedManifest(devs, machineID), c, ManifestPlacementModeFromEnv()); eval.Matched() {
		return score.WithManifestMatch(true)
	}
	return score
}

// EvaluateManifestConstraints evaluates declared manifest constraints against one machine's optional manifest.
// Unconstrained requests always return Matched=true, Exclude=false, even when manifest is nil (N-1 safe).
// In observe mode, mismatches NEVER exclude; they set WouldExclude=true for logging while matching nodes gain a soft bonus.
func EvaluateManifestConstraints(manifest *proto.MachineCapabilityManifest, c *assistantwire.PlacementConstraints, mode assistantwire.ManifestPlacementMode) ManifestConstraintResult {
	if !HasManifestConstraints(c) {
		return ManifestConstraintResult{hasConstraints: false, matched: true}
	}
	if !mode.Valid() {
		mode = assistantwire.ManifestPlacementObserve
	}
	var hits []Hit
	if manifest == nil {
		hits = append(hits, NewHit("manifest_unavailable", nil))
	} else {
		for _, reqSpec := range c.RequiredCLIs {
			if strings.TrimSpace(reqSpec) == "" {
				continue
			}
			if hit, ok := checkRequiredCLI(manifest.CLIs, reqSpec); !ok {
				hits = append(hits, hit)
			}
		}
		if reqRepo := canonicalRepoOriginKey(c.RequiredRepoOrigin); reqRepo != "" {
			if !manifestHasRepo(manifest, reqRepo) {
				hits = append(hits, NewHit("repo_missing", i18n.Args{"required": reqRepo}))
			}
		}
		if reqEgress := strings.ToLower(strings.TrimSpace(c.RequiredEgressClass)); reqEgress != "" {
			actual := strings.ToLower(strings.TrimSpace(manifest.Egress.Class))
			if actual != reqEgress {
				hits = append(hits, NewHit("egress_mismatch", i18n.Args{
					"required": reqEgress,
					"actual":   cmp.Or(actual, "unspecified"),
				}))
			}
		}
		if reqSkill := strings.ToLower(strings.TrimSpace(c.RequiredSkillFingerprint)); reqSkill != "" {
			actual := strings.ToLower(strings.TrimSpace(manifest.Skills.Fingerprint))
			if actual != reqSkill {
				hits = append(hits, NewHit("skill_fingerprint_mismatch", i18n.Args{
					"required": reqSkill,
					"actual":   cmp.Or(actual, "none"),
				}))
			}
		}
	}
	if len(hits) == 0 {
		return ManifestConstraintResult{hasConstraints: true, matched: true}
	}
	return ManifestConstraintResult{
		hasConstraints: true,
		matched:        false,
		exclude:        mode == assistantwire.ManifestPlacementEnforce,
		wouldExclude:   true,
		hits:           hits,
	}
}

func checkRequiredCLI(clis []proto.CapabilityCLI, spec string) (Hit, bool) {
	spec = strings.ToLower(strings.TrimSpace(spec))
	name, minVer, hasMin := strings.Cut(spec, ">=")
	name = strings.TrimSpace(name)
	minVer = strings.TrimSpace(minVer)
	for _, c := range clis {
		if !strings.EqualFold(c.Name, name) {
			continue
		}
		if !c.Found || c.State != proto.CapabilityCLIReady {
			actual := string(c.State)
			if !c.Found {
				actual = "missing"
			}
			return NewHit("cli_missing", i18n.Args{"required": spec, "actual": cmp.Or(actual, "missing")}), false
		}
		if hasMin && compareDottedVersions(c.Version, minVer) < 0 {
			return NewHit("cli_version_mismatch", i18n.Args{
				"required": spec,
				"actual":   cmp.Or(c.Version, "unknown"),
			}), false
		}
		return Hit{}, true
	}
	return NewHit("cli_missing", i18n.Args{"required": spec, "actual": "missing"}), false
}

func compareDottedVersions(actual, required string) int {
	aParts := parseVersionNums(actual)
	rParts := parseVersionNums(required)
	if len(aParts) == 0 {
		return -1
	}
	n := max(len(aParts), len(rParts))
	for i := 0; i < n; i++ {
		av, rv := 0, 0
		if i < len(aParts) {
			av = aParts[i]
		}
		if i < len(rParts) {
			rv = rParts[i]
		}
		if av != rv {
			return cmp.Compare(av, rv)
		}
	}
	return 0
}

func parseVersionNums(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			break
		}
		out = append(out, n)
	}
	return out
}

func canonicalRepoOriginKey(raw string) string {
	origin := strings.ToLower(strings.TrimSpace(raw))
	origin = strings.TrimRight(origin, "/")
	origin = strings.TrimSuffix(origin, ".git")
	origin = strings.TrimRight(origin, "/")
	if _, after, ok := strings.Cut(origin, "@"); ok && after != "" {
		origin = after
	}
	return origin
}

func manifestHasRepo(m *proto.MachineCapabilityManifest, want string) bool {
	if m == nil {
		return false
	}
	wantKey := canonicalRepoOriginKey(want)
	if wantKey == "" {
		return false
	}
	for _, r := range m.Repos {
		if canonicalRepoOriginKey(r.Origin) == wantKey {
			return true
		}
	}
	return false
}

type capabilityManifestGetter interface {
	CapabilityManifest(id string) (*proto.MachineCapabilityManifest, bool)
}

type capabilityManifestSnapshotter interface {
	CapabilityManifestSnapshot() (online map[string]string, manifests map[string]proto.MachineCapabilityManifest, supported map[string]bool)
}

// CachedManifest reads one machine's cached capability manifest from devs via structural typing.
func CachedManifest(devs any, machineID string) *proto.MachineCapabilityManifest {
	reader, ok := devs.(capabilityManifestGetter)
	if !ok || reader == nil {
		return nil
	}
	m, _ := reader.CapabilityManifest(machineID)
	return m
}

// FleetDriftFromDevices computes the report-only fleet capability drift summary from devs' in-memory cache.
func FleetDriftFromDevices(devs any, now time.Time) *assistantwire.FleetCapabilityDriftSummary {
	snapper, ok := devs.(capabilityManifestSnapshotter)
	if !ok || snapper == nil {
		return nil
	}
	online, manifests, supported := snapper.CapabilityManifestSnapshot()
	obs := make([]ManifestNodeObservation, 0, len(online))
	for id, name := range online {
		var m *proto.MachineCapabilityManifest
		if raw, exists := manifests[id]; exists {
			cp := raw
			m = &cp
		}
		obs = append(obs, NewManifestNodeObservation(id, name, true, supported[id], m))
	}
	drift := ComputeFleetDrift(obs, ManifestPlacementModeFromEnv(), now)
	return &drift
}

// BuildMachineCapabilitiesResponse builds the read-only GET /api/v1/assistant/machine-capabilities payload.
func BuildMachineCapabilitiesResponse(snaps []ResourceSnapshot, devs any, now time.Time) assistantwire.MachineCapabilitiesResponse {
	mode := ManifestPlacementModeFromEnv()
	var supported map[string]bool
	var manifests map[string]proto.MachineCapabilityManifest
	if snapper, ok := devs.(capabilityManifestSnapshotter); ok && snapper != nil {
		_, manifests, supported = snapper.CapabilityManifestSnapshot()
	}
	entries := make([]assistantwire.MachineCapabilityEntry, 0, len(snaps))
	obs := make([]ManifestNodeObservation, 0, len(snaps))
	for _, snap := range snaps {
		sum := snap.Summary()
		id := string(sum.ID)
		m := snap.CapabilityManifest()
		if m == nil && manifests != nil {
			if raw, exists := manifests[id]; exists {
				cp := raw
				m = &cp
			}
		}
		sup := supported[id] || m != nil
		entries = append(entries, assistantwire.MachineCapabilityEntry{
			MachineID: sum.ID,
			Name:      sum.Name,
			Online:    sum.Online,
			Supported: sup,
			Manifest:  m,
		})
		obs = append(obs, NewManifestNodeObservation(id, sum.Name, sum.Online, sup, m))
	}
	return assistantwire.MachineCapabilitiesResponse{
		Mode:     mode,
		Machines: entries,
		Drift:    ComputeFleetDrift(obs, mode, now),
	}
}

// EvaluateTaskManifestConstraints evaluates task-level manifest constraints in observe or enforce mode.
// In observe mode, mismatches log manifest_would_exclude and return no error; in enforce mode, mismatches reject.
func EvaluateTaskManifestConstraints(devs any, machineID, machineLabel, todoID string, c *assistantwire.PlacementConstraints, logf func(string, ...any)) (string, i18n.Args, error) {
	if !HasManifestConstraints(c) {
		return "", nil, nil
	}
	mode := ManifestPlacementModeFromEnv()
	res := EvaluateManifestConstraints(CachedManifest(devs, machineID), c, mode)
	if res.Matched() {
		return "", nil, nil
	}
	hits := res.Hits()
	if !res.Exclude() {
		if logf != nil {
			logf("placement manifest_would_exclude machine=%s task=%s reasons=%s",
				machineID, todoID, FormatHits(hits))
		}
		return "", nil, nil
	}
	first := hits[0]
	label := cmp.Or(strings.TrimSpace(machineLabel), machineID)
	return first.key, first.args, fmt.Errorf("computer %q failed manifest constraint %s", label, HitText(i18n.En, first.key, first.args))
}
