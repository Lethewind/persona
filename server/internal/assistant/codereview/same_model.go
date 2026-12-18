package codereview

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	modelResolveTimeout = 3 * time.Second
	maxModelAliasHops   = 8
)

// ModelIdentity captures the normalized execution identity (launcher, agent runtime, model ID) used to compare
// a worker session against an automated code reviewer. Fields remain unexported to satisfy application domain rules.
type ModelIdentity struct {
	launcher string
	agent    string
	model    string
}

// NewModelIdentity constructs a trimmed ModelIdentity.
func NewModelIdentity(launcher, agent, model string) ModelIdentity {
	return ModelIdentity{
		launcher: strings.TrimSpace(launcher),
		agent:    strings.TrimSpace(agent),
		model:    strings.TrimSpace(model),
	}
}

// Launcher returns the launcher name (e.g. "claude", "codex", or a custom managed launcher alias).
func (m ModelIdentity) Launcher() string { return m.launcher }

// Agent returns the underlying agent runtime name when known (e.g. "claude", "codex", "agy").
func (m ModelIdentity) Agent() string { return m.agent }

// Model returns the model identifier, if known.
func (m ModelIdentity) Model() string { return m.model }

// DisplayModel returns a concise human- and prompt-readable label for this identity.
func (m ModelIdentity) DisplayModel() string { return ReviewerDisplayLabel(m.launcher, m.model) }

// ReviewerDisplayLabel formats launcher and model into a short display tag (e.g. "codex (gpt-5)" or "claude").
func ReviewerDisplayLabel(launcher, model string) string {
	return reviewerLabel(launcher, model)
}

func stripModelPlaceholder(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || (strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">")) {
		return ""
	}
	return s
}

// CleanModelID trims raw and returns "" for empty strings, bracketed placeholders (e.g. "<synthetic>"),
// and the unresolved literal "default".
func CleanModelID(raw string) string {
	s := stripModelPlaceholder(raw)
	if strings.EqualFold(s, "default") {
		return ""
	}
	return s
}

func canonicalModelBase(raw string) string {
	s := CleanModelID(raw)
	if s == "" {
		return ""
	}
	s = proto.TrimModelWindow(s)
	if base, _, ok := proto.SplitModelEffortSuffix(s); ok && base != "" {
		s = base
	}
	return strings.TrimSpace(s)
}

// WorkerIdentityFromSession extracts the worker's identity, prioritizing live transcript-reported worker.Model
// (ignoring bracketed placeholders such as "<synthetic>" and literal "default"), then worker.RequestedModel, then fallbackModel.
func WorkerIdentityFromSession(worker proto.Session, fallbackModel string) ModelIdentity {
	model := CleanModelID(worker.Model)
	if model == "" && worker.RequestedModel != nil {
		model = CleanModelID(*worker.RequestedModel)
	}
	if model == "" {
		model = CleanModelID(fallbackModel)
	}
	launcher := cmp.Or(strings.TrimSpace(worker.Launcher), strings.TrimSpace(worker.Agent))
	return NewModelIdentity(launcher, worker.Agent, model)
}

// SameModelIdentity reports whether worker and reviewer resolve to the same underlying model (ignoring 1M window
// markers, effort suffixes, and gateway "/" prefixes via proto.SameLauncherModel and proto.SplitModelEffortSuffix).
// When both normalized models are empty, it falls back to case-insensitive launcher equality.
func SameModelIdentity(worker, reviewer ModelIdentity) bool {
	wBase := canonicalModelBase(worker.Model())
	rBase := canonicalModelBase(reviewer.Model())
	if wBase == "" && rBase == "" {
		return worker.Launcher() != "" && strings.EqualFold(worker.Launcher(), reviewer.Launcher())
	}
	if wBase == "" || rBase == "" {
		return false
	}
	return proto.SameLauncherModel(wBase, rBase)
}

func uncertainSameLauncher(worker, reviewer ModelIdentity) bool {
	if worker.Launcher() == "" || !strings.EqualFold(worker.Launcher(), reviewer.Launcher()) {
		return false
	}
	return (canonicalModelBase(worker.Model()) == "") != (canonicalModelBase(reviewer.Model()) == "")
}

