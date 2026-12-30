// Package workflowbudget enforces durable per-workflow/lineage budgets across retries,
// nested spawns, model switches, and Manager restarts, defaulting to non-blocking shadow mode.
//
//persona:layer application
package workflowbudget

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	maxCostUSD               = 1e9
	maxPolicyCostUSD         = 1_000_000.0
	maxPolicyTokens          = int64(1_000_000_000_000_000)
	maxPolicyDeadlineSeconds = int64(10 * 365 * 86400)
	maxPolicySmallInt        = 1_000_000
	maxDigestPending         = 256
	maxChargedChildren       = 4096
	maxShadowWarnEntries     = 1024
)

type (
	Mode      struct{ code string }
	State     struct{ code string }
	Dimension struct{ code string }
	ScopeKind struct{ code string }
)

var (
	ModeShadow, ModeEnforce, ModeOff                        = Mode{"shadow"}, Mode{"enforce"}, Mode{"off"}
	StateActive, StatePaused, StateCompleted                = State{"active"}, State{"paused"}, State{"completed"}
	DimNone, DimTokens, DimCostUSD, DimDeadline             = Dimension{""}, Dimension{"tokens"}, Dimension{"cost_usd"}, Dimension{"deadline"}
	DimAttempts, DimDepth, DimChildren, DimGlobalDailySpend = Dimension{"attempts"}, Dimension{"depth"}, Dimension{"children"}, Dimension{"global_daily_spend"}
	ScopeTodoTree, ScopeA2ATree, ScopeLineage               = ScopeKind{"todo_tree"}, ScopeKind{"a2a_tree"}, ScopeKind{"lineage"}
	modesMap                                                = map[string]Mode{"shadow": ModeShadow, "enforce": ModeEnforce, "off": ModeOff}
	statesMap                                               = map[string]State{"active": StateActive, "paused": StatePaused, "completed": StateCompleted}
	dimsMap                                                 = map[string]Dimension{"tokens": DimTokens, "cost_usd": DimCostUSD, "deadline": DimDeadline, "attempts": DimAttempts, "depth": DimDepth, "children": DimChildren, "global_daily_spend": DimGlobalDailySpend}
)

func ParseMode(s string) Mode {
	return cmp.Or(modesMap[strings.ToLower(strings.TrimSpace(s))], ModeShadow)
}
func ParseState(s string) State         { return statesMap[strings.ToLower(strings.TrimSpace(s))] }
func ParseDimension(s string) Dimension { return dimsMap[strings.ToLower(strings.TrimSpace(s))] }
func (m Mode) String() string           { return cmp.Or(m.code, "shadow") }
func (s State) String() string          { return s.code }
func (d Dimension) String() string      { return d.code }
func (k ScopeKind) String() string      { return cmp.Or(k.code, "lineage") }

type Limits struct {
	policy   assistantwire.WorkflowBudgetPolicy
	deadline time.Time
}

func DefaultLimits() Limits {
	return Limits{policy: assistantwire.WorkflowBudgetPolicy{MaxTokens: 20_000_000, MaxCostUSD: 50, DefaultDeadlineSeconds: 86400, MaxAttempts: 20, MaxDepth: 3, MaxChildren: 12}}
}
func NewLimits(p assistantwire.WorkflowBudgetPolicy, deadline time.Time) Limits {
	p.MaxTokens, p.DefaultDeadlineSeconds, p.MaxAttempts, p.MaxDepth, p.MaxChildren = max(p.MaxTokens, 0), max(p.DefaultDeadlineSeconds, 0), max(p.MaxAttempts, 0), max(p.MaxDepth, 0), max(p.MaxChildren, 0)
	if math.IsNaN(p.MaxCostUSD) || math.IsInf(p.MaxCostUSD, 0) || p.MaxCostUSD < 0 {
		p.MaxCostUSD = 0
	} else if p.MaxCostUSD > maxCostUSD {
		p.MaxCostUSD = maxCostUSD
	}
	return Limits{policy: p, deadline: deadline.UTC()}
}
func (l Limits) Policy() assistantwire.WorkflowBudgetPolicy { return l.policy }
func (l Limits) Deadline() time.Time                        { return l.deadline }
func (l Limits) isZero() bool {
	return l.policy == (assistantwire.WorkflowBudgetPolicy{}) && l.deadline.IsZero()
}
func (l Limits) Narrow(c Limits) Limits {
	a, b := l.policy, c.policy
	nar := func(x, y int64) int64 {
		if x > 0 && y > 0 {
			return min(x, y)
		}
		return max(x, y, 0)
	}
	cost := max(a.MaxCostUSD, b.MaxCostUSD, 0)
	if a.MaxCostUSD > 0 && b.MaxCostUSD > 0 {
		cost = min(a.MaxCostUSD, b.MaxCostUSD)
	}
	dead := cmp.Or(l.deadline, c.deadline).UTC()
	if !l.deadline.IsZero() && !c.deadline.IsZero() && c.deadline.Before(l.deadline) {
		dead = c.deadline.UTC()
	}
	return Limits{deadline: dead, policy: assistantwire.WorkflowBudgetPolicy{MaxTokens: nar(a.MaxTokens, b.MaxTokens), MaxCostUSD: cost, DefaultDeadlineSeconds: nar(a.DefaultDeadlineSeconds, b.DefaultDeadlineSeconds), MaxAttempts: int(nar(int64(a.MaxAttempts), int64(b.MaxAttempts))), MaxDepth: int(nar(int64(a.MaxDepth), int64(b.MaxDepth))), MaxChildren: int(nar(int64(a.MaxChildren), int64(b.MaxChildren)))}}
}

