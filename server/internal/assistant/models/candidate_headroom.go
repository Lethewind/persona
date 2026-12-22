package models

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/headroom"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Pace-based quota headroom of a tier's candidate (docs/assistant/model-profiles.md "Choosing a candidate",
// docs/server/usage-windows.md "UI (web)" pace). The web's pace (web/src/lib/usage-pace.ts) compares a window's use
// with an even spread: expected = elapsed / window length. Dispatch uses the same elapsed share with two additions:
//
//   - a start share, so a window that has just reset lets some work start instead of none (5 h: one hour's share,
//     0.2; 7 d: one day's share, 1/7);
//   - a reserve kept for the owner's own conversations (5 h: 15 %, 7 d: 10 %).
//
// Per account and window: headroom (percentage points) = max(elapsed share, start share) × (1 − reserve) × 100 − used.
// An account's headroom is the smallest of its windows that apply to the candidate's model, floored at zero; the
// candidate's headroom H is the sum over the deduplicated accounts of its launcher's usage provider, in units of one
// account-window (0.17 = 17 points). What was not used earlier stays available later, because the elapsed share only
// grows. A stale reading, or none at all, is unknown, never full and never empty.

// GatewayQuotaPool and LauncherGroup are the admission setting's launcher-group wire shapes; they live in the wire
// contract (assistantwire) and keep their names here for the code that names them as the manager's own.
type GatewayQuotaPool = assistantwire.GatewayQuotaPool

type LauncherGroup = assistantwire.LauncherGroup

// LauncherGroupOf is the group of groups launcher belongs to; false when no group names it.
func LauncherGroupOf(groups []LauncherGroup, launcher string) (LauncherGroup, bool) {
	launcher = strings.TrimSpace(launcher)
	if launcher == "" {
		return LauncherGroup{}, false
	}
	for _, g := range groups {
		for _, name := range g.Launchers {
			if strings.TrimSpace(name) == launcher {
				return g, true
			}
		}
	}
	return LauncherGroup{}, false
}

func usageWindowMinutes(w proto.UsageWindow) int { return headroom.UsageWindowMinutes(w) }

func windowHeadroom(w proto.UsageWindow, now time.Time) (pp float64, recovers time.Time, ok bool) {
	return windowHeadroomFor(w, now, CandidatePolicyPace)
}

func windowHeadroomFor(w proto.UsageWindow, now time.Time, policy string) (pp float64, recovers time.Time, ok bool) {
	return headroom.WindowHeadroomFor(w, now, policy, CandidatePolicyOrdered)
}

func accountWindowForModel(a proto.UsageAccount, w proto.UsageWindow, model string) bool {
	return headroom.AccountWindowForModel(a, w, model)
}

// candidateHeadroom is a candidate's pace-based headroom (the contract's dispatch headroom).
type candidateHeadroom struct {
	// Known: at least one fresh account of the provider had a window that applies. Unknown headroom is neither full
	// nor empty: it adds nothing to the score and excludes nothing.
	Known bool `json:"known"`
	// H is the sum of the accounts' headroom in account-windows (0.17 = 17 percentage points); meaningful with Known.
	H float64 `json:"h"`
	// Percent is H in percentage points, as the candidates route shows it.
	Percent float64 `json:"percent"`
	// exhaustedUntil is the first reset that releases an account when every matching
	// account has a fresh, applicable window reporting at least 100% use. A pace or reserve limit alone leaves it zero.
	exhaustedUntil time.Time
	// Stale: the provider had accounts, but every one of them was out of date.
	Stale bool `json:"stale"`
	// Accounts is how many fresh accounts were counted.
	Accounts int `json:"accounts,omitempty"`
	// RecoversAt is, when H ≤ 0, the earliest time one counted account has headroom again; nil otherwise.
	RecoversAt *time.Time `json:"recovers_at,omitempty"`
	// limit is, when H ≤ 0 from usage windows, what the account that recovers first observed in its tightest window
	// (quota_warnings' used_percent and pace deficit). Never set by the inventory or capacity fallbacks.
	limit windowLimit
}

// windowLimit is one account's tightest applicable window: its reported use and headroom in percentage points.
type windowLimit struct {
	ok       bool
	used, pp float64
}

// deficit is how many percentage points the window is past its pace or reserve line.
func (l windowLimit) deficit() float64 { return max(0, -l.pp) }

