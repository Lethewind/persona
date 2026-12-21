// Package stoploss evaluates and synchronizes persistent propagating drain/cancel stop-loss directives
// across workflows, directions, launchers, models, and machines, plus reconnect sync barriers.
//
//persona:layer application
package stoploss

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// BreakerName is the breakerreg family reported by ManagerBreakerProbe for active stop-loss directives.
	BreakerName = "stoploss.directives"

	maxTargetLen = 256
	maxReasonLen = 512
	maxActorLen  = 128
	maxIDLen     = 128
)

var (
	// ErrInvalidDirective indicates malformed scope, target, action, or TTL input.
	ErrInvalidDirective = errors.New("stoploss: invalid directive")
	// ErrUnhydrated indicates a store-backed controller has not yet loaded authoritative directives.
	ErrUnhydrated = errors.New("stoploss: directives not yet hydrated from store")
)

type (
	// Scope is a closed enum naming the blast-radius dimension of a stop-loss directive.
	Scope struct{ code string }
	// Action is a closed enum naming whether a directive drains new starts or cancels active work.
	Action struct{ code string }
	// State is a closed enum naming the lifecycle state of a persisted directive.
	State struct{ code string }
)

var (
	ScopeWorkflow  = Scope{string(proto.StopLossScopeWorkflow)}
	ScopeDirection = Scope{string(proto.StopLossScopeDirection)}
	ScopeLauncher  = Scope{string(proto.StopLossScopeLauncher)}
	ScopeModel     = Scope{string(proto.StopLossScopeModel)}
	ScopeMachine   = Scope{string(proto.StopLossScopeMachine)}

	ActionNone   = Action{""}
	ActionDrain  = Action{string(proto.StopLossActionDrain)}
	ActionCancel = Action{string(proto.StopLossActionCancel)}

	StateActive  = State{string(proto.StopLossStateActive)}
	StateCleared = State{string(proto.StopLossStateCleared)}
	StateExpired = State{string(proto.StopLossStateExpired)}

	scopeMap = map[string]Scope{
		string(proto.StopLossScopeWorkflow):  ScopeWorkflow,
		string(proto.StopLossScopeDirection): ScopeDirection,
		string(proto.StopLossScopeLauncher):  ScopeLauncher,
		string(proto.StopLossScopeModel):     ScopeModel,
		string(proto.StopLossScopeMachine):   ScopeMachine,
	}
	actionMap = map[string]Action{
		string(proto.StopLossActionDrain):  ActionDrain,
		string(proto.StopLossActionCancel): ActionCancel,
	}
	stateMap = map[string]State{
		string(proto.StopLossStateActive):  StateActive,
		string(proto.StopLossStateCleared): StateCleared,
		string(proto.StopLossStateExpired): StateExpired,
	}
)

// ParseScope parses a wire or operator scope string.
func ParseScope(raw string) (Scope, bool) {
	s, ok := scopeMap[strings.ToLower(strings.TrimSpace(raw))]
	return s, ok
}

// ParseAction parses a wire or operator action string ("drain" or "cancel").
func ParseAction(raw string) (Action, bool) {
	a, ok := actionMap[strings.ToLower(strings.TrimSpace(raw))]
	return a, ok
}

// ParseState parses a wire directive state string.
func ParseState(raw string) (State, bool) {
	s, ok := stateMap[strings.ToLower(strings.TrimSpace(raw))]
	return s, ok
}

func (s Scope) String() string             { return s.code }
func (s Scope) Proto() proto.StopLossScope { return proto.StopLossScope(s.code) }
func (s Scope) IsZero() bool               { return s.code == "" }

func (a Action) String() string              { return a.code }
func (a Action) Proto() proto.StopLossAction { return proto.StopLossAction(a.code) }
func (a Action) IsZero() bool                { return a.code == "" }
func (a Action) IsDrain() bool               { return a == ActionDrain }
func (a Action) IsCancel() bool              { return a == ActionCancel }

func (s State) String() string             { return s.code }
func (s State) Proto() proto.StopLossState { return proto.StopLossState(s.code) }
func (s State) IsZero() bool               { return s.code == "" }