// PlanFallbackModel returns the best fallback model recorded on a plan task when a live session omits Model and
// RequestedModel.
func PlanFallbackModel(dispatch *models.TaskDispatch, planModel string, resolved *assistantwire.ResolvedLaunchWire) string {
	if dispatch != nil {
		if m := cmp.Or(CleanModelID(dispatch.ActualModel), CleanModelID(dispatch.Model)); m != "" {
			return m
		}
	}
	if m := CleanModelID(planModel); m != "" {
		return m
	}
	if resolved != nil {
		return cmp.Or(CleanModelID(resolved.EffectiveModel()), CleanModelID(resolved.ActualModel), CleanModelID(resolved.Model))
	}
	return ""
}

// EffectiveLaunchModel returns the effective launcher, launch model, and raw comparison model for cand and resolved.
// When launch resolution swapped the launcher (e.g. claude -> codex with launcher_default), it does not borrow the
// stale cand.Model from the original launcher.
func EffectiveLaunchModel(cand assistantwire.AutoReviewTarget, resolved assistantwire.ResolvedLaunchWire) (effLauncher, effModel, rawCompModel string) {
	effLauncher = cmp.Or(strings.TrimSpace(resolved.LegacyLauncher), strings.TrimSpace(cand.Launcher))
	swapped := resolved.SwappedLauncher() || (strings.TrimSpace(cand.Launcher) != "" && !strings.EqualFold(effLauncher, strings.TrimSpace(cand.Launcher)))
	effModel = strings.TrimSpace(resolved.EffectiveModel())
	if !swapped {
		effModel = cmp.Or(effModel, strings.TrimSpace(cand.Model))
	}
	rawCompModel = cmp.Or(stripModelPlaceholder(effModel), stripModelPlaceholder(resolved.ActualModel), CleanModelID(resolved.Model))
	return effLauncher, effModel, rawCompModel
}

// BuildReviewCandidates constructs the ordered, deduplicated list of configured auto-review candidates:
//  1. Primary target (explicit review.code or legacy agents.review via ResolveAutoReviewTarget)
//  2. Legacy agents.review (strictly enforcing proto.ModePlan, LegacyPermission=false) if distinct from explicit review.code
//  3. Active model profile "review" tier candidates (strictly enforcing proto.ModePlan, LegacyPermission=false)
//
// It preserves strict opt-in (returns nil when neither review.code nor agents.review is configured) and never invents
// unconfigured launchers.
func BuildReviewCandidates(
	reviewCode assistantwire.ModelBinding,
	explicitReviewCode bool,
	legacy assistantwire.ReviewConfig,
	reviewTierCandidates []models.TierCandidate,
) []assistantwire.AutoReviewTarget {
	primary := ResolveAutoReviewTarget(reviewCode, explicitReviewCode, legacy)
	if !primary.Configured {
		return nil
	}
	type candKey struct {
		launcher string
		model    string
		effort   string
	}
	keyOf := func(t assistantwire.AutoReviewTarget) candKey {
		return candKey{
			launcher: strings.ToLower(strings.TrimSpace(t.Launcher)),
			model:    strings.ToLower(strings.TrimSpace(t.Model)),
			effort:   strings.ToLower(strings.TrimSpace(t.Effort)),
		}
	}
	seen := map[candKey]struct{}{keyOf(primary): {}}
	out := []assistantwire.AutoReviewTarget{primary}
	appendUnique := func(t assistantwire.AutoReviewTarget) {
		if strings.TrimSpace(t.Launcher) == "" {
			return
		}
		k := keyOf(t)
		if _, exists := seen[k]; exists {
			return
		}
		seen[k] = struct{}{}
		out = append(out, t)
	}
	if explicitReviewCode && primary.FromReviewCode && legacy.On() {
		appendUnique(assistantwire.AutoReviewTarget{
			Launcher:         strings.TrimSpace(legacy.Launcher),
			Model:            strings.TrimSpace(legacy.Model),
			Effort:           strings.TrimSpace(legacy.Effort),
			Permission:       proto.ModePlan,
			Configured:       true,
			LegacyPermission: false,
		})
	}
	for _, c := range reviewTierCandidates {
		launcher := strings.TrimSpace(c.Launcher)
		if launcher == "" {
			continue
		}
		appendUnique(assistantwire.AutoReviewTarget{
			Launcher:         launcher,
			Model:            strings.TrimSpace(c.Model),
			Effort:           strings.TrimSpace(c.Effort),
			Permission:       proto.ModePlan,
			Configured:       true,
			LegacyPermission: false,
		})
	}
	return out
}

