package node

import (
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A Codex App chat whose rollout is gone (codex_appdb.go) keeps its history in <CODEX_HOME>/thread_history_<n>.sqlite:
// thread_turns, and thread_items holding the app-server's ThreadItems (v2: userMessage, agentMessage, commandExecution…).
// Its transcript is that history written back as rollout lines — session_meta, then per finished turn task_started, an
// item_completed per item, and task_complete (with its error when it failed) or turn_aborted — so the transcript reader,
// the clients and every check on a rollout read it as any other (#3305). The file is
// <state dir>/codex-app-history/<home hash>-<thread>.jsonl. It grows as a rollout does: new finished turns — and for
// paginated histories, completed items and eventual completion of a trailing inProgress turn — are appended in place
// (a turn that never finished but has turns after it is written as interrupted), so a reader goes on where it was.
// <file>.mark records what was written (including the open-turn prefix cursor); a file unlike its mark, or whose
// boundary or open-turn prefix changed in the database, is written again from the start (and removed when no turn is
// left finished for non-paginated chats). It is brought up to date when the transcript is read (file) and, while the chat
// is watched, about once a second (pumpWatch), never by the list; one writer at a time, across processes too
// (<file>.lock: the others wait for its write). The database is read while the App has it closed too (codexDBTarget).
// Without sqlite3 or the history database there is none, as before.

// codexAppHistoryWait bounds one read of the history database; a long chat's turns stream in well under it.
const codexAppHistoryWait = 30 * time.Second

// codexAppHistoryLockWait bounds the wait for another writer of a chat's transcript (a variable: tests shorten it).
var codexAppHistoryLockWait = codexAppHistoryWait

// codexAppHistoryRetrySoon shortens the retry after the history DB changed; tests adjust this root timing seam.
var codexAppHistoryRetrySoon = 10 * time.Second

// codexNumberedDBGlob is what history database selection globs with; tests count history/log Globs.
var codexNumberedDBGlob = filepath.Glob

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
	return filepath.Join(n.codexAppHistoryDir(), codexhome.CodexHomeTag(src.home)+"-"+src.thread+".jsonl")
}

// withoutGoneRollout clears a source's rollout when the file is gone: the registry keeps a path once known (the App
// deletes a rollout after moving its history into the database), as listedCodexSource does for the list.
func withoutGoneRollout(src codexSource, pass *listFS) codexSource {
	src.path = codexhistory.KeepExistingRollout(src.path, func(path string) (string, error) {
		return resolveCodexRolloutPath(path, pass)
	})
	return src
}

// codexAppHistoryPath returns the existing projection for a rolloutless App chat or a paginated continuation.
// Ordinary chats keep their rollout as the transcript. The list's shared existence check avoids extra work (#5970).
func (n *Node) codexAppHistoryPath(src codexSource, pass *rolloutRound) string {
	if !n.codexAppHistoryWritable(src) {
		return ""
	}
	rolloutless := func() bool { // an App chat whose rollout is gone, as the App still lists it
		src := withoutGoneRollout(src, pass.files())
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
	if _, err := pass.files().pathPresence(p); err != nil {
		return ""
	}
	if paginated && !codexdesktop.IsContinuationPath(t.RolloutPath) && !rolloutless() {
		if mark, _ := codexhistory.ReadMark(p); !codexdesktop.IsContinuationPath(mark.Lineage) {
			return ""
		}
	}
	return p
}

// codexAppHistoryChat: session id is an App chat with no rollout, whose transcript comes from the App's database.
func (n *Node) codexAppHistoryChat(id string) (codexSource, appdb.Thread, bool) {
	if t, ok := n.traexThread(id); ok {
		return codexSource{home: n.traexHome(), thread: id}, t, true
	}
	src, ok := n.codexSource(id)
	if !ok || n.codexBlocked(id) || n.ownedAssistantSource(id) { // as findTranscriptPath: no transcript of these here
		return codexSource{}, appdb.Thread{}, false
	}
	t, paginated := codexPaginatedThreadOf(src)
	if paginated {
		if _, thread, err := n.codexOwner(id); err == nil && thread.path != "" {
			t.RolloutPath = thread.path
		}
		if codexdesktop.IsContinuationPath(t.RolloutPath) {
			return src, t, true
		}
	}
	src = withoutGoneRollout(src, nil)
	if src.path != "" || rolloutPath(src.home, src.thread) != "" {
		return codexSource{}, appdb.Thread{}, false // a rollout is there: it is the transcript
	}
	app, ok := codexAppThreadOfIn(src, nil)
	if !ok {
		return codexSource{}, appdb.Thread{}, false
	}
	if paginated {
		return src, t, true
	}
	return src, app, true
}

// refreshCodexAppHistory updates the App's transcript after database changes. Only one writer may update the file at
// a time across processes. Use refreshCodexAppHistoryCtx to bound the read by a caller's own context.
func (n *Node) refreshCodexAppHistory(id string) error {
	return n.refreshCodexAppHistoryCtx(context.Background(), id)
}

func pruneCodexAppHistory(dir, tag string, live map[string]appdb.Thread) {
	codexdesktop.PruneHistory(dir, tag, func(thread string) bool {
		_, ok := live[thread]
		return live == nil || ok
	})
}

// writeCodexAppHistory adapts codexhistory.Write with the node's sqlite/zstd/projection deps.
func writeCodexAppHistory(ctx context.Context, db string, t appdb.Thread, path string, mark codexhistory.Mark, grow bool) (codexhistory.WriteResult, error) {
	return codexhistory.Write(ctx, db, codexhistory.Thread{
		ID: t.ID, Paginated: t.Paginated, RolloutPath: t.RolloutPath,
		Cwd: t.Cwd, Source: t.Source, UpdatedAtMs: t.UpdatedAtMs, IncludeRunning: t.IncludeRunning,
	}, path, mark, grow, codexhistory.WriteDeps{
		ResolveProgram: codexhistory.SQLiteProgram,
		OpenRollout:    codexRolloutReader,
		ProjectItem:    transcript.ProjectCodexAppItem,
	})
}

func (n *Node) pollCodexHistoryReply(w *watch, historyReady bool) {
	if w.ctx.Err() != nil || n.codexHistoryHasLiveSource(w.id) {
		w.historyReply = codexdesktop.HistoryReply{}
		return
	}
	src, thread, ok := n.codexAppHistoryChat(w.id)
	if !ok || thread.IncludeRunning || !n.codexAppHistoryWritable(src) {
		return
	}
	leaf := ""
	if running, _ := n.codexDesktopProcessRunning(src.home); running {
		leaf = codexHistoryPreviewThread(src, thread)
	}
	reply, changed := w.historyReply.Poll(w.ctx, codexhistory.HistoryDBPath(src.home, codexNumberedDBGlob), leaf, time.Now(), historyReady, querySQLite)
	if !changed {
		return
	}

	n.deltaOrder.Lock()
	defer n.deltaOrder.Unlock()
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
