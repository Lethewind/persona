package fallback

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ExpandWithExtras expands fallback provider name and appends additional purpose-level bindings,
// recursively flattening any nested fallback providers while preserving order.
func ExpandWithExtras(providers []proto.ManagedLauncher, name, model, effort string, extras []assistantwire.ModelBinding) []proto.FallbackTarget {
	out := Expand(providers, name, model, effort)
	byName := make(map[string]bool)
	for _, p := range providers {
		if p.Kind == proto.KindFallback {
			byName[p.Name] = true
		}
	}
	for _, fb := range extras {
		norm := NormalizeProvider(fb.Provider)
		if norm == "" {
			continue
		}
		eff := strings.ToLower(strings.TrimSpace(fb.Effort))
		if fbName, ok := strings.CutPrefix(norm, "launcher."); ok && byName[fbName] {
			out = append(out, Expand(providers, fbName, fb.Model, eff)...)
			continue
		}
		out = append(out, proto.FallbackTarget{Provider: norm, Model: strings.TrimSpace(fb.Model), Effort: eff})
	}
	return out
}

// ExpandBindings flattens any kind: "fallback" bindings inside list into concrete bindings.
func ExpandBindings(providers []proto.ManagedLauncher, list []assistantwire.ModelBinding) []assistantwire.ModelBinding {
	byName := make(map[string]bool)
	for _, p := range providers {
		if p.Kind == proto.KindFallback {
			byName[p.Name] = true
		}
	}
	out := make([]assistantwire.ModelBinding, 0, len(list))
	for _, cand := range list {
		norm := NormalizeProvider(cand.Provider)
		eff := strings.ToLower(strings.TrimSpace(cand.Effort))
		if name, ok := strings.CutPrefix(norm, "launcher."); ok && byName[name] {
			for _, t := range Expand(providers, name, cand.Model, eff) {
				out = append(out, assistantwire.ModelBinding{Provider: t.Provider, Model: t.Model, Effort: t.Effort})
			}
			continue
		}
		out = append(out, cand)
	}
	return out
}

// SelectLauncher picks the best concrete launcher binding from targets: first compatible, healthy target
// with positive/unknown headroom, falling back to first healthy then first compatible.
func SelectLauncher(
	targets []proto.FallbackTarget,
	base assistantwire.ModelBinding,
	eval func(proto.FallbackTarget) (compatible, healthy, saturated bool),
) (assistantwire.ModelBinding, bool) {
	var firstCompatible, firstHealthy *assistantwire.ModelBinding
	for _, t := range targets {
		compat, healthy, saturated := eval(t)
		if !compat {
			continue
		}
		cand := assistantwire.ModelBinding{
			Provider:       t.Provider,
			Model:          cmp.Or(t.Model, base.Model),
			Effort:         cmp.Or(t.Effort, base.Effort),
			PermissionMode: base.PermissionMode,
			ConfigDir:      base.ConfigDir,
			Orchestrator:   base.Orchestrator,
		}
		if firstCompatible == nil {
			cp := cand
			firstCompatible = &cp
		}
		if !healthy {
			continue
		}
		if firstHealthy == nil {
			cp := cand
			firstHealthy = &cp
		}
		if !saturated {
			return cand, true
		}
	}
	if firstHealthy != nil {
		return *firstHealthy, true
	}
	if firstCompatible != nil {
		return *firstCompatible, true
	}
	return base, false
}

// ResolveDraftTargets validates and expands either draft fallbacks or a saved fallback provider.
func ResolveDraftTargets(managed []proto.ManagedLauncher, name, model, effort string, draft []proto.FallbackTarget, savedName string) ([]proto.FallbackTarget, error) {
	name = strings.TrimSpace(name)
	savedName = strings.TrimSpace(savedName)
	if len(draft) > 0 {
		if err := ValidateTargets(name, draft); err != nil {
			return nil, err
		}
		tmp := proto.ManagedLauncher{Name: cmp.Or(name, "_draft_fallback"), Kind: proto.KindFallback, Fallbacks: NormalizeTargets(draft)}
		cand := slices.Clone(managed)
		if idx := slices.IndexFunc(cand, func(l proto.ManagedLauncher) bool { return l.Name == tmp.Name }); idx >= 0 {
			cand[idx] = tmp
		} else {
			cand = append(cand, tmp)
		}
		if err := ValidateGraph(cand); err != nil {
			return nil, err
		}
		return Expand(cand, tmp.Name, model, effort), nil
	}
	if savedName != "" {
		return Expand(managed, savedName, model, effort), nil
	}
	return nil, nil
}

