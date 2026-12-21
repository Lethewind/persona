//go:build !node_shard || node_claude

package node

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOverflowHealClearsTheCaches(t *testing.T) {
	n := assistantNode(t)
	path := writePruneFile(t, overflowTurnLines("one", "first", overflowFixtureText, false))
	n.paths[pruneID] = path
	n.metas[path] = quickMeta{}
	pruned, hasClean := n.healClaudeContextOverflowTranscript(pruneID)
	if !pruned || hasClean {
		t.Fatalf("pruned=%v hasClean=%v", pruned, hasClean)
	}
	n.mu.Lock()
	_, hasPath := n.paths[pruneID]
	_, hasMeta := n.metas[path]
	n.mu.Unlock()
	if hasPath || hasMeta {
		t.Fatalf("the caches still hold the removed transcript: path=%v meta=%v", hasPath, hasMeta)
	}
	if got := n.transcriptPath(pruneID); got != "" {
		t.Fatalf("the removed transcript still resolves to %q", got)
	}
	if _, err := os.Stat(path + overflowBackupSuffix); err != nil {
		t.Fatalf("the backup must remain: %v", err)
	}
}

// A Claude session open elsewhere (a live sessions/<pid>.json naming the id) makes the heal skip entirely: no
// mutation and no backup.
func TestOverflowHealSkipsSessionOpenElsewhere(t *testing.T) {
	n, _, home := herdrNode(t)
	path := writePruneFile(t, append(cleanTurn("one"), overflowTurnLines("x", "req", overflowFixtureText, true)...))
	n.paths[pruneID] = path
	n.metas[path] = quickMeta{}
	writeClaudeSession(t, home, os.Getpid(), pruneID, "sdk-cli") // this test process is alive
	before := readPruneFile(t, path)

	pruned, hasClean := n.healClaudeContextOverflowTranscript(pruneID)
	if pruned || !hasClean {
		t.Fatalf("open elsewhere: pruned=%v hasClean=%v", pruned, hasClean)
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the transcript was mutated while open elsewhere")
	}
	if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a backup was made while the session was open elsewhere: %v", err)
	}
}