// PreservesOwnerCard reports whether a pending interaction requires explicit owner approval
// (ownercard.Approval(ix) != "") and must NEVER be auto-denied or auto-dismissed by drain or cancel.
func PreservesOwnerCard(ownerApprovalReason string) bool {
	return strings.TrimSpace(ownerApprovalReason) != ""
}

// Target describes the dimensions of an operation or active session evaluated against stop-loss directives.
type Target struct {
	workflow     string
	rootWorkflow string
	direction    string
	launcher     string
	model        string
	machine      string
	session      string
}

// NewTarget returns an empty Target ready for fluent population.
func NewTarget() Target { return Target{} }

func (t Target) WithWorkflow(v string) Target     { t.workflow = strings.TrimSpace(v); return t }
func (t Target) WithRootWorkflow(v string) Target { t.rootWorkflow = strings.TrimSpace(v); return t }
func (t Target) WithDirection(v string) Target    { t.direction = strings.TrimSpace(v); return t }
func (t Target) WithLauncher(v string) Target     { t.launcher = strings.TrimSpace(v); return t }
func (t Target) WithModel(v string) Target        { t.model = strings.TrimSpace(v); return t }
func (t Target) WithMachine(v string) Target      { t.machine = strings.TrimSpace(v); return t }
func (t Target) WithSession(v string) Target      { t.session = strings.TrimSpace(v); return t }

func (t Target) Workflow() string     { return t.workflow }
func (t Target) RootWorkflow() string { return t.rootWorkflow }
func (t Target) Direction() string    { return t.direction }
func (t Target) Launcher() string     { return t.launcher }
func (t Target) Model() string        { return t.model }
func (t Target) Machine() string      { return t.machine }
func (t Target) Session() string      { return t.session }

// Decision is the result of evaluating a Target against active stop-loss directives.
type Decision struct {
	action    Action
	directive proto.StopLossDirective
}

func (d Decision) Action() Action                     { return d.action }
func (d Decision) Directive() proto.StopLossDirective { return d.directive }
func (d Decision) Blocked() bool                      { return !d.action.IsZero() }
func (d Decision) DrainsNewOnly() bool                { return d.action == ActionDrain }
func (d Decision) CancelsActive() bool                { return d.action == ActionCancel }
func (d Decision) AllowInFlight() bool                { return d.action != ActionCancel }

// Reason returns the operator-provided reason or a concise deterministic fallback.
func (d Decision) Reason() string {
	if r := strings.TrimSpace(d.directive.Reason); r != "" {
		return r
	}
	if d.action.IsZero() {
		return ""
	}
	return fmt.Sprintf("stop-loss %s active on %s:%s", d.action.String(), d.directive.Scope, d.directive.Target)
}

// BlockedError is returned when an operation is refused by an active stop-loss directive.
type BlockedError struct {
	decision Decision
}

func NewBlockedError(d Decision) *BlockedError { return &BlockedError{decision: d} }

func (e *BlockedError) Decision() Decision {
	if e == nil {
		return Decision{}
	}
	return e.decision
}

func (e *BlockedError) Error() string {
	if e == nil {
		return "stop-loss blocked"
	}
	d := e.decision.directive
	return fmt.Sprintf("blocked by stop-loss directive %s (%s %s:%s): %s",
		d.ID, d.Action, d.Scope, d.Target, e.decision.Reason())
}

// IsBlocked reports whether err wraps a *BlockedError.
func IsBlocked(err error) bool {
	_, ok := AsBlocked(err)
	return ok
}

// AsBlocked extracts *BlockedError from err if present.
func AsBlocked(err error) (*BlockedError, bool) {
	var be *BlockedError
	if errors.As(err, &be) && be != nil {
		return be, true
	}
	return nil, false
}

