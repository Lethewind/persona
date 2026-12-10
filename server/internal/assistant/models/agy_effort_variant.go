package models

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

func isAgyRuntime(runtimeOrEngine string) bool {
	s := strings.TrimSpace(runtimeOrEngine)
	if s == "" {
		return false
	}
	return proto.AssistantEngineKind(s) == "agy" || AssistantKind(s) == "agy"
}

func (c *Component) launcherIsAgy(ctx context.Context, machine, launcher, runtime string) bool {
	if isAgyRuntime(runtime) {
		return true
	}
	if strings.TrimSpace(runtime) != "" {
		return false
	}
	launcher = strings.TrimSpace(launcher)
	if launcher == "" {
		return false
	}
	if isAgyRuntime(launcher) {
		return true
	}
	if l, ok := c.ConfiguredLauncher(ctx, machine, launcher); ok {
		if agent := cmp.Or(l.AgentType, l.Agent); agent != "" {
			return isAgyRuntime(agent)
		}
	}
	if m, ok := c.ManagedNamed(ctx, launcher); ok {
		return isAgyRuntime(m.AgentType())
	}
	st := &c.models
	st.ZshrcMu.Lock()
	seen := st.Zshrc
	st.ZshrcMu.Unlock()
	if seen == nil {
		if store := c.host.Store(); store != nil {
			_, _ = MemoSetting(ctx, store, LaunchersZshrcKey, &seen)
		}
	}
	if machine != "" {
		for _, l := range seen[machine] {
			if l.Name == launcher {
				return isAgyRuntime(l.Agent)
			}
		}
	} else {
		for _, list := range seen {
			for _, l := range list {
				if l.Name == launcher {
					return isAgyRuntime(l.Agent)
				}
			}
		}
	}
	return false
}

// normalizeAgyVariantOn folds an explicit effort level into a concrete Antigravity effort-variant model ID so callers
// never persist or dispatch a misaligned pair such as model="...-medium" + effort="xhigh".
//
// When assistant-purpose cached catalog rows are present for (machine, launcher), only models belonging to a real
// variant group are rewritten so lone models whose IDs happen to end in an effort word (for example "solo-max") stay
// untouched. With clampUnsupported=true (cross-engine switches), an effort missing from the variant group clamps into
// the catalog's supported levels for that family. When the catalog is cold/empty, only models already carrying a
// recognized effort suffix are resolved via proto.ResolveEffortVariantModel.
func (c *Component) normalizeAgyVariantOn(ctx context.Context, machine, launcher, runtime, model, effort string, clampUnsupported bool) (string, string) {
	model = strings.TrimSpace(model)
	effort = strings.TrimSpace(effort)
	if model == "" || effort == "" || strings.EqualFold(effort, "auto") || proto.IsOrchestratorModelID(model) {
		return model, effort
	}
	if !c.launcherIsAgy(ctx, machine, launcher, runtime) {
		return model, effort
	}
	eff := strings.ToLower(effort)
	if !slices.Contains(proto.EffortLevels, eff) {
		return model, effort
	}

	modelCore := proto.TrimModelWindow(model)
	window := model[len(modelCore):]
	resolvedSuffix, hasSuffix := proto.ResolveEffortVariantModel(model, eff)
	base := modelCore
	if hasSuffix {
		if splitBase, _, ok := SplitEffortSuffix(strings.ToLower(modelCore)); ok {
			base = modelCore[:len(splitBase)]
		}
	}

	var rows []proto.AgentModel
	if machine != "" && launcher != "" {
		rows = c.cachedLauncherModelRows(WithLauncherPurpose(ctx, "assistant"), machine, launcher)
	}
	if len(rows) > 0 {
		variants := map[string]string{}
		for _, row := range rows {
			id := strings.TrimSpace(row.ID)
			if row.Custom || id == "" || proto.IsOrchestratorModelID(id) {
				continue
			}
			idCore := proto.TrimModelWindow(id)
			rb, rl, ok := SplitEffortSuffix(strings.ToLower(idCore))
			if !ok || !slices.Contains(proto.EffortLevels, rl) || !strings.EqualFold(rb, base) {
				continue
			}
			if _, exists := variants[rl]; !exists {
				variants[rl] = id
			}
		}
		isVariantGroup := len(variants) > 1 || (!hasSuffix && len(variants) >= 1)
		if !isVariantGroup {
			return model, effort
		}
		targetLevel := eff
		if _, ok := variants[targetLevel]; !ok {
			if !clampUnsupported {
				return model, effort
			}
			supported := make([]string, 0, len(variants))
			for _, lvl := range proto.EffortLevels {
				if _, ok := variants[lvl]; ok {
					supported = append(supported, lvl)
				}
			}
			if len(supported) == 0 {
				return model, effort
			}
			targetLevel = clampEffort(eff, supported)
		}
		target := variants[targetLevel]
		if target == "" {
			return model, effort
		}
		if window != "" && !strings.HasSuffix(strings.ToLower(target), proto.OneMillionSuffix) {
			target += window
		}
		return target, ""
	}

	if hasSuffix {
		return resolvedSuffix, ""
	}
	return model, effort
}

