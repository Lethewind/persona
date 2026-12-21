package updateprogram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// ErrUpgradePreflight is the localized blocked-preflight error.
var ErrUpgradePreflight = i18n.Err("hub-selfupdate.upgrade_checks_blocked")

// PreflightLimit bounds the candidate preflight read of live databases and clients.
const PreflightLimit = 30 * time.Second

// HubMigrationContractCheck inspects embedded SQL migrations for destructive contract DDL (overridable in tests).
var HubMigrationContractCheck = db.CheckEmbeddedMigrations

// MigrationContractFindings maps a contract check to findings.
var MigrationContractFindings = installupgrade.MigrationContractFindings

// ClientImpact is one client whose compatibility the candidate would change. Its fields are unexported; the root
// confirmation book compares whole values through the exported ImpactSet alias.
type ClientImpact = clientImpact

type clientImpact struct {
	id, platform, version, build string
	protocol, minimumHub         int
}

// ImpactSet is the set of affected client identities.
type ImpactSet = map[ClientImpact]struct{}

// PreflightResult is the outcome of a candidate preflight. It is an alias to an unexported shape so the application
// package adds no exported-field record; constructors and getters cross the package boundary.
type PreflightResult = preflightResult

type preflightResult struct {
	checks  []proto.HubUpgradeCheck
	clients []proto.HubUpgradeClient
	impact  ImpactSet
	problem string
	bridge  *string
	plan    installupgrade.CutoverPlan
}

// NewPreflightResult builds a result carrying the given checks (used by the root test seams).
func NewPreflightResult(checks []proto.HubUpgradeCheck) PreflightResult {
	return PreflightResult{checks: checks}
}

// Checks returns the upgrade checks.
func (r PreflightResult) Checks() []proto.HubUpgradeCheck { return r.checks }

// Clients returns the affected clients.
func (r PreflightResult) Clients() []proto.HubUpgradeClient { return r.clients }

// Impact returns the affected-client identity set.
func (r PreflightResult) Impact() ImpactSet { return r.impact }

// Problem returns the declared-check problem key, "" when none.
func (r PreflightResult) Problem() string { return r.problem }

// Bridge returns the bridge recommendation, nil when none.
func (r PreflightResult) Bridge() *string { return r.bridge }

// Plan returns the selected cutover plan.
func (r PreflightResult) Plan() installupgrade.CutoverPlan { return r.plan }

// WithPlan returns a copy with the cutover plan.
func (r PreflightResult) WithPlan(plan installupgrade.CutoverPlan) PreflightResult {
	r.plan = plan
	return r
}

// Requester is the client request that initiated an update check.
type Requester = upgradeRequester

type upgradeRequester struct {
	id  string
	app assistantwire.ClientApp
}

// NewRequester builds a requester from its identity and client app.
func NewRequester(id string, app assistantwire.ClientApp) Requester {
	return Requester{id: id, app: app}
}

// SameCandidate reports whether a checksum refresh may replace the selected candidate pointer without changing the
// operator's selection.
func SameCandidate(a, b *update.Published) bool {
	if a == nil || b == nil || a.Source != b.Source || (a.Development == nil) != (b.Development == nil) ||
		a.Development != nil && a.Development.BackupID != b.Development.BackupID {
		return false
	}
	am, bm := a.Manifest, b.Manifest
	equalFiles := func(left, right map[string]update.File) bool { return maps.Equal(left, right) }
	return am.Build == bm.Build && am.Commit == bm.Commit && am.Version == bm.Version &&
		am.MinAppBuild == bm.MinAppBuild && am.MinClientProtocol == bm.MinClientProtocol && am.Protocol == bm.Protocol &&
		bytes.Equal(am.HubPreflight, bm.HubPreflight) && maps.Equal(am.Files, bm.Files) &&
		maps.EqualFunc(am.Programs, bm.Programs, equalFiles) && maps.EqualFunc(am.Nodes, bm.Nodes, equalFiles)
}