// canonicalHeadroomProvider is a provider id as the merged usage accounts name it (devices canonicalUsageProvider):
// lower case, with the Antigravity launcher's short name folded into the provider's.
func canonicalHeadroomProvider(p string) string { return headroom.CanonicalProvider(p) }

func accountStale(a proto.UsageAccount, now time.Time) bool { return headroom.AccountStale(a, now) }

// HeadroomOf is provider's pace-based headroom for model over the merged accounts at now. Pure. Accounts are
// deduplicated by their row id (the merge already folds one account seen by several sources into one row).
func HeadroomOf(accounts []proto.UsageAccount, provider, model string, now time.Time) candidateHeadroom {
	return headroomOfFor(accounts, provider, model, now, CandidatePolicyPace)
}

// headroomOfFor is headroomOf under policy.
func headroomOfFor(accounts []proto.UsageAccount, provider, model string, now time.Time, policy string) candidateHeadroom {
	provider = canonicalHeadroomProvider(provider)
	var out candidateHeadroom
	if provider == "" {
		return out
	}
	seen := map[string]bool{}
	matched, stale, exhausted := 0, 0, 0
	var earliestReset time.Time
	var recovers *time.Time
	var limit windowLimit
	for _, a := range accounts {
		if canonicalHeadroomProvider(a.Provider) != provider {
			continue
		}
		if key := cmp.Or(a.Ref, a.ID); key != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		matched++
		if accountStale(a, now) {
			stale++
			continue
		}
		pp, used, at, reset, ok := accountHeadroomFor(a, model, now, policy)
		if !reset.IsZero() {
			exhausted++
			if earliestReset.IsZero() || reset.Before(earliestReset) {
				earliestReset = reset
			}
		}
		if !ok {
			continue
		}
		out.Known = true
		out.Accounts++
		if pp > 0 {
			out.H += pp / 100
			continue
		}
		// The account that recovers first, as RecoversAt; on a tie, the one least past its line.
		l := windowLimit{ok: true, used: used, pp: pp}
		if recovers == nil || at.Before(*recovers) || at.Equal(*recovers) && l.deficit() < limit.deficit() {
			t := at
			recovers, limit = &t, l
		}
	}
	out.Stale = matched > 0 && stale == matched
	if exhausted > 0 && exhausted == matched {
		out.exhaustedUntil = earliestReset
	}
	out.Percent = out.H * 100
	if out.Known && out.H <= 0 {
		out.RecoversAt = recovers
		out.limit = limit
	}
	return out
}

func accountHeadroomFor(a proto.UsageAccount, model string, now time.Time, policy string) (float64, float64, time.Time, time.Time, bool) {
	return headroom.AccountHeadroomFor(a, model, now, policy, CandidatePolicyOrdered)
}

// UsageAccounts is the merged usage accounts; nil without a fleet.
func (c *Component) UsageAccounts(ctx context.Context) []proto.UsageAccount {
	if c.host.DeviceLayer() == nil {
		return nil
	}
	return c.host.DeviceLayer().UsageAccounts(ctx)
}

// CandidateHeadroomAt is the headroom of launcher + model on machine, given the accounts read once for a dispatch. The
// usage provider is the launcher's (docs/assistant/model-profiles.md "Choosing a candidate"): a launcher in an
// admission group with a gateway quota_pool reads that pool's provider, else an alias of a channel that declares its
// quota source (execution_channels.go) the channel's, the model counted under the pool the channel names for it; any
// other the agent it runs (launcherProvider: claude, codex, agy → antigravity); "" is unknown.
//
// A launcher with a gateway quota_pool counts only that gateway's accounts (poolAccounts), never a computer's own
// subscription of the same provider (#17011). A non-gateway local subscription launcher counts only the local accounts
// reported by machine (machineLocalAccounts), so distinct accounts on different machines keep separate headroom while a
// shared account reported by multiple machines remains visible to each of them; when machine has no fresh local reading
// it stays unknown/stale rather than falling back to provider-wide capacity across other machines. When the usage
// windows say nothing fresh about a gateway provider (a gateway lists accounts whose numbers carry no time window, so
// they never become usage rows), the account-pool view that already decides detours answers instead: the pool's
// inventory for a quota_pool launcher, or the provider's capacity (capacityHeadroom) for an unmatched custom-gateway
// launcher.
func (c *Component) CandidateHeadroomAt(ctx context.Context, accounts []proto.UsageAccount, machine, launcher, model string, now time.Time) candidateHeadroom {
	return c.CandidateHeadroomAtFor(ctx, accounts, machine, launcher, model, now, CandidatePolicyPace)
}