// The idle warm-process path in assistantCompact: a live, idle, zero-task Claude process on a poisoned transcript
// is stopped via takeAssistant+stopAndWait, its task inventory and ctxSent watermark cleared, and the cold-start
// branch runs even with only_running=true (the process was intentionally stopped to heal). The replacement process
// receives /compact and the transcript is pruned with a backup.
func TestAssistantCompactWarmOverflowHealsAndColdStarts(t *testing.T) {
	f := cliTest(t)
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "first", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	old := f.proc(id)
	if old == nil || old.cmd == nil || old.cmd.Process == nil {
		t.Fatal("no warm process for the first message")
	}

	path := filepath.Join(f.dir, id+".jsonl")
	lines := append(append([]string{}, cleanTurn("kept")...), overflowTurnLines("tail", "poisoned", overflowFixtureText, true)...)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := readPruneFile(t, path)
	f.n.mu.Lock()
	f.n.paths[id] = path
	f.n.metas[path] = quickMeta{}
	f.n.ctxSent = map[string]map[string]string{id: {"persona-context": "seen"}}
	f.n.mu.Unlock()
	if !f.n.state.update(id, func(st *sessionState) bool { st.Tasks = []string{"stale background task"}; return true }) {
		t.Fatal("the stale task inventory was not updated")
	}
	// The cold-start model decision must attest the origin so the healed cold branch is allowed to spawn.
	f.fh.mu.Lock()
	f.fh.model = map[string]any{"launcher": "claude", "origin_known": true}
	f.fh.mu.Unlock()

	// Regression: a real node-owned warm Claude writes <configDir>/sessions/<pid>.json with its own session id
	// and a live pid (the fake shell CLI never writes one, so the harness writes the same shape via
	// writeClaudeSession). The unfiltered guard therefore self-matches the node's own process; the warm heal's
	// ownership-aware exclusion must ignore the tracked group leader and still fire.
	warmPid := old.cmd.Process.Pid
	writeClaudeSession(t, f.n.home, warmPid, id, "sdk-cli")
	if _, _, ok := f.n.claudeOpenElsewhere(id); !ok {
		t.Fatal("the warm process's own sessions record was not visible to claudeOpenElsewhere")
	}
	if _, _, ok := f.n.claudeOpenElsewhereExcept(id, warmAssistantOwnedPids(old)...); ok {
		t.Fatal("claudeOpenElsewhereExcept counted the node-owned warm process as open elsewhere")
	}

	// onlyRunning=true (the hub's room-compaction flag): the healed warm process was running and is deliberately
	// stopped, so the call must not answer not_running.
	if err := f.n.assistantCompact(context.Background(), id, true); err != nil {
		t.Fatalf("assistantCompact after warm overflow heal: %v", err)
	}

	// The poisoned warm process was stopped and a replacement cold process registered.
	cliWait(t, "the poisoned warm process to exit", func() bool { return !old.alive() })
	if got := f.proc(id); got == nil || got == old {
		t.Fatal("the poisoned warm process was not replaced by a cold process")
	}
	// ctxSent and the stale task inventory were cleared.
	f.n.mu.Lock()
	_, ctxSent := f.n.ctxSent[id]
	f.n.mu.Unlock()
	if ctxSent {
		t.Fatal("ctxSent entry was not cleared for the healed conversation")
	}
	st, _ := f.n.state.get(id)
	if len(st.Tasks) != 0 {
		t.Fatalf("task inventory not remembered empty: %v", st.Tasks)
	}
	// The transcript was pruned to the clean turn and backed up.
	want := strings.Join(cleanTurn("kept"), "\n") + "\n"
	if got := readPruneFile(t, path); got != want {
		t.Fatalf("the warm heal did not prune to the clean turn:\n%s", got)
	}
	assertOverflowBackup(t, path, original)
	// The cold replacement was asked to compact (the fake CLI logs every stdin line).
	cliWait(t, "the cold process to receive /compact", func() bool {
		return strings.Contains(f.file("stdin.jsonl"), `"/compact"`)
	})
	f.idle(t, id)
}

// Guard intent: a live sessions record naming a pid the node does NOT own (a Claude in the desktop app or an
// undriven terminal holding the same session id) must still make the warm block skip the kill and preserve the
// ordinary in-place /compact path, even when the transcript has a trailing overflow.
func TestAssistantCompactWarmOverflowExternalClaudeElsewhereSkipsKill(t *testing.T) {
	f := cliTest(t)
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "first", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	old := f.proc(id)
	if old == nil || old.cmd == nil || old.cmd.Process == nil {
		t.Fatal("no warm process for the first message")
	}

	path := filepath.Join(f.dir, id+".jsonl")
	lines := append(append([]string{}, cleanTurn("kept")...), overflowTurnLines("tail", "poisoned", overflowFixtureText, true)...)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := readPruneFile(t, path)
	f.n.mu.Lock()
	f.n.paths[id] = path
	f.n.metas[path] = quickMeta{}
	f.n.mu.Unlock()

	// The test binary itself is a live pid the node does not own; write an external-client session record for it.
	externalPid := os.Getpid()
	writeClaudeSession(t, f.n.home, externalPid, id, "claude-desktop")
	if _, _, ok := f.n.claudeOpenElsewhereExcept(id, warmAssistantOwnedPids(old)...); !ok {
		t.Fatal("the external session record was not reported as open elsewhere after owned-pid exclusion")
	}

	if err := f.n.assistantCompact(context.Background(), id, true); err != nil {
		t.Fatalf("in-place compact with an external Claude open elsewhere: %v", err)
	}
	// The node-owned warm process is untouched and remains the registered process.
	if got := f.proc(id); got != old {
		t.Fatal("the warm process was stopped/replaced despite an external Claude holding the session")
	}
	if !old.alive() {
		t.Fatal("the owned warm process exited although the heal must skip the kill")
	}
	// The heal never ran: the transcript is unchanged and no backup exists.
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the transcript was pruned while an external Claude had the session open")
	}
	if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a backup was made despite the external open session: %v", err)
	}
	// The ordinary in-place /compact was written to the still-warm process (the fake CLI logs stdin lines).
	cliWait(t, "the warm process to receive the in-place /compact", func() bool {
		return strings.Contains(f.file("stdin.jsonl"), `"/compact"`)
	})
	f.idle(t, id)
}

