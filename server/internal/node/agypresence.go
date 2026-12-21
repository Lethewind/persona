package node

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"runtime"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// An agy in a terminal holds an exclusive flock on <agy dir>/presence/<conversation>.lock for as long as it has that
// conversation open; the companion's `agy acp` takes none. The file stays behind when agy exits, so the file alone does
// not prove a terminal holds it. A message the companion took for such a conversation ran a second agy on it: the
// terminal never saw it, and the companion's turn overwrote the stored steps from where it had last loaded them (#13603).
//
// Probing the lock by taking flock (even LOCK_SH|LOCK_NB) races with a starting agy CLI: agy tries LOCK_EX|LOCK_NB once
// and never retries, so a momentary shared lock leaves that agy session without its presence lock (#14561). The node
// therefore never calls flock on the presence file: on Linux it reads /proc/locks for the file's device and inode, and
// on macOS it checks for an open descriptor with lsof. When a probe cannot determine the state, the node falls back to
// the presence file plus recent transcript writes by another process.

// agyPresenceSource is where a herdr-core terminal's agy conversation comes from: the presence lock its agy holds open.
const agyPresenceSource = panebind.PresenceSource

const (
	// agyPresenceActiveWindow is how long a recent transcript write by another process treats a presence-file
	// conversation as open when the probe cannot determine the lock state (matches the companion's cliActiveMs).
	agyPresenceActiveWindow = panebind.PresenceActiveWindow
	// agyExportSettleWindow is how long after the companion finishes work on a conversation its own transcript export
	// may still update the transcript file (matches the Antigravity companion's exportSettleTimeoutMs).
	agyExportSettleWindow   = panebind.ExportSettleWindow
	agyPresenceProbeTimeout = panebind.ProbeTimeout
)

// agyLockState is what the node can tell about presence/<conversation>.lock without taking flock.
type agyLockState = panebind.LockState

const (
	agyLockMissing  = panebind.LockMissing  // presence file is missing or is a directory
	agyLockHeld     = panebind.LockHeld     // kernel lock table or open-file probe indicates a holder
	agyLockFree     = panebind.LockFree     // probe completed and found no holder
	agyLockUnknown  = panebind.LockUnknown  // a read failed or the platform has no exit evidence
	agyLockUnprobed = panebind.LockUnprobed // Windows can see the file but relies on the process table for exit evidence
)

// agyPresenceFile distinguishes a missing file from a failed read.
func agyPresenceFile(path string) (os.FileInfo, agyLockState) {
	return panebind.PresenceFile(path)
}

// agyPresenceOf is the conversation whose presence lock the process pid holds open, else "" (none, several, or a
// system the node cannot look into). A variable so tests can stand in for the platform probe.
var agyPresenceOf = agyPresenceLocks

// agyPresenceLockProbe inspects presence/<conversation>.lock without taking flock, then whether an agy has the
// conversation open without its lock (agyBrainState). A variable so tests can cover all lock states and fallback paths
// deterministically.
var agyPresenceLockProbe = func(path string) agyLockState {
	state := agyPresenceLockState(path)
	if state == agyLockHeld {
		return state
	}
	open, ok := agyBrainRead.get()
	return agyBrainState(state, path, open, ok)
}

// agyPresenceLockSweep is agyPresenceLockProbe for many conversations at once, one state per path, as the session
// list asks for every conversation the Antigravity companion lists (agyexited.go): on Linux it reads /proc/locks once,
// not once per conversation, and the agy processes' open files are read once (agyBrainRead). A variable so tests can
// stand in for it.
var agyPresenceLockSweep = func(paths []string) []agyLockState {
	states := agyPresenceLockStates(paths)
	var open map[string][]int
	ok, read := false, false
	for i, state := range states {
		if state == agyLockHeld {
			continue
		}
		if !read {
			open, ok = agyBrainRead.get()
			read = true
		}
		states[i] = agyBrainState(state, paths[i], open, ok)
	}
	return states
}

// An agy holds no presence lock on a conversation it opens while another process holds that lock, and does not take
// it later either: agy 1.5.24 resuming a conversation an older agy still had open kept it with no lock at all
// (#23231). The node then took the conversation for free and handed a phone message to the companion's own agy acp,
// which forks it (#13603). But every agy keeps brain/<conversation> open for each conversation it has opened, the
// current one included, for as long as it runs, while it is idle too. So a conversation whose lock is missing or free
// is still open in a terminal when an agy the node did not start has its brain directory open, and taken for open
// when the node cannot read the agy processes' open files: a refused message is said, a forked conversation is lost.
// The set is larger than the conversations shown (one a terminal switched away from stays in it); that refuses more,
// never forks.