// EffectiveRequestedModel projects a conversation's persisted pick into the effective requested model ID used for
// reply-model attribution. It folds legacy misaligned Antigravity picks (for example model="...-medium",
// effort="xhigh" -> "...-xhigh") and canonical folded base picks ("gemini-4-neon" + "xhigh" when running a variant of
// that base) using only pick.Effort, never session.Effort, so genuine model downgrades still surface as mismatches.
func EffectiveRequestedModel(agent, actualModel string, pick *proto.ModelPick) string {
	if pick == nil {
		return ""
	}
	model := strings.TrimSpace(pick.Model)
	effort := strings.ToLower(strings.TrimSpace(pick.Effort))
	if model == "" || effort == "" || !slices.Contains(proto.EffortLevels, effort) {
		return model
	}
	if isAgyRuntime(agent) || isAgyRuntime(pick.Runtime) || isAgyRuntime(pick.Launcher) {
		if resolved, ok := proto.ResolveEffortVariantModel(model, effort); ok {
			return resolved
		}
	}
	actualCore := proto.TrimModelWindow(strings.TrimSpace(actualModel))
	modelCore := proto.TrimModelWindow(model)
	if actualCore != "" && !proto.IsOrchestratorModelID(actualCore) && !proto.IsOrchestratorModelID(modelCore) {
		if base, _, ok := SplitEffortSuffix(strings.ToLower(actualCore)); ok && strings.EqualFold(base, modelCore) {
			return modelCore + "-" + effort + model[len(modelCore):]
		}
	}
	return model
}

// ReconcileFoldedEffort aligns row.Effort with the active folded suffix effort when the session is already running a
// model ID carrying that suffix (for example gemini-4-neon-xhigh with model_pick {model: "gemini-4-neon", effort:
// "xhigh"} or legacy misaligned {model: "gemini-4-neon-medium", effort: "xhigh"}), preventing an older node or stale
// transcript mode from displaying the previous model's effort while leaving genuine downgrades untouched.
func ReconcileFoldedEffort(row *proto.Session) {
	if row == nil || row.ModelPick == nil || row.ModelPick.Effort == "" || row.Model == "" {
		return
	}
	base, suffixEffort, ok := SplitEffortSuffix(strings.ToLower(proto.TrimModelWindow(row.Model)))
	if !ok || !strings.EqualFold(suffixEffort, row.ModelPick.Effort) {
		return
	}
	pickModel := strings.ToLower(proto.TrimModelWindow(row.ModelPick.Model))
	if pickModel == base || pickModel == strings.ToLower(proto.TrimModelWindow(row.Model)) {
		row.Effort = suffixEffort
		return
	}
	if pickBase, _, pickHasSuffix := SplitEffortSuffix(pickModel); pickHasSuffix && pickBase == base {
		row.Effort = suffixEffort
	}
}

// ResolveSegmentModeUpdate normalizes session.modes updates written back to a logical conversation segment so an
// effort change on an Antigravity variant segment advances the stored variant model ID instead of leaving a misaligned
// (model="...-medium", effort="xhigh") row in Postgres.
func (c *Component) ResolveSegmentModeUpdate(ctx context.Context, machine, launcher, engine, currentModel string, reqModel, reqEffort *string) (*string, *string) {
	if reqEffort == nil {
		return reqModel, reqEffort
	}
	effort := strings.TrimSpace(*reqEffort)
	if effort == "" {
		return reqModel, reqEffort
	}
	baseModel := strings.TrimSpace(currentModel)
	if reqModel != nil {
		baseModel = strings.TrimSpace(*reqModel)
	}
	if baseModel == "" {
		return reqModel, reqEffort
	}
	nextModel, nextEffort := c.normalizeAgyVariantOn(ctx, machine, launcher, cmp.Or(engine, launcher), baseModel, effort, false)
	if nextModel == baseModel && nextEffort == effort {
		return reqModel, reqEffort
	}
	return &nextModel, &nextEffort
}