// A warm Claude process still running a background task is never killed for the overflow heal: the ordinary
// in-place /compact is written to it and the transcript is left for the cold heal on a later restart.
func TestAssistantCompactWarmOverflowWithTasksKeepsProcess(t *testing.T) {
	n := assistantNode(t)
	const id = pruneID
	in := &stdinBuf{}
	p := &assistantProc{id: id, agent: "claude", stdin: in, tasks: []string{"tail -f deploy.log"}}
	n.processes.Register(id, "", p)
	path := writePruneFile(t, append(cleanTurn("one"), overflowTurnLines("x", "req", overflowFixtureText, false)...))
	n.paths[id] = path
	before := readPruneFile(t, path)

	if err := n.assistantCompact(context.Background(), id, true); err != nil {
		t.Fatalf("compact with background tasks: %v", err)
	}
	if got := n.processes.Session(id); got != p {
		t.Fatal("the process with background tasks was stopped/replaced")
	}
	p.mu.Lock()
	compacting := p.compacting
	p.mu.Unlock()
	if !compacting {
		t.Fatal("the idle process was not put into compaction")
	}
	if got := strings.TrimSpace(in.String()); !strings.Contains(got, "/compact") {
		t.Fatalf("/compact was not written in place: %s", got)
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the transcript was pruned while the task-bearing process stayed warm")
	}
	if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a backup was made despite the task protection")
	}
}

// Non-Claude warm agents keep the current in-place compaction behavior and never run the Claude transcript heal.
func TestAssistantCompactWarmOverflowNonClaudeUnaffected(t *testing.T) {
	n := assistantNode(t)
	const id = pruneID
	in := &stdinBuf{}
	// An absolute cwd lets checkLiveAssistantDir's Codex branch verify the directory (the bare proc has no
	// codex connection); the heal guard itself is what must skip this non-Claude agent.
	p := &assistantProc{id: id, agent: "codex", cwd: t.TempDir(), stdin: in}
	n.processes.Register(id, "", p)
	path := writePruneFile(t, append(cleanTurn("one"), overflowTurnLines("x", "req", overflowFixtureText, false)...))
	n.paths[id] = path
	before := readPruneFile(t, path)

	if err := n.assistantCompact(context.Background(), id, false); err != nil {
		t.Fatalf("codex compact: %v", err)
	}
	if got := n.processes.Session(id); got != p {
		t.Fatal("the codex process was replaced by the Claude overflow heal")
	}
	if !strings.Contains(in.String(), "/compact") {
		t.Fatalf("codex compaction input not written: %s", in.String())
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the Claude overflow prune touched a Codex conversation transcript")
	}
}

