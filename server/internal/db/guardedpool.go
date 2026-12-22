package db

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// guardedPool is DB.pool (#18578): the pgxpool.Pool methods the package calls, with three guards in front of
// every connection it hands out.
//
//   - A bounded acquire: a ctx without a deadline waits at most acquireWait (10s) for a connection and gets
//     ErrPoolSaturated, instead of waiting for ever behind holders that may themselves be waiting (a pool exhausted by
//     transactions that each want a second connection never frees one). Only the wait is bounded: the statement or
//     transaction then runs under the caller's own ctx, so a long query or a COPY is not cut short.
//   - Holders on record: every borrowed connection notes where it was taken and when. An acquire that waits longer
//     than holderReportAfter (1s) logs every current holder's age and call site, so a stall names its cause.
//   - Same-pool re-entry: a transaction begun through TransactionContext or conversationTransaction marks the ctx it
//     hands its callback (txScope). A connection asked for on that ctx from the same pool is a re-entrant acquire, the
//     shape that deadlocks a full pool. It is counted (db_pool_reentrant_acquire_total) and logged with both call
//     sites; strict mode (PERSONA_DB_STRICT_REENTRANT=1, or WithStrictReentrant in tests) refuses it with
//     ErrReentrantPoolAcquire.
//
// PERSONA_DB_GUARD=off turns all three off (the pools behave exactly as a bare pgxpool.Pool) as an instant rollback.
//
// A manager may run more than one pool (bulkheads): the primary, and pools of other roles (WithRolePool). Which one a
// call uses is the role its ctx carries (Background, Control), else the primary. The pools share one pidSet, so the
// connections of all of them are this process's (OtherManagers, BackendPIDs).
type guardedPool struct {
	primary *rolePool
	roles   map[PoolRole]*rolePool // the other roles' pools; fixed after open
	all     []*rolePool            // primary first
	guard   *poolGuard
}

// poolGuard is the settings and counters the pools of one DB share.
type poolGuard struct {
	off              bool
	strict           bool
	acquireWait      time.Duration
	reportAfter      time.Duration
	logf             func(string, ...any)
	reentrant        atomic.Int64
	saturated        atomic.Int64
	lockNotAvailable atomic.Int64
	abnormalDestroy  atomic.Int64
	txBegun          atomic.Int64
	// reported dedupes re-entry logs by call site: one line per site per reentrantLogEvery.
	reportedMu sync.Mutex
	reported   map[uintptr]time.Time
}

// rolePool is one pgxpool.Pool and the connections borrowed from it.
type rolePool struct {
	id    uint64
	role  PoolRole
	app   string
	p     *pgxpool.Pool
	guard *poolGuard
	// sem has a slot per connection the pool may open: a slot is taken before pgxpool's Acquire and given back when
	// the connection is released (releaseTracer), so the wait for a full pool happens here, where it is bounded and
	// reported, and an acquire that finds a slot costs no timer. nil (a pool wrapPool guards, without the tracer):
	// pgxpool waits, under a bounded ctx.
	sem chan struct{}
	// dialSem bounds concurrent replacement dials when connections are being opened or replaced after abnormal
	// teardown so a burst of short-ctx cancellations cannot stampede Postgres with simultaneous reconnects.
	dialSem chan struct{}
	// open is how many connections the pool has open (AfterConnect, BeforeClose): fewer than the slots taken means
	// the acquire dials, which is bounded too.
	open       atomic.Int64
	waiting    atomic.Int64
	destroying atomic.Int64
	// lastReport rate-limits the holder dumps of one pool (unix nanoseconds).
	lastReport     atomic.Int64
	mu             sync.Mutex
	holders        map[*pgx.Conn]*holder
	abnormalStreak int
	lastAbnormal   time.Time
	closing        bool
	closed         chan struct{}
	cooldownWG     sync.WaitGroup
	// rows and row are slabs the wrappers of Query and QueryRow are cut from, as pgxpool cuts its own: one
	// allocation per slabSize reads, never reused (a closed Rows may still be asked its Err).
	slabMu sync.Mutex
	rows   []guardedRows
	row    []guardedRow
}

const slabSize = 128

func (rp *rolePool) newRows(r pgx.Rows, c *pgxpool.Conn) *guardedRows {
	rp.slabMu.Lock()
	if len(rp.rows) == 0 {
		rp.rows = make([]guardedRows, slabSize)
	}
	gr := &rp.rows[0]
	rp.rows = rp.rows[1:]
	rp.slabMu.Unlock()
	gr.r, gr.c = r, c
	return gr
}

func (rp *rolePool) newRow(r pgx.Row, c *pgxpool.Conn) *guardedRow {
	rp.slabMu.Lock()
	if len(rp.row) == 0 {
		rp.row = make([]guardedRow, slabSize)
	}
	gr := &rp.row[0]
	rp.row = rp.row[1:]
	rp.slabMu.Unlock()
	gr.r, gr.c = r, c
	return gr
}

// holder is one borrowed connection: where it was taken and when. Holders are reused (holderPool): noting one
// allocates nothing.
type holder struct {
	since time.Time
	n     int
	pcs   [holderFrames]uintptr
}

var holderPool = sync.Pool{New: func() any { return new(holder) }}

// newHolder notes the stack of the code that asked for a connection (from the caller of the guardedPool method).
func newHolder() *holder {
	h := holderPool.Get().(*holder)
	h.n = runtime.Callers(3, h.pcs[:])
	return h
}

