// Package lockhealth decides whether Postgres lock waits are severe enough to degrade readiness.
// A single sample only reports a signal; the hub's hysteresis circuit requires it to persist before
// flipping /ready, so ordinary short-lived locks do not take the service out of rotation.
//
//persona:layer library
package lockhealth

import (
	"strings"
	"time"
)

const (
	// MinWaitAge keeps sub-second hotspot contention out of the readiness signal; the circuit
	// still requires the qualifying waits to persist across its unhealthy window.
	MinWaitAge = time.Second
	// HighWaterCount is a broad lock-wait queue even when the blocked statements do not name a
	// critical table and the connection pool itself still has free connections.
	HighWaterCount = 3
	// AgedWait is how long an otherwise unclassified waiter must be stuck before it matters.
	AgedWait = 15 * time.Second
)

const (
	ReasonCriticalTable = "critical_table_lock_wait"
	ReasonAged          = "aged_db_lock_wait"
	ReasonHighWater     = "db_lock_wait_high_water"
)

// Wait is one blocked backend as reported by the database.
type Wait struct {
	Age   time.Duration
	Query string
}

// Reason returns the saturation reason for a lock-wait sample, or "" when the sample is ordinary.
// waiting is the database's total count; waits may be empty when only the count is available.
func Reason(_ int, waits []Wait) string {
	if len(waits) == 0 {
		return "" // no age evidence: a count alone cannot prove sustained contention
	}
	agedCount := 0
	for _, wait := range waits {
		if wait.Age < MinWaitAge {
			continue
		}
		agedCount++
		if touchesCriticalTable(wait.Query) {
			return ReasonCriticalTable
		}
		if wait.Age >= AgedWait {
			return ReasonAged
		}
	}
	if agedCount >= HighWaterCount {
		return ReasonHighWater
	}
	return ""
}

// touchesCriticalTable recognizes the small set of tables whose writes block settings reads and
// conversation persistence. It looks only at table-introducing SQL keywords so a column named
// conversation_id on an unrelated table does not count as a conversation-table lock.
func touchesCriticalTable(query string) bool {
	fields := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		lower := r >= 'a' && r <= 'z'
		digit := r >= '0' && r <= '9'
		return !lower && !digit && r != '_'
	})
	for i := 0; i < len(fields); i++ {
		switch fields[i] {
		case "from", "into", "update", "join", "table":
			for j := i + 1; j < len(fields) && j <= i+3; j++ {
				switch fields[j] {
				case "only", "public":
					continue
				}
				if criticalTable(fields[j]) {
					return true
				}
				break
			}
		}
	}
	return false
}

func criticalTable(name string) bool {
	return name == "settings" || name == "conversation" || name == "conversations" ||
		strings.HasPrefix(name, "conversation_")
}