// First-turn overflow in the cold branch: pruned with no clean turns, the compaction is settled Done through the
// normal completion bookkeeping (including the automatic-compact record and context caches), and no process starts.
func TestAssistantCompactFirstTurnOverflowSettlesDone(t *testing.T) {
	n := assistantNode(t)
	fh := withFakeHub(t, n)
	fh.model = map[string]any{"launcher": "claude", "origin_known": true}
	const id = pruneID
	dir := t.TempDir()
	path := filepath.Join(dir, id+".jsonl")
	lines := overflowTurnLines("one", "first message", overflowFixtureText, true)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := readPruneFile(t, path)
	n.paths[id] = path
	n.metas[path] = quickMeta{}
	n.ctxSent = map[string]map[string]string{id: {"persona-context": "seen"}}
	n.state.put(id, sessionState{
		Launcher: "claude", Cwd: dir, OriginKnown: true, IsMain: true,
		AutomaticCompacts: []automaticCompact{{AfterSeq: 7, History: "old-history"}},
	})

	if err := n.assistantCompact(context.Background(), id, false, "auto"); err != nil {
		t.Fatalf("first-turn overflow shortcut returned an error: %v", err)
	}

	// No process was spawned.
	n.mu.Lock()
	hasProc := n.processes.Has(id)
	_, ctxSent := n.ctxSent[id]
	n.mu.Unlock()
	if hasProc {
		t.Fatal("a Claude process was started for a first-turn overflow with nothing to compact")
	}
	if ctxSent {
		t.Fatal("the context snapshot watermark was not cleared")
	}
	// The transcript is removed and the backup retained.
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the first-turn poisoned transcript was not removed: %v", err)
	}
	assertOverflowBackup(t, path, original)
	// Compaction recorded Done with a finish time, and the pending automatic-compact record was closed.
	st, _ := n.state.get(id)
	if st.Compaction == nil || st.Compaction.State != proto.CompactionDone || st.Compaction.FinishedAt == nil {
		t.Fatalf("compaction not settled Done: %+v", st.Compaction)
	}
	if len(st.AutomaticCompacts) != 0 {
		t.Fatalf("the automatic-compact record was not finished: %+v", st.AutomaticCompacts)
	}

	// Regression for the first-turn delivery gap: the conversation now has neither a process nor a JSONL, so the
	// ordinary row sources would omit it and Web's waitForAssistantCompaction would time out. The done snapshot
	// must be published as a session row and pushed to the hub with Compaction=Done.
	cliWait(t, "the sessions.changed push carrying Compaction=Done for the fileless conversation", func() bool {
		fh.mu.Lock()
		row, ok := fh.pushedSessions[id]
		fh.mu.Unlock()
		return ok && row.Compaction != nil && row.Compaction.State == proto.CompactionDone && row.Compaction.FinishedAt != nil
	})
	fh.mu.Lock()
	pushed := fh.pushedSessions[id]
	fh.mu.Unlock()
	if pushed.Agent != "claude" || pushed.Status != proto.StatusIdle {
		t.Fatalf("the done snapshot row identity is wrong: agent=%q status=%q", pushed.Agent, pushed.Status)
	}
	list := n.sessionList(context.Background(), false)
	foundSnapshotRow := false
	for i := range list {
		if list[i].SessionID == id {
			row := list[i]
			if row.Compaction == nil || row.Compaction.State != proto.CompactionDone {
				t.Fatalf("the session list snapshot row lacks Compaction=Done: %+v", row.Compaction)
			}
			foundSnapshotRow = true
		}
	}
	if !foundSnapshotRow {
		t.Fatal("the session list dropped the fileless healed conversation's done snapshot")
	}
}

// All four Claude Code local-command wrapper tags are recognized on a user string, including a leading BOM and
// surrounding whitespace; ordinary prose that merely mentions a tag is not a local command record.

// A failed /compact can write its <local-command-stderr> (and the stdout/caveat/command wrappers) as a non-meta
// type:"user" row. Such a row must not start a new prompt turn: the trailing overflow turn is still cut back to the
// last clean turn with the whole local-command tail.

// A successful compaction after the overflow writes a main-chain compact_boundary and/or an isCompactSummary row.
// That barrier clears the preceding overflow candidate: the transcript is left untouched (no truncation across the
// barrier, no backup), so a later compaction cannot remove the successful summary.

// After a successful compact barrier, a NEW overflow in a later prompt turn is still healed, but the cut stops at
// the new turn and preserves the barrier and summary (and the older history) byte-for-byte.

// Case A (#24951 final tuning): the first round overflowed, a later /compact succeeded and wrote the main-chain
// compact_boundary + isCompactSummary barrier, and Claude auto-continued from the summary but received a synthetic
// context-overflow reply BEFORE any new user prompt. The barrier is a hard boundary: the orphan overflow must be
// modeled as a tail turn starting strictly after the summary, so the prune removes only that orphan error line
// (and what follows it), never truncates before the summary and never deletes the whole JSONL. The boundary, the
// summary and the first round's history all survive byte-for-byte.

// Case B (#24951 final tuning): after a successful compact barrier a NEW user prompt starts a fresh post-barrier
// turn that ends on a synthetic overflow (here the swapped vLLM accounting whose input share exceeds the ceiling,
// which the three-end classifier must still call context overflow). Only that new user turn is cut; the barrier,
// the summary and the first round remain complete.