// SameClientBuild reports whether two client apps identify the same version/build.
func SameClientBuild(a, b assistantwire.ClientApp) bool {
	return a.Platform == b.Platform && a.Version != "" && a.Version == b.Version && a.Build != "" && a.Build == b.Build
}

// preflightDeps are the Hub/updater-bound inputs CandidatePreflight reads.
type preflightDeps struct {
	Logf          func(string, ...any)
	Now           func() time.Time
	Config        *DatabaseConfig
	ActiveHub     *db.DB
	Target        func() (string, error)
	Self          func() (string, error)
	Client        *httpClient
	InstallSource func(*update.Manifest) (sourceURL string, err error)
	SetCheckStage func(context.Context, Stage, string)
	Topology      func(context.Context, installupgrade.CutoverPlan, bool) string
	Inventory     ClientInventory
	Requesters    func(context.Context) []Requester
	UpdateActive  func() bool
}

// httpClient is the narrow HTTP client surface StageCandidate needs.
type httpClient = http.Client

// ClientInventory is the live client/device vocabulary the client-compatibility check reads.
type ClientInventory interface {
	Snapshot(context.Context, time.Time) (map[string]assistantwire.ClientApp, bool)
	DeviceNames(context.Context, time.Time) (map[string]string, error)
	IsRevoked(string) bool
	LiveClients() []LiveClient
}

// liveClient is one connected Hub client's compatibility identity.
type liveClient struct {
	ID             string
	Role           string
	Platform       string
	Protocol       int
	MinHubProtocol int
	App            assistantwire.ClientApp
}