type Scope struct {
	workflow       assistantwire.WorkflowID
	lineage        rpc.LineageID
	rootTodo       wireids.TodoID
	originConv     wireids.ConversationID
	scopeKind      ScopeKind
	depth          int
	rootLimits     Limits
	overrideLimits Limits
	hasOverride    bool
}

func NewScope(workflow assistantwire.WorkflowID, kind ScopeKind, lineage rpc.LineageID, rootTodo wireids.TodoID, originConv wireids.ConversationID) Scope {
	return Scope{workflow: workflow, scopeKind: kind, lineage: lineage, rootTodo: rootTodo, originConv: originConv}
}
func (s Scope) WithLimits(l Limits) Scope { s.rootLimits = l; return s }
func (s Scope) Child(tighter Limits) Scope {
	s.depth++
	if !tighter.isZero() {
		s.overrideLimits = s.overrideLimits.Narrow(tighter)
		s.hasOverride = true
	}
	return s
}
func (s Scope) WorkflowID() assistantwire.WorkflowID       { return s.workflow }
func (s Scope) LineageID() rpc.LineageID                   { return s.lineage }
func (s Scope) RootTodoID() wireids.TodoID                 { return s.rootTodo }
func (s Scope) OriginConversation() wireids.ConversationID { return s.originConv }
func (s Scope) ScopeKind() ScopeKind                       { return s.scopeKind }
func (s Scope) Depth() int                                 { return s.depth }
func (s Scope) Limits() Limits                             { return s.rootLimits.Narrow(s.overrideLimits) }

// WorkflowIDForLineage maps a causal rpc.LineageID to its canonical workflow budget identifier.
func WorkflowIDForLineage(lin rpc.LineageID) assistantwire.WorkflowID {
	raw := strings.TrimSpace(string(lin))
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "todo:") || strings.HasPrefix(raw, "a2a:") || strings.HasPrefix(raw, "lin:") {
		return assistantwire.WorkflowID(raw)
	}
	if strings.HasPrefix(raw, "lin_") {
		return assistantwire.WorkflowID("lin:" + strings.TrimPrefix(raw, "lin_"))
	}
	return assistantwire.WorkflowID("lin:" + raw)
}

type scopeCtxKey struct{}

// WithScope attaches s to ctx and propagates its causal lineage_id onto outbound RPC calls
// via rpc.WithLineageIfUnset so cross-hop work shares the same W3-1 lineage.
func WithScope(ctx context.Context, s Scope) context.Context {
	ctx = cmp.Or(ctx, context.Background())
	if s.lineage == "" {
		if caller := rpc.CallerLineage(ctx); rpc.ValidLineageID(caller) {
			s.lineage = caller
		} else if s.workflow != "" && rpc.ValidLineageID(rpc.LineageID(s.workflow)) {
			s.lineage = rpc.LineageID(s.workflow)
		}
	}
	ctx = context.WithValue(ctx, scopeCtxKey{}, s)
	if rpc.ValidLineageID(s.lineage) {
		ctx = rpc.WithLineageIfUnset(ctx, s.lineage)
	}
	return ctx
}

// ExplicitScopeFromContext extracts ONLY an explicit workflow budget Scope attached via WithScope.
// Unlike ScopeFromContext, it never falls back to ambient HTTP/RPC causaltrace lineage IDs.
func ExplicitScopeFromContext(ctx context.Context) (Scope, bool) {
	if ctx == nil {
		return Scope{}, false
	}
	if s, ok := ctx.Value(scopeCtxKey{}).(Scope); ok && s.workflow != "" {
		if s.lineage == "" {
			if caller := rpc.CallerLineage(ctx); rpc.ValidLineageID(caller) {
				s.lineage = caller
			}
		}
		return s, true
	}
	return Scope{}, false
}

// ScopeFromContext extracts an explicit workflow budget Scope from ctx, or falls back to
// an incoming W3-1 causal rpc.CallerLineage(ctx) when present.
func ScopeFromContext(ctx context.Context) (Scope, bool) {
	if s, ok := ExplicitScopeFromContext(ctx); ok {
		return s, true
	}
	if lin := rpc.CallerLineage(ctx); rpc.ValidLineageID(lin) {
		return NewScope(WorkflowIDForLineage(lin), ScopeLineage, lin, "", ""), true
	}
	return Scope{}, false
}

type ReservationRequest struct {
	scope                    Scope
	reserveTokens            int64
	addAttempts, addChildren int
}

func NewReservation(scope Scope, reserveTokens int64, addAttempts, addChildren int) ReservationRequest {
	return ReservationRequest{scope: scope, reserveTokens: max(reserveTokens, 0), addAttempts: max(addAttempts, 0), addChildren: max(addChildren, 0)}
}
func (r ReservationRequest) Scope() Scope { return r.scope }

type ReservationResult struct {
	allowed, shadowBreached, justPaused bool
	dimension                           Dimension
	snapshot                            Snapshot
}

func (r ReservationResult) Allowed() bool        { return r.allowed }
func (r ReservationResult) ShadowBreached() bool { return r.shadowBreached }
func (r ReservationResult) JustPaused() bool     { return r.justPaused }
func (r ReservationResult) Dimension() Dimension { return r.dimension }
func (r ReservationResult) Snapshot() Snapshot   { return r.snapshot }

type UsageDelta struct{ inTok, outTok, crTok, cwTok, costMicro, relRes int64 }

