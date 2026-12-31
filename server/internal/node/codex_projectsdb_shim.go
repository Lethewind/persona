package node

import (
	"context"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
)

// The Codex Desktop project/global-state persistence core lives in
// agentexec/codex/appdb (node-free). This file keeps the per-home refresh cache
// binding and the test-injectable sqlite3 resolver seam (#33387, W10-1a3).

// Projects move independently of thread assignments from the desktop state file into Codex's database. Both
// catalogs are needed during that migration, including projects with no chats. A mapped native row replaces its
// legacy row; native positions lead, followed by the still-unmigrated projects in their saved sidebar order.
func codexDesktopProjects(home string) (map[string]appdb.CodexAppProject, []string, error) {
	snapshot, err := codexDesktopProjectSnapshot(home)
	return snapshot.Projects(), snapshot.Order(), err
}

// codexProjectCatalog is the per-home refresh cache. Its state machine lives
// in appdb.Catalog; the node binds the source stamp, clock and sqlite
// resolver. Nothing writes to any source. A failed refresh preserves the
// entire last successful snapshot and its stamp.
var codexProjectCatalog = appdb.NewCatalog(appdb.Refresh, time.Now,
	func(ctx context.Context, home string) (appdb.Snapshot, error) {
		stateDB := filepath.Join(home, appdb.GlobalStateSQLiteName)
		stateJSON := filepath.Join(home, appdb.GlobalStateJSONName)
		db := codexAppDBPath(home)
		return appdb.ReadDesktopSnapshot(context.Background(), home, stateDB, stateJSON, db, codexhistory.SQLiteProgram)
	},
	func(home string) string {
		stateDB := filepath.Join(home, appdb.GlobalStateSQLiteName)
		stateJSON := filepath.Join(home, appdb.GlobalStateJSONName)
		db := codexAppDBPath(home)
		return fileStamp(stateDB) + fileStamp(stateDB+"-wal") + fileStamp(stateJSON) + db +
			fileStamp(db) + fileStamp(db+"-wal") + codexhistory.SQLiteStamp()
	},
)

// codexDesktopProjectSnapshot keeps the historical entry point; the cache and
// its source-stamp/revision rules are appdb.Catalog.
func codexDesktopProjectSnapshot(home string) (appdb.Snapshot, error) {
	return codexProjectCatalog.Get(context.Background(), home)
}