// TestChain probes each target in order and aggregates per-target results for POST /api/v1/launchers/test.
func TestChain(
	ctx context.Context,
	targets []proto.FallbackTarget,
	probeOne func(proto.FallbackTarget) map[string]any,
) map[string]any {
	out := map[string]any{"ok": false, "ms": 0, "kind": proto.KindFallback}
	if len(targets) == 0 {
		out["error"] = i18n.T(i18n.From(ctx), "assistant-models_launchers.err_fallback_targets_required")
		return out
	}
	started := time.Now()
	results := make([]map[string]any, 0, len(targets))
	var firstErr string
	for _, t := range targets {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		entry := map[string]any{"provider": t.Provider, "model": t.Model, "effort": t.Effort, "ok": false, "ms": 0}
		res := probeOne(t)
		okVal, _ := res["ok"].(bool)
		entry["ok"] = okVal
		if ms, ok := res["ms"]; ok && ms != nil {
			entry["ms"] = ms
		}
		if m, _ := res["model"].(string); m != "" {
			entry["model"] = m
		}
		if e, _ := res["error"].(string); e != "" {
			entry["error"] = e
			if firstErr == "" {
				firstErr = t.Provider + ": " + e
			}
		}
		results = append(results, entry)
		if okVal && out["ok"] == false {
			out["ok"] = true
			out["active_target"] = t.Provider
			out["model"] = entry["model"]
		}
	}
	out["ms"] = int(time.Since(started).Milliseconds())
	out["targets"] = results
	if out["ok"] == false {
		if firstErr != "" {
			out["error"] = firstErr
		} else if ctx != nil && ctx.Err() != nil {
			out["error"] = ctx.Err().Error()
		}
	}
	return out
}

// CheckChain runs CheckModelProvider sequentially across targets, returning on the first passing target.
func CheckChain(
	lang i18n.Lang,
	name string,
	targets []proto.FallbackTarget,
	checkOne func(proto.FallbackTarget) (string, proto.LauncherCheck),
) (string, proto.LauncherCheck) {
	started := time.Now()
	if len(targets) == 0 {
		return "", proto.LauncherCheck{
			Agent: proto.KindFallback,
			OK:    false,
			Error: i18n.T(lang, "assistant-models_launchers.err_fallback_no_target", i18n.Args{"name": name}),
		}
	}
	var lastMachine string
	var lastRes proto.LauncherCheck
	for _, t := range targets {
		m, res := checkOne(t)
		lastMachine, lastRes = m, res
		if res.OK {
			res.Model = cmp.Or(res.Model, t.Model)
			res.Millis = int(time.Since(started).Milliseconds())
			return m, res
		}
	}
	lastRes.Millis = int(time.Since(started).Milliseconds())
	return lastMachine, lastRes
}

// ChainSplit returns the concrete launcher names strictly after currentLauncher (suffix) and strictly
// before currentLauncher (earlier) in fallback provider name's expanded chain.
func ChainSplit(managed []proto.ManagedLauncher, name, currentLauncher string) (suffix, earlier []string) {
	currentLauncher = strings.TrimPrefix(strings.TrimSpace(currentLauncher), "launcher.")
	chain := ExpandLauncherNames(managed, []string{name})
	idx := slices.Index(chain, currentLauncher)
	if idx < 0 {
		return nil, nil
	}
	if idx > 0 {
		earlier = slices.Clone(chain[:idx])
	}
	if idx+1 < len(chain) {
		suffix = slices.Clone(chain[idx+1:])
	}
	return suffix, earlier
}

// ChainSplitAll merges ChainSplit across every composite fallback provider in names.
func ChainSplitAll(managed []proto.ManagedLauncher, names []string, currentLauncher string) (suffix, earlier []string) {
	for _, name := range names {
		if !slices.ContainsFunc(managed, func(l proto.ManagedLauncher) bool { return l.Name == name && l.Kind == proto.KindFallback }) {
			continue
		}
		s, e := ChainSplit(managed, name, currentLauncher)
		for _, ln := range s {
			if !slices.Contains(suffix, ln) {
				suffix = append(suffix, ln)
			}
		}
		for _, ln := range e {
			if !slices.Contains(earlier, ln) {
				earlier = append(earlier, ln)
			}
		}
	}
	return suffix, earlier
}