func NewUsageDelta(in, out, cr, cw int64, costUSD float64, releaseReserved int64) UsageDelta {
	var micro int64
	if !math.IsNaN(costUSD) && !math.IsInf(costUSD, 0) && costUSD > 0 {
		micro = int64(math.Round(min(costUSD, maxCostUSD) * 1e6))
	}
	return UsageDelta{inTok: max(in, 0), outTok: max(out, 0), crTok: max(cr, 0), cwTok: max(cw, 0), costMicro: micro, relRes: max(releaseReserved, 0)}
}
func satAddInt64(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

func (u UsageDelta) TotalTokens() int64 {
	return satAddInt64(satAddInt64(u.inTok, u.outTok), satAddInt64(u.crTok, u.cwTok))
}

type Snapshot struct {
	dto assistantwire.WorkflowBudgetSnapshot
}

func (s Snapshot) DTO() assistantwire.WorkflowBudgetSnapshot { return s.dto }
func (s Snapshot) WorkflowID() assistantwire.WorkflowID      { return s.dto.WorkflowID }
func (s Snapshot) State() State                              { return ParseState(string(s.dto.State)) }
func (s Snapshot) PausedDimension() Dimension                { return ParseDimension(string(s.dto.PausedDimension)) }

type PausedError struct {
	workflow  assistantwire.WorkflowID
	dimension Dimension
	reason    string
	snapshot  Snapshot
}

func (e *PausedError) Error() string {
	if e == nil {
		return "workflow budget paused"
	}
	return fmt.Sprintf("workflow budget paused (%s: %s)", e.dimension.String(), cmp.Or(e.reason, "limit reached"))
}
func (e *PausedError) WorkflowID() assistantwire.WorkflowID {
	if e == nil {
		return ""
	}
	return e.workflow
}
func (e *PausedError) Dimension() Dimension {
	if e == nil {
		return DimNone
	}
	return e.dimension
}
func (e *PausedError) Reason() string {
	if e == nil {
		return ""
	}
	return e.reason
}
func (e *PausedError) Snapshot() Snapshot {
	if e == nil {
		return Snapshot{}
	}
	return e.snapshot
}

// IsWorkflowPaused reports whether the shared workflow itself transitioned to (or is in) paused state,
// as opposed to a child-only tighter override denial that leaves the parent workflow active.
func (e *PausedError) IsWorkflowPaused() bool {
	return e != nil && e.snapshot.State() == StatePaused
}
func (e *PausedError) RPCError() *rpc.Error {
	return &rpc.Error{Code: assistantwire.CodeWorkflowBudgetPaused, Message: e.Error()}
}
func IsPaused(err error) bool {
	if err == nil {
		return false
	}
	var pe *PausedError
	if errors.As(err, &pe) && pe != nil {
		return true
	}
	var re *rpc.Error
	return errors.As(err, &re) && re != nil && re.Code == assistantwire.CodeWorkflowBudgetPaused
}
func AsPaused(err error) (*PausedError, bool) {
	var pe *PausedError
	return pe, errors.As(err, &pe) && pe != nil
}

type DigestStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}
type DigestEntry struct {
	workflow  assistantwire.WorkflowID
	dimension Dimension
	reason    string
	at        time.Time
}

func NewDigestEntry(wf assistantwire.WorkflowID, dim Dimension, reason string, at time.Time) DigestEntry {
	return DigestEntry{workflow: wf, dimension: dim, reason: reason, at: at.UTC()}
}
func (e DigestEntry) WorkflowID() assistantwire.WorkflowID { return e.workflow }
func (e DigestEntry) Dimension() Dimension                 { return e.dimension }
func (e DigestEntry) Reason() string                       { return e.reason }
func (e DigestEntry) At() time.Time                        { return e.at }

type pendingDigestEntry struct {
	entry DigestEntry
	seq   uint64
}

type Digest struct {
	flushMu     sync.Mutex
	mu          sync.Mutex
	store       DigestStore
	interval    time.Duration
	lastFlushed time.Time
	loaded      bool
	nextSeq     uint64
	pending     map[assistantwire.WorkflowID]pendingDigestEntry
}

func NewDigest(store DigestStore, interval time.Duration) *Digest {
	return &Digest{store: store, interval: cmp.Or(max(interval, 0), time.Hour), pending: map[assistantwire.WorkflowID]pendingDigestEntry{}}
}
func (d *Digest) Record(mode Mode, e DigestEntry) {
	if d == nil || mode != ModeEnforce || e.workflow == "" {
		return
	}
	d.mu.Lock()
	if _, exists := d.pending[e.workflow]; !exists && len(d.pending) >= maxDigestPending {
		var oldestWF assistantwire.WorkflowID
		var oldestAt time.Time
		for wf, cur := range d.pending {
			if oldestWF == "" || cur.entry.at.Before(oldestAt) || (cur.entry.at.Equal(oldestAt) && wf < oldestWF) {
				oldestWF, oldestAt = wf, cur.entry.at
			}
		}
		delete(d.pending, oldestWF)
	}
	d.nextSeq++
	d.pending[e.workflow] = pendingDigestEntry{entry: e, seq: d.nextSeq}
	d.mu.Unlock()
}
func (d *Digest) PendingCount() int {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.pending)
}
func (d *Digest) FlushDue(ctx context.Context, now time.Time) ([]DigestEntry, bool) {
	if d == nil {
		return nil, false
	}
	d.flushMu.Lock()
	defer d.flushMu.Unlock()
	now = cmp.Or(now, time.Now()).UTC()
	d.mu.Lock()
	if len(d.pending) == 0 {
		d.mu.Unlock()
		return nil, false
	}
	needLoad, st := !d.loaded && d.store != nil, d.store
	d.mu.Unlock()
	if needLoad {
		var ts string
		ok, err := st.Setting(ctx, assistantwire.WorkflowBudgetLastDigestSettingKey, &ts)
		if err != nil {
			return nil, false // fail closed on settings store failure
		}
		d.mu.Lock()
		if ok {
			if parsed, perr := time.Parse(time.RFC3339Nano, ts); perr == nil && d.lastFlushed.IsZero() {
				d.lastFlushed = parsed.UTC()
			}
		}
		d.loaded = true
		d.mu.Unlock()
	}
	d.mu.Lock()
	if len(d.pending) == 0 || (!d.lastFlushed.IsZero() && now.Sub(d.lastFlushed) >= 0 && now.Sub(d.lastFlushed) < d.interval) {
		d.mu.Unlock()
		return nil, false
	}
	out := make([]DigestEntry, 0, len(d.pending))
	flushed := make(map[assistantwire.WorkflowID]uint64, len(d.pending))
	for wf, e := range d.pending {
		out = append(out, e.entry)
		flushed[wf] = e.seq
	}
	d.mu.Unlock()
	slices.SortFunc(out, func(a, b DigestEntry) int {
		return cmp.Or(a.at.Compare(b.at), strings.Compare(string(a.workflow), string(b.workflow)))
	})
	if st != nil {
		if err := st.PutSetting(ctx, assistantwire.WorkflowBudgetLastDigestSettingKey, now.Format(time.RFC3339Nano)); err != nil {
			return nil, false // fail closed: retain pending until setting write succeeds
		}
	}
	d.mu.Lock()
	for wf, seq := range flushed {
		if cur, ok := d.pending[wf]; ok && cur.seq == seq {
			delete(d.pending, wf)
		}
	}
	d.lastFlushed, d.loaded = now, true
	d.mu.Unlock()
	return out, true
}

