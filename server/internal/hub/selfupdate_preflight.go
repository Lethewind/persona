package hub

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// Candidate preflight, client inventory and requester projection moved to hub/updateprogram/preflight.go. The root
// keeps the updater-locked state bookkeeping (the confirmation token and the immutable status snapshot) and binds
// the package's port to *Hub/*updater fields.

var (
	errUpgradePreflight       = updateprogram.ErrUpgradePreflight
	updatePreflightLimit      = updateprogram.PreflightLimit
	migrationContractFindings = updateprogram.MigrationContractFindings
)

type (
	preflightResult    = updateprogram.PreflightResult
	clientImpact       = updateprogram.ClientImpact
	clientConfirmation = clientConfirmationState
	upgradeRequester   = updateprogram.Requester
)

// clientConfirmationState is the root-owned confirmation token book. It mirrors the package's impact set alias.
type clientConfirmationState struct {
	impact  map[clientImpact]struct{}
	token   string
	expires time.Time
}

func samePreflightCandidate(a, b *update.Published) bool {
	return updateprogram.SameCandidate(a, b)
}

// newPreflightResult builds a check-only result for the root white-box/E2E tests that drive setPreflightLocked.
func newPreflightResult(checks []proto.HubUpgradeCheck) preflightResult {
	return updateprogram.NewPreflightResult(checks)
}

func upgradeRequestedBy(ctx context.Context) upgradeRequester {
	c := requestClientOf(ctx)
	version, build, _ := strings.Cut(c.Version, "+")
	if c.Build > 0 {
		build = strconv.Itoa(c.Build)
	}
	return updateprogram.NewRequester(principalOf(ctx).ID, assistantwire.ClientApp{
		Platform: clientAppPlatform(c.Platform), Version: versionToken(version), Build: versionToken(build),
		ClientProtocol: c.ClientProtocol, MinHubProtocol: c.MinHubProtocol,
	})
}

func (u *updater) candidateRiskLocked(r *update.Published) proto.HubUpgradeRisk {
	if r != nil && r == u.upgradeFor && u.upgradeStatus != nil {
		return u.upgradeStatus.Risk
	}
	return ""
}

func (u *updater) candidateBlockedLocked(r *update.Published) bool {
	return u.candidateRiskLocked(r) != ""
}

func (u *updater) confirmationTokenLocked() string {
	confirmation := u.clientConfirmation
	if confirmation == nil || u.updateActiveLocked() || u.candidateRiskLocked(u.release) != proto.HubUpgradeRiskClientCompatWarning {
		return ""
	}
	if confirmation.token == "" || !time.Now().Before(confirmation.expires) {
		confirmation.token = randomHex(16)
		confirmation.expires = time.Now().Add(15 * time.Minute)
	}
	return confirmation.token
}

func (u *updater) setPreflightLocked(r *update.Published, result preflightResult) proto.HubUpgradeRisk {
	old := u.upgradeStatus
	if old != nil && old.Attempt != nil {
		return proto.HubUpgradeRiskHardBlock
	}
	var id proto.HubUpgradeCandidateID
	same := samePreflightCandidate(u.upgradeFor, r)
	if len(result.Checks()) != 0 || len(result.Clients()) != 0 {
		if old != nil && same {
			id = old.CandidateID
		}
		if id == "" {
			id = proto.HubUpgradeCandidateID(installupgrade.NewCandidateID().String())
		}
	} else if old == nil || old.CandidateID == "" {
		return ""
	} else {
		r = nil
	}
	u.upgradeFor, u.upgradeProblem, u.upgradeBridge = r, result.Problem(), result.Bridge()
	u.setUpgradeStatusLocked(id, result.Checks(), nil)
	if u.upgradeStatus.Risk == proto.HubUpgradeRiskClientCompatWarning &&
		(!same || u.clientConfirmation == nil || !maps.Equal(u.clientConfirmation.impact, result.Impact())) {
		u.clientConfirmation = &clientConfirmationState{impact: result.Impact()}
	}
	u.upgradeStatus.AffectedClients = slices.Clone(result.Clients())
	for _, app := range result.Clients() {
		if app.PreviouslyIncompatible {
			u.upgradeStatus.PreviouslyIncompatibleCount++
		} else {
			u.upgradeStatus.NewlyIncompatibleCount++
		}
	}
	return u.upgradeStatus.Risk
}