func (h *holder) stack() []uintptr { return h.pcs[:h.n] }

func freeHolder(h *holder) {
	if h != nil {
		holderPool.Put(h)
	}
}

// txScope is what a transaction's ctx carries: which pool its connection is from and where the transaction began.
type txScope struct {
	pool  uint64
	since time.Time
	pcs   []uintptr
	// done: the transaction ended; a goroutine the callback started that outlives it is not re-entering.
	done atomic.Bool
}

type txScopeKey struct{}
type poolRoleKey struct{}
type acquireWaitKey struct{}

var (
	// ErrPoolSaturated is an acquire that waited its whole budget (acquireWait, for a ctx without a deadline) for a
	// connection. It also matches context.DeadlineExceeded, which callers already treat as "the database was too slow".
	ErrPoolSaturated = errors.New("db: connection pool saturated")
	// ErrReentrantPoolAcquire is a connection asked for, in strict mode, on a ctx whose transaction already holds one
	// of the same pool.
	ErrReentrantPoolAcquire = errors.New("db: re-entrant acquire on the pool a transaction already holds")
)

const (
	// defaultAcquireWait bounds the wait for a connection when ctx has no deadline.
	defaultAcquireWait = 10 * time.Second
	// holderReportAfter is how long an acquire waits before the holders are logged.
	holderReportAfter = time.Second
	// holderReportEvery is the least time between two holder dumps of one pool.
	holderReportEvery = 5 * time.Second
	// reentrantLogEvery is the least time between two re-entry logs of one call site.
	reentrantLogEvery = time.Minute
	// holderFrames is how many frames a holder keeps.
	holderFrames = 32
	// abnormalDestroyCooldownBase and abnormalDestroyCooldownMax bound the per-slot reconnect cooldown
	// after an abnormal connection teardown (closed, busy, or non-idle transaction on Release).
	abnormalDestroyCooldownBase = 100 * time.Millisecond
	abnormalDestroyCooldownMax  = 2 * time.Second
	// abnormalCleanupWait bounds how long a destroyed slot waits on pgconn.CleanupDone() before applying cooldown.
	abnormalCleanupWait = 2 * time.Second
	// abnormalStreakReset clears the exponential cooldown streak after a quiet window without abnormal destroys.
	abnormalStreakReset = 10 * time.Second
)

// PoolRole names a pool of a manager's bulkheads: foreground (requests: RPC handlers, tools, interactions), background
// (loops, sweeps, batch writes) and control (probes, pg_stat_activity). Its name is the suffix of the pool's
// application_name ("persona-manager:fg"), so pg_stat_activity tells them apart; AppManager stays its prefix.
type PoolRole struct{ name string }

var (
	// PoolPrimary is a DB's only pool when no role is given: the application_name carries no suffix.
	PoolPrimary = PoolRole{}
	// PoolForeground serves requests.
	PoolForeground = PoolRole{"fg"}
	// PoolBackground serves the manager's own loops and batch writes.
	PoolBackground = PoolRole{"bg"}
	// PoolControl serves probes and control-plane reads.
	PoolControl = PoolRole{"ctl"}
	// PoolLease exclusively serves writer-lease acquire/renew/release so heartbeat renewal cannot queue behind
	// even the control pool's diagnostics or authentication reads. When a DB does not configure it, lease calls
	// fall back to PoolControl and then the primary pool.
	PoolLease = PoolRole{"lease"}
)

// String is the role's name ("" for PoolPrimary).
func (r PoolRole) String() string { return r.name }

// Background marks ctx for the background pool: what runs under it borrows from PoolBackground when the DB has one
// (else from the primary). Loops and sweeps mark the ctx they start with.
func Background(ctx context.Context) context.Context { return WithRole(ctx, PoolBackground) }

// Control marks ctx for the control pool (probes, pg_stat_activity, readiness refreshes).
func Control(ctx context.Context) context.Context { return WithRole(ctx, PoolControl) }

// WithRole marks ctx for role's pool.
func WithRole(ctx context.Context, role PoolRole) context.Context {
	if r, ok := ctx.Value(poolRoleKey{}).(PoolRole); ok && r == role {
		return ctx
	}
	return context.WithValue(ctx, poolRoleKey{}, role)
}

// PoolRoleFromContext returns the requested pool role, or PoolPrimary if none is set.
func PoolRoleFromContext(ctx context.Context) PoolRole {
	if ctx == nil {
		return PoolPrimary
	}
	role, _ := ctx.Value(poolRoleKey{}).(PoolRole)
	return role
}

// WithAcquireWait gives the acquires made under ctx (without a deadline) wait instead of the default budget; 0 or less
// waits without bound, as a bare pool does. Maintenance that queues on purpose (migrations, a copy between databases)
// uses it.
func WithAcquireWait(ctx context.Context, wait time.Duration) context.Context {
	return context.WithValue(ctx, acquireWaitKey{}, wait)
}

// OpenOption changes how Open, Attach and OpenPools make a DB's pools.
type OpenOption func(*openConfig)

type openConfig struct {
	maxConns            int32
	role                PoolRole
	extra               []rolePoolSpec
	acquireWait         time.Duration
	reportAfter         time.Duration
	strict              bool
	guardOff            bool
	sessionTimeoutsSet  bool
	statementTimeoutSet bool
	sessionTimeoutsOff  bool
	sessionTimeouts     PoolSessionTimeouts
	logf                func(string, ...any)
	pids                *pidSet
	compatibility       CompatibilityPolicy
	stepCatalog         func(MigrationTrack) []ControlledMigration
}

