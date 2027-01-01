package extension

import (
	"slices"
	"sort"

	"github.com/nwverse/persona/server/internal/secretref"
)

// Secret providers (docs/extensions/secret-providers.md): an extension's secret_providers contribution supplies the
// values of references of its schemes (op://vault/item/field). The registry only says which enabled extension claims
// a scheme; resolving is the manager's (extmgr/secret_providers.go).

// ReferenceMost is the longest reference a setting may hold. The canonical constant lives in the secretref leaf so
// the computer-use node module shares the bound.
const ReferenceMost = secretref.MaxReference

// SecretProvider is the contribution that resolves references of one scheme.
type SecretProvider struct {
	Extension, Contribution string
	// Name is the contribution's name (1Password), for "From 1Password: op://…".
	Name string
}

// ReferenceScheme is the scheme of a reference ("op" for op://vault/item/field); false for text that cannot be one
// (no scheme, a reserved one such as https, nothing after ://, too long, a control character). The rule lives in the
// secretref leaf and is shared with the computer-use node fill path.
func ReferenceScheme(ref string) (string, bool) { return secretref.Scheme(ref) }

// SecretProviderFor is the enabled extension (without a problem, the contribution switched on) that claims scheme.
// The install refuses a second claim, so there is at most one.
func (r *Registry) SecretProviderFor(scheme string) (SecretProvider, bool) {
	r.mu.Lock()
	defer r.mu.readUnlock()
	ids := make([]string, 0, len(r.extensions))
	for id := range r.extensions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := r.extensions[id]
		if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil {
			continue
		}
		for _, it := range p.Manifest.SecretProviders() {
			if slices.Contains(it.Schemes, scheme) {
				return SecretProvider{Extension: id, Contribution: it.ID, Name: it.Name}, true
			}
		}
	}
	return SecretProvider{}, false
}