// CandidateHeadroomAtFor is candidateHeadroomAt under policy.
func (c *Component) CandidateHeadroomAtFor(ctx context.Context, accounts []proto.UsageAccount, machine, launcher, model string, now time.Time, policy string) candidateHeadroom {
	seen, _ := c.ZshrcLaunchersLastSeen(ctx)
	target, _ := launcherInSnapshot(seen, machine, launcher)
	target.Name = launcher
	return c.candidateHeadroom(ctx, accounts, machine, target, model, now, policy)
}

// headroomSelection is what a launcher + model's quota is read from: the usage accounts that count for it, the
// provider they are of and the model its windows are matched by.
type headroomSelection struct {
	accounts        []proto.UsageAccount
	provider, model string
	// requestedModel is the candidate's own model: the model above may be a channel's quota_pool name instead.
	requestedModel string
	pool           GatewayQuotaPool
	pooled         bool
	attributed     bool
	customGateway  bool
}

// headroomSelectionFor resolves launcher + model on machine to its selection (CandidateHeadroomAt says how); false
// when nothing can be attributed to it.
func (c *Component) headroomSelectionFor(ctx context.Context, accounts []proto.UsageAccount, machine string, target proto.Launcher, model string) (headroomSelection, bool) {
	launcher := target.Name
	// resolvePoolProvider may replace the model with a channel model's quota_pool name, which groups usage windows
	// and is not necessarily a model id. Keep the requested model for per-model inventory answers.
	sel := headroomSelection{requestedModel: model}
	sel.pool, sel.pooled = c.GatewayPoolFor(ctx, machine, launcher)
	sel.attributed = sel.pooled
	if sel.pooled {
		var ok bool
		sel.pool, model, ok = c.resolvePoolProvider(ctx, machine, launcher, model, sel.pool)
		if !ok {
			return headroomSelection{}, false
		}
		sel.provider = sel.pool.Provider
		accounts = headroom.PoolAccounts(accounts, sel.pool.Source)
	} else {
		sel.provider = canonicalHeadroomProvider(cmp.Or(target.Agent, c.LauncherProvider(ctx, machine, launcher)))
		sel.customGateway = c.isCustomGatewayLauncher(ctx, machine, launcher)
		if !sel.customGateway {
			accounts, sel.attributed = c.machineLocalAccounts(ctx, accounts, machine, sel.provider, target)
		} else if target.QuotaScope != "" {
			return headroomSelection{}, false
		} else {
			// A third-party custom-gateway launcher never uses the machine's local subscription accounts.
			accounts = headroom.NonLocalAccounts(accounts)
		}
	}
	if sel.provider == "" {
		return headroomSelection{}, false
	}
	sel.accounts, sel.model = accounts, model
	return sel, true
}

func (c *Component) candidateHeadroom(ctx context.Context, accounts []proto.UsageAccount, machine string, target proto.Launcher, model string, now time.Time, policy string) candidateHeadroom {
	rawAccounts := accounts
	sel, ok := c.headroomSelectionFor(ctx, accounts, machine, target, model)
	if !ok {
		return candidateHeadroom{}
	}
	accounts, provider, pool, pooled := sel.accounts, sel.provider, sel.pool, sel.pooled
	h := headroomOfFor(accounts, provider, sel.model, now, policy)
	if !h.exhaustedUntil.IsZero() && (!sel.attributed || pooled && c.host.DeviceLayer() != nil &&
		!poolWindowsCoverInventory(accounts, c.host.DeviceLayer().UsageGatewayAccounts(), pool)) {
		h.exhaustedUntil = time.Time{}
	}
	if h.Known || h.Stale || c.host.DeviceLayer() == nil {
		return h
	}
	if pooled {
		return inventoryHeadroom(c.host.DeviceLayer().UsageGatewayAccounts(), pool, sel.requestedModel, now)
	}
	if !sel.customGateway {
		return h
	}
	// Prefer gateway-only inventory for unmatched custom gateways, and never fall through to CapacitySnapshot when
	// local-only subscription accounts for the same provider exist (buildCapacitySnapshot folds local accounts in).
	if gw := c.host.DeviceLayer().UsageGatewayAccounts(); len(gw.Accounts) > 0 {
		if gh := inventoryHeadroom(gw, GatewayQuotaPool{Provider: provider}, sel.requestedModel, now); gh.Known || gh.Stale {
			return gh
		}
	}
	if headroom.HasLocalOnlyAccountForProvider(rawAccounts, provider) {
		return h
	}
	return capacityHeadroom(c.CapacitySnapshot(ctx), provider)
}

