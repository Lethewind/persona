package models

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// modelFamilies are the family names a caller may give in place of a model ID (proto.ModelFamily).
var modelFamilies = []string{"claude", "gemini", "gpt"}

// bareModelFamily is the family model names when it is a bare family name ("gemini", " Gemini "), not a model ID.
func bareModelFamily(model string) (string, bool) {
	family := strings.ToLower(strings.TrimSpace(model))
	return family, slices.Contains(modelFamilies, family)
}

// familyFit is what a bare family name stands for on one launcher (familyModelOn).
type familyFit struct {
	id       string   // the launcher's model of the family (the family name itself where it lists that); "" for none
	known    bool     // the launcher's list (the node's, or the manager's for a managed launcher) was at hand
	declared []string // what the launcher lists, for a refusal
	other    bool     // a managed launcher's own default model is of another family
}

// familyModelOn resolves a bare family name on launcher on machine, in this order: the entry the node's list has under
// that very name; the list's default when it is of the family; a Persona-managed launcher's (or channel alias's) own
// default model of the family; the first model of the family the node's list has; the first one the managed launcher
// declares. The managed launcher's are at hand on the manager without asking the node, so a list the node cannot read
// (agy answers none on some paths, launcher_models.go) still names one.
func (c *Component) familyModelOn(ctx context.Context, machine, launcher, model, family string) familyFit {
	var fit familyFit
	of := func(id string) bool {
		_, bare := bareModelFamily(id) // a launcher that names a family as its model names no model
		return !bare && proto.ModelFamily(proto.ChannelModel{}, id) == family
	}
	if set := c.LauncherModelSet(ctx, machine, launcher); set != nil {
		fit.known = true
		// a copy: the cache owns its slice, and the managed launcher's own models are appended to it below
		fit.declared = slices.Clone(c.declaredLauncherModels(ctx, machine, launcher))
		if i := slices.IndexFunc(fit.declared, func(d string) bool { return strings.EqualFold(d, strings.TrimSpace(model)) }); i >= 0 {
			fit.id = fit.declared[i] // listed under the family name itself: that entry, as the launcher spells it
			return fit
		}
		if _, def := c.LauncherModelResolution(ctx, machine, launcher); of(def) {
			fit.id = def
			return fit
		}
	}
	l, managed := c.ManagedNamed(ctx, launcher)
	if managed && l.Model != "" {
		if of(l.Model) {
			fit.id = l.Model
			return fit
		}
		_, bare := bareModelFamily(l.Model)
		fit.other = !bare && proto.ModelFamily(proto.ChannelModel{}, l.Model) != ""
	}
	if i := slices.IndexFunc(fit.declared, of); i >= 0 {
		fit.id = fit.declared[i]
		return fit
	}
	if !managed {
		return fit
	}
	for _, m := range l.Models {
		if m.ID == "" {
			continue
		}
		fit.known = true
		fit.declared = append(fit.declared, m.ID)
		if fit.id == "" && of(m.ID) {
			fit.id = m.ID
		}
	}
	return fit
}

// refusesFamily: the list says what it runs (every model it lists is of a family) and none is family's.
func refusesFamily(declared []string, family string) bool {
	return len(declared) > 0 && !slices.ContainsFunc(declared, func(d string) bool {
		f := proto.ModelFamily(proto.ChannelModel{}, d)
		return f == "" || f == family
	})
}

// ResolveCandidateModel is resolveLauncherModel for a tier's candidate (chooseTierCandidate, keepTierCandidate).
func (c *Component) ResolveCandidateModel(ctx context.Context, machine, launcher, model string) (string, bool) {
	family, ok := bareModelFamily(model)
	if !ok {
		return c.ResolveLauncherModel(ctx, machine, launcher, model)
	}
	fit := c.familyModelOn(ctx, machine, launcher, model, family)
	switch {
	case fit.id != "":
		return fit.id, true
	case !fit.known, !fit.other && !refusesFamily(fit.declared, family):
		return model, true
	}
	return "", false
}

// ValidateLauncherModel applies the native runtime's declared families to an explicit model. Only a launcher named as
// its runtime gets this static check; aliases and custom launchers remain fail-open. A catalog entry that explicitly
// offers the model is stronger evidence than the runtime's native family, matching the start path's compatibility rule.
func (c *Component) ValidateLauncherModel(ctx context.Context, machine string, b assistantwire.ModelBinding) error {
	launcher, isLauncher := strings.CutPrefix(b.Provider, "launcher.")
	family := proto.ModelFamily(proto.ChannelModel{}, b.Model)
	if !isLauncher || launcher == "" || b.Model == "" || family == "" {
		return nil
	}
	runtime, known := c.RuntimeCaps(ctx)[launcher]
	if !known || len(runtime.Families) == 0 || slices.Contains(runtime.Families, family) {
		return nil
	}
	if c.LauncherModelSet(ctx, machine, launcher) != nil {
		if _, offered := c.ResolveCandidateModel(ctx, machine, launcher, b.Model); offered {
			return nil
		}
	}
	return fmt.Errorf("launcher %q does not support model %q (model family %q); choose a compatible model or leave model empty to use the launcher default", launcher, b.Model, family)
}
