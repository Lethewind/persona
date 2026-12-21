package node

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

// The hold queue's authoritative state lives in the engine package
// (codexdesktop.DesktopQueue). This file keeps the node-local message/thread
// types the white-box tests construct and routes every send/deliver decision
// through the Node's engine Driver.

const codexDesktopDeliveryUnknownKey = "apierr-apierr.computer_delivery_unknown_here"

type codexDesktopMessage struct {
	onceID   assistantwire.RelayOnceID
	text     string
	paths    []string // the pictures, saved on this computer
	clientID string   // stable clientUserMessageId carried across held/native-queue fallback
	lang     i18n.Lang
}

// codexDesktopThread is the engine thread handle; the node white-box tests
// reach its held messages through Held/SeedHeld.
type codexDesktopThread = codexdesktop.Thread

// codexDesktopThreads is the node facade over the process-wide engine queue.
type codexDesktopThreads struct{}

var codexDesktopQueue codexDesktopThreads

func (codexDesktopThreads) thread(src codexSource) *codexDesktopThread {
	return codexdesktop.DesktopQueue.ThreadFor(toCdxSource(src))
}

func withSendQueued(ctx context.Context) (context.Context, *bool) {
	return sessionexec.WithQueuedFlag(ctx)
}

func markSendQueued(ctx context.Context) { sessionexec.MarkQueued(ctx, false) }

// sendOrHoldCodexDesktop starts a turn with m in src's thread, enqueues it through the native thread queue when the
// legacy follower bus is absent, or holds m until the turn running on the legacy bus ends.
func (n *Node) sendOrHoldCodexDesktop(ctx context.Context, src codexSource, m codexDesktopMessage) error {
	return n.cdxDriver().SendOrHoldCodexDesktop(ctx, toCdxSource(src),
		codexdesktop.NewMessage(m.onceID, m.text, m.paths, m.clientID, m.lang))
}

// codexDesktopInput builds the wire turn inputs the white-box enqueue tests
// assert on. The engine path builds its own typed inputs from codexdesktop.Message.
func codexDesktopInput(msgs []codexDesktopMessage) []map[string]any {
	var texts []string
	var paths []string
	for _, m := range msgs {
		if m.text != "" {
			texts = append(texts, m.text)
		}
		paths = append(paths, m.paths...)
	}
	input := []map[string]any{}
	if len(texts) > 0 {
		input = append(input, map[string]any{"type": "text", "text": strings.Join(texts, "\n\n"), "text_elements": []any{}})
	}
	for _, p := range paths {
		input = append(input, map[string]any{"type": "localImage", "path": p})
	}
	return input
}

// deliverHeldCodexDesktop waits for the turn to end and records failures on the original sends.
func (n *Node) deliverHeldCodexDesktop(t *codexDesktopThread) error {
	return n.cdxDriver().DeliverHeldCodexDesktop(t)
}

var (
	codexHistoryLastTurnsCache = codexdesktop.NewLastTurnCache()
	codexHistoryLastTurnsQuery = querySQLite
)

func codexHistoryLastTurnsIn(home string, pass *codexListPass) map[string]string {
	var names []string
	var hasNames bool
	if pass != nil {
		if dir, err := pass.dirNames(home); err == nil {
			names, hasNames = dir, true
		}
	}
	return codexHistoryLastTurnsCache.ReadHome(home, names, hasNames, codexNumberedDBGlob, codexSQLiteStamp(), codexAppDBRefresh, codexHistoryLastTurnsQuery)
}

func codexHistoryTurnKey(src codexSource, pass *codexListPass) string {
	if pass != nil {
		if app, ok := pass.appThreads(src.home)[src.thread]; ok {
			return codexdesktop.HistoryThreadKey(src.thread, app.RolloutPath)
		}
	} else if app, ok := codexAppThreadOf(src); ok {
		return codexdesktop.HistoryThreadKey(src.thread, app.RolloutPath)
	}
	return src.thread
}

// codexDesktopQueuePausedIn reports whether src's latest turn ended as interrupted, which causes
// Codex's native queue dispatcher to pause automatic draining until a new turn starts in the App.
func (n *Node) codexDesktopQueuePausedIn(src codexSource, pass *codexListPass) bool {
	if t, ok := pass.paginatedThreadOf(src); ok {
		if status := pass.historyLastTurns(src.home)[codexdesktop.HistoryThreadKey(src.thread, t.RolloutPath)]; status != "" {
			return status == "interrupted"
		}
	}
	if s := withoutGoneRollout(src, pass); s.path != "" {
		_, interrupted := n.codexDesktopTurnInfo(s.path)
		return interrupted
	}
	return pass.historyLastTurns(src.home)[codexHistoryTurnKey(src, pass)] == "interrupted"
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
		_, interrupted := n.codexDesktopTurnInfo(s.path)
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
		status := n.codexDesktopTurn(s.path)
		if status == proto.StatusUnknown {
			return false, ""
		}
		size := int64(-1)
		if v, ok := codexTurnMarks.Load(s.path); ok {
			size = v.(codexTurnMark).size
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
	db := codexHistoryDBPath(src.home)
	sqlite, err := exec.LookPath("sqlite3")
	if db == "" || err != nil || !validID(src.thread) {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q := fmt.Sprintf("SELECT turn_id, status FROM thread_turns WHERE thread_id = '%s' ORDER BY rollout_ordinal DESC LIMIT 1", src.thread)
	out, err := exec.CommandContext(ctx, sqlite, "-readonly", "-bail", "-noheader", "-list", "-separator", "\x1f", "-cmd", ".timeout 2000", codexDBTarget(db), q).Output()
	if err != nil {
		return "", "", false
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "\x1f", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}