type Store interface {
	ReserveWorkflowBudget(ctx context.Context, p db.WorkflowBudgetReserveParams) (db.WorkflowBudgetResult, error)
	RecordWorkflowUsage(ctx context.Context, p db.WorkflowUsageParams) (db.WorkflowBudgetResult, error)
	ReconcileWorkflowSessionUsage(ctx context.Context, p db.WorkflowUsageParams) (db.WorkflowBudgetResult, error)
	ReleaseWorkflowReservation(ctx context.Context, workflowID assistantwire.WorkflowID, tokens int64) (assistantwire.WorkflowBudgetSnapshot, bool, error)
	LoadWorkflowBudget(ctx context.Context, workflowID assistantwire.WorkflowID) (assistantwire.WorkflowBudgetSnapshot, bool, error)
	ListWorkflowBudgets(ctx context.Context, stateFilter assistantwire.BudgetState, limit int) ([]assistantwire.WorkflowBudgetSnapshot, error)
	ResumeWorkflowBudget(ctx context.Context, workflowID assistantwire.WorkflowID, req assistantwire.WorkflowBudgetResumeRequest) (assistantwire.WorkflowBudgetSnapshot, bool, error)
}

type Option func(*Controller)

func WithMode(m Mode) Option     { return func(c *Controller) { c.mode = ParseMode(m.String()) } }
func WithLimits(l Limits) Option { return func(c *Controller) { c.limits = l } }
func WithClock(fn func() time.Time) Option {
	return func(c *Controller) {
		if fn != nil {
			c.clock = fn
		}
	}
}
func WithDigest(st DigestStore, d time.Duration) Option {
	return func(c *Controller) { c.digestStore, c.digestInterval = st, d }
}

type breakerCacheEntry struct {
	state    breakerreg.State
	since    time.Time
	reason   string
	revision int64
}

type clearedRevEntry struct {
	revision int64
	seq      uint64
}

type shadowWarnKey struct {
	workflow  assistantwire.WorkflowID
	dimension Dimension
}

type shadowWarnEntry struct {
	lastTouched time.Time
	suppressed  uint64
	revision    int64
}

type Controller struct {
	mu              sync.Mutex
	store           Store
	mode            Mode
	limits          Limits
	clock           func() time.Time
	log             *slog.Logger
	digestStore     DigestStore
	digestInterval  time.Duration
	digest          *Digest
	breakers        map[assistantwire.WorkflowID]breakerCacheEntry
	clearedRev      map[assistantwire.WorkflowID]clearedRevEntry
	clearedRevSeq   uint64
	chargedChildren map[string]struct{}
	shadowWarnings  map[shadowWarnKey]shadowWarnEntry
}

func NewController(store Store, opts ...Option) *Controller {
	c := &Controller{
		store: store, mode: ParseMode(os.Getenv("PERSONA_WORKFLOW_BUDGET_MODE")),
		limits: DefaultLimits(), clock: time.Now, log: slog.Default(),
		breakers:        map[assistantwire.WorkflowID]breakerCacheEntry{},
		clearedRev:      map[assistantwire.WorkflowID]clearedRevEntry{},
		chargedChildren: map[string]struct{}{},
		shadowWarnings:  map[shadowWarnKey]shadowWarnEntry{},
	}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	c.digest = NewDigest(c.digestStore, c.digestInterval)
	return c
}

// HasStore reports whether c is backed by a database store.
func (c *Controller) HasStore() bool { return c != nil && c.store != nil }

// ChildCharged reports whether todoID has already been counted against children_spawned in this process.
func (c *Controller) ChildCharged(todoID string) bool {
	if c == nil || todoID == "" {
		return false
	}
	c.mu.Lock()
	_, ok := c.chargedChildren[todoID]
	c.mu.Unlock()
	return ok
}

// MarkChildCharged records that todoID has already consumed its one-time children_spawned increment.
func (c *Controller) MarkChildCharged(todoID string) {
	if c == nil || todoID == "" {
		return
	}
	c.mu.Lock()
	if _, exists := c.chargedChildren[todoID]; exists {
		c.mu.Unlock()
		return
	}
	if len(c.chargedChildren) >= maxChargedChildren {
		clear(c.chargedChildren)
	}
	c.chargedChildren[todoID] = struct{}{}
	c.mu.Unlock()
}

