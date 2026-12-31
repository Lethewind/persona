package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// noTranscript is file's error for a session id this machine has no transcript for: an unknown id (a stale link, a
// client that sent the wrong field) or a file that is gone. Its text is the one the node has always given.
type noTranscript struct{ id string }

// subagentSep separates a session id from a subagent id in protocol ids and file names.
const subagentSep = "@"

func (e noTranscript) Error() string { return fmt.Sprintf("transcript for session %s not found", e.id) }

// readErr is the error a read of session id's history (session.items, session.item, session.image,
// session.visualization) answers: no transcript is codeNotFound, which the hub serves as 404 not_found (apierr.Call),
// not a 502 internal error (#9551), with why in data.reason (readReason), which the hub words (#11388). The message
// stays the one the node has always given. Sends, rewinds and the other callers of file keep the plain error: the
// manager takes a not_found send as "the session is gone" and withdraws its card (assistant sessionNotFound), which a
// missing file alone must not do.
func (n *Node) readErr(id string, err error) error {
	var nt noTranscript
	if !errors.As(err, &nt) {
		return err
	}
	re := &rpc.Error{Code: codeNotFound, Message: nt.Error()}
	if reason := n.readReason(id, nt.id); reason != "" {
		re.Data, _ = json.Marshal(map[string]string{"reason": reason})
	}
	return re
}

// readReason is why the node has no transcript of session id to read (missing: the session whose transcript it looked
// for): proto.NotFoundNoTranscript for a session it knows (knownSession), proto.NotFoundUnknownSession for one it has
// no record of. A subagent ("<session>@<agent>") goes by its session. None until the node's records have come from the
// hub on this connection (recordsLoaded: a session missing from them may still be Persona's), nor for a session an
// Agent runtime runs: registered ownership, a transcript the runtime names, or a runtime assistant conversation. The
// runtime-shaped id test is only a fallback for an unrecorded id: the node's own record can use that shape too (#11470).
func (n *Node) readReason(id, missing string) string {
	if parent, _, ok := subagentlife.SplitID(id); ok && parent == missing {
		id = parent
	}
	session, _, _ := strings.Cut(id, subagentSep)
	_, _, runtimeOwned := n.runtimes.belongs(session)
	if id != missing || runtimeOwned || n.runtimeAssistant(session) || n.runtimes.TranscriptOf(id) != "" {
		return ""
	}
	if n.knownSession(id) || n.startingSession(id) {
		return proto.NotFoundNoTranscript
	}
	if runtimeSessionID(session) || !n.recordsLoaded() {
		return ""
	}
	return proto.NotFoundUnknownSession
}

// sessionStopCheck runs only on an explicit native session.info probe. A transcript or retained launch identifies the session.
func (n *Node) sessionStopCheck(ctx context.Context, id string) (devicewire.SessionStopCheck, error) {
	out := devicewire.SessionStopCheck{SessionID: wireids.SessionID(id)}
	if n.state == nil || n.codices == nil || n.hosts == nil {
		return out, nil
	}
	var history *proto.Session
	var missing bool
	if !n.execution().ObserveIdle(ctx, id, func(ctx context.Context) bool {
		st, saved := n.state.Get(id)
		path := n.transcriptPath(id)
		src, registered := n.codexSource(id)
		if !registered {
			src = codexSource{home: n.legacyCodexHome(), thread: id}
		}
		if !rolloutUUID(src.thread) || src.home == "" || !n.codices.matchesSourceID(id, src) {
			return false
		}
		missing = !saved && !registered && path == ""
		if path != "" {
			if rolloutID(path) == "" || rolloutThreadID(src.home, path) != src.thread {
				return false
			}
		} else if _, codex := n.codexArgv(st.Launcher()); !missing && (st.StartedAt().IsZero() || !codex) {
			return false
		}
		archived := path != "" && codexPathArchived(src.home, path, nil)
		if !n.stopInventoryClear(ctx, id, archived) {
			return false
		}
		if n.refreshHostInventory(ctx, true) != nil || !n.codexThreadUnheld(ctx, id, src) {
			return false
		}
		history = nodekit.StoppedHistory(id, path, st.StopCause(), st.IsSubagent())
		now, ok := n.state.Get(id)
		return saved == ok && now.StartedAt().Equal(st.StartedAt()) && now.StopCauseAt() == st.StopCauseAt() && n.stopInventoryClear(ctx, id, archived)
	}) {
		return out, nil
	}
	if missing {
		return out, n.readErr(id, noTranscript{id})
	}
	out.ConfirmedStopped, out.History = true, history
	return out, nil
}

