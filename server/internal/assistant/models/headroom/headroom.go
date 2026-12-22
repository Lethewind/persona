// Package headroom holds pure quota-headroom window and account-filtering helpers.
//
//persona:layer library
package headroom

import (
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/proto"
)

// modelGroupFiller lists words in group window names that do not identify a model family.
var modelGroupFiller = map[string]bool{
	"and": true, "models": true, "model": true, "the": true, "all": true, "other": true, "others": true,
}

// CanonicalProvider normalizes a usage provider identifier into its merged-account canonical form.
func CanonicalProvider(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "agy" {
		return "antigravity"
	}
	return p
}

// WindowForModel reports whether window w measures model's usage: plan windows always match, while per-model windows
// match only when the candidate model belongs to them.
func WindowForModel(w proto.UsageWindow, model string) bool {
	if w.Model == "" {
		return true
	}
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return false
	}
	named := strings.ToLower(strings.TrimSpace(w.Model))
	if strings.Contains(named, "-") && !strings.ContainsAny(named, " /") {
		return proto.SameLauncherModel(named, model)
	}
	if named == model || strings.Contains(model, named) || strings.Contains(named, model) {
		return true
	}
	for _, word := range strings.FieldsFunc(named, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(word) < 3 || modelGroupFiller[word] {
			continue
		}
		if strings.Contains(model, word) {
			return true
		}
	}
	return false
}

// LocalAccountOriginMachine extracts the machine ID prefix from a local-only account origin ("<machine>/<source>").
func LocalAccountOriginMachine(a proto.UsageAccount) string {
	if !a.Local || len(a.Sources) > 0 || a.Origin == "" {
		return ""
	}
	id, _, ok := strings.Cut(a.Origin, "/")
	if !ok || id == "" || strings.ContainsAny(id, ":#") {
		return ""
	}
	return id
}

// IsLocalOnlyAccount reports whether a usage account reflects only machine-local CLI subscriptions (never a gateway).
func IsLocalOnlyAccount(a proto.UsageAccount) bool {
	if len(a.Sources) > 0 || a.Ref != "" || a.Pass {
		return false
	}
	return a.Local || len(a.MachineIDs) > 0 || len(a.Machines) > 0 || len(a.LocalReadings) > 0 || LocalAccountOriginMachine(a) != ""
}