// ReviewSelection holds the chosen reviewer candidate, its resolved launch metadata, and whether a same-model
// self-review warning must be emitted. Fields stay unexported to satisfy application domain rules.
type ReviewSelection struct {
	target           assistantwire.AutoReviewTarget
	resolved         assistantwire.ResolvedLaunchWire
	startAgent       models.StartAgent
	reviewer         ModelIdentity
	worker           ModelIdentity
	sameModelWarning bool
}

// Target returns the selected AutoReviewTarget candidate.
func (s ReviewSelection) Target() assistantwire.AutoReviewTarget { return s.target }

// Resolved returns the resolved launch wire for the selected candidate.
func (s ReviewSelection) Resolved() assistantwire.ResolvedLaunchWire { return s.resolved }

// StartAgent returns the resolved StartAgent metadata for the selected candidate.
func (s ReviewSelection) StartAgent() models.StartAgent { return s.startAgent }

// Reviewer returns the resolved reviewer ModelIdentity used for comparison.
func (s ReviewSelection) Reviewer() ModelIdentity { return s.reviewer }

// Worker returns the worker ModelIdentity that was compared against.
func (s ReviewSelection) Worker() ModelIdentity { return s.worker }

// SameModelWarning reports whether no heterogeneous fallback was available and the selected reviewer matches the worker.
func (s ReviewSelection) SameModelWarning() bool { return s.sameModelWarning }

// CandidateResolver resolves one AutoReviewTarget candidate into a launch plan and start-agent metadata.
type CandidateResolver func(ctx context.Context, target assistantwire.AutoReviewTarget) (assistantwire.ResolvedLaunchWire, models.StartAgent, error)

// IdentityResolver maps a (launcher, model) pair to its concrete model identifier (expanding aliases and launcher defaults).
type IdentityResolver func(ctx context.Context, launcher, model string) string

// SelectHeterogeneousReviewer resolves Candidate 0 via resolve + ValidateReadonlyReviewer (unless LegacyPermission is
// set). When Candidate 0 matches worker via SameModelIdentity, it scans remaining configured fallback candidates 1..N
// and selects the first valid read-only heterogeneous candidate (SameModelWarning=false). If no fallback succeeds and
// differs, it returns Candidate 0 with SameModelWarning=true.
func SelectHeterogeneousReviewer(
	ctx context.Context,
	worker ModelIdentity,
	candidates []assistantwire.AutoReviewTarget,
	resolve CandidateResolver,
	resolveIdentity IdentityResolver,
) (ReviewSelection, error) {
	if len(candidates) == 0 || resolve == nil {
		return ReviewSelection{}, errors.New("no review candidates configured")
	}
	tryCandidate := func(cand assistantwire.AutoReviewTarget) (ReviewSelection, error) {
		resolved, startAgent, err := resolve(ctx, cand)
		if err == nil && !cand.LegacyPermission {
			err = ValidateReadonlyReviewer(resolved, startAgent)
		}
		if err != nil {
			return ReviewSelection{}, err
		}
		effLauncher, _, rawComp := EffectiveLaunchModel(cand, resolved)
		compModel := CleanModelID(rawComp)
		if resolveIdentity != nil {
			if m := CleanModelID(resolveIdentity(ctx, effLauncher, rawComp)); m != "" {
				compModel = m
			}
		}
		agent := cmp.Or(startAgent.Agent, resolved.Agent, resolved.Runtime)
		return ReviewSelection{
			target:     cand,
			resolved:   resolved,
			startAgent: startAgent,
			reviewer:   NewModelIdentity(effLauncher, agent, compModel),
			worker:     worker,
		}, nil
	}

	primary, err := tryCandidate(candidates[0])
	if err != nil {
		return ReviewSelection{}, err
	}
	same := SameModelIdentity(worker, primary.reviewer)
	uncertain := !same && uncertainSameLauncher(worker, primary.reviewer)
	if !same && !uncertain {
		return primary, nil
	}
	for _, cand := range candidates[1:] {
		alt, altErr := tryCandidate(cand)
		if altErr != nil || SameModelIdentity(worker, alt.reviewer) || uncertainSameLauncher(worker, alt.reviewer) {
			continue
		}
		return alt, nil
	}
	primary.sameModelWarning = same
	return primary, nil
}

