package models

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// familyAliasPrefix reserves an explicit logical-name namespace. Every other model ID stays untouched.
const familyAliasPrefix = "family:"

// familyAlias asks for the newest listed generation of a family, optionally constrained by its context window and
// effort support. Constraints use dots because the whole alias remains a valid model ID in older persisted records.
type familyAlias struct {
	family     string
	minContext int
	effort     string
}

func isFamilyAlias(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), familyAliasPrefix)
}

func parseFamilyAlias(model string) (familyAlias, bool) {
	parts := strings.Split(strings.TrimSpace(model), ":")
	if len(parts) < 2 || !strings.EqualFold(parts[0], "family") {
		return familyAlias{}, false
	}
	a := familyAlias{family: normalizeCatalogID(parts[1])}
	if a.family == "" {
		return familyAlias{}, false
	}
	seen := map[string]bool{}
	for _, part := range parts[2:] {
		key, value, ok := strings.Cut(part, ".")
		if !ok || value == "" || seen[key] {
			return familyAlias{}, false
		}
		seen[key] = true
		switch key {
		case "min-context":
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 {
				return familyAlias{}, false
			}
			a.minContext = n
		case "effort":
			a.effort = strings.ToLower(value)
		default:
			return familyAlias{}, false
		}
	}
	return a, true
}

func (a familyAlias) matches(m proto.ProviderModel, vocab []string) bool {
	key := catalogGenerationKey(m.ID)
	if key != a.family {
		rest, ok := strings.CutPrefix(key, a.family)
		if !ok || rest == "" || !strings.ContainsRune("-._", rune(rest[0])) {
			return false
		}
	}
	enriched := EnrichModel(m)
	if enriched.ContextWindow < a.minContext {
		return false
	}
	if a.effort == "" {
		return true
	}
	if len(enriched.AllEfforts) > 0 {
		// AllEfforts is the gateway's complete report. Efforts is its lossy Claude projection and must not
		// manufacture a level the provider's own runtime did not report.
		return slices.ContainsFunc(proto.ProjectEfforts(enriched.AllEfforts, vocab), func(effort string) bool { return strings.EqualFold(effort, a.effort) })
	}
	if slices.ContainsFunc(enriched.Efforts, func(effort string) bool { return strings.EqualFold(effort, a.effort) }) {
		return true
	}
	if len(enriched.Efforts) > 0 || enriched.NoEffort {
		return false
	}
	// Some gateways expose effort variants as separate model IDs rather than metadata.
	id := strings.TrimSuffix(normalizeCatalogID(m.ID), "[1m]")
	id = modelDateSuffix.ReplaceAllString(id, "")
	_, effort, ok := proto.SplitModelEffortSuffix(id)
	return ok && strings.EqualFold(effort, a.effort)
}

type familyAliasCandidate struct {
	model      proto.ProviderModel
	normalized string
	version    []int
	date       string
	numbered   bool
}

func newFamilyAliasCandidate(m proto.ProviderModel) familyAliasCandidate {
	c := familyAliasCandidate{model: m, normalized: catalogGenerationKey(m.ID)}
	if generation, ok := parseModelGeneration(c.normalized); ok {
		c.version, c.numbered = generation.version, true
	}
	id := strings.TrimSuffix(normalizeCatalogID(m.ID), "[1m]")
	c.date = strings.TrimPrefix(modelDateSuffix.FindString(id), "-")
	return c
}

// newerThan provides a total, catalog-order-independent order: numbered generations before unnumbered names, then
// numeric generation, date, and stable spellings. An undated base ID wins a tie with its context-marked variant.
func (c familyAliasCandidate) newerThan(other familyAliasCandidate) bool {
	if c.numbered != other.numbered {
		return c.numbered
	}
	if c.numbered {
		if order := compareVersion(c.version, other.version); order != 0 {
			return order > 0
		}
	}
	if c.date != other.date {
		return c.date > other.date
	}
	if c.normalized != other.normalized {
		return c.normalized < other.normalized
	}
	return c.model.ID < other.model.ID
}

// resolveFamilyAlias reads only the last complete saved gateway catalog. It never refreshes or probes a provider.
func resolveFamilyAlias(l StoredLauncher, model string) (string, bool, error) {
	if !isFamilyAlias(model) {
		return "", false, nil
	}
	a, ok := parseFamilyAlias(model)
	if !ok {
		return "", true, i18n.Err("assistant-models.err_family_alias_invalid", i18n.Args{"model": model})
	}
	var best *familyAliasCandidate
	vocab := ProviderEffortVocab(l.Kind, l.AgentType())
	if l.GatewayCatalog != nil {
		for _, m := range l.GatewayCatalog.Models {
			if m.ID == "" || !a.matches(m, vocab) {
				continue
			}
			candidate := newFamilyAliasCandidate(m)
			if best == nil || candidate.newerThan(*best) {
				copy := candidate
				best = &copy
			}
		}
	}
	if best == nil {
		return "", true, i18n.Err("assistant-models.err_family_alias_unresolved", i18n.Args{"model": model, "provider": l.Name})
	}
	return best.model.ID, true, nil
}

// resolveLauncherFamilyAliases resolves every model field a node can put in its environment. Other fields, including
// legacy tier names and concrete IDs, keep their exact spelling; the stored launcher is only copied, never rewritten.
func resolveLauncherFamilyAliases(l StoredLauncher) (StoredLauncher, error) {
	for _, field := range []*string{&l.Model, &l.SmallModel, &l.SubagentModel, &l.CustomModel,
		&l.OpusModel, &l.SonnetModel, &l.HaikuModel, &l.FableModel} {
		if !isFamilyAlias(*field) {
			continue
		}
		resolved, _, err := resolveFamilyAlias(l, *field)
		if err != nil {
			return l, err
		}
		*field = resolved
	}
	return l, nil
}

// familyAliasTarget reports whether resolving model would reach a logical alias, directly or through a legacy tier.
func familyAliasTarget(l StoredLauncher, model string) bool {
	if isFamilyAlias(model) {
		return true
	}
	if tier, ok := apiTierAliasKey(model); ok {
		return isFamilyAlias(apiTierAliases[tier](l))
	}
	return false
}

// resolveConfiguredFamilyAlias resolves only bindings that use the new syntax. Existing concrete IDs, legacy tier
// aliases, and empty provider defaults keep their previous representation and behavior.
func (c *Component) resolveConfiguredFamilyAlias(ctx context.Context, b assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	name, ok := strings.CutPrefix(b.Provider, "launcher.")
	if !ok {
		return b, nil
	}
	for _, l := range c.StoredLaunchers(ctx) {
		if l.Name != name {
			continue
		}
		model := b.Model
		if model == "" {
			model = l.Model
		}
		if !familyAliasTarget(l, model) {
			return b, nil
		}
		resolved, err := resolveAPITierAlias(l, model)
		if err != nil {
			return b, err
		}
		b.Model = resolved
		return b, nil
	}
	if isFamilyAlias(b.Model) {
		return b, i18n.Err("assistant-models.err_family_alias_unresolved", i18n.Args{"model": b.Model, "provider": name})
	}
	return b, nil
}
