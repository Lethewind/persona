package node

import (
	"context"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
)

// The Codex Desktop project/global-state persistence core lives in
// agentexec/codex/appdb (node-free). This file keeps the per-home refresh cache
// binding, the test-injectable sqlite3 resolver seam and the historical node
// identifiers as thin aliases/wrappers so the connection kernel and its
// integrated tests are unchanged (#33387, W10-1a3).

const (
	codexGlobalStateSQLiteName           = appdb.GlobalStateSQLiteName
	codexGlobalStateJSONName             = appdb.GlobalStateJSONName
	codexGlobalStateOwnerMigrationPrefix = appdb.GlobalStateOwnerMigrationPrefix
)

type (
	codexProjectSnapshot  = appdb.Snapshot
	codexGlobalState      = appdb.GlobalState
	codexProjectMigration = appdb.Migration
)

// newCodexAppProject builds a project record for the white-box fixtures that seed
// the global-state JSON/SQLite readers.
func newCodexAppProject(name string, roots []string) codexAppProject {
	return appdb.NewCodexAppProject(name, roots)
}

// newCodexProjectMigration builds a migration marker for the migration fixtures.
func newCodexProjectMigration(migrated, readMigrated bool, pending []string) codexProjectMigration {
	return appdb.NewMigration(migrated, readMigrated, pending)
}

// Projects move independently of thread assignments from the desktop state file into Codex's database. Both
// catalogs are needed during that migration, including projects with no chats. A mapped native row replaces its
// legacy row; native positions lead, followed by the still-unmigrated projects in their saved sidebar order.
func codexDesktopProjects(home string) (map[string]codexAppProject, []string, error) {
	snapshot, err := codexDesktopProjectSnapshot(home)
	return snapshot.Projects(), snapshot.Order(), err
}

func codexGlobalStateExists(home string) bool { return appdb.GlobalStateExists(home) }

func readCodexDesktopProjectSnapshot(home, stateDB, stateJSON, db string) (codexProjectSnapshot, error) {
	return appdb.ReadDesktopSnapshot(context.Background(), home, stateDB, stateJSON, db, codexSQLiteProgram)
}

func readCodexNativeProjects(ctx context.Context, db string) (map[string]codexAppProject, []string, bool, error) {
	return appdb.ReadNativeProjects(ctx, db, codexSQLiteProgram)
}

// codexProjectCatalog is the per-home refresh cache. Its state machine lives
// in appdb.Catalog; the node binds the source stamp, clock and sqlite
// resolver. Nothing writes to any source. A failed refresh preserves the
// entire last successful snapshot and its stamp.
var codexProjectCatalog = appdb.NewCatalog(codexAppDBRefresh, time.Now,
	func(ctx context.Context, home string) (appdb.Snapshot, error) {
		stateDB := filepath.Join(home, codexGlobalStateSQLiteName)
		stateJSON := filepath.Join(home, codexGlobalStateJSONName)
		db := codexAppDBPath(home)
		return readCodexDesktopProjectSnapshot(home, stateDB, stateJSON, db)
	},
	func(home string) string {
		stateDB := filepath.Join(home, codexGlobalStateSQLiteName)
		stateJSON := filepath.Join(home, codexGlobalStateJSONName)
		db := codexAppDBPath(home)
		return fileStamp(stateDB) + fileStamp(stateDB+"-wal") + fileStamp(stateJSON) + db +
			fileStamp(db) + fileStamp(db+"-wal") + codexSQLiteStamp()
	},
)

// codexDesktopProjectSnapshot keeps the historical entry point; the cache and
// its source-stamp/revision rules are appdb.Catalog.
func codexDesktopProjectSnapshot(home string) (codexProjectSnapshot, error) {
	return codexProjectCatalog.Get(context.Background(), home)
}
