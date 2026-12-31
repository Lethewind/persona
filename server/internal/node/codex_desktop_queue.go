package node

import (
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"os/exec"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

func withSendQueued(ctx context.Context) (context.Context, *bool) {
	return sessionexec.WithQueuedFlag(ctx)
}

func markSendQueued(ctx context.Context) { sessionexec.MarkQueued(ctx, false) }

var codexHistoryLastTurnsCache = codexdesktop.NewLastTurnCache()

func codexHistoryLastTurnsIn(home string, pass *listFS) map[string]string {
	var names []string
	var hasNames bool
	if pass != nil {
		if dir, err := pass.dirNames(home); err == nil {
			names, hasNames = dir, true
		}
	}
	return codexHistoryLastTurnsCache.ReadHome(home, names, hasNames, codexNumberedDBGlob, codexhistory.SQLiteStamp(), appdb.Refresh, querySQLite)
}

func codexHistoryTurnKey(src codexSource, pass *rolloutRound) string {
	if pass != nil {
		if app, ok := pass.appThreads(src.home)[src.thread]; ok {
			return codexdesktop.HistoryThreadKey(src.thread, app.RolloutPath)
		}
	} else if app, ok := codexAppThreadOfIn(src, nil); ok {
		return codexdesktop.HistoryThreadKey(src.thread, app.RolloutPath)
	}
	return src.thread
}

// codexDesktopQueuePausedIn reports whether src's latest turn ended as interrupted, which causes
// Codex's native queue dispatcher to pause automatic draining until a new turn starts in the App.
func (n *Node) codexDesktopQueuePausedIn(src codexSource, pass *codexRound) bool {
	if t, ok := pass.rolloutFacts().paginatedThreadOf(src); ok {
		if status := pass.historyLastTurns(src.home)[codexdesktop.HistoryThreadKey(src.thread, t.RolloutPath)]; status != "" {
			return status == "interrupted"
		}
	}
	if s := withoutGoneRollout(src, pass.rolloutFacts().files()); s.path != "" {
		_, interrupted, _ := n.codexDesktopTurnInfo(s.path)
		return interrupted
	}
	return pass.historyLastTurns(src.home)[codexHistoryTurnKey(src, pass.rolloutFacts())] == "interrupted"
}

func (n *Node) codexDesktopQueuePaused(ctx context.Context, src codexSource) bool {
	if t, ok := codexPaginatedThreadOf(src); ok {
		key := codexdesktop.HistoryThreadKey(src.thread, t.RolloutPath)
		if _, status, found := codexHistoryLastTurn(ctx, codexSource{home: src.home, thread: key}); found {
			return status == "interrupted"
		}
		if status := codexHistoryLastTurnsIn(src.home, nil)[key]; status != "" {
			return status == "interrupted"
		}
	}
	if s := withoutGoneRollout(src, nil); s.path != "" {
		_, interrupted, _ := n.codexDesktopTurnInfo(s.path)
		return interrupted
	}
	key := codexHistoryTurnKey(src, nil)
	if _, status, ok := codexHistoryLastTurn(ctx, codexSource{home: src.home, thread: key}); ok {
		return status == "interrupted"
	}
	return codexHistoryLastTurnsIn(src.home, nil)[key] == "interrupted"
}

// codexDesktopTurnState: whether the App runs a turn in src's thread now, and a mark that changes whenever the App
// writes to its turns (the rollout's size, or the history database's last turn). Not working when neither can be read.
func (n *Node) codexDesktopTurnState(ctx context.Context, src codexSource) (bool, string) {
	if s := withoutGoneRollout(src, nil); s.path != "" {
		status, _, size := n.codexDesktopTurnInfo(s.path)
		if status == proto.StatusUnknown {
			return false, ""
		}
		return status == proto.StatusWorking, fmt.Sprintf("rollout:%d", size)
	}
	id, status, ok := codexHistoryLastTurn(ctx, src)
	if !ok {
		return false, ""
	}
	return status == "inProgress", "history:" + id + ":" + status
}

// codexHistoryLastTurn reads the last turn of src's thread in the App's history database (chats whose rollout the App
// deleted, codex_apphistory.go): its id and status ("inProgress" while it runs).
var codexHistoryLastTurn = func(ctx context.Context, src codexSource) (id, status string, ok bool) {
	db := codexhistory.HistoryDBPath(src.home, codexNumberedDBGlob)
	sqlite, err := exec.LookPath("sqlite3")
	if db == "" || err != nil || !validID(src.thread) {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q := fmt.Sprintf("SELECT turn_id, status FROM thread_turns WHERE thread_id = '%s' ORDER BY rollout_ordinal DESC LIMIT 1", src.thread)
	out, err := exec.CommandContext(ctx, sqlite, "-readonly", "-bail", "-noheader", "-list", "-separator", "\x1f", "-cmd", ".timeout 2000", sqlitecli.Target(db), q).Output()
	if err != nil {
		return "", "", false
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "\x1f", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}