// agyBrainOpen is, by conversation, the agy processes outside the node's own process tree that have its brain
// directory open, an agy acp left out wherever it runs (an external companion's too); false when they cannot be read.
// A variable so tests stand in for the process table.
var agyBrainOpen = agyBrainHolders

// agyProcFiles are the paths a process has open (agyOpenFiles); a variable so tests stand in for it.
var agyProcFiles = agyOpenFiles

// agyBrainState is the lock state of path once the open brain directories are known: held when an agy has its
// conversation open, or when that cannot be told of a lock the node could read (missing or free); else state. An
// unknown lock stays unknown, as on systems with no open-file probe at all.
func agyBrainState(state agyLockState, path string, open map[string][]int, ok bool) agyLockState {
	return panebind.BrainState(state, path, open, ok)
}

// agyBrainTTL is how long a read of the agy processes' open files is reused: the session list and the checks on each
// companion event read it at most this often. A call that drives a conversation reads afresh (agyOpenCall).
const agyBrainTTL = 3 * time.Second

// agyBrainRead is the last read of agyBrainOpen.
var agyBrainRead agyBrainCache

type agyBrainCache struct {
	mu   sync.Mutex
	at   time.Time
	open map[string][]int
	ok   bool
}

func (c *agyBrainCache) get() (map[string][]int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); c.at.IsZero() || now.Sub(c.at) > agyBrainTTL {
		ctx, cancel := context.WithTimeout(context.Background(), agyPresenceProbeTimeout)
		c.open, c.ok = agyBrainOpen(ctx)
		cancel()
		c.at = now
	}
	return c.open, c.ok
}

// invalidate makes the next get read the processes again.
func (c *agyBrainCache) invalidate() {
	c.mu.Lock()
	c.at = time.Time{}
	c.mu.Unlock()
}

// agyBrainHolders reads the open files of every agy process the node did not start (the companion's agy acp opens
// brain directories too) for the conversations whose brain directory each has open.
func agyBrainHolders(ctx context.Context) (map[string][]int, bool) {
	procs, err := agyListProcs(ctx)
	if err != nil {
		return nil, false
	}
	var terminals []int
	self := os.Getpid()
	for pid, p := range procs {
		if p.cmd == agyAgent && !procUnder(procs, pid, self) && !agyIsACP(pid) {
			terminals = append(terminals, pid)
		}
	}
	return panebind.ProbeBrainHolders(ctx, terminals, agyProcFiles, alive)
}

// agyIsACP: pid is an `agy acp`, a companion's agy, under this node or not (including Inbox/Guest workers started
// with leading global flags such as `agy --settings <path> acp ...`). Unreadable arguments count as a terminal's.
var agyIsACP = func(pid int) bool {
	argv, err := processArgv(pid)
	return err == nil && agyArgvIsACP(argv)
}

// agyArgvIsACP reports whether argv starts an `agy acp` process after skipping known leading global flags.
func agyArgvIsACP(argv []string) bool { return panebind.ArgvIsACP(argv) }

// procUnder: pid descends from ancestor in procs, via a copy-free parent lookup.
func procUnder(procs map[int]proc, pid, ancestor int) bool {
	return panebind.ProcUnderParent(func(pid int) (int, bool) {
		p, ok := procs[pid]
		return p.ppid, ok
	}, pid, ancestor)
}

// agyPresenceNow is the clock for presence transcript-write windows; tests override it to avoid sleeping.
var agyPresenceNow = time.Now

// agyConversationID extracts the UUID from the companion's agy-<conversation> session ID.
func agyConversationID(id string) (string, bool) {
	return panebind.ConversationID(id, agyAgent)
}

// agyPresenceConversation picks the conversation from a process's open files: exactly one presence/<uuid>.lock, else,
// when it holds no presence lock at all, its only open brain/<uuid> (an agy that opened a conversation whose lock
// another process held: agyBrainOpen above). Several of either leave it unknown.
func agyPresenceConversation(files []string) string {
	return panebind.PresenceConversation(files)
}

