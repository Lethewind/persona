package node

import (
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
)

// appdb.Refresh bounds how long an absent sqlite3 CLI suppresses the paginated read for one home. It stays at
// the database refresh interval: short enough that installing sqlite3 is noticed promptly, long enough that a list pass
// and its fresh history refreshes do not re-Glob the home and re-run PATH lookup for every session.
// codexPagedNow is indirected so the cache TTL and negative backoff can be advanced without sleeping in tests.
var codexPagedNow = time.Now

// Paginated native threads keep their authoritative turns in the history database even while a rollout remains.
// A revert starts another rollout segment. Reading that segment alone loses the retained prefix.

func cachedCodexPaginatedThreads(home string) map[string]appdb.Thread {
	return appdb.PagedRows.Snapshot(home)
}

func codexPaginatedThreads(home string) map[string]appdb.Thread {
	return codexPaginatedThreadsMode(home, false)
}

// codexPaginatedThreadsFresh re-reads state_*.sqlite immediately when its file stamp changed on disk,
// while still returning cached rows with no SQLite query when the database files are unchanged.
func codexPaginatedThreadsFresh(home string) map[string]appdb.Thread {
	return codexPaginatedThreadsMode(home, true)
}

func codexPaginatedThreadsMode(home string, fresh bool) map[string]appdb.Thread {
	before := appdb.PagedRows.Begin(home, codexPagedNow(), fresh, true)
	if before.Backoff() || before.Fresh() {
		return before.Rows()
	}

	if codexhistory.HistoryDBPath(home, codexNumberedDBGlob) == "" {
		return nil
	}
	db := codexAppDBPath(home)
	if db == "" {
		return nil
	}
	stamp := fileStamp(db) + fileStamp(db+"-wal")
	if rows, _, ok := appdb.PagedRows.ReuseIfStamp(home, stamp); ok { // files did not change: keep the cached rows without a SQLite read, even for a fresh caller
		return rows
	}
	rows, err := readCodexThreads(context.Background(), db, `archived = 0 AND history_mode = 'paginated'`)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			appdb.PagedRows.SetSQLiteMissing(home, codexPagedNow().Add(appdb.Refresh))
		}
		return before.Rows() // older schemas retain their existing rollout and App-history paths
	}
	for id, row := range rows {
		row.Paginated, row.IncludeRunning = true, true
		rows[id] = row
	}
	archived := readCodexArchivedIDs(context.Background(), db)
	appdb.PagedRows.FinishIfCurrent(home, before.Cursor(), stamp, realPath(home), archived, rows, struct{}{})
	return rows
}

func codexPaginatedThreadOf(src codexSource) (appdb.Thread, bool) {
	t, ok := codexPaginatedThreads(src.home)[src.thread]
	return t, ok
}

func invalidateCodexPaginated(home string) {
	appdb.PagedRows.Invalidate(home)
	rolloutCaches.Lock()
	c, ok := rolloutCaches.byHome[home]
	rolloutCaches.Unlock()
	if ok {
		c.lock("invalidateCodexPaginated")
		c.at = time.Time{}
		c.scanner.ExpireOlder()
		c.unlock()
	}
}
