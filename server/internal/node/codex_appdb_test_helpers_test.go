package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
)

// seedCodexAppRows publishes synthetic App rows through the same Finish path a
// SQLite read uses. Advancing the lookup timestamp first keeps the fixture
// inside the refresh TTL, as the old direct struct insertion did.
func seedCodexAppRows(home string, rows map[string]appdb.Thread, archived map[string]bool, extra *codexdesktop.QuestionArchives) {
	appdb.StateRows.Begin(home, time.Now().Add(time.Hour), true, false)
	appdb.StateRows.Finish(home, "test-fixture", realPath(home), archived, rows, extra)
}

func seedCodexPagedRows(home string, rows map[string]appdb.Thread) {
	appdb.PagedRows.Begin(home, codexPagedNow().Add(time.Hour), true, true)
	appdb.PagedRows.Finish(home, "test-fixture", realPath(home), nil, rows, struct{}{})
}