// WithMigrationCompatibility checks the given track before any schema changes, under the migration lock.
func WithMigrationCompatibility(policy CompatibilityPolicy) OpenOption {
	return func(c *openConfig) { c.compatibility = policy }
}

type rolePoolSpec struct {
	role     PoolRole
	maxConns int32
}

// WithMaxConns sets the primary pool's size (default 8).
func WithMaxConns(n int32) OpenOption {
	return func(c *openConfig) {
		if n > 0 {
			c.maxConns = n
		}
	}
}

// WithPoolRole names the primary pool's role: its application_name gets the role's suffix.
func WithPoolRole(role PoolRole) OpenOption { return func(c *openConfig) { c.role = role } }

// WithRolePool adds a pool of maxConns connections for role, used by the calls whose ctx carries role.
func WithRolePool(role PoolRole, maxConns int32) OpenOption {
	return func(c *openConfig) {
		if role != PoolPrimary && maxConns > 0 {
			c.extra = append(c.extra, rolePoolSpec{role: role, maxConns: maxConns})
		}
	}
}

// WithStrictReentrant refuses same-pool re-entry with ErrReentrantPoolAcquire (tests; PERSONA_DB_STRICT_REENTRANT=1).
func WithStrictReentrant() OpenOption { return func(c *openConfig) { c.strict = true } }

// WithGuardOff turns the guards off, as PERSONA_DB_GUARD=off does.
func WithGuardOff() OpenOption { return func(c *openConfig) { c.guardOff = true } }

// WithDefaultAcquireWait changes the acquire budget of a ctx without a deadline (tests).
func WithDefaultAcquireWait(d time.Duration) OpenOption {
	return func(c *openConfig) { c.acquireWait = d }
}

// WithHolderReportAfter changes how long an acquire waits before the holders are logged (tests).
func WithHolderReportAfter(d time.Duration) OpenOption {
	return func(c *openConfig) { c.reportAfter = d }
}

// WithLogf sends the guard's logs to logf instead of the standard logger.
func WithLogf(logf func(string, ...any)) OpenOption { return func(c *openConfig) { c.logf = logf } }

func newOpenConfig(opts []OpenOption) *openConfig {
	c := &openConfig{maxConns: 8, acquireWait: defaultAcquireWait, reportAfter: holderReportAfter, stepCatalog: MigrationSteps}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("PERSONA_DB_GUARD")), "off") {
		c.guardOff = true
	}
	if v := strings.TrimSpace(os.Getenv("PERSONA_DB_STRICT_REENTRANT")); v == "1" || strings.EqualFold(v, "true") {
		c.strict = true
	}
	if c.logf == nil {
		c.logf = log.Printf
	}
	return c
}

var poolIDs atomic.Uint64

// appWithRole is app with role's suffix ("persona-manager:fg"); app itself for the primary role.
func appWithRole(app string, role PoolRole) string {
	if role == PoolPrimary || app == "" {
		return app
	}
	return app + ":" + role.name
}

// openPools connects the primary pool and the role pools of cfg.
func openPools(ctx context.Context, url, app string, cfg *openConfig) (*guardedPool, error) {
	g := &guardedPool{guard: &poolGuard{off: cfg.guardOff, strict: cfg.strict, acquireWait: cfg.acquireWait,
		reportAfter: cfg.reportAfter, logf: cfg.logf}}
	specs := append([]rolePoolSpec{{role: cfg.role, maxConns: cfg.maxConns}}, cfg.extra...)
	for i, spec := range specs {
		rp := &rolePool{id: poolIDs.Add(1), role: spec.role, guard: g.guard, holders: map[*pgx.Conn]*holder{}, closed: make(chan struct{})}
		if !g.guard.off {
			rp.sem = make(chan struct{}, spec.maxConns)
			rp.dialSem = make(chan struct{}, max(1, min(int(spec.maxConns)/2, 4)))
		}
		p, err := connectPool(ctx, url, app, spec.role, spec.maxConns, cfg.pids, rp, cfg)
		if err != nil {
			g.Close()
			return nil, err
		}
		rp.p = p
		rp.app = p.Config().ConnConfig.RuntimeParams["application_name"]
		g.all = append(g.all, rp)
		if i == 0 {
			g.primary = rp
			continue
		}
		if g.roles == nil {
			g.roles = map[PoolRole]*rolePool{}
		}
		g.roles[spec.role] = rp
	}
	return g, nil
}

// pick is the pool ctx's role names, else the primary.
func (g *guardedPool) pick(ctx context.Context) *rolePool {
	if len(g.roles) > 0 {
		if r, ok := ctx.Value(poolRoleKey{}).(PoolRole); ok {
			if rp := g.roles[r]; rp != nil {
				return rp
			}
			if r == PoolLease {
				if rp := g.roles[PoolControl]; rp != nil {
					return rp
				}
			}
		}
	}
	return g.primary
}