func loadReviewCodeBinding(ctx context.Context, mc *models.Component) (assistantwire.ModelBinding, bool) {
	if mc == nil {
		return assistantwire.ModelBinding{}, false
	}
	var rc assistantwire.ModelBinding
	explicit := false
	if rec, err := mc.ModelRecord(ctx, models.PurposeReviewCode); err == nil {
		explicit = strings.HasPrefix(strings.TrimSpace(rec.Binding.Provider), "launcher.")
		if b, rerr := mc.ResolveModelRecord(ctx, models.PurposeReviewCode, &rec); rerr == nil {
			rc = b
		}
	} else if b, rerr := mc.ResolveModel(ctx, models.PurposeReviewCode); rerr == nil {
		rc = b
	}
	return rc, explicit
}

func loadReviewTierCandidates(ctx context.Context, mc *models.Component) []models.TierCandidate {
	if mc == nil {
		return nil
	}
	prof, _, err := mc.ActiveModelProfile(ctx)
	if err != nil || prof == nil {
		return nil
	}
	tierName, ok := prof.LookupTier("review")
	if !ok {
		return nil
	}
	return mc.ReprojectCandidates(ctx, prof.Tiers[tierName].List())
}

// AutoReviewConfigTarget resolves the primary configured automated reviewer target from review.code or agents.review.
func AutoReviewConfigTarget(ctx context.Context, mc *models.Component, legacy assistantwire.ReviewConfig) assistantwire.AutoReviewTarget {
	rc, explicit := loadReviewCodeBinding(ctx, mc)
	return ResolveAutoReviewTarget(rc, explicit, legacy)
}

// LoadAutoReviewCandidates loads the ordered, deduplicated configured reviewer candidates, including legacy
// agents.review (strict plan) and the active model profile's reprojected "review" tier candidates.
func LoadAutoReviewCandidates(ctx context.Context, mc *models.Component, legacy assistantwire.ReviewConfig) []assistantwire.AutoReviewTarget {
	rc, explicit := loadReviewCodeBinding(ctx, mc)
	return BuildReviewCandidates(rc, explicit, legacy, loadReviewTierCandidates(ctx, mc))
}

type modelLookup interface {
	ReadStoredLaunchers(ctx context.Context) ([]models.StoredLauncher, error)
	ResolveConcreteModelAndEffortOn(ctx context.Context, machine string, effective assistantwire.ModelBinding, supportsEffort bool, stored []models.StoredLauncher) (string, string)
	LauncherModelResolution(ctx context.Context, machine, launcher string) (map[string]string, string)
	ResolveLauncherModel(ctx context.Context, machine, launcher, model string) (string, bool)
}

func asModelLookup(mc *models.Component) modelLookup {
	if mc == nil {
		return nil
	}
	return mc
}

type launcherResolution struct {
	aliases map[string]string
	def     string
}

func lookupModelAlias(aliases map[string]string, model string) string {
	if len(aliases) == 0 || model == "" {
		return ""
	}
	if target := stripModelPlaceholder(aliases[model]); target != "" {
		return target
	}
	base := proto.TrimModelWindow(model)
	if target := stripModelPlaceholder(aliases[base]); target != "" {
		return target
	}
	for _, k := range slices.Sorted(maps.Keys(aliases)) {
		if strings.EqualFold(k, model) || strings.EqualFold(k, base) {
			if target := stripModelPlaceholder(aliases[k]); target != "" {
				return target
			}
		}
	}
	return ""
}

