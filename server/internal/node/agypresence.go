package node

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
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

// agyLockState is what the node can tell about presence/<conversation>.lock without taking flock.
type agyLockState = panebind.LockState

const (
	agyLockMissing  = panebind.LockMissing  // presence file is missing or is a directory
	agyLockHeld     = panebind.LockHeld     // kernel lock table or open-file probe indicates a holder
	agyLockFree     = panebind.LockFree     // probe completed and found no holder
	agyLockUnknown  = panebind.LockUnknown  // a read failed or the platform has no exit evidence
	agyLockUnprobed = panebind.LockUnprobed // Windows can see the file but relies on the process table for exit evidence
)

// agyPresenceOf is the conversation whose presence lock the process pid holds open, else "" (none, several, or a
// system the node cannot look into). A variable so tests can stand in for the platform probe.
var agyPresenceOf = panebind.PresenceLocks

func defaultAgyPresenceLockProbe(path string) agyLockState {
	return panebind.ResolveLockState(path, panebind.PresenceLockState, func() (map[string][]int, bool) {
		return panebind.CachedBrainOpen(agyBrainOpen)
	})
}

// agyPresenceLockProbe inspects presence/<conversation>.lock without taking flock, then whether an agy has the
// conversation open without its lock (panebind.BrainState). A variable so tests can cover all lock states and fallback paths
// deterministically.
var agyPresenceLockProbe = defaultAgyPresenceLockProbe

// agyPresenceLockSweep is agyPresenceLockProbe for many conversations at once, one state per path, as the session
// list asks for every conversation the Antigravity companion lists (agyexited.go): on Linux it reads /proc/locks once,
// not once per conversation, and the agy processes' open files are read once via panebind.CachedBrainOpen. When a test
// overrides agyPresenceLockProbe, it delegates per path so overrides stay unified behind one seam.
func agyPresenceLockSweep(paths []string) []agyLockState {
	if reflect.ValueOf(agyPresenceLockProbe).Pointer() == reflect.ValueOf(defaultAgyPresenceLockProbe).Pointer() {
		return panebind.ResolveLockStates(paths, panebind.PresenceLockStates, func() (map[string][]int, bool) {
			return panebind.CachedBrainOpen(agyBrainOpen)
		})
	}
	states := make([]agyLockState, len(paths))
	for i, path := range paths {
		states[i] = agyPresenceLockProbe(path)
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
// A variable so TestMain and tests stand in for the process table.
var agyBrainOpen = agyBrainHolders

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
	return panebind.ProbeBrainHolders(ctx, terminals, panebind.OpenFiles, alive)
}

// agyIsACP reports whether pid is an `agy acp`, a companion's agy, under this node or not (including Inbox/Guest
// workers started with leading global flags such as `agy --settings <path> acp ...`). Unreadable arguments count as a
// terminal's.
func agyIsACP(pid int) bool {
	argv, err := processArgv(pid)
	return err == nil && panebind.ArgvIsACP(argv)
}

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

// agyPresenceSession is what a herdr-core terminal running agy reports about its conversation, nil when unknown.
func agyPresenceSession(pid int) *host.AgentSession {
	if pid <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), panebind.ProbeTimeout)
	defer cancel()
	if id := agyPresenceOf(ctx, pid); id != "" {
		return &host.AgentSession{Source: panebind.PresenceSource, Agent: agyAgent, Kind: "id", Value: id}
	}
	return nil
}

// agyPresenceScanSupported reports whether this platform (Linux or macOS) or a test stub can inspect foreground
// process file descriptors for agy presence locks without extra host RPCs on platforms where it always returns "".
func agyPresenceScanSupported() bool {
	return panebind.PresenceScanSupported() ||
		reflect.ValueOf(agyPresenceOf).Pointer() != reflect.ValueOf(panebind.PresenceLocks).Pointer()
}

// agyPresenceForPane inspects the foreground processes of a classic herdr or Orca pane for an open
// presence/<uuid>.lock, mirroring herdr-core's withAgyPresence (#13603). Returns nil when zero or multiple
// conversations are found.
func agyPresenceForPane(ctx context.Context, h host.Host, pane string) *host.AgentSession {
	if h == nil || pane == "" || !agyPresenceScanSupported() {
		return nil
	}
	parsed := host.ParsePane(pane)
	found := panebind.PresenceForPane(ctx, func(pctx context.Context) ([]int, error) {
		return h.PaneProcesses(pctx, parsed)
	}, agyPresenceOf)
	if found == "" {
		return nil
	}
	return &host.AgentSession{Source: panebind.PresenceSource, Agent: agyAgent, Kind: "id", Value: found}
}

// agyPresenceHostSupported reports the engines whose agy panes enrichAgyPresence names from the presence lock: their
// PaneProcesses list the pane's agy. herdr-core names its own (withAgyPresence).
func agyPresenceHostSupported(kind string) bool {
	return kind == host.Herdr || kind == host.Orca
}