// CandidatePreflight checks the active database generations independently of the install journal. A release check
// can temporarily stage the verified Hub program. Development preview has no pinned program to test yet.
func CandidatePreflight(ctx context.Context, r *update.Published, bin string, d preflightDeps) (result PreflightResult) {
	m := r.Manifest
	now := d.Now
	if now == nil {
		now = time.Now
	}
	started := now()
	var failed error
	logf := d.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	defer func() {
		blocked := installupgrade.DecideHubUpgrade(result.checks, nil) == proto.HubUpgradeRiskHardBlock
		if !started.IsZero() && (failed != nil || result.problem != "" || result.bridge != nil || blocked) {
			LogStage(logf, m.Version, Preflight(), started, failed)
		}
	}()
	unavailable := func(err error) PreflightResult {
		failed = err
		if !started.IsZero() {
			logf("update: candidate %q preflight input or command failed: %v", m.Version, err)
		}
		return PreflightResult{problem: "upgrade_check_unavailable", clients: result.clients, checks: []proto.HubUpgradeCheck{{
			Category: proto.HubUpgradeCategoryConfig, Severity: proto.HubUpgradeSeverityBlocking,
			Code: proto.HubUpgradeCodeCheckRequired, NextStep: proto.HubUpgradeNextStepReviewUpdate,
		}}}
	}
	topology := func(reason string) PreflightResult {
		return PreflightResult{checks: []proto.HubUpgradeCheck{TopologyFinding(reason)}, problem: reason, plan: result.plan}
	}
	activeHub := d.ActiveHub
	if activeHub == nil && len(m.HubPreflight) == 0 && m.MinAppBuild <= 0 && m.MinClientProtocol <= 0 {
		return result
	}
	policy, err := installupgrade.ParseHubPolicy(m.HubPreflight)
	if err != nil {
		return unavailable(err)
	}
	candidateCommand := policy.Declared()
	policy = policy.WithClientFloors(m.MinAppBuild, m.MinClientProtocol)
	if candidateCommand && bin == "" {
		dir, err := os.MkdirTemp("", "persona-hub-preflight-")
		if err != nil {
			return unavailable(err)
		}
		defer os.RemoveAll(dir)
		started = time.Time{}
		bin, err = stageHubPreflight(ctx, r, dir, d)
		if err != nil {
			return unavailable(err)
		}
	}
	if d.SetCheckStage != nil {
		d.SetCheckStage(ctx, Preflight(), m.Version)
	}
	started = now()
	// Read the live state after staging so a slow download neither consumes
	// the preflight deadline nor ages the compatibility snapshot.
	ctx, cancel := context.WithTimeout(ctx, PreflightLimit)
	defer func() {
		if err := ctx.Err(); err != nil {
			failed = err
		}
		cancel()
	}()
	snapshot := policy.NewSnapshot(m.Build, m.Protocol)
	hubFrom, managerFrom := policy.MigrationGenerations()
	if activeHub == nil && (hubFrom != 0 || managerFrom != 0) {
		if d.Config == nil {
			return topology("upgrade_database")
		}
		activeHub, err = db.Attach(ctx, d.Config.DatabaseURL, db.HubSet)
		if err != nil {
			return topology("upgrade_database")
		}
		defer activeHub.Close()
	}
	// A floor-only web-dev resolve preview has no built feed or declaration yet: database/contract
	// verdicts wait for the compiled binary's export; this preview evaluates clients only.
	if activeHub != nil && !update.DevelopmentResolveFloorPreview(r) {
		databases, err := InspectHubDatabases(ctx, d.Config, activeHub, policy)
		if err != nil {
			logf("update: cannot select active databases: %v", err)
			return topology("upgrade_database")
		}
		result.plan = databases.plan
		if reason := d.Topology(ctx, result.plan, databases.split); reason != "" {
			return topology(reason)
		}
		for _, active := range databases.StartupTracks() {
			if err := snapshot.RecordStartup(active.Track(), active.Generation(), active.Ledger()); err != nil {
				return topology("upgrade_database")
			}
		}
		// Undeclared releases retain the baseline contract. A candidate declaring preflight must attest
		// to its write windows even on a generation-one installation.
		if !policy.Declared() {
			if checks := snapshot.BaselineDatabaseWriteChecks(); len(checks) != 0 {
				return PreflightResult{checks: checks, problem: "upgrade_database", plan: result.plan}
			}
			contractChecks, err := MigrationContractFindings(HubMigrationContractCheck)
			if err != nil {
				return unavailable(err)
			}
			if len(contractChecks) != 0 {
				return PreflightResult{checks: contractChecks, problem: "upgrade_database", plan: result.plan}
			}
		}
	}
	if policy.Empty() && !candidateCommand {
		return result
	}
	if policy.ReadsClients() {
		result.impact = make(ImpactSet)
		result.clients, err = CollectUpgradeClients(ctx, &snapshot, policy, m.Protocol, result.impact, d)
		if err != nil {
			return unavailable(err)
		}
	}
	if policy.ReadsHubConfig() {
		raw, err := os.ReadFile(filepath.Join(d.Config.Dir, "hub.json"))
		if err != nil || !json.Valid(raw) {
			return unavailable(errors.New("cannot read Hub configuration for the declared check"))
		}
		policy.ReadHubConfig(&snapshot, raw)
	}
	if policy.ReadsExtensions() {
		if err := CollectUpgradeExtensions(ctx, d.Config, policy, &snapshot); err != nil {
			return unavailable(err)
		}
	}
	if candidateCommand {
		result.checks, err = installupgrade.RunHubPreflight(ctx, bin, policy, snapshot)
		if bridge := installupgrade.BridgeRecommendation(err); bridge != nil {
			result.bridge, result.checks = bridge, []proto.HubUpgradeCheck{TopologyFinding("upgrade_controlled_runner")}
			return result
		}
	} else {
		// A release may raise a client floor without opting in to the command.
		result.checks = policy.Evaluate(snapshot)
	}
	if err != nil {
		return unavailable(err)
	}
	return result
}

func stageHubPreflight(ctx context.Context, r *update.Published, dir string, d preflightDeps) (string, error) {
	self, err := d.Self()
	return StageCandidate(ctx, d.Client, r, err == nil && IsProgram(self, "persona-hub"), dir, updateDownloadLimit,
		func() (string, error) { return d.InstallSource(r.Manifest) },
		func(stage Stage) { d.SetCheckStage(ctx, stage, r.Manifest.Version) }, d.Logf)
}