func (c *Component) isCustomGatewayLauncher(ctx context.Context, machine, launcher string) bool {
	baseURL := strings.TrimSpace(c.launcherBaseURL(ctx, machine, launcher))
	return baseURL != "" && !proto.AnthropicAPI(baseURL) && !headroom.IsOfficialOpenAIAPI(baseURL)
}

// machineLocalAccounts keeps only usage accounts that belong to machine's local subscriptions.
// Accounts carrying canonical MachineIDs match exclusively by machine ID (including shared accounts folded across
// multiple machines). Legacy rows without MachineIDs fall back to local Origin ("<machine id>/...") and display
// Machines; gateway-only rows are excluded, while completely unattributed rows (neither machine nor gateway
// provenance) remain readable for single-machine fixtures.
func (c *Component) machineLocalAccounts(ctx context.Context, accounts []proto.UsageAccount, machine, provider string, target proto.Launcher) ([]proto.UsageAccount, bool) {
	if machine == "" {
		return nil, false
	}
	ids, names := c.machineUsageMatchers(ctx, machine)
	source := localQuotaSource(provider, target)
	var exact, legacy []proto.UsageAccount
	keyedOnMachine := false
	for _, a := range accounts {
		if canonicalHeadroomProvider(a.Provider) != provider || !headroom.MatchesLocalAccountMachine(a, ids, names) {
			continue
		}
		readings := a.LocalReadings
		if len(readings) == 0 {
			readings = []proto.UsageAccount{a}
		}
		for _, r := range readings {
			if !headroom.MatchesLocalAccountMachine(r, ids, names) {
				continue
			}
			id, key, keyed := strings.Cut(r.Origin, "/source/")
			if !keyed {
				legacy = append(legacy, r)
				continue
			}
			if !slices.Contains(ids, id) {
				continue
			}
			keyedOnMachine = true
			if strings.HasPrefix(key, "runtime:") && r.CodexAccountKey != "" {
				key = strings.TrimSuffix(key, ":"+r.CodexAccountKey)
			}
			if source != "" && key == source {
				exact = append(exact, r)
			}
		}
	}
	if len(exact) == 1 {
		return exact, true
	}
	// Older nodes may only identify the machine. Retain its single unscoped
	// reading, but never infer a profile from a sibling or a display name.
	if !keyedOnMachine && target.QuotaScope == "" && !strings.HasPrefix(target.Name, "agy@") && len(legacy) == 1 {
		return legacy, false
	}
	return nil, false
}

func localQuotaSource(provider string, target proto.Launcher) string {
	return headroom.LocalQuotaSource(provider, target)
}

func (c *Component) machineUsageMatchers(ctx context.Context, machine string) (ids, names []string) {
	addID := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(ids, v) {
			ids = append(ids, v)
		}
	}
	addName := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(names, v) {
			names = append(names, v)
		}
	}
	addID(machine)
	if c.host.DeviceLayer() != nil {
		addID(c.host.DeviceLayer().Canonical(machine))
		if target, canonical, redirected := c.host.LogicalLiveTarget(machine); redirected {
			addID(target)
			addID(canonical)
		}
		if phys := c.host.PhysicalDeviceLayer(); phys != nil {
			addID(phys.Canonical(machine))
		}
		for _, id := range slices.Clone(ids) {
			if sum, ok := c.host.DeviceLayer().Summary(id); ok {
				addID(sum.ID)
				addName(sum.Name)
			}
		}
	}
	if dev, ok := c.host.MachineByName(ctx, machine); ok {
		addID(dev.ID)
		addName(dev.Name)
	}
	for _, id := range ids {
		addName(id)
	}
	return ids, names
}

func isQuotaProvider(p string) bool { return headroom.IsQuotaProvider(p) }