func (u *updater) carryPreflightLocked(r *update.Published) {
	if u.upgradeFor == nil {
		return
	}
	if samePreflightCandidate(u.upgradeFor, r) {
		u.upgradeFor = r
	} else {
		u.setPreflightLocked(r, preflightResult{})
	}
}

func (u *updater) candidatePreflight(ctx context.Context, r *update.Published, bin string) (result preflightResult) {
	// Fast no-work path for an undeclared release with no live Hub pool or declared floors: the package performs
	// no work and the root must not build the dependency port (the zero-updater allocation test holds this to zero).
	m := r.Manifest
	if u.h == nil && len(m.HubPreflight) == 0 && m.MinAppBuild <= 0 && m.MinClientProtocol <= 0 {
		return preflightResult{}
	}
	deps := updateprogram.PreflightDeps{
		Now:           time.Now,
		Target:        u.target,
		Self:          u.self,
		Client:        u.client,
		SetCheckStage: u.setCheckStage,
		Topology:      u.breakingTopology,
		Requesters:    u.preflightRequesters,
		UpdateActive:  u.updateActiveLocked,
	}
	if u.h != nil {
		deps.Logf = u.h.logf
		deps.Config = databaseConfig(u.h.cfg)
		deps.ActiveHub = activeHubPool(u.h)
		deps.Inventory = u.h
		deps.InstallSource = func(m *update.Manifest) (string, error) {
			source, err := u.installSource(m)
			return source.url, err
		}
	}
	return updateprogram.CandidatePreflight(ctx, r, bin, deps)
}

func activeHubPool(h *Hub) *db.DB {
	if h == nil {
		return nil
	}
	activeHub, _ := h.store.(*db.DB)
	return activeHub
}

func (u *updater) preflightRequesters(ctx context.Context) []upgradeRequester {
	requests := []upgradeRequester{upgradeRequestedBy(ctx)}
	u.mu.Lock()
	job, _ := ctx.Value(updateCheckKey{}).(*updateCheckRun)
	if job != nil {
		requests = slices.Clone(job.requesters)
	}
	if u.nowBy != (upgradeRequester{}) && !slices.Contains(requests, u.nowBy) {
		requests = append(requests, u.nowBy)
	}
	u.mu.Unlock()
	return requests
}

func (h *Hub) upgradeDeviceNames(ctx context.Context, now time.Time) (map[string]string, error) {
	if h.store == nil {
		return nil, nil
	}
	tokens, err := h.store.DeviceTokens(ctx)
	if err != nil {
		return nil, err
	}
	devices := make([]updateprogram.DeviceToken, 0, len(tokens))
	for _, token := range tokens {
		devices = append(devices, updateprogram.DeviceToken{ID: token.ID, Name: token.Name, RevokedAt: token.RevokedAt, ExpiresAt: token.ExpiresAt})
	}
	return updateprogram.UpgradeDeviceNames(ctx, devices, now), nil
}

// Snapshot implements updateprogram.ClientInventory.
func (h *Hub) Snapshot(ctx context.Context, now time.Time) (map[string]assistantwire.ClientApp, bool) {
	return h.clientAppSnapshot(ctx, now)
}

// DeviceNames implements updateprogram.ClientInventory.
func (h *Hub) DeviceNames(ctx context.Context, now time.Time) (map[string]string, error) {
	return h.upgradeDeviceNames(ctx, now)
}

// IsRevoked implements updateprogram.ClientInventory.
func (h *Hub) IsRevoked(id string) bool { return h.isDeviceRevoked(id) }

// LiveClients implements updateprogram.ClientInventory.
func (h *Hub) LiveClients() []updateprogram.LiveClient {
	h.mu.Lock()
	out := make([]updateprogram.LiveClient, 0, len(h.clients))
	for c := range h.clients {
		if c.role == roleFull || c.role == roleAnswer {
			c.mu.Lock()
			meta := c.meta
			c.mu.Unlock()
			app, _ := clientAppOf(meta)
			out = append(out, updateprogram.LiveClient{
				ID: c.device, Role: c.role, Platform: meta.Platform,
				Protocol: max(0, meta.ClientProtocol), MinHubProtocol: max(0, meta.MinHubProtocol), App: app,
			})
		}
	}
	h.mu.Unlock()
	return out
}

func (u *updater) visitUpgradeClients(ctx context.Context, apps map[string]assistantwire.ClientApp, add func(string, assistantwire.ClientApp, bool, bool)) {
	updateprogram.VisitUpgradeClients(ctx, updateprogram.PreflightDeps{Inventory: u.h, Requesters: u.preflightRequesters}, apps, add)
}