func (c *Controller) reconcileBreakersForModeLocked() []shadowSummary {
	switch c.mode {
	case ModeOff:
		clear(c.breakers)
	case ModeEnforce:
		for wf, e := range c.breakers {
			if e.state == breakerreg.StateDegraded {
				delete(c.breakers, wf)
			}
		}
	case ModeShadow:
		for wf, e := range c.breakers {
			if e.state == breakerreg.StatePaused {
				delete(c.breakers, wf)
			}
		}
	}
	if c.mode != ModeShadow {
		return c.takeShadowSummariesLocked(true)
	}
	return nil
}

func (c *Controller) Mode() Mode {
	if c == nil {
		return ModeOff
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mode
}
func (c *Controller) SetMode(m Mode) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.mode = ParseMode(m.String())
	summaries := c.reconcileBreakersForModeLocked()
	c.mu.Unlock()
	c.logShadowSummaries(summaries, "mode_change")
}
func (c *Controller) Digest() *Digest {
	if c == nil {
		return nil
	}
	return c.digest
}
func (c *Controller) Policy() assistantwire.WorkflowBudgetPolicy {
	if c == nil {
		return assistantwire.WorkflowBudgetPolicy{Mode: assistantwire.BudgetModeOff}
	}
	c.mu.Lock()
	p := c.limits.policy
	p.Mode = assistantwire.BudgetMode(c.mode.String())
	c.mu.Unlock()
	return p
}

// ValidatePolicy validates and normalizes a WorkflowBudgetPolicy payload.
func ValidatePolicy(p assistantwire.WorkflowBudgetPolicy) (assistantwire.WorkflowBudgetPolicy, error) {
	mode := strings.ToLower(strings.TrimSpace(string(p.Mode)))
	switch mode {
	case "":
		p.Mode = assistantwire.BudgetModeShadow
	case string(assistantwire.BudgetModeShadow), string(assistantwire.BudgetModeEnforce), string(assistantwire.BudgetModeOff):
		p.Mode = assistantwire.BudgetMode(mode)
	default:
		return assistantwire.WorkflowBudgetPolicy{}, fmt.Errorf("workflowbudget: invalid mode %q", p.Mode)
	}
	if p.MaxTokens < 0 || p.MaxTokens > maxPolicyTokens {
		return assistantwire.WorkflowBudgetPolicy{}, errors.New("workflowbudget: max_tokens out of range")
	}
	if p.DefaultDeadlineSeconds < 0 || p.DefaultDeadlineSeconds > maxPolicyDeadlineSeconds {
		return assistantwire.WorkflowBudgetPolicy{}, errors.New("workflowbudget: default_deadline_seconds out of range")
	}
	if p.MaxAttempts < 0 || p.MaxAttempts > maxPolicySmallInt || p.MaxDepth < 0 || p.MaxDepth > maxPolicySmallInt || p.MaxChildren < 0 || p.MaxChildren > maxPolicySmallInt {
		return assistantwire.WorkflowBudgetPolicy{}, errors.New("workflowbudget: max_attempts, max_depth, and max_children must be between 0 and 1000000")
	}
	if math.IsNaN(p.MaxCostUSD) || math.IsInf(p.MaxCostUSD, 0) || p.MaxCostUSD < 0 || p.MaxCostUSD > maxPolicyCostUSD {
		return assistantwire.WorkflowBudgetPolicy{}, errors.New("workflowbudget: max_cost_usd must be finite and between 0 and 1000000")
	}
	return p, nil
}

// ValidateResumeRequest validates non-negative finite bounds on a resume request payload.
func ValidateResumeRequest(req assistantwire.WorkflowBudgetResumeRequest) error {
	if req.AddTokens < 0 || req.AddTokens > maxPolicyTokens {
		return errors.New("workflowbudget: add_tokens out of range")
	}
	if math.IsNaN(req.AddCostUSD) || math.IsInf(req.AddCostUSD, 0) || req.AddCostUSD < 0 || req.AddCostUSD > maxPolicyCostUSD {
		return errors.New("workflowbudget: add_cost_usd must be finite and between 0 and 1000000")
	}
	if req.AddAttempts < 0 || req.AddAttempts > maxPolicySmallInt || req.AddChildren < 0 || req.AddChildren > maxPolicySmallInt || req.AddDepth < 0 || req.AddDepth > maxPolicySmallInt {
		return errors.New("workflowbudget: add_attempts, add_children, and add_depth must be between 0 and 1000000")
	}
	if req.ExtendDeadlineSeconds < 0 || req.ExtendDeadlineSeconds > maxPolicyDeadlineSeconds {
		return errors.New("workflowbudget: extend_deadline_seconds out of range")
	}
	return nil
}

// SetPolicy validates and applies mode and default limits atomically.
func (c *Controller) SetPolicy(p assistantwire.WorkflowBudgetPolicy) error {
	norm, err := ValidatePolicy(p)
	if err != nil {
		return err
	}
	if c == nil {
		return nil
	}
	c.mu.Lock()
	c.mode = ParseMode(string(norm.Mode))
	c.limits = NewLimits(norm, time.Time{})
	summaries := c.reconcileBreakersForModeLocked()
	c.mu.Unlock()
	c.logShadowSummaries(summaries, "mode_change")
	return nil
}

// LoadPolicy hydrates a persisted WorkflowBudgetPolicy from st into c.
func LoadPolicy(ctx context.Context, st DigestStore, c *Controller) error {
	if st == nil || c == nil {
		return nil
	}
	var saved assistantwire.WorkflowBudgetPolicy
	ok, err := st.Setting(ctx, assistantwire.WorkflowBudgetPolicySettingKey, &saved)
	if err != nil || !ok {
		return err
	}
	return c.SetPolicy(saved)
}

