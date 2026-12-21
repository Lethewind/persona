package extmgr

import (
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Plugins upgrade themselves from their markets (docs/extensions/extensions.md "Auto-upgrade"): the hub reads the registered
// markets every few hours and installs a newer version of a plugin it installed from one, when the version asks for
// nothing more than the user granted and nothing is using the plugin, after a snapshot of its data
// (extension_upgrade_backup.go). One that asks for more waits for the user; one that does not come up is rolled back
// with its data (watchUpgrade) and not tried again. One switched off waits until it is on again:
// with no program running, watchUpgrade could not tell whether the new version comes up. Built-in, hub.json's and
// plugins installed from elsewhere (a directory, a file, a URL, a remote socket) are never upgraded by the hub.

const (
	extensionUpgradesKey  = "plugin_upgrades"
	extensionUpgradeActor = "自动升级"
	// extensionUpgradeEvery is how often it looks (reading a market only when its index is due); extensionUpgradeFirst is
	// the first look after the hub starts.
	extensionUpgradeEvery = time.Minute
	extensionUpgradeFirst = 2 * time.Minute
	// marketJitter spreads the markets' reads; marketBackoff is the first wait after a read failed (doubling, up to
	// marketStale).
	marketJitter  = 30 * time.Minute
	marketBackoff = 15 * time.Minute
)

// States of a newer version (ExtensionUpgrade.State).
const (
	upgradeAvailable    = "available"        // it goes in at the next look
	upgradeWaitingIdle  = "waiting_idle"     // the plugin (or the assistant) is busy
	upgradeNeedsConsent = "needs_permission" // it asks for more: the user confirms it in the app
	upgradeOff          = "off"              // auto-upgrade is off for it (or for all), or paused while it is switched off
	upgradeSkipped      = "skipped"          // this version rolled back: not tried again
	upgradeFailed       = "failed"           // installing it failed: tried again after the market's next read
	upgradeIncompatible = "incompatible"     // no package for this hub, or a newer hub needed
)

// skippedByUser is extensionUpgradeSettings.SkippedBy (and ExtensionUpgrade.SkippedBy) for a version the user rolled back
// from by hand, as opposed to one that did not come up.
const skippedByUser = "user"

// Reasons why ExtensionView.AutoUpgradePaused suspends the saved auto-upgrade switch without changing it.
const (
	autoUpgradePausedDisabled      = "disabled"
	autoUpgradePausedMarketRemoved = "market_removed"
)

// extensionUpgradeSettings are the switches and what the hub remembers (the hub's settings, key plugin_upgrades).
type extensionUpgradeSettings struct {
	Auto *bool    `json:"auto,omitempty"` // nil: on
	Off  []string `json:"off,omitempty"`  // plugins the user switched off
	// Skipped: plugin → the version that rolled back; Notified: plugin → the version the user was told asks for more.
	Skipped  map[string]string               `json:"skipped,omitempty"`
	Notified map[string]string               `json:"notified,omitempty"`
	Last     map[string]ExtensionUpgradeNote `json:"last,omitempty"`
	// SkippedBy: plugin → skippedByUser when its skipped version is one the user rolled back from (absent: it did not
	// come up).
	SkippedBy map[string]string `json:"skipped_by,omitempty"`
	// Blocked: storage key → a stable reason when automatic attempts must stop
	// for the whole slot after a rollback commit or data restore failed. Unlike
	// Skipped (one withdrawn version), this survives a newer market release and
	// restarts until the owner retries explicitly.
	Blocked map[string]string `json:"blocked,omitempty"`
}

// blockedRestoreFailed and blockedRollbackFailed are stable reasons stored in
// ExtensionUpgradeSettings.Blocked and shown as the failure detail.
const (
	blockedRollbackFailed = "rollback_failed"
	blockedRestoreFailed  = "restore_failed"
	blockedStartupUnknown = "startup_unknown"
)

// autoOff: automatic upgrades are off for plugin id (its storage key), by the switch for all or by its own.
func (s *extensionUpgradeSettings) autoOff(id string) bool {
	return (s.Auto != nil && !*s.Auto) || slices.Contains(s.Off, id)
}

// ExtensionUpgradeNote is what happened last with a plugin's upgrade, for its page in the app.
type ExtensionUpgradeNote struct {
	Kind   string    `json:"kind"` // upgraded | rolled_back | needs_permission | failed
	From   string    `json:"from"`
	To     string    `json:"to"`
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
}

// ExtensionUpgrade is a newer version of a market plugin (GET /api/v1/plugins/-/upgrades, ExtensionView.upgrade).
type ExtensionUpgrade struct {
	RenameFrom       string                     `json:"rename_from,omitempty"`
	RenameTo         string                     `json:"rename_to,omitempty"`
	ID               string                     `json:"id"`
	Name             string                     `json:"name"`
	Market           string                     `json:"market"`
	From             string                     `json:"from"`
	To               string                     `json:"to"`
	State            string                     `json:"state"`
	AddedPermissions []extension.PermissionLine `json:"added_permissions,omitempty"`
	Detail           string                     `json:"detail,omitempty"`
	// SkippedBy is "user" for a skipped version the user rolled back from (absent: it did not come up).
	SkippedBy string `json:"skipped_by,omitempty"`
	// MovedFrom is the market the plugin was installed from when that market no longer lists it and Market, the official
	// market, does (movedToOfficial): the version always waits for the owner's confirmation.
	MovedFrom string `json:"moved_from,omitempty"`
}

type extensionUpgrades struct {
	h   *Manager
	run sync.Mutex // one look at a time

	mu       sync.Mutex
	save     sync.Mutex // one write of the settings at a time, of the newest (change)
	loaded   bool
	settings extensionUpgradeSettings
	waiting  map[string]string // plugin → why it waits (the last look found it busy)
	failed   map[string]string // plugin → the version that failed to install
	inflight map[string]string // plugin → the version being installed by the hub
	fails    map[string]int    // market → reads failed in a row
	jitter   map[string]time.Duration
	// busy says why plugin id may not be upgraded now ("" when it may); tests replace it.
	busy func(id string) string
}

// extensionUpgrades is the hub's auto-upgrade (nil without plugins).
func (h *Manager) extensionUpgrades() *extensionUpgrades {
	if h.extensions == nil {
		return nil
	}
	u := &h.extensions.upgrades
	u.mu.Lock()
	if u.h == nil {
		u.h = h
		u.busy = h.extensionBusy
	}
	u.mu.Unlock()
	return u
}

// extensionBusy is why plugin id is in use: a call or a request in flight, sessions it reported through host.busy, or
// the assistant working (it may call the plugin's tools next).
func (h *Manager) extensionBusy(id string) string {
	if hp := h.extensions.get(id); hp != nil && hp.proc != nil && !hp.proc.Idle() {
		return i18n.T(h.userLang(), "hub-extension_autoupgrade.busy_extension")
	}
	working := func(s *proto.Session) bool {
		return s.Assistant && (s.State == proto.StateWorking || s.Status == proto.StatusWorking)
	}
	for _, m := range h.machinesNow() {
		if h.findSession(m, working) {
			return i18n.T(h.userLang(), "hub-extension_autoupgrade.busy_assistant")
		}
	}
	return ""
}

// extensionUpgradeLoop looks for newer versions until ctx ends. Each look also drops the previews past their time, so
// a package staged for one nobody installed leaves the disk on an idle hub too.
func (h *Manager) extensionUpgradeLoop(ctx context.Context) {
	u := h.extensionUpgrades()
	if u == nil {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(extensionUpgradeFirst):
	}
	t := time.NewTicker(extensionUpgradeEvery)
	defer t.Stop()
	for {
		h.extensions.reg.DropExpiredPreviews()
		u.check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// check reads the markets that are due and upgrades what may be.
func (u *extensionUpgrades) check(ctx context.Context) {
	if !u.run.TryLock() {
		return
	}
	defer u.run.Unlock()
	h := u.h
	if h.marketStore() == nil || !h.extensions.reg.HasStore() || h.marketsLoad(ctx) != nil {
		return
	}
	if err := u.load(ctx); err != nil {
		h.logf("plugin upgrades: loading settings: %v", err)
		return
	}
	u.readMarkets(ctx)
	u.upgrade(ctx)
}

// load reads the settings once.
func (u *extensionUpgrades) load(ctx context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.loaded {
		return nil
	}
	if u.h.store != nil {
		var s extensionUpgradeSettings
		if _, err := u.h.store.Setting(ctx, extensionUpgradesKey, &s); err != nil {
			return err // tried again at the next look
		}
		u.settings = s
	}
	u.loaded = true
	return nil
}

// change changes the settings and keeps them.
func (u *extensionUpgrades) change(ctx context.Context, f func(s *extensionUpgradeSettings)) error {
	if err := u.load(ctx); err != nil {
		return err
	}
	u.mu.Lock()
	f(&u.settings)
	u.mu.Unlock()
	if u.h.store == nil {
		return nil
	}
	// The copy is taken after the previous write, under the lock: it has every change so far, and its maps are not
	// the ones the next change writes to while it is encoded.
	u.save.Lock()
	defer u.save.Unlock()
	u.mu.Lock()
	s := u.settings.clone()
	u.mu.Unlock()
	return u.h.store.PutSetting(ctx, extensionUpgradesKey, s)
}

func (s extensionUpgradeSettings) clone() extensionUpgradeSettings {
	s.Off = slices.Clone(s.Off)
	s.Skipped, s.Notified, s.Last = maps.Clone(s.Skipped), maps.Clone(s.Notified), maps.Clone(s.Last)
	s.SkippedBy, s.Blocked = maps.Clone(s.SkippedBy), maps.Clone(s.Blocked)
	return s
}

func (s *extensionUpgradeSettings) note(id string, n ExtensionUpgradeNote) {
	if s.Last == nil {
		s.Last = map[string]ExtensionUpgradeNote{}
	}
	s.Last[id] = n
}

// forget drops what the hub remembers of plugin id's upgrades once it is uninstalled, so that installing the same id
// again starts afresh: no version skipped by an old rollback, the user told again of one asking for more, no old note
// on its page. Off stays: it is the user's own switch for that id. The settings are written only when they held some.
func (u *extensionUpgrades) forget(ctx context.Context, id string) {
	if u == nil {
		return
	}
	u.mu.Lock()
	delete(u.waiting, id)
	delete(u.failed, id)
	delete(u.inflight, id)
	u.mu.Unlock()
	if err := u.load(ctx); err != nil {
		u.h.logf("plugin %s: forgetting its upgrades: %v", id, err)
		return
	}
	u.mu.Lock()
	_, skipped := u.settings.Skipped[id]
	_, skippedBy := u.settings.SkippedBy[id]
	_, notified := u.settings.Notified[id]
	_, last := u.settings.Last[id]
	_, blocked := u.settings.Blocked[id]
	u.mu.Unlock()
	if !skipped && !skippedBy && !notified && !last && !blocked {
		return
	}
	if err := u.change(ctx, func(s *extensionUpgradeSettings) {
		delete(s.Skipped, id)
		delete(s.SkippedBy, id)
		delete(s.Notified, id)
		delete(s.Last, id)
		delete(s.Blocked, id)
	}); err != nil {
		u.h.logf("plugin %s: forgetting its upgrades: %v", id, err)
	}
}

// blockDetail localizes the stable block reason.
func blockDetail(l i18n.Lang, reason string) string {
	switch reason {
	case blockedRestoreFailed:
		return i18n.T(l, "hub-extension_autoupgrade.restore_failed")
	case blockedStartupUnknown:
		return i18n.T(l, "hub-extension_autoupgrade.startup_unknown")
	default:
		return i18n.T(l, "hub-extension_autoupgrade.rollback_failed")
	}
}

// blockSlot persists a hard stop on automatic attempts for key. It keeps the
// artifacts and diagnostic state in place; only an explicit owner action
// clears it (manual retry/rollback).
func (u *extensionUpgrades) blockSlot(ctx context.Context, key, reason, detail string) {
	_ = u.change(ctx, func(s *extensionUpgradeSettings) {
		if s.Blocked == nil {
			s.Blocked = map[string]string{}
		}
		s.Blocked[key] = reason
		n := ExtensionUpgradeNote{Kind: upgradeFailed, Detail: detail, At: time.Now()}
		s.note(key, n)
	})
}

// clearBlock drops a slot's hard stop once the owner explicitly retries or
// rolls the slot back by hand.
func (u *extensionUpgrades) clearBlock(ctx context.Context, key string) {
	if u == nil {
		return
	}
	_ = u.change(ctx, func(s *extensionUpgradeSettings) { delete(s.Blocked, key) })
}

// rolledBackByUser keeps version, which the user rolled back from by hand (the admin page, the extension API that
// personad extension rollback uses), from being installed again by auto-upgrade until the market has a newer one, as
// an automatic rollback does (watched); the new-version row says why (#1826). A note left of version (upgraded to it)
// goes: it is not installed any more. Nothing is pushed: the user did it.
func (u *extensionUpgrades) rolledBackByUser(ctx context.Context, id, version string) {
	if u == nil || version == "" {
		return
	}
	key := u.storageKey(id)
	if err := u.change(ctx, func(s *extensionUpgradeSettings) {
		if s.Skipped == nil {
			s.Skipped = map[string]string{}
		}
		if s.SkippedBy == nil {
			s.SkippedBy = map[string]string{}
		}
		s.Skipped[key], s.SkippedBy[key] = version, skippedByUser
		if n, ok := s.Last[key]; ok && n.To == version {
			delete(s.Last, key)
		}
	}); err != nil {
		u.h.logf("plugin %s: keeping %s from auto-upgrade after its rollback: %v", id, version, err)
	}
}

// readMarkets reads each market whose index is due: marketStale (and a jitter of its own) after the last read, or
// after a backoff when that one failed. A market is logged when it stops answering and when it answers again.
func (u *extensionUpgrades) readMarkets(ctx context.Context) {
	h := u.h
	now := time.Now()
	for _, v := range h.marketViews() {
		u.mu.Lock()
		if u.jitter == nil {
			u.jitter, u.fails = map[string]time.Duration{}, map[string]int{}
		}
		j, ok := u.jitter[v.ID]
		if !ok {
			j = rand.N(marketJitter)
			u.jitter[v.ID] = j
		}
		wait := marketStale + j
		if v.Error != "" {
			wait = min(marketBackoff<<min(max(u.fails[v.ID]-1, 0), 8), marketStale)
		}
		u.mu.Unlock()
		if v.FetchedAt != nil && now.Sub(*v.FetchedAt) < wait {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
		_, err := h.marketRead(rctx, v.ID)
		cancel()
		u.mu.Lock()
		n := u.fails[v.ID]
		if err != nil {
			u.fails[v.ID] = n + 1
		} else {
			delete(u.fails, v.ID)
			for id := range u.failed { // a fresh index: what failed may be tried again
				p := h.extensions.reg.Get(id)
				switch {
				case p == nil:
					delete(u.failed, id)
				case extension.FromMarket(p.Record.Origin) == v.ID:
					delete(u.failed, id)
				case p.Record.Source == extension.SourceBuiltin:
					// A SourceBuiltin row has no market origin; its first
					// handoff resolves to the official market. Clear the marker
					// when that market refreshes; eligibility is rechecked when
					// the candidate is built.
					if official, ok := h.builtinAutoHandoffMarket(); ok && official == v.ID {
						delete(u.failed, id)
					}
				}
			}
		}
		u.mu.Unlock()
		switch {
		case err != nil && n == 0:
			h.logf("plugin market %s: %v (trying again later)", v.ID, err)
		case err == nil && n > 0:
			h.logf("plugin market %s: answering again", v.ID)
		}
	}
}

// upgradesFrom is the market p upgrades itself from, "" for none: not installed from a market, or attached (it runs on
// its own, so the manager has no program of it to replace).
func upgradesFrom(p *extension.Extension) string {
	if p.Record.Source != extension.SourceInstalled || p.Record.Remote != nil {
		return ""
	}
	return extension.FromMarket(p.Record.Origin)
}

// candidate is p's newer version in its market, and where it stands (ok false: none, or p is not a market plugin).
func (u *extensionUpgrades) candidate(p *extension.Extension) (up ExtensionUpgrade, rec extension.MarketRecord, e *extension.MarketEntry, ok bool) {
	return u.candidateIn(p, u.h.userLang())
}

func (u *extensionUpgrades) candidateIn(p *extension.Extension, l i18n.Lang) (up ExtensionUpgrade, rec extension.MarketRecord, e *extension.MarketEntry, ok bool) {
	mid, fromBuiltin, ok := u.h.upgradeMarketFor(p)
	if !ok {
		return up, rec, nil, false
	}
	movedFrom := ""
	rec, e, err := u.h.marketEntry(mid, p.Record.ID)
	if err != nil {
		// Gone from its market because the official market carries it now: offered from there, for the owner to confirm.
		var moved bool
		if rec, e, moved = u.h.movedToOfficial(mid, p); !moved {
			return up, rec, nil, false
		}
		movedFrom, mid = mid, rec.ID
	}
	if p.Record.MarketKey != "" && !rec.HasTrustedSignature() {
		return up, rec, nil, false
	}
	m := e.Parsed
	version, engineProblem := m.Version, e.EngineProblem(u.h.build.Number)
	// The first SourceBuiltin -> official-market handoff does not order the
	// host's built-in version against the package SemVer: a same-or-lower
	// market release still replaces the compiled implementation. Version
	// ordering applies again only after the row is a market installation.
	newer := fromBuiltin
	if !fromBuiltin {
		newer = extension.NewerVersion(version, p.Record.Version)
	}
	if !newer {
		// The active release is already installed. A later release can still explain how to get an update.
		version, engineProblem = e.LatestIncompatible()
		if engineProblem == nil || (!fromBuiltin && !extension.NewerVersion(version, p.Record.Version)) {
			return up, rec, nil, false
		}
	}
	if m.ID != p.Record.ID {
		// A rename is never automatic. The origin check applies to an existing
		// market install; a SourceBuiltin first handoff has a builtin: origin.
		marketOriginOK := p.Record.Source == extension.SourceBuiltin || p.Record.Origin == "market:"+mid+"/"+p.Record.ID
		if e.Replaces != p.Record.ID || !marketOriginOK || u.h.extensions.reg.Get(m.ID) != nil {
			return up, rec, nil, false
		}
	}
	if fromBuiltin && !u.h.builtinAutoMarketUpgrade(rec, e) {
		// Same contribution/runtime/grant compatibility the explicit catalog
		// handoff requires; an incompatible offer is not an automatic candidate.
		return up, rec, nil, false
	}
	id := p.Record.StorageKey()
	up = ExtensionUpgrade{ID: p.Record.ID, Name: p.Manifest.Name, Market: mid, From: p.Record.Version, To: version, MovedFrom: movedFrom}
	if m.ID != p.Record.ID {
		up.RenameFrom, up.RenameTo = p.Record.ID, m.ID
	}
	if engineProblem != nil {
		up.State, up.Detail = upgradeIncompatible, i18n.Localize(engineProblem, l)
		return up, rec, nil, true
	}
	bundleConsent := false
	if len(m.Depends) > 0 || len(m.ExtensionPack) > 0 {
		choices, unresolved := u.h.chooseBundle(context.Background(), m, mid)
		bundleConsent = len(unresolved) > 0
		for child, choice := range choices {
			if child != id && !choice.installed {
				bundleConsent = true
			}
		}
	}
	saved := u.h.extensions.reg.SavedConfig(p) // kept by the upgrade: the address an added config: entry names (#8570)
	u.mu.Lock()
	defer u.mu.Unlock()
	s := u.settings
	switch {
	case e.PackageFor(extension.Platform()) == nil:
		up.State, up.Detail = upgradeIncompatible, i18n.T(l, "hub-extension_autoupgrade.no_package", i18n.Args{"platform": extension.Platform()})
	case u.h.cantRunHere(m) != nil:
		up.State, up.Detail = upgradeIncompatible, i18n.Localize(u.h.cantRunHere(m), l)
	case s.Blocked[id] != "":
		// A failed rollback commit or data restore left the slot unsafe:
		// never try another unattended version until the owner acts.
		up.State, up.Detail = upgradeFailed, blockDetail(l, s.Blocked[id])
	case s.Skipped[id] == m.Version:
		up.State, up.Detail = upgradeSkipped, i18n.T(l, "hub-extension_autoupgrade.skipped")
		if s.SkippedBy[id] == skippedByUser {
			up.SkippedBy, up.Detail = skippedByUser, i18n.T(l, "hub-extension_autoupgrade.skipped_by_user")
		}
	case !p.Record.Enabled: // before asking for consent: the user is not told of versions of one they switched off
		up.State, up.Detail = upgradeOff, i18n.T(l, "hub-extension_autoupgrade.paused_disabled")
	case up.RenameFrom != "" && s.autoOff(id):
		up.State = upgradeOff
	case up.RenameFrom != "":
		up.State, up.Detail = upgradeNeedsConsent, i18n.T(l, "extension-identity.confirmation", i18n.Args{"from": up.RenameFrom, "to": up.RenameTo})
	case up.MovedFrom != "" && s.autoOff(id):
		up.State, up.Detail = upgradeOff, i18n.T(l, "hub-extension_autoupgrade.moved_to_official")
	case up.MovedFrom != "":
		up.State, up.Detail = upgradeNeedsConsent, i18n.T(l, "hub-extension_autoupgrade.moved_to_official")
	case extension.AutoUpgradeNeedsConsent(p, m):
		up.State, up.AddedPermissions = upgradeNeedsConsent, extension.AddedWith(l, p.Full, m, saved)
	case bundleConsent:
		up.State, up.Detail = upgradeNeedsConsent, i18n.T(l, "hub-extension_autoupgrade.bundle_confirmation")
	case s.autoOff(id):
		up.State = upgradeOff
	case u.failed[id] == m.Version:
		up.State = upgradeFailed
		if n, ok := s.Last[id]; ok && n.Kind == upgradeFailed {
			up.Detail = n.Detail
		}
	case u.waiting[id] != "":
		up.State, up.Detail = upgradeWaitingIdle, u.waiting[id]
	default:
		up.State = upgradeAvailable
	}
	return up, rec, e, true
}

// upgrade installs every newer version that may go in now, and tells the user once of one that asks for more while
// automatic upgrades are on for it. With either switch off a version that asks for more is only shown on the plugin's
// page (#1828): no note, no broadcast, no push, as for any other new version; the user is told once both are on again.
func (u *extensionUpgrades) upgrade(ctx context.Context) {
	h := u.h
	for _, p := range h.extensions.reg.Snapshots() {
		id := p.Record.StorageKey()
		up, rec, e, ok := u.candidate(p)
		if !ok {
			u.mu.Lock()
			n, had := u.settings.Last[id]
			u.mu.Unlock()
			if had && (n.Kind == upgradeNeedsConsent || n.Kind == upgradeFailed) { // the user upgraded it
				_ = u.change(ctx, func(s *extensionUpgradeSettings) { delete(s.Last, id) })
			}
			continue
		}
		switch up.State {
		case upgradeNeedsConsent:
			u.mu.Lock()
			told := u.settings.Notified[id] == up.To
			quiet := u.settings.autoOff(id) // only shown on its page while a switch is off
			u.mu.Unlock()
			if !told && !quiet {
				n := ExtensionUpgradeNote{Kind: upgradeNeedsConsent, From: up.From, To: up.To, Detail: upgradeConsentText(h.userLang(), up), At: time.Now()}
				_ = u.change(ctx, func(s *extensionUpgradeSettings) {
					if s.Notified == nil {
						s.Notified = map[string]string{}
					}
					s.Notified[id] = up.To
					s.note(id, n)
				})
				u.tell(p.Record.ID, n, "consent", func(l i18n.Lang) i18n.Args {
					return i18n.Args{"name": up.Name, "version": up.To, "detail": upgradeConsentText(l, up)}
				})
			}
		case upgradeAvailable, upgradeWaitingIdle:
			why := u.busy(p.Record.ID)
			u.mu.Lock()
			if u.waiting == nil {
				u.waiting = map[string]string{}
			}
			if why != "" {
				u.waiting[id] = why
			} else {
				delete(u.waiting, id)
			}
			u.mu.Unlock()
			if why == "" {
				u.install(ctx, p, rec, e, up)
			}
		}
	}
}

// morePermissionsText says what a newer version asks for more, in l.
func upgradeConsentText(l i18n.Lang, up ExtensionUpgrade) string {
	if up.RenameFrom != "" {
		return i18n.T(l, "extension-identity.confirmation", i18n.Args{"from": up.RenameFrom, "to": up.RenameTo})
	}
	if up.MovedFrom != "" {
		return i18n.T(l, "hub-extension_autoupgrade.moved_to_official")
	}
	if up.Detail != "" {
		return i18n.T(l, "hub-extension_autoupgrade.bundle_confirmation")
	}
	return morePermissionsText(l, up.AddedPermissions)
}

func morePermissionsText(l i18n.Lang, added []extension.PermissionLine) string {
	const ns = "hub-extension_autoupgrade."
	if len(added) == 0 {
		return i18n.T(l, ns+"permissions_changed")
	}
	n := len(added)
	text := i18n.T(l, ns+"more_permissions", i18n.Args{"count": n})
	if n <= 5 { // a small number reads as a word (the Chinese for "one more permission")
		text = i18n.T(l, ns+"more_permissions_few", i18n.Args{"count": n, "word": i18n.T(l, ns+"number_"+strconv.Itoa(n))})
	}
	for i, p := range added {
		if i > 0 {
			text += i18n.T(l, ns+"list_separator")
		}
		if p.Detail != "" {
			text += i18n.T(l, ns+"permission_detail", i18n.Args{"title": p.Title, "detail": p.Detail})
		} else {
			text += p.Title
		}
	}
	return text
}

// install upgrades p to up.To from its market (watchUpgrade then says whether it came up: watched).
func (u *extensionUpgrades) install(ctx context.Context, p *extension.Extension, rec extension.MarketRecord, e *extension.MarketEntry, up ExtensionUpgrade) {
	if e.Parsed.ID != p.Record.ID || up.RenameFrom != "" || up.MovedFrom != "" {
		return
	} // Identity changes and moves to another market never install automatically.
	h, reg, id := u.h, u.h.extensions.reg, p.Record.ID
	key := p.Record.StorageKey()
	op := h.startOp(opUpgrade, id, extensionUpgradeActor, h.contextLang(ctx), true) // the apps see it go (#3277)
	mk, err := h.market(rec)
	var pv *extension.Preview
	if err == nil {
		pv, err = reg.PreviewMarket(extension.WithProgress(ctx, h.progress(op)), mk, rec.ID, e, id)
	}
	if err == nil && (pv.RenameFrom != "" || pv.MorePermissions || len(pv.AddedPermissions) > 0 || extension.AutoUpgradeNeedsConsent(p, pv.Manifest)) {
		reg.Discard(pv.ID) // the index said the same as the package, so this does not happen
		err = i18n.Err("hub-extension_autoupgrade.package_more_permissions")
	}
	backedUp := false
	if err == nil { // its data is kept first (extension_upgrade_backup.go)
		h.extensions.packageMu.Lock()
		defer h.extensions.packageMu.Unlock()
		if err = h.extensions.backupBeforeUpgrade(ctx, p, pv.Manifest, up.To); err != nil {
			reg.Discard(pv.ID)
		} else {
			backedUp = true
		}
	}
	if err == nil {
		u.mu.Lock()
		if u.inflight == nil {
			u.inflight = map[string]string{}
		}
		u.inflight[key] = up.To
		u.mu.Unlock()
		h.opPreviewed(op, pv, nil)
		h.installing(op, pv, pv.Digest)
		h.opStep(op, extension.StepConsent, extension.StepSkipped) // nothing more than was granted: nobody is asked
		var np *extension.Extension
		// The digest binds the commit to the exact verified preview; the
		// registry rechecks identity, enablement and grants under the lock.
		plan := reg.UpgradePlan
		if p.Record.Source == extension.SourceBuiltin {
			plan = reg.AutoUpgradePlan
		}
		if np, err = plan(ctx, id, pv.ID, pv.Digest, nil, extensionUpgradeActor); err != nil {
			// A refused plan keeps its preview for a retry, but nobody retries this one: the next try waits for a
			// fresh index and previews again, so its staged package is dropped now instead of waiting to expire.
			reg.Discard(pv.ID)
			u.mu.Lock()
			delete(u.inflight, key)
			u.mu.Unlock()
			if backedUp {
				h.extensions.restartAfterUpgradeFailed(id) // the old version, stopped for its backup
			}
		} else {
			go h.settle(context.WithoutCancel(ctx), op, np, true)
		}
	}
	if err == nil {
		h.logf("plugin %s: upgraded itself from %s to %s", id, up.From, up.To)
		return
	}
	h.opFail(op, err)
	h.logf("plugin %s: upgrading to %s: %v", id, up.To, err)
	u.mu.Lock()
	if u.failed == nil {
		u.failed = map[string]string{}
	}
	u.failed[key] = up.To
	u.mu.Unlock()
	n := ExtensionUpgradeNote{Kind: upgradeFailed, From: up.From, To: up.To, Detail: err.Error(), At: time.Now()}
	_ = u.change(ctx, func(s *extensionUpgradeSettings) { s.note(key, n) })
	h.broadcastExtension("upgrade", id, map[string]any{"note": n})
}

// watched is how an upgrade of plugin id from one version to another ended.
// The verdict keeps a failed rollback commit or data restore from being
// recorded as a successful upgrade and pauses automatic attempts on the slot.
func (u *extensionUpgrades) watched(ctx context.Context, id, from, to string, verdict int, why string) {
	if u == nil {
		return
	}
	key := u.storageKey(id)
	u.mu.Lock()
	auto := u.inflight[key] == to
	if auto {
		delete(u.inflight, key)
	}
	u.mu.Unlock()
	cur := u.h.extensions.reg.Get(id)
	name := id
	if cur != nil {
		name = cur.Manifest.Name
	}
	switch verdict {
	case watchRolledBack:
		n := ExtensionUpgradeNote{Kind: "rolled_back", From: from, To: to, Detail: why, At: time.Now()}
		_ = u.change(ctx, func(s *extensionUpgradeSettings) {
			if s.Skipped == nil {
				s.Skipped = map[string]string{}
			}
			s.Skipped[key] = to
			delete(s.SkippedBy, key) // this one did not come up
			delete(s.Blocked, key)   // a clean rollback leaves the slot eligible for a newer release
			s.note(key, n)
		})
		u.tell(id, n, "rolled_back", func(i18n.Lang) i18n.Args { return i18n.Args{"name": name, "version": to, "from": from} })
		return
	case watchRestoreFailed:
		// The package rollback committed but the snapshot restore failed: the
		// old program runs on the new version's data. Preserve artifacts and
		// block further automatic attempts until the owner repairs the slot.
		n := ExtensionUpgradeNote{Kind: upgradeFailed, From: from, To: to, Detail: why, At: time.Now()}
		u.blockSlot(ctx, key, blockedRestoreFailed, why)
		_ = u.change(ctx, func(s *extensionUpgradeSettings) { s.note(key, n) })
		u.tell(id, n, "rolled_back", func(i18n.Lang) i18n.Args { return i18n.Args{"name": name, "version": to, "from": from} })
		return
	case watchRollbackFailed:
		// The rollback commit failed: the row may still be the new version.
		// Do not claim success; preserve diagnostics and stop auto attempts.
		n := ExtensionUpgradeNote{Kind: upgradeFailed, From: from, To: to, Detail: why, At: time.Now()}
		u.blockSlot(ctx, key, blockedRollbackFailed, why)
		_ = u.change(ctx, func(s *extensionUpgradeSettings) { s.note(key, n) })
		u.tell(id, n, "rolled_back", func(i18n.Lang) i18n.Args { return i18n.Args{"name": name, "version": to, "from": from} })
		return
	case watchUncertain:
		// The new version never confirmed and no rollback happened. Record the
		// honest failure and retry after a fresh market read; do not mark the
		// version skipped (it may be a lazy process nobody held).
		n := ExtensionUpgradeNote{Kind: upgradeFailed, From: from, To: to, Detail: why, At: time.Now()}
		u.mu.Lock()
		if u.failed == nil {
			u.failed = map[string]string{}
		}
		u.failed[key] = to
		u.mu.Unlock()
		_ = u.change(ctx, func(s *extensionUpgradeSettings) { s.note(key, n) })
		return
	case watchSuperseded:
		return
	}
	if cur == nil || cur.Record.Version != to {
		return // superseded by a newer upgrade, manual rollback, or uninstall
	}
	if !auto {
		// A manual owner retry that the watch confirmed also resumes the slot:
		// an earlier rollback/restore failure's Blocked marker must not survive
		// a successful retry and keep suppressing later automatic upgrades.
		_ = u.change(ctx, func(s *extensionUpgradeSettings) {
			delete(s.Last, key)
			delete(s.Blocked, key)
		})
		return
	}
	n := ExtensionUpgradeNote{Kind: "upgraded", From: from, To: to, At: time.Now()}
	_ = u.change(ctx, func(s *extensionUpgradeSettings) {
		s.note(key, n)
		delete(s.Blocked, key) // a confirmed upgrade clears an earlier slot block
	})
	u.tell(id, n, "upgraded", func(i18n.Lang) i18n.Args { return i18n.Args{"name": name, "version": to} })
}

// tell tells the apps (the plugin's page) and sends a quiet push, like the hub's own update. The push's title and
// body are hub-extension_autoupgrade.<what>_title / _body, each device's in its language.
func (u *extensionUpgrades) tell(id string, n ExtensionUpgradeNote, what string, args func(i18n.Lang) i18n.Args) {
	u.h.broadcastExtension("upgrade", id, map[string]any{"note": n})
	u.h.pushLocalized(func(l i18n.Lang) map[string]any {
		a := args(l)
		return map[string]any{
			"aps": map[string]any{"alert": map[string]any{
				"title": i18n.T(l, "hub-extension_autoupgrade."+what+"_title", a),
				"body":  i18n.T(l, "hub-extension_autoupgrade."+what+"_body", a),
			}, "thread-id": "plugin_upgrade", "interruption-level": "passive"},
			"plugin_upgrade":    map[string]any{"plugin": id, "kind": n.Kind, "version": n.To},
			"extension_upgrade": map[string]any{"extension": id, "kind": n.Kind, "version": n.To},
		}
	}, "plugin_upgrade."+id)
}

func (u *extensionUpgrades) storageKey(id string) string {
	if p := u.h.extensions.reg.Get(id); p != nil {
		return p.Record.StorageKey()
	}
	return id
}

// isInflight reports whether the hub's automatic loop installed version v of
// key and has not yet recorded its watch verdict.
func (u *extensionUpgrades) isInflight(key, v string) bool {
	if u == nil {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.inflight[key] == v
}

// isInflight reports whether the hub's automatic loop installed version v of
func (u *extensionUpgrades) auto(id string) (global, own bool) {
	id = u.storageKey(id)
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.settings.Auto == nil || *u.settings.Auto, !slices.Contains(u.settings.Off, id)
}

// decorate adds to a market plugin's view its switch (and why it is paused), its newer version and what happened last.
func (u *extensionUpgrades) decorate(ctx context.Context, v *ExtensionView, p *extension.Extension) {
	if u == nil {
		return
	}
	mid, _, ok := u.h.upgradeMarketFor(p)
	if !ok {
		return
	}
	v.Market = mid
	if !p.Record.Enabled {
		v.AutoUpgradePaused = autoUpgradePausedDisabled
	}
	// Load registration state before treating a missing entry as removal. An unreadable catalog is still registered.
	if u.h.marketsLoad(ctx) == nil {
		ms := u.h.marketsState()
		ms.mu.Lock()
		if ms.byID[mid] == nil {
			v.AutoUpgradePaused = autoUpgradePausedMarketRemoved
		}
		ms.mu.Unlock()
	}
	if u.load(ctx) != nil {
		return
	}
	_, own := u.auto(p.Record.ID)
	v.AutoUpgrade = &own
	if up, _, _, ok := u.candidateIn(p, u.h.contextLang(ctx)); ok {
		v.Upgrade = &up
	}
	u.mu.Lock()
	if n, ok := u.settings.Last[p.Record.StorageKey()]; ok {
		v.UpgradeNote = &n
	}
	u.mu.Unlock()
}

// upgradesView is GET /api/v1/plugins/-/upgrades.
type upgradesView struct {
	Auto     bool                            `json:"auto"`
	Upgrades []ExtensionUpgrade              `json:"upgrades"`
	Off      []string                        `json:"off"`
	Last     map[string]ExtensionUpgradeNote `json:"last"`
}

func (u *extensionUpgrades) view(ctx context.Context) (upgradesView, error) {
	if err := u.load(ctx); err != nil {
		return upgradesView{}, err
	}
	v := upgradesView{Upgrades: []ExtensionUpgrade{}}
	for _, p := range u.h.extensions.reg.List() {
		if up, _, _, ok := u.candidateIn(p, u.h.contextLang(ctx)); ok {
			v.Upgrades = append(v.Upgrades, up)
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	v.Auto = u.settings.Auto == nil || *u.settings.Auto
	v.Off = []string{}
	for _, id := range u.settings.Off {
		v.Off = append(v.Off, u.h.extensions.reg.CanonicalID(id))
	}
	v.Last = map[string]ExtensionUpgradeNote{}
	for id, n := range u.settings.Last {
		v.Last[u.h.extensions.reg.CanonicalID(id)] = n
	}
	return v, nil
}

// upgradeRoutes are the auto-upgrade's switches and list (a device with full rights).
func (h *Manager) upgradeRoutes(api *http.ServeMux) {
	gate := func(f http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if principalOf(r.Context()).Role != roleFull {
				writeErr(w, http.StatusForbidden, errors.New("this device can only read and answer"))
				return
			}
			if h.extensionUpgrades() == nil {
				writeErrCode(w, http.StatusServiceUnavailable, "no_plugins", errors.New("plugins are not set up"))
				return
			}
			f(w, r)
		}
	}
	api.HandleFunc("GET /api/v1/extensions/-/upgrades", gate(func(w http.ResponseWriter, r *http.Request) {
		v, err := h.extensionUpgrades().view(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, v)
	}))
	api.HandleFunc("PUT /api/v1/extensions/-/upgrades", gate(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Auto *bool `json:"auto"`
		}
		if !readExtensionJSON(w, r, &in) {
			return
		}
		if in.Auto == nil {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("auto is missing"))
			return
		}
		u := h.extensionUpgrades()
		if err := u.change(r.Context(), func(s *extensionUpgradeSettings) { s.Auto = in.Auto }); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		v, err := u.view(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, v)
	}))
	api.HandleFunc("PUT /api/v1/extensions/{id}/-/auto-upgrade", gate(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Auto *bool `json:"auto"`
		}
		if !readExtensionJSON(w, r, &in) {
			return
		}
		if in.Auto == nil {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("auto is missing"))
			return
		}
		id := r.PathValue("id")
		p := h.extensions.reg.Snapshot(id)
		if p == nil {
			writeErrCode(w, http.StatusNotFound, "not_found", errors.New("no such plugin"))
			return
		}
		if _, _, ok := h.upgradeMarketFor(p); !ok {
			writeErrCode(w, http.StatusBadRequest, "not_from_market", i18n.Err("hub-extension_autoupgrade.not_from_market"))
			return
		}
		u := h.extensionUpgrades()
		key := p.Record.StorageKey()
		if err := u.change(r.Context(), func(s *extensionUpgradeSettings) {
			s.Off = slices.DeleteFunc(s.Off, func(x string) bool { return x == key })
			if !*in.Auto {
				s.Off = append(s.Off, key)
			}
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		d, ok := h.extensions.detailSnapshot(r.Context(), p.Record.ID)
		if !ok {
			writeErrCode(w, http.StatusNotFound, "not_found", errors.New("no such plugin"))
			return
		}
		writeJSON(w, detailOut(r, d))
	}))
}