// enrichAgyPresence resolves classic herdr and Orca agy panes from their foreground process presence lock when neither
// herdr's antigravity_cli integration nor Persona's own agy hook has reported a conversation for the pane (e.g.
// integration missing, agent_session replaced by custom:persona, hooks opted out, or after a node restart). Without
// it an Orca pane's conversation stayed unknown, so a message to it met the lock with no pane and was refused (#16531).
// Returns the pre-enrichment host-reported conversation per pane so the scan that ends a cleared conversation still observes stale host
// reports after AgentSession is replaced with the fresh presence lock.
func (n *Node) enrichAgyPresence(ctx context.Context, h host.Host, agents []host.Agent) map[string]string {
	if h == nil || !agyPresenceHostSupported(h.Kind()) || !agyPresenceScanSupported() {
		return nil
	}
	var rawByPane map[string]string
	for i := range agents {
		a := agents[i]
		if a.Agent != agyAgent || a.PaneID == "" {
			continue
		}
		if raw := panebind.ReportedConversation(a); raw != "" {
			if rawByPane == nil {
				rawByPane = map[string]string{}
			}
			rawByPane[a.PaneID] = raw
		}
		hasReport := n.panes.View().AgyReported(panebind.PaneRow(a)) != (panes.AgyPair{})
		if hasReport {
			continue
		}
		if sess := agyPresenceForPane(ctx, h, a.PaneID); sess != nil {
			cleared := n.panes.View().AgyCleared(a.PaneID, sess.Value)
			if !cleared {
				agents[i].AgentSession = sess
			}
		}
	}
	return rawByPane
}

// agyPresenceHeld reports whether an agy in a terminal appears to hold conversation open under dir without flock.
func agyPresenceHeld(dir, conversation string) bool {
	return agyPresenceHeldWith(dir, conversation, nil)
}

func agyPresenceHeldWith(dir, conversation string, companionOwns func(writtenAt, now time.Time) bool) bool {
	return panebind.HeldWith(dir, conversation, agyTranscriptPath, agyFullTranscriptPath, agyPresenceNow(),
		agyPresenceLockProbe, companionOwns)
}

// agyWorkEntryLocked returns the registry's turn entry for conversation, creating it. Callers hold b.mu.
func (b *runtimeRegistry) agyWorkEntryLocked(conversation string) *agy.WorkTurn {
	if b.agyWork == nil {
		b.agyWork = map[string]*agy.WorkTurn{}
	}
	e := b.agyWork[conversation]
	if e == nil {
		e = &agy.WorkTurn{}
		b.agyWork[conversation] = e
	}
	return e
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
	if b == nil || h == nil || (!agy.MethodWritesTranscript(method) && method != "session.close") {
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
	e := b.agyWorkEntryLocked(conversation)
	callSeq := e.BeginCall(method)
	b.mu.Unlock()

	return func(err error, settled bool) {
		now := agyPresenceNow()
		b.mu.Lock()
		defer b.mu.Unlock()
		e := b.agyWork[conversation]
		if e == nil {
			return
		}
		e.Finish(method, callSeq, err, settled, h.serial, runtimeSessionWorkingLocked(h, id), now)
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
	e := b.agyWorkEntryLocked(conversation)
	e.MarkDelta(now)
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
		if !e.Active || e.OwnerSerial != h.serial {
			continue
		}
		status, listed := statusByConv[conv]
		e.Observe(status, listed, now, panebind.ExportSettleWindow)
	}
	b.pruneAgyWorkLocked(now)
}

// agyWorkRemoveConnLocked clears active turns owned by a disconnecting companion connection. Callers hold b.mu.
func (b *runtimeRegistry) agyWorkRemoveConnLocked(h *runtimeConn, now time.Time) {
	for _, e := range b.agyWork {
		e.DisconnectOwner(h.serial, now)
	}
}

func (b *runtimeRegistry) pruneAgyWorkLocked(now time.Time) {
	agy.PruneWork(b.agyWork, now, panebind.PresenceActiveWindow, panebind.ExportSettleWindow, maxStarted)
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
	return e.OwnsWrite(writtenAt, now, panebind.ExportSettleWindow)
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
	return e.IsActive(h.serial, now, panebind.ExportSettleWindow)
}

// codeAgyInTerminal refuses a call that would drive a conversation an agy in a terminal has open.
const codeAgyInTerminal = "agy_in_terminal"

// agyOpenCall is agyOpenIn for a call that drives the session, with open files read afresh.
func (n *Node) agyOpenCall(method, id string) (pane string, a host.Agent, held bool) {
	if !panebind.OpenCallNeedsPresence(method, awayReads[method], func() bool {
		if h, _, _, _ := n.runtimes.belongsGen(id); h != nil {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.hello.Caps.Archive
		}
		return false
	}) {
		return "", host.Agent{}, false
	}
	if _, ok := agyConversationID(id); ok {
		panebind.InvalidateBrainCache()
	}
	return n.agyOpenIn(id)
}

// agyHeldCall drives the companion's agy-<conversation> while an agy in a terminal has it open (agyOpenIn, #13603): a
// message or an interrupt goes to the pane running it, or to an agy in a terminal no engine runs that was started with
// a token the node can read (agyoutside.go); nothing else may drive it from the companion, so the rest is refused.
func (n *Node) agyHeldCall(ctx context.Context, method, id, pane string, a host.Agent, params json.RawMessage, msg paneMessage) (any, error) {
	if method == "session.send" {
		if isGuest, isRoom, _, _, _ := n.guests(nil).Resolve(id, ""); isGuest {
			if isRoom {
				return nil, assistantguest.ErrRoomRecord
			}
			return nil, assistantguest.ErrAgent
		}
	}
	if pane != "" && (method == "session.send" || method == "session.interrupt") {
		msg.EchoSession = id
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
	for candidate, ag := range n.panes.View().Agents() {
		if ag.Agent == agyAgent && ag.AgentStatus != proto.StatusOffline && ag.AgentStatus != proto.StatusInterrupted {
			live[candidate] = ag
		}
	}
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
