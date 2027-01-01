package extension

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Lark token providers (docs/extensions/lark-token-providers.md): an extension's lark_token_providers contribution
// supplies the access tokens of the user's Feishu / Lark apps instead of the app secret. An app whose token source is
// a contribution has its tenant token, its users' tokens and its long connection's address asked of that program, and
// the hub never reads or sends the app's secret. The registry only says which contributions are on and for which
// clouds; calling them (lark_tokens.tenant, lark_tokens.user, lark_tokens.endpoint) is the manager's
// (extmgr/token_providers.go). Several extensions may declare the same cloud: the user picks one per app.

// larkTokenNameMost is the longest name of one lark_token_providers item, the same as manifest.schema.json's.
const larkTokenNameMost = 80

// LarkTokenProvider is one lark_token_providers contribution that is on: its extension is enabled, has no problem and
// has the contribution switched on.
type LarkTokenProvider struct {
	// extension is the extension's canonical id, contribution the item's id.
	extension, contribution string
	// name is the contribution's name: what the bot's settings list it as.
	name string
	// kinds are the clouds it supplies tokens for (feishu, lark).
	kinds []string
}

// ID is the provider as a setting stores it: "<extension>/<contribution>".
func (p LarkTokenProvider) ID() string { return p.extension + "/" + p.contribution }

// Extension is the canonical id of the extension whose contribution p is.
func (p LarkTokenProvider) Extension() string { return p.extension }

// Contribution is the item's id in its manifest.
func (p LarkTokenProvider) Contribution() string { return p.contribution }

// Name is the contribution's name, what the bot's settings list it as.
func (p LarkTokenProvider) Name() string { return p.name }

// Supplies says whether p supplies tokens for kind's apps.
func (p LarkTokenProvider) Supplies(kind string) bool { return slices.Contains(p.kinds, kind) }

// checkLarkTokenProvider holds one lark_token_providers item to the point's rules (Points' Item).
func checkLarkTokenProvider(p LarkTokenProviderItem) error {
	if !idPattern.MatchString(string(p.ID)) {
		return fmt.Errorf("lark_token_providers id %q: a-z0-9_-", p.ID)
	}
	if !shortText(p.Name, larkTokenNameMost) {
		return fmt.Errorf("lark_token_providers %s: a name of 1 to %d characters, no control characters", p.ID, larkTokenNameMost)
	}
	if len(p.Kinds) == 0 || len(p.Kinds) > len(wire.LarkTokenKinds) {
		return fmt.Errorf("lark_token_providers %s: 1 to %d kinds", p.ID, len(wire.LarkTokenKinds))
	}
	for i, k := range p.Kinds {
		if !k.Valid() {
			return fmt.Errorf("lark_token_providers %s: kind %q: one of feishu, lark", p.ID, k)
		}
		if slices.Contains(p.Kinds[:i], k) {
			return fmt.Errorf("lark_token_providers %s: kind %q twice", p.ID, k)
		}
	}
	return nil
}

// larkTokenProvidersOn are p's lark_token_providers contributions that are on. Called with r.mu held; id is p's
// canonical id.
func larkTokenProvidersOn(id string, p *Extension) []LarkTokenProvider {
	if p == nil || !p.Record.Enabled || p.Problem != "" || p.Manifest == nil {
		return nil
	}
	on := p.Manifest.Items("lark_token_providers")
	var out []LarkTokenProvider
	for _, it := range p.Manifest.LarkTokenProviders() {
		if !slices.Contains(on, string(it.ID)) {
			continue
		}
		kinds := make([]string, len(it.Kinds))
		for i, k := range it.Kinds {
			kinds[i] = string(k)
		}
		out = append(out, LarkTokenProvider{extension: id, contribution: string(it.ID), name: it.Name, kinds: kinds})
	}
	return out
}

// LarkTokenProviders are the contributions that are on and supply tokens for kind's apps ("" for every kind), by
// extension id and then in manifest order.
func (r *Registry) LarkTokenProviders(kind string) []LarkTokenProvider {
	r.mu.Lock()
	defer r.mu.readUnlock()
	var out []LarkTokenProvider
	for _, id := range r.sortedIDs() {
		for _, p := range larkTokenProvidersOn(id, r.extensions[id]) {
			if kind == "" || p.Supplies(kind) {
				out = append(out, p)
			}
		}
	}
	return out
}

// LarkTokenProviderFor is the contribution a setting names ("<extension>/<contribution>") while it is on; false when
// it is not installed, off or the text names none. A stored id keeps the extension id of the day it was saved, so the
// extension is followed through renames; the answer's Extension() is the canonical id.
func (r *Registry) LarkTokenProviderFor(id string) (LarkTokenProvider, bool) {
	ext, contribution, ok := strings.Cut(id, "/")
	if !ok || ext == "" || contribution == "" {
		return LarkTokenProvider{}, false
	}
	r.mu.Lock()
	defer r.mu.readUnlock()
	canonical := r.canonicalID(ext)
	for _, p := range larkTokenProvidersOn(canonical, r.extensions[canonical]) {
		if p.contribution == contribution {
			return p, true
		}
	}
	return LarkTokenProvider{}, false
}
