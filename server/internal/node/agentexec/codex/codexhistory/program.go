package codexhistory

import (
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

var (
	sqliteLookPath     = exec.LookPath
	sqliteNow          = time.Now
	sqliteFallbackDirs = sqlitecli.FallbackDirs
	sqlitePrograms     sqlitecli.Resolver
)

// SQLiteProgram resolves the system sqlite3 and caches both found and
// not-found verdicts for sqlitecli.ProgramTTL. AppDB, history and queue readers
// share this one cache.
func SQLiteProgram() (string, error) {
	return sqlitePrograms.Resolve(sqliteFallbackDirs(), sqliteNow(), sqliteLookPath)
}

// SQLiteStamp names the sqlite3 the readers would run now. A reader that
// becomes usable or goes away changes it within sqlitecli.ProgramTTL.
func SQLiteStamp() string {
	path, err := SQLiteProgram()
	if err != nil {
		return "sqlite3:none;"
	}
	return "sqlite3:" + path + ";"
}

// NumberedDB returns the newest numbered database for a prefix, using glob
// as the filesystem seam. History uses thread_history_; App state uses state_.
func NumberedDB(home, prefix string, glob func(string) ([]string, error)) string {
	return codexdesktop.LatestDatabase(home, prefix, glob)
}

// HistoryDBPath is the newest App history database in home.
func HistoryDBPath(home string, glob func(string) ([]string, error)) string {
	return NumberedDB(home, "thread_history_", glob)
}