// GatewayPoolFor resolves launcher's gateway quota pool on machine: an explicit admission-group or channel-alias
// binding first (gatewayPool), else an unambiguous gateway match by the launcher's custom BaseURL (such as
// ANTHROPIC_BASE_URL in launchers.zshrc or a managed launcher) against configured channels, admission-group
// launchers, or enabled usage gateway sources. Official Anthropic endpoints never match a third-party gateway pool.
func (s *Component) GatewayPoolFor(ctx context.Context, machine, launcher string) (GatewayQuotaPool, bool) {
	if pool, ok := s.host.GatewayPool(ctx, launcher); ok {
		return pool, true
	}
	view, _ := s.managedLaunchersView(ctx)
	var zshrc zshrcLookupCache
	baseURL, endpoint := s.launcherBaseURLWith(ctx, view, &zshrc, machine, launcher)
	return s.gatewayPoolForBaseURL(ctx, view, &zshrc, machine, baseURL, endpoint)
}

func (s *Component) gatewayPoolForBaseURL(ctx context.Context, view managedLaunchersView, zshrc *zshrcLookupCache, machine, baseURL, want string) (GatewayQuotaPool, bool) {
	if baseURL == "" || proto.AnthropicAPI(baseURL) {
		return GatewayQuotaPool{}, false
	}
	if want == "" {
		want = NormalGatewayEndpoint(baseURL)
	}
	if want == "" {
		return GatewayQuotaPool{}, false
	}
	var (
		matched  GatewayQuotaPool
		found    bool
		conflict bool
	)
	record := func(p GatewayQuotaPool) {
		if !p.Valid() || conflict {
			return
		}
		if !found {
			matched, found = p, true
			return
		}
		if matched.Source != p.Source {
			conflict = true
			return
		}
		if canonicalHeadroomProvider(matched.Provider) != canonicalHeadroomProvider(p.Provider) {
			matched.Provider = "auto"
		}
	}
	var catalog []StoredChannel
	if view.hasChans {
		catalog = view.channels
	} else {
		catalog, _ = s.channelCatalog(ctx)
	}
	for _, c := range catalog {
		if c.Quota == nil {
			continue
		}
		pool := GatewayQuotaPool{Source: c.Quota.Source, Provider: c.Quota.Provider}
		if !pool.Valid() {
			continue
		}
		urlMatch := NormalGatewayEndpoint(c.BaseURL) == want
		for _, ep := range c.Endpoints {
			if !urlMatch && ep.BaseURL != "" && NormalGatewayEndpoint(ep.BaseURL) == want {
				urlMatch = true
			}
		}
		if urlMatch {
			record(pool)
		}
	}
	if groups, on := s.host.AdmissionLauncherGroups(ctx); on {
		for _, g := range groups {
			if g.QuotaPool == nil || !g.QuotaPool.Valid() {
				continue
			}
			for _, member := range g.Launchers {
				if u, ep := s.launcherBaseURLWith(ctx, view, zshrc, machine, member); u != "" {
					if ep == "" {
						ep = NormalGatewayEndpoint(u)
					}
					if ep == want {
						record(*g.QuotaPool)
						break
					}
				}
			}
		}
	}
	if conflict {
		return GatewayQuotaPool{}, false
	}
	if found {
		return matched, true
	}
	if s.host.DeviceLayer() != nil {
		if src, ok := s.host.DeviceLayer().UsageGatewaySourceForURL(baseURL); ok {
			pool := GatewayQuotaPool{Source: src, Provider: "auto"}
			if pool.Valid() {
				return pool, true
			}
		}
	}
	return GatewayQuotaPool{}, false
}

// resolvePoolProvider splits multi-provider gateway readings (Claude vs Codex vs Antigravity) by resolving
// Provider == "auto" to the model's explicit provider pool or the launcher's own provider, and refusing to mix
// readings when a launcher's known provider conflicts with an explicit pool provider (matching deferGatewayStart).
func (c *Component) resolvePoolProvider(ctx context.Context, machine, launcher, model string, pool GatewayQuotaPool) (GatewayQuotaPool, string, bool) {
	poolModel := c.channelPoolModel(ctx, launcher, model)
	launcherProv := canonicalHeadroomProvider(c.LauncherProvider(ctx, machine, launcher))
	poolProv := canonicalHeadroomProvider(pool.Provider)
	modelPoolProv := ""
	if poolModel != model {
		if p := canonicalHeadroomProvider(poolModel); isQuotaProvider(p) {
			modelPoolProv = p
		}
	}
	if poolProv == "auto" {
		if modelPoolProv != "" {
			pool.Provider = modelPoolProv
			return pool, model, true
		}
		if launcherProv == "" {
			return GatewayQuotaPool{}, "", false
		}
		pool.Provider = launcherProv
		return pool, poolModel, true
	}
	if !isQuotaProvider(poolProv) {
		return GatewayQuotaPool{}, "", false
	}
	pool.Provider = poolProv
	if modelPoolProv != "" {
		if modelPoolProv != poolProv {
			return GatewayQuotaPool{}, "", false
		}
		return pool, model, true
	}
	if launcherProv != "" && launcherProv != poolProv {
		return GatewayQuotaPool{}, "", false
	}
	return pool, poolModel, true
}