// agyPresenceSession is what a herdr-core terminal running agy reports about its conversation, nil when unknown.
func agyPresenceSession(pid int) *host.AgentSession {
	if pid <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), agyPresenceProbeTimeout)
	defer cancel()
	if id := agyPresenceOf(ctx, pid); id != "" {
		return &host.AgentSession{Source: agyPresenceSource, Agent: agyAgent, Kind: "id", Value: id}
	}
	return nil
}

// agyPresenceScanSupported reports whether this platform (Linux or macOS) or a test stub can inspect foreground
// process file descriptors for agy presence locks without extra host RPCs on platforms where it always returns "".
func agyPresenceScanSupported() bool {
	return runtime.GOOS == "linux" || runtime.GOOS == "darwin" ||
		reflect.ValueOf(agyPresenceOf).Pointer() != reflect.ValueOf(agyPresenceLocks).Pointer()
}

// agyPresenceForPane inspects the foreground processes of a classic herdr or Orca pane for an open
// presence/<uuid>.lock, mirroring herdr-core's withAgyPresence (#13603). Returns nil when zero or multiple
// conversations are found.
func agyPresenceForPane(ctx context.Context, h host.Host, pane string) *host.AgentSession {
	if h == nil || pane == "" || !agyPresenceScanSupported() {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, agyPresenceProbeTimeout)
	defer cancel()
	pids, err := h.PaneProcesses(pctx, host.ParsePane(pane))
	if err != nil || len(pids) == 0 {
		return nil
	}
	found := ""
	for _, pid := range pids {
		if pctx.Err() != nil {
			return nil
		}
		if pid <= 0 {
			continue
		}
		id := agyPresenceOf(pctx, pid)
		if id == "" || !uuidRe.MatchString(id) {
			continue
		}
		if found != "" && found != id {
			return nil
		}
		found = id
	}
	if found == "" || pctx.Err() != nil {
		return nil
	}
	return &host.AgentSession{Source: agyPresenceSource, Agent: agyAgent, Kind: "id", Value: found}
}

// agyPresenceHosts are the engines whose agy panes enrichAgyPresence names from the presence lock: their
// PaneProcesses list the pane's agy. herdr-core names its own (withAgyPresence).
var agyPresenceHosts = map[string]bool{host.Herdr: true, host.Orca: true}

// enrichAgyPresence resolves classic herdr and Orca agy panes from their foreground process presence lock when neither
// herdr's antigravity_cli integration nor Persona's own agy hook has reported a conversation for the pane (e.g.
// integration missing, agent_session replaced by custom:persona, hooks opted out, or after a node restart). Without
// it an Orca pane's conversation stayed unknown, so a message to it met the lock with no pane and was refused (#16531).
// Returns the pre-enrichment host-reported conversation per pane so n.agyCleared eviction still observes stale host
// reports after AgentSession is replaced with the fresh presence lock.
func (n *Node) enrichAgyPresence(ctx context.Context, h host.Host, agents []host.Agent) map[string]string {
	if h == nil || !agyPresenceHosts[h.Kind()] || !agyPresenceScanSupported() {
		return nil
	}
	var rawByPane map[string]string
	for i := range agents {
		a := agents[i]
		if a.Agent != agyAgent || a.PaneID == "" {
			continue
		}
		if raw := reportedAgyConversation(a); raw != "" {
			if rawByPane == nil {
				rawByPane = map[string]string{}
			}
			rawByPane[a.PaneID] = raw
		}
		n.mu.Lock()
		hasReport := n.agyHerdrReportedLocked(a) != "" || n.agyHookReportedLocked(a.PaneID) != ""
		n.mu.Unlock()
		if hasReport {
			continue
		}
		if sess := agyPresenceForPane(ctx, h, a.PaneID); sess != nil {
			n.mu.Lock()
			cleared := n.agyIsClearedLocked(a.PaneID, sess.Value)
			n.mu.Unlock()
			if !cleared {
				agents[i].AgentSession = sess
			}
		}
	}
	return rawByPane
}

// procLocksHasDevIno reports whether a Linux /proc/locks snapshot holds a held FLOCK WRITE lock on the inode.
func procLocksHasDevIno(data []byte, major, minor uint32, ino uint64) bool {
	return panebind.LocksHasDevIno(data, major, minor, ino)
}

// lockedFile is a file /proc/locks names: its device's major and minor numbers and its inode.
type lockedFile = panebind.LockFile

