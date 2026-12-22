package devices

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/mail"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Subscription rate-limit windows across machines (#2432, docs/server/usage-windows.md). Every node collects its agents'
// usage and answers usage.windows; the manager, which connects the machines (docs/server/machines.md "Who connects to computers"), asks
// the ones that are online (at most every usageHubFresh), remembers each machine's last answer, and merges them into
// one list per account: the same account on two computers shows once, with the newest numbers. Nothing here is
// stored: a restarted manager asks again, and an offline machine's last answer is only kept in memory until it is
// older than usageHubMaxAge. Moved from the hub as it was; the hub relays the route (devicewire.UsageRoutes).

const (
	usageHubFresh           = 30 * time.Second // the merged answer stands this long for every app reading it
	usageHubAsk             = 8 * time.Second  // per machine
	usageHubReadWait        = 1 * time.Second  // foreground wait cap on cold or >= usageHubKept reads before returning partial or cached results while slow machines finish behind
	usageHubStaleAfter      = 30 * time.Minute // a sample older than this is shown as stale
	usageHubMaxAge          = 3 * 24 * time.Hour
	usagePassResetTolerance = 60 * time.Second // reset-time jitter tolerance when matching a local sample to a pass-through extension row

	// usageHubKept bounds how long read serves a stale merged answer immediately while refreshing in the background.
	// Past usageHubKept, read reuses usageHubReadWait so healthy machines return fresh data after idle without letting
	// an unresponsive machine block the request for usageHubAsk.
	usageHubKept = 3 * time.Minute

	// usageHubRefreshAsk bounds one computer's usage.windows.refresh (Refresh now): the local collector's oneshot and a
	// whole polling round, whose Claude probe alone may take claudeUsagePollTimeout on the node.
	usageHubRefreshAsk = 90 * time.Second
)

// usageSource is a machine as the aggregator sees it.
type usageSource struct {
	id     string
	name   string // what the computer is called now ("" for its id)
	online bool
	ask    func(ctx context.Context) (proto.UsageSnapshot, error)
}

type usageAnswer struct {
	accounts []proto.UsageNodeAccount
	at       time.Time // when the node answered (the manager's clock)
}

type usageWindowsHub struct {
	mu        sync.Mutex
	byMachine map[string]usageAnswer
	merged    []proto.UsageAccount
	at        time.Time
	loading   chan struct{}      // closed when the poll in flight is done
	manual    *usageRefreshRound // the Refresh now in flight, if loading is one: another press joins it
	// gateways gives the samples of the account-pool gateways (usagegateways.go, #2595); nil: none.
	gateways func(now time.Time) []proto.UsageAccount
	// balances gives the launchers' prepaid balances (usagebalance.go, #11825); nil: none.
	balances func(now time.Time) []proto.UsageAccount
}

// invalidate marks the merged list stale so that the next read rebuilds it from cached machine answers and current
// gateways or balances without synchronously waiting for online machines, while poll treats the cache as expired.
func (u *usageWindowsHub) invalidate() {
	u.mu.Lock()
	u.at = time.Time{}
	u.mu.Unlock()
}

// providers are the providers of the accounts the last poll found (what the usage bars could show), for the admin
// page's choice of providers to hide.
func (u *usageWindowsHub) providers() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for _, a := range u.merged {
		out = append(out, canonicalUsageProvider(a.Provider))
	}
	return out
}

// usageSources are the machines whose node may be asked: the off switch in hub.json is honoured here as well as by
// the node, so a machine that is off is not even called.
func (d *Devices) usageSources() []usageSource { return d.usageSourcesAsking(false) }

// usageRefreshSources are usageSources asked usage.windows.refresh (Refresh now). A node from before it answers
// "unknown method" (a Persona Link on another computer at a released version): its kept snapshot is read instead, so
// it keeps its place in the answer.
func (d *Devices) usageRefreshSources() []usageSource { return d.usageSourcesAsking(true) }

func (d *Devices) usageSourcesAsking(refresh bool) []usageSource {
	var out []usageSource
	for _, m := range d.machinesNow() {
		if !m.usageWindows() {
			continue
		}
		m.mu.Lock()
		online := m.online
		m.mu.Unlock()
		out = append(out, usageSource{id: m.cfg.ID, name: m.name(), online: online, ask: func(ctx context.Context) (proto.UsageSnapshot, error) {
			var snap proto.UsageSnapshot
			if refresh {
				err := m.call(ctx, "usage.windows.refresh", map[string]any{}, &snap)
				if !unknownMethod(err) {
					return snap, err
				}
				snap = proto.UsageSnapshot{}
			}
			err := m.call(ctx, "usage.windows", map[string]any{}, &snap)
			return snap, err
		}})
	}
	return out
}

// read is poll for the usage route. A fresh merged answer (within usageHubFresh) is returned at once. A cached answer
// within usageHubKept, invalidated by a gateway, balance, or admin update (u.at is zero), or read while a manual
// Refresh now is in flight is returned immediately (re-merged in memory from cached machine snapshots and current
// gateways or balances when invalidated) while at most one background refresh polls online machines. A cold read with
// no cached answer yet, or a cached answer at least usageHubKept old, waits for online machines up to usageHubReadWait
// before returning whatever responsive machines, cached snapshots, gateways, and balances are available while slow or
// unresponsive machines finish in the background. The scheduler's capacity view keeps calling poll itself.
func (u *usageWindowsHub) read(ctx context.Context, sources []usageSource, now time.Time) []proto.UsageAccount {
	u.mu.Lock()
	if u.merged != nil && !u.at.IsZero() && now.Sub(u.at) < usageHubFresh {
		out := u.merged
		u.mu.Unlock()
		return out
	}
	if u.merged != nil && u.manual != nil { // a Refresh now asks the computers for up to usageHubRefreshAsk: keep answering
		out := u.merged
		if (u.at.IsZero() || now.Sub(u.at) >= usageHubKept) &&
			(u.byMachine != nil || (u.at.IsZero() && (u.gateways != nil || u.balances != nil))) {
			out = u.mergeLocked(sources, now)
			u.merged = out
		}
		u.mu.Unlock()
		return out
	}
	if u.merged != nil && (u.at.IsZero() || now.Sub(u.at) < usageHubKept) {
		out := u.merged
		if u.at.IsZero() && (u.byMachine != nil || u.gateways != nil || u.balances != nil) {
			out = u.mergeLocked(sources, now)
			u.merged = out
		}
		if u.loading == nil {
			done := make(chan struct{})
			u.loading = done
			go u.refresh(ctx, sources, now, done, usageHubAsk) // detaches each machine's call from ctx, bounded by usageHubAsk
		}
		u.mu.Unlock()
		return out
	}

	wait := u.loading
	if wait == nil {
		wait = make(chan struct{})
		u.loading = wait
		go u.refresh(ctx, sources, now, wait, usageHubAsk)
	}
	u.mu.Unlock()

	timer := time.NewTimer(usageHubReadWait)
	defer timer.Stop()
	select {
	case <-wait:
		u.mu.Lock()
		out := u.merged
		u.mu.Unlock()
		return out
	case <-timer.C:
		u.mu.Lock()
		select {
		case <-wait:
			out := u.merged
			u.mu.Unlock()
			return out
		default:
		}
		out := u.merged
		if u.byMachine != nil || u.gateways != nil || u.balances != nil || u.merged == nil {
			out = u.mergeLocked(sources, now)
		}
		// Keep u.merged nil during a cold-start manual Refresh now so poll() still waits for the full round.
		if u.merged != nil || u.manual == nil {
			u.merged = out
			u.at = time.Time{}
		}
		u.mu.Unlock()
		return out
	case <-ctx.Done():
		u.mu.Lock()
		select {
		case <-wait:
			out := u.merged
			u.mu.Unlock()
			return out
		default:
		}
		out := u.merged
		if u.byMachine != nil || u.gateways != nil || u.balances != nil {
			out = u.mergeLocked(sources, now)
		}
		u.mu.Unlock()
		return out
	}
}

// poll asks the online machines (in parallel) and returns the merged accounts. Concurrent callers share one poll.
func (u *usageWindowsHub) poll(ctx context.Context, sources []usageSource, now time.Time) []proto.UsageAccount {
	u.mu.Lock()
	if u.merged != nil && !u.at.IsZero() && now.Sub(u.at) < usageHubFresh {
		out := u.merged
		u.mu.Unlock()
		return out
	}
	if u.manual != nil && u.merged != nil { // a Refresh now asks the computers for up to usageHubRefreshAsk: keep answering
		out := u.merged
		u.mu.Unlock()
		return out
	}
	if wait := u.loading; wait != nil { // someone is asking already: take their answer
		u.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
		}
		u.mu.Lock()
		out := u.merged
		u.mu.Unlock()
		return out
	}
	done := make(chan struct{})
	u.loading = done
	u.mu.Unlock()
	accounts, _ := u.refresh(ctx, sources, now, done, usageHubAsk)
	return accounts
}

// usageRefreshRound is one Refresh now: what it merged and how many computers answered, once done is closed.
type usageRefreshRound struct {
	done     chan struct{}
	accounts []proto.UsageAccount
	answered int
}

// errUsageRefreshUnanswered: no computer answered a Refresh now.
var errUsageRefreshUnanswered = i18n.Err("devices-usagewindows.unanswered")

func (r *usageRefreshRound) result() ([]proto.UsageAccount, error) {
	if r.answered == 0 {
		return nil, errUsageRefreshUnanswered
	}
	return r.accounts, nil
}