// acquire borrows a connection from the pool ctx picks, under the guards.
func (g *guardedPool) acquire(ctx context.Context) (*pgxpool.Conn, *rolePool, error) {
	rp := g.pick(ctx)
	if g.guard.off {
		c, err := rp.p.Acquire(ctx)
		return c, rp, err
	}
	h := newHolder()
	if err := g.guard.checkReentrant(ctx, rp, h.stack()); err != nil {
		freeHolder(h)
		return nil, rp, err
	}
	if rp.sem == nil {
		return g.acquireBounded(ctx, rp, h)
	}
	select {
	case rp.sem <- struct{}{}:
	default:
		if err := rp.waitSlot(ctx, h); err != nil {
			freeHolder(h)
			return nil, rp, err
		}
	}
	// A slot is a connection pgxpool has idle or may open. Opening one dials: that is bounded as the wait is,
	// and concurrent replacement dials are capped by dialSem so abnormal teardown storms cannot stampede Postgres.
	actx, budget, cancel := ctx, time.Duration(0), context.CancelFunc(nil)
	needsDial := rp.open.Load() < int64(len(rp.sem)) || rp.destroying.Load() > 0
	if needsDial {
		actx, budget, cancel = g.guard.bounded(ctx)
	}
	if needsDial && rp.dialSem != nil {
		select {
		case rp.dialSem <- struct{}{}:
			defer func() { <-rp.dialSem }()
		case <-actx.Done():
			err := actx.Err()
			if budget > 0 && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				g.guard.saturated.Add(1)
				err = &saturatedError{pool: rp.app, waited: budget}
			}
			if cancel != nil {
				cancel()
			}
			rp.freeSlot()
			freeHolder(h)
			return nil, rp, err
		}
	}
	c, err := rp.p.Acquire(actx)
	if cancel != nil {
		cancel()
	}
	if err != nil {
		if budget > 0 && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			g.guard.saturated.Add(1)
			err = &saturatedError{pool: rp.app, waited: budget}
		}
		rp.freeSlot()
		freeHolder(h)
		return nil, rp, err
	}
	rp.addHolder(c.Conn(), h)
	return c, rp, nil
}

// waitSlot waits for a slot of a full pool: until ctx ends, or for the acquire budget when ctx has no deadline. It
// logs the holders once it has waited reportAfter, and again when the budget runs out.
func (rp *rolePool) waitSlot(ctx context.Context, h *holder) error {
	pg := rp.guard
	rp.waiting.Add(1)
	defer rp.waiting.Add(-1)
	start := time.Now()
	var budget time.Duration
	var budgetC, reportC <-chan time.Time
	if _, ok := ctx.Deadline(); !ok {
		budget = pg.acquireWait
		if v, ok := ctx.Value(acquireWaitKey{}).(time.Duration); ok {
			budget = v
		}
		if budget > 0 {
			t := time.NewTimer(budget)
			defer t.Stop()
			budgetC = t.C
		}
	}
	if pg.reportAfter > 0 {
		t := time.NewTimer(pg.reportAfter)
		defer t.Stop()
		reportC = t.C
	}
	for {
		select {
		case rp.sem <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-budgetC:
			pg.saturated.Add(1)
			rp.reportHolders("saturated", start, h.stack(), true)
			return &saturatedError{pool: rp.app, waited: budget}
		case <-reportC:
			reportC = nil
			rp.reportHolders("waiting", start, h.stack(), false)
		}
	}
}

func (rp *rolePool) freeSlot() {
	if rp.sem == nil {
		return
	}
	select {
	case <-rp.sem:
	default:
	}
}

// acquireBounded is acquire for a pool without slots: pgxpool waits, under the budget, with a timer for the report.
func (g *guardedPool) acquireBounded(ctx context.Context, rp *rolePool, h *holder) (*pgxpool.Conn, *rolePool, error) {
	actx, budget, cancel := g.guard.bounded(ctx)
	rp.waiting.Add(1)
	start := time.Now()
	var report *time.Timer
	if g.guard.reportAfter > 0 {
		report = time.AfterFunc(g.guard.reportAfter, func() { rp.reportHolders("waiting", start, h.stack(), false) })
	}
	c, err := rp.p.Acquire(actx)
	if report != nil {
		report.Stop()
	}
	rp.waiting.Add(-1)
	if cancel != nil {
		cancel()
	}
	if err != nil {
		if budget > 0 && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			g.guard.saturated.Add(1)
			rp.reportHolders("saturated", start, h.stack(), true)
			err = &saturatedError{pool: rp.app, waited: budget}
		}
		freeHolder(h)
		return nil, rp, err
	}
	rp.addHolder(c.Conn(), h)
	return c, rp, nil
}

// bounded is ctx with the acquire budget when it has no deadline of its own, and that budget (0: none added).
func (pg *poolGuard) bounded(ctx context.Context) (context.Context, time.Duration, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, 0, nil
	}
	wait := pg.acquireWait
	if v, ok := ctx.Value(acquireWaitKey{}).(time.Duration); ok {
		wait = v
	}
	if wait <= 0 {
		return ctx, 0, nil
	}
	actx, cancel := context.WithTimeout(ctx, wait)
	return actx, wait, cancel
}

// saturatedError is ErrPoolSaturated for one pool; it also matches context.DeadlineExceeded.
type saturatedError struct {
	pool   string
	waited time.Duration
}

func (e *saturatedError) Error() string {
	return fmt.Sprintf("%v: %s had no free connection within %s", ErrPoolSaturated, e.pool, e.waited)
}

func (e *saturatedError) Is(target error) bool {
	return target == ErrPoolSaturated || target == context.DeadlineExceeded
}