// procLocksHeld is every file a /proc/locks snapshot shows a held FLOCK WRITE lock on.
func procLocksHeld(data []byte) map[lockedFile]bool {
	return panebind.LocksHeld(data)
}

// agyPresenceHeld reports whether an agy in a terminal appears to hold conversation open under dir without flock.
func agyPresenceHeld(dir, conversation string) bool {
	return agyPresenceHeldWith(dir, conversation, nil)
}

func agyPresenceHeldWith(dir, conversation string, companionOwns func(writtenAt, now time.Time) bool) bool {
	return panebind.HeldWith(dir, conversation, agyTranscriptPath, agyFullTranscriptPath, agyPresenceNow(),
		agyPresenceLockProbe, companionOwns)
}

// agyCompanionTurn tracks the node's own driving work through the Antigravity companion for one conversation so that,
// where no kernel lock table can be read, the companion's own turns and settling transcript exports are not mistaken
// for an external terminal agy writing the transcript.
type agyCompanionTurn struct {
	inFlight              int
	active                bool
	sawWorking, cancelled bool // cancelled: an async stop is acknowledged and the companion is still unwinding
	ownerSerial           int
	seq                   uint64
	endedAt               time.Time
}

func agyMethodWritesTranscript(method string) bool {
	switch method {
	case "session.send", proto.MethodSessionSendUnseen, "session.queue.send_now",
		"session.interrupt", "session.fork", "session.rewind":
		return true
	}
	return false
}

// runtimeSessionWorkingLocked reports whether h currently lists id as working or blocked. Callers hold b.mu (never h.mu).
func runtimeSessionWorkingLocked(h *runtimeConn, id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.sessions {
		if s.SessionID == id {
			return s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked
		}
	}
	return false
}

// agyWorkBegin records an in-flight driving call to the Antigravity companion for session id; the returned finish func
// must be called with the call's error (and for session.interrupt, whether the companion reported settled: true).
func (b *runtimeRegistry) agyWorkBegin(h *runtimeConn, method, id string) func(err error, settled bool) {
	if b == nil || h == nil || (!agyMethodWritesTranscript(method) && method != "session.close") {
		return func(error, bool) {}
	}
	if h.agent() != agyAgent {
		return func(error, bool) {}
	}
	conversation, ok := agyConversationID(id)
	if !ok {
		return func(error, bool) {}
	}
	b.mu.Lock()
	if b.agyWork == nil {
		b.agyWork = map[string]*agyCompanionTurn{}
	}
	e := b.agyWork[conversation]
	if e == nil {
		e = &agyCompanionTurn{}
		b.agyWork[conversation] = e
	}
	e.seq++
	callSeq := e.seq
	if agyMethodWritesTranscript(method) {
		e.inFlight++
	}
	b.mu.Unlock()

	return func(err error, settled bool) {
		now := agyPresenceNow()
		b.mu.Lock()
		defer b.mu.Unlock()
		e := b.agyWork[conversation]
		if e == nil {
			return
		}
		if agyMethodWritesTranscript(method) && e.inFlight > 0 {
			e.inFlight--
		}
		if err == nil {
			switch method {
			case "session.send", proto.MethodSessionSendUnseen, "session.queue.send_now":
				// Preserve sawWorking if the turn was already confirmed working on this connection, or if the
				// companion already pushed StatusWorking/StatusBlocked while session.send was in flight.
				wasWorking := e.active && e.sawWorking && e.ownerSerial == h.serial
				e.active = true
				e.ownerSerial = h.serial
				e.sawWorking, e.cancelled = wasWorking || runtimeSessionWorkingLocked(h, id), false
				e.endedAt = now
			case "session.interrupt":
				e.endedAt = now
				e.cancelled = callSeq != e.seq && e.cancelled || callSeq == e.seq && !settled
				// Only clear active when the companion confirmed the turn settled and no newer call superseded it.
				if settled && callSeq == e.seq {
					e.active = false
					e.sawWorking = false
				}
			case "session.close":
				if callSeq == e.seq {
					e.active, e.sawWorking, e.cancelled = false, false, false
				}
			default: // session.fork, session.rewind
				e.endedAt = now
			}
		}
		b.pruneAgyWorkLocked(now)
	}
}