// expandModelAlias follows aliases up to maxModelAliasHops with a case-insensitive cycle guard
// (e.g. default -> opus -> claude-opus-5-5). It returns ok=true when at least one hop resolved.
func expandModelAlias(aliases map[string]string, model string) (string, bool) {
	cur := stripModelPlaceholder(model)
	if cur == "" || len(aliases) == 0 {
		return "", false
	}
	visited := map[string]struct{}{}
	changed := false
	for range maxModelAliasHops {
		visited[strings.ToLower(cur)] = struct{}{}
		next := lookupModelAlias(aliases, cur)
		if next == "" {
			break
		}
		if _, seen := visited[strings.ToLower(next)]; seen {
			break
		}
		cur = next
		changed = true
	}
	if !changed {
		return "", false
	}
	return CleanModelID(cur), true
}

func resolveModelAlias(
	ctx context.Context,
	lookup modelLookup,
	resCache map[string]launcherResolution,
	machine, launcher, model string,
	stored []models.StoredLauncher,
) string {
	m := stripModelPlaceholder(model)
	machine = strings.TrimSpace(machine)
	launcher = strings.TrimSpace(launcher)
	if lookup == nil || launcher == "" {
		return CleanModelID(m)
	}
	var aliases map[string]string
	var def string
	var rctx context.Context
	var cancel context.CancelFunc
	loaded := false
	defer func() {
		if cancel != nil {
			cancel()
		}
	}()
	ensureCtx := func() context.Context {
		if rctx == nil {
			rctx, cancel = context.WithTimeout(ctx, modelResolveTimeout)
		}
		return rctx
	}
	loadResolution := func() {
		if loaded || machine == "" {
			return
		}
		loaded = true
		k := strings.ToLower(machine) + "\x00" + strings.ToLower(launcher)
		if resCache != nil {
			if cached, ok := resCache[k]; ok {
				aliases, def = cached.aliases, cached.def
				return
			}
		}
		aliases, def = lookup.LauncherModelResolution(ensureCtx(), machine, launcher)
		if resCache != nil {
			resCache[k] = launcherResolution{aliases: aliases, def: def}
		}
	}
	if m != "" && machine != "" {
		loadResolution()
		if expanded, ok := expandModelAlias(aliases, m); ok {
			m = expanded
		}
	}
	m = CleanModelID(m)
	if m == "" {
		if concrete, _ := lookup.ResolveConcreteModelAndEffortOn(ctx, machine, assistantwire.ModelBinding{
			Provider: "launcher." + launcher,
		}, false, stored); CleanModelID(concrete) != "" {
			m = CleanModelID(concrete)
		}
	}
	if machine == "" {
		return CleanModelID(m)
	}
	loadResolution()
	if m == "" {
		m = CleanModelID(def)
		if m == "" {
			if expanded, ok := expandModelAlias(aliases, cmp.Or(stripModelPlaceholder(def), "default")); ok {
				m = expanded
			}
		}
	}
	if m == "" {
		return ""
	}
	if expanded, ok := expandModelAlias(aliases, m); ok {
		return expanded
	}
	if aliases != nil || def != "" {
		if resolved, ok := lookup.ResolveLauncherModel(ensureCtx(), machine, launcher, m); ok {
			if cleaned := CleanModelID(resolved); cleaned != "" {
				m = cleaned
				if expanded, ok := expandModelAlias(aliases, m); ok {
					return expanded
				}
			}
		}
	}
	return CleanModelID(m)
}

// SelectAutoReview resolves the worker's concrete identity on worker.MachineID (falling back to machine) and runs
// SelectHeterogeneousReviewer across candidates on machine.
func SelectAutoReview(
	ctx context.Context,
	mc *models.Component,
	machine string,
	worker proto.Session,
	workerFallbackModel string,
	candidates []assistantwire.AutoReviewTarget,
	resolve CandidateResolver,
) (ModelIdentity, ReviewSelection, error) {
	return selectAutoReviewWith(ctx, asModelLookup(mc), machine, worker, workerFallbackModel, candidates, resolve)
}