// checkReentrant notes (and in strict mode refuses) an acquire on a ctx whose transaction holds rp's connection.
func (pg *poolGuard) checkReentrant(ctx context.Context, rp *rolePool, pcs []uintptr) error {
	s, ok := ctx.Value(txScopeKey{}).(*txScope)
	if !ok || s.pool != rp.id || s.done.Load() {
		return nil
	}
	total := pg.reentrant.Add(1)
	site := uintptr(0)
	if len(pcs) > 0 {
		site = pcs[0]
	}
	if pg.logOnce(site) || pg.strict {
		pg.logf("db_pool_reentrant_acquire_total=%d pool=%s: a transaction's ctx asks its own pool for another connection (#18578)\n"+
			"transaction began (%s ago):\n%s\nre-entrant acquire:\n%s", total, rp.app, time.Since(s.since).Round(time.Millisecond),
			formatStack(s.pcs), formatStack(pcs))
	}
	if pg.strict {
		return fmt.Errorf("%w (pool %s)\ntransaction began at:\n%s\nre-entrant acquire at:\n%s", ErrReentrantPoolAcquire, rp.app,
			formatStack(s.pcs), formatStack(pcs))
	}
	return nil
}

func (pg *poolGuard) logOnce(site uintptr) bool {
	pg.reportedMu.Lock()
	defer pg.reportedMu.Unlock()
	now := time.Now()
	if at, ok := pg.reported[site]; ok && now.Sub(at) < reentrantLogEvery {
		return false
	}
	if pg.reported == nil {
		pg.reported = map[uintptr]time.Time{}
	}
	pg.reported[site] = now
	return true
}

func (rp *rolePool) addHolder(c *pgx.Conn, h *holder) {
	h.since = time.Now()
	rp.mu.Lock()
	rp.holders[c] = h
	rp.mu.Unlock()
}

// isAbnormalRelease mirrors pgxpool's Conn.Release destroy condition so the guard can hold
// back slot reuse while pgconn finishes asynchronous cancel/close cleanup and avoid reconnect storms.
func isAbnormalRelease(c *pgx.Conn) bool {
	if c == nil {
		return false
	}
	pgc := c.PgConn()
	return c.IsClosed() || pgc == nil || pgc.IsBusy() || pgc.TxStatus() != 'I'
}

func abnormalCooldownFor(streak int) time.Duration {
	if streak <= 0 {
		return 0
	}
	d := abnormalDestroyCooldownBase
	for i := 1; i < streak && d < abnormalDestroyCooldownMax; i++ {
		d *= 2
	}
	return min(d, abnormalDestroyCooldownMax)
}

// deferAbnormalSlot holds a destroyed connection's semaphore slot until pgconn finishes
// async teardown (bounded) plus the adaptive cooldown, waking immediately on pool Close.
func (rp *rolePool) deferAbnormalSlot(c *pgx.Conn, cooldown time.Duration) {
	var cleanupDone <-chan struct{}
	if c != nil && c.PgConn() != nil {
		cleanupDone = c.PgConn().CleanupDone()
	}
	go func() {
		defer rp.cooldownWG.Done()
		defer rp.destroying.Add(-1)
		defer rp.freeSlot()
		if cleanupDone != nil {
			t := time.NewTimer(abnormalCleanupWait)
			select {
			case <-cleanupDone:
				t.Stop()
			case <-t.C:
			case <-rp.closed:
				t.Stop()
				return
			}
		}
		if cooldown > 0 {
			t := time.NewTimer(cooldown)
			select {
			case <-t.C:
			case <-rp.closed:
				t.Stop()
				return
			}
		}
	}()
}

func (rp *rolePool) closeCooldowns() {
	rp.mu.Lock()
	if !rp.closing {
		rp.closing = true
		if rp.closed != nil {
			close(rp.closed)
		}
	}
	rp.mu.Unlock()
	rp.cooldownWG.Wait()
}

// released forgets c's holder and gives its slot back (with bounded teardown cooldown on abnormal destroy).
func (rp *rolePool) released(c *pgx.Conn) {
	abnormal := isAbnormalRelease(c)
	rp.mu.Lock()
	h, ok := rp.holders[c]
	delete(rp.holders, c)
	if !ok {
		rp.mu.Unlock()
		return
	}
	if !abnormal {
		rp.abnormalStreak = 0
		rp.mu.Unlock()
		freeHolder(h)
		rp.freeSlot()
		return
	}
	rp.guard.abnormalDestroy.Add(1)
	now := time.Now()
	if !rp.lastAbnormal.IsZero() && now.Sub(rp.lastAbnormal) > abnormalStreakReset {
		rp.abnormalStreak = 0
	}
	rp.abnormalStreak++
	rp.lastAbnormal = now
	cooldown := abnormalCooldownFor(rp.abnormalStreak)
	deferSlot := rp.sem != nil && !rp.closing
	if deferSlot {
		rp.cooldownWG.Add(1)
		rp.destroying.Add(1)
	}
	rp.mu.Unlock()
	freeHolder(h)
	if deferSlot {
		rp.deferAbnormalSlot(c, cooldown)
		return
	}
	rp.freeSlot()
}

// HolderInfo is one borrowed connection as PoolStats and the holder logs show it.
type HolderInfo struct {
	Age    time.Duration
	Caller string // the first frame outside this file
	Stack  string
}

