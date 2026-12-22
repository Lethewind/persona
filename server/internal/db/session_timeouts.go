package db

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// EnvSessionTimeouts disables all per-pool Postgres session timeouts when set to "0", "false", or "off" (#18578).
const EnvSessionTimeouts = "PERSONA_DB_SESSION_TIMEOUTS"

// PoolSessionTimeouts configures Postgres session-level statement_timeout,
// idle_in_transaction_session_timeout and lock_timeout.
type PoolSessionTimeouts struct {
	Statement   time.Duration
	IdleInTx    time.Duration
	LockTimeout time.Duration
}

// defaultPoolSessionTimeouts returns conservative per-role PG timeouts that cancel runaway
// statements, terminate leaked transactions, and bound lock waits without false-killing normal traffic (#18578).
func defaultPoolSessionTimeouts(role PoolRole) PoolSessionTimeouts {
	switch role {
	case PoolForeground:
		return PoolSessionTimeouts{Statement: 30 * time.Second, IdleInTx: 30 * time.Second, LockTimeout: 3 * time.Second}
	case PoolBackground:
		return PoolSessionTimeouts{Statement: 5 * time.Minute, IdleInTx: 60 * time.Second, LockTimeout: 30 * time.Second}
	case PoolControl, PoolLease:
		return PoolSessionTimeouts{Statement: 10 * time.Second, IdleInTx: 10 * time.Second, LockTimeout: 5 * time.Second}
	default:
		// PoolPrimary (hub or single-pool callers).
		return PoolSessionTimeouts{Statement: 2 * time.Minute, IdleInTx: 60 * time.Second, LockTimeout: 30 * time.Second}
	}
}

func sessionTimeoutsEnvDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvSessionTimeouts))) {
	case "0", "false", "off", "no":
		return true
	default:
		return false
	}
}

func parsePGTimeoutEnv(key string) (time.Duration, bool) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return 0, false
	}
	if strings.EqualFold(raw, "off") || raw == "0" {
		return 0, true
	}
	if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms >= 0 {
		return time.Duration(ms) * time.Millisecond, true
	}
	if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
		return d, true
	}
	return 0, false
}

func resolvePoolSessionTimeouts(role PoolRole, cfg *openConfig) PoolSessionTimeouts {
	if cfg != nil && cfg.sessionTimeoutsOff {
		return PoolSessionTimeouts{}
	}
	if sessionTimeoutsEnvDisabled() {
		return PoolSessionTimeouts{}
	}
	out := defaultPoolSessionTimeouts(role)
	if d, ok := parsePGTimeoutEnv("PERSONA_DB_STATEMENT_TIMEOUT"); ok {
		out.Statement = d
	}
	if d, ok := parsePGTimeoutEnv("PERSONA_DB_IDLE_IN_TX_TIMEOUT"); ok {
		out.IdleInTx = d
	}
	if d, ok := parsePGTimeoutEnv("PERSONA_DB_LOCK_TIMEOUT"); ok {
		out.LockTimeout = d
	}
	if role.name != "" {
		suffix := "_" + strings.ToUpper(role.name)
		if d, ok := parsePGTimeoutEnv("PERSONA_DB_STATEMENT_TIMEOUT" + suffix); ok {
			out.Statement = d
		}
		if d, ok := parsePGTimeoutEnv("PERSONA_DB_IDLE_IN_TX_TIMEOUT" + suffix); ok {
			out.IdleInTx = d
		}
		if d, ok := parsePGTimeoutEnv("PERSONA_DB_LOCK_TIMEOUT" + suffix); ok {
			out.LockTimeout = d
		}
	}
	if cfg != nil {
		if cfg.sessionTimeoutsSet {
			out.IdleInTx = cfg.sessionTimeouts.IdleInTx
			out.LockTimeout = cfg.sessionTimeouts.LockTimeout
		}
		if cfg.statementTimeoutSet {
			out.Statement = cfg.sessionTimeouts.Statement
		}
	}
	return out
}

func applySessionTimeouts(params map[string]string, role PoolRole, cfg *openConfig) {
	if params == nil {
		return
	}
	t := resolvePoolSessionTimeouts(role, cfg)
	allOff := cfg != nil && cfg.sessionTimeoutsOff
	statementExplicit := allOff || cfg != nil && cfg.statementTimeoutSet
	transactionExplicit := allOff || cfg != nil && cfg.sessionTimeoutsSet
	if t.Statement > 0 {
		if _, exists := params["statement_timeout"]; !exists || statementExplicit {
			params["statement_timeout"] = fmt.Sprintf("%d", max(int64(1), t.Statement.Milliseconds()))
		}
	} else if statementExplicit {
		delete(params, "statement_timeout")
	}
	if t.IdleInTx > 0 {
		if _, exists := params["idle_in_transaction_session_timeout"]; !exists || transactionExplicit {
			params["idle_in_transaction_session_timeout"] = fmt.Sprintf("%d", max(int64(1), t.IdleInTx.Milliseconds()))
		}
	} else if transactionExplicit {
		delete(params, "idle_in_transaction_session_timeout")
	}
	if t.LockTimeout > 0 {
		if _, exists := params["lock_timeout"]; !exists || transactionExplicit {
			params["lock_timeout"] = fmt.Sprintf("%d", max(int64(1), t.LockTimeout.Milliseconds()))
		}
	} else if transactionExplicit {
		delete(params, "lock_timeout")
	}
}

// WithSessionTimeouts overrides Postgres idle_in_transaction_session_timeout and lock_timeout for
// all pools opened by this DB (0 disables the respective timeout). It leaves statement_timeout
// overrides and its role defaults unchanged.
func WithSessionTimeouts(idleInTx, lockTimeout time.Duration) OpenOption {
	return func(c *openConfig) {
		c.sessionTimeoutsSet = true
		c.sessionTimeoutsOff = false
		c.sessionTimeouts.IdleInTx = idleInTx
		c.sessionTimeouts.LockTimeout = lockTimeout
	}
}

// WithStatementTimeout overrides Postgres statement_timeout for all pools opened by this DB
// (0 disables it). It leaves the other timeout overrides and their role defaults unchanged.
func WithStatementTimeout(statement time.Duration) OpenOption {
	return func(c *openConfig) {
		c.statementTimeoutSet = true
		c.sessionTimeoutsOff = false
		c.sessionTimeouts.Statement = statement
	}
}

// WithSessionTimeoutsOff disables per-pool Postgres session timeouts on this DB.
func WithSessionTimeoutsOff() OpenOption {
	return func(c *openConfig) {
		c.sessionTimeoutsOff = true
	}
}
