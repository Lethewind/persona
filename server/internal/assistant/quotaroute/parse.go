package quotaroute

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// The most a quota document may carry. What is beyond a limit is left out, as an invalid element is.
const (
	PoolsMost          = 64
	AccountBucketsMost = 500 // per pool
	ModelBucketsMost   = 16  // per account bucket
	WindowsMost        = 8   // per bucket
	LaunchersMost      = 32  // per pool
	PoolModelsMost     = 32  // per pool
	BucketModelsMost   = 16  // per model bucket
	BytesMost          = 4 << 20

	ttlDefault = 300 * time.Second
	ttlLeast   = 60 * time.Second
	ttlMost    = 3600 * time.Second

	nameMost = 128 // a launcher name, a model glob, an account id, a plan
)

var (
	idPattern       = lazyre.New(`^[a-z0-9][a-z0-9_./-]{0,63}$`)
	providerPattern = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
)

type rawDocument struct {
	Schema          string            `json:"schema"`
	SampledAt       *time.Time        `json:"sampled_at"`
	TTLSeconds      *float64          `json:"ttl_seconds"`
	Pools           []json.RawMessage `json:"pools"`
	Guardrails      []json.RawMessage `json:"guardrails"`
	ModelGuardrails []json.RawMessage `json:"model_guardrails"`
}

type rawPool struct {
	ID             string            `json:"id"`
	Provider       string            `json:"provider"`
	PoolKind       string            `json:"pool_kind"`
	RoutePolicy    *string           `json:"route_policy"`
	Launchers      []json.RawMessage `json:"launchers"`
	Models         []json.RawMessage `json:"models"`
	Healthy        *bool             `json:"healthy"`
	MaxConcurrency *float64          `json:"max_concurrency"`
	AccountBuckets []json.RawMessage `json:"account_buckets"`
	RoutingScore   *float64          `json:"routing_score"`
	Guardrail      json.RawMessage   `json:"guardrail"`
}

type rawAccountBucket struct {
	ID            string            `json:"id"`
	AccountID     string            `json:"account_id"`
	Plan          string            `json:"plan"`
	Schedulable   *bool             `json:"schedulable"`
	CooldownUntil *time.Time        `json:"cooldown_until"`
	Windows       []json.RawMessage `json:"windows"`
	ModelBuckets  []json.RawMessage `json:"model_buckets"`
	RoutingScore  *float64          `json:"routing_score"`
	Guardrail     json.RawMessage   `json:"guardrail"`
}

type rawModelBucket struct {
	ID           string            `json:"id"`
	Models       []json.RawMessage `json:"models"`
	Exclusive    *bool             `json:"exclusive"`
	Windows      []json.RawMessage `json:"windows"`
	RoutingScore *float64          `json:"routing_score"`
}

type rawWindow struct {
	WindowMinutes  *float64   `json:"window_minutes"`
	UsedPercent    *float64   `json:"used_percent"`
	ResetsAt       *time.Time `json:"resets_at"`
	ProtectPercent *float64   `json:"protect_percent"`
}

type rawGuardrail struct {
	ID                  string            `json:"id"`
	Provider            string            `json:"provider"`
	Models              json.RawMessage   `json:"models"`
	Mode                string            `json:"mode"`
	Level               string            `json:"level"`
	PausedWorkloads     []json.RawMessage `json:"paused_workloads"`
	Warning             bool              `json:"warning"`
	WindowMinutes       *float64          `json:"window_minutes"`
	ObservedPercent     *float64          `json:"observed_percent"`
	MaxObservedPercent  *float64          `json:"max_observed_percent"`
	ThresholdPercent    *float64          `json:"threshold_percent"`
	ActiveAccounts      *float64          `json:"active_accounts"`
	SchedulableAccounts *float64          `json:"schedulable_accounts"`
	ParkedAccounts      *float64          `json:"parked_accounts"`
	ExcludedAccounts    *float64          `json:"excluded_accounts"`
	UnobservedAccounts  *float64          `json:"unobserved_accounts"`
	Incomplete          bool              `json:"incomplete"`
	Reason              string            `json:"reason"`
}

type rawAccountGuardrail struct {
	Schedulable     *bool    `json:"schedulable"`
	Excluded        bool     `json:"excluded"`
	Level           string   `json:"level"`
	ObservedPercent *float64 `json:"observed_percent"`
	Warning         bool     `json:"warning"`
	Reason          string   `json:"reason"`
}

