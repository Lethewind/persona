package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A Codex App chat whose rollout is gone (codex_appdb.go) keeps its history in <CODEX_HOME>/thread_history_<n>.sqlite:
// thread_turns, and thread_items holding the app-server's ThreadItems (v2: userMessage, agentMessage, commandExecution…).
// Its transcript is that history written back as rollout lines — session_meta, then per finished turn task_started, an
// item_completed per item, and task_complete (with its error when it failed) or turn_aborted — so the transcript reader,
// the clients and every check on a rollout read it as any other (#3305). The file is
// <state dir>/codex-app-history/<home hash>-<thread>.jsonl. It grows as a rollout does: the turns finished since it was
// last written are appended (the last turn while it still runs is left for later; one that never finished but has turns
// after it is written as interrupted), so a reader goes on where it was. <file>.mark records what was written; a file
// unlike its mark, or whose last turn is no longer in the database as it was, is written again from the start (and
// removed when no turn is left finished). It is brought up to date when the transcript is read (file) and, while the chat
// is watched, about once a second (pumpWatch), never by the list; one writer at a time, across processes too
// (<file>.lock: the others wait for its write). The database is read while the App has it closed too (codexDBTarget).
// Without sqlite3 or the history database there is none, as before.

// codexAppHistoryVersion changes when already-written JSONL no longer matches what the converter produces. A mark
// without it is a legacy cache and is rebuilt once, even when the App database has not changed.
const codexAppHistoryVersion = 5

// codexAppHistoryWait bounds one read of the history database; a long chat's turns stream in well under it.
const codexAppHistoryWait = 30 * time.Second

// codexAppHistoryLockWait bounds the wait for another writer of a chat's transcript (a variable: tests shorten it).
var codexAppHistoryLockWait = codexAppHistoryWait

// After a failed write the chat is not tried again for codexAppHistoryRetry while nothing changed, and for
// codexAppHistoryRetrySoon when only the history database did (the App writes it all the time it works; a database this
// code cannot read must not cost a query a second). A change of the chat (updated_at_ms) is tried at once.
const codexAppHistoryRetry = 5 * time.Minute

var codexAppHistoryRetrySoon = 10 * time.Second // a variable: tests shorten it

var codexAppHistoryFailed = struct {
	sync.Mutex
	byPath map[string]codexHistoryFailure
}{byPath: map[string]codexHistoryFailure{}}

type codexHistoryFailure struct {
	updated int64  // the chat's updated_at_ms it failed at
	history string // and the history database's files
	at      time.Time
}

// codexHistoryMark is what <file>.mark says; the canonical type and IO live in
// agentexec/codex/codexhistory.
type codexHistoryMark = codexhistory.Mark

// codexHistoryDBPath is the newest history database in home (thread_history_1.sqlite in 2026-11).
func codexHistoryDBPath(home string) string {
	return codexNumberedDB(home, "thread_history_")
}

// codexNumberedDBGlob is what codexNumberedDB globs with, indirected so a test can count the history/log Globs.
var codexNumberedDBGlob = filepath.Glob

func codexNumberedDB(home, prefix string) string {
	return codexdesktop.LatestDatabase(home, prefix, codexNumberedDBGlob)
}

func codexHomeTag(home string) string { return codexhome.CodexHomeTag(home) }

// codexAppHistoryEnabled reports whether the node can store App history in its state directory.
func (n *Node) codexAppHistoryEnabled() bool {
	return n.dir != "" && n.sessionScope == nil
}

// codexAppHistoryDir is where the transcripts of App chats with no rollout are written ("" without a state directory, or
// in a scoped node, which reads transcripts only from its own directories).
func (n *Node) codexAppHistoryDir() string {
	if !n.codexAppHistoryEnabled() {
		return ""
	}
	return filepath.Join(n.dir, "codex-app-history")
}

// codexAppHistoryWritable reports whether src can have an App history file on this node.
func (n *Node) codexAppHistoryWritable(src codexSource) bool {
	return n.codexAppHistoryEnabled() && validID(src.thread)
}

// codexAppHistoryFile is where the transcript of src, an App chat with no rollout, is written ("" when none can be).
func (n *Node) codexAppHistoryFile(src codexSource) string {
	if !n.codexAppHistoryWritable(src) {
		return ""
	}
	return filepath.Join(n.codexAppHistoryDir(), codexHomeTag(src.home)+"-"+src.thread+".jsonl")
}

// withoutGoneRollout clears a source's rollout when the file is gone: the registry keeps a path once known (the App
// deletes a rollout after moving its history into the database), as listedCodexSource does for the list.
func withoutGoneRollout(src codexSource, pass *codexListPass) codexSource {
	if src.path != "" {
		if resolved, err := resolveCodexRolloutPath(src.path, pass); err == nil {
			src.path = resolved
		} else if errors.Is(err, os.ErrNotExist) {
			src.path = ""
		}
	}
	return src
}

// codexAppHistoryPath returns the existing projection for a rolloutless App chat or a paginated continuation.
// Ordinary chats keep their rollout as the transcript. The list's shared existence check avoids extra work (#5970).
func (n *Node) codexAppHistoryPath(src codexSource, pass *codexListPass) string {
	if !n.codexAppHistoryWritable(src) {
		return ""
	}
	rolloutless := func() bool { // an App chat whose rollout is gone, as the App still lists it
		src := withoutGoneRollout(src, pass)
		if src.path != "" {
			return false
		}
		_, ok := codexAppThreadOfIn(src, pass)
		return ok
	}
	t, paginated := pass.paginatedThreadOf(src)
	if !paginated && !rolloutless() {
		return ""
	}
	p := n.codexAppHistoryFile(src)
	if _, err := pass.pathPresence(p); err != nil {
		return ""
	}
	if paginated && !codexContinuationPath(t.RolloutPath) && !rolloutless() {
		if mark, _ := readCodexHistoryMark(p); !codexContinuationPath(mark.Lineage) {
			return ""
		}
	}
	return p
}