func (rp *rolePool) holderInfos() []HolderInfo {
	type held struct {
		since time.Time
		pcs   []uintptr
	}
	rp.mu.Lock() // copied under the lock: a released holder is reused
	list := make([]held, 0, len(rp.holders))
	for _, h := range rp.holders {
		list = append(list, held{since: h.since, pcs: slices.Clone(h.stack())})
	}
	rp.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].since.Before(list[j].since) })
	now := time.Now()
	out := make([]HolderInfo, 0, len(list))
	for _, h := range list {
		stack := formatStack(h.pcs)
		caller, _, _ := strings.Cut(stack, "\n")
		out = append(out, HolderInfo{Age: now.Sub(h.since), Caller: strings.TrimSpace(caller), Stack: stack})
	}
	return out
}

// reportHolders logs every holder of rp for an acquire waiting since start (rate-limited unless force).
func (rp *rolePool) reportHolders(why string, start time.Time, pcs []uintptr, force bool) {
	now := time.Now()
	last := rp.lastReport.Load()
	if !force && last != 0 && now.Sub(time.Unix(0, last)) < holderReportEvery {
		return
	}
	rp.lastReport.Store(now.UnixNano())
	st := rp.p.Stat()
	var b strings.Builder
	fmt.Fprintf(&b, "db pool %s %s: an acquire has waited %s (total %d, acquired %d, idle %d, max %d, waiting %d)\nwaiting acquire:\n%s",
		rp.app, why, now.Sub(start).Round(time.Millisecond), st.TotalConns(), st.AcquiredConns(), st.IdleConns(), st.MaxConns(),
		rp.waiting.Load(), formatStack(pcs))
	for i, h := range rp.holderInfos() {
		fmt.Fprintf(&b, "\nholder %d, held %s:\n%s", i+1, h.Age.Round(time.Millisecond), h.Stack)
	}
	rp.guard.logf("%s", b.String())
}

// callers is the stack of the code that asked for a connection, frames of this file left out by formatStack.
func callers() []uintptr {
	pcs := make([]uintptr, holderFrames)
	n := runtime.Callers(3, pcs)
	return pcs[:n]
}

// formatStack is pcs as "function file:line" lines, without the frames of the guard itself and of pgx.
func formatStack(pcs []uintptr) string {
	if len(pcs) == 0 {
		return "  (no stack)"
	}
	frames := runtime.CallersFrames(pcs)
	var b strings.Builder
	for {
		f, more := frames.Next()
		if !strings.HasSuffix(f.File, "/guardedpool.go") && !strings.Contains(f.File, "/jackc/pgx/") && f.Function != "" {
			fmt.Fprintf(&b, "  %s %s:%d\n", f.Function, f.File, f.Line)
		}
		if !more {
			break
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// scoped is ctx marked as the transaction of rp begun at pcs, and the call that marks the transaction ended.
func scoped(ctx context.Context, rp *rolePool, pcs []uintptr) (context.Context, func()) {
	if rp == nil || rp.guard.off {
		return ctx, func() {}
	}
	s := &txScope{pool: rp.id, since: time.Now(), pcs: pcs}
	return context.WithValue(ctx, txScopeKey{}, s), func() { s.done.Store(true) }
}

// releaseTracer counts lock refusals and forgets a holder when its connection goes back
// (pgxpool calls TraceRelease on every Release). As the pool's ConnConfig.Tracer it also
// observes SQLSTATE 55P03 from both NOWAIT failures and lock_timeout.
type releaseTracer struct{ rp *rolePool }

func (t releaseTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (t releaseTracer) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if t.rp == nil {
		return
	}
	var pgErr *pgconn.PgError
	if errors.As(data.Err, &pgErr) && pgErr.Code == "55P03" {
		t.rp.guard.lockNotAvailable.Add(1)
	}
}

func (t releaseTracer) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if t.rp != nil && data.Conn != nil {
		t.rp.released(data.Conn)
	}
}

// ---- the pgxpool.Pool methods the package uses ----

// Acquire borrows a connection; the caller releases it.
func (g *guardedPool) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	c, _, err := g.acquire(ctx)
	return c, err
}

func (g *guardedPool) acquireWithRole(ctx context.Context) (*pgxpool.Conn, PoolRole, error) {
	c, rp, err := g.acquire(ctx)
	return c, rp.role, err
}

func (g *guardedPool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c, _, err := g.acquire(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer c.Release()
	return c.Exec(ctx, sql, args...)
}

func (g *guardedPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c, rp, err := g.acquire(ctx)
	if err != nil {
		return errRows{err: err}, err
	}
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		c.Release()
		return errRows{err: err}, err
	}
	return rp.newRows(rows, c), nil
}

func (g *guardedPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c, rp, err := g.acquire(ctx)
	if err != nil {
		return errRow{err: err}
	}
	return rp.newRow(c.QueryRow(ctx, sql, args...), c)
}

func (g *guardedPool) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	c, _, err := g.acquire(ctx)
	if err != nil {
		return errBatchResults{err: err}
	}
	return &guardedBatch{br: c.SendBatch(ctx, b), c: c}
}

func (g *guardedPool) Begin(ctx context.Context) (pgx.Tx, error) {
	return g.BeginTx(ctx, pgx.TxOptions{})
}

func (g *guardedPool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, _, err := g.beginTx(ctx, opts)
	return tx, err
}

// beginTx is BeginTx that also says which pool the transaction's connection is from.
func (g *guardedPool) beginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, *rolePool, error) {
	c, rp, err := g.acquire(ctx)
	if err != nil {
		return nil, rp, err
	}
	tx, err := c.BeginTx(ctx, opts)
	if err != nil {
		c.Release()
		return nil, rp, err
	}
	g.guard.txBegun.Add(1)
	return &guardedTx{Tx: tx, c: c}, rp, nil
}