// Parse checks a quota document read at readAt. ok is false when raw is not a quota/1 document at all (absent, too
// large, not an object, another schema): the caller then derives the buckets from the account windows instead.
//
// Inside a document nothing is repaired. An element that is malformed, lacks a required field, carries a value out of
// range or repeats an id is left out together with what it holds, and so is every element beyond a limit; the rest of
// the document stands. Only ttl_seconds is brought into its range (60 to 3600, 300 when absent), and a sample time in
// the future or absent counts as readAt.
func Parse(raw []byte, readAt time.Time) (Snapshot, bool) {
	if len(raw) == 0 || len(raw) > BytesMost {
		return Snapshot{}, false
	}
	var doc rawDocument
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Schema != Schema {
		return Snapshot{}, false
	}
	snap := Snapshot{sampledAt: readAt.UTC(), ttl: ttlDefault}
	if doc.SampledAt != nil && !doc.SampledAt.IsZero() && doc.SampledAt.Before(readAt) {
		snap.sampledAt = doc.SampledAt.UTC()
	}
	if t := doc.TTLSeconds; t != nil && finite(*t) {
		// Brought into range as a number first: a huge value must not overflow the conversion to a duration.
		seconds := min(max(*t, ttlLeast.Seconds()), ttlMost.Seconds())
		snap.ttl = time.Duration(seconds * float64(time.Second))
	}
	seen := map[string]bool{}
	for _, item := range doc.Pools {
		if len(snap.pools) >= PoolsMost {
			break
		}
		if p, ok := parsePool(item); ok && !seen[p.id] {
			seen[p.id] = true
			snap.pools = append(snap.pools, p)
		}
	}
	snap.guardrails = parseGuardrails(doc.Guardrails, false)
	snap.modelGuardrails = parseGuardrails(doc.ModelGuardrails, true)
	return snap, true
}

// Each document list has its own ID namespace and limit.
func parseGuardrails(items []json.RawMessage, requireModels bool) []Guardrail {
	var out []Guardrail
	seen := map[string]bool{}
	for _, item := range items {
		if len(out) >= GuardrailsMost {
			break
		}
		if g, ok := parseGuardrail(item, "", requireModels); ok && !seen[g.id] {
			seen[g.id] = true
			out = append(out, g)
		}
	}
	return out
}

func parsePool(item json.RawMessage) (Pool, bool) {
	var in rawPool
	if json.Unmarshal(item, &in) != nil || !idPattern.MatchString(in.ID) || !providerPattern.MatchString(in.Provider) {
		return Pool{}, false
	}
	switch in.PoolKind {
	case KindMetered, KindUnlimited, KindPrepaid:
	default:
		return Pool{}, false
	}
	p := Pool{id: in.ID, provider: in.Provider, poolKind: in.PoolKind, routePolicy: PolicyUnknown, healthy: true}
	if in.RoutePolicy != nil {
		switch *in.RoutePolicy {
		case PolicyBestBucket, PolicyRoundRobin, PolicySticky, PolicyUnknown:
			p.routePolicy = *in.RoutePolicy
		default:
			return Pool{}, false
		}
	}
	if in.Healthy != nil {
		p.healthy = *in.Healthy
	}
	if in.MaxConcurrency != nil {
		n := *in.MaxConcurrency
		if !finite(n) || n < 1 || n != math.Trunc(n) || n > 1<<20 {
			return Pool{}, false
		}
		v := int(n)
		p.maxConcurrency = &v
	}
	var ok bool
	if p.routingScore, ok = percentField(in.RoutingScore); !ok {
		return Pool{}, false
	}
	p.launchers = names(in.Launchers, LaunchersMost)
	p.models = names(in.Models, PoolModelsMost)
	seen := map[string]bool{}
	for _, item := range in.AccountBuckets {
		if len(p.accountBuckets) >= AccountBucketsMost {
			break
		}
		if b, ok := parseAccountBucket(item); ok && !seen[b.id] {
			seen[b.id] = true
			p.accountBuckets = append(p.accountBuckets, b)
		}
	}
	if g, ok := parseGuardrail(in.Guardrail, in.Provider, false); ok {
		p.guardrail, p.hasGuardrail = g, true
	}
	return p, true
}