// codexAppHistoryChat: session id is an App chat with no rollout, whose transcript comes from the App's database.
func (n *Node) codexAppHistoryChat(id string) (codexSource, codexAppThread, bool) {
	if t, ok := n.traexThread(id); ok {
		return codexSource{home: n.traexHome(), thread: id}, t, true
	}
	src, ok := n.codexSource(id)
	if !ok || n.codexBlocked(id) || n.ownedAssistantSource(id) { // as findTranscriptPath: no transcript of these here
		return codexSource{}, codexAppThread{}, false
	}
	if t, paginated := codexPaginatedThreadOf(src); paginated {
		if _, thread, err := n.codexOwner(id); err == nil && thread.path != "" {
			t.RolloutPath = thread.path
		}
		if codexContinuationPath(t.RolloutPath) {
			return src, t, true
		}
	}
	src = withoutGoneRollout(src, nil)
	if src.path != "" || rolloutPath(src.home, src.thread) != "" {
		return codexSource{}, codexAppThread{}, false // a rollout is there: it is the transcript
	}
	t, ok := codexAppThreadOf(src)
	return src, t, ok
}

// refreshCodexAppHistory updates the App's transcript after database changes. Only one writer may update the file at
// a time across processes. Use refreshCodexAppHistoryCtx to bound the read by a caller's own context.
func (n *Node) refreshCodexAppHistory(id string) error {
	return n.refreshCodexAppHistoryCtx(context.Background(), id)
}

// lockCodexAppHistory takes the lock at path, waiting up to codexAppHistoryLockWait for another writer (of this process
// or another) to finish; any other error (the file cannot be made, the file system has no locks) is returned at once.
func lockCodexAppHistory(path string) (func(), error) {
	deadline := time.Now().Add(codexAppHistoryLockWait)
	for {
		release, err := link.LockFile(path, false)
		if err == nil || !errors.Is(err, link.ErrLocked) || time.Now().After(deadline) {
			return release, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// readCodexHistoryMark is p's mark and p's size now (-1 when there is no file).
func readCodexHistoryMark(p string) (codexHistoryMark, int64) {
	return codexhistory.ReadMark(p)
}

func writeCodexHistoryMark(p string, m codexHistoryMark) error {
	return codexhistory.WriteMark(p, m)
}

func pruneCodexAppHistory(dir, tag string, live map[string]codexAppThread) {
	codexdesktop.PruneHistory(dir, tag, func(thread string) bool {
		_, ok := live[thread]
		return live == nil || ok
	})
}

// errCodexHistoryChanged: a turn the file has is not in the database as it was (the App rolled the chat back).
var errCodexHistoryChanged = codexhistory.ErrChanged

type codexHistoryWrite struct {
	turn           int64  // the last turn written (rollout_ordinal); the mark's when none was
	turnID, status string // its turn_id, and its status in the database ("inProgress" for one written as interrupted)
}

// writeCodexAppHistory writes thread t's turns to path. The byte-exact streaming
// writer and typed JSON envelope live in agentexec/codex/codexhistory; this is
// the node adapter that resolves sqlite/zstd/project-item dependencies.
func writeCodexAppHistory(ctx context.Context, db string, t codexAppThread, path string, mark codexHistoryMark, grow bool) (codexHistoryWrite, error) {
	res, err := codexhistory.Write(ctx, db, codexhistory.Thread{
		ID: t.ID, Paginated: t.Paginated, RolloutPath: t.RolloutPath,
		Cwd: t.Cwd, Source: t.Source, UpdatedAtMs: t.UpdatedAtMs, IncludeRunning: t.includeRunning,
	}, path, mark, grow, codexhistory.WriteDeps{
		ResolveProgram: codexSQLiteProgram,
		OpenRollout:    codexRolloutReader,
		ProjectItem: func(kind string, raw []byte, recorded bool) any {
			return transcript.ProjectCodexAppItem(kind, raw, recorded)
		},
	})
	return codexHistoryWrite{turn: res.Turn, turnID: res.TurnID, status: res.Status}, err
}

func (n *Node) pollCodexHistoryReply(w *watch, historyReady bool) {
	if w.ctx.Err() != nil || n.codexHistoryHasLiveSource(w.id) {
		w.historyReply = codexdesktop.HistoryReply{}
		return
	}
	src, thread, ok := n.codexAppHistoryChat(w.id)
	if !ok || thread.includeRunning || !n.codexAppHistoryWritable(src) {
		return
	}
	leaf := ""
	if running, _ := n.codexDesktopProcessRunning(src.home); running {
		leaf = codexHistoryPreviewThread(src, thread)
	}
	reply, changed := w.historyReply.Poll(w.ctx, codexHistoryDBPath(src.home), leaf, time.Now(), historyReady, querySQLite)
	if !changed {
		return
	}

	n.deltaMu.Lock()
	defer n.deltaMu.Unlock()
	// The app-server may have taken over while SQLite was reading. Give it the live-text channel.
	if w.ctx.Err() != nil || n.codexHistoryHasLiveSource(w.id) {
		w.historyReply = codexdesktop.HistoryReply{}
		return
	}
	n.notifyDelta(w.id, reply)
}

func (n *Node) codexHistoryHasLiveSource(id string) bool {
	_, thread, err := n.codexOwner(id)
	return thread.joined || err != nil && !errors.Is(err, errCodexNoOwner)
}