func (c *Controller) dbScope(sc Scope, mode Mode, defaults Limits) db.WorkflowBudgetScope {
	eff := defaults.Narrow(sc.rootLimits)
	pol := eff.policy
	pol.Mode = assistantwire.BudgetMode(mode.String())
	return db.WorkflowBudgetScope{WorkflowID: sc.workflow, LineageID: sc.lineage, RootTodoID: sc.rootTodo, OriginConversation: sc.originConv, ScopeKind: assistantwire.BudgetScopeKind(sc.scopeKind.String()), Policy: pol, DeadlineAt: eff.deadline}
}

func (c *Controller) recordClearedRevLocked(wf assistantwire.WorkflowID, rev int64) {
	if wf == "" {
		return
	}
	if cur, ok := c.clearedRev[wf]; ok {
		if rev < cur.revision {
			return
		}
		c.clearedRevSeq++
		c.clearedRev[wf] = clearedRevEntry{revision: rev, seq: c.clearedRevSeq}
		return
	}
	if len(c.clearedRev) >= breakerreg.DefaultMaxActive {
		var oldestWF assistantwire.WorkflowID
		var oldestSeq uint64
		for k, e := range c.clearedRev {
			if oldestWF == "" || e.seq < oldestSeq || (e.seq == oldestSeq && k < oldestWF) {
				oldestWF, oldestSeq = k, e.seq
			}
		}
		if oldestWF != "" {
			delete(c.clearedRev, oldestWF)
		}
	}
	c.clearedRevSeq++
	c.clearedRev[wf] = clearedRevEntry{revision: rev, seq: c.clearedRevSeq}
}

func (c *Controller) putBreakerLocked(wf assistantwire.WorkflowID, entry breakerCacheEntry) {
	if prev, ok := c.breakers[wf]; ok && entry.revision < prev.revision {
		return
	}
	if minRev, ok := c.clearedRev[wf]; ok && entry.revision <= minRev.revision {
		return
	}
	delete(c.clearedRev, wf)
	c.breakers[wf] = entry
	for len(c.breakers) > breakerreg.DefaultMaxActive {
		var victim assistantwire.WorkflowID
		var vEntry breakerCacheEntry
		for k, e := range c.breakers {
			if victim == "" || e.state.Severity() < vEntry.state.Severity() ||
				(e.state.Severity() == vEntry.state.Severity() && (e.since.Before(vEntry.since) || (e.since.Equal(vEntry.since) && k < victim))) {
				victim, vEntry = k, e
			}
		}
		delete(c.breakers, victim)
	}
}

type shadowSummary struct {
	key        shadowWarnKey
	suppressed uint64
}

func (c *Controller) logShadowSummaries(summaries []shadowSummary, reason string) {
	for _, summary := range summaries {
		c.log.Info("workflow budget shadow summary", "workflow_id", summary.key.workflow,
			"dimension", summary.key.dimension.String(), "suppressed", summary.suppressed, "reason", reason)
	}
}

// FlushShadowWarnings reports only new suppressions. A flush does not rearm an active warning.
func (c *Controller) FlushShadowWarnings() {
	if c == nil {
		return
	}
	c.mu.Lock()
	summaries := c.takeShadowSummariesLocked(false)
	c.mu.Unlock()
	c.logShadowSummaries(summaries, "flush")
}

func (c *Controller) takeShadowSummariesLocked(closeWindows bool) []shadowSummary {
	var summaries []shadowSummary
	for key, entry := range c.shadowWarnings {
		if entry.suppressed > 0 {
			summaries = append(summaries, shadowSummary{key, entry.suppressed})
			entry.suppressed = 0
			c.shadowWarnings[key] = entry
		}
	}
	if closeWindows {
		clear(c.shadowWarnings)
	}
	return summaries
}

// The store reports the first failing dimension. Another breach cannot establish
// recovery. A successful check clears only the dimensions it actually evaluated.
var reservationDimensions = []Dimension{DimDeadline, DimDepth, DimChildren, DimAttempts, DimTokens, DimCostUSD}
var usageDimensions = []Dimension{DimDeadline, DimTokens, DimCostUSD}

func (c *Controller) recoverShadowLocked(wf assistantwire.WorkflowID, revision int64, checked []Dimension) []shadowSummary {
	var summaries []shadowSummary
	for _, dim := range checked {
		key := shadowWarnKey{wf, dim}
		if entry, ok := c.shadowWarnings[key]; ok && revision >= entry.revision {
			delete(c.shadowWarnings, key)
			if entry.suppressed > 0 {
				summaries = append(summaries, shadowSummary{key, entry.suppressed})
			}
		}
	}
	return summaries
}

func (c *Controller) recordShadowBreachLocked(key shadowWarnKey, revision int64, now time.Time) (bool, []shadowSummary) {
	if cleared, ok := c.clearedRev[key.workflow]; ok && revision <= cleared.revision {
		return false, nil
	}
	if entry, exists := c.shadowWarnings[key]; exists {
		entry.suppressed++
		entry.lastTouched = now
		entry.revision = max(entry.revision, revision)
		c.shadowWarnings[key] = entry
		return false, nil
	}
	var evicted []shadowSummary
	if len(c.shadowWarnings) >= maxShadowWarnEntries {
		var oldestKey shadowWarnKey
		var oldest shadowWarnEntry
		var haveOldest bool
		for candidate, candidateEntry := range c.shadowWarnings {
			if !haveOldest || candidateEntry.lastTouched.Before(oldest.lastTouched) ||
				(candidateEntry.lastTouched.Equal(oldest.lastTouched) && (candidate.workflow < oldestKey.workflow ||
					(candidate.workflow == oldestKey.workflow && candidate.dimension.String() < oldestKey.dimension.String()))) {
				oldestKey, oldest, haveOldest = candidate, candidateEntry, true
			}
		}
		if haveOldest {
			delete(c.shadowWarnings, oldestKey)
			if oldest.suppressed > 0 {
				evicted = append(evicted, shadowSummary{oldestKey, oldest.suppressed})
			}
		}
	}
	c.shadowWarnings[key] = shadowWarnEntry{lastTouched: now, revision: revision}
	return true, evicted
}