// stopBaseClear checks the non-list guards shared by stopInventoryClear and workspace release.
func (n *Node) stopBaseClear(ctx context.Context, id string, allowStartWindow bool) bool {
	if !n.recordsLoaded() || n.isAssistantSession(id) || n.runtimeAssistant(id) || n.desktopSession(id) ||
		n.switching().UnderWay(id) || n.uncertainResumes.Settling(id, time.Now()) || n.startingSessionHoldAfter(id, 0) ||
		n.codexLoaded(id) || !allowStartWindow && n.withinStartWindowAfter(id, 0) ||
		n.freshFork(id) || n.resolveAlias(id) != id || n.codexBlocked(id) ||
		n.runtimes.TranscriptOf(id) != "" || n.runtimes.unlistedTranscripts()[id] || n.resumePending(id) {
		return false
	}
	_, _, known := n.runtimes.belongs(id)
	return !known && ctx.Err() == nil
}

// Recheck after the slow host, process and app-server reads.
func (n *Node) stopInventoryClear(ctx context.Context, id string, archived bool) bool {
	incomplete := n.sessionListIncomplete(nil, false)
	if !n.stopBaseClear(ctx, id, false) || !n.canPublishSessionList() || n.sessionScope != nil ||
		incomplete && !archived || n.runtimes.hasPreHelloConn() || n.paneFromMetadata(id) != "" {
		return false
	}
	// Check freshness and positive evidence from the same publication.
	list, at := n.inventory.Probe()
	return (archived || sessionexec.FreshProbeInventory(at, time.Now())) &&
		!sessionexec.InventoryContains(list, id) && ctx.Err() == nil
}

func (n *Node) resumePending(id string) bool {
	if at, ok := codexResumes.Load(id); ok && time.Since(at.(time.Time)) < codexResumeHold {
		return true
	}
	return n.books().Switches().Resumed(id) || n.panes.View().Claimed(id)
}

// knownSession reports whether the node knows session id, including headless, live, registered, and Persona sessions.
func (n *Node) knownSession(id string) bool {
	if n.isAssistantSession(id) {
		return true
	}
	if _, live := n.agent(id); live {
		return true
	}
	if _, known := n.codexSource(id); known {
		return true
	}
	_, known := n.state.Get(id)
	return known
}

// A missing transcript reads as empty during a live start, a first-message wait,
// a recent failure's display window or the initial start window (#11388, #11450).
func (n *Node) startingSession(id string) bool {
	return n.startingSessionHoldAfter(id, 0) || n.codexLoaded(id) || n.withinStartWindowAfter(id, 0)
}

// startingSessionHoldAfter excludes the passive initial start window and shared Codex daemon cache.
func (n *Node) startingSessionHoldAfter(id string, stoppedAt int64) bool {
	n.mu.Lock()
	proc := n.processes.Has(id)
	n.mu.Unlock()
	if _, live := n.agent(id); proc || live || n.externalStarts.has(id) || n.starts.get(id) != nil ||
		n.startsBegun.Within(id, time.Now(), n.startWait(), stoppedAt) {
		return true
	}
	if st, ok := n.state.Get(id); ok && (st.AwaitingFirstMessage() || isCodexWaitID(id) && st.Pane() != "") {
		return true
	}
	_, live := n.outsideClaude(id)
	return live
}

func (n *Node) withinStartWindowAfter(id string, stoppedAt int64) bool {
	st, ok := n.state.Get(id)
	return ok && !st.StartedAt().IsZero() && st.StartedAt().UnixNano() >= stoppedAt && time.Since(st.StartedAt()) < n.startWait()
}

// startsBegun is when the latest start of each session that startLog does not hold began: a synchronous start, and a
// conversation started again once healClaudeRefusalTranscript removed its only, refused, turn with its file. Until its
// process is listed it has no transcript, and the record's start time can be long past (startingSession).
type startsBegun struct{ sessionexec.RecentStarts }