func selectAutoReviewWith(
	ctx context.Context,
	lookup modelLookup,
	machine string,
	worker proto.Session,
	workerFallbackModel string,
	candidates []assistantwire.AutoReviewTarget,
	resolve CandidateResolver,
) (ModelIdentity, ReviewSelection, error) {
	var stored []models.StoredLauncher
	if lookup != nil {
		stored, _ = lookup.ReadStoredLaunchers(ctx)
	}
	cache := map[string]string{}
	resCache := map[string]launcherResolution{}
	resolveOn := func(cctx context.Context, targetMachine, launcher, model string) string {
		key := strings.ToLower(strings.TrimSpace(targetMachine)) + "\x00" +
			strings.ToLower(strings.TrimSpace(launcher)) + "\x00" +
			strings.ToLower(strings.TrimSpace(model))
		if v, ok := cache[key]; ok {
			return v
		}
		v := resolveModelAlias(cctx, lookup, resCache, targetMachine, launcher, model, stored)
		cache[key] = v
		return v
	}
	rawWorker := WorkerIdentityFromSession(worker, workerFallbackModel)
	workerMachine := cmp.Or(strings.TrimSpace(worker.MachineID), strings.TrimSpace(machine))
	resolvedWorkerModel := resolveOn(ctx, workerMachine, rawWorker.Launcher(), rawWorker.Model())
	workerID := NewModelIdentity(rawWorker.Launcher(), rawWorker.Agent(), cmp.Or(CleanModelID(resolvedWorkerModel), CleanModelID(rawWorker.Model())))
	resolveReviewer := func(cctx context.Context, launcher, model string) string {
		return resolveOn(cctx, machine, launcher, model)
	}
	sel, err := SelectHeterogeneousReviewer(ctx, workerID, candidates, resolve, resolveReviewer)
	return workerID, sel, err
}

// IsSameModelForFlight recomputes the same-model warning for a Singleflight follower's worker against the joined
// flight's actual launcher and model, so followers never inherit another worker's warning state.
func IsSameModelForFlight(ctx context.Context, mc *models.Component, machine string, worker ModelIdentity, flightLauncher, flightModel string) bool {
	return isSameModelForFlightWith(ctx, asModelLookup(mc), machine, worker, flightLauncher, flightModel)
}

func isSameModelForFlightWith(ctx context.Context, lookup modelLookup, machine string, worker ModelIdentity, flightLauncher, flightModel string) bool {
	var stored []models.StoredLauncher
	if lookup != nil && CleanModelID(flightModel) == "" {
		stored, _ = lookup.ReadStoredLaunchers(ctx)
	}
	resolvedModel := resolveModelAlias(ctx, lookup, nil, machine, flightLauncher, flightModel, stored)
	return SameModelIdentity(worker, NewModelIdentity(flightLauncher, "", cmp.Or(CleanModelID(resolvedModel), CleanModelID(flightModel))))
}

// ReconcileActualModel re-checks the same-model warning when a reviewer reports a concrete runtime model different
// from curModel (e.g. from session.start or live session inspection before cleanup). It preserves an already-true
// curWarning so transient or empty runtime reads never clear a warning.
func ReconcileActualModel(
	ctx context.Context,
	mc *models.Component,
	machine, workerLauncher, workerModel, reviewerLauncher, curModel, actualModel string,
	curWarning bool,
) (string, bool) {
	return reconcileActualModelWith(ctx, asModelLookup(mc), machine, workerLauncher, workerModel, reviewerLauncher, curModel, actualModel, curWarning)
}

func reconcileActualModelWith(
	ctx context.Context,
	lookup modelLookup,
	machine, workerLauncher, workerModel, reviewerLauncher, curModel, actualModel string,
	curWarning bool,
) (string, bool) {
	cleanCur := CleanModelID(curModel)
	cleanActual := CleanModelID(actualModel)
	if cleanActual == "" || strings.EqualFold(cleanActual, cleanCur) {
		return cleanCur, curWarning
	}
	if curWarning {
		return cleanActual, true
	}
	workerID := NewModelIdentity(workerLauncher, "", CleanModelID(workerModel))
	return cleanActual, isSameModelForFlightWith(ctx, lookup, machine, workerID, reviewerLauncher, cleanActual)
}