func (c *Controller) afterMutation(mode Mode, res db.WorkflowBudgetResult, checked []Dimension) {
	s, dim := res.Snapshot, ParseDimension(string(res.BreachedDimension))
	if s.WorkflowID != "" {
		var now time.Time
		if res.ShadowBreached {
			now = c.clock().UTC()
		}
		var first bool
		var summaries []shadowSummary
		reason := "recovered"
		c.mu.Lock()
		if c.mode != ModeOff {
			switch {
			case c.mode == ModeEnforce && mode == ModeEnforce && s.State == assistantwire.BudgetStatePaused:
				c.putBreakerLocked(s.WorkflowID, breakerCacheEntry{state: breakerreg.StatePaused, since: s.PausedAt, reason: cmp.Or(string(s.PausedDimension), "budget_paused"), revision: s.Revision})
			case c.mode == ModeShadow && mode == ModeShadow && s.ShadowBreachCount > 0:
				c.putBreakerLocked(s.WorkflowID, breakerCacheEntry{state: breakerreg.StateDegraded, since: s.ShadowLastAt, reason: "shadow:" + cmp.Or(string(s.ShadowLastDimension), "limit"), revision: s.Revision})
			case c.mode == ModeEnforce && mode == ModeEnforce && s.State != assistantwire.BudgetStatePaused:
				if prev, ok := c.breakers[s.WorkflowID]; !ok || s.Revision >= prev.revision {
					delete(c.breakers, s.WorkflowID)
				}
				c.recordClearedRevLocked(s.WorkflowID, s.Revision)
			case c.mode == ModeShadow && mode == ModeShadow && s.State != assistantwire.BudgetStatePaused && s.ShadowBreachCount == 0:
				if prev, ok := c.breakers[s.WorkflowID]; !ok || s.Revision >= prev.revision {
					delete(c.breakers, s.WorkflowID)
				}
				c.recordClearedRevLocked(s.WorkflowID, s.Revision)
			}
		}
		if mode == ModeShadow && c.mode == ModeShadow && c.log != nil {
			switch {
			case s.State == assistantwire.BudgetStateCompleted:
				summaries = c.recoverShadowLocked(s.WorkflowID, s.Revision, reservationDimensions)
				reason = "completed"
			case res.ShadowBreached:
				first, summaries = c.recordShadowBreachLocked(shadowWarnKey{s.WorkflowID, dim}, s.Revision, now)
				reason = "evicted"
			default:
				summaries = c.recoverShadowLocked(s.WorkflowID, s.Revision, checked)
			}
		}
		c.mu.Unlock()
		c.logShadowSummaries(summaries, reason)
		if first {
			c.log.Warn("workflow budget shadow breach", "workflow_id", s.WorkflowID, "dimension", dim.String())
		}
	}
	if res.JustPaused {
		c.digest.Record(mode, NewDigestEntry(s.WorkflowID, dim, s.PausedReason, cmp.Or(s.PausedAt, c.clock().UTC())))
	}
}

func (c *Controller) Reserve(ctx context.Context, req ReservationRequest) (ReservationResult, error) {
	if c == nil || c.store == nil || req.scope.workflow == "" {
		return ReservationResult{allowed: true}, nil
	}
	c.mu.Lock()
	mode, defaults := c.mode, c.limits
	c.mu.Unlock()
	if mode == ModeOff {
		return ReservationResult{allowed: true}, nil
	}
	res, err := c.store.ReserveWorkflowBudget(ctx, db.WorkflowBudgetReserveParams{
		Scope: c.dbScope(req.scope, mode, defaults), Override: req.scope.overrideLimits.policy, OverrideDeadline: req.scope.overrideLimits.deadline,
		HasOverride: req.scope.hasOverride, ReserveTokens: req.reserveTokens, AddAttempts: req.addAttempts, Depth: req.scope.depth, AddChildren: req.addChildren,
	})
	if err != nil {
		return ReservationResult{}, err
	}
	snap, dim := Snapshot{dto: res.Snapshot}, ParseDimension(string(res.BreachedDimension))
	c.afterMutation(mode, res, reservationDimensions)
	out := ReservationResult{allowed: res.Allowed, shadowBreached: res.ShadowBreached, justPaused: res.JustPaused, dimension: dim, snapshot: snap}
	if !res.Allowed {
		return out, &PausedError{workflow: res.Snapshot.WorkflowID, dimension: dim, reason: cmp.Or(res.Reason, res.Snapshot.PausedReason), snapshot: snap}
	}
	return out, nil
}