func (b *startsBegun) begin(id string, keep time.Duration) func() {
	return b.Begin(id, time.Now(), keep)
}
func (b *startsBegun) within(id string, d time.Duration) bool {
	return b.Within(id, time.Now(), d, 0)
}

// codexLoaded: a ready Codex app-server of this machine has session id's thread loaded (codexOwner), with or without
// a rollout yet.
func (n *Node) codexLoaded(id string) bool {
	if n.codices == nil {
		return false
	}
	_, _, err := n.codexOwner(id)
	return err == nil
}

// recordsLoaded: this connection has the hub's copy of the node's records (stateReady): not while it loads, nor after
// a load that failed and is tried again (reloadState) with none of them. A node outside Serve (a test, a command) has
// them once it is not loading.
func (n *Node) recordsLoaded() bool {
	if n.state.IsLoading() {
		return false
	}
	if n.stateReady == nil {
		return true
	}
	select {
	case <-n.stateReady:
		return true
	default:
		return false
	}
}

// transcriptPath finds <config dir>/projects/*/<id>.jsonl. One session can have a file in two config directories
// (resumed under another profile or copied to another project: the new writes go to the new copy, the old one stays):
// the newest is the one. A known path, reported by a hook or found here, is looked for again after half a minute, and
// stays a candidate: a hook may name a file outside the directories searched.
func (n *Node) transcriptPath(id string) string { return n.transcriptPathIn(id, nil) }

// transcriptPathIn is transcriptPath with filesystem lookups shared by the list pass (nil: look up here).
func (n *Node) transcriptPathIn(id string, pass *listRound) string {
	p := n.findTranscriptPath(id, pass)
	if !n.scopedTranscriptAllows(p) {
		return ""
	}
	return p
}

// ownTranscriptPath is transcriptPath of session id's own file: never the transcript a runtime names for a session it
// lists under that id (a fork's line names Claude sessions by their own ids, runtimeunlisted.go).
func (n *Node) ownTranscriptPath(id string) string {
	p := n.findOwnTranscriptPath(id, nil)
	if !n.scopedTranscriptAllows(p) {
		return ""
	}
	return p
}

func (n *Node) findTranscriptPath(id string, pass *listRound) string {
	// A runtime's session whose conversation is a Claude transcript (runtimetranscript.go): that one's file.
	if t := n.runtimes.TranscriptOf(id); t != "" {
		id = t
	}
	return n.findOwnTranscriptPath(id, pass)
}