// refreshNow is Refresh now (POST /api/v1/usage/windows/refresh): every online computer is asked again whatever the
// merged answer's age, after the poll in flight if there is one (that poll read the kept snapshots). A press while
// another is in flight takes that one's answer. It fails when no computer answered, and the caller keeps what it showed.
func (u *usageWindowsHub) refreshNow(ctx context.Context, sources []usageSource) ([]proto.UsageAccount, error) {
	for {
		u.mu.Lock()
		if r := u.manual; r != nil {
			u.mu.Unlock()
			select {
			case <-r.done:
				return r.result()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		wait := u.loading
		if wait == nil {
			r := &usageRefreshRound{done: make(chan struct{})}
			done := make(chan struct{})
			u.loading, u.manual = done, r
			u.mu.Unlock()
			r.accounts, r.answered = u.refresh(ctx, sources, time.Now(), done, usageHubRefreshAsk) // it clears u.manual
			close(r.done)
			return r.result()
		}
		u.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// refresh is the poll in flight that the caller marked as u.loading (done): it asks the machines (each for up to ask),
// records each machine's answer as it arrives so partial cold reads can use responsive machines without waiting for
// unresponsive ones, merges all answers with gateways and balances, and closes done. It also says how many machines answered.
func (u *usageWindowsHub) refresh(ctx context.Context, sources []usageSource, now time.Time, done chan struct{}, ask time.Duration) ([]proto.UsageAccount, int) {
	answers := make([]*usageAnswer, len(sources))
	var wg sync.WaitGroup
	for i, s := range sources {
		if !s.online {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), ask)
			defer cancel()
			snap, err := s.ask(c)
			if err != nil { // an older node does not know usage.windows; a failed call keeps the last answer
				return
			}
			ans := &usageAnswer{} // disabled node: forget what it said
			if snap.Enabled {
				ans = &usageAnswer{accounts: snap.Accounts, at: now}
			}
			answers[i] = ans
			u.mu.Lock()
			if u.byMachine == nil {
				u.byMachine = map[string]usageAnswer{}
			}
			if ans.at.IsZero() {
				delete(u.byMachine, s.id)
			} else {
				u.byMachine[s.id] = *ans
			}
			u.mu.Unlock()
		}()
	}
	wg.Wait()

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.byMachine == nil {
		u.byMachine = map[string]usageAnswer{}
	}
	u.merged, u.at = u.mergeLocked(sources, now), now
	u.loading, u.manual = nil, nil // a Refresh now in flight is this load; its presses take r from refreshNow
	close(done)
	answered := 0
	for _, a := range answers {
		if a != nil {
			answered++
		}
	}
	return u.merged, answered
}

// mergeLocked merges cached per-machine snapshots with current in-memory gateway and balance samples. Caller holds u.mu.
func (u *usageWindowsHub) mergeLocked(sources []usageSource, now time.Time) []proto.UsageAccount {
	known := map[string]string{} // id: name
	for _, s := range sources {
		known[s.id] = cmp.Or(s.name, s.id)
	}
	var all []proto.UsageAccount
	for id, a := range u.byMachine {
		name, ok := known[id]
		if !ok || now.Sub(a.at) > usageHubMaxAge { // a machine taken out of hub.json, or one gone for days
			delete(u.byMachine, id)
			continue
		}
		for n, sample := range a.accounts { // legacy nodes answer in a fixed order, sorted by where they read the data
			acct := sample.UsageAccount
			// what a node says of where it came from is not taken: it is this machine, by the name it has now
			acct.Local, acct.Machines, acct.MachineIDs, acct.MachineLaunchers, acct.Sources, acct.Problem, acct.Ref = true, []string{name}, []wireids.MachineID{wireids.MachineID(id)}, nil, nil, "", ""
			acct.Origin = id + "/" + strconv.Itoa(n)
			acct.CodexAccountKey, acct.Details = sample.AccountKey, sample.Details
			if acct.ReadingSource == proto.UsageReadingLocalFile && !validLocalFileUsageSource(sample.SourceKey) {
				acct.ReadingSource = ""
			}
			if sample.SourceKey != "" {
				acct.Origin = id + "/source/" + sample.SourceKey
			}
			reading := acct
			if launchers := normalizeUsageNodeLaunchers(sample.Launchers); len(launchers) > 0 {
				reading.MachineLaunchers = map[string][]string{id: launchers}
			}
			deadline := acct.SampledAt.Add(usageHubStaleAfter)
			if reading.StaleAt == nil || reading.StaleAt.After(deadline) {
				reading.StaleAt = &deadline
			}
			acct.LocalReadings = []proto.UsageAccount{reading}
			all = append(all, acct)
		}
	}
	if u.gateways != nil {
		all = append(all, u.gateways(now)...)
	}
	if u.balances != nil {
		all = append(all, u.balances(now)...)
	}
	return mergeUsageAccounts(all, now)
}

// mergeUsageAccounts makes one account of the samples that are the same account, drops what has run out and orders
// the result for the sidebar.
//
// Codex samples and verified local Antigravity samples are grouped by their (provider, account key) and use the
// newest snapshot's windows. Codex samples without a key stand on their own. Other providers (and unkeyed
// Antigravity samples) group by a plan window length and reset second (or, for accounts with only per-model windows,
// by model scope, window length and reset second across distinct reporting sources), except when a gateway reports
// distinct accounts. An explicitly registered local file identifies its own independent account. Pure-local samples
// whose active plan windows unambiguously match a pass-through extension row
// (Pass) of the same canonical provider (except Antigravity, reconciled per window on display) are folded into that
// extension row so the same subscription is not shown twice. Their windows are taken per length (and model) from the
// newest sample. Expired windows and accounts with no live window are dropped. Samples older than usageHubMaxAge are
// dropped, and the remaining samples are marked stale according to their source. Accounts show where they were seen
// and the gateway's name when available. The most used accounts come first, stale ones last.
func mergeUsageAccounts(in []proto.UsageAccount, now time.Time) []proto.UsageAccount {
	var live, passed []proto.UsageAccount
	fileAccounts := map[string]proto.UsageAccount{}
	for _, a := range in {
		if now.Sub(a.SampledAt) > usageHubMaxAge {
			continue
		}
		if a.Pass { // an extension's row stands as it was sent
			if a.Windows == nil {
				a.Windows = []proto.UsageWindow{}
			}
			a.ID = usageRowID(a.Provider, "extension|"+a.Origin)
			a.Provider = canonicalUsageProvider(a.Provider)
			if len(a.Sources) > 0 && !a.Local {
				normalizeGatewayUsageTitle(&a, "")
			}
			staleAt := a.SampledAt.Add(usageGatewayStaleAfter)
			a.StaleAt = &staleAt
			a.Stale = a.Stale || now.After(staleAt)
			passed = append(passed, a)
			continue
		}
		var wins []proto.UsageWindow
		for _, w := range a.Windows {
			if w.ResetsAt != nil && w.UsedPercent == 0 && w.ResetsAt.Unix() <= 0 {
				w.ResetsAt = nil
			}
			if w.ResetsAt != nil && !w.ResetsAt.After(now) {
				continue
			}
			wins = append(wins, w)
		}
		a.Windows = wins
		if isLocalFileUsage(a) {
			if previous, ok := fileAccounts[a.Origin]; !ok || a.SampledAt.After(previous.SampledAt) {
				fileAccounts[a.Origin] = a
			}
			continue
		}
		// Keep an identified Codex or local Antigravity snapshot for grouping even with no live windows. Its expiry
		// must not revive an older snapshot of that account. A prepaid balance has no window at all: keep it unless
		// it has also aged out above (a failed first read has no Balance but is still a balance sample, so its row
		// can say so).
		if len(wins) == 0 && (a.Provider != "codex" || a.CodexAccountKey == "") && !isIdentifiedAntigravitySample(a) && !isBalanceSample(a) {
			continue
		}
		live = append(live, a)
	}

	// union-find over the samples
	parent := make([]int, len(live))
	for i := range parent {
		parent[i] = i
	}
	var find func(i int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	type key struct {
		provider string
		scope    string
		minutes  int
		resets   int64
		local    bool
		unnamed  bool
	}
	planKey := func(a proto.UsageAccount, w proto.UsageWindow) key {
		provider := canonicalUsageProvider(a.Provider)
		k := key{provider: provider, minutes: w.WindowMinutes, resets: w.ResetsAt.Unix()}
		if provider == antigravityUsageProvider {
			// Reconcile local and external Antigravity windows individually in the display response.
			k.scope, k.local = a.AntigravityQuotaScope(w), a.Local
		}
		return k
	}
	// A reset second that two distinct identified accounts share cannot say which of them an unnamed
	// sample is (e.g. Claude's windows resetting on the hour, or two Antigravity seats sharing a reset).
	// Built after antigravityRep below so superseded keyed Antigravity snapshots do not pollute plan buckets.
	isUnnamedSample := func(a proto.UsageAccount) bool {
		return a.CodexAccountKey == "" && antigravityAccountIdentity(a) == "" && usageDetailsEmail(a) == ""
	}
	seen := map[key]int{}
	codexAccounts := map[string]int{}
	// A component can grow through several samples. Checking only the first-seen sample lets a local sample bridge two
	// different accounts of one gateway (#7324), so carry every component's refs and members and reject any conflict before joining it.
	refs := make(map[int][]string, len(live))
	compMembers := make(map[int][]int, len(live))
	for i, a := range live {
		compMembers[i] = []int{i}
		if a.Ref != "" {
			refs[i] = []string{a.Ref}
		}
	}
	// One launcher's balance samples are one row, whatever their amounts and sample times (#11825).
	balanceRefs := map[string]int{}
	for i, a := range live {
		if !isBalanceSample(a) || a.Ref == "" {
			continue
		}
		if j, ok := balanceRefs[a.Ref]; ok {
			left, right := find(i), find(j)
			if left != right {
				parent[left] = right
				compMembers[right] = append(compMembers[right], compMembers[left]...)
				delete(compMembers, left)
			}
		} else {
			balanceRefs[a.Ref] = i
		}
	}
	// A local collector that names its account (Details.Email) says whose windows these are: one provider and email is
	// one account on any computer, also after its windows rolled over, and two emails are never one
	// (sameProviderAccountConflict).
	type emailKey struct{ provider, email string }
	byEmail := map[emailKey]int{}
	for i, a := range live {
		email := usageDetailsEmail(a)
		if email == "" {
			continue
		}
		k := emailKey{canonicalUsageProvider(a.Provider), email}
		j, ok := byEmail[k]
		if !ok {
			byEmail[k] = i
			continue
		}
		if left, right := find(i), find(j); left != right {
			parent[left] = right
			refs[right] = append(refs[right], refs[left]...)
			delete(refs, left)
			compMembers[right] = append(compMembers[right], compMembers[left]...)
			delete(compMembers, left)
		}
	}
	// Verified local Antigravity snapshots with the same (provider, account_key) are always one account across
	// machines, quota rollovers, and plan/tier changes. Keep each key's freshest representative for optional
	// rolling-upgrade matching with unkeyed legacy samples so superseded snapshots cannot attract unrelated rows.
	antigravityByKey := map[string]int{}
	antigravityRep := map[string]int{}
	for i, a := range live {
		if !isIdentifiedAntigravitySample(a) {
			continue
		}
		j, ok := antigravityByKey[a.CodexAccountKey]
		if !ok {
			antigravityByKey[a.CodexAccountKey] = i
			antigravityRep[a.CodexAccountKey] = i
			continue
		}
		if antigravitySampleBefore(a, live[antigravityRep[a.CodexAccountKey]]) {
			antigravityRep[a.CodexAccountKey] = i
		}
		if left, right := find(i), find(j); left != right {
			parent[left] = right
			refs[right] = append(refs[right], refs[left]...)
			delete(refs, left)
			compMembers[right] = append(compMembers[right], compMembers[left]...)
			delete(compMembers, left)
		}
	}
	// Local samples of other providers carrying a verified AccountKey (for example Claude from .claude.json
	// oauthAccount UUID metadata) belong to one account across machines, cli/stream collectors, window resets, and
	// reset-time jitter.
	type localAccountKey struct{ provider, key string }
	byAccountKey := map[localAccountKey]int{}
	for i, a := range live {
		provider := canonicalUsageProvider(a.Provider)
		if provider == "codex" || provider == antigravityUsageProvider || !a.Local || a.CodexAccountKey == "" || len(a.Sources) > 0 || a.Ref != "" {
			continue
		}
		k := localAccountKey{provider, a.CodexAccountKey}
		j, ok := byAccountKey[k]
		if !ok {
			byAccountKey[k] = i
			continue
		}
		left, right := find(i), find(j)
		if left == right {
			continue
		}
		conflict := false
		for _, aRef := range refs[left] {
			for _, bRef := range refs[right] {
				if sameSourceOtherAccount(aRef, bRef) {
					conflict = true
				}
			}
		}
		for _, mi := range compMembers[left] {
			for _, mj := range compMembers[right] {
				if sameProviderAccountConflict(live[mi], live[mj]) {
					conflict = true
				}
			}
		}
		if conflict {
			continue
		}
		parent[left] = right
		refs[right] = append(refs[right], refs[left]...)
		delete(refs, left)
		compMembers[right] = append(compMembers[right], compMembers[left]...)
		delete(compMembers, left)
	}
	isSupersededKeyedAntigravity := func(i int) bool {
		a := live[i]
		return isIdentifiedAntigravitySample(a) && antigravityRep[a.CodexAccountKey] != i
	}
	planBuckets, sharedNamed := map[key][]int{}, map[key]bool{}
	for i, a := range live {
		if a.Provider == "codex" || isSupersededKeyedAntigravity(i) || isUnnamedSample(a) {
			continue
		}
		for _, w := range a.Windows {
			if w.ResetsAt == nil || strings.TrimSpace(w.Model) != "" {
				continue
			}
			k := planKey(a, w)
			for _, prev := range planBuckets[k] {
				if sameProviderAccountConflict(live[prev], a) {
					sharedNamed[k] = true
					break
				}
			}
			planBuckets[k] = append(planBuckets[k], i)
		}
	}
	var modelOnlyInfos []modelOnlyInfo
	for i, a := range live {
		if a.Provider == "codex" {
			if account := a.CodexAccountKey; account != "" {
				if first, ok := codexAccounts[account]; ok {
					parent[i] = first
				} else {
					codexAccounts[account] = i
				}
			}
			continue
		}
		if isSupersededKeyedAntigravity(i) {
			continue
		}
		if a.Details != nil && a.Details.Email == "" {
			continue // a collector read an account it could not name: a reset time cannot say which named one it is
		}
		provider := canonicalUsageProvider(a.Provider)
		hasPlan := slices.ContainsFunc(a.Windows, func(w proto.UsageWindow) bool { return strings.TrimSpace(w.Model) == "" })
		if !hasPlan {
			if info, ok := buildModelOnlyInfo(i, provider, a); ok {
				modelOnlyInfos = append(modelOnlyInfos, info)
			}
			continue
		}
		// An unnamed sample with a reset second two named accounts share could be either of them: on all its keys it
		// groups only with other such samples, so neither it nor one grouped with it reaches a named account.
		ambiguous := false
		if isUnnamedSample(a) && len(sharedNamed) > 0 {
			for _, w := range a.Windows {
				if w.ResetsAt != nil && strings.TrimSpace(w.Model) == "" && sharedNamed[planKey(a, w)] {
					ambiguous = true
				}
			}
		}
		for _, w := range a.Windows {
			if w.ResetsAt == nil || strings.TrimSpace(w.Model) != "" {
				continue
			}
			k := planKey(a, w)
			k.unnamed = ambiguous
			j, ok := seen[k]
			if !ok {
				seen[k] = i
				continue
			}
			left, right := find(i), find(j)
			if left == right {
				continue
			}
			conflict := false
			for _, aRef := range refs[left] {
				for _, bRef := range refs[right] {
					if sameSourceOtherAccount(aRef, bRef) {
						conflict = true
					}
				}
			}
			for _, mi := range compMembers[left] {
				for _, mj := range compMembers[right] {
					a, b := live[mi], live[mj]
					if sameProviderAccountConflict(a, b) {
						conflict = true
					} else if provider == antigravityUsageProvider {
						if antigravityMemberIdentityConflict(a, b) {
							conflict = true
						} else if a.Local && b.Local && sameMachineOtherOrigin(a.Origin, b.Origin) &&
							!isSupersededKeyedAntigravity(mi) && !isSupersededKeyedAntigravity(mj) {
							infoA, _ := buildModelOnlyInfo(mi, provider, a)
							infoB, _ := buildModelOnlyInfo(mj, provider, b)
							if modelOnlyConflict(infoA, infoB) {
								conflict = true
							}
						}
					}
				}
			}
			if conflict {
				continue
			}
			parent[left] = right
			refs[right] = append(refs[right], refs[left]...)
			delete(refs, left)
			compMembers[right] = append(compMembers[right], compMembers[left]...)
			delete(compMembers, left)
		}
	}
	mergeTolerantPlanAccounts(live, refs, compMembers, parent, find, isUnnamedSample)
	mergeModelOnlyAccounts(live, modelOnlyInfos, parent, find)
	mergeIdenticalAntigravityAccounts(live, parent, find, isSupersededKeyedAntigravity)
	groups := map[int][]proto.UsageAccount{}
	var order []int
	for i, a := range live {
		r := find(i)
		if _, ok := groups[r]; !ok {
			order = append(order, r)
		}
		groups[r] = append(groups[r], a)
	}

	out := make([]proto.UsageAccount, 0, len(order)+len(fileAccounts)) // nil means "not asked yet" to poll
	for _, account := range fileAccounts {
		if len(account.Windows) == 0 && account.Balance == nil {
			continue
		}
		account.ID = usageAccountID(account)
		account.Provider = canonicalUsageProvider(account.Provider)
		account.HasAccountDetails = account.Details != nil
		if account.Windows == nil {
			account.Windows = []proto.UsageWindow{}
		}
		setUsageAccountStaleness(&account, account, now)
		out = append(out, account)
	}
	for _, r := range order {
		members := groups[r]
		sort.SliceStable(members, func(i, j int) bool {
			a, b := members[i], members[j]
			if canonicalUsageProvider(a.Provider) == antigravityUsageProvider && canonicalUsageProvider(b.Provider) == antigravityUsageProvider {
				return antigravitySampleBefore(a, b)
			}
			if a.Provider == "codex" && a.SampledAt.Equal(b.SampledAt) {
				return a.Origin < b.Origin
			}
			return a.SampledAt.After(b.SampledAt)
		})
		newest := members[0]
		if len(newest.Windows) == 0 && !isBalanceSample(newest) {
			continue
		}
		acct := proto.UsageAccount{Provider: newest.Provider, Name: newest.Name, Plan: newest.Plan, AccountLabel: newest.AccountLabel, SampledAt: newest.SampledAt,
			Problem: newest.Problem, CodexAccountKey: newest.CodexAccountKey, Balance: newest.Balance, CreditsAvailable: newest.CreditsAvailable, ReadingSource: newest.ReadingSource}
		// Gateway names take precedence. A bare email can become the label once the plan is known.
		provider := canonicalUsageProvider(newest.Provider)
		naming := -1
		namedLocal := -1
		for i, m := range members {
			if naming < 0 && len(m.Sources) > 0 && !m.Local {
				naming = i
			}
			if namedLocal < 0 && m.Details != nil {
				namedLocal = i
			}
		}
		claudeDetails := naming < 0 && namedLocal >= 0 && provider == "claude"
		if naming >= 0 {
			acct.Name, acct.Plan = members[naming].Name, members[naming].Plan
		} else if claudeDetails {
			// A Claude persona_account sample owns its plan exclusively via Details.Plan; ignore any
			// heuristic top-level Name/Plan from local samples (including legacy/restored nodes).
			acct.Name, acct.Plan = "Claude", ""
		} else if namedLocal >= 0 {
			acct.Name, acct.Plan = members[namedLocal].Name, members[namedLocal].Plan
		}
		type slot struct {
			minutes int
			model   string
		}
		bySlot := map[slot]proto.UsageWindow{}
		hasAccountKey := acct.CodexAccountKey != ""
		if !hasAccountKey {
			for _, m := range members {
				if m.CodexAccountKey != "" {
					hasAccountKey = true
					break
				}
			}
		}
		latestSnapshotOnly := acct.Provider == "codex" || (provider == antigravityUsageProvider && hasAccountKey)
		var sources, machines []string
		var machineIDs []wireids.MachineID
		for i, m := range members {
			if !claudeDetails && acct.AccountLabel == "" {
				acct.AccountLabel = m.AccountLabel
			}
			if acct.CodexAccountKey == "" && m.CodexAccountKey != "" {
				acct.CodexAccountKey = m.CodexAccountKey
			}
			if acct.Details == nil && m.Details != nil { // the newest sample whose collector named the account
				acct.Details = m.Details
			}
			if !claudeDetails && acct.Plan == "" && m.Plan != "" && (namedLocal < 0 || (len(m.Sources) > 0 && !m.Local) || (m.Details != nil && provider != "claude")) { // the newest sample that knows the plan names the account
				acct.Plan = m.Plan
				if naming < 0 && (provider != antigravityUsageProvider || antigravityAccountIdentity(acct) == "") {
					acct.Name = m.Name
				}
			}
			if naming < 0 && antigravityAccountIdentity(acct) == "" && antigravityAccountIdentity(m) != "" {
				acct.Name = m.Name
				acct.AccountLabel = m.AccountLabel
			}
			acct.LocalReadings = append(acct.LocalReadings, m.LocalReadings...)
			acct.Local = acct.Local || m.Local
			sources = append(sources, m.Sources...)
			machines = append(machines, m.Machines...)
			if len(m.MachineIDs) > 0 {
				machineIDs = append(machineIDs, m.MachineIDs...)
			} else if id := localOriginMachineID(m); id != "" {
				machineIDs = append(machineIDs, id)
			}
			if latestSnapshotOnly && i > 0 {
				continue // older snapshots may describe different quota windows
			}
			for _, w := range m.Windows {
				k := slot{w.WindowMinutes, usageWindowModelKey(provider, w.Model)}
				if _, ok := bySlot[k]; !ok {
					bySlot[k] = w
				}
			}
		}
		for _, w := range bySlot {
			acct.Windows = append(acct.Windows, w)
		}
		sort.Slice(acct.Windows, func(i, j int) bool {
			a, b := acct.Windows[i], acct.Windows[j]
			if a.WindowMinutes != b.WindowMinutes {
				return a.WindowMinutes < b.WindowMinutes
			}
			return a.Model < b.Model
		})
		if acct.Balance == nil {
			for _, m := range members { // the newest sample that has an amount (a failed read keeps the previous one)
				if m.Balance != nil {
					acct.Balance = m.Balance
					break
				}
			}
		}
		if acct.Windows == nil {
			acct.Windows = []proto.UsageWindow{} // a JSON list, not null: clients filter it as one
		}
		acct.Sources, acct.Machines, acct.MachineIDs = uniqueSorted(sources), uniqueSorted(machines), uniqueSortedMachineIDs(machineIDs)
		acct.HasAccountDetails = acct.Details != nil
		acct.Ref, acct.Origin = firstOf(members, func(m proto.UsageAccount) string { return m.Ref }), firstOf(members, func(m proto.UsageAccount) string { return m.Origin })
		// Row IDs predate provider aliases and are stored by clients that pin accounts.
		acct.ID = usageAccountID(acct)
		acct.Provider = canonicalUsageProvider(acct.Provider)
		if naming >= 0 {
			normalizeGatewayUsageTitle(&acct, "")
		}
		setUsageAccountStaleness(&acct, newest, now)
		out = append(out, acct)
	}

	out = mergeLocalIntoPassed(out, passed, now)

	// Whatever still shares an id (two accounts with only per-model windows that reset together, two seats a collector
	// named whose windows reset together) is numbered in the order of their identity, then of where it was read, so that
	// every id is a row of its own in the clients' lists (#1904) and a seat keeps its number however full it is.
	identity := func(a proto.UsageAccount) string {
		return cmp.Or(a.CodexAccountKey, antigravityAccountIdentity(a), usageDetailsEmail(a))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		if kA, kB := identity(out[i]), identity(out[j]); kA != kB {
			return kA < kB
		}
		return out[i].Origin < out[j].Origin
	})
	ids := map[string]int{}
	for i := range out {
		ids[out[i].ID]++
		if n := ids[out[i].ID]; n > 1 {
			out[i].ID = fmt.Sprintf("%s-%d", out[i].ID, n)
		}
	}
	// Number same-name accounts by ID. For unidentified Codex samples, only number rows with the same visible source.
	type titleGroup struct {
		name, machines, gateways string
		unidentified             bool
	}
	count := map[titleGroup]int{}
	for i := range out {
		a := &out[i]
		group := titleGroup{name: a.Name}
		if a.Provider == "codex" && a.CodexAccountKey == "" {
			group.unidentified = true
			group.machines = strings.Join(a.Machines, "\x00")
			group.gateways = strings.Join(a.Sources, "\x00")
		}
		count[group]++
		if n := count[group]; n > 1 {
			a.Name = fmt.Sprintf("%s %d", a.Name, n)
		}
	}
	sortUsageAccounts(out)
	return append(out, passed...) // an extension's rows last, in the order it gave them
}

// normalizeGatewayUsageTitle changes display metadata after account identity has been determined.
func normalizeGatewayUsageTitle(a *proto.UsageAccount, localPlan string) {
	plan := strings.TrimSpace(cmp.Or(a.Plan, localPlan))
	if plan == "" {
		return
	}
	email := strings.TrimSpace(a.Name)
	at := strings.LastIndexByte(email, '@')
	if at < 1 || !strings.Contains(email[at+1:], ".") {
		return
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || addr.Name != "" {
		return
	}
	words := strings.FieldsFunc(plan, func(r rune) bool { return unicode.IsSpace(r) || r == '_' || r == '-' })
	if len(words) == 0 {
		return
	}
	if a.Provider == antigravityUsageProvider && len(words) >= 2 && strings.EqualFold(words[0], "Google") && strings.EqualFold(words[1], "AI") {
		words[0], words[1] = "Google", "AI"
	} else if !strings.EqualFold(words[0], a.Provider) {
		words = append([]string{a.Provider}, words...)
	}
	for i, word := range words {
		r, size := utf8.DecodeRuneInString(word)
		words[i] = string(unicode.ToUpper(r)) + word[size:]
	}
	a.Name, a.Plan = strings.Join(words, " "), plan
	a.AccountLabel = cmp.Or(a.AccountLabel, email)
}

func setUsageAccountStaleness(account *proto.UsageAccount, newest proto.UsageAccount, now time.Time) {
	gateway := len(newest.Sources) > 0 && !newest.Local
	after := usageHubStaleAfter
	if gateway {
		after = usageGatewayStaleAfter
	}
	// A gateway or balance source can also mark its own sample stale before the age threshold (#1905).
	account.Stale = now.Sub(account.SampledAt) > after || (gateway || isBalanceSample(newest)) && (newest.Stale || newest.Problem != "")
	staleAt := account.SampledAt.Add(after)
	account.StaleAt = &staleAt
}

type passWindowRef struct {
	index  int
	resets time.Time
}

type passModelSlot struct {
	model   string
	minutes int
}

type passWindowIndex struct {
	provider   string
	plan       map[int]passWindowRef
	multiPlan  map[int]bool
	model      map[passModelSlot]passWindowRef
	multiModel map[passModelSlot]bool
}

func indexPassWindows(a proto.UsageAccount, now time.Time) passWindowIndex {
	provider := canonicalUsageProvider(a.Provider)
	idx := passWindowIndex{provider: provider}
	for i, w := range a.Windows {
		if w.WindowMinutes <= 0 || w.ResetsAt == nil || !w.ResetsAt.After(now) {
			continue
		}
		resets := *w.ResetsAt
		if strings.TrimSpace(w.Model) == "" {
			if idx.plan == nil {
				idx.plan = make(map[int]passWindowRef, len(a.Windows))
			}
			if _, exists := idx.plan[w.WindowMinutes]; exists {
				if idx.multiPlan == nil {
					idx.multiPlan = map[int]bool{}
				}
				idx.multiPlan[w.WindowMinutes] = true
				continue
			}
			idx.plan[w.WindowMinutes] = passWindowRef{index: i, resets: resets}
			continue
		}
		if idx.model == nil {
			idx.model = make(map[passModelSlot]passWindowRef, len(a.Windows))
		}
		slot := passModelSlot{model: usageWindowModelKey(provider, w.Model), minutes: w.WindowMinutes}
		if _, exists := idx.model[slot]; exists {
			if idx.multiModel == nil {
				idx.multiModel = map[passModelSlot]bool{}
			}
			idx.multiModel[slot] = true
			continue
		}
		idx.model[slot] = passWindowRef{index: i, resets: resets}
	}
	return idx
}

func withinPassResetTolerance(a, b time.Time) bool {
	diff := a.Sub(b)
	if diff < 0 {
		diff = -diff
	}
	return diff <= usagePassResetTolerance
}

func passWindowsMatch(local, pass passWindowIndex) bool {
	if local.provider == "" || local.provider == antigravityUsageProvider || local.provider != pass.provider {
		return false
	}
	if len(local.plan) == 0 || len(pass.plan) == 0 || len(local.multiPlan) > 0 || len(pass.multiPlan) > 0 {
		return false
	}
	matched := false
	for minutes, lw := range local.plan {
		pw, ok := pass.plan[minutes]
		if !ok {
			continue
		}
		if !withinPassResetTolerance(lw.resets, pw.resets) {
			return false
		}
		matched = true
	}
	if !matched {
		return false
	}
	for slot, lw := range local.model {
		pw, ok := pass.model[slot]
		if !ok {
			continue
		}
		if local.multiModel[slot] || pass.multiModel[slot] || !withinPassResetTolerance(lw.resets, pw.resets) {
			return false
		}
	}
	return true
}

func localPassConflict(a, b proto.UsageAccount, ia, ib passWindowIndex) bool {
	if a.CodexAccountKey != "" && b.CodexAccountKey != "" && a.CodexAccountKey != b.CodexAccountKey {
		return true
	}
	// Two seats a collector named are two accounts; a named seat and an unnamed row the merge kept apart from it (its
	// reset seconds could be another seat's) do not meet in one extension row either.
	if ea, eb := usageDetailsEmail(a), usageDetailsEmail(b); ea != eb && (ea != "" || eb != "") {
		return true
	}
	if a.Origin != "" && b.Origin != "" && sameMachineOtherOrigin(a.Origin, b.Origin) {
		return true
	}
	for _, ma := range a.Machines {
		if slices.Contains(b.Machines, ma) {
			return true
		}
	}
	for minutes, wa := range ia.plan {
		wb, ok := ib.plan[minutes]
		if !ok {
			continue
		}
		if !withinPassResetTolerance(wa.resets, wb.resets) {
			return true
		}
	}
	for slot, wa := range ia.model {
		wb, ok := ib.model[slot]
		if !ok {
			continue
		}
		if ia.multiModel[slot] || ib.multiModel[slot] || !withinPassResetTolerance(wa.resets, wb.resets) {
			return true
		}
	}
	return false
}

// mergeLocalIntoPassed folds pure-local accounts into matching extension pass-through rows when active plan windows
// uniquely identify the same account. The extension row keeps its stable ID, display identity, window metadata and
// ordering; local machines are merged into Machines (with Local set true) and the fresher non-stale reading wins, with
// the extension winning ties. Ambiguous or conflicting matches stay separate, and Antigravity remains handled by
// reconcileAntigravityUsage.
func mergeLocalIntoPassed(out, passed []proto.UsageAccount, now time.Time) []proto.UsageAccount {
	if len(out) == 0 || len(passed) == 0 {
		return out
	}
	passIdx := make([]passWindowIndex, len(passed))
	eligiblePass := false
	for pi, p := range passed {
		if isBalanceSample(p) || canonicalUsageProvider(p.Provider) == antigravityUsageProvider {
			continue
		}
		idx := indexPassWindows(p, now)
		if len(idx.plan) > 0 && len(idx.multiPlan) == 0 {
			passIdx[pi] = idx
			eligiblePass = true
		}
	}
	if !eligiblePass {
		return out
	}

	localIdx := make([]passWindowIndex, len(out))
	passMatches := make(map[int][]int)
	for li, a := range out {
		if !a.Local || len(a.Sources) > 0 || isLocalFileUsage(a) || isBalanceSample(a) || canonicalUsageProvider(a.Provider) == antigravityUsageProvider {
			continue
		}
		if a.Details != nil && a.Details.Email == "" {
			continue // as in mergeUsageAccounts: a reset time cannot say which account it is
		}
		idx := indexPassWindows(a, now)
		if len(idx.plan) == 0 || len(idx.multiPlan) > 0 {
			continue
		}
		localIdx[li] = idx
		matchedPass := -1
		ambiguous := false
		for pi := range passed {
			if !passWindowsMatch(idx, passIdx[pi]) {
				continue
			}
			if matchedPass >= 0 {
				ambiguous = true
				break
			}
			matchedPass = pi
		}
		if matchedPass >= 0 && !ambiguous {
			passMatches[matchedPass] = append(passMatches[matchedPass], li)
		}
	}
	if len(passMatches) == 0 {
		return out
	}

	consumed := make([]bool, len(out))
	for pi, matchedLocals := range passMatches {
		conflict := false
		for i := 0; i < len(matchedLocals) && !conflict; i++ {
			for j := i + 1; j < len(matchedLocals); j++ {
				li, lj := matchedLocals[i], matchedLocals[j]
				if localPassConflict(out[li], out[lj], localIdx[li], localIdx[lj]) {
					conflict = true
					break
				}
			}
		}
		if conflict {
			continue
		}
		sort.SliceStable(matchedLocals, func(i, j int) bool {
			ri := usageAccountReading(out[matchedLocals[i]], now)
			rj := usageAccountReading(out[matchedLocals[j]], now)
			if ri.stale != rj.stale {
				return !ri.stale
			}
			if !ri.at.Equal(rj.at) {
				return ri.at.After(rj.at)
			}
			return out[matchedLocals[i]].Origin < out[matchedLocals[j]].Origin
		})

		p := &passed[pi]
		extReading := usageAccountReading(*p, now)
		machines := slices.Clone(p.Machines)
		machineIDs := slices.Clone(p.MachineIDs)
		for _, li := range matchedLocals {
			consumed[li] = true
			if len(p.Sources) > 0 && !p.Local && p.Plan == "" {
				normalizeGatewayUsageTitle(p, out[li].Plan)
			}
			p.LocalReadings = append(p.LocalReadings, out[li].LocalReadings...)
			machines = append(machines, out[li].Machines...)
			machineIDs = append(machineIDs, out[li].MachineIDs...)
		}
		p.Local = true
		p.Machines = uniqueSorted(machines)
		p.MachineIDs = uniqueSortedMachineIDs(machineIDs)
		if p.Details == nil { // the seat a collector named: the dialog's details still name it (the locals never conflict here)
			for _, li := range matchedLocals {
				if d := out[li].Details; d != nil && d.Email != "" {
					p.Details, p.HasAccountDetails = d, true
					break
				}
			}
		}

		best := out[matchedLocals[0]]
		bestReading := usageAccountReading(best, now)
		if bestReading.preferredTo(extReading) {
			p.Windows = slices.Clone(p.Windows)
			updated := make([]bool, len(p.Windows))
			for _, li := range matchedLocals {
				r := usageAccountReading(out[li], now)
				if !r.preferredTo(extReading) {
					break
				}
				for minutes, lw := range localIdx[li].plan {
					if pw, ok := passIdx[pi].plan[minutes]; ok && !updated[pw.index] {
						p.Windows[pw.index].UsedPercent = out[li].Windows[lw.index].UsedPercent
						updated[pw.index] = true
					}
				}
				for slot, lw := range localIdx[li].model {
					if pw, ok := passIdx[pi].model[slot]; ok && !updated[pw.index] {
						p.Windows[pw.index].UsedPercent = out[li].Windows[lw.index].UsedPercent
						updated[pw.index] = true
					}
				}
			}
			var staleAt *time.Time
			if best.StaleAt != nil {
				t := *best.StaleAt
				staleAt = &t
			}
			p.SampledAt, p.StaleAt, p.Stale, p.Problem = best.SampledAt, staleAt, bestReading.stale, best.Problem
			p.CreditsAvailable = best.CreditsAvailable
		}
	}

	kept := make([]proto.UsageAccount, 0, len(out))
	for li, a := range out {
		if !consumed[li] {
			kept = append(kept, a)
		}
	}
	return kept
}

func sortUsageAccounts(accounts []proto.UsageAccount) {
	sort.SliceStable(accounts, func(i, j int) bool {
		a, b := accounts[i], accounts[j]
		if a.Pass || b.Pass {
			return !a.Pass // keep extension rows last and in their original order
		}
		if a.Stale != b.Stale {
			return !a.Stale
		}
		if a, b := mostUsed(a), mostUsed(b); a != b {
			return a > b
		}
		return a.ID < b.ID
	})
}

// isBalanceSample: a sample of a provider that reports a prepaid balance instead of rate-limit windows (#11825). The
// balance poller marks its samples' Ref "balance:<launcher>", so a failed first read (no Balance yet) is still one.
func isBalanceSample(a proto.UsageAccount) bool {
	return a.Balance != nil || strings.HasPrefix(a.Ref, "balance:")
}

// sameSourceOtherAccount: both refs name an account of one gateway ("<source id>:<account id>") and they are not the
// same account. A gateway knows its accounts apart, whatever their reset times look like.
func sameSourceOtherAccount(a, b string) bool {
	sa, _, okA := strings.Cut(a, ":")
	sb, _, okB := strings.Cut(b, ":")
	return okA && okB && sa == sb && a != b
}

// sameMachineOtherOrigin reports whether origins name distinct local sources on one machine ("<machine id>/<source>").
func sameMachineOtherOrigin(a, b string) bool {
	ma, _, okA := strings.Cut(a, "/")
	mb, _, okB := strings.Cut(b, "/")
	return okA && okB && ma != "" && ma == mb && a != b
}

func localOriginMachineID(a proto.UsageAccount) wireids.MachineID {
	if !a.Local || len(a.Sources) > 0 || a.Origin == "" {
		return ""
	}
	id, _, ok := strings.Cut(a.Origin, "/")
	if !ok || id == "" || strings.ContainsAny(id, ":#") {
		return ""
	}
	return wireids.MachineID(id)
}

func uniqueSortedMachineIDs(list []wireids.MachineID) []wireids.MachineID {
	if len(list) == 0 {
		return nil
	}
	out := slices.Clone(list)
	slices.Sort(out)
	out = slices.Compact(out)
	out = slices.DeleteFunc(out, func(id wireids.MachineID) bool { return id == "" })
	if len(out) == 0 {
		return nil
	}
	return out
}

// usageWindowModelKey normalizes a per-model window's scope for cross-machine deduplication and slot merging.
func usageWindowModelKey(provider, model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	if provider == antigravityUsageProvider {
		return proto.AntigravityModelScope(model)
	}
	return strings.ToLower(model)
}

type modelOnlySlot struct {
	scope   string
	minutes int
}

type modelOnlyInfo struct {
	index    int
	sample   proto.UsageAccount
	provider string
	local    bool
	ref      string
	origin   string
	resets   map[modelOnlySlot]int64
	multi    map[modelOnlySlot]bool
}

func buildModelOnlyInfo(index int, provider string, a proto.UsageAccount) (modelOnlyInfo, bool) {
	info := modelOnlyInfo{
		index:    index,
		sample:   a,
		provider: provider,
		local:    a.Local,
		ref:      a.Ref,
		origin:   a.Origin,
		resets:   make(map[modelOnlySlot]int64, len(a.Windows)),
	}
	for _, w := range a.Windows {
		if w.ResetsAt == nil {
			continue
		}
		scope := usageWindowModelKey(provider, w.Model)
		if provider == antigravityUsageProvider {
			scope = a.AntigravityQuotaScope(w)
		}
		slot := modelOnlySlot{scope: scope, minutes: w.WindowMinutes}
		ts := w.ResetsAt.Unix()
		if prev, exists := info.resets[slot]; exists && prev != ts {
			if info.multi == nil {
				info.multi = map[modelOnlySlot]bool{}
			}
			info.multi[slot] = true
		} else {
			info.resets[slot] = ts
		}
	}
	return info, len(info.resets) > 0
}

// antigravityMemberIdentityConflict reports whether two samples cannot belong to the same account based on
// explicit identity, gateway source ref, or distinct local origins on the same machine without a matching
// account key or explicit Antigravity identity. Unlike modelOnlyConflict, it never inspects window reset times,
// so superseded keyed snapshots still enforce same-machine and identity isolation.
func antigravityMemberIdentityConflict(a, b proto.UsageAccount) bool {
	if sameProviderAccountConflict(a, b) {
		return true
	}
	if a.Ref != "" && b.Ref != "" && sameSourceOtherAccount(a.Ref, b.Ref) {
		return true
	}
	if a.Local && b.Local && a.Origin != "" && b.Origin != "" && sameMachineOtherOrigin(a.Origin, b.Origin) &&
		(a.CodexAccountKey == "" || a.CodexAccountKey != b.CodexAccountKey) &&
		!sameAntigravityAccountIdentity(a, b) {
		return true
	}
	return false
}

func modelOnlyConflict(a, b modelOnlyInfo) bool {
	if antigravityMemberIdentityConflict(a.sample, b.sample) {
		return true
	}
	for slot, ra := range a.resets {
		rb, ok := b.resets[slot]
		if !ok {
			continue
		}
		if ra != rb || a.multi[slot] || b.multi[slot] {
			return true
		}
	}
	return false
}

func modelOnlyComponentConflict(live []proto.UsageAccount, a, b int, find func(int) int) bool {
	rootA, rootB := find(a), find(b)
	if rootA == rootB {
		return false
	}
	for mi := range live {
		if find(mi) != rootA {
			continue
		}
		sa := live[mi]
		for mj := range live {
			if find(mj) != rootB {
				continue
			}
			if antigravityMemberIdentityConflict(sa, live[mj]) {
				return true
			}
		}
	}
	return false
}

// mergeTolerantPlanAccounts merges non-Codex, non-Antigravity plan-window components (such as Claude CLI and stream
// readings) whose reset timestamps differ only by sub-minute jitter (within usagePassResetTolerance, 60s). Merging
// requires at least one shared plan window within tolerance, agreement across every comparable window, no identity or
// gateway-ref conflict, and no ambiguity with distinct identified accounts.
func mergeTolerantPlanAccounts(
	live []proto.UsageAccount,
	refs map[int][]string,
	compMembers map[int][]int,
	parent []int,
	find func(int) int,
	isUnnamedSample func(proto.UsageAccount) bool,
) {
	type modelSlot struct {
		minutes int
		model   string
	}
	type compInfo struct {
		root     int
		provider string
		named    bool
		plan     map[int]time.Time
		model    map[modelSlot]time.Time
	}
	roots := make([]int, 0, len(compMembers))
	for r := range compMembers {
		roots = append(roots, r)
	}
	slices.Sort(roots)

	comps := make([]compInfo, 0, len(roots))
	for _, r := range roots {
		members := compMembers[r]
		if len(members) == 0 {
			continue
		}
		provider := canonicalUsageProvider(live[members[0]].Provider)
		if provider == "" || provider == "codex" || provider == antigravityUsageProvider {
			continue
		}
		eligible := true
		named := false
		for _, mi := range members {
			a := live[mi]
			if canonicalUsageProvider(a.Provider) != provider || isBalanceSample(a) || (a.Details != nil && a.Details.Email == "") {
				eligible = false
				break
			}
			if !isUnnamedSample(a) {
				named = true
			}
		}
		if !eligible {
			continue
		}
		ordered := slices.Clone(members)
		sort.SliceStable(ordered, func(i, j int) bool {
			ai, aj := live[ordered[i]], live[ordered[j]]
			if !ai.SampledAt.Equal(aj.SampledAt) {
				return ai.SampledAt.After(aj.SampledAt)
			}
			return ordered[i] < ordered[j]
		})
		plan := map[int]time.Time{}
		model := map[modelSlot]time.Time{}
		for _, mi := range ordered {
			for _, w := range live[mi].Windows {
				if w.ResetsAt == nil {
					continue
				}
				if strings.TrimSpace(w.Model) == "" {
					if _, ok := plan[w.WindowMinutes]; !ok {
						plan[w.WindowMinutes] = *w.ResetsAt
					}
				} else {
					s := modelSlot{w.WindowMinutes, usageWindowModelKey(provider, w.Model)}
					if _, ok := model[s]; !ok {
						model[s] = *w.ResetsAt
					}
				}
			}
		}
		if len(plan) == 0 {
			continue
		}
		comps = append(comps, compInfo{root: r, provider: provider, named: named, plan: plan, model: model})
	}
	if len(comps) < 2 {
		return
	}

	pairConflict := func(u, v int) bool {
		cu, cv := comps[u], comps[v]
		if cu.provider != cv.provider {
			return true
		}
		for _, aRef := range refs[cu.root] {
			for _, bRef := range refs[cv.root] {
				if sameSourceOtherAccount(aRef, bRef) {
					return true
				}
			}
		}
		for _, mi := range compMembers[cu.root] {
			for _, mj := range compMembers[cv.root] {
				if sameProviderAccountConflict(live[mi], live[mj]) {
					return true
				}
			}
		}
		for minutes, ru := range cu.plan {
			if rv, ok := cv.plan[minutes]; ok && !withinPassResetTolerance(ru, rv) {
				return true
			}
		}
		for s, ru := range cu.model {
			if rv, ok := cv.model[s]; ok && !withinPassResetTolerance(ru, rv) {
				return true
			}
		}
		return false
	}

	// An unnamed component whose plan window lands within tolerance of two mutually conflicting identified accounts
	// cannot say which of them it is, so it may only group with other unnamed components.
	ambiguousNamed := make([]bool, len(comps))
	for u, cu := range comps {
		if cu.named {
			continue
		}
		for minutes, ru := range cu.plan {
			var hits []int
			for n, cn := range comps {
				if !cn.named || cn.provider != cu.provider {
					continue
				}
				if rn, ok := cn.plan[minutes]; ok && withinPassResetTolerance(ru, rn) {
					hits = append(hits, n)
				}
			}
			for i := 0; i < len(hits) && !ambiguousNamed[u]; i++ {
				for j := i + 1; j < len(hits); j++ {
					if pairConflict(hits[i], hits[j]) {
						ambiguousNamed[u] = true
						break
					}
				}
			}
			if ambiguousNamed[u] {
				break
			}
		}
	}

	adj := make([]map[int]struct{}, len(comps))
	addEdge := func(u, v int) {
		if adj[u] == nil {
			adj[u] = map[int]struct{}{}
		}
		if adj[v] == nil {
			adj[v] = map[int]struct{}{}
		}
		adj[u][v] = struct{}{}
		adj[v][u] = struct{}{}
	}
	for u := range comps {
		for v := u + 1; v < len(comps); v++ {
			if comps[u].provider != comps[v].provider {
				continue
			}
			if (!comps[u].named && comps[v].named && ambiguousNamed[u]) ||
				(comps[u].named && !comps[v].named && ambiguousNamed[v]) {
				continue
			}
			if pairConflict(u, v) {
				continue
			}
			sharedPlan := false
			for minutes := range comps[u].plan {
				if _, ok := comps[v].plan[minutes]; ok {
					sharedPlan = true
					break
				}
			}
			if sharedPlan {
				addEdge(u, v)
			}
		}
	}

	ambiguous := make([]bool, len(comps))
	for u, neighbors := range adj {
		if len(neighbors) < 2 {
			continue
		}
		list := make([]int, 0, len(neighbors))
		for v := range neighbors {
			list = append(list, v)
		}
		slices.Sort(list)
		for i := 0; i < len(list) && !ambiguous[u]; i++ {
			for j := i + 1; j < len(list); j++ {
				if pairConflict(list[i], list[j]) {
					ambiguous[u] = true
					break
				}
			}
		}
	}

	visited := make([]bool, len(comps))
	for start := range comps {
		if visited[start] || ambiguous[start] || len(adj[start]) == 0 {
			continue
		}
		visited[start] = true
		comp := []int{start}
		for head := 0; head < len(comp); head++ {
			u := comp[head]
			neighbors := make([]int, 0, len(adj[u]))
			for v := range adj[u] {
				neighbors = append(neighbors, v)
			}
			slices.Sort(neighbors)
			for _, v := range neighbors {
				if visited[v] || ambiguous[v] {
					continue
				}
				visited[v] = true
				comp = append(comp, v)
			}
		}
		if len(comp) < 2 {
			continue
		}
		conflict := false
		for i := 0; i < len(comp) && !conflict; i++ {
			for j := i + 1; j < len(comp); j++ {
				if pairConflict(comp[i], comp[j]) {
					conflict = true
					break
				}
			}
		}
		if conflict {
			continue
		}
		root := find(comps[comp[0]].root)
		for _, member := range comp[1:] {
			other := find(comps[member].root)
			if other == root {
				continue
			}
			parent[other] = root
			refs[root] = append(refs[root], refs[other]...)
			delete(refs, other)
			compMembers[root] = append(compMembers[root], compMembers[other]...)
			delete(compMembers, other)
		}
	}
}

// mergeModelOnlyAccounts groups model-only accounts (samples with no plan window) across distinct sources only when
// matches are unambiguous and every shared model-pool reset signature agrees. Any sample matching mutually conflicting
// candidates, or any component containing an internal conflict, conservatively stays separate instead of performing a
// first-hit union that could overwrite another account's healthy model pool.
func mergeModelOnlyAccounts(live []proto.UsageAccount, infos []modelOnlyInfo, parent []int, find func(int) int) {
	if len(infos) < 2 {
		return
	}
	pairConflict := func(u, v int) bool {
		return modelOnlyConflict(infos[u], infos[v]) || modelOnlyComponentConflict(live, infos[u].index, infos[v].index, find)
	}
	type winKey struct {
		provider string
		local    bool
		scope    string
		minutes  int
		resets   int64
	}
	byWindow := map[winKey][]int{}
	for idx, info := range infos {
		// Reconcile local and external Antigravity windows individually in the display response.
		localBucket := info.provider == antigravityUsageProvider && info.local
		for slot, resets := range info.resets {
			if info.multi[slot] {
				continue
			}
			k := winKey{provider: info.provider, local: localBucket, scope: slot.scope, minutes: slot.minutes, resets: resets}
			byWindow[k] = append(byWindow[k], idx)
		}
	}
	adj := make([]map[int]struct{}, len(infos))
	addEdge := func(u, v int) {
		if adj[u] == nil {
			adj[u] = map[int]struct{}{}
		}
		if adj[v] == nil {
			adj[v] = map[int]struct{}{}
		}
		adj[u][v] = struct{}{}
		adj[v][u] = struct{}{}
	}
	ambiguous := make([]bool, len(infos))
	isUnnamed := func(a proto.UsageAccount) bool {
		return a.CodexAccountKey == "" && antigravityAccountIdentity(a) == "" && usageDetailsEmail(a) == ""
	}
	for _, group := range byWindow {
		if len(group) < 2 {
			continue
		}
		sharedDistinctIdentity := false
		for a := 0; a < len(group) && !sharedDistinctIdentity; a++ {
			for b := a + 1; b < len(group); b++ {
				if sameProviderAccountConflict(infos[group[a]].sample, infos[group[b]].sample) {
					sharedDistinctIdentity = true
					break
				}
			}
		}
		if sharedDistinctIdentity {
			for _, u := range group {
				if isUnnamed(infos[u].sample) {
					ambiguous[u] = true
				}
			}
		}
		for a := 0; a < len(group); a++ {
			for b := a + 1; b < len(group); b++ {
				u, v := group[a], group[b]
				if _, exists := adj[u][v]; exists {
					continue
				}
				if !pairConflict(u, v) {
					addEdge(u, v)
				}
			}
		}
	}
	for u, neighbors := range adj {
		if len(neighbors) < 2 {
			continue
		}
		list := make([]int, 0, len(neighbors))
		for v := range neighbors {
			list = append(list, v)
		}
		for i := 0; i < len(list) && !ambiguous[u]; i++ {
			for j := i + 1; j < len(list); j++ {
				if pairConflict(list[i], list[j]) {
					ambiguous[u] = true
					break
				}
			}
		}
	}
	visited := make([]bool, len(infos))
	for start := range infos {
		if visited[start] || ambiguous[start] || len(adj[start]) == 0 {
			continue
		}
		visited[start] = true
		comp := []int{start}
		for head := 0; head < len(comp); head++ {
			u := comp[head]
			for v := range adj[u] {
				if visited[v] || ambiguous[v] {
					continue
				}
				visited[v] = true
				comp = append(comp, v)
			}
		}
		if len(comp) < 2 {
			continue
		}
		conflict := false
		for i := 0; i < len(comp) && !conflict; i++ {
			for j := i + 1; j < len(comp); j++ {
				if pairConflict(comp[i], comp[j]) {
					conflict = true
					break
				}
			}
		}
		if conflict {
			continue
		}
		root := find(infos[comp[0]].index)
		for _, member := range comp[1:] {
			parent[find(infos[member].index)] = root
		}
	}
}

// mergeIdenticalAntigravityAccounts joins local Antigravity samples that explicitly identify the same
// signed-in account (matching AccountKey or signed-in email/name) even when every window is currently untouched (no
// ResetsAt yet), while refusing any union whose existing components conflict. Keys and member lists are sorted
// deterministically so merging never depends on map iteration or machine report order.
func mergeIdenticalAntigravityAccounts(live []proto.UsageAccount, parent []int, find func(int) int, isSuperseded func(int) bool) {
	byIdentity := map[string][]int{}
	for i, a := range live {
		if canonicalUsageProvider(a.Provider) != antigravityUsageProvider || !a.Local || len(a.Sources) > 0 {
			continue
		}
		if a.CodexAccountKey != "" {
			byIdentity["key:"+a.CodexAccountKey] = append(byIdentity["key:"+a.CodexAccountKey], i)
		}
		if id := antigravityAccountIdentity(a); id != "" {
			byIdentity["id:"+id] = append(byIdentity["id:"+id], i)
		}
	}
	keys := make([]string, 0, len(byIdentity))
	for k := range byIdentity {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		group := byIdentity[k]
		if len(group) < 2 {
			continue
		}
		sort.SliceStable(group, func(i, j int) bool {
			return antigravitySampleBefore(live[group[i]], live[group[j]])
		})
		for i := 1; i < len(group); i++ {
			left, right := find(group[0]), find(group[i])
			if left == right {
				continue
			}
			conflict := false
			for mi := range live {
				if find(mi) != left {
					continue
				}
				for mj := range live {
					if find(mj) != right {
						continue
					}
					if antigravityMemberIdentityConflict(live[mi], live[mj]) {
						conflict = true
						break
					}
					if isSuperseded != nil && (isSuperseded(mi) || isSuperseded(mj)) {
						continue
					}
					infoA, _ := buildModelOnlyInfo(mi, antigravityUsageProvider, live[mi])
					infoB, _ := buildModelOnlyInfo(mj, antigravityUsageProvider, live[mj])
					if modelOnlyConflict(infoA, infoB) {
						conflict = true
						break
					}
				}
				if conflict {
					break
				}
			}
			if !conflict {
				parent[right] = left
			}
		}
	}
}

// mostUsed is the used percentage of the account's fullest plan window: a per-model allowance that ran out is not the
// account running out, so model windows only count when the account has no plan window (as the clients' fullest).
func mostUsed(a proto.UsageAccount) float64 {
	var plan, model float64
	hasPlan := false
	for _, w := range a.Windows {
		if w.Model == "" {
			plan, hasPlan = max(plan, w.UsedPercent), true
		} else {
			model = max(model, w.UsedPercent)
		}
	}
	if hasPlan {
		return plan
	}
	return model
}

// firstOf is the smallest non-empty value of field among the samples of one account ("" when none has one).
func firstOf(members []proto.UsageAccount, field func(proto.UsageAccount) string) string {
	first := ""
	for _, m := range members {
		if v := field(m); v != "" && (first == "" || v < first) {
			first = v
		}
	}
	return first
}

func validLocalFileUsageSource(key string) bool {
	digest, ok := strings.CutPrefix(key, proto.LocalFileUsageSourcePrefix)
	return ok && len(digest) == sha256.Size*2 && strings.Trim(digest, "0123456789abcdef") == ""
}

func isLocalFileUsage(account proto.UsageAccount) bool {
	return account.Local && account.ReadingSource == proto.UsageReadingLocalFile
}

// usageAccountID assigns a stable, opaque row ID independent of quota window reset times whenever an account carries
// a stable identity (local file, balance, Codex account/source, gateway ref, collector email, node AccountKey,
// Antigravity identity, or local reporting origin). Only accounts with neither identity nor origin fall back to the
// longest plan window (#1904).
func usageAccountID(a proto.UsageAccount) string {
	if isLocalFileUsage(a) {
		digest := sha256.Sum256([]byte(a.Origin))
		return "local-file-" + hex.EncodeToString(digest[:])
	}
	if len(a.Windows) == 0 { // a balance-only row: the launcher, not a window, names it
		return usageRowID(a.Provider, "balance|"+cmp.Or(a.Ref, a.Name))
	}
	if a.Provider == "codex" {
		key := "codex|source|" + cmp.Or(a.Ref, a.Origin)
		if a.CodexAccountKey != "" {
			key = "codex|account|" + a.CodexAccountKey
		}
		return usageRowID(a.Provider, key)
	}
	provider := canonicalUsageProvider(a.Provider)
	switch {
	case a.Ref != "":
		return usageRowID(provider, provider+"|ref|"+a.Ref)
	case usageDetailsEmail(a) != "":
		return usageRowID(provider, provider+"|email|"+usageDetailsEmail(a))
	case a.CodexAccountKey != "":
		return usageRowID(provider, provider+"|account|"+a.CodexAccountKey)
	case antigravityAccountIdentity(a) != "":
		return usageRowID(provider, provider+"|identity|"+antigravityAccountIdentity(a))
	case a.Origin != "":
		return usageRowID(provider, provider+"|source|"+a.Origin)
	}
	w := a.Windows[len(a.Windows)-1]
	for i := len(a.Windows) - 1; i >= 0; i-- { // the longest window of the plan itself, not of one model
		if a.Windows[i].Model == "" {
			w = a.Windows[i]
			break
		}
	}
	var resets int64
	if w.ResetsAt != nil {
		resets = w.ResetsAt.Unix()
	}
	key := fmt.Sprintf("%s|%d|%d", a.Provider, w.WindowMinutes, resets)
	return usageRowID(a.Provider, key)
}

func usageRowID(provider, key string) string {
	sum := sha256.Sum256([]byte(key))
	return provider + "-" + hex.EncodeToString(sum[:4])
}

// usageWindowRoutes: GET /api/v1/usage/windows, the accounts' windows for the sidebar's usage bars. Read-only, from
// machines and gateways (docs/server/usage-windows.md); an empty list when no source has usage.
// (#2432: its own block so that merges with the other route blocks stay additive.)
//
// The usage dialog's two routes answer only a paired user device (the hub refuses anything else before relaying,
// hub/devices_routes.go): GET …/details is the same answer with the accounts local collectors named under the name and
// plan they reported, and POST …/refresh (Refresh now) asks every online computer again first and answers both.
func (d *Devices) usageWindowRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/usage/windows", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		hidden := d.usageGW.config().HiddenProviders
		writeJSON(w, d.usageAnswer(hideUsageProviders(d.usageWin.read(r.Context(), d.usageSources(), now), hidden), hidden, now))
	})
	api.HandleFunc(devicewire.UsageDetailsRoute, func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		hidden := d.usageGW.config().HiddenProviders
		w.Header().Set("Cache-Control", "private, no-store")
		shown := hideUsageProviders(d.usageWin.read(r.Context(), d.usageSources(), now), hidden)
		writeJSON(w, d.usageAnswer(usageAccountDetails(shown), hidden, now))
	})
	api.HandleFunc(devicewire.UsageRefreshRoute, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		accounts, err := d.usageWin.refreshNow(r.Context(), d.usageRefreshSources())
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		now := time.Now()
		hidden := d.usageGW.config().HiddenProviders
		shown := hideUsageProviders(accounts, hidden)
		out := d.usageAnswer(shown, hidden, now)
		out["details"] = d.usageAnswer(usageAccountDetails(shown), hidden, now)["accounts"]
		writeJSON(w, out)
	})
}