func parseAccountBucket(item json.RawMessage) (AccountBucket, bool) {
	var in rawAccountBucket
	if json.Unmarshal(item, &in) != nil || !idPattern.MatchString(in.ID) || !plainName(in.AccountID, true) || !plainName(in.Plan, true) {
		return AccountBucket{}, false
	}
	b := AccountBucket{id: in.ID, accountID: in.AccountID, plan: in.Plan, schedulable: true}
	if in.Schedulable != nil {
		b.schedulable = *in.Schedulable
	}
	if in.CooldownUntil != nil && !in.CooldownUntil.IsZero() {
		t := in.CooldownUntil.UTC()
		b.cooldownUntil = &t
	}
	var ok bool
	if b.routingScore, ok = percentField(in.RoutingScore); !ok {
		return AccountBucket{}, false
	}
	b.windows = parseWindows(in.Windows)
	seen := map[string]bool{}
	for _, item := range in.ModelBuckets {
		if len(b.modelBuckets) >= ModelBucketsMost {
			break
		}
		if m, ok := parseModelBucket(item); ok && !seen[m.id] {
			seen[m.id] = true
			b.modelBuckets = append(b.modelBuckets, m)
		}
	}
	if g, ok := parseAccountGuardrail(in.Guardrail); ok {
		b.guardrail, b.hasGuardrail = g, true
	}
	return b, true
}

// Only an attached guardrail can omit its ID and inherit its pool's provider.
func parseGuardrail(item json.RawMessage, inheritedProvider string, requireModels bool) (Guardrail, bool) {
	item = bytes.TrimSpace(item)
	if len(item) == 0 || item[0] != '{' {
		return Guardrail{}, false
	}
	var in rawGuardrail
	if json.Unmarshal(item, &in) != nil {
		return Guardrail{}, false
	}
	attached := inheritedProvider != ""
	if (!attached || in.ID != "") && !idPattern.MatchString(in.ID) {
		return Guardrail{}, false
	}
	provider := in.Provider
	if provider == "" {
		provider = inheritedProvider
	}
	if !providerPattern.MatchString(provider) {
		return Guardrail{}, false
	}
	if in.Mode != GuardrailModeSoftTiered && in.Mode != GuardrailModeHardPool {
		return Guardrail{}, false
	}
	var models []string
	if requireModels {
		var items []json.RawMessage
		if json.Unmarshal(in.Models, &items) != nil {
			return Guardrail{}, false
		}
		models = names(items, PoolModelsMost)
		// A malformed scope must never widen a document rule to the whole provider.
		if len(models) == 0 {
			return Guardrail{}, false
		}
	}
	if !plainName(in.Reason, true) {
		return Guardrail{}, false
	}
	observed, ok := percentField(in.ObservedPercent)
	if !ok {
		return Guardrail{}, false
	}
	maxObserved, ok := percentField(in.MaxObservedPercent)
	if !ok {
		return Guardrail{}, false
	}
	threshold, ok := percentField(in.ThresholdPercent)
	if !ok {
		return Guardrail{}, false
	}
	window, ok := guardrailWindow(in.WindowMinutes)
	if !ok {
		return Guardrail{}, false
	}
	active, ok := guardrailCount(in.ActiveAccounts)
	if !ok {
		return Guardrail{}, false
	}
	schedulable, ok := guardrailCount(in.SchedulableAccounts)
	if !ok {
		return Guardrail{}, false
	}
	parked, ok := guardrailCount(in.ParkedAccounts)
	if !ok {
		return Guardrail{}, false
	}
	excluded, ok := guardrailCount(in.ExcludedAccounts)
	if !ok {
		return Guardrail{}, false
	}
	unobserved, ok := guardrailCount(in.UnobservedAccounts)
	if !ok {
		return Guardrail{}, false
	}
	return Guardrail{
		id: in.ID, provider: provider, attached: attached, models: models, mode: in.Mode, level: normalizeGuardrailLevel(in.Level),
		paused: parsePausedWorkloads(in.PausedWorkloads), warning: in.Warning, window: window,
		observed: observed, maxObserved: maxObserved, threshold: threshold,
		active: active, schedulable: schedulable, parked: parked, excluded: excluded, unobserved: unobserved,
		incomplete: in.Incomplete, reason: in.Reason,
	}, true
}