func (n *Node) findOwnTranscriptPath(id string, pass *listRound) string {
	if n.codexBlockedIn(id, pass.codexFacts()) {
		return ""
	}
	if src, ok := n.codexSource(id); ok && !n.ownedAssistantSource(id) {
		if src.path != "" && !pass.codexFacts().rolloutReadReady(src.home) {
			return ""
		}
		if p := n.codexAppHistoryPath(src, pass.rolloutFacts()); p != "" {
			return p
		}
		if src.path != "" {
			if resolved, err := resolveCodexRolloutPath(src.path, pass.files()); err == nil {
				if resolved != src.path {
					n.cacheCodexSourcePath(id, src.path, resolved)
				}
				return resolved
			}
		}
		if p := rolloutPathIn(src.home, src.thread, pass.rolloutFacts()); p != "" {
			if p != src.path {
				n.cacheCodexSourcePath(id, src.path, p)
			}
			return p
		}
		return n.codexAppHistoryPath(src, pass.rolloutFacts()) // the App's chat with no rollout: its history as written (codex_apphistory.go)
	}
	if strings.HasPrefix(id, "c0de-") {
		return n.oldCodexTranscriptIn(id, pass.rolloutFacts())
	}
	// A migrated compatible-CLI conversation may retain its old rollout. Its paginated history is authoritative,
	// even when a reader cached the rollout before migration.
	p, at, hasPath, fresh := n.localTranscripts.Paths().Get(id)
	known := hasPath && p != "" && transcriptFileExistsIn(p, pass.files())
	freshHit := known && fresh && time.Since(at) < pathRecheck
	// Answer a fresh cache hit before the TRAE probe when the path is already known to be another agent's transcript:
	// a Claude <id>.jsonl, or a list-pass row sessionListIn knows is not TRAE (Antigravity and others cache differently
	// named files). Every Claude/Agy row otherwise asked TRAE's databases for its own id on every list pass. TRAE and
	// Codex rollout/app-history names are not <id>.jsonl and an untagged caller stays untrusted, so real TRAE
	// conversations still reach the probe below.
	if freshHit && n.cachedPathSkipsTraex(id, p, pass) {
		return p
	}
	if _, ok := n.traexThreadIn(id, pass.rolloutFacts()); ok {
		if p := n.traexPathIn(id, pass.rolloutFacts()); p != "" {
			n.localTranscripts.Paths().SetNow(id, p)
			return p
		}
	}
	if freshHit {
		return p
	}
	if !validID(id) {
		if known {
			return p
		}
		return ""
	}
	// Looking again is for a Claude transcript's newer copy in another projects directory. A cached non-Claude path
	// with no live rollout agent is returned directly. A live rollout instead rechecks its continuation segments.
	// The source is selected once from the pane; Codex and TRAE answer in their own order and then the other's.
	var readers []rolloutReader
	if a, ok := n.panes.View().AgentOK(id); ok {
		readers = n.rolloutReaders(a.Agent)
	}
	if known && !isClaudeTranscript(p, id) && len(readers) == 0 {
		n.localTranscripts.Paths().SetNow(id, p)
		return p
	}
	// A live Codex or compatible-CLI agent's conversation is its rollout: the projects directories have nothing of it.
	if len(readers) > 0 {
		found := ""
		for _, reader := range readers {
			found = reader.findRollout(id, pass)
			if found != "" {
				break
			}
		}
		if found != "" {
			n.localTranscripts.Paths().SetNow(id, found)
		}
		return found
	}
	var matches []string
	if pass != nil {
		// One pass-wide id index replaces a per-row fan-out that Lstat every
		// projects root for every row (#27051). Copy: newestFirstIn sorts in
		// place and the known-path append must not mutate the shared index.
		matches = append([]string(nil), n.claudeTranscriptIndexIn(pass.claudeFacts())[id]...)
	} else {
		matches = n.globProjects("*", id+".jsonl")
	}
	if known && !slices.Contains(matches, p) {
		matches = append(matches, p)
	}
	matches = newestFirstIn(matches, pass.files())
	if len(matches) == 0 {
		if p := n.codexPathIn(id, pass.rolloutFacts()); p != "" {
			matches = []string{p}
		} else if p := n.traexPathIn(id, pass.rolloutFacts()); p != "" {
			matches = []string{p}
		} else {
			return ""
		}
	}
	n.localTranscripts.Paths().SetNow(id, matches[0])
	return matches[0]
}

// pathRecheck is how long a found transcript path is trusted before transcriptPath looks for a newer copy.
const pathRecheck = 30 * time.Second

// cachedPathSkipsTraex reports whether a fresh cached path p for id is already known not to be a TRAE conversation the
// TRAE probe could improve: a Claude project transcript (<id>.jsonl), or a list pass whose row for id is tagged as a
// different agent. Callers without such a pass only skip the unambiguously Claude-named path, so this never changes
// lookup for a real TRAE/Codex rollout name.
func (n *Node) cachedPathSkipsTraex(id, p string, pass *listRound) bool {
	return isClaudeTranscript(p, id) || pass.knownNonTraexAgent(id)
}

// isClaudeTranscript says whether path is a Claude transcript of session id (<projects>/<project>/<id>.jsonl) rather
// than a Codex or compatible-CLI rollout (rollout-<time>-<id>.jsonl) or another agent's history.
func isClaudeTranscript(path, id string) bool {
	return filepath.Base(path) == id+".jsonl"
}

func newestFirstIn(paths []string, pass *listFS) []string {
	return nodekit.NewestTranscriptFirst(paths, pass.stat)
}

func validID(id string) bool { return nodeclient.ValidSessionID(id) }

func (n *Node) file(id string) (*transcript.File, error) {
	n.refreshCodexAppHistory(id) // a Codex App chat with no rollout: its history written out of the App's database (codex_apphistory.go)
	return n.transcriptFile(id)
}

