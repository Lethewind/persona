package usageledger

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

// The SQL builders below are the node/opencodeusage pure query rules, copied
// here because the execution-domain guard forbids agentexec importing
// internal/node. They stay byte-identical so query text and backoff match.

const opencodeColumns = `SELECT rowid AS rowid, id, session_id, type, time_created,
	json_extract(data, '$.time.completed') AS completed, coalesce(json_extract(data, '$.status'), '') AS status,
	coalesce(json_extract(data, '$.model.id'), '') AS model,
	coalesce(json_extract(data, '$.tokens.input'), 0) AS input, coalesce(json_extract(data, '$.tokens.output'), 0) AS output,
	coalesce(json_extract(data, '$.tokens.reasoning'), 0) AS reasoning,
	coalesce(json_extract(data, '$.tokens.cache.read'), 0) AS cache_read,
	coalesce(json_extract(data, '$.tokens.cache.write'), 0) AS cache_write
	FROM session_message WHERE type IN ('assistant', 'compaction')`

const opencodeMaxRowIDSQL = `SELECT coalesce(max(rowid), 0) AS last FROM session_message`

func sessionIDValid(id string) bool {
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

func opencodeBackoff(fails int) time.Duration {
	if fails <= 0 {
		return 0
	}
	return min(30*time.Second<<min(fails-1, 6), 30*time.Minute)
}

func pollSQL(started bool, last int64, pending []int64, cutoffMS int64) string {
	if !started || last == 0 {
		return opencodeColumns + " AND time_created >= " + strconv.FormatInt(cutoffMS, 10) + " ORDER BY +rowid"
	}
	lastStr := strconv.FormatInt(last, 10)
	if len(pending) == 0 {
		return opencodeColumns + " AND rowid > " + lastStr + " ORDER BY rowid"
	}
	sorted := slices.Clone(pending)
	slices.Sort(sorted)
	ids := make([]string, len(sorted))
	for i, id := range sorted {
		ids[i] = strconv.FormatInt(id, 10)
	}
	return "SELECT * FROM (" + opencodeColumns + " AND rowid > " + lastStr +
		" UNION ALL " + opencodeColumns + " AND rowid IN (" + strings.Join(ids, ", ") + ")) ORDER BY rowid"
}

func betweenSQL(startMS, endMS int64) string {
	return opencodeColumns + " AND time_created >= " + strconv.FormatInt(startMS, 10) +
		" AND time_created < " + strconv.FormatInt(endMS, 10) + " ORDER BY +rowid"
}

func sessionDirsSQL(table string, ids []string) string {
	return `SELECT id, coalesce(directory, '') AS directory FROM ` + table + ` WHERE id IN ('` + strings.Join(ids, "', '") + `')`
}

// Query is an agent whose usage lives in a database. The node root supplies the
// SQLite/db path and SQL runner through QueryEnv; the leaf owns the polling
// state machine.
type Query interface {
	Agent() string
	Poll(ctx context.Context, env QueryEnv, cutoff time.Time) []tokenuse.Record
	Between(ctx context.Context, env QueryEnv, start, end time.Time) ([]tokenuse.Record, error)
	First(ctx context.Context, env QueryEnv) time.Time
	Dir(session string) string
}

// QueryEnv is the host side of a database query.
type QueryEnv interface {
	DBPath() string
	SQL(ctx context.Context, query string, into any) error
	FileStamp(path string) string
	Loggerf(format string, args ...any)
}

// OpencodeQuery reads opencode's SQLite steps.
type opencodeQuery struct {
	Stamp      string
	Last       int64
	Pending    map[int64]int64
	Started    bool
	Failed     string
	FailCount  int
	RetryAfter time.Time
	Dirs       map[string]string
}

// NewOpencodeQuery returns an empty query state.
func NewOpencodeQuery() *OpencodeQuery { return &OpencodeQuery{} }

// Dir returns the session's recorded directory.
func (o *OpencodeQuery) Dir(session string) string { return o.Dirs[session] }

// Agent names the agent.
func (*OpencodeQuery) Agent() string { return tokenuse.Opencode }

type opencodeRow struct {
	RowID int64 `json:"rowid"`
	tokenuse.OpencodeRow
}

// ReadDirs loads session directories for unseen sessions.
func (o *OpencodeQuery) ReadDirs(ctx context.Context, env QueryEnv, recs []tokenuse.Record) {
	if o.Dirs == nil {
		o.Dirs = map[string]string{}
	}
	var ids []string
	for _, r := range recs {
		if _, ok := o.Dirs[r.Session]; !ok && sessionIDValid(r.Session) && !slices.Contains(ids, r.Session) {
			ids = append(ids, r.Session)
		}
	}
	if len(ids) == 0 || env.DBPath() == "" {
		return
	}
	for _, id := range ids {
		o.Dirs[id] = ""
	}
	var rows []struct {
		ID        string `json:"id"`
		Directory string `json:"directory"`
	}
	if err := env.SQL(ctx, sessionDirsSQL("session", ids), &rows); err != nil {
		if env.SQL(ctx, sessionDirsSQL("session_v2", ids), &rows) != nil {
			return
		}
	}
	for _, r := range rows {
		o.Dirs[r.ID] = r.Directory
	}
}

func (o *OpencodeQuery) querySQL(ctx context.Context, env QueryEnv, sql string) ([]opencodeRow, bool) {
	db := env.DBPath()
	if db == "" {
		return nil, false
	}
	if _, err := os.Stat(db); err != nil {
		return nil, false
	}
	var rows []opencodeRow
	if err := env.SQL(ctx, sql, &rows); err != nil {
		if msg := err.Error(); msg != o.Failed && ctx.Err() == nil {
			o.Failed = msg
			env.Loggerf("usage: opencode's database not read: %v", err)
		}
		return nil, false
	}
	o.Failed = ""
	return rows, true
}

func (o *OpencodeQuery) seedMaxRowID(ctx context.Context, env QueryEnv, db string) int64 {
	var rows []struct {
		Last int64 `json:"last"`
	}
	if env.SQL(ctx, opencodeMaxRowIDSQL, &rows) == nil && len(rows) > 0 {
		return rows[0].Last
	}
	return 0
}

// Poll returns finished records since the last poll.
func (o *OpencodeQuery) Poll(ctx context.Context, env QueryEnv, cutoff time.Time) []tokenuse.Record {
	db := env.DBPath()
	if db == "" {
		return nil
	}
	stamp := env.FileStamp(db) + env.FileStamp(db+"-wal")
	if stamp == o.Stamp {
		return nil
	}
	now := time.Now()
	if !o.RetryAfter.IsZero() && now.Before(o.RetryAfter) {
		return nil
	}
	pending := make([]int64, 0, len(o.Pending))
	for id := range o.Pending {
		pending = append(pending, id)
	}
	rows, ok := o.querySQL(ctx, env, pollSQL(o.Started, o.Last, pending, cutoff.UnixMilli()))
	if !ok {
		if ctx.Err() == nil {
			o.FailCount++
			o.RetryAfter = now.Add(opencodeBackoff(o.FailCount))
		}
		return nil
	}
	o.FailCount, o.RetryAfter = 0, time.Time{}
	if !o.Started && len(rows) == 0 {
		o.Last = max(o.Last, o.seedMaxRowID(ctx, env, db))
	}
	o.Stamp, o.Started = stamp, true
	if o.Pending == nil {
		o.Pending = map[int64]int64{}
	}
	var out []tokenuse.Record
	for _, r := range rows {
		o.Last = max(o.Last, r.RowID)
		if !r.Finished() {
			o.Pending[r.RowID] = r.Created
			continue
		}
		delete(o.Pending, r.RowID)
		if rec, ok := r.Record(); ok {
			out = append(out, rec)
		}
	}
	for id, created := range o.Pending {
		if created < cutoff.UnixMilli() {
			delete(o.Pending, id)
		}
	}
	o.ReadDirs(ctx, env, out)
	return out
}

// Between returns records finished in [start,end).
func (o *OpencodeQuery) Between(ctx context.Context, env QueryEnv, start, end time.Time) ([]tokenuse.Record, error) {
	rows, _ := o.querySQL(ctx, env, betweenSQL(start.UnixMilli(), end.UnixMilli()))
	var out []tokenuse.Record
	for _, r := range rows {
		if rec, ok := r.Record(); ok {
			out = append(out, rec)
		}
	}
	o.ReadDirs(ctx, env, out)
	return out, ctx.Err()
}

// First returns the earliest request time.
func (o *OpencodeQuery) First(ctx context.Context, env QueryEnv) time.Time {
	db := env.DBPath()
	if db == "" {
		return time.Time{}
	}
	if _, err := os.Stat(db); err != nil {
		return time.Time{}
	}
	var rows []struct {
		First *int64 `json:"first"`
	}
	if env.SQL(ctx, `SELECT min(time_created) AS first FROM session_message WHERE type IN ('assistant', 'compaction')`, &rows) != nil ||
		len(rows) == 0 || rows[0].First == nil {
		return time.Time{}
	}
	return time.UnixMilli(*rows[0].First)
}