// usageAccountDetails is accounts for the paired device's dialog: an account a local collector named shows the email
// and plan it reported. A copy: the merged list stays as it is.
func usageAccountDetails(accounts []proto.UsageAccount) []proto.UsageAccount {
	out := slices.Clone(accounts)
	for i := range out {
		if d := out[i].Details; d != nil {
			out[i].AccountLabel = cmp.Or(d.Email, out[i].AccountLabel)
			if canonicalUsageProvider(out[i].Provider) == "claude" && len(out[i].Sources) == 0 {
				out[i].Plan = d.Plan
				words := strings.Fields(d.Plan)
				if len(words) > 0 && strings.EqualFold(words[0], "claude") {
					words = words[1:]
				}
				for j, word := range words {
					r, size := utf8.DecodeRuneInString(word)
					words[j] = string(unicode.ToUpper(r)) + word[size:]
				}
				out[i].Name = strings.TrimSpace("Claude " + strings.Join(words, " "))
			} else {
				out[i].Plan = cmp.Or(d.Plan, out[i].Plan)
			}
		}
	}
	return out
}

// usageDetailsEmail is the email a local collector reported for the sample's account, lower-cased; "" when none.
func usageDetailsEmail(a proto.UsageAccount) string {
	if a.Details == nil {
		return ""
	}
	return strings.ToLower(a.Details.Email)
}