func (n *Node) exportFile(id string) (*transcript.File, error) {
	unsupported := func() error {
		return refusal(proto.CodeNodeOutdated, "The transcript is a database history projection.", nil)
	}
	if _, _, projected := n.codexAppHistoryChat(id); projected {
		return nil, unsupported()
	}
	f, err := n.transcriptFile(id)
	if err != nil {
		return nil, err
	}
	// Refuse a cached projection even when its database can no longer name
	// the session. The readable JSONL would still be stale.
	if dir := n.codexAppHistoryDir(); dir != "" && filepath.Dir(f.Where()) == filepath.Clean(dir) {
		return nil, unsupported()
	}
	return f, nil
}

func (n *Node) transcriptFile(id string) (*transcript.File, error) {
	n.mu.Lock()
	f := n.localTranscripts.Files().Get(id)
	if f != nil {
		n.localTranscripts.Files().Touch(id)
		n.evictFiles() // what was parsed since counts too
	}
	n.mu.Unlock()
	if f != nil {
		n.followCopy(id, f)
		return f, nil
	}
	if _, _, sub := subagentlife.SplitID(id); sub {
		var err error
		if f, err = n.subagentFile(id); err != nil {
			return nil, err
		}
	} else if parent, agent, ok := strings.Cut(id, subagentSep); ok && n.runtimes.TranscriptOf(parent) != "" {
		// A subagent of a runtime's session whose conversation is a Claude transcript: that transcript's subagent.
		var err error
		if f, err = n.subagentFile(n.runtimes.TranscriptOf(parent) + subagentSep + agent); err != nil {
			return nil, err
		}
	} else {
		p := n.transcriptPath(id)
		if p == "" {
			return nil, noTranscript{id}
		}
		f = transcript.NewFile(p)
	}
	n.mu.Lock()
	created := false
	f, created = n.localTranscripts.Files().Install(id, f)
	n.localTranscripts.Files().Touch(id)
	n.evictFiles()
	n.mu.Unlock()
	if created {
		n.applyPersistedRewind(id, f)
	}
	return f, nil
}

// warmTranscripts parses the live sessions' transcripts once, one at a time, soon after the node starts. Right
// after a (re)deploy the phone pulls every busy session, and parsing a transcript of a few hundred MB on that first
// request took up to 30 s (the hub gave up with a 502).
func (n *Node) warmTranscripts(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(5 * time.Second): // the first herdr snapshot is in
	}
	v := n.panes.View()
	ids := make([]string, 0, v.AgentCount())
	for id := range v.Agents() {
		ids = append(ids, id)
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if f, err := n.file(id); err == nil {
			n.refresh(id, f)
		}
	}
}

// followCopy points an open transcript at the file transcriptPath names now, when that is another: moved since it was
// opened (a Codex thread archived or restored), or a newer copy took over (resumed in another project or profile, or
// copied when its working directory moved). The session list's rev and updated_at read that file, so the items must
// too (#1423). Relocate to another inode starts over. moved says it pointed the transcript elsewhere.
func (n *Node) followCopy(id string, f *transcript.File) (moved bool) {
	if p := n.transcriptPath(id); p != "" && p != f.Where() {
		f.Relocate(p)
		return true
	}
	return false
}

// maxFiles caps the transcripts kept parsed in memory: every session ever opened used to stay, items and all.
const maxFiles = 48

// evictFiles drops the least recently used parsed transcripts of offline sessions nobody watches, down to maxFiles
// with the live ones and within nodekit's bounds for idle ones. Live sessions (terminal agents and running headless
// assistant processes) stay so the phone never waits for a cold parse. Reopening one parses the file again; its
// history stays the same (same file, same first line). Callers hold n.mu.
func (n *Node) evictFiles() {
	book := n.localTranscripts.Files()
	var idle []string
	for _, id := range book.IDs() {
		_, watched := n.watchBook.Active(id)
		_, live := n.panes.View().AgentOK(id)
		p := n.processes.Session(id)
		if !watched && !live && (p == nil || !p.Alive()) {
			idle = append(idle, id)
		}
	}
	for _, id := range nodekit.IdleTranscriptsToDrop(idle, book.Count()-len(idle), maxFiles, book.Used,
		book.ParsedBytes) {
		book.Delete(id)
	}
}
