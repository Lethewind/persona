package quotaroute

import (
	"slices"
	"strings"
	"time"
)

// Schema is the quota document version this package reads.
const Schema = "quota/1"

// Pool kinds.
const (
	KindMetered   = "metered"   // accounts with rate-limit windows
	KindUnlimited = "unlimited" // no window to run out of
	KindPrepaid   = "prepaid"   // a balance that is spent down
)

// Route policies: how the source spreads work over a pool's account buckets.
const (
	PolicyBestBucket = "best_bucket" // the source sends work to the bucket with the most room
	PolicyRoundRobin = "round_robin" // the source takes the buckets in turn
	PolicySticky     = "sticky"      // a caller stays on the bucket it is bound to
	PolicyUnknown    = "unknown"     // the source did not say: the worst schedulable bucket is assumed
)

// Tier quota classes (assistantwire.ModelTier.QuotaClass).
const (
	ClassExecution = "execution"
	ClassJudgment  = "judgment"
)

// Pool is one group of account buckets a set of launchers draws on. It is read through its methods: Parse and Derive
// are the only ways to make one.
type Pool struct {
	id       string
	provider string
	poolKind string
	// routePolicy is PolicyUnknown when the source did not say.
	routePolicy string
	// launchers are the launchers whose work this pool carries.
	launchers []string
	// models are globs of the models the pool serves; none: every model.
	models []string
	// healthy false: the source cannot send work to the pool now. True when the source did not say.
	healthy        bool
	maxConcurrency *int
	accountBuckets []AccountBucket
	// routingScore is the source's own score, 0 to 100. It can only lower the hub's score, never raise it.
	routingScore *float64
	// guardrail is the pool-level protection reading, when the source sent one.
	guardrail    Guardrail
	hasGuardrail bool
}

// AccountBucket is one account's allowance inside a pool.
type AccountBucket struct {
	id        string
	accountID string
	plan      string
	// schedulable false: the source does not send work to this account. True when the source did not say.
	schedulable   bool
	cooldownUntil *time.Time
	windows       []Window
	modelBuckets  []ModelBucket
	routingScore  *float64
	// creditsAvailable: a metered subscription account that still has spendable credits after its windows hit their line.
	creditsAvailable bool
	// guardrail is the account's own protection reading, when the source sent one.
	guardrail    AccountGuardrail
	hasGuardrail bool
}

// ModelBucket is an allowance the account keeps for some models next to its own windows.
//
// exclusive is exactly what the source declared, false when it said nothing. False: the model's use counts against
// the model bucket and the account's windows at the same time, so both must have room. True: for a matching model the
// bucket's windows replace the account's windows of the same length; account windows of another length still apply.
// Either way a model the bucket does not name is measured by the account's windows alone.
type ModelBucket struct {
	id           string
	models       []string
	exclusive    bool
	windows      []Window
	routingScore *float64
}

// Window is one rate-limit window: its length, the share used, when it resets (nil: unknown) and the source's own
// protection line (nil: the default reserve).
type Window struct {
	windowMinutes  int
	usedPercent    float64
	resetsAt       *time.Time
	protectPercent *float64
}

// Snapshot is a checked quota document with the time its numbers were sampled.
type Snapshot struct {
	sampledAt       time.Time
	ttl             time.Duration
	pools           []Pool
	guardrails      []Guardrail
	modelGuardrails []Guardrail
}

// Pools are the document's pools, in its order.
func (s Snapshot) Pools() []Pool { return s.pools }

// Guardrails returns copies of the provider-wide rules in document order.
func (s Snapshot) Guardrails() []Guardrail { return cloneGuardrails(s.guardrails) }

// ModelGuardrails returns copies of the model-specific rules in document order.
func (s Snapshot) ModelGuardrails() []Guardrail { return cloneGuardrails(s.modelGuardrails) }

// ProviderGuardrail returns the first provider-wide guardrail in document order.
func (s Snapshot) ProviderGuardrail(provider string) (Guardrail, bool) {
	return matchingProviderGuardrail(s.guardrails, provider)
}

// PoolGuardrail looks up the pool's guardrail without a specific model.
func (s Snapshot) PoolGuardrail(p Pool) (Guardrail, bool) {
	return s.PoolGuardrailForModel(p, "")
}

// PoolGuardrailForModel prefers the attached rule, then the first model match, then the provider rule.
func (s Snapshot) PoolGuardrailForModel(p Pool, model string) (Guardrail, bool) {
	return Query{docGuardrails: s.guardrails, modelGuardrails: s.modelGuardrails, model: model}.poolGuardrail(p)
}

// ID is the pool's id in its document (DerivedPoolID for a derived pool).
func (p Pool) ID() string { return p.id }

// Provider is the provider the pool belongs to.
func (p Pool) Provider() string { return p.provider }

// Guardrail is the pool-level guardrail attached to this pool. It does not fall back to the document's top-level
// list; use Snapshot.PoolGuardrail for that.
func (p Pool) Guardrail() (Guardrail, bool) {
	return p.guardrail.clone(), p.hasGuardrail
}

// Guardrail is the account-level guardrail attached to this bucket. It exposes no account identifier.
func (b AccountBucket) Guardrail() (AccountGuardrail, bool) {
	return b.guardrail.clone(), b.hasGuardrail
}

// Unlimited reports whether the pool has no window to run out of.
func (p Pool) Unlimited() bool { return p.poolKind == KindUnlimited }

// Healthy reports whether the source can send work to the pool now.
func (p Pool) Healthy() bool { return p.healthy }

// Launchers are the launchers whose work the pool carries.
func (p Pool) Launchers() []string { return slices.Clone(p.launchers) }

// Buckets is how many account buckets the pool lists.
func (p Pool) Buckets() int { return len(p.accountBuckets) }

// staleFloor is the shortest age at which a snapshot turns stale, whatever its ttl.
const staleFloor = 15 * time.Minute

// Stale reports whether the snapshot is too old to route by: older than twice its ttl, and at least staleFloor.
func (s Snapshot) Stale(now time.Time) bool {
	return now.Sub(s.sampledAt) > max(2*s.ttl, staleFloor)
}

// Serves reports whether the pool carries launcher's work on model. A pool that lists no launcher carries none. One
// that lists no model, or the glob "*", serves every model, the launcher's default one (model "") included; one that
// names its models serves only a candidate whose model is known and matches.
func (p Pool) Serves(launcher, model string) bool {
	launcher = strings.TrimSpace(launcher)
	found := false
	for _, l := range p.launchers {
		if l == launcher {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	return len(p.models) == 0 || slices.Contains(p.models, "*") || MatchModel(p.models, model)
}

// MatchModel reports whether model matches one of the globs. A glob's * stands for any run of characters and ? for
// one; letters match whatever their case. An empty model matches nothing.
func MatchModel(globs []string, model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return false
	}
	for _, g := range globs {
		if globMatch(strings.ToLower(strings.TrimSpace(g)), model) {
			return true
		}
	}
	return false
}

// globMatch matches s against pattern with * and ?, iteratively (no backtracking blow-up on many stars).
func globMatch(pattern, s string) bool {
	p, i, star, mark := 0, 0, -1, 0
	for i < len(s) {
		switch {
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == s[i]):
			p++
			i++
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, i
			p++
		case star >= 0:
			p = star + 1
			mark++
			i = mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