// ValidateDirective normalizes and validates a directive before activation.
func ValidateDirective(in proto.StopLossDirective, ttl time.Duration) (proto.StopLossDirective, error) {
	sc, ok := ParseScope(string(in.Scope))
	if !ok {
		return proto.StopLossDirective{}, fmt.Errorf("%w: unsupported scope %q", ErrInvalidDirective, in.Scope)
	}
	act, ok := ParseAction(string(in.Action))
	if !ok {
		return proto.StopLossDirective{}, fmt.Errorf("%w: unsupported action %q", ErrInvalidDirective, in.Action)
	}
	target := strings.TrimSpace(in.Target)
	if target == "" || len([]rune(target)) > maxTargetLen {
		return proto.StopLossDirective{}, fmt.Errorf("%w: target must be 1..%d characters", ErrInvalidDirective, maxTargetLen)
	}
	if ttl < 0 {
		return proto.StopLossDirective{}, fmt.Errorf("%w: ttl must not be negative", ErrInvalidDirective)
	}
	id := proto.StopLossDirectiveID(strings.TrimSpace(string(in.ID)))
	if len([]rune(string(id))) > maxIDLen {
		return proto.StopLossDirective{}, fmt.Errorf("%w: id exceeds %d characters", ErrInvalidDirective, maxIDLen)
	}
	if id == "" {
		id = generateID()
	}
	out := proto.StopLossDirective{
		ID:        id,
		Scope:     sc.Proto(),
		Target:    target,
		Action:    act.Proto(),
		State:     proto.StopLossStateActive,
		Reason:    clampRunes(strings.TrimSpace(in.Reason), maxReasonLen),
		CreatedBy: clampRunes(strings.TrimSpace(in.CreatedBy), maxActorLen),
	}
	if !in.ExpiresAt.IsZero() {
		out.ExpiresAt = in.ExpiresAt.UTC()
	}
	return out, nil
}

func generateID() proto.StopLossDirectiveID {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return proto.StopLossDirectiveID("sl_" + hex.EncodeToString(b[:]))
}

func clampRunes(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen])
}