// Ping pings every pool.
func (g *guardedPool) Ping(ctx context.Context) error {
	for _, rp := range g.all {
		if err := rp.p.Ping(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Config is the primary pool's configuration.
func (g *guardedPool) Config() *pgxpool.Config { return g.primary.p.Config() }

// Close closes every pool.
func (g *guardedPool) Close() {
	for _, rp := range g.all {
		rp.closeCooldowns()
		if rp.p != nil {
			rp.p.Close()
		}
	}
}

// txFunc runs fn in a transaction whose ctx carries the txScope (the callback's queries through the pool are
// re-entrant acquires); like pgx.BeginTxFunc otherwise.
func (g *guardedPool) txFunc(ctx context.Context, opts pgx.TxOptions, fn func(context.Context, pgx.Tx) error) (err error) {
	pcs := callers()
	tx, rp, err := g.beginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer func() {
		rollbackErr := tx.Rollback(ctx)
		if rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			err = rollbackErr
		}
	}()
	sctx, end := scoped(ctx, rp, pcs)
	defer end()
	if fErr := fn(sctx, tx); fErr != nil {
		_ = tx.Rollback(ctx)
		return fErr
	}
	return tx.Commit(ctx)
}

// guardedTx releases its connection when the transaction ends.
type guardedTx struct {
	pgx.Tx
	c    *pgxpool.Conn
	once sync.Once
}

func (t *guardedTx) release() { t.once.Do(t.c.Release) }

// Commit and Rollback end the transaction either way (as pgxpool's Tx does), so both release.
func (t *guardedTx) Commit(ctx context.Context) error {
	defer t.release()
	return t.Tx.Commit(ctx)
}

func (t *guardedTx) Rollback(ctx context.Context) error {
	defer t.release()
	return t.Tx.Rollback(ctx)
}

// guardedRow releases its connection once scanned.
type guardedRow struct {
	r pgx.Row
	c *pgxpool.Conn
}

func (r *guardedRow) Scan(dest ...any) error {
	defer r.c.Release()
	return r.r.Scan(dest...)
}

// guardedRows releases its connection when closed (Next closes it at the end).
type guardedRows struct {
	r    pgx.Rows
	c    *pgxpool.Conn
	once sync.Once
}

func (r *guardedRows) Close() {
	r.r.Close()
	r.once.Do(r.c.Release)
}

func (r *guardedRows) Err() error                                   { return r.r.Err() }
func (r *guardedRows) CommandTag() pgconn.CommandTag                { return r.r.CommandTag() }
func (r *guardedRows) FieldDescriptions() []pgconn.FieldDescription { return r.r.FieldDescriptions() }
func (r *guardedRows) Scan(dest ...any) error                       { return r.r.Scan(dest...) }
func (r *guardedRows) Values() ([]any, error)                       { return r.r.Values() }
func (r *guardedRows) RawValues() [][]byte                          { return r.r.RawValues() }
func (r *guardedRows) Conn() *pgx.Conn                              { return r.r.Conn() }

func (r *guardedRows) Next() bool {
	if r.r.Next() {
		return true
	}
	r.Close()
	return false
}

// guardedBatch releases its connection when the batch is closed.
type guardedBatch struct {
	br   pgx.BatchResults
	c    *pgxpool.Conn
	once sync.Once
}

func (b *guardedBatch) Exec() (pgconn.CommandTag, error) { return b.br.Exec() }
func (b *guardedBatch) Query() (pgx.Rows, error)         { return b.br.Query() }
func (b *guardedBatch) QueryRow() pgx.Row                { return b.br.QueryRow() }

func (b *guardedBatch) Close() error {
	err := b.br.Close()
	b.once.Do(b.c.Release)
	return err
}

// errRow, errRows and errBatchResults are an acquire's error in the shapes pgxpool returns it in.
type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

type errRows struct{ err error }

func (errRows) Close()                                       {}
func (r errRows) Err() error                                 { return r.err }
func (errRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (errRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (errRows) Next() bool                                   { return false }
func (r errRows) Scan(...any) error                          { return r.err }
func (r errRows) Values() ([]any, error)                     { return nil, r.err }
func (errRows) RawValues() [][]byte                          { return nil }
func (errRows) Conn() *pgx.Conn                              { return nil }

type errBatchResults struct{ err error }

func (b errBatchResults) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, b.err }
func (b errBatchResults) Query() (pgx.Rows, error)         { return errRows{err: b.err}, b.err }
func (b errBatchResults) QueryRow() pgx.Row                { return errRow{err: b.err} }
func (b errBatchResults) Close() error                     { return b.err }

// ---- what the pools report ----

// PoolStat is one pool of PoolStats.
type PoolStat struct {
	Role        string // "" for a DB's only pool, else fg, bg or ctl
	Application string // its application_name
	MaxConns    int32
	Total       int32
	Acquired    int32
	Idle        int32
	Waiting     int64 // acquires waiting now
	// AcquireCount and EmptyAcquireCount are pgxpool's: every acquire, and those that found no idle connection.
	AcquireCount      int64
	EmptyAcquireCount int64
	Holders           []HolderInfo // oldest first
}

// PoolStatsReport is what PoolStats says of a DB's pools and their guard.
type PoolStatsReport struct {
	Guard  bool // false when PERSONA_DB_GUARD=off
	Strict bool
	// ReentrantAcquireTotal is db_pool_reentrant_acquire_total: same-pool acquires on a transaction's ctx.
	ReentrantAcquireTotal int64
	// SaturatedTotal counts the acquires that waited their whole budget.
	SaturatedTotal int64
	// LockNotAvailableTotal counts Postgres SQLSTATE 55P03 errors from lock_timeout and NOWAIT.
	LockNotAvailableTotal int64
	// AbnormalDestroyTotal counts connections released closed, busy, or inside an open transaction.
	AbnormalDestroyTotal int64
	// TransactionsBegun counts the transactions begun on the pools.
	TransactionsBegun int64
	Pools             []PoolStat
}

// PoolStats is a read-only look at the DB's pools: their sizes, use and current holders.
func (d *DB) PoolStats() PoolStatsReport {
	g := d.pool
	out := PoolStatsReport{Guard: !g.guard.off, Strict: g.guard.strict, ReentrantAcquireTotal: g.guard.reentrant.Load(),
		SaturatedTotal: g.guard.saturated.Load(), LockNotAvailableTotal: g.guard.lockNotAvailable.Load(),
		AbnormalDestroyTotal: g.guard.abnormalDestroy.Load(), TransactionsBegun: g.guard.txBegun.Load()}
	for _, rp := range g.all {
		st := rp.p.Stat()
		out.Pools = append(out.Pools, PoolStat{Role: rp.role.name, Application: rp.app, MaxConns: st.MaxConns(), Total: st.TotalConns(),
			Acquired: st.AcquiredConns(), Idle: st.IdleConns(), Waiting: rp.waiting.Load(), AcquireCount: st.AcquireCount(),
			EmptyAcquireCount: st.EmptyAcquireCount(), Holders: rp.holderInfos()})
	}
	return out
}

// IdleInTx is one of this process's server sessions idle in a transaction.
type IdleInTx struct {
	PID         int32
	Application string
	Age         time.Duration // since its state changed to idle in transaction
	Query       string        // the last statement it ran
}

// AgedIdleInTx lists this process's connections that have been idle in a transaction for at least minAge, oldest
// first: a transaction left open across slow work. It reads pg_stat_activity on the control pool when there is one.
func (d *DB) AgedIdleInTx(ctx context.Context, minAge time.Duration) ([]IdleInTx, error) {
	rows, err := d.pool.Query(Control(ctx), `SELECT pid, coalesce(application_name, ''), extract(epoch FROM (now() - state_change)), left(coalesce(query, ''), 200)
		FROM pg_stat_activity WHERE datname = current_database() AND pid = ANY($1::int4[]) AND state IN ('idle in transaction', 'idle in transaction (aborted)')
		AND now() - state_change >= $2::interval ORDER BY state_change`, d.pids.list(), fmt.Sprintf("%d microseconds", minAge.Microseconds()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IdleInTx
	for rows.Next() {
		var x IdleInTx
		var secs float64
		if err := rows.Scan(&x.PID, &x.Application, &secs, &x.Query); err != nil {
			return nil, err
		}
		x.Age = time.Duration(secs * float64(time.Second))
		out = append(out, x)
	}
	return out, rows.Err()
}

// PoolCapacity is what CheckPoolCapacity read of the server's connection limit.
type PoolCapacity struct {
	MaxConnections int // the server's max_connections
	InUse          int // connections open now, every database and role
	Reserved       int // superuser_reserved_connections + reserved_connections
	Wanted         int // this DB's pools at their full size
	Ours           int // of InUse, this DB's own connections
}

// Headroom is how many connections the server has left once this DB's pools are full, next to everyone else's open
// now (a second manager overlapping a rolling restart needs as many again).
func (c PoolCapacity) Headroom() int {
	return c.MaxConnections - c.Reserved - (c.InUse - c.Ours) - c.Wanted
}

// CheckPoolCapacity reads the server's max_connections and how many connections are open, on the control pool, for a
// start-up warning when this DB's pools would not fit (best effort: a role that may not read them gets an error).
func (d *DB) CheckPoolCapacity(ctx context.Context) (PoolCapacity, error) {
	var c PoolCapacity
	for _, rp := range d.pool.all {
		c.Wanted += int(rp.p.Config().MaxConns)
	}
	c.Ours = len(d.pids.list())
	err := d.pool.QueryRow(Control(ctx), `SELECT current_setting('max_connections')::int,
		coalesce(current_setting('superuser_reserved_connections', true), '0')::int + coalesce(nullif(current_setting('reserved_connections', true), ''), '0')::int,
		(SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend')::int`).Scan(&c.MaxConnections, &c.Reserved, &c.InUse)
	return c, err
}

// wrapPool guards a pool made elsewhere (tests that dial with their own configuration): the default guards, holders
// noted but, without the release tracer, not forgotten on release.
func wrapPool(p *pgxpool.Pool) *guardedPool {
	cfg := newOpenConfig(nil)
	g := &guardedPool{guard: &poolGuard{off: cfg.guardOff, strict: cfg.strict, acquireWait: cfg.acquireWait,
		reportAfter: cfg.reportAfter, logf: cfg.logf}}
	rp := &rolePool{id: poolIDs.Add(1), p: p, guard: g.guard, holders: map[*pgx.Conn]*holder{},
		app: p.Config().ConnConfig.RuntimeParams["application_name"]}
	g.primary, g.all = rp, []*rolePool{rp}
	return g
}