func parseAccountGuardrail(item json.RawMessage) (AccountGuardrail, bool) {
	item = bytes.TrimSpace(item)
	if len(item) == 0 || item[0] != '{' {
		return AccountGuardrail{}, false
	}
	var in rawAccountGuardrail
	if json.Unmarshal(item, &in) != nil || !plainName(in.Reason, true) {
		return AccountGuardrail{}, false
	}
	observed, ok := percentField(in.ObservedPercent)
	if !ok {
		return AccountGuardrail{}, false
	}
	a := AccountGuardrail{schedulable: true, excluded: in.Excluded, level: normalizeGuardrailLevel(in.Level),
		observed: observed, warning: in.Warning, reason: in.Reason}
	if in.Schedulable != nil {
		a.schedulable = *in.Schedulable
	}
	return a, true
}

func parsePausedWorkloads(items []json.RawMessage) []string {
	var out []string
	seen := map[string]bool{}
	for _, item := range items {
		var workload string
		if json.Unmarshal(item, &workload) != nil || seen[workload] {
			continue
		}
		switch workload {
		case WorkloadBackgroundRoutine, WorkloadSubagentBatch, WorkloadInteractiveMain:
		default:
			continue
		}
		seen[workload] = true
		out = append(out, workload)
	}
	return out
}

func guardrailWindow(p *float64) (int, bool) {
	if p == nil {
		return 0, true
	}
	v := *p
	if !finite(v) || v < 1 || v != math.Trunc(v) || v > 1<<31-1 {
		return 0, false
	}
	return int(v), true
}

func guardrailCount(p *float64) (int, bool) {
	if p == nil {
		return 0, true
	}
	v := *p
	if !finite(v) || v < 0 || v != math.Trunc(v) || v > 1<<31-1 {
		return 0, false
	}
	return int(v), true
}

func parseModelBucket(item json.RawMessage) (ModelBucket, bool) {
	var in rawModelBucket
	if json.Unmarshal(item, &in) != nil || !idPattern.MatchString(in.ID) {
		return ModelBucket{}, false
	}
	// Exclusive is the source's own word and false without one: no model is ever assumed exclusive here.
	m := ModelBucket{id: in.ID, exclusive: in.Exclusive != nil && *in.Exclusive, models: names(in.Models, BucketModelsMost)}
	if len(m.models) == 0 {
		return ModelBucket{}, false // a bucket that names no model measures none
	}
	var ok bool
	if m.routingScore, ok = percentField(in.RoutingScore); !ok {
		return ModelBucket{}, false
	}
	m.windows = parseWindows(in.Windows)
	if len(m.windows) == 0 {
		return ModelBucket{}, false // a bucket with no valid window measures nothing, and must not take a place
	}
	return m, true
}

func parseWindows(items []json.RawMessage) []Window {
	var out []Window
	for _, item := range items {
		if len(out) >= WindowsMost {
			break
		}
		var in rawWindow
		if json.Unmarshal(item, &in) != nil || in.WindowMinutes == nil || in.UsedPercent == nil {
			continue
		}
		minutes, used := *in.WindowMinutes, *in.UsedPercent
		if !finite(minutes) || minutes < 1 || minutes != math.Trunc(minutes) || minutes > 366*24*60 ||
			!finite(used) || used < 0 || used > 100 {
			continue
		}
		protect, ok := percentField(in.ProtectPercent)
		if !ok {
			continue
		}
		w := Window{windowMinutes: int(minutes), usedPercent: used, protectPercent: protect}
		if in.ResetsAt != nil && !in.ResetsAt.IsZero() && in.ResetsAt.Unix() > 0 {
			t := in.ResetsAt.UTC()
			w.resetsAt = &t
		}
		out = append(out, w)
	}
	return out
}

// names keeps the valid names of a list, in order and without repeats, up to most.
func names(items []json.RawMessage, most int) []string {
	var out []string
	seen := map[string]bool{}
	for _, item := range items {
		if len(out) >= most {
			break
		}
		var s string
		if json.Unmarshal(item, &s) != nil || !plainName(s, false) || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// plainName reports whether s is a short name with no space around it and no control character.
func plainName(s string, emptyOK bool) bool {
	if s == "" {
		return emptyOK
	}
	if len(s) > nameMost || strings.TrimSpace(s) != s {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// percentField is an optional number from 0 to 100: nil when absent, not ok when out of range.
func percentField(p *float64) (*float64, bool) {
	if p == nil {
		return nil, true
	}
	if !finite(*p) || *p < 0 || *p > 100 {
		return nil, false
	}
	v := *p
	return &v, true
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