// agyWorkDelta records live streaming output from the Antigravity companion's own turn.
func (b *runtimeRegistry) agyWorkDelta(h *runtimeConn, id string) {
	if b == nil || h == nil || h.agent() != agyAgent {
		return
	}
	conversation, ok := agyConversationID(id)
	if !ok {
		return
	}
	now := agyPresenceNow()
	b.mu.Lock()
	if b.agyWork == nil {
		b.agyWork = map[string]*agyCompanionTurn{}
	}
	e := b.agyWork[conversation]
	if e == nil {
		e = &agyCompanionTurn{}
		b.agyWork[conversation] = e
	}
	e.endedAt = now
	b.pruneAgyWorkLocked(now)
	b.mu.Unlock()
}

// agyWorkObserveSessionsLocked updates active companion turns from a runtime.sessions list. Callers hold b.mu.
func (b *runtimeRegistry) agyWorkObserveSessionsLocked(h *runtimeConn, agent string, list []proto.Session, now time.Time) {
	if agent != agyAgent || len(b.agyWork) == 0 {
		return
	}
	statusByConv := make(map[string]string, len(list))
	for _, s := range list {
		if conv, ok := agyConversationID(s.SessionID); ok {
			statusByConv[conv] = s.Status
		}
	}
	for conv, e := range b.agyWork {
		if !e.active || e.ownerSerial != h.serial {
			continue
		}
		status, listed := statusByConv[conv]
		// Expire an unconfirmed fast turn before inspecting StatusWorking so it can never later latch onto an external
		// terminal agy's working status. An acknowledged cancel that still reports working is not expired, though.
		if !e.sawWorking && e.inFlight == 0 && now.Sub(e.endedAt) > agyExportSettleWindow && !(e.cancelled && listed && (status == proto.StatusWorking || status == proto.StatusBlocked)) {
			e.active, e.cancelled = false, false
			continue
		}
		if listed && (status == proto.StatusWorking || status == proto.StatusBlocked) {
			e.sawWorking = true
			e.endedAt = now
			continue
		}
		// An acknowledged cancel ends on the first non-working status the companion pushes, even when StatusWorking
		// was never seen and the export settle window has not passed.
		if e.sawWorking || nodekit.CancelledTurnEnds(e.cancelled, listed && (status == proto.StatusWorking || status == proto.StatusBlocked)) || !listed {
			e.active, e.sawWorking, e.cancelled = false, false, false
			e.endedAt = now
		}
	}
	b.pruneAgyWorkLocked(now)
}

// agyWorkRemoveConnLocked clears active turns owned by a disconnecting companion connection. Callers hold b.mu.
func (b *runtimeRegistry) agyWorkRemoveConnLocked(h *runtimeConn, now time.Time) {
	for _, e := range b.agyWork {
		if e.active && e.ownerSerial == h.serial {
			e.active, e.sawWorking, e.cancelled = false, false, false
			e.endedAt = now
		}
	}
}

func (b *runtimeRegistry) pruneAgyWorkLocked(now time.Time) {
	if len(b.agyWork) <= maxStarted {
		return
	}
	cutoff := agyPresenceActiveWindow + agyExportSettleWindow
	for conv, e := range b.agyWork {
		if e.active && !e.sawWorking && e.inFlight == 0 && now.Sub(e.endedAt) > agyExportSettleWindow {
			e.active, e.cancelled = false, false
		}
		if e.inFlight == 0 && !e.active && (e.endedAt.IsZero() || now.Sub(e.endedAt) > cutoff) {
			delete(b.agyWork, conv)
		}
	}
}

// agyCompanionOwnsWrite reports whether a transcript write at writtenAt is attributable to the companion's own active
// turn or its settling export window.
func (b *runtimeRegistry) agyCompanionOwnsWrite(conversation string, writtenAt, now time.Time) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.agyWork[conversation]
	if e == nil {
		return false
	}
	if e.inFlight > 0 {
		return true
	}
	if e.active {
		if e.sawWorking || now.Sub(e.endedAt) <= agyExportSettleWindow {
			return true
		}
		e.active, e.cancelled = false, false
	}
	return !e.endedAt.IsZero() && !writtenAt.After(e.endedAt.Add(agyExportSettleWindow))
}