// NonLocalAccounts filters out machine-local subscription rows so unmatched third-party custom gateways
// never inherit a computer's own subscription headroom.
func NonLocalAccounts(accounts []proto.UsageAccount) []proto.UsageAccount {
	if len(accounts) == 0 {
		return nil
	}
	var out []proto.UsageAccount
	for _, a := range accounts {
		if IsLocalOnlyAccount(a) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// HasLocalOnlyAccountForProvider reports whether accounts contains at least one machine-local subscription row for provider.
func HasLocalOnlyAccountForProvider(accounts []proto.UsageAccount, provider string) bool {
	target := CanonicalProvider(provider)
	if target == "" {
		return false
	}
	for _, a := range accounts {
		if CanonicalProvider(a.Provider) == target && IsLocalOnlyAccount(a) {
			return true
		}
	}
	return false
}

// InventoryModelRecovery reports when a blocked gateway model answer may take work again: the account or model
// cooldown and the model's available_at, then an applicable quota-window reset only for a temporary quota hold.
func InventoryModelRecovery(a proto.GatewayAccount, m proto.GatewayModelAvailability, model string, cooling bool, now time.Time) *time.Time {
	var soonest *time.Time
	add := func(at time.Time) {
		if !at.After(now) || soonest != nil && !at.Before(*soonest) {
			return
		}
		t := at
		soonest = &t
	}
	if cooling && a.CooldownUntil != nil && ModelRecoveryPlausible(m) {
		add(*a.CooldownUntil)
	}
	add(m.CooldownUntil)
	add(m.AvailableAt)
	if soonest != nil || !ModelQuotaHold(m) || !ModelRecoveryPlausible(m) {
		return soonest
	}
	for _, w := range a.Windows {
		if w.ResetsAt != nil && GatewayWindowAppliesToModel(w, model) {
			add(*w.ResetsAt)
		}
	}
	return soonest
}

// ModelRecoveryPlausible is false when the answer says the model is unsupported or its selectability is unknown.
func ModelRecoveryPlausible(m proto.GatewayModelAvailability) bool {
	return m.Capability != "unsupported" && m.State != "unsupported" && m.State != "unknown" && m.Selectable != "unknown"
}

// ModelQuotaHold reports whether a gateway model availability state represents a temporary quota or rate hold.
func ModelQuotaHold(m proto.GatewayModelAvailability) bool {
	switch m.State {
	case "cooldown", "exhausted", "restricted":
		return true
	}
	switch m.Reason {
	case "upstream_quota", "five_hour", "weekly", "rate_limited", "account_hold", "quota_gate":
		return true
	}
	return false
}

// GatewayWindowAppliesToModel reports whether a gateway inventory window applies to model.
func GatewayWindowAppliesToModel(w proto.GatewayWindow, model string) bool {
	switch strings.ToLower(strings.TrimSpace(w.Scope)) {
	case "", "account":
		return true
	case "model":
		name := strings.TrimSpace(w.ScopedModel)
		return name != "" && WindowForModel(proto.UsageWindow{Model: name}, model)
	default:
		return false
	}
}

// InventoryRecovery reports when an account the gateway cannot schedule may take work again.
func InventoryRecovery(a proto.GatewayAccount, cooling bool, now time.Time) *time.Time {
	if cooling && a.CooldownUntil != nil {
		t := *a.CooldownUntil
		return &t
	}
	var soonest *time.Time
	for _, w := range a.Windows {
		if w.ResetsAt != nil && w.ResetsAt.After(now) && (soonest == nil || w.ResetsAt.Before(*soonest)) {
			t := *w.ResetsAt
			soonest = &t
		}
	}
	return soonest
}

// PaceWindow holds one window length's start share and owner reserve.
type paceWindow struct {
	start, reserve float64
}

var (
	paceShort = paceWindow{start: 0.2, reserve: 0.15}     // 5-hour window
	paceLong  = paceWindow{start: 1.0 / 7, reserve: 0.10} // weekly window
)

// NoReadingHeadroom is what one schedulable account with no window reading counts (0.17).
var NoReadingHeadroom = paceShort.start * (1 - paceShort.reserve)

// PaceParams returns the start share and owner reserve for a window of length minutes.
func PaceParams(minutes int) (start, reserve float64) {
	p := paceFor(minutes)
	return p.start, p.reserve
}

func paceFor(minutes int) paceWindow {
	if minutes < 24*60 {
		return paceShort
	}
	return paceLong
}

// UsageWindowMinutes derives a window's length in minutes from its label ("5h", "7d") or WindowMinutes.
func UsageWindowMinutes(w proto.UsageWindow) int {
	label := strings.TrimSpace(strings.ToLower(w.Label))
	if n := len(label); n > 1 {
		var v int
		ok := true
		for _, r := range label[:n-1] {
			if r < '0' || r > '9' {
				ok = false
				break
			}
			v = v*10 + int(r-'0')
		}
		if ok && v > 0 {
			switch label[n-1] {
			case 'm':
				return v
			case 'h':
				return v * 60
			case 'd':
				return v * 24 * 60
			}
		}
	}
	return w.WindowMinutes
}

// WindowHeadroomFor computes one window's headroom in percentage points and recovery time under policy.
func WindowHeadroomFor(w proto.UsageWindow, now time.Time, policy, orderedPolicy string) (pp float64, recovers time.Time, ok bool) {
	minutes := UsageWindowMinutes(w)
	if minutes <= 0 {
		return 0, time.Time{}, false
	}
	p := paceFor(minutes)
	allowed := float64((1 - p.reserve) * 100)
	ordered := policy == orderedPolicy
	if w.ResetsAt == nil || w.ResetsAt.IsZero() || w.ResetsAt.Unix() <= 0 {
		if w.UsedPercent != 0 {
			return 0, time.Time{}, false
		}
		if ordered {
			return allowed, now, true
		}
		return p.start * allowed, now, true
	}
	length := time.Duration(minutes) * time.Minute
	left := w.ResetsAt.Sub(now)
	if left <= 0 || left > length {
		return 0, time.Time{}, false
	}
	if ordered {
		pp = allowed - w.UsedPercent
		if pp > 0 {
			return pp, now, true
		}
		return pp, *w.ResetsAt, true
	}
	elapsed := float64(length-left) / float64(length)
	share := max(elapsed, p.start)
	pp = share*allowed - w.UsedPercent
	if pp > 0 {
		return pp, now, true
	}
	need := w.UsedPercent / allowed
	start := w.ResetsAt.Add(-length)
	recovers = *w.ResetsAt
	if need < 1 {
		if at := start.Add(time.Duration(need * float64(length))); at.Before(recovers) {
			recovers = at
		}
	}
	return pp, recovers, true
}

// GatewayModelAnswer finds an account's availability record for model by ID or reported public alias.
func GatewayModelAnswer(a proto.GatewayAccount, model string) (proto.GatewayModelAvailability, bool) {
	for _, answer := range a.ModelAvailability {
		if proto.SameLauncherModel(answer.Model, model) {
			return answer, true
		}
		for _, public := range answer.PublicModels {
			if proto.SameLauncherModel(public, model) {
				return answer, true
			}
		}
	}
	return proto.GatewayModelAvailability{}, false
}

// GatewayModelSelectableNow reports whether a gateway model availability answer permits immediate work.
func GatewayModelSelectableNow(m proto.GatewayModelAvailability, now time.Time) bool {
	if m.CooldownUntil.After(now) || m.AvailableAt.After(now) {
		return false
	}
	switch m.Selectable {
	case "", "yes":
	default:
		return false
	}
	switch m.State {
	case "", "available":
	default:
		return false
	}
	switch m.Capability {
	case "unsupported":
		return false
	case "unknown":
		return m.Selectable == "yes" || m.State == "available"
	default:
		return true
	}
}

// AccountWindowForModel matches an account's usage window against model, honoring Antigravity family scopes.
func AccountWindowForModel(a proto.UsageAccount, w proto.UsageWindow, model string) bool {
	if CanonicalProvider(a.Provider) != "antigravity" {
		return WindowForModel(w, model)
	}
	family := proto.ModelFamily(proto.ChannelModel{}, strings.TrimSpace(model))
	switch a.AntigravityQuotaScope(w) {
	case "gemini":
		return family == "gemini"
	case "claude/gpt":
		return family == "claude" || family == "gpt"
	default:
		return w.Model == "" || model != "" && proto.SameLauncherModel(w.Model, model)
	}
}

// AccountStale reports whether a usage account reading is stale at now.
func AccountStale(a proto.UsageAccount, now time.Time) bool {
	return a.Stale || a.StaleAt != nil && !now.Before(*a.StaleAt)
}

// AccountHeadroomFor returns an account's tightest applicable window headroom, usage percent, pace recovery, and reset.
func AccountHeadroomFor(a proto.UsageAccount, model string, now time.Time, policy, orderedPolicy string) (float64, float64, time.Time, time.Time, bool) {
	var (
		least, leastUsed         float64
		recovers, exhaustedUntil time.Time
		found                    bool
	)
	for _, w := range a.Windows {
		if !AccountWindowForModel(a, w, model) {
			continue
		}
		pp, at, ok := WindowHeadroomFor(w, now, policy, orderedPolicy)
		if !ok {
			continue
		}
		if !found || pp < least {
			least, leastUsed = pp, w.UsedPercent
		}
		if pp <= 0 && at.After(recovers) {
			recovers = at
		}
		if !a.CreditsAvailable && w.UsedPercent >= 100 && w.ResetsAt != nil && w.ResetsAt.After(exhaustedUntil) {
			exhaustedUntil = *w.ResetsAt
		}
		found = true
	}
	return least, leastUsed, recovers, exhaustedUntil, found
}

// IsOfficialOpenAIAPI reports whether base points to api.openai.com.
func IsOfficialOpenAIAPI(base string) bool {
	u, err := url.Parse(strings.TrimSpace(base))
	return err == nil && strings.EqualFold(u.Hostname(), "api.openai.com")
}

// IsQuotaProvider reports whether p is one of the quota-tracked subscription providers.
func IsQuotaProvider(p string) bool {
	return p == "claude" || p == "codex" || p == "antigravity"
}

// MatchesLocalAccountMachine reports whether local usage account a belongs to one of machineIDs/machineNames.
func MatchesLocalAccountMachine(a proto.UsageAccount, machineIDs, machineNames []string) bool {
	if len(a.MachineIDs) > 0 {
		for _, mid := range a.MachineIDs {
			if slices.Contains(machineIDs, mid.String()) {
				return true
			}
		}
		return false
	}
	originID := LocalAccountOriginMachine(a)
	if originID != "" && len(a.Machines) <= 1 {
		return slices.Contains(machineIDs, originID)
	}
	if originID != "" || len(a.Machines) > 0 {
		if originID != "" && slices.Contains(machineIDs, originID) {
			return true
		}
		for _, name := range a.Machines {
			if slices.Contains(machineNames, name) {
				return true
			}
		}
		return false
	}
	return len(a.Sources) == 0 && a.Ref == "" && !a.Pass
}

// LocalQuotaSource maps a launcher's QuotaScope/name to its node usage source key.
func LocalQuotaSource(provider string, target proto.Launcher) string {
	launcher, scope := target.Name, target.QuotaScope
	if target.Assistant && target.Source != "" && proto.MatchesRuntimeQuotaScope(scope, target.Source, launcher) {
		return "runtime:" + target.Source
	}
	switch provider {
	case "codex":
		if key, ok := strings.CutPrefix(scope, "codex:"); ok {
			return key
		}
	case "claude":
		if key, ok := strings.CutPrefix(scope, "claude:"); ok && key != "" {
			return "claude-cli:" + key
		}
	case "antigravity":
		if id, ok := strings.CutPrefix(launcher, "agy@"); ok && id != "" {
			if source := proto.AgyProfileUsageSource(proto.AgyProfileID(id)); scope == source {
				return source
			}
			return ""
		}
		if launcher == "agy" && (scope == "" || proto.MatchesRuntimeQuotaScope(scope, "agy", launcher)) {
			return "runtime:agy"
		}
		if scope == "" {
			return proto.AgyLauncherUsageSource(launcher)
		}
	}
	return ""
}

// PoolAccounts keeps usage rows reported by gateway source.
func PoolAccounts(accounts []proto.UsageAccount, source string) []proto.UsageAccount {
	var out []proto.UsageAccount
	for _, a := range accounts {
		if strings.HasPrefix(a.Ref, source+":") || strings.HasPrefix(a.Origin, source+":") || strings.HasPrefix(a.Origin, source+"#") {
			out = append(out, a)
		}
	}
	return out
}

// PoolWindowsCoverInventory reports whether window rows cover every fresh enabled seat in a gateway pool.
func PoolWindowsCoverInventory(accounts []proto.UsageAccount, inventory proto.GatewayAccounts, source, provider string) bool {
	for _, src := range inventory.Sources {
		if src.ID == source && (!src.Complete || src.Error != "") {
			return false
		}
	}
	for _, seat := range inventory.Accounts {
		if seat.Source != source || CanonicalProvider(seat.Provider) != provider || seat.Status == "disabled" {
			continue
		}
		ref := seat.Source + ":" + seat.AccountID
		if seat.Stale || !slices.ContainsFunc(accounts, func(a proto.UsageAccount) bool {
			return CanonicalProvider(a.Provider) == provider && a.Ref == ref
		}) {
			return false
		}
	}
	return true
}