// LimitFallbackOrder is the autonomous default of assistant.limit_fallbacks: the launchers available, in the order the
// machine lists them, without current (the launcher that stopped), external adapters, blanks and repeats, at most limit.
// A non-positive limit yields no entries because no candidate can satisfy len(out) >= limit from the start.
func LimitFallbackOrder(available []proto.Launcher, current string, limit int) []string {
	var out []string
	seen := map[string]bool{strings.TrimSpace(current): true}
	for _, l := range available {
		name := strings.TrimSpace(l.Name)
		if name == "" || seen[name] || proto.IsExternalLauncher(name) || len(out) >= limit {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// ExpandLimitSuffix expands configured limit-fallback names into concrete launcher names.
// When an entry is a composite fallback provider containing currentLauncher, only targets strictly
// after currentLauncher are emitted so limit handoff never bounces backwards to exhausted primaries.
// A plain launcher name stays as configured, as before composite providers existed.
func ExpandLimitSuffix(managed []proto.ManagedLauncher, currentLauncher string, configured []string) []string {
	currentLauncher = strings.TrimPrefix(strings.TrimSpace(currentLauncher), "launcher.")
	byName := make(map[string]bool)
	for _, p := range managed {
		if p.Kind == proto.KindFallback {
			byName[p.Name] = true
		}
	}
	var out []string
	seen := make(map[string]bool)
	add := func(ln string, chained bool) {
		ln = strings.TrimPrefix(strings.TrimSpace(ln), "launcher.")
		if ln == "" || chained && ln == currentLauncher || seen[ln] {
			return
		}
		seen[ln] = true
		out = append(out, ln)
	}
	for _, raw := range configured {
		name := strings.TrimPrefix(strings.TrimSpace(raw), "launcher.")
		if name == "" {
			continue
		}
		if byName[name] {
			chain := ExpandLauncherNames(managed, []string{name})
			if idx := slices.Index(chain, currentLauncher); idx >= 0 {
				chain = chain[idx+1:]
			}
			for _, ln := range chain {
				add(ln, true)
			}
			continue
		}
		add(name, false)
	}
	return out
}

// AllowsSameLauncherTarget reports whether configured authorizes a fallback to another model on
// currentLauncher: either currentLauncher is explicitly listed as a concrete launcher, or a listed
// composite fallback provider includes (currentLauncher, targetModel) strictly after
// (currentLauncher, currentModel).
func AllowsSameLauncherTarget(managed []proto.ManagedLauncher, currentLauncher, currentModel, targetModel string, configured []string) bool {
	currentLauncher = strings.TrimPrefix(strings.TrimSpace(currentLauncher), "launcher.")
	currentModel = strings.TrimSpace(currentModel)
	targetModel = strings.TrimSpace(targetModel)
	if currentLauncher == "" || targetModel == currentModel {
		return false
	}
	byName := make(map[string]bool)
	for _, p := range managed {
		if p.Kind == proto.KindFallback {
			byName[p.Name] = true
		}
	}
	wantProvider := "launcher." + currentLauncher
	for _, raw := range configured {
		name := strings.TrimPrefix(strings.TrimSpace(raw), "launcher.")
		if name == "" {
			continue
		}
		if byName[name] {
			chain := Expand(managed, name, "", "")
			idx := slices.IndexFunc(chain, func(t proto.FallbackTarget) bool {
				return t.Provider == wantProvider && t.Model == currentModel
			})
			if idx < 0 {
				continue
			}
			for _, t := range chain[idx+1:] {
				if t.Provider == wantProvider && t.Model == targetModel {
					return true
				}
			}
			continue
		}
		if name == currentLauncher {
			return true
		}
	}
	return false
}

// TransitiveDependents returns the set of provider IDs ("launcher.<name>") affected by editing
// fallback provider name: "launcher.<name>" itself plus every other composite provider referencing it
// directly or transitively.
func TransitiveDependents(managed []proto.ManagedLauncher, name string) map[string]bool {
	affected := map[string]bool{"launcher." + name: true}
	changed := true
	for changed {
		changed = false
		for _, p := range managed {
			if p.Kind != proto.KindFallback {
				continue
			}
			pid := "launcher." + p.Name
			if affected[pid] {
				continue
			}
			for _, t := range p.Fallbacks {
				if affected[NormalizeProvider(t.Provider)] {
					affected[pid] = true
					changed = true
					break
				}
			}
		}
	}
	return affected
}