func normalizeUsageNodeLaunchers(raw []string) []string {
	var out []string
	for _, name := range raw {
		name = strings.TrimSpace(name)
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// usageMachineLaunchers extracts verified (machineID -> sorted launcher names) bindings from a merged account's
// local readings so clients can match per-launcher Antigravity quota when multiple local accounts exist on one machine.
func usageMachineLaunchers(readings []proto.UsageAccount) map[string][]string {
	var byMachine map[string][]string
	add := func(machineID, launcher string) {
		machineID = strings.TrimSpace(machineID)
		launcher = strings.TrimSpace(launcher)
		if machineID == "" || launcher == "" {
			return
		}
		if byMachine == nil {
			byMachine = map[string][]string{}
		}
		if !slices.Contains(byMachine[machineID], launcher) {
			byMachine[machineID] = append(byMachine[machineID], launcher)
		}
	}
	for _, r := range readings {
		if len(r.MachineLaunchers) > 0 {
			for machineID, launchers := range r.MachineLaunchers {
				for _, launcher := range launchers {
					add(machineID, launcher)
				}
			}
			continue
		}
		// Fallback for older nodes that do not populate UsageNodeAccount.Launchers yet.
		machineID, key, ok := strings.Cut(r.Origin, "/source/")
		if !ok || machineID == "" || key == "" {
			continue
		}
		if strings.HasPrefix(key, "runtime:") && r.CodexAccountKey != "" {
			key = strings.TrimSuffix(key, ":"+r.CodexAccountKey)
		}
		if key == "runtime:agy" {
			add(machineID, "agy")
		} else if profile, ok := strings.CutPrefix(key, "agy-profile:"); ok && profile != "" {
			add(machineID, "agy@"+profile)
		}
	}
	for machineID := range byMachine {
		slices.Sort(byMachine[machineID])
	}
	return byMachine
}

func publicUsageAccounts(accounts []proto.UsageAccount) []proto.UsageAccount {
	if len(accounts) == 0 {
		return accounts
	}
	out := slices.Clone(accounts)
	for i := range out {
		out[i].MachineLaunchers = usageMachineLaunchers(out[i].LocalReadings)
		if out[i].ReadingSource == proto.UsageReadingLocalFile {
			out[i].ReadingSource = "" // The file source marker is only used by the node and manager.
		}
	}
	return out
}

// usageWindowsAnswer is the body of GET /api/v1/usage/windows. hidden_providers (#13179) names the providers the owner
// left out of the bars, so a client does not list them some other way (the web's "not connected" rows); it is left
// out when nothing is hidden, so the answer is what it was before.
func usageWindowsAnswer(accounts []proto.UsageAccount, hidden []string, now time.Time) map[string]any {
	if accounts == nil {
		accounts = []proto.UsageAccount{}
	}
	// can_refresh announces Refresh now (POST /api/v1/usage/windows/refresh): a manager from before it says nothing.
	out := map[string]any{"accounts": publicUsageAccounts(reconcileAntigravityUsage(accounts, now)), "checked_at": now.UTC(), "can_refresh": true}
	if len(hidden) > 0 {
		out["hidden_providers"] = hidden
	}
	return out
}

// hideUsageProviders drops the accounts of the providers the owner chose to hide from the usage bars (#11753). It
// works on the answer, not on the poll: the scheduler's capacity view reads the same poll and keeps counting them.
func hideUsageProviders(in []proto.UsageAccount, hidden []string) []proto.UsageAccount {
	if len(hidden) == 0 || len(in) == 0 {
		return in
	}
	out := make([]proto.UsageAccount, 0, len(in))
	for _, a := range in {
		provider := canonicalUsageProvider(a.Provider)
		if !slices.ContainsFunc(hidden, func(p string) bool { return canonicalUsageProvider(p) == provider }) {
			out = append(out, a)
		}
	}
	return out
}