// CollectUpgradeExtensions reads enabled extension rows and folds their manifests into the policy snapshot.
func CollectUpgradeExtensions(ctx context.Context, cfg *DatabaseConfig, policy installupgrade.HubPolicy, snapshot *installupgrade.HubSnapshot) error {
	hubDB, managerDB, shared, err := backup.DiscoverDevelopment(backup.Options{Home: cfg.Dir, DatabaseURL: cfg.DatabaseURL})
	if err != nil {
		return err
	}
	if shared {
		managerDB = hubDB
		hasData, err := db.HasManagerData(ctx, hubDB.URL)
		if err != nil || !hasData {
			return err
		}
	}
	d, err := db.Attach(ctx, managerDB.URL, db.ManagerSet)
	if err != nil {
		return err
	}
	defer d.Close()
	rows, err := d.Extensions(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := policy.ReadExtension(snapshot, row.ID, row.Enabled, row.Manifest, row.Config); err != nil {
			return err
		}
	}
	return nil
}

// UpgradeDeviceNames returns the non-revoked device token names keyed by token id.
func UpgradeDeviceNames(ctx context.Context, tokens []deviceToken, now time.Time) map[string]string {
	names := make(map[string]string, len(tokens))
	for _, token := range tokens {
		if token.RevokedAt == nil && (token.ExpiresAt == nil || token.ExpiresAt.After(now)) {
			names[token.ID] = token.Name
		}
	}
	return names
}

// deviceToken is the device-token vocabulary UpgradeDeviceNames reads.
type deviceToken struct {
	ID        string
	Name      string
	RevokedAt *time.Time
	ExpiresAt *time.Time
}

// CollectUpgradeClients builds the affected-client rows for a preflight policy.
func CollectUpgradeClients(ctx context.Context, snapshot *installupgrade.HubSnapshot, policy installupgrade.HubPolicy, protocol int, impact ImpactSet, d preflightDeps) ([]proto.HubUpgradeClient, error) {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	at := now()
	apps, ok := d.Inventory.Snapshot(ctx, at)
	if !ok {
		return nil, errors.New("cannot read client version inventory")
	}
	names, err := d.Inventory.DeviceNames(ctx, at)
	if err != nil {
		return nil, err
	}
	current := installupgrade.HubPolicy{}.WithClientFloors(proto.MinAppBuild, proto.MinClientProtocol)
	var affected []proto.HubUpgradeClient
	byID := make(map[string]int)
	VisitUpgradeClients(ctx, d, apps, func(id string, app assistantwire.ClientApp, active, requesting bool) {
		name, registered := names[id]
		if d.Inventory.IsRevoked(id) || names != nil && !registered && id != "" && !strings.HasPrefix(id, "pair_") {
			return
		}
		build, _ := strconv.Atoi(app.Build)
		floor := installupgrade.ApplyAppBuildFloor(app.Platform)
		previous := current.CheckClient(proto.Protocol, build, app.ClientProtocol, app.MinHubProtocol, floor) != installupgrade.ClientCompatible()
		if !previous {
			snapshot.AddClient(build, app.ClientProtocol, app.MinHubProtocol, active, requesting)
		}
		if policy.CheckClient(protocol, build, app.ClientProtocol, app.MinHubProtocol, floor) == installupgrade.ClientCompatible() {
			return
		}
		if !previous {
			impact[ClientImpact{id, app.Platform, app.Version, app.Build, app.ClientProtocol, app.MinHubProtocol}] = struct{}{}
		}
		row := proto.HubUpgradeClient{Name: name, Platform: app.Platform, Version: app.Version, Build: app.Build, Online: active, PreviouslyIncompatible: previous}
		if !active {
			row.LastSeen = app.SeenAt.UTC().Format(time.RFC3339)
			row.Collapsed = at.Sub(app.SeenAt) >= ClientAppsLongOffline
		}
		if id != "" {
			if index, exists := byID[id]; exists {
				if affected[index].PreviouslyIncompatible && !previous {
					affected[index] = row
				}
				return
			}
			byID[id] = len(affected)
		}
		affected = append(affected, row)
	})
	slices.SortFunc(affected, func(left, right proto.HubUpgradeClient) int {
		if left.Online != right.Online {
			if left.Online {
				return -1
			}
			return 1
		}
		if left.LastSeen != right.LastSeen {
			return strings.Compare(right.LastSeen, left.LastSeen)
		}
		return strings.Compare(left.Name, right.Name)
	})
	return affected, nil
}