// backupOverflowFile atomically replaces a pre-existing 0644 backup: the replacement is mode 0600 and holds the
// complete current transcript, with no temp file left in the directory.

// A failed backup copy (the source is a directory fd, whose reads fail) removes the temp file and leaves the
// previous backup's content and 0644 mode untouched.

// takeWarmOverflowHeal claims an idle registered process and atomically removes it, but refuses a process holding a
// queued/delivered message (workingLocked) and leaves it registered.
func TestTakeWarmOverflowHealAtomicGuard(t *testing.T) {
	n := assistantNode(t)
	const id = pruneID
	p := &assistantProc{id: id, agent: "claude", stdin: &stdinBuf{}}
	n.processes.Register(id, "", p)
	held, ok := n.takeWarmOverflowHeal(id, p)
	if !ok || held != p {
		t.Fatalf("an idle proc was not claimed: held=%v ok=%v", held, ok)
	}
	n.mu.Lock()
	still := n.processes.Has(id)
	n.mu.Unlock()
	if still {
		t.Fatal("the claimed proc was not removed from the process map")
	}

	queued := assistantInput{id: "m-queued", text: "delivered but not started", queued: true, at: time.Now()}
	p2 := &assistantProc{id: id, agent: "claude", stdin: &stdinBuf{}, written: []assistantInput{queued}}
	n.processes.Register(id, "", p2)
	held, ok = n.takeWarmOverflowHeal(id, p2)
	if ok || held != nil {
		t.Fatalf("a proc holding a queued message must not be claimed: held=%v ok=%v", held, ok)
	}
	n.mu.Lock()
	current := n.processes.Session(id)
	n.mu.Unlock()
	if current != p2 {
		t.Fatal("the guarded proc was removed or replaced in the process map")
	}
	p2.mu.Lock()
	var kept bool
	for _, w := range p2.written {
		if w.id == queued.id && w.queued {
			kept = true
		}
	}
	p2.mu.Unlock()
	if !kept {
		t.Fatal("the queued message inventory was lost")
	}
}

// End-to-end guard for the warm compaction path: when a queued delivered message is already held by the warm
// Claude process while the overflow scan runs, the atomic re-check skips the kill. The process stays registered,
// takes the ordinary in-place /compact, keeps the queued input, and the poisoned transcript is not pruned or backed
// up (the heal is deferred to a later cold path).
func TestAssistantCompactWarmOverflowQueuedMessageNotKilled(t *testing.T) {
	n := assistantNode(t)
	const id = pruneID
	in := &stdinBuf{}
	queued := assistantInput{id: "m-queued", text: "the message already delivered to Claude", queued: true, at: time.Now()}
	p := &assistantProc{id: id, agent: "claude", stdin: in, written: []assistantInput{queued}}
	n.processes.Register(id, "", p)
	path := writePruneFile(t, append(cleanTurn("one"), overflowTurnLines("x", "req", overflowFixtureText, true)...))
	n.paths[id] = path
	before := readPruneFile(t, path)

	if err := n.assistantCompact(context.Background(), id, true); err != nil {
		t.Fatalf("assistantCompact with a queued message: %v", err)
	}
	if got := n.processes.Session(id); got != p {
		t.Fatal("the process holding a queued message was stopped or replaced")
	}
	p.mu.Lock()
	compacting := p.compacting
	var keptQueued bool
	for _, w := range p.written {
		if w.id == queued.id && w.queued {
			keptQueued = true
		}
	}
	p.mu.Unlock()
	if !compacting {
		t.Fatal("the guarded process did not take the ordinary in-place compaction")
	}
	if got := strings.TrimSpace(in.String()); !strings.Contains(got, "/compact") {
		t.Fatalf("/compact was not written in place: %s", got)
	}
	if !keptQueued {
		t.Fatal("the queued delivered message was dropped from the process inventory")
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the transcript was pruned despite the queued-message guard skipping the heal")
	}
	if _, err := os.Stat(path + overflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a backup was made despite the queued-message guard")
	}
}