// agyTurnActive reports whether the node currently has an in-flight or unsettled companion driving call for id.
func (b *runtimeRegistry) agyTurnActive(h *runtimeConn, id string) bool {
	if b == nil || h == nil || h.agent() != agyAgent {
		return false
	}
	conversation, ok := agyConversationID(id)
	if !ok {
		return false
	}
	now := agyPresenceNow()
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.agyWork[conversation]
	if e == nil {
		return false
	}
	if e.inFlight > 0 {
		return true
	}
	if !e.active || e.ownerSerial != h.serial {
		return false
	}
	if e.sawWorking {
		return true
	}
	if now.Sub(e.endedAt) <= agyExportSettleWindow {
		return true
	}
	e.active, e.cancelled = false, false
	return false
}

// agyDrives: the calls that make the companion run agy on a conversation (or change it), as opposed to reading it.
// session.seen and session.echo_status are neither: the node answers them itself (node.go) without driving agy (#22517).
func agyDrives(method string) bool {
	return !awayReads[method] && method != "session.unwatch" && method != "session.seen" && method != proto.MethodSessionEchoStatus
}

// codeAgyInTerminal refuses a call that would drive a conversation an agy in a terminal has open.
const codeAgyInTerminal = "agy_in_terminal"

// agyOpenCall is agyOpenIn for a call that drives the session, with the agy processes' open files read afresh; reads
// stay the companion's.
func (n *Node) agyOpenCall(method, id string) (pane string, a host.Agent, held bool) {
	if !agyDrives(method) {
		return "", host.Agent{}, false
	}
	if _, ok := agyConversationID(id); ok {
		agyBrainRead.invalidate()
	}
	return n.agyOpenIn(id)
}

// agyHeldCall drives the companion's agy-<conversation> while an agy in a terminal has it open (agyOpenIn, #13603): a
// message or an interrupt goes to the pane running it, or to an agy in a terminal no engine runs that was started with
// a token the node can read (agyoutside.go); nothing else may drive it from the companion, so the rest is refused.
func (n *Node) agyHeldCall(ctx context.Context, method, id, pane string, a host.Agent, params json.RawMessage, msg paneMessage) (any, error) {
	if method == "session.send" {
		if isGuest, isRoom, _, _, _ := n.guestSessionInfo(id, ""); isGuest {
			if isRoom {
				return nil, errRoomRecord
			}
			return nil, errGuestAgent
		}
	}
	if pane != "" && (method == "session.send" || method == "session.interrupt") {
		if res, err, handled := n.workAgentCalls(ctx, method, pane, a, params, msg); handled {
			return res, err
		}
	}
	if pane == "" {
		if res, err, handled := n.agyOutsideCall(ctx, method, id, params, msg); handled {
			return res, err
		}
	}
	return nil, refusal(codeAgyInTerminal, i18n.T(i18n.Default, "rpc-errors.agy_in_terminal"), nil)
}

// agyLivePane is a live pane running agy: its session id and agent.
type agyLivePane struct {
	id    string
	agent host.Agent
}

// agyLivePanes are the live panes running agy, by the conversation each has open.
func (n *Node) agyLivePanes() map[string]agyLivePane {
	live := map[string]host.Agent{}
	n.mu.Lock()
	for candidate, ag := range n.agents {
		if ag.Agent == agyAgent && ag.AgentStatus != proto.StatusOffline && ag.AgentStatus != proto.StatusInterrupted {
			live[candidate] = ag
		}
	}
	n.mu.Unlock()
	out := map[string]agyLivePane{}
	for candidate, ag := range live { // agyConversation takes n.mu itself and may read the transcript
		if conversation := n.agyConversation(candidate, ag.PaneID); conversation != "" {
			out[conversation] = agyLivePane{id: candidate, agent: ag}
		}
	}
	return out
}

// agyOpenIn is where the companion's session agy-<conversation> is open, for a call that would drive it: the live pane
// running it (its session id and agent), else held when an agy outside any pane the node knows holds its presence lock.
func (n *Node) agyOpenIn(id string) (pane string, a host.Agent, held bool) {
	conversation, ok := agyConversationID(id)
	if !ok {
		return "", host.Agent{}, false
	}
	if p, ok := n.agyLivePanes()[conversation]; ok {
		return p.id, p.agent, true
	}
	return "", host.Agent{}, agyPresenceHeldWith(n.agyRootFor(conversation), conversation, func(writtenAt, now time.Time) bool {
		return n.runtimes.agyCompanionOwnsWrite(conversation, writtenAt, now)
	})
}
