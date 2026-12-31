package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ---- recording ----

var quotaResetDuration = lazyre.New(`(?i)\bresets in ([0-9]+(?:\.[0-9]+)?h(?:[0-9]+m)?(?:[0-9]+s)?|[0-9]+m(?:[0-9]+s)?|[0-9]+s)\b`)

var usageLimitModel = lazyre.New(`(?i)\b(opus|sonnet|haiku) limit\b`)

// limitFamilies are the model families whose own usage limit text names ("You've hit your Opus limit").
func limitFamilies(text string) []string {
	var out []string
	for _, m := range usageLimitModel.FindAllStringSubmatch(text, -1) {
		if f := strings.ToLower(m[1]); !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// limitFamiliesLeft are the families of a usage limit that an answer from model does not show over: a default
// model's answer says nothing of another family's quota.
func limitFamiliesLeft(families []string, model string) []string {
	return limitFamiliesLeftFor(families, model, nil)
}

func limitFamiliesLeftFor(families []string, model string, aliases []string) []string {
	words := strings.FieldsFunc(strings.ToLower(model), func(r rune) bool { return r < 'a' || r > 'z' })
	return slices.DeleteFunc(slices.Clone(families), func(f string) bool {
		if slices.Contains(words, f) {
			return true
		}
		if id, ok := strings.CutPrefix(f, "model:"); ok {
			if model != "" && strings.EqualFold(id, model) {
				return true
			}
			return slices.ContainsFunc(aliases, func(a string) bool { return a != "" && strings.EqualFold(id, a) })
		}
		return false
	})
}

// FoldLimit merges a usage limit on families (none: the limit names no family), resetting at reset when known, into
// dst's limit, never taking anything away: a family named adds to dst's and its reset only gets later; a family's
// unknown reset stays unknown, whatever another family's is; a limit naming no family makes the known resets no
// earlier. It says whether dst changed.
func FoldLimit(dst *LauncherHealth, families []string, reset *time.Time) (changed bool) {
	had, hadResets := dst.LimitFamilies(), dst.limitResets()
	have, resets, agg := slices.Clone(had), maps.Clone(hadResets), dst.ResetsAt
	switch {
	case len(families) == 0 && len(have) == 0:
		agg = laterReset(agg, reset)
	case len(families) == 0:
		for f, t := range resets {
			resets[f] = *laterReset(&t, reset)
		}
	default:
		if len(have) == 0 && reset != nil {
			reset = laterReset(reset, dst.ResetsAt) // the limit that named no family holds until its own reset too
		}
		for _, f := range families {
			if !slices.Contains(have, f) {
				have = append(have, f)
			}
			if t, ok := resets[f]; ok && !t.After(time.Now()) {
				delete(resets, f) // its reset came and went: this limit is a new one
			}
			if t, ok := resets[f]; reset != nil && (!ok || reset.After(t)) {
				resets[f] = *reset
			}
		}
	}
	if len(have) > 0 {
		agg = familiesReset(have, resets)
	}
	if len(resets) == 0 {
		resets = nil
	}
	// Compared as read (limitModels, limitResets), so a record of an older format that learns nothing is unchanged.
	changed = !slices.Equal(have, had) || !maps.EqualFunc(resets, hadResets, time.Time.Equal) || !SameReset(agg, dst.ResetsAt)
	dst.LimitModels, dst.LimitResets, dst.ResetsAt = have, resets, agg
	return changed
}

func laterReset(a, b *time.Time) *time.Time {
	if a == nil || b != nil && b.After(*a) {
		return b
	}
	return a
}

func SameReset(a, b *time.Time) bool { return a == b || a != nil && b != nil && a.Equal(*b) }

// HealthResult is one check's or start's outcome.
type HealthResult struct {
	NotLoggedIn    bool              `json:"-"`
	failure        startfailure.Fact // A start can supply a cause even when the wire kind is "other".
	Ok             bool              `json:"-"`
	manual         bool
	quotaDeferred  bool // no request was sent: every known whole-channel probe target keeps an unexpired model limit
	quotaRefreshed bool
	Agent, Model   string `json:"-"`
	Scope          string `json:"-"`
	Millis         int    `json:"-"`
	Err            string `json:"-"`
	Source         string `json:"-"`
	Kind           string `json:"-"` // the error's class when the outcome says it (a start's coded refusal); "": classifyLauncherError
	// ResetsAt: a usage limit's reset as the outcome's source knew it (an agent's own record of the limit); nil: read
	// off err's words when they name a time zone.
	ResetsAt *time.Time `json:"-"`
	// At: when the outcome happened, when that was before it is recorded (an agent's turn whose usage limit has no
	// known reset: its transcript's time, launcherLimitTurnSettled); zero: now. The record's evidence is that old.
	At time.Time `json:"-"`
	// Observed is the record as read before a probe (nil: not a probe's result); a later version of it (another check
	// time or rev) makes that probe's result obsolete.
	Observed *LauncherHealth `json:"-"`
	// reviewReplies captures stopped replies before a new terminal-review block. Digests only.
	reviewReplies map[string]terminalReviewReply
	// reviewSession is the stopped or freshly started row being considered for terminal-review recovery.
	reviewSession  *proto.Session
	reviewPrevious SessionTurnOutcome
}

// SignInChecked reports whether r is an explicit sign-in check's "signed out": the node's sign-in pre-check (a check's
// not_logged_in flag) or a start or model.run the node refused by code, not a failure whose words merely say so.
func (r HealthResult) SignInChecked() bool {
	return !r.Ok && r.NotLoggedIn
}

// Where a result comes from (LauncherHealth.Source).
const (
	HealthSourceCheck = "check" // launchers.check, in the node's login shell
	HealthSourceStart = "start" // an agent's start, in a terminal tab
	// HealthSourceSession: a native model.run sign-in result, a usage limit
	// or a healthy session after terminal review. No extra probe or repair.
	HealthSourceSession = "session"
)

// terminalBlockedReason is why a launcher the terminal cannot run is blocked: no repair reaches the terminal's startup files.
const terminalBlockedReason = "not available in this computer's terminal: its shell reads other startup files than the login shell " +
	"Persona lists and checks launchers in (another shell, a container, an rc file that returns early). Define the launcher where " +
	"the terminal's shell reads it, or add it to Persona as a model provider; a start with it that works clears this"

const terminalReviewBlockedReason = "open this launcher's terminal on the computer and complete the requested review, then start an Agent again. " +
	"Persona cannot approve, trust, select or dismiss that prompt for you"

// Keep sources only for retained endpoints. Published health snapshots still own the previous map.
func (r *LauncherHealth) replaceEndpoints(eps []assistantwire.EndpointHealth) {
	sources := make(map[proto.WireProtocol]string, len(eps))
	for _, ep := range eps {
		if source := r.endpointSources[ep.Protocol]; source != "" {
			sources[ep.Protocol] = source
		}
	}
	r.Endpoints, r.endpointSources = eps, sources
}

func upsertEndpointHealth(eps []assistantwire.EndpointHealth, ep assistantwire.EndpointHealth) []assistantwire.EndpointHealth {
	out := slices.Clone(eps)
	if i := findEndpointIndex(out, ep.Protocol); i >= 0 {
		out[i] = ep
	} else {
		out = append(out, ep)
	}
	slices.SortFunc(out, func(a, b assistantwire.EndpointHealth) int { return cmp.Compare(a.Protocol, b.Protocol) })
	return out
}

var endpointSeverities = map[assistantwire.LauncherHealthState]int{
	assistantwire.LauncherHealthBlocked:     4,
	assistantwire.LauncherHealthRepairing:   3,
	assistantwire.LauncherHealthFailing:     2,
	assistantwire.LauncherHealthNotLoggedIn: 1,
}

func endpointSeverity(s assistantwire.LauncherHealthState) int { return endpointSeverities[s] }

func aggregateEndpoints(rec *LauncherHealth, fallbackLauncher string) {
	if len(rec.Endpoints) == 0 {
		return
	}
	worst := rec.Endpoints[0]
	for _, ep := range rec.Endpoints[1:] {
		if endpointSeverity(ep.State) > endpointSeverity(worst.State) {
			worst = ep
		}
	}
	rec.State = string(worst.State)
	rec.Kind = string(worst.Kind)
	rec.Error = string(worst.Error)
	rec.Model = worst.Model
	if worst.Launcher != "" {
		rec.Launcher = worst.Launcher
	} else if rec.Launcher == "" {
		rec.Launcher = fallbackLauncher
	}
	if worst.Runtime != "" {
		rec.Agent = worst.Runtime
	}
	if rec.State == HealthOK {
		rec.Kind, rec.Error, rec.Fails, rec.MissingFails, rec.Repairs, rec.BlockedReason = "", "", 0, 0, 0, ""
	} else if rec.State != HealthBlocked {
		rec.BlockedReason = ""
	}
}

func deterministicNonQuotaBlocker(r HealthResult, kind, cleanErr string, nativeNotLoggedIn bool) bool {
	if r.NotLoggedIn || nativeNotLoggedIn {
		return true
	}
	if r.Source != HealthSourceCheck {
		return false
	}
	switch kind {
	case ErrKindAuth, ErrKindCLIOutdated, ErrKindOnboarding, ErrKindModelRoute:
		return true
	}
	return IsIncompatibleRuntimeError(cleanErr)
}

func (c *Component) persistRecheckFailure(ctx context.Context, machine, launcher, errText string) bool {
	clean := textfmt.LauncherErrorSummary(errText, 400)
	f := startfailure.Classify(startfailure.Observe(nil, nil, clean))
	kind := launcherErrorKind(f)
	return IsIncompatibleRuntimeError(clean) || kind == ErrKindUsageLimit ||
		(kind == ErrKindAuth && (c.ResolveHealthTarget(ctx, machine, launcher).channelKind != proto.ChannelNative || !f.SuggestsSignIn()))
}

// RecordHealth keeps r as launcher's (and its canonical channel's) latest on machine; the apps are told when its state changes.
//
// A usage limit in force changes only by the design table in docs/server/launcher-health.md ("Usage-limit record
// rules", #9386): a failure folds into it (foldLimit), a pass clears its answering model's families, an older result
// only folds, any other failure leaves it, and every change advances the record's rev.
func (c *Component) RecordHealth(ctx context.Context, machine, launcher string, r HealthResult) LauncherHealth {
	if r.quotaDeferred {
		// No node check ran. Do not turn the zero result into a failure or clear any model's reset evidence.
		current, _ := c.LauncherHealth(ctx, machine, launcher)
		return current
	}
	target := c.ResolveHealthTarget(ctx, machine, launcher)
	if r.Source == HealthSourceSession && r.NotLoggedIn && target.channelKind != proto.ChannelNative {
		return LauncherHealth{} // a managed provider took the name while model.run was in flight
	}
	var pruneOpt quotaRecoveryOpt
	var agyAliases []string
	if r.Ok {
		pruneOpt = c.prepareQuotaPrune(ctx, machine, launcher, r.Model, target)
		if r.Model != "" && (r.Agent == "agy" || target.runtime == "agy" || proto.IsAgyAccountLauncher(launcher)) {
			agyAliases = c.agyModelCatalogAliases(ctx, machine, launcher, r.Model)
		}
	}
	channel := cmp.Or(target.channel, launcher)
	key := ChannelHealthKey(machine, channel)
	b := &c.health
	b.Mu.Lock()
	c.HealthLoadLocked(ctx)
	rec, oldKey := b.RecordFor(machine, launcher, target)
	r.Scope = proto.AgyAccountScope(launcher, r.Scope)
	if rec != nil && oldKey != "" && oldKey != key {
		delete(b.Recs, oldKey)
		b.Recs[key] = rec
	}
	multiProtoEndpoints := target.multiProto && target.protocol != "" && rec != nil && len(rec.Endpoints) > 0
	scopeMatches := rec != nil && (rec.QuotaScope == r.Scope || ((rec.AgyQuota() || target.runtime == "agy") && (rec.QuotaScope == "" || r.Scope == "")))
	limited := false
	if rec != nil && scopeMatches {
		if multiProtoEndpoints {
			if idx := findEndpointIndex(rec.Endpoints, target.protocol); idx >= 0 {
				ep := rec.Endpoints[idx]
				limited = ep.Kind == assistantwire.LauncherErrorKind(ErrKindUsageLimit) && rec.withEndpoint(ep, target.launcher).Failing()
			}
		} else {
			limited = rec.Kind == ErrKindUsageLimit && rec.Failing()
		}
	}
	// The raw error is what the terminal or the CLI printed, colour, prompt marks and shell startup noise included:
	// clean it once, before anything reads its words (the classification among them).
	cleanErr := r.Err
	if cleanErr != "" {
		cleanErr = textfmt.LauncherErrorSummary(cleanErr, 400)
	}
	families := limitFamilies(cleanErr)
	agent := cmp.Or(r.Agent, target.runtime)
	if agent == "" && rec != nil {
		agent = rec.Agent
	}
	isAgy := agent == "agy" || proto.IsAgyAccountLauncher(launcher)
	agyModel := ""
	if isAgy && r.Model != "" {
		agyModel = "model:" + strings.ToLower(r.Model)
		families = []string{agyModel}
	}
	kind := ""
	nativeNotLoggedIn := false
	if !r.Ok {
		if kind = r.Kind; kind == "" {
			r.failure = startfailure.Classify(startfailure.Observe(nil, nil, cleanErr))
			kind = launcherErrorKind(r.failure)
		}
		if target.channelKind == proto.ChannelNative && (r.NotLoggedIn || kind == ErrKindNotLoggedIn || r.failure.SuggestsSignIn()) {
			nativeNotLoggedIn = true
			kind = ErrKindNotLoggedIn
		}
	}
	var prev LauncherHealth
	if rec != nil {
		rec.terminalReviewNotify = false
		prev = *rec
		prev.LimitModels = slices.Clone(rec.LimitModels)
	}
	keep := func(changed bool) LauncherHealth {
		var out LauncherHealth
		if rec != nil {
			out = *rec
		}
		if changed {
			b.rev++
			rec.Rev, out.Rev = b.rev, b.rev
			c.healthSaveLocked(ctx)
			b.wakeForRecovery()
		}
		b.Mu.Unlock()
		if changed && healthChangeDue(prev.State, prev, out) {
			c.healthChanged(ctx, out, prev.State)
		}
		return out
	}
	now := time.Now().UTC()
	at := now // when r happened (healthResult.at)
	if !r.At.IsZero() && r.At.Before(now) {
		at = r.At.UTC()
	}
	// Session evidence for a review must be dated by the node. Never substitute
	// the receipt time for a missing, stale or future observation.
	if rec != nil && rec.Kind == ErrKindTerminalReview && r.Source == HealthSourceSession && r.Ok &&
		(rec.CheckedAt.IsZero() || !r.At.After(rec.CheckedAt) || r.At.After(now)) {
		return keep(false)
	}
	// A native agy turn under another account (#36260: the scopes differ only by the account folded in) is as old
	// as it is: a model success since supersedes it, and a turn of an earlier account is not this one's, whatever
	// scope it now carries (earlierAgyAccountTurn). An unmodeled agy session limit carries no model family and
	// would fail the whole launcher, so it must also not undo a newer passing check or overwrite a newer active
	// usage-limit record.
	if isAgy && rec != nil && r.Source == HealthSourceSession && kind == ErrKindUsageLimit {
		sameNative := scopeMatches || nativeAgyScope(launcher, rec.QuotaScope) && nativeAgyScope(launcher, r.Scope)
		switch {
		case rec.earlierAgyAccountTurn(r.Scope, at):
			return keep(false)
		case agyModel != "":
			if sameNative && !at.After(rec.ModelSucceededAt[stripNUL(agyModel)]) {
				return keep(false)
			}
		case sameNative && !at.After(rec.CheckedAt) && (rec.State == HealthOK && rec.Source != "" || rec.Kind == ErrKindUsageLimit && rec.Failing()):
			return keep(false)
		}
	}
	if o := r.Observed; o != nil {
		stale := false
		if multiProtoEndpoints {
			if idx := findEndpointIndex(rec.Endpoints, target.protocol); idx >= 0 {
				stale = !rec.Endpoints[idx].CheckedAt.Equal(o.CheckedAt) || string(rec.Endpoints[idx].State) != o.State
			} else {
				stale = !o.CheckedAt.IsZero()
			}
		} else {
			stale = rec == nil && !o.CheckedAt.IsZero() || rec != nil && (!rec.CheckedAt.Equal(o.CheckedAt) || rec.Rev != o.Rev)
		}
		if stale {
			// An answer from before an account switch (#36260) does not fold either: it is the previous account's.
			if !limited || kind != ErrKindUsageLimit || rec.agyAccountMovedSince(*o) {
				return keep(false)
			}
			changed := FoldLimit(rec, families, LimitResetOf(r, at))
			if rec.AgyQuota() && !r.Ok && r.Model != "" {
				key := "model:" + strings.ToLower(r.Model)
				existing, hasCooldown := rec.ModelCooldowns[key]
				if slices.Contains(rec.LimitModels, key) && (!hasCooldown || at.After(existing.CheckedAt)) {
					rec.recordModelCooldown(r, at)
					changed = true
				}
			}
			return keep(changed)
		}
	}
	if r.Ok && r.Source == HealthSourceSession && r.reviewSession != nil && rec != nil &&
		rec.Kind == ErrKindTerminalReview && rec.Failing() {
		proven, changed := terminalReviewReplyChanged(rec, r, rec.CheckedAt)
		if !proven {
			if changed {
				c.healthSaveLocked(ctx)
			}
			return keep(false)
		}
	}
	// Keep active usage limits across transient check errors (e.g. timeouts) and passive errors,
	// but surface deterministic check/auth/incompatibility blockers instead of hiding them behind
	// an old quota reset.
	if limited && !r.Ok && kind != ErrKindUsageLimit && !deterministicNonQuotaBlocker(r, kind, cleanErr, nativeNotLoggedIn) {
		return keep(false)
	}
	if !r.Ok && !nativeNotLoggedIn && r.failure.Is(startfailure.KindRateLimited()) {
		out := keep(false)
		c.host.Logf("launcher health: %s on %s: transient 429 rate limit (%s); keeping current health state", launcher, machine, textfmt.Clip(textfmt.OneLine(cleanErr), 160))
		return out
	}
	if r.Ok && limited {
		have := rec.LimitFamilies()
		left := limitFamiliesLeftFor(have, r.Model, agyAliases)
		if len(left) > 0 {
			resets := rec.limitResets()
			shrunk := len(left) < len(have)
			if shrunk {
				maps.DeleteFunc(resets, func(f string, _ time.Time) bool { return !slices.Contains(left, f) })
				if len(resets) == 0 {
					resets = nil
				}
				rec.LimitModels, rec.LimitResets, rec.ResetsAt = left, resets, familiesReset(left, resets)
				rec.CheckedAt, rec.Source = at, r.Source
				rec.Model = r.Model
				rec.recordModelCooldown(r, at)
				for _, f := range have {
					if strings.HasPrefix(f, "model:") && !slices.Contains(left, f) {
						rec.recordModelSuccess(f, at)
					}
				}
			}
			recorded := agyModel != "" && rec.recordModelSuccess(agyModel, at)
			pruned := r.Model != "" && pruneRecoveredQuotaLimitsLocked(b, LauncherHealth{
				Machine: machine, Launcher: launcher,
				Channel: cmp.Or(target.channel, rec.Channel), ChannelKind: cmp.Or(target.channelKind, rec.ChannelKind),
				State: HealthOK, Model: r.Model, QuotaScope: r.Scope, CheckedAt: at,
			}, machine, now, false, pruneOpt)
			didRecover := shrunk || recorded || pruned
			out := keep(didRecover)
			successAt := at
			if !r.At.IsZero() {
				successAt = r.At.UTC()
			}
			if didRecover {
				c.purposeHealth.RecordObservedProviderSuccess(LauncherProvider(launcher), r.Model, successAt, c.hostLogf())
			}
			if r.Model != "" {
				c.ClearModelCapacityCooldown(ctx, machine, launcher, cmp.Or(r.Scope, out.QuotaScope), r.Model, successAt)
			}
			return out
		}
	}
	if rec == nil {
		rec = &LauncherHealth{Machine: machine, Launcher: launcher, Channel: channel, ChannelKind: target.channelKind, terminalReviewReplies: r.reviewReplies}
		b.Recs[key] = rec
	} else {
		rec.Channel = channel
		if target.channelKind != "" {
			rec.ChannelKind = target.channelKind
		}
	}
	before, old := rec.State, *rec
	if r.Kind == ErrKindTerminalReview && (old.Kind != ErrKindTerminalReview || !old.Failing()) {
		rec.terminalReviewReplies = r.reviewReplies
	}
	notInTerminal := false
	if multiProtoEndpoints {
		if epRec, ok := projectEndpointHealth(*rec, target); ok {
			notInTerminal = epRec.Kind == ErrKindNotInTerminal && epRec.Failing()
		}
	} else {
		notInTerminal = rec.Kind == ErrKindNotInTerminal && rec.Failing()
	}
	if r.Source != HealthSourceStart && notInTerminal {
		// The check runs in the login shell, where the launcher works; the terminal is what cannot run it. Only a
		// start says otherwise (#1642): a session already running says nothing of a new terminal tab.
		return keep(false)
	}
	if r.Ok {
		finishTerminalReviewNotice(rec)
	}
	if !scopeMatches {
		rec.ModelSucceededAt = nil
	}
	if rec.AccountScope == "" {
		// Until the computer lists one (forgetPreviousAgyAccountQuota): the account the record's evidence so far
		// carried (a record stored before AccountScope), else this evidence's, which a turn also dates.
		if known := old.agyAccount(); known != "" {
			rec.AccountScope = known
		} else if nativeAgyScope(launcher, r.Scope) {
			rec.AccountScope = r.Scope
			if r.Source == HealthSourceSession && !r.At.IsZero() {
				rec.AccountSeenAt = at
			}
		}
	}
	if agyModel != "" && r.Ok {
		rec.recordModelSuccess(agyModel, at)
		if old.AgyQuota() {
			for _, f := range old.LimitModels {
				if id, ok := strings.CutPrefix(f, "model:"); ok && slices.ContainsFunc(agyAliases, func(a string) bool { return a != "" && strings.EqualFold(id, a) }) {
					rec.recordModelSuccess(f, at)
				}
			}
		}
	}
	if !transientHealthKind(kind) && len(rec.TransientMisses) > 0 {
		if target.multiProto && target.protocol != "" {
			rec.TransientMisses = maps.Clone(rec.TransientMisses)
			delete(rec.TransientMisses, launcher)
		} else {
			rec.TransientMisses = nil
		}
	}
	otherUsageLimited := false
	var keepEndpoints []assistantwire.EndpointHealth
	if target.multiProto && target.protocol != "" {
		keepEndpoints = make([]assistantwire.EndpointHealth, 0, len(old.Endpoints))
		for _, existing := range old.Endpoints {
			if existing.Protocol != target.protocol &&
				existing.Kind == assistantwire.LauncherErrorKind(ErrKindUsageLimit) {
				if old.withEndpoint(existing, "").Failing() {
					otherUsageLimited = true
				} else {
					// Drop expired sibling usage-limit endpoints so clearing or replacing shared reset metadata cannot resurrect them.
					continue
				}
			}
			keepEndpoints = append(keepEndpoints, existing)
		}
	}
	rec.CheckedAt, rec.Source, rec.Millis, rec.QuotaScope = at, r.Source, r.Millis, r.Scope
	if (limited && old.AgyQuota() || otherUsageLimited) && r.Scope == "" {
		rec.QuotaScope = old.QuotaScope
	}
	if limited && old.CheckedAt.After(at) {
		rec.CheckedAt = old.CheckedAt // folded into a limit with newer evidence: its evidence is still that new
	}
	if r.Agent != "" {
		rec.Agent = r.Agent
	} else if target.runtime != "" && rec.Agent == "" {
		rec.Agent = target.runtime
	}
	rec.ResetsAt, rec.LimitModels, rec.LimitResets = nil, nil, nil
	foldUsageLimit := func() {
		merged := LauncherHealth{}
		if limited || otherUsageLimited {
			merged = old
		}
		FoldLimit(&merged, families, LimitResetOf(r, at))
		if agyModel != "" && !at.Before(old.ModelCooldowns[agyModel].CheckedAt) {
			resets := merged.limitResets()
			if reset := LimitResetOf(r, at); reset != nil {
				resets[agyModel] = *reset
			} else {
				delete(resets, agyModel)
			}
			merged.LimitResets, merged.ResetsAt = resets, familiesReset(merged.LimitModels, resets)
		}
		rec.LimitModels, rec.LimitResets, rec.ResetsAt = merged.LimitModels, merged.LimitResets, merged.ResetsAt
	}
	if target.multiProto && target.protocol != "" {
		var prevState assistantwire.LauncherHealthState
		oldEp, hasOldEp := func() (assistantwire.EndpointHealth, bool) {
			if idx := findEndpointIndex(old.Endpoints, target.protocol); idx >= 0 {
				return old.Endpoints[idx], true
			}
			return assistantwire.EndpointHealth{}, false
		}()
		if hasOldEp {
			prevState = oldEp.State
		} else if len(old.Endpoints) == 0 && (old.Launcher == "" || old.Launcher == launcher) {
			prevState = assistantwire.LauncherHealthState(old.State)
		}
		var epLimitModels []string
		if kind == ErrKindUsageLimit {
			epFold := LauncherHealth{LimitModels: slices.Clone(oldEp.LimitModels)}
			FoldLimit(&epFold, families, LimitResetOf(r, at))
			epLimitModels = epFold.LimitModels
		} else if hasOldEp {
			epLimitModels = nil
		}
		ep := assistantwire.EndpointHealth{
			Protocol:    target.protocol,
			Runtime:     cmp.Or(r.Agent, target.runtime),
			Launcher:    launcher,
			Model:       r.Model,
			LimitModels: epLimitModels,
			Millis:      r.Millis,
			CheckedAt:   at,
		}
		if r.Ok {
			ep.State = assistantwire.LauncherHealthOK
		} else {
			ep.Kind = assistantwire.LauncherErrorKind(kind)
			ep.Error = assistantwire.LauncherErrorText(textfmt.Clip(textfmt.OneLine(cleanErr), 400))
			switch {
			case kind == ErrKindNotInTerminal:
				ep.State = assistantwire.LauncherHealthBlocked
				rec.BlockedReason = terminalBlockedReason
			case kind == ErrKindTerminalReview:
				ep.State = assistantwire.LauncherHealthBlocked
				rec.BlockedReason = terminalReviewBlockedReason
			case kind == ErrKindUsageLimit:
				ep.State = assistantwire.LauncherHealthFailing
				foldUsageLimit()
			case prevState == "" || prevState == assistantwire.LauncherHealthOK || prevState == assistantwire.LauncherHealthNotLoggedIn:
				ep.State = assistantwire.LauncherHealthFailing
			default:
				ep.State = prevState
			}
			rec.Fails++
			if r.failure.Is(startfailure.KindClaudeMissing()) {
				rec.MissingFails++
			} else {
				rec.MissingFails = 0
			}
		}
		if (r.Ok || kind != ErrKindUsageLimit) && otherUsageLimited {
			rec.LimitModels, rec.LimitResets, rec.ResetsAt = old.LimitModels, old.LimitResets, old.ResetsAt
		}
		rec.replaceEndpoints(upsertEndpointHealth(keepEndpoints, ep))
		rec.endpointSources[ep.Protocol] = r.Source
		aggregateEndpoints(rec, launcher)
	} else if r.Ok {
		rec.terminalReviewReplies = nil
		rec.State, rec.Kind, rec.Error, rec.Fails, rec.Repairs, rec.BlockedReason = HealthOK, "", "", 0, 0, ""
		rec.MissingFails = 0
		rec.Model = r.Model
	} else if nativeNotLoggedIn {
		if before != HealthNotLoggedIn {
			rec.SignedOutAt = time.Time{} // a sign-in check of an earlier signed-out run says nothing of this one
		}
		if r.SignInChecked() {
			rec.SignedOutAt = at
		}
		rec.State = HealthNotLoggedIn
		rec.Kind = ErrKindNotLoggedIn
		rec.Error = cmp.Or(textfmt.Clip(textfmt.OneLine(cleanErr), 400), "not logged in")
		rec.Fails = 0
		rec.MissingFails = 0
		rec.Repairs = 0
		rec.BlockedReason = ""
		rec.Repair = nil
	} else {
		rec.Fails++
		if kind != ErrKindTerminalReview {
			rec.terminalReviewReplies = nil
		}
		if r.failure.Is(startfailure.KindClaudeMissing()) {
			rec.MissingFails++
		} else {
			rec.MissingFails = 0
		}
		rec.Error = textfmt.Clip(textfmt.OneLine(cleanErr), 400)
		rec.Kind = kind
		if kind != ErrKindTerminalReview {
			finishTerminalReviewNotice(rec)
		}
		if rec.Kind == ErrKindUpstream {
			if old.Kind == ErrKindUpstream && old.Failing() {
				if r.Model == "" || old.Model == "" || !proto.SameLauncherModel(old.Model, r.Model) {
					rec.Model = ""
				} else {
					rec.Model = old.Model
				}
			} else {
				rec.Model = r.Model
			}
		}
		switch {
		case rec.Kind == ErrKindNotInTerminal:
			rec.State, rec.BlockedReason = HealthBlocked, terminalBlockedReason // no repair round (repairMachine takes failing ones)
		case rec.Kind == ErrKindTerminalReview:
			rec.State, rec.BlockedReason = HealthBlocked, terminalReviewBlockedReason
		case rec.Kind == ErrKindUsageLimit:
			// The request got through to the subscription, whose limit is used up: nothing is broken, so no repair
			// is due (repairNow) and a block for an earlier error no longer stands. The reset clears it.
			rec.State, rec.BlockedReason = HealthFailing, ""
			foldUsageLimit()
		case rec.State == "" || rec.State == HealthOK || rec.State == HealthNotLoggedIn:
			rec.State = HealthFailing
		}
	}
	if rec.State != HealthNotLoggedIn {
		rec.SignedOutAt = time.Time{}
	}
	if rec.Kind == ErrKindTerminalReview && rec.Failing() && r.Source == HealthSourceStart && !r.Ok {
		claimTerminalReviewNotice(rec, at)
	}
	rec.RouteModel, rec.RouteWide = "", false
	if !(target.multiProto && target.protocol != "") && rec.Kind == ErrKindModelRoute { // an endpoint's kind is not the record's
		rec.RouteModel, rec.RouteWide = nextRouteModel(old, kind, r, r.Err)
	}
	rec.recordModelCooldown(r, at)
	endpointOK := false
	if r.Ok {
		if r.Model != "" && !isAgy && (rec.State == HealthOK || target.multiProto && target.protocol != "") {
			rec.recordModelSuccess(modelSuccessKey(r.Scope, r.Model), at)
		}
		okView := LauncherHealth{
			Machine:     machine,
			Launcher:    launcher,
			Channel:     cmp.Or(target.channel, rec.Channel),
			ChannelKind: cmp.Or(target.channelKind, rec.ChannelKind),
			Model:       r.Model,
			CheckedAt:   at,
		}
		if target.multiProto && target.protocol != "" {
			okView.State, okView.QuotaScope = HealthOK, r.Scope
		} else {
			okView.State, okView.QuotaScope = rec.State, rec.QuotaScope
		}
		endpointOK = okView.State == HealthOK
		if endpointOK {
			pruneRecoveredQuotaLimitsLocked(b, okView, machine, now, true, pruneOpt)
		}
	}
	b.rev++
	rec.Rev = b.rev
	out := *rec
	c.healthSaveLocked(ctx)
	if transientHealthKind(kind) || kind == ErrKindUsageLimit {
		b.wakeForRecovery()
	}
	b.Mu.Unlock()
	if r.Ok {
		successAt := at
		if !r.At.IsZero() {
			successAt = r.At.UTC()
		}
		if endpointOK {
			c.purposeHealth.RecordObservedProviderSuccess(LauncherProvider(launcher), r.Model, successAt, c.hostLogf())
		}
		if r.Model != "" {
			clearScope := cmp.Or(r.Scope, out.QuotaScope)
			if target.multiProto && target.protocol != "" {
				clearScope = r.Scope
			}
			c.ClearModelCapacityCooldown(ctx, machine, launcher, clearScope, r.Model, successAt)
		}
	}
	if healthChangeDue(before, old, out) {
		c.healthChanged(ctx, out, before)
	}
	return out
}

func healthChangeDue(before string, old, out LauncherHealth) bool {
	if before != out.State {
		return true
	}
	if old.Kind != out.Kind && (old.Kind == ErrKindTerminalReview || out.Kind == ErrKindTerminalReview) {
		return true
	}
	return out.AgyQuota() && (!old.AgyQuota() || old.Kind != out.Kind || !slices.Equal(old.LimitModels, out.LimitModels))
}

// wakeForRecovery signals a changed deadline without blocking the health book (b.mu held).
func (b *healthBook) wakeForRecovery() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// SetHealthState moves launcher on machine to state ("": it stays; why: the blocked reason) and keeps fixed as its
// latest repair, one more round of this run of failures. Nothing changes once a check passed meanwhile, for a native
// channel that is simply not logged in, nor for a usage limit met meanwhile: it is neither repaired nor blocked, its
// reset clears it.
func (c *Component) SetHealthState(ctx context.Context, machine, launcher, state, why string, fixed *launcherFixed) {
	target := c.ResolveHealthTarget(ctx, machine, launcher)
	b, before, out := &c.health, "", LauncherHealth{}
	if func() bool {
		b.Mu.Lock()
		defer b.Mu.Unlock()
		c.HealthLoadLocked(ctx)
		rec, _ := b.RecordFor(machine, launcher, target)
		if rec == nil {
			return false
		}
		multiProtoEndpoints := target.multiProto && target.protocol != "" && len(rec.Endpoints) > 0
		epIdx := -1
		if multiProtoEndpoints {
			if epIdx = findEndpointIndex(rec.Endpoints, target.protocol); epIdx < 0 {
				return false
			}
			if ep := rec.Endpoints[epIdx]; ep.State == assistantwire.LauncherHealthOK || ep.State == assistantwire.LauncherHealthNotLoggedIn || ep.Kind == assistantwire.LauncherErrorKind(ErrKindUsageLimit) {
				return false
			}
		} else if rec.State == HealthOK || rec.State == HealthNotLoggedIn || rec.Kind == ErrKindUsageLimit {
			return false
		}
		before = rec.State
		if state != "" {
			if multiProtoEndpoints {
				rec.Endpoints = slices.Clone(rec.Endpoints)
				rec.Endpoints[epIdx].State = assistantwire.LauncherHealthState(state)
				aggregateEndpoints(rec, launcher)
			} else {
				rec.State = state
			}
		}
		if state == HealthBlocked {
			rec.BlockedReason = textfmt.Clip(textfmt.OneLine(textfmt.StripTerminalEscapes(why)), 600)
		}
		if fixed != nil {
			f := *fixed
			rec.Repair, rec.Repairs = &f, rec.Repairs+1
		}
		if state != "" || fixed != nil {
			b.rev++
			rec.Rev = b.rev
		}
		out = *rec
		c.healthSaveLocked(ctx)
		return before != out.State
	}() {
		c.healthChanged(ctx, out, before)
	}
}

// repairWorked marks launcher's latest repair on machine as the one that fixed it (its check passed after).
func (c *Component) repairWorked(ctx context.Context, machine, launcher string, fixed launcherFixed) {
	target := c.ResolveHealthTarget(ctx, machine, launcher)
	b := &c.health
	b.Mu.Lock()
	defer b.Mu.Unlock()
	c.HealthLoadLocked(ctx)
	if rec, _ := b.RecordFor(machine, launcher, target); rec != nil {
		if proj, ok := projectEndpointHealth(*rec, target); ok && proj.State == HealthOK {
			fixed.OK = true
			rec.Repair = &fixed
			c.healthSaveLocked(ctx)
		}
	}
}

// healthChanged logs a launcher's new state and tells the apps (an event, not a push).
func (c *Component) healthChanged(ctx context.Context, r LauncherHealth, before string) {
	if before == "" {
		before = "new"
	}
	if r.State == HealthOK {
		c.host.Logf("launcher health: %s on %s: %s → ok", r.Launcher, r.Machine, before)
	} else {
		c.host.Logf("launcher health: %s on %s: %s → %s (%s: %s)", r.Launcher, r.Machine, before, r.State, r.Kind, textfmt.Clip(r.Error, 160))
	}
	c.host.Event(ctx, map[string]any{"type": "launcher_health", "record": r})
}

// RecordStartFailure: a dropped link, refused request, stalled agent, uncertain workspace operation or a start whose
// own wait ran out says nothing about launcher health. Other failures count, with one shared follow-up check to tell a
// blink from a broken launcher. A terminal-shell failure (errKindNotInTerminal) skips the check: the login shell is
// where the launcher already works.
func (c *Component) RecordStartFailure(ctx context.Context, machine, launcher string, err error) {
	if err != nil {
		c.recordStartFailure(ctx, machine, launcher, err.Error(), startfailure.Observe(err, nil, ""))
	}
}

func (c *Component) recordStartFailure(ctx context.Context, machine, launcher, text string, o startfailure.Observation) {
	if launcher == "" || proto.IsExternalLauncher(launcher) {
		return
	}
	f := startfailure.Classify(o)
	// Keep upstream pool outages visible for routing. An unrecognized failure
	// still gets a generic record and a probe, even on an older node.
	var ignore, signedOut bool
	f.Accept(func(k startfailure.Kind, _ startfailure.Scope, p startfailure.Persistence,
		e startfailure.EvidenceLevel, cmd startfailure.Command, _ startfailure.CommandProblem) {
		ignore = p == startfailure.AttemptOnly() || p == startfailure.Transient() && k != startfailure.KindUpstreamUnavailable()
		signedOut = k == startfailure.KindSignedOut() && e == startfailure.EvidenceStructured() &&
			(cmd == startfailure.CommandClaude() || cmd == startfailure.CommandCodex() || cmd == startfailure.CommandAgy())
	})
	if ignore {
		return
	}
	var reviewReplies map[string]terminalReviewReply
	if f.Is(startfailure.KindTerminalReview()) {
		current, ok := c.LauncherHealth(ctx, machine, launcher)
		if !ok || current.Kind != ErrKindTerminalReview || !current.Failing() {
			reviewReplies = c.captureTerminalReviewReplies(ctx, machine, launcher)
		}
	}
	rec := c.RecordHealth(ctx, machine, launcher, HealthResult{
		Err: text, Source: HealthSourceStart, failure: f, Kind: launcherErrorKind(f), NotLoggedIn: signedOut,
		reviewReplies: reviewReplies,
	})
	if f.Is(startfailure.KindTerminalReview()) && rec.Kind == ErrKindTerminalReview && rec.Failing() {
		c.notifyTerminalReview(ctx, rec)
	}
	if f.Is(startfailure.KindTerminalReview()) {
		return // no headless probe can settle the person's terminal review
	}
	if f.Is(startfailure.KindTerminalMissing()) {
		return
	}
	// Reserve before launching the goroutine: a task's immediate detour must join this check, even before it runs.
	if rc, run, observed := c.claimHealthRecheck(ctx, machine, launcher, HealthRecheckThrottle, nil); run {
		go c.runHealthRecheck(context.WithoutCancel(ctx), machine, launcher, rc, true, observed)
	}
}

// RecordStartSuccess: an agent started with launcher on machine, so the terminal there runs it: terminal-only records
// (not_in_terminal and hooks_review) clear. Any other record stays: a start that came up says nothing of the model
// route or the key a check found broken.
func (c *Component) RecordStartSuccess(ctx context.Context, machine, launcher string) {
	c.recordStartSuccess(ctx, machine, launcher, true)
}

func (c *Component) recordStartSuccess(ctx context.Context, machine, launcher string, confirmed bool) {
	if launcher == "" {
		launcher = "claude"
	}
	r, ok := c.LauncherHealth(ctx, machine, launcher)
	if !ok || r.State == HealthOK || !(r.Kind == ErrKindNotInTerminal || confirmed && r.Kind == ErrKindTerminalReview) {
		return
	}
	c.RecordHealth(ctx, machine, launcher, HealthResult{Ok: true, Source: HealthSourceStart, Observed: &r})
}

// RecordTestPassed: the apps' Test availability (POST /api/v1/launchers/{name}/check) passed for launcher on machine.
// It runs the same launchers.check a health check does, so a record of the launcher failing there is taken back to ok
// as a passing check would (#1838); recordHealth keeps a not_in_terminal record, which only a start clears. Without a
// failing record nothing is kept (a launcher the checks do not cover gets no entry), and a failed Test is not recorded:
// the checks and the starts judge failures, and testing a launcher still being set up must not move starts off it.
func (c *Component) RecordTestPassed(ctx context.Context, machine, launcher string, res proto.LauncherCheck, observed LauncherHealth) {
	if r, ok := c.LauncherHealth(ctx, machine, launcher); res.QuotaScope == "" && (!ok || r.State == HealthOK) {
		return
	}
	c.RecordHealth(ctx, machine, launcher, HealthResult{Ok: true, Agent: res.Agent, Model: res.Model, Scope: res.QuotaScope, Millis: res.Millis, Source: HealthSourceCheck, Observed: &observed})
}

// launcherSetupChanged: a save of a managed launcher changed what decides whether its requests get through (its key,
// gateway, auth, model, headers, environment or the computer it sends through), so how it failed before says nothing
// of it now.
func launcherSetupChanged(old, saved StoredLauncher) bool {
	return old.KeySealed != saved.KeySealed || old.BaseURL != saved.BaseURL || old.Auth != saved.Auth || old.Model != saved.Model ||
		old.HeadersSealed != saved.HeadersSealed || old.EnvSealed != saved.EnvSealed || old.ViaMachine != saved.ViaMachine ||
		old.Program != saved.Program
}

// forgetLauncherFailures drops launcher's failure records on every machine after its setup changed (#1838): it counts
// as never checked there again, until the next check or start says otherwise. Two records stay, as the health rules
// keep them: not_in_terminal (the terminal's shell is not the provider's; only a start clears it) and a usage limit
// with a known reset (it holds until then).
func (c *Component) forgetLauncherFailures(ctx context.Context, launcher string) {
	shellChannel := proto.ShellChannel(launcher)
	b := &c.health
	b.Mu.Lock()
	c.HealthLoadLocked(ctx)
	var dropped []string
	for key, r := range b.Recs {
		matched := r.Launcher == launcher || r.Channel == launcher || (shellChannel != "" && r.Channel == shellChannel)
		if !matched && len(r.Endpoints) > 0 {
			matched = slices.ContainsFunc(r.Endpoints, func(ep assistantwire.EndpointHealth) bool { return ep.Launcher == launcher })
		}
		if !matched || r.State == HealthOK || r.State == HealthNotLoggedIn || r.Kind == ErrKindNotInTerminal {
			continue
		}
		if _, limited := r.LimitReset(); limited && r.Failing() && !r.AgyQuota() {
			continue
		}
		delete(b.Recs, key)
		dropped = append(dropped, r.Machine)
	}
	if len(dropped) > 0 {
		c.healthSaveLocked(ctx)
	}
	b.Mu.Unlock()
	if len(dropped) > 0 {
		slices.Sort(dropped)
		c.host.Logf("launcher health: %s: setup changed, failure records dropped on %s", launcher, strings.Join(dropped, ", "))
	}
}

// UsageLimitResetText reads an absolute reset, or a quota line's duration from the turn's own timestamp.
func UsageLimitResetText(text string, at time.Time) (time.Time, bool) {
	if reset, ok := transcript.UsageLimitReset(text, at); ok {
		return reset, true
	}
	// Only a recognized usage-limit error may carry a relative "resets in …": the classifier accepts both the CLI's
	// quota line and non-CLI quota wording such as "Individual quota reached". Ordinary text that happens to say
	// "resets in" is not a limit and stays unread.
	if ClassifyLauncherError(text) != ErrKindUsageLimit {
		return time.Time{}, false
	}
	m := quotaResetDuration.FindStringSubmatch(text)
	if len(m) < 2 || at.IsZero() {
		return time.Time{}, false
	}
	duration, err := time.ParseDuration(strings.ToLower(m[1]))
	if err != nil {
		return time.Time{}, false
	}
	return at.Add(duration).UTC(), true
}

// LimitResetOf is when the usage limit r failed on resets, as r's source knew it or as its words say (at: when it
// was recorded); nil when unknown or further off than healthLimitMax.
func LimitResetOf(r HealthResult, at time.Time) *time.Time {
	reset, ok := UsageLimitResetText(r.Err, at)
	if r.ResetsAt != nil {
		reset, ok = *r.ResetsAt, true
	}
	if !ok || reset.IsZero() || reset.Sub(at) > HealthLimitMax {
		return nil
	}
	reset = reset.UTC()
	return &reset
}

// LauncherLimitTurnEnded: a turn of machine's session sid ended. When it ended on the subscription's usage limit,
// the launcher the session names counts as usage-limited on machine (source healthSourceSession): until the reset
// when it is known and still ahead, else until healthStale after the turn (#9646). An agent started with it there
// would be refused at once too. Nothing runs for it, no check (it would spend a request to be refused) and no repair.
// The assistant's conversations count as well: the main chat runs the machine's launcher under the same sign-in, so
// its limit is the launcher's.
func (c *Component) LauncherLimitTurnEnded(ctx context.Context, machine, sid string) {
	// Once the turn stayed still, as a task's end is judged (settleDelay): right after a write the node's list may not
	// have read the transcript yet (its meta is read again at most every few seconds), and says no error meanwhile.
	time.Sleep(c.host.SettleDelay(ctx))
	c.LauncherLimitTurnSettled(ctx, machine, sid)
}

// LauncherLimitTurnSettled is launcherLimitTurnEnded once the turn stayed still: after its sleep, or afterSettle's
// timer.
func (c *Component) LauncherLimitTurnSettled(ctx context.Context, machine, sid string) {
	// As the node lists it, when the fleet is here: the fields below are the node's, and the decorated copy
	// session.get answers with costs a pass over the machine's whole list.
	sess, ok := c.host.NodeSession(machine, sid)
	if !c.host.FleetOn() {
		sess, ok = c.host.Session(ctx, machine, sid)
	}
	if !ok || sess.Launcher == "" {
		return
	}
	errText, errKind := c.host.LatestTurnError(sess)
	if (sess.Status == proto.StatusIdle || sess.Status == proto.StatusDone) && errText == "" && errKind == "" {
		// An empty stop can establish a baseline for a newly reported start. Only a non-empty reply can recover.
		c.recoverTerminalReviews(ctx, machine, []proto.Session{sess}, nil, true)
		if strings.TrimSpace(sess.LastText) != "" {
			agy := sess.Model != "" && (sess.Agent == "agy" || proto.IsAgyAccountLauncher(sess.Launcher))
			var h LauncherHealth
			if agy {
				h, _ = c.LauncherHealth(ctx, machine, sess.Launcher)
				if scope := sess.QuotaScope(); h.earlierAgyAccountTurn(scope, sess.UpdatedAt) ||
					scope != "" && h.QuotaScope != "" && scope != h.QuotaScope {
					return
				}
			}
			c.ObserveSessionTurn(ctx, machine, sess, "", assistantwire.TriageConfig{}, c.purposeHealth.clock())
			if agy && h.Kind == ErrKindUsageLimit {
				if matchedKey, _, blocked := c.agyModelQuotaMatch(ctx, machine, sess.Launcher, sess.Model, h, false); blocked && sess.UpdatedAt.After(h.agyModelCooldown(matchedKey).CheckedAt) {
					c.RecordHealth(ctx, machine, sess.Launcher, HealthResult{Ok: true, Agent: "agy", Model: sess.Model, Scope: cmp.Or(sess.QuotaScope(), h.QuotaScope), Source: HealthSourceSession, At: sess.UpdatedAt, Observed: &h})
				}
			} else if !agy {
				c.observeSessionQuotaRecovery(ctx, machine, sess)
			}
			return
		}
	}
	if observedModel := sessionObservedModel(&sess); observedModel != "" {
		if kind, detail, ok := shortCooldownSessionFailure(sess, errText); ok {
			c.recordModelCapacityCooldownAtWithKind(ctx, machine, sess.Launcher, sess.QuotaScope(), observedModel, sess.SessionID, kind, detail, sess.UpdatedAt, c.purposeHealth.clock())
			return
		}
	}
	if TransientRateLimited(sess) {
		c.ObserveSessionTurn(ctx, machine, sess, errText, assistantwire.TriageConfig{}, c.purposeHealth.clock())
		return
	}
	c.RecordLauncherSessionLimit(ctx, machine, sess)
}

// RecordLauncherSessionLimit consumes the node's existing evidence without running a probe.
func (c *Component) RecordLauncherSessionLimit(ctx context.Context, machine string, sess proto.Session) {
	if sess.Archived || sess.IsDeleted() {
		return
	}
	agy := sess.Agent == "agy" || proto.IsAgyAccountLauncher(sess.Launcher)
	if sess.QuotaScope() != "" && !agy {
		c.recordAccountQuota(ctx, machine, []proto.Session{sess}, time.Now())
		return
	}
	lim := c.host.LimitOfTurn(sess)
	if lim.TurnErrorKind != proto.TurnErrorUsageLimit || lim.TurnError == "" {
		return
	}
	if agy {
		c.agyAccountTurnRead(ctx, machine, sess.Launcher, sess.QuotaScope(), lim.UpdatedAt)
	}
	now := time.Now()
	obsModel := sessionObservedModel(&sess)
	multiModel := !agy && c.IsMultiModelQuotaLauncher(ctx, machine, sess.Launcher, sess.Agent)
	resModel := sess.Model
	if !agy && obsModel != "" {
		resModel = obsModel
	}
	res := HealthResult{Err: lim.TurnError, Agent: sess.Agent, Model: resModel, Scope: sess.QuotaScope(), Source: HealthSourceSession, Kind: ErrKindUsageLimit}
	if agy {
		res.At = lim.UpdatedAt
	}
	if reset, ok := usagelimit.Reset(lim); ok && reset.Sub(now) <= HealthLimitMax {
		if !agy && !reset.After(now) {
			return // the limit it met is over
		}
		if !agy && !assistantwire.NativeAccountUsageLimitText(lim.TurnError) && (multiModel || assistantwire.GatewayQuotaText(lim.TurnError)) {
			if obsModel != "" {
				sess.Model = obsModel
				sess.TurnError, sess.TurnErrorKind, sess.TurnErrorResetsAt = lim.TurnError, lim.TurnErrorKind, &reset
				c.recordAccountQuota(ctx, machine, []proto.Session{sess}, now)
				return
			}
			if multiModel {
				return
			}
		}
		res.ResetsAt = &reset
	} else {
		// No reset known, or one too far off to be read right (limitResetOf): the turn's families are limited with an
		// unknown reset (#9646), and its evidence is as old as the turn. It goes stale as any failure without a reset
		// does, healthStale after the turn: a turn the hub reads late says that much less of the quota now, and one
		// older than that says nothing.
		res.At = lim.UpdatedAt
		if res.At.IsZero() || res.At.After(now) {
			res.At = now
		}
		if !agy && now.Sub(res.At) >= HealthStale {
			return
		}
		if multiModel && obsModel == "" && !assistantwire.NativeAccountUsageLimitText(lim.TurnError) {
			return
		}
	}
	// Nothing new for the limit in force (foldLimit changes nothing on the families the turn names): each turn a
	// background task wakes meets it again, and refreshing the evidence would hold off the next probe. A turn with no
	// reset known is new while the record's evidence is stale (another family's known reset holds it,
	// familyResetAhead): the turn's families hold on that evidence alone.
	if r, found := c.LauncherHealth(ctx, machine, sess.Launcher); found && r.Kind == ErrKindUsageLimit && r.Unusable() &&
		(res.Scope == "" || r.QuotaScope == "" || r.QuotaScope == res.Scope) &&
		!FoldLimit(&r, sessionLimitModels(sess, lim.TurnError), res.ResetsAt) && (res.ResetsAt != nil || time.Since(r.CheckedAt) < HealthStale) {
		return
	}
	c.RecordHealth(ctx, machine, sess.Launcher, res)
}

// TerminalMissing: err is the node's refusal of a start whose new terminal tab could not run the launcher or its claude
// (launcher_missing / claude_missing with where "terminal", node/shellmiss.go, #1642).
func TerminalMissing(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || (re.Code != proto.CodeLauncherMissing && re.Code != proto.CodeClaudeMissing) {
		return false
	}
	var data struct {
		Where string `json:"where"`
	}
	return json.Unmarshal(re.Data, &data) == nil && data.Where == "terminal"
}

// startRequestErr are the node's answers to a session.start it would not run, whatever the launcher (node/control.go
// checkStart and start, node/model_config.go check): a directory that is not there, a bad name, mode, effort or model.
var startRequestErr = lazyre.New(`^directory .* does not exist$|^invalid launcher |^invalid session id |^invalid model$|^unknown permission mode |^unknown effort level |^unsupported agent type |^permission mode and effort are only supported for Claude starts|^普通 Agent 的启动只支持|^新建 Codex 的思考强度由其启动器管理`)

// startRefusalCodes are coded refusals of the request itself by a runtime, the node, or the hub (node/control.go,
// node/codex_start.go, node/openelsewhere.go…). Codes about the machine's state (engine_missing, runtime_away,
// not_running, orca_not_registered) are not here: the launcher cannot run there now, and a task may go elsewhere.
// An engine with no provider of the launcher's kind (launcher_kind_missing, #8140) is the request's: the launcher is
// not broken, and its check, which runs it on the command line, would pass and clear any record of it.
var startRefusalCodes = []string{"bad_request", "codex_needs_prompt", "codex_resume", "codex_read_only", "orca_resume", "open_elsewhere", "runtime_session",
	"native_archive_failed", "native_archive_busy", "native_archive_live",
	proto.CodeResumeUnknown, "identity_conflict", "ultracode_unsupported", "readonly_unsupported", proto.CodeDirectoryUntypable, proto.CodeDirectoryMissing, proto.CodeDirectoryUnavailable, proto.CodeNodeOutdated,
	"visitor_ownership_unavailable", "visitor_unsupported", "visitor_system_unsupported", "visitor_session_mismatch", "visitor_start_unconfirmed",
	proto.CodeLauncherKindMissing, proto.CodeLauncherIncompatible, proto.CodeAgyCompanionOffline,
	proto.CodeAgyPoolFull, proto.CodeAgyUpgrading, proto.CodeAgyColdStartTimeout,
	proto.CodeWorkspaceStartInFlight, proto.CodeWorkspaceSessionActive}

// StartRefused: the start failed on the request, not the launcher: the node checked it and said no before running
// anything (one of startRefusalCodes, a session-specific Codex takeover refusal, or startRequestErr).
func StartRefused(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	if re.Code != "" {
		return slices.Contains(startRefusalCodes, re.Code) || strings.HasPrefix(re.Code, "codex_takeover_")
	}
	return startRequestErr.MatchString(re.Message)
}

// StartWaitEnded: the start's own context ran out or was cancelled before the node answered (its link stuck, a node
// that never replied within taskStartTimeout), here or on the hub that relayed the call (an uncoded rpc.Error with the
// context's words). The hub stopped waiting and learned nothing of the launcher. A node's own words about a timeout
// ("session.start: context deadline exceeded", errKindTimeout) are not this and still count.
func StartWaitEnded(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == "" &&
		(re.Message == context.DeadlineExceeded.Error() || re.Message == context.Canceled.Error())
}

// StartStalled is a node's coded timeout after opening the agent, or a start that ended in the new tab's shell before
// the launcher ran (a startup question, a start line the shell did not take; node/shellsettle.go, #2570): none says
// anything of the launcher. Text from older nodes deliberately keeps the previous failure handling; guessing from
// translated messages could suppress genuine launcher failures.
func StartStalled(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && (re.Code == proto.CodeAgentStartStalled || re.Code == proto.CodeShellWaiting ||
		re.Code == proto.CodeStartLineRejected)
}