// EvaluateSlice evaluates target against directives at instant now.
// Active non-expired directives are matched across all five scopes; ActionCancel takes precedence over ActionDrain.
func EvaluateSlice(directives []proto.StopLossDirective, target Target, now time.Time) Decision {
	if len(directives) == 0 {
		return Decision{}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var best Decision
	for _, d := range directives {
		if !isDirectiveActiveAt(d, now) {
			continue
		}
		if !matchesTarget(d, target) {
			continue
		}
		act, ok := ParseAction(string(d.Action))
		if !ok {
			continue
		}
		if betterDecision(act, d, best) {
			best = Decision{action: act, directive: d}
		}
	}
	return best
}

func isDirectiveActiveAt(d proto.StopLossDirective, now time.Time) bool {
	if d.State != "" && d.State != proto.StopLossStateActive {
		return false
	}
	if !d.ExpiresAt.IsZero() && !d.ExpiresAt.After(now) {
		return false
	}
	return true
}

func matchesTarget(d proto.StopLossDirective, t Target) bool {
	want := strings.TrimSpace(d.Target)
	if want == "" {
		return false
	}
	switch d.Scope {
	case proto.StopLossScopeWorkflow:
		if t.workflow == "" && t.rootWorkflow == "" {
			return false
		}
		return want == "*" || (t.workflow != "" && t.workflow == want) || (t.rootWorkflow != "" && t.rootWorkflow == want)
	case proto.StopLossScopeDirection:
		return t.direction != "" && (want == "*" || t.direction == want)
	case proto.StopLossScopeLauncher:
		return t.launcher != "" && (want == "*" || strings.EqualFold(t.launcher, want))
	case proto.StopLossScopeModel:
		return t.model != "" && (want == "*" || strings.EqualFold(t.model, want))
	case proto.StopLossScopeMachine:
		return t.machine != "" && (want == "*" || t.machine == want)
	default:
		return false
	}
}

func actionRank(a Action) int {
	switch a {
	case ActionCancel:
		return 2
	case ActionDrain:
		return 1
	default:
		return 0
	}
}

func betterDecision(act Action, d proto.StopLossDirective, cur Decision) bool {
	if cur.action.IsZero() {
		return true
	}
	ra, rb := actionRank(act), actionRank(cur.action)
	if ra != rb {
		return ra > rb
	}
	if d.Revision != cur.directive.Revision {
		return d.Revision > cur.directive.Revision
	}
	return d.ID < cur.directive.ID
}

func activeDirectivesAt(in []proto.StopLossDirective, now time.Time) []proto.StopLossDirective {
	if len(in) == 0 {
		return nil
	}
	var out []proto.StopLossDirective
	for _, d := range in {
		if isDirectiveActiveAt(d, now) {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b proto.StopLossDirective) int {
		return cmp.Or(cmp.Compare(a.Revision, b.Revision), strings.Compare(string(a.ID), string(b.ID)))
	})
	return out
}

// Store is the persistence contract implemented by the Manager database (*db.DB).
type Store interface {
	ActivateStopLossDirective(ctx context.Context, req proto.StopLossDirective, ttlMillis int64) (proto.StopLossDirective, error)
	ClearStopLossDirective(ctx context.Context, id proto.StopLossDirectiveID, clearedBy string) (proto.StopLossDirective, bool, error)
	ActiveStopLossSnapshot(ctx context.Context) (proto.StopLossSnapshot, error)
	ListStopLossDirectives(ctx context.Context, includeAll bool, limit int) ([]proto.StopLossDirective, int64, error)
	ExpireStopLossDirectives(ctx context.Context) (int64, error)
}

type cachedSnap struct {
	snap   proto.StopLossSnapshot
	synced bool
}

// ControllerOption configures a Controller.
type ControllerOption func(*Controller)

// WithClock overrides the wall clock used for expiry checks and breaker snapshots (tests).
func WithClock(fn func() time.Time) ControllerOption {
	return func(c *Controller) {
		if fn != nil {
			c.clock = fn
		}
	}
}

// Controller manages persistent stop-loss directives and serves lock-free evaluation and breakerreg snapshots.
type Controller struct {
	mu             sync.Mutex
	store          Store
	clock          func() time.Time
	cache          atomic.Pointer[cachedSnap]
	hydrated       atomic.Bool
	hydrateRetryAt atomic.Int64
	mem            map[proto.StopLossDirectiveID]proto.StopLossDirective
	memRev         int64
}

// NewController creates a Controller backed by store (or in-memory only when store is nil).
func NewController(store Store, opts ...ControllerOption) *Controller {
	c := &Controller{
		store: store,
		clock: func() time.Time { return time.Now().UTC() },
		mem:   map[proto.StopLossDirectiveID]proto.StopLossDirective{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	c.cache.Store(&cachedSnap{})
	if store == nil {
		c.hydrated.Store(true)
	}
	return c
}

func (c *Controller) now() time.Time {
	if c != nil && c.clock != nil {
		return c.clock().UTC()
	}
	return time.Now().UTC()
}

// HasStore reports whether c is backed by a durable Store.
func (c *Controller) HasStore() bool { return c != nil && c.store != nil }

// IsHydrated reports whether c has successfully loaded at least one authoritative snapshot from its store
// (always true for storeless in-memory controllers).
func (c *Controller) IsHydrated() bool { return c != nil && (!c.HasStore() || c.hydrated.Load()) }

func (c *Controller) storeSnapshotLocked(snap proto.StopLossSnapshot) proto.StopLossSnapshot {
	now := c.now()
	cur := c.cache.Load()
	if cur != nil && cur.synced && snap.Revision <= cur.snap.Revision {
		return proto.StopLossSnapshot{
			Revision:   cur.snap.Revision,
			Directives: activeDirectivesAt(cur.snap.Directives, now),
			SyncedAt:   cur.snap.SyncedAt,
		}
	}
	norm := proto.StopLossSnapshot{
		Revision:   snap.Revision,
		Directives: activeDirectivesAt(snap.Directives, now),
		SyncedAt:   cmp.Or(snap.SyncedAt, now),
	}
	c.cache.Store(&cachedSnap{snap: norm, synced: true})
	return norm
}

// Hydrate loads the latest authoritative snapshot from the durable store.
func (c *Controller) Hydrate(ctx context.Context) (proto.StopLossSnapshot, error) {
	if c == nil {
		return proto.StopLossSnapshot{}, nil
	}
	if c.store == nil {
		c.hydrated.Store(true)
		return c.Snapshot(), nil
	}
	snap, err := c.store.ActiveStopLossSnapshot(ctx)
	if err != nil {
		return proto.StopLossSnapshot{}, err
	}
	c.mu.Lock()
	out := c.storeSnapshotLocked(snap)
	c.hydrated.Store(true)
	c.mu.Unlock()
	out.Directives = activeDirectivesAt(out.Directives, c.now())
	return out, nil
}

// TryHydrate retries Hydrate when c is store-backed and not yet hydrated, rate-limited to at most
// once per minInterval so request bursts do not hammer the store during a DB blip.
func (c *Controller) TryHydrate(ctx context.Context, minInterval time.Duration) bool {
	if c == nil || !c.HasStore() || c.IsHydrated() {
		return c.IsHydrated()
	}
	nowNs := c.now().UnixNano()
	lastNs := c.hydrateRetryAt.Load()
	if minInterval > 0 && lastNs > 0 && nowNs-lastNs < minInterval.Nanoseconds() {
		return false
	}
	if !c.hydrateRetryAt.CompareAndSwap(lastNs, nowNs) {
		return false
	}
	_, err := c.Hydrate(ctx)
	return err == nil
}

// Expire transitions expired active directives in the store (or memory) and refreshes the cached snapshot.
func (c *Controller) Expire(ctx context.Context) (int64, proto.StopLossSnapshot, error) {
	if c == nil {
		return 0, proto.StopLossSnapshot{}, nil
	}
	if c.store != nil {
		n, err := c.store.ExpireStopLossDirectives(ctx)
		if err != nil {
			return 0, c.Snapshot(), err
		}
		if n > 0 || !c.IsHydrated() {
			snap, herr := c.Hydrate(ctx)
			if herr != nil {
				return n, c.Snapshot(), herr
			}
			return n, snap, nil
		}
		return 0, c.Snapshot(), nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	var n int64
	for id, d := range c.mem {
		if d.State == proto.StopLossStateActive && !d.ExpiresAt.IsZero() && !d.ExpiresAt.After(now) {
			c.memRev++
			d.State = proto.StopLossStateExpired
			d.Revision = c.memRev
			d.UpdatedAt = now
			c.mem[id] = d
			n++
		}
	}
	if n > 0 {
		return n, c.memSnapshotLocked(now), nil
	}
	return 0, c.Snapshot(), nil
}

// Activate persists a new or updated active directive and returns the updated monotonic snapshot.
func (c *Controller) Activate(ctx context.Context, in proto.StopLossDirective, ttl time.Duration) (proto.StopLossDirective, proto.StopLossSnapshot, error) {
	norm, err := ValidateDirective(in, ttl)
	if err != nil {
		return proto.StopLossDirective{}, proto.StopLossSnapshot{}, err
	}
	if c == nil {
		return proto.StopLossDirective{}, proto.StopLossSnapshot{}, errors.New("stoploss: nil controller")
	}
	if c.store != nil {
		created, err := c.store.ActivateStopLossDirective(ctx, norm, ttl.Milliseconds())
		if err != nil {
			return proto.StopLossDirective{}, proto.StopLossSnapshot{}, err
		}
		snap, serr := c.store.ActiveStopLossSnapshot(ctx)
		if serr != nil {
			// Fall back to monotonic in-memory update so local enforcement is never stale on read error.
			c.mu.Lock()
			defer c.mu.Unlock()
			cur := c.Snapshot()
			next := append(slices.DeleteFunc(slices.Clone(cur.Directives), func(d proto.StopLossDirective) bool { return d.ID == created.ID }), created)
			out := c.storeSnapshotLocked(proto.StopLossSnapshot{Revision: max(cur.Revision, created.Revision), Directives: next, SyncedAt: c.now()})
			return created, out, nil
		}
		c.mu.Lock()
		out := c.storeSnapshotLocked(snap)
		c.hydrated.Store(true)
		c.mu.Unlock()
		return created, out, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.memRev++
	norm.Revision = c.memRev
	norm.State = proto.StopLossStateActive
	norm.CreatedAt = now
	norm.UpdatedAt = now
	norm.ClearedAt = time.Time{}
	norm.ClearedBy = ""
	if norm.ExpiresAt.IsZero() && ttl > 0 {
		norm.ExpiresAt = now.Add(ttl)
	}
	c.mem[norm.ID] = norm
	return norm, c.memSnapshotLocked(now), nil
}

// Clear transitions directive id to cleared, advancing the monotonic revision.
func (c *Controller) Clear(ctx context.Context, id proto.StopLossDirectiveID, clearedBy string) (proto.StopLossDirective, proto.StopLossSnapshot, bool, error) {
	cleanID := proto.StopLossDirectiveID(strings.TrimSpace(string(id)))
	if cleanID == "" {
		return proto.StopLossDirective{}, proto.StopLossSnapshot{}, false, fmt.Errorf("%w: id is required", ErrInvalidDirective)
	}
	if len([]rune(string(cleanID))) > maxIDLen {
		return proto.StopLossDirective{}, proto.StopLossSnapshot{}, false, fmt.Errorf("%w: id exceeds %d characters", ErrInvalidDirective, maxIDLen)
	}
	actor := clampRunes(strings.TrimSpace(clearedBy), maxActorLen)
	if c == nil {
		return proto.StopLossDirective{}, proto.StopLossSnapshot{}, false, errors.New("stoploss: nil controller")
	}
	if c.store != nil {
		cleared, found, err := c.store.ClearStopLossDirective(ctx, cleanID, actor)
		if err != nil || !found {
			return cleared, c.Snapshot(), found, err
		}
		snap, serr := c.store.ActiveStopLossSnapshot(ctx)
		if serr != nil {
			c.mu.Lock()
			defer c.mu.Unlock()
			cur := c.Snapshot()
			next := slices.DeleteFunc(slices.Clone(cur.Directives), func(d proto.StopLossDirective) bool { return d.ID == cleanID })
			out := c.storeSnapshotLocked(proto.StopLossSnapshot{Revision: max(cur.Revision, cleared.Revision), Directives: next, SyncedAt: c.now()})
			return cleared, out, true, nil
		}
		c.mu.Lock()
		out := c.storeSnapshotLocked(snap)
		c.hydrated.Store(true)
		c.mu.Unlock()
		return cleared, out, true, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.mem[cleanID]
	if !ok {
		return proto.StopLossDirective{}, c.memSnapshotLocked(c.now()), false, nil
	}
	now := c.now()
	if cur.State != proto.StopLossStateActive {
		return cur, c.Snapshot(), true, nil
	}
	if !cur.ExpiresAt.IsZero() && !cur.ExpiresAt.After(now) {
		cur.State = proto.StopLossStateExpired
		return cur, c.Snapshot(), true, nil
	}
	c.memRev++
	cur.State = proto.StopLossStateCleared
	cur.ClearedBy = actor
	cur.ClearedAt = now
	cur.Revision = c.memRev
	cur.UpdatedAt = now
	c.mem[cleanID] = cur
	return cur, c.memSnapshotLocked(now), true, nil
}

// List returns directives (active-only by default, or all when includeAll is true) along with the latest revision.
func (c *Controller) List(ctx context.Context, includeAll bool, limit int) ([]proto.StopLossDirective, int64, error) {
	if c == nil {
		return nil, 0, nil
	}
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 500)
	if c.store != nil {
		items, rev, err := c.store.ListStopLossDirectives(ctx, includeAll, limit)
		if err != nil {
			return nil, 0, err
		}
		if !includeAll && len(items) < limit {
			c.mu.Lock()
			c.storeSnapshotLocked(proto.StopLossSnapshot{Revision: rev, Directives: items, SyncedAt: c.now()})
			c.hydrated.Store(true)
			c.mu.Unlock()
		}
		return items, rev, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	var out []proto.StopLossDirective
	for _, d := range c.mem {
		if d.State == proto.StopLossStateActive && !d.ExpiresAt.IsZero() && !d.ExpiresAt.After(now) {
			d.State = proto.StopLossStateExpired
		}
		if !includeAll && d.State != proto.StopLossStateActive {
			continue
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b proto.StopLossDirective) int {
		return cmp.Or(cmp.Compare(b.Revision, a.Revision), strings.Compare(string(a.ID), string(b.ID)))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, c.memRev, nil
}

func (c *Controller) memSnapshotLocked(now time.Time) proto.StopLossSnapshot {
	all := make([]proto.StopLossDirective, 0, len(c.mem))
	for _, d := range c.mem {
		all = append(all, d)
	}
	return c.storeSnapshotLocked(proto.StopLossSnapshot{Revision: c.memRev, Directives: all, SyncedAt: now})
}

// Snapshot returns a lock-free point-in-time snapshot of active non-expired directives.
func (c *Controller) Snapshot() proto.StopLossSnapshot {
	if c == nil {
		return proto.StopLossSnapshot{}
	}
	cur := c.cache.Load()
	if cur == nil {
		return proto.StopLossSnapshot{}
	}
	now := c.now()
	return proto.StopLossSnapshot{
		Revision:   cur.snap.Revision,
		Directives: activeDirectivesAt(cur.snap.Directives, now),
		SyncedAt:   cur.snap.SyncedAt,
	}
}

// Evaluate performs a lock-free stop-loss check for target.
func (c *Controller) Evaluate(target Target) Decision {
	if c == nil {
		return Decision{}
	}
	cur := c.cache.Load()
	if cur == nil || len(cur.snap.Directives) == 0 {
		return Decision{}
	}
	return EvaluateSlice(cur.snap.Directives, target, c.now())
}

// CheckNewStart returns *BlockedError when any active drain or cancel directive matches target,
// or fails closed (as a drain block) when backed by a durable store that has not yet hydrated cleanly.
func (c *Controller) CheckNewStart(target Target) error {
	if c != nil && c.HasStore() && !c.IsHydrated() {
		return NewBlockedError(Decision{
			action: ActionDrain,
			directive: proto.StopLossDirective{
				ID:     "sl_unhydrated",
				Scope:  proto.StopLossScopeMachine,
				Target: cmp.Or(target.machine, "*"),
				Action: proto.StopLossActionDrain,
				State:  proto.StopLossStateActive,
				Reason: ErrUnhydrated.Error(),
			},
		})
	}
	if dec := c.Evaluate(target); dec.Blocked() {
		return NewBlockedError(dec)
	}
	return nil
}

// ShouldCancelActive reports whether an active cancel directive matches target (drain returns false).
func (c *Controller) ShouldCancelActive(target Target) (Decision, bool) {
	dec := c.Evaluate(target)
	return dec, dec.CancelsActive()
}

// BreakerSnapshots returns lock-free, zero-DB-I/O breakerreg snapshots under "stoploss.directives".
func (c *Controller) BreakerSnapshots(now time.Time) []breakerreg.Snapshot {
	if c == nil {
		return breakerreg.SummarizeClosed(BreakerName, nil, breakerreg.DefaultMaxActive)
	}
	if now.IsZero() {
		now = c.now()
	}
	if c.HasStore() && !c.IsHydrated() {
		return []breakerreg.Snapshot{
			breakerreg.NewSnapshot(BreakerName, "store", breakerreg.StateDegraded, now, "unhydrated"),
		}
	}
	cur := c.cache.Load()
	var active []breakerreg.Snapshot
	if cur != nil {
		for _, d := range cur.snap.Directives {
			if !isDirectiveActiveAt(d, now) {
				continue
			}
			st := breakerreg.StatePaused
			if d.Action == proto.StopLossActionCancel {
				st = breakerreg.StateOpen
			}
			scope := string(d.Scope) + ":" + sanitizeBreakerField(d.Target, 96)
			since := cmp.Or(d.UpdatedAt, d.CreatedAt)
			reason := sanitizeBreakerField(cmp.Or(strings.TrimSpace(d.Reason), string(d.Action)), 96)
			active = append(active, breakerreg.NewSnapshot(BreakerName, scope, st, since, reason))
		}
	}
	return breakerreg.SummarizeClosed(BreakerName, active, breakerreg.DefaultMaxActive)
}

func sanitizeBreakerField(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			s = u.Host + u.Path
		} else {
			if i := strings.IndexAny(s, "?#"); i >= 0 {
				s = s[:i]
			}
			if at := strings.LastIndex(s, "@"); at >= 0 {
				s = s[at+1:]
			}
		}
	}
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if unicode.IsControl(r) || r == '\n' || r == '\r' || r == '\t' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return clampRunes(strings.TrimSpace(b.String()), maxRunes)
}
