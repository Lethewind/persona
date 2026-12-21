// Package opencodeusage builds index-safe SQLite queries and retry backoff for OpenCode token usage reads.
//
//persona:layer library
package opencodeusage

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Columns selects the rowid and tokenuse.OpencodeRow fields from OpenCode's session_message table.
const Columns = `SELECT rowid AS rowid, id, session_id, type, time_created,
	json_extract(data, '$.time.completed') AS completed, coalesce(json_extract(data, '$.status'), '') AS status,
	coalesce(json_extract(data, '$.model.id'), '') AS model,
	coalesce(json_extract(data, '$.tokens.input'), 0) AS input, coalesce(json_extract(data, '$.tokens.output'), 0) AS output,
	coalesce(json_extract(data, '$.tokens.reasoning'), 0) AS reasoning,
	coalesce(json_extract(data, '$.tokens.cache.read'), 0) AS cache_read,
	coalesce(json_extract(data, '$.tokens.cache.write'), 0) AS cache_write
	FROM session_message WHERE type IN ('assistant', 'compaction')`

// MaxRowIDSQL returns the highest rowid via an O(log N) primary-key right-edge lookup.
const MaxRowIDSQL = `SELECT coalesce(max(rowid), 0) AS last FROM session_message`

const meteredPredicate = `((type = 'assistant' AND json_extract(data, '$.time.completed') IS NOT NULL) OR ` +
	`(type = 'compaction' AND json_extract(data, '$.status') IN ('completed', 'failed'))) AND ` +
	`(max(coalesce(json_extract(data, '$.tokens.input'), 0), 0) + ` +
	`max(coalesce(json_extract(data, '$.tokens.output'), 0), 0) + ` +
	`max(coalesce(json_extract(data, '$.tokens.reasoning'), 0), 0) + ` +
	`max(coalesce(json_extract(data, '$.tokens.cache.read'), 0), 0) + ` +
	`max(coalesce(json_extract(data, '$.tokens.cache.write'), 0), 0)) > 0`

// SessionIDValid reports whether id is safe to interpolate into a SQL string literal.
func SessionIDValid(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// Backoff returns bounded exponential backoff after consecutive OpenCode query failures.
func Backoff(fails int) time.Duration {
	if fails <= 0 {
		return 0
	}
	return min(30*time.Second<<min(fails-1, 6), 30*time.Minute)
}

// PollSQL builds an index-safe live poll query.
// ORDER BY +rowid keeps SQLite on time_created_idx instead of scanning the table in rowid order,
// and UNION ALL splits rowid > last and pending IN (...) into two primary-key seeks.
func PollSQL(started bool, last int64, pending []int64, cutoffMS int64) string {
	if !started || last == 0 {
		return Columns + " AND time_created >= " + strconv.FormatInt(cutoffMS, 10) + " ORDER BY +rowid"
	}
	lastStr := strconv.FormatInt(last, 10)
	if len(pending) == 0 {
		return Columns + " AND rowid > " + lastStr + " ORDER BY rowid"
	}
	sorted := slices.Clone(pending)
	slices.Sort(sorted)
	ids := make([]string, len(sorted))
	for i, id := range sorted {
		ids[i] = strconv.FormatInt(id, 10)
	}
	return "SELECT * FROM (" + Columns + " AND rowid > " + lastStr +
		" UNION ALL " + Columns + " AND rowid IN (" + strings.Join(ids, ", ") + ")) ORDER BY rowid"
}

// BetweenSQL builds an index-safe backfill query over [startMS, endMS).
func BetweenSQL(startMS, endMS int64) string {
	return Columns + " AND time_created >= " + strconv.FormatInt(startMS, 10) +
		" AND time_created < " + strconv.FormatInt(endMS, 10) + " ORDER BY +rowid"
}

// SessionDirsSQL queries session directories from table ("session" or "session_v2").
func SessionDirsSQL(table string, ids []string) string {
	return `SELECT id, coalesce(directory, '') AS directory FROM ` + table + ` WHERE id IN ('` + strings.Join(ids, "', '") + `')`
}

const (
	// LocalBatchMaxSessions caps the number of sessions queried in one sqlite3 call.
	LocalBatchMaxSessions = 64
	// LocalBatchMaxSQLBytes caps LocalBatchSQL byte length well under Windows'
	// 32,767-UTF-16-unit CreateProcess command-line limit when passed via argv.
	LocalBatchMaxSQLBytes = 12 << 10
)

// LocalBatches splits ids into contiguous batches whose LocalBatchSQL fits within
// LocalBatchMaxSessions and LocalBatchMaxSQLBytes.
func LocalBatches(ids []string, startMS, endMS int64) [][]string {
	return LocalBatchesWithLimits(ids, startMS, endMS, LocalBatchMaxSessions, LocalBatchMaxSQLBytes)
}

// LocalBatchesWithLimits splits ids into contiguous batches respecting both session
// count and SQL byte length caps (always emitting at least one session per batch).
func LocalBatchesWithLimits(ids []string, startMS, endMS int64, maxSessions, maxSQLBytes int) [][]string {
	if len(ids) == 0 {
		return nil
	}
	if maxSessions <= 0 {
		maxSessions = LocalBatchMaxSessions
	}
	if maxSQLBytes <= 0 {
		maxSQLBytes = LocalBatchMaxSQLBytes
	}
	var out [][]string
	for start := 0; start < len(ids); {
		end := start + 1
		for end < len(ids) && end-start < maxSessions {
			if len(LocalBatchSQL(ids[start:end+1], startMS, endMS)) > maxSQLBytes {
				break
			}
			end++
		}
		out = append(out, ids[start:end])
		start = end
	}
	return out
}

// LocalBatchSQL selects in-window steps plus at most one metered predecessor before startMS per session.
func LocalBatchSQL(batch []string, startMS, endMS int64) string {
	parts := make([]string, 0, 1+len(batch))
	parts = append(parts, fmt.Sprintf(`SELECT * FROM (%s AND session_id IN ('%s') AND time_created >= %d AND time_created < %d)`,
		Columns, strings.Join(batch, "', '"), startMS, endMS))
	for _, id := range batch {
		parts = append(parts, fmt.Sprintf(`SELECT * FROM (%s AND session_id = '%s' AND time_created < %d AND %s ORDER BY time_created DESC, rowid DESC LIMIT 1)`,
			Columns, id, startMS, meteredPredicate))
	}
	return fmt.Sprintf(`SELECT steps.*, coalesce(session.directory, '') AS directory FROM (%s) AS steps
		JOIN session ON session.id = steps.session_id ORDER BY steps.time_created DESC, steps.rowid DESC`,
		strings.Join(parts, " UNION ALL "))
}