func (c *Controller) RecordSessionUsage(ctx context.Context, sc Scope, m wireids.MachineID, s wireids.SessionID, d UsageDelta, inc bool) (Snapshot, error) {
	return c.recordUsage(ctx, sc, "node_session", m, s, d, inc)
}
func (c *Controller) ReconcileTranscriptUsage(ctx context.Context, sc Scope, m wireids.MachineID, s wireids.SessionID, d UsageDelta) (Snapshot, error) {
	return c.recordUsage(ctx, sc, "transcript_session", m, s, d, true)
}
func (c *Controller) RecordModelUsage(ctx context.Context, sc Scope, d UsageDelta) (Snapshot, error) {
	return c.recordUsage(ctx, sc, "", "", "", d, false)
}
func (c *Controller) recordUsage(ctx context.Context, sc Scope, src string, m wireids.MachineID, s wireids.SessionID, d UsageDelta, inc bool) (Snapshot, error) {
	if c == nil || c.store == nil || sc.workflow == "" {
		return Snapshot{}, nil
	}
	c.mu.Lock()
	mode, defaults := c.mode, c.limits
	c.mu.Unlock()
	if mode == ModeOff {
		return Snapshot{}, nil
	}
	p := db.WorkflowUsageParams{Scope: c.dbScope(sc, mode, defaults), Source: src, MachineID: m, SessionID: s, Incremental: inc, InputTokens: d.inTok, OutputTokens: d.outTok, CacheReadTokens: d.crTok, CacheWriteTokens: d.cwTok, CostMicroUSD: d.costMicro, ReleaseTokens: d.relRes}
	var res db.WorkflowBudgetResult
	var err error
	if src != "" {
		res, err = c.store.ReconcileWorkflowSessionUsage(ctx, p)
	} else {
		res, err = c.store.RecordWorkflowUsage(ctx, p)
	}
	if err != nil {
		return Snapshot{}, err
	}
	// Replays and pure releases skip the ceiling check in the store.
	var checked []Dimension
	if res.AppliedTokens > 0 || res.AppliedCostMicroUSD > 0 {
		checked = usageDimensions
	}
	c.afterMutation(mode, res, checked)
	return Snapshot{dto: res.Snapshot}, nil
}

// ReleaseReservation decrements reserved_tokens for a failed/cancelled dispatch or turn-end excess.
func (c *Controller) ReleaseReservation(ctx context.Context, sc Scope, tokens int64) (Snapshot, bool, error) {
	if c == nil || c.store == nil || sc.workflow == "" || tokens <= 0 {
		return Snapshot{}, false, nil
	}
	snap, ok, err := c.store.ReleaseWorkflowReservation(ctx, sc.workflow, tokens)
	return Snapshot{dto: snap}, ok, err
}

// HydratePaused loads persisted paused workflows into the lock-light breaker cache at Manager startup.
func (c *Controller) HydratePaused(ctx context.Context) error {
	if c == nil || c.store == nil {
		return nil
	}
	rows, err := c.store.ListWorkflowBudgets(ctx, assistantwire.BudgetStatePaused, breakerreg.DefaultMaxActive)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.mode == ModeEnforce {
		for _, r := range rows {
			if r.State == assistantwire.BudgetStatePaused {
				c.putBreakerLocked(r.WorkflowID, breakerCacheEntry{state: breakerreg.StatePaused, since: r.PausedAt, reason: cmp.Or(string(r.PausedDimension), "budget_paused"), revision: r.Revision})
			}
		}
	}
	c.mu.Unlock()
	return nil
}

func (c *Controller) Resume(ctx context.Context, wf assistantwire.WorkflowID, req assistantwire.WorkflowBudgetResumeRequest) (Snapshot, bool, error) {
	if c == nil || c.store == nil || wf == "" {
		return Snapshot{}, false, nil
	}
	if err := ValidateResumeRequest(req); err != nil {
		return Snapshot{}, false, err
	}
	snap, ok, err := c.store.ResumeWorkflowBudget(ctx, wf, req)
	if err == nil && ok {
		c.mu.Lock()
		if prev, exists := c.breakers[wf]; !exists || snap.Revision >= prev.revision {
			delete(c.breakers, wf)
		}
		c.recordClearedRevLocked(wf, snap.Revision)
		summaries := c.recoverShadowLocked(wf, snap.Revision, reservationDimensions)
		c.mu.Unlock()
		c.logShadowSummaries(summaries, "resumed")
	}
	return Snapshot{dto: snap}, ok, err
}
func (c *Controller) Load(ctx context.Context, wf assistantwire.WorkflowID) (Snapshot, bool, error) {
	if c == nil || c.store == nil || wf == "" {
		return Snapshot{}, false, nil
	}
	snap, ok, err := c.store.LoadWorkflowBudget(ctx, wf)
	return Snapshot{dto: snap}, ok, err
}
func (c *Controller) List(ctx context.Context, stateFilter State, limit int) ([]Snapshot, error) {
	if c == nil || c.store == nil {
		return nil, nil
	}
	rows, err := c.store.ListWorkflowBudgets(ctx, assistantwire.BudgetState(stateFilter.String()), limit)
	if err != nil {
		return nil, err
	}
	out := make([]Snapshot, len(rows))
	for i, r := range rows {
		out[i] = Snapshot{dto: r}
	}
	return out, nil
}
func (c *Controller) BreakerSnapshots(_ time.Time) []breakerreg.Snapshot {
	if c == nil {
		return breakerreg.SummarizeClosed("workflow.budget", nil, breakerreg.DefaultMaxActive)
	}
	c.mu.Lock()
	if c.mode == ModeOff {
		c.mu.Unlock()
		return breakerreg.SummarizeClosed("workflow.budget", nil, breakerreg.DefaultMaxActive)
	}
	var active []breakerreg.Snapshot
	for wf, e := range c.breakers {
		active = append(active, breakerreg.NewSnapshot("workflow.budget", string(wf), e.state, e.since, e.reason))
	}
	c.mu.Unlock()
	return breakerreg.SummarizeClosed("workflow.budget", active, breakerreg.DefaultMaxActive)
}
