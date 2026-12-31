package models

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ---- checking ----

// allowAgyEarlyProbeKey preserves the node-reconnect lifecycle exception: a reconnect may verify a possibly
// changed account before the ordinary model reset deadline. User-initiated whole-channel retests do not set it.
type allowAgyEarlyProbeKey struct{}

// ProbeLauncherHealth runs launchers.check for launcher on machine; false when the machine could not be asked (no result).
func (c *Component) ProbeLauncherHealth(ctx context.Context, machine, launcher string, requested ...string) (HealthResult, bool) {
	if proto.IsExternalLauncher(launcher) || c.LauncherScopeErr(ctx, machine, launcher) != nil {
		return HealthResult{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, HealthCheckTimeout)
	defer cancel()
	observed, _ := c.LauncherHealth(ctx, machine, launcher)
	params := map[string]any{"name": launcher}
	if ctx.Value(manualQuotaProbeKey{}) == true {
		params["refresh_quota"] = true
	}
	if len(requested) > 0 && requested[0] != "" {
		params["model"] = requested[0]
	} else if observed.AgyQuota() {
		if model, due := observed.AgyQuotaProbe(time.Now()); model != "" {
			switch {
			case due || ctx.Value(allowAgyEarlyProbeKey{}) == true:
				params["model"] = model
			default:
				observed = c.refreshAgyAccountBeforeQuotaDeferral(ctx, machine, launcher, observed)
				if !observed.AgyQuota() || observed.State == HealthOK {
					// The fresh launcher listing found an account switch and dropped the old account's limits.
					// Probe the channel normally so the new account can recover immediately.
					break
				}
				if safe := c.agyUnaffectedProbeModel(ctx, machine, launcher, observed); safe != "" {
					params["model"] = safe
				} else {
					// A whole-channel retest must not spend the limited model's request before its reset and count
					// the inevitable 429 as another channel failure. Explicit model probes and the quota route do
					// not take this branch. RecordHealth preserves the observed evidence for this no-request result.
					return HealthResult{quotaDeferred: true, Observed: &observed, Model: observed.Model, Agent: observed.Agent}, true
				}
			}
		}
	} else if observed.Kind == ErrKindUsageLimit && observed.Unusable() {
		if models := observed.LimitFamilies(); len(models) > 0 {
			params["model"] = strings.TrimPrefix(models[0], "model:") // one known family or exact model per probe
		}
	}
	var res proto.LauncherCheck
	if err := c.host.Call(ctx, machine, assistantwire.DeviceLaunchersCheck, params, &res); err != nil {
		c.host.Logf("launcher health: check %s on %s: %v", launcher, machine, err)
		return HealthResult{}, false
	}
	res.FailOnCLIError() // a node from before #18444 passes a check answered with the CLI's quota line
	if !res.OK && res.Model == "" && ClassifyLauncherError(res.Error) == ErrKindUsageLimit {
		res.Model, _ = params["model"].(string)
	}
	if res.Agent == "" {
		res.Agent = observed.Agent
	}
	if res.OK && res.QuotaScope == "" {
		observedScope := observed.QuotaScope
		if len(observed.Endpoints) > 1 {
			observedScope = ""
		}
		res.QuotaScope = c.probeFallbackQuotaScope(ctx, machine, launcher, observedScope)
	}
	return HealthResult{Ok: res.OK, NotLoggedIn: res.NotLoggedIn, quotaRefreshed: res.QuotaRefreshed, Agent: res.Agent, Model: res.Model, Scope: res.QuotaScope, Millis: res.Millis, Err: res.Error, Source: HealthSourceCheck, Observed: &observed}, true
}

// refreshAgyAccountBeforeQuotaDeferral pays for one zero-model launcher-list read before a whole-channel retest
// skips an unexpired limited model. The listing carries the current account scope and runs the existing switch
// cleanup. A cache/read failure leaves the observed quota record unchanged for the conservative no-probe path.
func (c *Component) refreshAgyAccountBeforeQuotaDeferral(ctx context.Context, machine, launcher string, observed LauncherHealth) LauncherHealth {
	if !observed.AgyQuota() || observed.State == HealthOK || proto.IsAgyAccountLauncher(launcher) && launcher != "agy" {
		return observed
	}
	if _, err := c.machineLauncherListing(WithLauncherRefresh(ctx), machine, ""); err != nil {
		return observed
	}
	if current, ok := c.LauncherHealth(ctx, machine, launcher); ok {
		return current
	}
	return observed
}

// HealthLaunchers are the launchers to check on machine: those it can start (its ~/.zshrc's, the managed ones) and
// the default one when it needs no inventory lookup (plain claude or an in-scope managed launcher,
// launcher_fit.go); not an API provider's. An explicit inventory is authoritative for plain Claude; an older
// node without a catalog still falls back to probing it. A runtime's launcher only when the main chat or Agents run on it (#10369):
// those are in whileFailing, checked only while their record on machine says they do not work, through the runtime's
// own launchers.check as the on-demand probe does. So a failure is rechecked and a pass clears it, but no runtime is
// asked to spend a request each interval, and the record a pass leaves stays while the machine lists the launcher.
func (c *Component) HealthLaunchers(ctx context.Context, machine string) (names []string, whileFailing map[string]bool, err error) {
	list, _, known, err := c.MachineLaunchersOn(ctx, machine, "")
	if err != nil {
		return nil, nil, err
	}
	names, whileFailing, _ = c.HealthLaunchersOf(ctx, machine, list, known)
	return names, whileFailing, nil
}

// HealthLaunchersOf is healthLaunchers from the machine's list as read; known says whether it is an authoritative
// catalog rather than an older node's fallback. Runtimes are all its runtimes' launchers.
func (c *Component) HealthLaunchersOf(ctx context.Context, machine string, list []proto.Launcher, known ...bool) (names []string, whileFailing map[string]bool, runtimes []string) {
	for _, l := range c.launchersWithinScope(ctx, machine, slices.Clone(list)) {
		if !c.IsDiscoveredAllowed(ctx, machine, l) {
			continue
		}
		switch {
		case StartableLauncher(l), l.Name == "claude" && l.Source == "builtin":
			names = append(names, l.Name)
		case runtimeLauncher(l), l.Source == "builtin" && l.Agent == "agy" && !proto.IsExternalLauncher(l.Name):
			// Built-in AGY aliases also need recovery, without probing healthy accounts each round.
			runtimes = append(runtimes, l.Name)
		}
	}
	d := c.StartLauncher(ctx, "")
	if !slices.Contains(names, d) && (d != "claude" || len(known) == 0 || !known[0]) {
		if agent, _ := c.LauncherWithoutInventory(ctx, machine, d); agent.Agent != "" {
			names = append(names, d)
		}
	}
	for _, name := range []string{c.host.LauncherNow(ctx), d} {
		if slices.Contains(runtimes, name) && !slices.Contains(names, name) {
			names = append(names, name)
			if whileFailing == nil {
				whileFailing = map[string]bool{}
			}
			whileFailing[name] = true
		}
	}
	// A quota failure must recover even when this runtime is not the current default.
	for _, name := range runtimes {
		if slices.Contains(names, name) {
			continue
		}
		if r, ok := c.LauncherHealth(ctx, machine, name); ok && r.Kind == ErrKindUsageLimit && r.State != HealthOK {
			names = append(names, name)
			if whileFailing == nil {
				whileFailing = map[string]bool{}
			}
			whileFailing[name] = true
		}
	}
	return names, whileFailing, runtimes
}

// runtimeLauncher: l is a runtime's launcher (DSH, Paseo, agy…: its source is the runtime's id), which the node checks
// through the runtime. Not the desktop apps' (their check runs no prompt and always fails) nor an external source's.
func runtimeLauncher(l proto.Launcher) bool {
	source := compat.Source(l.Source)
	return RuntimeSource(l.Source) && source != proto.SourceClaudeDesktop && source != codexAppSource &&
		source != proto.ExternalLauncherSource && !proto.IsExternalLauncher(l.Name)
}

// codexAppSource is the source of codex-app, a new chat in the Codex App (node/codexapp_new.go).
const codexAppSource = "codex_app"

// StartLauncher is the launcher a start with launcher runs: itself, else model settings › Agents', else claude.
func (c *Component) StartLauncher(ctx context.Context, launcher string) string {
	if launcher != "" {
		return launcher
	}
	if b, err := c.ResolveModel(ctx, AgentDefaultPurpose(ctx)); err == nil {
		if name, ok := strings.CutPrefix(b.Provider, "launcher."); ok && name != "" {
			return name
		}
	}
	return "claude"
}

const transientHealthRetry = 5 * time.Minute

// LimitContinueAfter is how long after a usage limit's reset the root continues the turn the limit stopped
// (limitwait's LimitContinueAfter) and the health check retries the launcher it found at its limit.
const LimitContinueAfter = time.Minute
const maxTransientHealthRetries = 3

type transientHealthMiss struct {
	Count int       `json:"count"`
	At    time.Time `json:"at"`
}

func transientHealthKind(kind string) bool {
	return kind == ErrKindOther || kind == ErrKindTimeout
}

// TransientRetryAt uses the persisted streak and latest evidence time. A blocked transient fault can still recover
// here, including when a repair agent is unavailable. A repair already in progress has its own recheck.
func (r LauncherHealth) TransientRetryAt(now time.Time, interval time.Duration) time.Time {
	if interval <= 0 || r.Fails < 1 || r.Fails > maxTransientHealthRetries || now.Sub(r.CheckedAt) >= HealthStale ||
		(r.State != HealthFailing && r.State != HealthBlocked) || !transientHealthKind(r.Kind) {
		return time.Time{}
	}
	miss := r.TransientMisses[r.Launcher]
	failures := r.Fails + max(0, min(miss.Count, maxTransientHealthRetries))
	if failures > maxTransientHealthRetries {
		return time.Time{}
	}
	lastAttempt := r.CheckedAt
	if miss.Count > 0 && miss.At.After(lastAttempt) {
		lastAttempt = miss.At
	}
	return lastAttempt.Add(min(interval, transientHealthRetry<<(failures-1)))
}

func (r LauncherHealth) quotaResetRetryAt() time.Time {
	if reset, ok := r.LimitReset(); ok && !r.AgyQuota() {
		at := reset.Add(LimitContinueAfter)
		if r.CheckedAt.Before(at) {
			return at
		}
	}
	return time.Time{}
}

// probeRecords yields the same endpoint views that checkMachine uses, since a channel's aggregate may describe a
// different endpoint from the one that needs a retry.
func (r LauncherHealth) probeRecords(yield func(LauncherHealth) bool) {
	if len(r.Endpoints) == 0 {
		yield(r)
		return
	}
	for _, ep := range r.Endpoints {
		if !yield(r.withEndpoint(ep, "")) {
			return
		}
	}
}

func (r LauncherHealth) automaticRecoveryDue(now time.Time, interval time.Duration) bool {
	for probe := range r.probeRecords {
		if probe.Kind == ErrKindUsageLimit && probe.State != HealthOK {
			return true // the machine check applies the quota cadence and model cooldowns
		}
		if retryDue(now, probe.TransientRetryAt(now, interval)) {
			return true
		}
	}
	return r.signInRecheckDue(now)
}

// signInRecheckDue: r is a native channel's not_logged_in record whose last check is healthNotLoggedInRecheck old. It
// is checked again whether launcher health is on or not (#24277): the node's sign-in pre-check answers a signed-out
// channel without a model request, and only a check brings the launcher back once its person signs in.
func (r LauncherHealth) signInRecheckDue(now time.Time) bool {
	return r.State == HealthNotLoggedIn && r.ChannelKind == proto.ChannelNative && now.Sub(r.CheckedAt) >= HealthNotLoggedInRecheck
}

func retryDue(now, at time.Time) bool {
	return !at.IsZero() && !now.Before(at)
}

func (c *Component) recordTransientHealthMiss(ctx context.Context, machine, launcher string, observed LauncherHealth) {
	target := c.ResolveHealthTarget(ctx, machine, launcher)
	b := &c.health
	b.Mu.Lock()
	defer b.Mu.Unlock()
	r, _ := b.RecordFor(machine, launcher, target)
	if r == nil || r.Rev != observed.Rev {
		return // a success or a different failure arrived while the probe was in flight
	}
	misses := maps.Clone(r.TransientMisses)
	if misses == nil {
		misses = make(map[string]transientHealthMiss)
	}
	miss := misses[observed.Launcher]
	misses[observed.Launcher] = transientHealthMiss{Count: miss.Count + 1, At: time.Now()}
	r.TransientMisses = misses
	c.healthSaveLocked(ctx)
	b.wakeForRecovery()
}

// HealthMachineConnected clears machine's cached online state and wakes HealthLoop when a non-OK health record
// is due for an online recheck, so fast node restarts (< HealthTick) trigger cameOnline recovery promptly.
func (c *Component) HealthMachineConnected(ctx context.Context, machine string) {
	id := cmp.Or(c.host.Canonical(machine), strings.TrimSpace(machine))
	if id == "" {
		return
	}
	b := &c.health
	b.Mu.Lock()
	c.HealthLoadLocked(ctx)
	delete(b.online, id)
	now := time.Now()
	for _, r := range b.Recs {
		if r != nil && r.Machine == id && r.State != HealthOK && !r.CheckedAt.IsZero() && now.Sub(r.CheckedAt) >= HealthOnlineRecheck {
			if b.reconnectPending == nil {
				b.reconnectPending = map[string]bool{}
			}
			b.reconnectPending[id] = true
			b.wakeForRecovery()
			break
		}
	}
	b.Mu.Unlock()
}

// HealthRound is one look at the machines: the launchers due on each reachable one are checked (each machine's one
// after another, the machines side by side), then repaired; the repair agents at work are followed. wait: return
// when it is all done (tests, a forced check), else it goes on in the background. The loop uses the same interval
// to schedule the next wake.
func (c *Component) HealthRound(ctx context.Context, wait bool) time.Duration {
	cfg := c.HealthConfig(ctx)
	c.pruneRemovedMachineHealthRecords(ctx)
	devices := c.host.DeviceList(ctx)
	b := &c.health
	var wg sync.WaitGroup
	round := time.Now()
	var scheduled time.Duration // machines started so far, times healthStagger: see healthStagger
	for _, d := range devices {
		b.Mu.Lock()
		c.HealthLoadLocked(ctx)
		cameOnline := d.Reachable && (!b.online[d.ID] || b.reconnectPending[d.ID])
		delete(b.reconnectPending, d.ID)
		b.online[d.ID] = d.Reachable
		busy := b.checking[d.ID]
		check := d.Reachable && !busy && cfg.on
		if d.Reachable && !busy && !cfg.on {
			for _, r := range b.Recs {
				if r.Machine == d.ID && r.automaticRecoveryDue(round, cfg.Interval) {
					check = true
					break
				}
			}
		}
		if check {
			b.checking[d.ID] = true
		}
		b.Mu.Unlock()
		if !check {
			continue
		}
		wg.Add(1)
		due := round.Add(scheduled) // an absolute time, so a goroutine that is scheduled late does not slip into the one before
		scheduled += HealthStagger
		go func() {
			defer wg.Done()
			defer func() {
				b.Mu.Lock()
				delete(b.checking, d.ID)
				b.Mu.Unlock()
			}()
			if left := time.Until(due); left > 0 { // not healthRound's wait: this goroutine only
				select {
				case <-ctx.Done():
					return
				case <-time.After(left):
				}
			}
			_, eligible := c.CheckMachine(ctx, d, cfg, cameOnline, "")
			if cfg.on {
				c.RepairMachine(ctx, d, cfg, eligible)
			}
		}()
	}
	b.Mu.Lock()
	clear(b.reconnectPending)
	b.Mu.Unlock()
	if wait {
		wg.Wait()
	}
	c.FollowRepairs(ctx, cfg)
	return cfg.Interval
}

// installedRuntimesOn returns the runtimes discovered on machine d from non-managed launchers and d.ClaudeVersion.
func installedRuntimesOn(d assistantwire.Device, list []proto.Launcher) map[string]bool {
	out := map[string]bool{}
	if strings.TrimSpace(d.ClaudeVersion) != "" {
		out["claude"] = true
	}
	for _, l := range list {
		if l.Source == "persona" || proto.IsExternalLauncher(l.Name) {
			continue
		}
		if rt := snapshotRuntime(l); rt != "" {
			out[rt] = true
		}
	}
	return out
}

// A named recovery check may revisit a hidden launcher whose configured start failed.
// Ordinary checks and automatic repair still use the visible list. Opt-in applies to both.
func (c *Component) withStartRecovery(ctx context.Context, machine, target string) context.Context {
	if target != "" && len(c.HiddenLaunchers(ctx)) > 0 {
		if rec, ok := c.LauncherHealth(ctx, machine, target); ok && rec.Source == HealthSourceStart && rec.Failing() {
			return withAddedUnhidden(ctx, rec.Launcher)
		}
	}
	return ctx
}

// CheckMachine checks machine d's launchers that are due (only: one by that name, at once); the records of launchers
// it no longer has go. It returns the results and the launchers in scope for this check.
func (c *Component) CheckMachine(ctx context.Context, d assistantwire.Device, cfg HealthConfig, cameOnline bool, only string) ([]LauncherHealth, []string) {
	// The lists leave out what the settings do not allow. One memo for them and for whether the settings were read: a
	// launcher that is missing because they were not is not gone.
	read := WithSettingsMemo(ctx)
	// Cleanup needs the full inventory. Hiding a launcher must not erase a start failure
	// or make the launcher eligible for additional probes and automatic repairs.
	hidden := c.HiddenLaunchers(read)
	inventory, hostRuntime, known, partial, err := c.machineLaunchersOn(WithUnhidden(read, hidden...), d.ID, "")
	if err != nil {
		c.host.Logf("launcher health: %s: launchers: %v", d.ID, err)
		return nil, nil
	}
	read = c.withStartRecovery(read, d.ID, only)
	rules, settingsKnown := c.readDiscoveredRules(read)
	list := inventory
	if len(rules.hidden) > 0 {
		list = slices.DeleteFunc(slices.Clone(inventory), func(l proto.Launcher) bool {
			return l.Source != "persona" && slices.Contains(rules.hidden, l.Name)
		})
	}
	installed := installedRuntimesOn(d, list)
	names, whileFailing, runtimes := c.HealthLaunchersOf(read, d.ID, list, known)
	// "Test again" of one runtime launcher the machine lists (#14534): a person asked for this check, so it runs
	// whatever the launcher's record says, though rounds check a runtime's launcher only as whileFailing allows.
	asked := only != "" && slices.Contains(runtimes, only)
	// When login-shell discovery returned a partial list, missing launchers keep their health records; an explicit
	// "Test again" for one of those retained launchers still probes it without accepting unknown names.
	if !asked && partial && !hostRuntime && only != "" && !slices.Contains(names, only) &&
		c.canProbeRetainedOnPartialList(read, d.ID, only, list, rules) {
		asked = true
	}
	if asked && !slices.Contains(names, only) {
		names = append(names, only)
	}
	eligible := names
	if only == "" && cfg.Interval > 0 {
		// A runtime outside the usual scans gets only its due recovery probes, without entering automatic repair.
		for _, name := range runtimes {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	// A record goes with its launcher: one the machine no longer lists, not one this run merely does not check (a
	// runtime's launcher nobody runs on keeps the record a failed start left, #14534). When the node returned a partial
	// list (login-shell discovery did not complete), missing launchers are not gone and keep their health records.
	if settingsKnown && !partial {
		listed := slices.Clone(names)
		for _, l := range inventory {
			listed = append(listed, l.Name)
		}
		b := &c.health
		b.Mu.Lock()
		c.HealthLoadLocked(ctx)
		removed := false
		for key, r := range b.Recs {
			if r.Machine != d.ID {
				continue
			}
			if len(r.Endpoints) > 0 {
				var kept, dropped []assistantwire.EndpointHealth
				for _, ep := range r.Endpoints {
					name := ep.Launcher
					if name == "" && len(r.Endpoints) == 1 {
						name = r.Launcher
					}
					if name != "" && slices.Contains(listed, name) {
						kept = append(kept, ep)
					} else {
						dropped = append(dropped, ep)
					}
				}
				if len(kept) == 0 {
					delete(b.Recs, key)
					delete(b.RecheckAt, key)
					b.deleteRecheckAtLocked(d.ID, r.Launcher)
					for _, ep := range dropped {
						if ep.Launcher != "" {
							b.deleteRecheckAtLocked(d.ID, ep.Launcher)
						}
					}
					removed = true
					continue
				}
				if len(dropped) > 0 {
					r.replaceEndpoints(kept)
					if len(r.TransientMisses) > 0 {
						r.TransientMisses = maps.Clone(r.TransientMisses)
					}
					for _, ep := range dropped {
						if ep.Launcher != "" {
							b.deleteRecheckAtLocked(d.ID, ep.Launcher)
							delete(r.TransientMisses, ep.Launcher)
						}
					}
					if len(r.TransientMisses) == 0 {
						r.TransientMisses = nil
					}
					if !slices.ContainsFunc(kept, func(ep assistantwire.EndpointHealth) bool {
						return ep.Kind == assistantwire.LauncherErrorKind(ErrKindUsageLimit)
					}) {
						r.ResetsAt, r.LimitModels, r.LimitResets = nil, nil, nil
					}
					aggregateEndpoints(r, cmp.Or(kept[0].Launcher, r.Launcher))
					b.rev++
					r.Rev = b.rev
					removed = true
				}
				continue
			}
			if !slices.Contains(listed, r.Launcher) {
				delete(b.Recs, key)
				delete(b.RecheckAt, key)
				b.deleteRecheckAtLocked(d.ID, r.Launcher)
				removed = true
			}
		}
		if removed {
			c.healthSaveLocked(ctx)
		}
		b.Mu.Unlock()
	}
	var out []LauncherHealth
	for i, name := range names {
		if ctx.Err() != nil {
			break
		}
		if only != "" && name != only {
			continue
		}
		// For multi-protocol managed channels, probe only protocols whose runtime is actually installed on this machine.
		if only == "" && len(installed) > 0 {
			if target := c.ResolveHealthTarget(ctx, d.ID, name); target.multiProto && target.runtime != "" && !installed[target.runtime] {
				continue
			}
		}
		r, ok := c.LauncherHealth(ctx, d.ID, name)
		now := time.Now()
		recoverQuota := ok && r.Kind == ErrKindUsageLimit && r.State != HealthOK
		retryAt := r.TransientRetryAt(now, cfg.Interval)
		recoverTransient := retryDue(now, retryAt)
		recoverSignIn := ok && r.signInRecheckDue(now)
		if (i >= len(eligible) || !cfg.on && cfg.Interval > 0) && !recoverQuota && !recoverTransient && !recoverSignIn {
			continue // Recovery-only checks need a current quota fault, a due transient retry or a signed-out channel.
		}
		if whileFailing[name] && !(ok && (r.UnusableForDispatch() || r.State == HealthNotLoggedIn)) && !recoverQuota && !(asked && name == only) {
			continue // a runtime's launcher that works, or was never seen failing here: nothing to recheck (#10369)
		}
		since := now.Sub(r.CheckedAt)
		if only == "" && cfg.Interval > 0 && recoverQuota && r.AgyQuota() {
			if _, due := r.AgyQuotaProbe(now); !due && !(cameOnline && since >= HealthOnlineRecheck) {
				continue
			}
		} else if only == "" {
			interval := cfg.Interval
			if recoverQuota && interval > HealthQuotaRecheck {
				interval = HealthQuotaRecheck
			}
			// A reset is an estimate, not proof that the account is still exhausted. Recheck known
			// failures periodically before it; the first round after it is due regardless of interval.
			switch {
			case !retryAt.IsZero():
				if !recoverTransient && !(cameOnline && since >= HealthOnlineRecheck) {
					continue
				}
			case ok && r.State == HealthNotLoggedIn:
				if since < HealthNotLoggedInRecheck {
					continue
				}
			case ok && since < interval && !retryDue(now, r.quotaResetRetryAt()) && !(cameOnline && since >= HealthOnlineRecheck):
				continue
			}
			if ok && (r.Kind == ErrKindNotInTerminal || r.Kind == ErrKindTerminalReview) && r.Failing() {
				continue // the login shell's check cannot tell (recordHealth): it waits for a start, or goes stale
			}
		}
		probeCtx := ctx
		if cameOnline && since >= HealthOnlineRecheck {
			probeCtx = context.WithValue(probeCtx, allowAgyEarlyProbeKey{}, true)
		}
		if res, ok := c.probeLauncherWithRetry(probeCtx, d.ID, name); ok {
			if current, deferred, found := c.replayDeferredQuotaHealth(ctx, d.ID, name, res); deferred {
				if found {
					out = append(out, current)
				}
				continue
			}
			out = append(out, c.RecordHealth(ctx, d.ID, name, res))
		} else if only == "" && recoverTransient && ctx.Err() == nil {
			c.recordTransientHealthMiss(ctx, d.ID, name, r)
		}
	}
	return out, eligible
}

// checkMachineChannel runs an on-demand health check for one channel (or all channels when channel is "") on machine d,
// probing only installed runtimes' protocols for multi-protocol managed channels and returning deduplicated channel records.
func (c *Component) checkMachineChannel(ctx context.Context, d assistantwire.Device, cfg HealthConfig, channel string) []LauncherHealth {
	if channel == "" {
		records, _ := c.CheckMachine(ctx, d, cfg, false, "")
		return dedupeHealthRecords(records)
	}
	read := c.withStartRecovery(WithSettingsMemo(ctx), d.ID, channel)
	rules, _ := c.readDiscoveredRules(read)
	list, hostRuntime, known, partial, err := c.machineLaunchersOn(read, d.ID, "")
	if err != nil {
		c.host.Logf("launcher health: %s: launchers: %v", d.ID, err)
		return nil
	}
	installed := installedRuntimesOn(d, list)
	names, _, runtimes := c.HealthLaunchersOf(read, d.ID, list, known)
	candidates := slices.Clone(names)
	for _, rt := range runtimes {
		if !slices.Contains(candidates, rt) {
			candidates = append(candidates, rt)
		}
	}
	var matched []string
	for _, name := range candidates {
		target := c.ResolveHealthTarget(read, d.ID, name)
		if target.channel != channel && name != channel {
			continue
		}
		if target.multiProto && len(installed) > 0 && target.runtime != "" && !installed[target.runtime] {
			continue
		}
		matched = append(matched, name)
	}
	if partial && !hostRuntime && len(matched) == 0 {
		if name, ok := c.retainedPartialChannelLauncher(read, d.ID, channel, list, rules); ok {
			matched = append(matched, name)
		}
	}
	var out []LauncherHealth
	for _, name := range matched {
		if ctx.Err() != nil {
			break
		}
		if res, ok := c.probeLauncherWithRetry(ctx, d.ID, name); ok {
			if current, deferred, found := c.replayDeferredQuotaHealth(ctx, d.ID, name, res); deferred {
				if found {
					out = append(out, current)
				}
				continue
			}
			out = append(out, c.RecordHealth(ctx, d.ID, name, res))
		}
	}
	return dedupeHealthRecords(out)
}

// replayDeferredQuotaHealth reports whether no probe ran and returns the unchanged record for the API response.
func (c *Component) replayDeferredQuotaHealth(ctx context.Context, machine, launcher string, res HealthResult) (LauncherHealth, bool, bool) {
	if !res.quotaDeferred {
		return LauncherHealth{}, false, false
	}
	current, found := c.LauncherHealth(ctx, machine, launcher)
	return current, true, found
}

func isDesktopAppLauncherName(name string) bool {
	return name == ClaudeDesktopLauncher || name == "codex-app"
}

func (c *Component) canProbeRetainedOnPartialList(ctx context.Context, machine, name string, list []proto.Launcher, rules discoveredRules) bool {
	if name == "" || proto.IsExternalLauncher(name) || isDesktopAppLauncherName(name) {
		return false
	}
	if slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name }) {
		return false // present in the partial list and intentionally excluded from health checks
	}
	if _, managed := c.ManagedOn(ctx, machine, name); managed {
		return false // managed/local-registered launchers are populated independently of shell discovery
	}
	if slices.Contains(rules.hidden, name) {
		return false
	}
	rec, ok := c.LauncherHealth(ctx, machine, name)
	if !ok || rec.Machine != machine || rec.Launcher != name || rec.ChannelKind == proto.ChannelManaged {
		return false
	}
	return c.retainedPartialLauncherAllowed(machine, name, rec, rules)
}

func (c *Component) retainedPartialLauncherAllowed(machine, name string, rec LauncherHealth, rules discoveredRules) bool {
	for _, seen := range rules.seen[machine] {
		if seen.Name != name {
			continue
		}
		if !StartableLauncher(seen) && !runtimeLauncher(seen) && !(seen.Name == "claude" && seen.Source == "builtin") {
			return false
		}
		return c.isDiscoveredAllowedWith(machine, seen, rules.hidden, rules.optIn)
	}
	candidate := proto.Launcher{Name: name, Agent: rec.Agent}
	if c.isDiscoveredAllowedWith(machine, candidate, rules.hidden, rules.optIn) {
		return true
	}
	if rec.ChannelKind == "" || rec.ChannelKind == proto.ChannelExternalShell {
		candidate.Source = "path"
		return c.isDiscoveredAllowedWith(machine, candidate, rules.hidden, rules.optIn)
	}
	return false
}

func (c *Component) retainedPartialChannelLauncher(ctx context.Context, machine, channel string, list []proto.Launcher, rules discoveredRules) (string, bool) {
	if channel == "" {
		return "", false
	}
	rec, ok := c.LauncherHealth(ctx, machine, channel)
	if !ok || rec.Machine != machine || rec.Launcher == "" || (rec.Channel != channel && rec.Launcher != channel) {
		return "", false
	}
	if !c.canProbeRetainedOnPartialList(ctx, machine, rec.Launcher, list, rules) {
		return "", false
	}
	return rec.Launcher, true
}

func dedupeHealthRecords(in []LauncherHealth) []LauncherHealth {
	if len(in) <= 1 {
		return in
	}
	byKey := map[string]LauncherHealth{}
	order := make([]string, 0, len(in))
	for _, r := range in {
		k := ChannelHealthKey(r.Machine, cmp.Or(r.Channel, r.Launcher))
		if _, seen := byKey[k]; !seen {
			order = append(order, k)
		}
		byKey[k] = r
	}
	out := make([]LauncherHealth, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	return out
}

// probeLauncherWithRetry is probeLauncherHealth, asked once more right away when the first check timed out: only a
// second timeout in a row is recorded. A gateway can leave one request without a first token while the same account
// answers the others in seconds (2026-11-14: one shared account left a few percent of its requests silent for 90
// seconds and longer), and a single silent request would otherwise mark a working launcher failing until the next
// round, half an hour later. A fresh request is a new upstream stream and usually answers.
func (c *Component) probeLauncherWithRetry(ctx context.Context, machine, launcher string) (HealthResult, bool) {
	res, ok := c.ProbeLauncherHealth(ctx, machine, launcher)
	if !ok || res.quotaDeferred || res.Ok || ClassifyLauncherError(res.Err) != ErrKindTimeout || ctx.Err() != nil {
		return res, ok
	}
	c.host.Logf("launcher health: %s on %s timed out, checking once more: %s", launcher, machine, textfmt.Clip(textfmt.OneLine(res.Err), 200))
	if again, ok := c.ProbeLauncherHealth(ctx, machine, launcher); ok {
		return again, true
	}
	return res, true
}

// ---- picking a machine ----

// HealthyMachine is another reachable machine that runs launcher and whose check of it did not fail: one where it
// passed first, then one where it was never checked. Optional filters keep candidates that can host the work.
func (c *Component) HealthyMachine(ctx context.Context, launcher, except string, suitable ...func(assistantwire.Device) bool) (assistantwire.Device, bool) {
	if proto.IsAgyAccountLauncher(launcher) {
		return assistantwire.Device{}, false
	}
	best, rank := assistantwire.Device{}, 3
	for _, d := range c.host.DeviceList(ctx) {
		if d.ID == except {
			continue
		}
		c.host.PlacementCandidate(ctx, d.ID, nil)
		if !d.Reachable {
			c.host.PlacementHit(ctx, d.ID, "offline", nil)
			continue
		}
		r, ok := c.LauncherHealth(ctx, d.ID, launcher)
		n := 1
		switch {
		case ok && r.Unusable() && !r.AgyQuota():
			c.host.PlacementHit(ctx, d.ID, "launcher_unhealthy", i18n.Args{"kind": r.Kind})
			continue
		case ok && r.State == HealthOK:
			n = 0
		}
		c.host.PlacementCandidate(ctx, d.ID, &n)
		if n >= rank {
			continue
		}
		if !c.LauncherOn(ctx, d.ID, launcher) {
			c.host.PlacementHit(ctx, d.ID, "launcher_missing", nil)
			continue
		}
		if slices.ContainsFunc(suitable, func(accept func(assistantwire.Device) bool) bool { return !accept(d) }) {
			continue
		}
		best, rank = d, n
	}
	return best, rank < 3
}

// LauncherOn: machine has launcher, hidden from the pickers or not, as a start of the configured default takes it (#4659,
// #41754); managed launchers need to be in scope; a failed list says no.
func (c *Component) LauncherOn(ctx context.Context, machine, launcher string) bool {
	if proto.IsExternalLauncher(launcher) {
		return false // external targets are never automatic relocation candidates
	}
	if c.LauncherScopeErr(ctx, machine, launcher) != nil {
		return false
	}
	if launcher == "claude" || slices.ContainsFunc(c.StoredLaunchers(ctx), func(l StoredLauncher) bool {
		return l.Name == launcher && l.Kind != "api" && c.RegisteredOn(l, machine)
	}) {
		return true
	}
	cctx, cancel := context.WithTimeout(WithUnhidden(ctx, launcher), 10*time.Second)
	defer cancel()
	list, err := c.MachineLaunchers(cctx, machine)
	return err == nil && slices.ContainsFunc(list, func(l proto.Launcher) bool {
		return l.Name == launcher && l.Source != proto.ExternalLauncherSource && !proto.IsExternalLauncher(l.Name)
	})
}

// Rehome moves dir from one machine's home to another's (a path outside the home stays).
func Rehome(dir string, from, to assistantwire.Device) string {
	if from.Home == "" || to.Home == "" || from.Home == to.Home {
		return dir
	}
	if dir == from.Home {
		return to.Home
	}
	if rest, ok := strings.CutPrefix(dir, from.Home+"/"); ok {
		return path.Join(to.Home, rest)
	}
	return dir
}

// RecheckLauncherNow probes machine's launcher on the spot when its record says the launcher fails, so a fix since
// the last round (a CLI installed, a PATH corrected) clears the record and the start stays on the asked machine.
// A probe already running is joined; a probe within healthRecheckThrottle is not repeated (checked=false), and the
// caller keeps the usual reroute behavior. got=false means the machine could not be asked.
func (c *Component) RecheckLauncherNow(ctx context.Context, machine, launcher string) (res HealthResult, got, checked bool) {
	return c.RecheckLauncherIf(ctx, machine, launcher, HealthRecheckThrottle, nil)
}

// CanRecheckLauncher reports whether (machine, launcher) has an in-flight probe to join or is outside minGap.
func (c *Component) CanRecheckLauncher(ctx context.Context, machine, launcher string, minGap time.Duration) bool {
	b, key := &c.health, HealthKey(machine, launcher)
	b.Mu.Lock()
	defer b.Mu.Unlock()
	c.HealthLoadLocked(ctx)
	return b.Recheck[key] != nil || b.RecheckAt[key].IsZero() || time.Since(b.RecheckAt[key]) >= minGap
}

// RecheckLauncherIf runs or joins one on-demand probe when allow accepts the current record under lock and no probe
// ran within minGap; the probe's Observed snapshot is pinned to the claimed record so concurrent transitions win.
func (c *Component) RecheckLauncherIf(ctx context.Context, machine, launcher string, minGap time.Duration, allow func(LauncherHealth) bool) (res HealthResult, got, checked bool) {
	rc, run, observed := c.claimHealthRecheck(ctx, machine, launcher, minGap, allow)
	if rc == nil {
		return HealthResult{}, false, false
	}
	if run {
		c.runHealthRecheck(ctx, machine, launcher, rc, false, observed)
	}
	select {
	case <-rc.done:
		return rc.res, rc.got, true
	case <-ctx.Done():
		return HealthResult{}, false, false
	}
}

func modelRecheckKey(machine, launcher, matchedKey string) string {
	return HealthKey(machine, launcher) + "/" + matchedKey
}

func (b *healthBook) deleteRecheckAtLocked(machine, launcher string) {
	base := HealthKey(machine, launcher)
	delete(b.RecheckAt, base)
	prefix := base + "/model:"
	for k := range b.RecheckAt {
		if strings.HasPrefix(k, prefix) {
			delete(b.RecheckAt, k)
		}
	}
}

// recheckAgyModelQuotaNow runs or joins one single-flight on-demand probe for an active Antigravity
// per-model usage limit, respecting HealthRecheckThrottle per (machine, launcher, matchedKey).
func (c *Component) recheckAgyModelQuotaNow(ctx context.Context, machine, launcher, matchedKey, probeModel string) (res HealthResult, got, checked bool) {
	limitModel := strings.TrimPrefix(matchedKey, "model:")
	allow := func(cur LauncherHealth) bool {
		if !cur.AgyQuota() || cur.State == HealthOK {
			return false
		}
		if _, blocked := cur.AgyModelQuota(limitModel); !blocked {
			return false
		}
		return time.Since(cur.agyModelCooldown(matchedKey).CheckedAt) >= HealthRecheckThrottle
	}
	key := modelRecheckKey(machine, launcher, matchedKey)
	rc, run, observed := c.claimHealthRecheckKey(ctx, machine, launcher, key, HealthRecheckThrottle, allow)
	if rc == nil {
		return HealthResult{}, false, false
	}
	if run {
		c.runHealthRecheckKey(ctx, machine, launcher, key, rc, false, observed, probeModel)
	}
	select {
	case <-rc.done:
		return rc.res, rc.got, true
	case <-ctx.Done():
		return HealthResult{}, false, false
	}
}

// claimHealthRecheck reserves one probe for a failed start, detour, or conditional switch recheck.
func (c *Component) claimHealthRecheck(ctx context.Context, machine, launcher string, minGap time.Duration, allow func(LauncherHealth) bool) (rc *HealthRecheck, run bool, observed *LauncherHealth) {
	return c.claimHealthRecheckKey(ctx, machine, launcher, HealthKey(machine, launcher), minGap, allow)
}

func (c *Component) claimHealthRecheckKey(ctx context.Context, machine, launcher, key string, minGap time.Duration, allow func(LauncherHealth) bool) (rc *HealthRecheck, run bool, observed *LauncherHealth) {
	var target healthTarget
	if allow != nil {
		target = c.ResolveHealthTarget(ctx, machine, launcher)
	}
	b := &c.health
	b.Mu.Lock()
	defer b.Mu.Unlock()
	c.HealthLoadLocked(ctx)
	if allow != nil {
		raw, _ := b.RecordFor(machine, launcher, target)
		if raw == nil {
			return nil, false, nil
		}
		view, ok := projectEndpointHealth(*raw, target)
		if !ok || !allow(view) {
			return nil, false, nil
		}
		observed = &view
	}
	if rc := b.Recheck[key]; rc != nil {
		rc.Waiters++
		return rc, false, nil
	}
	if at := b.RecheckAt[key]; !at.IsZero() && time.Since(at) < minGap {
		return nil, false, nil
	}
	rc = &HealthRecheck{done: make(chan struct{})}
	b.Recheck[key], b.RecheckAt[key] = rc, time.Now()
	return rc, true, observed
}

// runHealthRecheck publishes the health result before releasing waiters.
func (c *Component) runHealthRecheck(ctx context.Context, machine, launcher string, rc *HealthRecheck, recordFailure bool, observed *LauncherHealth) {
	c.runHealthRecheckKey(ctx, machine, launcher, HealthKey(machine, launcher), rc, recordFailure, observed, "")
}

func (c *Component) runHealthRecheckKey(ctx context.Context, machine, launcher, key string, rc *HealthRecheck, recordFailure bool, observed *LauncherHealth, probeModel string) {
	defer func() {
		c.health.Mu.Lock()
		delete(c.health.Recheck, key)
		close(rc.done)
		c.health.Mu.Unlock()
	}()
	started := time.Now()
	if probeModel != "" {
		rc.res, rc.got = c.ProbeLauncherHealth(ctx, machine, launcher, probeModel)
	} else {
		rc.res, rc.got = c.ProbeLauncherHealth(ctx, machine, launcher)
	}
	result := "bad"
	if rc.got && rc.res.Ok {
		result = "ok"
	}
	c.host.Logf("launcher recheck: %s on %s: %d ms, %s", launcher, machine, time.Since(started).Milliseconds(), result)
	if rc.got && observed != nil {
		rc.res.Observed = observed
	}
	if rc.got && (rc.res.Ok || rc.res.NotLoggedIn || recordFailure || c.persistRecheckFailure(ctx, machine, launcher, rc.res.Err)) {
		c.RecordHealth(ctx, machine, launcher, rc.res)
	}
}

// LauncherUnusableNow is launcherUnusable after one on-the-spot probe of a failing record, for a start about to
// move or be refused because of it: the record can lag behind a fix, so a pass clears it and the start stays on the
// asked machine (#2018). A usage limit can be over before its reset, or with its reset unknown (#9386): it is probed
// too, once its evidence is healthRecheckThrottle old, and the claim's throttle spaces the probes after that. A
// terminal-shell failure cannot be settled by the probe's login shell; only a real start clears it.
func (c *Component) LauncherUnusableNow(ctx context.Context, machine, launcher string) (LauncherHealth, bool) {
	r, bad := c.LauncherUnusable(ctx, machine, launcher)
	if !bad || r.Kind == ErrKindNotInTerminal || r.Kind == ErrKindTerminalReview {
		return r, bad
	}
	if r.Kind == ErrKindUsageLimit && time.Since(r.CheckedAt) < HealthRecheckThrottle {
		return r, bad
	}
	c.RecheckLauncherNow(ctx, machine, launcher)
	// The shared follow-up may have finished between the first read and the throttled claim. Decide from its
	// published result, not the stale failure that led us here.
	return c.LauncherUnusable(ctx, machine, launcher)
}

// HealthDetour is where a start with launcher on machine m goes instead: another machine when its last check failed
// there and another has it healthy (moved), with a line saying so for whoever started it; no other: m, and the line
// says it may fail. A usage limit with a known reset says when that is, and a saturated account pool (capacity.go)
// adds the fleet-wide "no schedulable account" fact and its nearest recovery when the data is fresh.
func (c *Component) HealthDetour(ctx context.Context, m assistantwire.Device, launcher string, suitable ...func(assistantwire.Device) bool) (assistantwire.Device, string, bool) {
	if proto.IsAgyAccountLauncher(launcher) {
		return m, "", false
	}
	r, bad := c.LauncherUnusableNow(ctx, m.ID, launcher)
	if !bad {
		return m, "", false
	}
	c.host.PlacementHit(ctx, m.ID, "launcher_unhealthy", i18n.Args{"launcher": launcher, "kind": r.Kind})
	alt, moved := c.HealthyMachine(ctx, launcher, m.ID, suitable...)
	if moved {
		c.host.PlacementReason(ctx, "healthy_launcher")
	}
	// The pool is provider-level: resolve it once from the failed machine. Missing or stale data gives no note, and
	// a pool with any schedulable account stays quiet too. Read only after the on-the-spot recheck, since a passing
	// probe returns above without any detour line.
	poolNote := poolSuffix(c.CapacityNote(ctx, c.LauncherProvider(ctx, m.ID, launcher)))
	if note := r.resetNote(); note != "" {
		what := fmt.Sprintf("launcher %s is at its subscription usage limit on %s (%s)", launcher, m.ID, note)
		if moved {
			return alt, what + poolNote + fmt.Sprintf(", so this runs on %s instead", alt.ID), true
		}
		return m, what + poolNote + " and no other machine has it healthy; started there anyway", false
	}
	why := fmt.Sprintf("%s: %s", r.Kind, textfmt.Clip(r.Error, 160))
	if moved {
		return alt, fmt.Sprintf("launcher %s failed its health check on %s (%s), so this runs on %s instead%s", launcher, m.ID, why, alt.ID, poolNote), true
	}
	return m, fmt.Sprintf("launcher %s failed its last health check on %s (%s) and no other machine has it healthy; started there anyway%s", launcher, m.ID, why, poolNote), false
}

// HealthLines are agents_list's lines about the launchers that are actively failing (machine: only there).
// Neutral not_logged_in native channels are excluded. AGY model quotas are only partial limits, not whole-launcher
// outages, so they are listed separately with the affected models.
func (c *Component) HealthLines(ctx context.Context, machine string) string {
	var b strings.Builder
	var unavailable, modelQuota []LauncherHealth
	for _, r := range c.HealthRecords(ctx, "", machine) {
		if !r.Failing() {
			continue
		}
		if r.AgyQuota() {
			modelQuota = append(modelQuota, r)
		} else {
			unavailable = append(unavailable, r)
		}
	}
	for _, group := range []struct {
		header  string
		records []LauncherHealth
		partial bool
	}{
		{"Launchers that do not work now (agent_start / task_plan move off them):\n", unavailable, false},
		{"Launchers with model-specific usage limits (not whole-launcher outages; other models are not blocked by these records):\n", modelQuota, true},
	} {
		if len(group.records) == 0 {
			continue
		}
		b.WriteString(group.header)
		for _, r := range group.records {
			kind := r.Kind
			if group.partial {
				kind = "partial usage_limit"
			}
			fmt.Fprintf(&b, "- machine=%s launcher=%s · %s · %s: %s · checked %s", r.Machine, r.Launcher, r.State, kind, textfmt.Clip(r.Error, 200), textfmt.Ago(r.CheckedAt))
			if note := r.resetNote(); note != "" {
				b.WriteString(" · " + note)
			}
			if group.partial {
				models := make([]string, 0, len(r.LimitFamilies()))
				for _, model := range r.LimitFamilies() {
					model = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(model), "model:"))
					if model != "" {
						models = append(models, model)
					}
				}
				slices.Sort(models)
				models = slices.Compact(models)
				if len(models) == 0 {
					models = append(models, "unknown")
				}
				b.WriteString(" · limit_models=" + strings.Join(models, ","))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

// LauncherWithHealth is a launcher of the "New Agent" picker with how its last check went on that machine. Its
// display_name is the launcher's own (proto.Launcher.DisplayName): a runtime's name for its provider (#8261), which a
// Persona-managed provider's own name replaces (launcher_auto_name).
type LauncherWithHealth struct {
	assistantwire.ConfiguredLauncher
	Health                *launcherHealthView `json:"health,omitempty"`
	AuthStatus            string              `json:"auth_status,omitempty"`
	DefaultPermissionMode string              `json:"default_permission_mode,omitempty"`
}

type launcherHealthView struct {
	State     string     `json:"state"`
	Kind      string     `json:"kind,omitempty"`
	Error     string     `json:"error,omitempty"`
	CheckedAt time.Time  `json:"checked_at"`
	ResetsAt  *time.Time `json:"resets_at,omitempty"` // a usage limit's reset: unusable until then
}

// WithHealth puts machine's health records on its launchers (none: never checked) and leaves out the ones that do not
// work now. The launcher pickers list only what a start can use: a launcher whose latest check failed (failing,
// repairing or blocked within healthStale, a usage limit until its reset) is hidden until a check passes again. A
// launcher never checked stays: no result is not a failure, and launcher health is off unless the manager turns it on.
//
// Model-specific Antigravity quota records also stay listed; only their identified models are unavailable.
// Two stay listed with their record: a not_in_terminal launcher (its checks pass, only a real start clears it, and
// hiding it would leave no way to make that start) and keep, the launcher the configuration runs with no pick. That one
// will be used by the next start, so the form must be able to say why it may fail (clients mark the Default row and its
// line); hiding it would fail the start with no warning at all. Except when a sign-in check found keep signed out
// (SignedOut, #24277): nothing at the machine's form can fix that, so it is left out too, and New Agent's default
// becomes a signed-in launcher of its kind (SignedInDefaultHere).
func (c *Component) WithHealth(ctx context.Context, machine string, list []assistantwire.ConfiguredLauncher, keep string) (out []LauncherWithHealth, left []UnhealthyLauncher) {
	out = make([]LauncherWithHealth, 0, len(list))
	now := time.Now()
	for _, l := range list {
		v := LauncherWithHealth{ConfiguredLauncher: l}
		if r, ok := c.LauncherHealth(ctx, machine, l.Name); ok {
			if r.Unusable() && !r.AgyQuota() && r.Kind != ErrKindNotInTerminal && (l.Name != keep || r.SignedOut(now)) {
				left = append(left, UnhealthyLauncher{ConfiguredLauncher: l, Record: r})
				continue
			}
			if r.State == HealthOK || r.Unusable() { // not a failure too old to count
				v.Health = &launcherHealthView{State: r.State, Kind: r.Kind, Error: r.Error, CheckedAt: r.CheckedAt}
				if r.State == HealthNotLoggedIn {
					v.AuthStatus = assistantwire.LauncherAuthNotLoggedIn
				}
				if reset, limited := r.LimitReset(); limited {
					v.Health.ResetsAt = &reset
				}
			}
		}
		out = append(out, v)
	}
	return out, left
}

// SignedInStandIn is what a person's start that names no launcher runs on machine in place of its default name, when
// a sign-in check found name signed out there (#24277): the first launcher of list (machine's, as the picker or the
// start reads it) of name's kind of agent that is usable now. "": name is not signed out there, or nothing of its kind
// is left; the default then stays as it is, and a start of it is refused with the alternatives. The same answer is
// New Agent's default (the GET /machines/{mid}/launchers route) and the launcher of any start that names none
// (ResolveLaunch: New Agent, tasks, the assistant's agent_start), which says it ran this one instead and why: no
// launcher is swapped unsaid.
func (c *Component) SignedInStandIn(ctx context.Context, machine, name string, list []proto.Launcher) string {
	if proto.IsAgyAccountLauncher(name) {
		return ""
	}
	now := time.Now()
	signedOut := false
	if r, ok := c.LauncherHealth(ctx, machine, name); ok && r.SignedOut(now) {
		signedOut = true
	} else if e, ok := c.nativeAuth.getFresh(c.nativeAuthKeyFor(ctx, machine, name, ""), now); ok && e.state == assistantwire.LauncherAuthNotLoggedIn {
		signedOut = true
	}
	if name == "" || !signedOut {
		return ""
	}
	kind := ReplacementAgentKind(name, c.launcherKindOn(ctx, machine, name))
	if kind == "" {
		return ""
	}
	for _, l := range list {
		if l.Name == name || strings.HasPrefix(l.Name, "agy@") || !StartableLauncher(l) || l.RemoteAgent || ReplacementAgentKind(l.Name, cmp.Or(l.Agent, "claude")) != kind {
			continue
		}
		if r, ok := c.LauncherHealth(ctx, machine, l.Name); ok && r.Unusable() && (!r.AgyQuota() || c.AgyDefaultModelExhausted(ctx, machine, l.Name, r.Agent)) {
			continue
		}
		return l.Name
	}
	return ""
}

// SignedInSince reports whether launcher on machine is known to work after since: its latest record is a pass recorded
// at or after since (a round's or a Test's check; for a signed-out native channel the rounds check it whether launcher
// health is on or not, #24277). It tells a task whose start was refused as signed out (claude_not_logged_in,
// codex_not_logged_in) at since that starting it again can help now (#24265). No record, or an older one: false.
func (c *Component) SignedInSince(ctx context.Context, machine, launcher string, since time.Time) bool {
	r, ok := c.LauncherHealth(ctx, machine, launcher)
	return ok && r.State == HealthOK && !r.CheckedAt.Before(since)
}

// SignedInDefaultHere is New Agent's default on machine m when def, the default the configuration runs with no pick,
// is a launcher a sign-in check found signed out there: SignedInStandIn of shown (the picker's launchers), with its own
// model and effort, as the start runs it. def as it is otherwise.
func (c *Component) SignedInDefaultHere(ctx context.Context, m assistantwire.Device, def map[string]any, shown []LauncherWithHealth) map[string]any {
	name, _ := def["provider"].(string)
	here := make([]proto.Launcher, 0, len(shown))
	for _, l := range shown {
		p := l.Launcher
		p.Agent = cmp.Or(l.AgentType, l.Agent)
		here = append(here, p)
	}
	if to := c.SignedInStandIn(ctx, m.ID, name, here); to != "" {
		return launcherPickerBinding(assistantwire.ModelBinding{Provider: LauncherProvider(to)})
	}
	return def
}

// UnhealthyLauncher is a launcher withHealth left out of a picker, with the record that says why.
type UnhealthyLauncher struct {
	assistantwire.ConfiguredLauncher
	Record LauncherHealth `json:"-"`
}

// UnhealthyUnavailable lists the launchers withHealth left out as unavailable: listed off,
// with why in lang, rather than missing, so the person can tell a failing launcher from one the computer does not have.
// The reason is the failure's class on where, then the record's own line when it has one.
func UnhealthyUnavailable(lang i18n.Lang, where string, left []UnhealthyLauncher) []UnavailableLauncher {
	out := make([]UnavailableLauncher, 0, len(left))
	for _, l := range left {
		notLoggedIn := l.Record.State == HealthNotLoggedIn || l.Record.Kind == ErrKindNotLoggedIn
		reason := i18n.T(lang, UnhealthyReasonKey(l.Record.Kind), i18n.Args{"machine": where})
		if line := textfmt.Clip(textfmt.OneLine(l.Record.Error), unhealthyLineMax); line != "" && !(notLoggedIn && strings.EqualFold(line, "not logged in")) {
			reason = i18n.T(lang, "assistant-model_pick.unhealthy_with_error", i18n.Args{"reason": reason, "error": line})
		}
		v := UnavailableLauncher{Name: l.Name, DisplayName: l.DisplayName, Kind: "launcher",
			Agent: cmp.Or(l.AgentType, l.Agent), Code: UnavailableUnhealthy, Reason: reason, QuotaRoute: l.QuotaRoute}
		if notLoggedIn {
			v.AuthStatus = assistantwire.LauncherAuthNotLoggedIn
		}
		if reset, limited := l.Record.LimitReset(); limited {
			v.ResetsAt = &reset
		}
		out = append(out, v)
	}
	return out
}

// unhealthyLineMax bounds the record's line in a picker row's reason; the record keeps the whole of it.
const unhealthyLineMax = 160

var unhealthyReasonKeys = map[string]string{
	ErrKindAuth:           "assistant-model_pick.unhealthy_auth",
	ErrKindModelRoute:     "assistant-model_pick.unhealthy_model_route",
	ErrKindCLIOutdated:    "assistant-model_pick.unhealthy_cli_outdated",
	ErrKindTimeout:        "assistant-model_pick.unhealthy_timeout",
	ErrKindUsageLimit:     "assistant-model_pick.unhealthy_usage_limit",
	ErrKindUpstream:       "assistant-model_pick.unhealthy_upstream",
	ErrKindOnboarding:     "assistant-model_pick.unhealthy_onboarding",
	ErrKindTerminalReview: "assistant-model_pick.unhealthy_terminal_review",
	ErrKindNotLoggedIn:    "assistant-model_pick.unhealthy_not_logged_in",
}

// UnhealthyReasonKey is the catalog key that words a failure class in a picker row; an unknown class is "other".
func UnhealthyReasonKey(kind string) string {
	return cmp.Or(unhealthyReasonKeys[kind], "assistant-model_pick.unhealthy_other")
}
