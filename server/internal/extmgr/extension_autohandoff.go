package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/extension"
)

// builtinAutoHandoffMarket is the market the unattended built-in handoff
// resolves through. A SourceBuiltin row has no market origin, so it is treated
// as a candidate only against the host's official market, and only when the
// extension explicitly opted in and its persisted row is a real, finalized
// installation.
func (h *Manager) builtinAutoHandoffMarket() (string, bool) {
	for _, v := range h.marketViews() {
		if extension.IsOfficialMarket(v.Spec) {
			return v.ID, true
		}
	}
	return "", false
}

// autoHandoffEligible reports whether p is a persisted SourceBuiltin installation
// the hub may hand off to the official market without an owner confirmation.
// Every condition here is fail-closed: a fresh or disabled hub, a shell, a
// bootstrap failure, a pending grant, a module switch or a proxy row never
// becomes an automatic candidate.
func (h *Manager) autoHandoffEligible(p *extension.Extension) bool {
	if p == nil || p.Record.Source != extension.SourceBuiltin {
		return false
	}
	r := p.Record
	reg := h.extensions.reg
	if !reg.AutoBuiltinHandoffOptedIn(r.ID) {
		return false
	}
	// A real persisted row: the bootstrap writes InstalledAt and UpdatedAt
	// together; an uninstalled shell keeps InstalledAt with UpdatedAt zero.
	if r.InstalledAt.IsZero() || r.UpdatedAt.IsZero() {
		return false
	}
	if !r.Enabled || p.PendingBuiltin != nil || r.SupersedesPackage() || p.ReadOnly() {
		return false
	}
	if reg.ModuleHeld(r.ID) {
		return false
	}
	// The live registry state must match a persisted SourceBuiltin row of the
	// same installation. A memory-only registration or a row another actor
	// replaced is not an automatic candidate.
	stored := reg.PersistedBuiltinRow(context.Background(), r.ID)
	if stored == nil || !stored.Enabled || stored.UpdatedAt.IsZero() ||
		!stored.InstalledAt.Equal(r.InstalledAt) {
		return false
	}
	return true
}

// upgradeMarketFor returns the market an installed extension upgrades from and
// whether this is the first SourceBuiltin -> market handoff (which skips
// cross-source version ordering). Ordinary market installs keep their recorded
// origin and compare SemVer as before. The bool is false when the extension
// has no automatic upgrade source.
func (h *Manager) upgradeMarketFor(p *extension.Extension) (mid string, builtin bool, ok bool) {
	if mid := upgradesFrom(p); mid != "" {
		return mid, false, true
	}
	if p.Record.Source == extension.SourceBuiltin && h.autoHandoffEligible(p) {
		if mid, exists := h.builtinAutoHandoffMarket(); exists {
			return mid, true, true
		}
	}
	return "", false, false
}
