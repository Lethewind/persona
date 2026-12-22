package db

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestPoolSessionTimeoutsRoleDefaultsAndKillSwitch verifies per-role Postgres timeouts for
// :fg, :bg, and :ctl pools and confirms PERSONA_DB_SESSION_TIMEOUTS=off disables them instantly.
func TestPoolSessionTimeoutsRoleDefaultsAndKillSwitch(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	_ = open(t)
	ctx := t.Context()

	d, err := Open(ctx, url, ManagerSet,
		WithPoolRole(PoolForeground), WithMaxConns(2),
		WithRolePool(PoolBackground, 2),
		WithRolePool(PoolControl, 1),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	check := func(roleCtx context.Context, wantIdle, wantLock, wantStatement string) {
		t.Helper()
		var gotIdle, gotLock, gotStatement string
		if err := d.QueryRow(roleCtx, `SELECT current_setting('idle_in_transaction_session_timeout'), current_setting('lock_timeout'), current_setting('statement_timeout')`).Scan(&gotIdle, &gotLock, &gotStatement); err != nil {
			t.Fatalf("read PG timeouts: %v", err)
		}
		if gotIdle != wantIdle || gotLock != wantLock || gotStatement != wantStatement {
			t.Fatalf("PG timeouts = (idle=%q, lock=%q, statement=%q), want (%q, %q, %q)", gotIdle, gotLock, gotStatement, wantIdle, wantLock, wantStatement)
		}
	}
	check(ctx, "30s", "3s", "30s")
	check(Background(ctx), "1min", "30s", "5min")
	check(Control(ctx), "10s", "5s", "10s")

	// Kill switch disables all session timeouts on newly opened pools.
	t.Setenv(EnvSessionTimeouts, "off")
	offDB, err := Open(ctx, url, ManagerSet, WithPoolRole(PoolForeground), WithMaxConns(1))
	if err != nil {
		t.Fatal(err)
	}
	defer offDB.Close()
	var gotIdle, gotLock, gotStatement string
	if err := offDB.QueryRow(ctx, `SELECT current_setting('idle_in_transaction_session_timeout'), current_setting('lock_timeout'), current_setting('statement_timeout')`).Scan(&gotIdle, &gotLock, &gotStatement); err != nil {
		t.Fatal(err)
	}
	if gotIdle != "0" || gotLock != "0" || gotStatement != "0" {
		t.Fatalf("with %s=off, got (idle=%q, lock=%q, statement=%q), want (0, 0, 0)", EnvSessionTimeouts, gotIdle, gotLock, gotStatement)
	}
}

// TestPoolStatementTimeoutConfigPrecedence checks global and per-role environment
// overrides, explicit Open options, and preservation of an existing database_url setting.
func TestPoolStatementTimeoutConfigPrecedence(t *testing.T) {
	t.Setenv("PERSONA_DB_STATEMENT_TIMEOUT", "25ms")
	t.Setenv("PERSONA_DB_STATEMENT_TIMEOUT_FG", "50ms")
	if got := resolvePoolSessionTimeouts(PoolForeground, nil).Statement; got != 50*time.Millisecond {
		t.Fatalf("foreground statement timeout = %s, want 50ms", got)
	}
	if got := resolvePoolSessionTimeouts(PoolBackground, nil).Statement; got != 25*time.Millisecond {
		t.Fatalf("background statement timeout = %s, want 25ms", got)
	}
	if got := defaultPoolSessionTimeouts(PoolPrimary).Statement; got != 2*time.Minute {
		t.Fatalf("primary default statement timeout = %s, want 2m", got)
	}

	params := map[string]string{"statement_timeout": "7500", "idle_in_transaction_session_timeout": "17000"}
	applySessionTimeouts(params, PoolForeground, nil)
	if params["statement_timeout"] != "7500" || params["idle_in_transaction_session_timeout"] != "17000" {
		t.Fatalf("database_url settings were overwritten: %+v", params)
	}

	cfg := newOpenConfig([]OpenOption{WithStatementTimeout(0)})
	applySessionTimeouts(params, PoolForeground, cfg)
	if _, exists := params["statement_timeout"]; exists {
		t.Fatalf("WithStatementTimeout(0) did not disable the URL setting: %+v", params)
	}
	if params["idle_in_transaction_session_timeout"] != "17000" {
		t.Fatalf("statement-only option changed the URL idle timeout: %+v", params)
	}

	cfg = newOpenConfig([]OpenOption{WithSessionTimeouts(3*time.Second, 4*time.Second), WithStatementTimeout(5 * time.Millisecond)})
	params = map[string]string{"statement_timeout": "9", "idle_in_transaction_session_timeout": "9", "lock_timeout": "9"}
	applySessionTimeouts(params, PoolForeground, cfg)
	if params["statement_timeout"] != "5" || params["idle_in_transaction_session_timeout"] != "3000" || params["lock_timeout"] != "4000" {
		t.Fatalf("explicit options did not win: %+v", params)
	}
}

// TestResolvePoolSessionTimeoutsPreservesUnsetEnvOverrides verifies that setting only
// WithStatementTimeout preserves PERSONA_DB_IDLE_IN_TX_TIMEOUT* and PERSONA_DB_LOCK_TIMEOUT*
// environment overrides, and setting only WithSessionTimeouts preserves PERSONA_DB_STATEMENT_TIMEOUT*
// environment overrides.
func TestResolvePoolSessionTimeoutsPreservesUnsetEnvOverrides(t *testing.T) {
	t.Setenv("PERSONA_DB_STATEMENT_TIMEOUT", "25ms")
	t.Setenv("PERSONA_DB_STATEMENT_TIMEOUT_FG", "50ms")
	t.Setenv("PERSONA_DB_STATEMENT_TIMEOUT_CTL", "off")
	t.Setenv("PERSONA_DB_IDLE_IN_TX_TIMEOUT", "11s")
	t.Setenv("PERSONA_DB_IDLE_IN_TX_TIMEOUT_FG", "13s")
	t.Setenv("PERSONA_DB_LOCK_TIMEOUT", "7s")
	t.Setenv("PERSONA_DB_LOCK_TIMEOUT_FG", "9s")

	// WithStatementTimeout alone must keep global and role-specific idle/lock env overrides.
	stmtOnly := newOpenConfig([]OpenOption{WithStatementTimeout(400 * time.Millisecond)})
	fg := resolvePoolSessionTimeouts(PoolForeground, stmtOnly)
	if fg.Statement != 400*time.Millisecond || fg.IdleInTx != 13*time.Second || fg.LockTimeout != 9*time.Second {
		t.Fatalf("WithStatementTimeout foreground = %+v, want {400ms 13s 9s}", fg)
	}
	bg := resolvePoolSessionTimeouts(PoolBackground, stmtOnly)
	if bg.Statement != 400*time.Millisecond || bg.IdleInTx != 11*time.Second || bg.LockTimeout != 7*time.Second {
		t.Fatalf("WithStatementTimeout background = %+v, want {400ms 11s 7s}", bg)
	}
	params := map[string]string{"statement_timeout": "7500", "idle_in_transaction_session_timeout": "17000"}
	applySessionTimeouts(params, PoolForeground, stmtOnly)
	if params["statement_timeout"] != "400" || params["idle_in_transaction_session_timeout"] != "17000" || params["lock_timeout"] != "9000" {
		t.Fatalf("WithStatementTimeout applySessionTimeouts = %+v, want statement=400 idle=17000 lock=9000", params)
	}

	stmtZero := newOpenConfig([]OpenOption{WithStatementTimeout(0)})
	params = map[string]string{"statement_timeout": "7500"}
	applySessionTimeouts(params, PoolForeground, stmtZero)
	if _, exists := params["statement_timeout"]; exists || params["idle_in_transaction_session_timeout"] != "13000" || params["lock_timeout"] != "9000" {
		t.Fatalf("WithStatementTimeout(0) applySessionTimeouts = %+v, want no statement_timeout, idle=13000, lock=9000", params)
	}

	// WithSessionTimeouts alone must keep global and role-specific statement env overrides (including "off").
	txOnly := newOpenConfig([]OpenOption{WithSessionTimeouts(3*time.Second, 4*time.Second)})
	fg = resolvePoolSessionTimeouts(PoolForeground, txOnly)
	if fg.Statement != 50*time.Millisecond || fg.IdleInTx != 3*time.Second || fg.LockTimeout != 4*time.Second {
		t.Fatalf("WithSessionTimeouts foreground = %+v, want {50ms 3s 4s}", fg)
	}
	bg = resolvePoolSessionTimeouts(PoolBackground, txOnly)
	if bg.Statement != 25*time.Millisecond || bg.IdleInTx != 3*time.Second || bg.LockTimeout != 4*time.Second {
		t.Fatalf("WithSessionTimeouts background = %+v, want {25ms 3s 4s}", bg)
	}
	ctl := resolvePoolSessionTimeouts(PoolControl, txOnly)
	if ctl.Statement != 0 || ctl.IdleInTx != 3*time.Second || ctl.LockTimeout != 4*time.Second {
		t.Fatalf("WithSessionTimeouts control = %+v, want {0s 3s 4s}", ctl)
	}
	params = map[string]string{}
	applySessionTimeouts(params, PoolForeground, txOnly)
	if params["statement_timeout"] != "50" || params["idle_in_transaction_session_timeout"] != "3000" || params["lock_timeout"] != "4000" {
		t.Fatalf("WithSessionTimeouts applySessionTimeouts(fg) = %+v, want statement=50 idle=3000 lock=4000", params)
	}
	params = map[string]string{"statement_timeout": "7500", "lock_timeout": "999"}
	applySessionTimeouts(params, PoolForeground, txOnly)
	if params["statement_timeout"] != "7500" || params["idle_in_transaction_session_timeout"] != "3000" || params["lock_timeout"] != "4000" {
		t.Fatalf("WithSessionTimeouts url preservation = %+v, want statement=7500 idle=3000 lock=4000", params)
	}
	params = map[string]string{}
	applySessionTimeouts(params, PoolControl, txOnly)
	if _, exists := params["statement_timeout"]; exists || params["idle_in_transaction_session_timeout"] != "3000" || params["lock_timeout"] != "4000" {
		t.Fatalf("WithSessionTimeouts applySessionTimeouts(ctl) = %+v, want no statement_timeout, idle=3000, lock=4000", params)
	}
}

// TestPoolSessionTimeoutsTerminateLeakedTxAndRecover proves that a deliberately leaked open
// transaction is terminated by PostgreSQL with SQLSTATE 25P03 (idle_in_transaction_session_timeout)
// and that a MaxConns=1 pool recovers automatically for subsequent healthy queries (#18578).
func TestPoolSessionTimeoutsTerminateLeakedTxAndRecover(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	_ = open(t)
	ctx := t.Context()

	d, err := Open(ctx, url, ManagerSet,
		WithPoolRole(PoolForeground),
		WithMaxConns(1),
		WithSessionTimeouts(250*time.Millisecond, 500*time.Millisecond),
		WithDefaultAcquireWait(3*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Intentionally open a transaction and hold it idle past idle_in_transaction_session_timeout.
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil || one != 1 {
		_ = tx.Rollback(ctx)
		t.Fatalf("initial SELECT 1 in tx: one=%d err=%v", one, err)
	}
	time.Sleep(550 * time.Millisecond) // sleep-ok: wait past PG 250ms idle_in_transaction_session_timeout

	err = tx.QueryRow(ctx, `SELECT 1`).Scan(&one)
	_ = tx.Rollback(ctx)
	if err == nil {
		t.Fatal("expected leaked transaction to be terminated by idle_in_transaction_session_timeout")
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if pgErr.Code != "25P03" {
			t.Fatalf("got PG SQLSTATE %q (%v), want 25P03 (idle_in_transaction_session_timeout)", pgErr.Code, err)
		}
	}
	// Note: PG 18 sends FATAL 25P03 and closes the backend; pgx surfaces either PgError(25P03) or
	// connection closed depending on write/read timing, both of which terminate the leaked tx.

	// The MaxConns=1 pool must automatically replace the dead connection and serve healthy queries.
	var recovered int
	if err := d.QueryRow(ctx, `SELECT 42`).Scan(&recovered); err != nil || recovered != 42 {
		t.Fatalf("pool did not recover after 25P03 termination: got=%d err=%v", recovered, err)
	}
}

// TestForegroundDefaultLockTimeoutBelowFiveSeconds ensures the foreground pool's
// Postgres lock_timeout stays strictly below extmgr's 5s Go RPC deadline so lock
// contention returns SQLSTATE 55P03 cleanly rather than triggering client asyncClose.
func TestForegroundDefaultLockTimeoutBelowFiveSeconds(t *testing.T) {
	fg := defaultPoolSessionTimeouts(PoolForeground)
	if fg.LockTimeout <= 0 || fg.LockTimeout >= 5*time.Second {
		t.Fatalf("PoolForeground default LockTimeout = %s, want (0, 5s)", fg.LockTimeout)
	}
	if fg.LockTimeout != 3*time.Second {
		t.Fatalf("PoolForeground default LockTimeout = %s, want 3s", fg.LockTimeout)
	}
}