// ClientAppsLongOffline is the age after which an offline client row is collapsed.
const ClientAppsLongOffline = 30 * 24 * time.Hour

// VisitUpgradeClients merges live connected clients, request initiators and the stored app inventory into one
// de-duplicated visit stream.
func VisitUpgradeClients(ctx context.Context, d preflightDeps, apps map[string]assistantwire.ClientApp,
	add func(string, assistantwire.ClientApp, bool, bool)) {
	var requests []Requester
	if d.Requesters != nil {
		requests = d.Requesters(ctx)
	}
	live := d.Inventory.LiveClients()
	initiatorSeen := make([]bool, len(requests))
	for _, c := range live {
		platform := ClientAppPlatform(c.Platform)
		if !ClientAppPlatforms[platform] && (c.Platform != "" || c.Role != RoleFull) {
			continue // the Hub serves its Web client with the selected build
		}
		app := c.App
		app.ClientProtocol, app.MinHubProtocol = max(0, c.Protocol), max(0, c.MinHubProtocol)
		requesting := false
		for i, request := range requests {
			if request.id == "" || c.ID != request.id {
				continue
			}
			current := request.app
			if current == (assistantwire.ClientApp{}) || SameClientBuild(current, app) {
				initiatorSeen[i], requesting = true, true
				if current.ClientProtocol != 0 || current.MinHubProtocol != 0 {
					app.ClientProtocol, app.MinHubProtocol = current.ClientProtocol, current.MinHubProtocol
				}
			}
		}
		add(c.ID, app, true, requesting)
		delete(apps, c.ID)
	}
	for i, request := range requests {
		app := request.app
		if initiatorSeen[i] || !ClientAppPlatforms[app.Platform] {
			continue
		}
		// A request may precede its hello. Only reuse a whole pair from this exact build.
		if previous := apps[request.id]; request.id != "" && app.ClientProtocol == 0 && app.MinHubProtocol == 0 && SameClientBuild(app, previous) {
			app = previous
		}
		add(request.id, app, true, true)
		delete(apps, request.id)
	}
	for id, app := range apps {
		if ClientAppPlatforms[app.Platform] {
			add(id, app, false, false)
		}
	}
}

// RoleFull is the full-client role (mirrors the hub root role constant).
const RoleFull = "full"

// ClientAppPlatforms is the set of native client platforms the upgrade inventory understands.
var ClientAppPlatforms = map[string]bool{"ios": true, "macos": true, "watchos": true, "visionos": true, "android": true, "harmony": true}

// ClientAppPlatform normalizes a raw platform header.
func ClientAppPlatform(platform string) string {
	return strings.TrimSuffix(strings.ToLower(platform), "-app")
}

// VersionToken trims a version/build to its leading allowed token.
func VersionToken(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 32 || strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._+-") != "" {
		return ""
	}
	return s
}

// IsProgram reports whether the binary at p is the program name (on Windows name.exe).
func IsProgram(p, name string) bool {
	return strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)) == name
}

// updateDownloadLimit is the candidate staging download bound (mirrors the root constant).
const updateDownloadLimit = 10 * time.Minute

// Exported aliases to the unexported port/inventory shapes.
type (
	PreflightDeps = preflightDeps
	LiveClient    = liveClient
	DeviceToken   = deviceToken
)