func poolWindowsCoverInventory(accounts []proto.UsageAccount, inventory proto.GatewayAccounts, pool GatewayQuotaPool) bool {
	return headroom.PoolWindowsCoverInventory(accounts, inventory, pool.Source, pool.Provider)
}

var noReadingHeadroom = headroom.NoReadingHeadroom

// inventoryHeadroom is a gateway pool's headroom from its account list when its accounts carry no window numbers.
// Pure. Each fresh, enabled account of the pool's provider counts noReadingHeadroom when the gateway can schedule it
// now, and nothing when it cannot (cooling down, exhausted), recovering at its cooldown end or nearest window reset.
// When model is non-empty and an account reports ModelAvailability, only a matching answer that selects the model can
// contribute; no matching answer, unknown and unsupported are known unavailable. Accounts without model answers keep
// the account-level behavior, so an older gateway's inventory is unchanged. Unknown when the pool has no such account
// or every one is stale.
func inventoryHeadroom(inv proto.GatewayAccounts, pool GatewayQuotaPool, model string, now time.Time) candidateHeadroom {
	var out candidateHeadroom
	matched, stale := 0, 0
	var recovers *time.Time
	for _, a := range inv.Accounts {
		if (pool.Source != "" && a.Source != pool.Source) || canonicalHeadroomProvider(a.Provider) != canonicalHeadroomProvider(pool.Provider) || a.Status == "disabled" {
			continue
		}
		matched++
		if a.Stale {
			stale++
			continue
		}
		cooling := a.CooldownUntil != nil && a.CooldownUntil.After(now)
		if model != "" && len(a.ModelAvailability) > 0 {
			answer, found := headroom.GatewayModelAnswer(a, model)
			if found && answer.Stale {
				stale++
				continue
			}
			out.Known = true
			out.Accounts++
			if found && a.Schedulable && !cooling && headroom.GatewayModelSelectableNow(answer, now) {
				out.H += noReadingHeadroom
				continue
			}
			var at *time.Time
			if found {
				at = headroom.InventoryModelRecovery(a, answer, model, cooling, now)
			}
			if at != nil && (recovers == nil || at.Before(*recovers)) {
				recovers = at
			}
			continue
		}
		out.Known = true
		out.Accounts++
		if a.Schedulable && !cooling {
			out.H += noReadingHeadroom
			continue
		}
		at := headroom.InventoryRecovery(a, cooling, now)
		if at != nil && (recovers == nil || at.Before(*recovers)) {
			recovers = at
		}
	}
	out.Stale = matched > 0 && stale == matched
	out.Percent = out.H * 100
	if out.Known && out.H <= 0 {
		out.RecoversAt = recovers
	}
	return out
}

// capacityHeadroom is a provider's headroom from the account-pool capacity view when no window says more. Pure.
// Fresh and saturated: known, none, recovering at the nearest recovery. Fresh with schedulable accounts: each counts
// noReadingHeadroom. Stale or not known: unknown.
func capacityHeadroom(snap proto.CapacitySnapshot, provider string) candidateHeadroom {
	p, ok := snap.Provider(provider)
	if !ok || p.Accounts == 0 {
		return candidateHeadroom{}
	}
	if p.Stale {
		return candidateHeadroom{Stale: true}
	}
	out := candidateHeadroom{Known: true, Accounts: p.Accounts, H: float64(p.Available) * noReadingHeadroom}
	out.Percent = out.H * 100
	if out.H <= 0 && p.EarliestRecovery != nil {
		t := *p.EarliestRecovery
		out.RecoversAt = &t
	}
	return out
}
